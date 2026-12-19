package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"sort"
	"strconv"
	"strings"
)

// maxDecompressedDataTar caps the decompressed data.tar size (512 MiB), counted
// while streaming so a hostile or corrupt .deb cannot expand without bound.
const maxDecompressedDataTar = 512 << 20

// maxDecompressedControlTar caps the (much smaller) control tar expansion.
const maxDecompressedControlTar = 64 << 20

// maxArLongName caps a declared ar long-name table / BSD long name size.
// The bound is checked BEFORE allocating based on the declared size, so a
// crafted header cannot force a huge allocation.
const maxArLongName = 1 << 20

// maintainerScriptNames are the control.tar members carried verbatim into
// maintainer/<name> in the .spkg. They are never executed by this tool.
var maintainerScriptNames = map[string]bool{
	"preinst":  true,
	"postinst": true,
	"prerm":    true,
	"postrm":   true,
	"config":   true,
	"triggers": true,
}

// debPackage is the parsed content of a .deb.
type debPackage struct {
	control  map[string]string // lower-cased field name -> value
	scripts  map[string][]byte // maintainer script name -> verbatim contents
	dataName string            // ar member name of data.tar.*
	data     []byte            // (still compressed) data tar member contents
}

// parseDeb reads a .deb (ar archive) from debPath and returns its control
// fields, maintainer scripts and compressed data tar member.
func parseDeb(ctx context.Context, debPath string) (*debPackage, error) {
	f, err := os.Open(debPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	members, err := readArIndex(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", debPath, err)
	}

	// Deterministic member selection: walk member names in sorted order so
	// a (pathological) deb with several control.tar.*/data.tar.* variants
	// always picks the same one.
	memberNames := make([]string, 0, len(members))
	for name := range members {
		memberNames = append(memberNames, name)
	}
	sort.Strings(memberNames)
	var controlName, dataName string
	for _, name := range memberNames {
		if controlName == "" && strings.HasPrefix(name, "control.tar") {
			controlName = name
		}
		if dataName == "" && strings.HasPrefix(name, "data.tar") {
			dataName = name
		}
	}
	if controlName == "" {
		return nil, fmt.Errorf("%s: missing control.tar.* member", debPath)
	}
	if dataName == "" {
		return nil, fmt.Errorf("%s: missing data.tar.* member", debPath)
	}

	controlBytes, err := memberBytes(f, members[controlName])
	if err != nil {
		return nil, fmt.Errorf("%s: reading %s: %w", debPath, controlName, err)
	}
	controlRc, err := decompressTar(ctx, controlName, controlBytes)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", debPath, err)
	}
	control, scripts, err := parseControlTar(controlRc)
	closeErr := controlRc.Close()
	if err != nil {
		return nil, fmt.Errorf("%s: control.tar: %w", debPath, err)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("%s: control.tar: %w", debPath, closeErr)
	}

	dataBytes, err := memberBytes(f, members[dataName])
	if err != nil {
		return nil, fmt.Errorf("%s: reading %s: %w", debPath, dataName, err)
	}

	return &debPackage{
		control:  control,
		scripts:  scripts,
		dataName: dataName,
		data:     dataBytes,
	}, nil
}

// arMember locates one member's (possibly BSD-name-adjusted) payload in the
// ar archive.
type arMember struct {
	offset int64 // offset of payload data
	size   int64
}

// readArIndex scans an ar archive, recording member offsets. It handles the
// GNU long-name string table ("//" member, "/<offset>" names) and BSD
// "#1/<len>" long names on a best-effort basis.
func readArIndex(r io.ReaderAt) (map[string]arMember, error) {
	const headerSize = 60
	magic := make([]byte, 8)
	if _, err := r.ReadAt(magic, 0); err != nil {
		return nil, fmt.Errorf("truncated ar archive: %v", err)
	}
	if string(magic) != "!<arch>\n" {
		return nil, fmt.Errorf("not an ar archive (bad magic %q)", magic)
	}

	members := make(map[string]arMember)
	var longNames []byte
	offset := int64(8)
	// Archives are small enough that scanning headers via ReadAt is fine and
	// makes payload extraction independent of scan order.
	archiveSize, err := arSize(r)
	if err != nil {
		return nil, err
	}

	for offset < archiveSize {
		if offset+headerSize > archiveSize {
			return nil, fmt.Errorf("truncated ar header at offset %d", offset)
		}
		hdr := make([]byte, headerSize)
		if _, err := r.ReadAt(hdr, offset); err != nil {
			return nil, fmt.Errorf("truncated ar header at offset %d: %v", offset, err)
		}
		if hdr[58] != '`' || hdr[59] != '\n' {
			return nil, fmt.Errorf("bad ar header terminator at offset %d", offset)
		}
		rawName := strings.TrimRight(string(hdr[0:16]), " ")
		size, err := strconv.ParseInt(strings.TrimSpace(string(hdr[48:58])), 10, 64)
		if err != nil || size < 0 {
			return nil, fmt.Errorf("bad ar member size at offset %d", offset)
		}

		dataOffset := offset + headerSize
		// Bounds-check the whole member against the archive size BEFORE
		// allocating anything sized by a declared header field.
		if dataOffset+size > archiveSize {
			return nil, fmt.Errorf("truncated ar member at offset %d (declared size %d beyond archive)", offset, size)
		}
		name := rawName
		payloadSize := size

		switch {
		case rawName == "//":
			// GNU string table: remember it, not a real member.
			if size > maxArLongName {
				return nil, fmt.Errorf("GNU long-name table too large (%d bytes > %d) at offset %d", size, maxArLongName, offset)
			}
			longNames = make([]byte, size)
			if size > 0 {
				if _, err := r.ReadAt(longNames, dataOffset); err != nil {
					return nil, fmt.Errorf("truncated GNU long-name table: %v", err)
				}
			}
		case rawName == "/":
			// GNU symbol table: skip.
		case strings.HasPrefix(rawName, "#1/"):
			// BSD long name: first N payload bytes are the name.
			n, err := strconv.ParseInt(rawName[3:], 10, 64)
			if err != nil || n < 0 || n > size {
				return nil, fmt.Errorf("bad BSD long name at offset %d", offset)
			}
			if n > maxArLongName {
				return nil, fmt.Errorf("BSD long name too large (%d bytes > %d) at offset %d", n, maxArLongName, offset)
			}
			nameBytes := make([]byte, n)
			if n > 0 {
				if _, err := r.ReadAt(nameBytes, dataOffset); err != nil {
					return nil, fmt.Errorf("truncated BSD long name: %v", err)
				}
			}
			name = string(nameBytes)
			dataOffset += n
			payloadSize = size - n
		case strings.HasPrefix(rawName, "/"):
			// GNU long name: "/<offset>" into the string table, name ends
			// at '/' or '\n'.
			off, err := strconv.Atoi(rawName[1:])
			if err != nil || off < 0 || off >= len(longNames) {
				return nil, fmt.Errorf("bad GNU long-name offset %q (no/undersized string table)", rawName)
			}
			rest := longNames[off:]
			end := len(rest)
			for i, b := range rest {
				if b == '/' || b == '\n' {
					end = i
					break
				}
			}
			name = string(rest[:end])
		default:
			// Short GNU name: trailing '/' is a terminator, not part of it.
			name = strings.TrimSuffix(rawName, "/")
		}

		if dataOffset+payloadSize > archiveSize {
			return nil, fmt.Errorf("truncated ar member %q at offset %d", name, offset)
		}
		if rawName != "//" && rawName != "/" {
			if _, dup := members[name]; !dup {
				members[name] = arMember{offset: dataOffset, size: payloadSize}
			}
		}

		offset = dataOffset + size
		if size%2 == 1 {
			offset++ // pad byte
		}
	}
	return members, nil
}

func arSize(r io.ReaderAt) (int64, error) {
	if s, ok := r.(interface{ Stat() (os.FileInfo, error) }); ok {
		fi, err := s.Stat()
		if err == nil {
			return fi.Size(), nil
		}
	}
	// Fallback: probe for the end (only used with *os.File in practice).
	var size int64
	buf := make([]byte, 1)
	for {
		_, err := r.ReadAt(buf, size)
		if err != nil {
			return size, nil
		}
		size++
	}
}

func memberBytes(r io.ReaderAt, m arMember) ([]byte, error) {
	buf := make([]byte, m.size)
	if m.size == 0 {
		return buf, nil
	}
	if _, err := r.ReadAt(buf, m.offset); err != nil {
		return nil, err
	}
	return buf, nil
}

// execReader wraps a decompressor subprocess's stdout; Close waits and
// surfaces a non-zero exit.
type execReader struct {
	io.ReadCloser
	cmd *exec.Cmd
}

func (e *execReader) Close() error {
	// tar readers stop at the zero-block end-of-archive, leaving the
	// decompressor's record padding (and possibly its final write)
	// unread. Closing the stdout pipe here races that write and the
	// decompressor dies with SIGPIPE ("broken pipe") even though the
	// parse succeeded — reproduced locally on the Termux zstd/xz
	// binaries. Drain the bounded remainder left after tar EOF
	// (padding is far below this cap) so the process exits cleanly,
	// then close and wait.
	_, _ = io.Copy(io.Discard, io.LimitReader(e.ReadCloser, 16<<20))
	err := e.ReadCloser.Close()
	if werr := e.cmd.Wait(); err == nil {
		err = werr
	}
	return err
}

// decompressTar returns a reader over the uncompressed tar inside a
// control.tar.* / data.tar.* member, dispatching on the member suffix.
// gzip uses the standard library; xz and zstd use external binaries.
func decompressTar(ctx context.Context, memberName string, compressed []byte) (io.ReadCloser, error) {
	switch {
	case strings.HasSuffix(memberName, ".tar.gz") || strings.HasSuffix(memberName, ".tgz"):
		return gzip.NewReader(bytes.NewReader(compressed))
	case strings.HasSuffix(memberName, ".tar.xz"), strings.HasSuffix(memberName, ".txz"):
		return execDecompress(ctx, "xz", []string{"-d", "-c"}, compressed)
	case strings.HasSuffix(memberName, ".tar.zst"), strings.HasSuffix(memberName, ".tzst"):
		return execDecompress(ctx, "zstd", []string{"-d", "-c"}, compressed)
	case strings.HasSuffix(memberName, ".tar"):
		return io.NopCloser(bytes.NewReader(compressed)), nil
	case strings.HasSuffix(memberName, ".gz"):
		return gzip.NewReader(bytes.NewReader(compressed))
	default:
		return nil, fmt.Errorf("unsupported compression in member %q (want .tar.gz/.tar.xz/.tar.zst/.tar)", memberName)
	}
}

func execDecompress(ctx context.Context, binary string, args []string, compressed []byte) (io.ReadCloser, error) {
	binPath, err := exec.LookPath(binary)
	if err != nil {
		return nil, fmt.Errorf("required %s binary not found in PATH: %w", binary, err)
	}
	cmd := exec.CommandContext(ctx, binPath, args...)
	cmd.Stdin = bytes.NewReader(compressed)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting %s: %w", binary, err)
	}
	return &execReader{ReadCloser: stdout, cmd: cmd}, nil
}

// countingReader errors once more than limit bytes have been read.
type countingReader struct {
	r     io.Reader
	limit int64
	n     int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if c.n > c.limit {
		return n, fmt.Errorf("decompressed tar exceeds %d byte limit", c.limit)
	}
	return n, err
}

// parseControlTar reads a control tar: the "control" file's fields plus any
// maintainer scripts (stored verbatim).
func parseControlTar(r io.Reader) (map[string]string, map[string][]byte, error) {
	tr := tar.NewReader(&countingReader{r: r, limit: maxDecompressedControlTar})
	fields := map[string]string{}
	scripts := map[string][]byte{}

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		name := cleanTarName(hdr.Name)
		if name == "" || name == "." {
			continue
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		body, err := io.ReadAll(io.LimitReader(tr, maxDecompressedControlTar))
		if err != nil {
			return nil, nil, err
		}
		switch {
		case name == "control":
			fields = parseControlFields(string(body))
		case maintainerScriptNames[name]:
			scripts[name] = body
		}
	}
	if len(fields) == 0 {
		return nil, nil, fmt.Errorf("no control file found")
	}
	for _, req := range []string{"package", "version", "architecture"} {
		if strings.TrimSpace(fields[req]) == "" {
			return nil, nil, fmt.Errorf("control file missing required %s field", req)
		}
	}
	return fields, scripts, nil
}

// parseControlFields parses Debian control format, folding continuation
// lines (starting with space/tab) into the previous field.
func parseControlFields(text string) map[string]string {
	fields := map[string]string{}
	lastKey := ""
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			lastKey = ""
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			if lastKey != "" {
				fields[lastKey] += " " + strings.TrimSpace(line)
			}
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		lastKey = strings.ToLower(strings.TrimSpace(key))
		fields[lastKey] = strings.TrimSpace(value)
	}
	return fields
}

// cleanTarName normalises a tar entry name: strips a leading "./".
func cleanTarName(name string) string {
	name = strings.TrimPrefix(name, "./")
	if name == "/" {
		return ""
	}
	return path.Clean("/" + name)[1:]
}

// parseDepends converts a Debian Depends value into plain package names:
// split on commas, take the first alternative of any "|", strip version
// relations "(...)", architecture qualifiers "[...]" and ":arch"/":any"
// suffixes, then dedupe preserving order.
func parseDepends(value string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, part := range strings.Split(value, ",") {
		if alt, _, ok := strings.Cut(part, "|"); ok {
			part = alt
		}
		part = strings.TrimSpace(part)
		// Cut at the first non-name character.
		end := len(part)
		for i, ch := range part {
			if ch == '(' || ch == '[' || ch == ' ' || ch == '\t' || ch == ':' {
				end = i
				break
			}
		}
		name := strings.TrimSpace(part[:end])
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}
