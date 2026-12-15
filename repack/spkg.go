package main

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// RepackOptions controls one conversion. License is the explicit/fallback
// license; LicenseMap (batch mode) is keyed by package name, with the .deb
// basename tolerated as a fallback key.
type RepackOptions struct {
	License    string
	LicenseMap map[string]string
	Platform   string // "android" (default) or "linux"
	OutDir     string
}

// RepackResult describes a produced .spkg.
type RepackResult struct {
	Name         string
	Version      string
	DebArch      string // as in deb control (aarch64/x86_64/all)
	GOArch       string // arm64/amd64/all
	License      string
	Filename     string // output base name
	Path         string // full output path
	SHA256       string
	Size         int64
	Dependencies []string
	Entrypoints  []string
	Scripts      []string // maintainer script names, sorted
	Warnings     int      // special files skipped in data tar
}

// validateLicense enforces the free-license policy: a license must be present
// and must not be non-free/proprietary/unlicensed/unknown (case-insensitive).
func validateLicense(license string) error {
	lic := strings.TrimSpace(license)
	if lic == "" {
		return fmt.Errorf("missing license: a free license identifier is required (-license or license map)")
	}
	lower := strings.ToLower(lic)
	for _, bad := range []string{"non-free", "nonfree", "proprietary", "unlicensed", "unknown"} {
		if strings.Contains(lower, bad) {
			return fmt.Errorf("refusing non-free or unknown license %q", license)
		}
	}
	return nil
}

// resolveLicense picks the license for a package: license map by package
// name, then by .deb basename, then the single -license fallback.
func resolveLicense(opts RepackOptions, debPath, pkgName string) string {
	if opts.LicenseMap != nil {
		if lic, ok := opts.LicenseMap[pkgName]; ok && strings.TrimSpace(lic) != "" {
			return lic
		}
		if lic, ok := opts.LicenseMap[filepath.Base(debPath)]; ok && strings.TrimSpace(lic) != "" {
			return lic
		}
	}
	return opts.License
}

// debArchToGOArch maps a Debian architecture to the GOARCH spelling used in
// package.toml / index.json. Unknown values pass through unchanged.
func debArchToGOArch(debArch string) string {
	switch strings.ToLower(strings.TrimSpace(debArch)) {
	case "aarch64", "arm64":
		return "arm64"
	case "x86_64", "amd64":
		return "amd64"
	case "all":
		return "all"
	case "i386", "i686":
		return "386"
	case "armhf", "armel", "arm":
		return "arm"
	default:
		return strings.TrimSpace(debArch)
	}
}

// mapPayloadPath maps a data-tar path to its payload path:
//
//	usr/bin|x, usr/sbin|x, usr/games|x -> payload/<rest>   (usr/ stripped)
//	other paths                        -> payload/<path>
//
// Absolute paths and paths escaping via ".." after cleaning are rejected.
func mapPayloadPath(in string) (string, error) {
	if strings.HasPrefix(in, "/") {
		return "", fmt.Errorf("absolute payload path %q rejected", in)
	}
	cleaned := path.Clean("/" + strings.TrimPrefix(in, "./"))
	// path.Clean on "/"+name collapses any ".." against the root, so check
	// the raw cleaned form (without the artificial root) for escapes too.
	raw := path.Clean(strings.TrimPrefix(in, "./"))
	if raw == ".." || strings.HasPrefix(raw, "../") {
		return "", fmt.Errorf("payload path %q escapes install prefix", in)
	}
	rel := strings.TrimPrefix(cleaned, "/")
	if rel == "" || rel == "." {
		return "", fmt.Errorf("empty payload path %q", in)
	}
	parts := strings.Split(rel, "/")
	for _, p := range parts {
		if p == ".." {
			return "", fmt.Errorf("payload path %q contains ..", in)
		}
	}
	if len(parts) >= 2 && parts[0] == "usr" &&
		(parts[1] == "bin" || parts[1] == "sbin" || parts[1] == "games") {
		return "payload/" + strings.Join(parts[1:], "/"), nil
	}
	return "payload/" + rel, nil
}

func sanitizeMode(mode int64) int64 {
	return mode & 0o777 &^ 0o002
}

// payloadItem is one collected payload entry, held in memory (bounded by the
// 512 MiB decompressed data tar cap).
type payloadItem struct {
	tarName  string // payload/<path>
	mode     int64
	typeflag byte
	linkname string
	data     []byte
}

// readPayload streams the data tar, mapping entries to payload paths.
// Hardlinks are materialised from already-collected regular files; special
// files are skipped and counted in warnings.
func readPayload(r io.Reader) (items []payloadItem, warnings int, err error) {
	tr := tar.NewReader(&countingReader{r: r, limit: maxDecompressedDataTar})
	byPath := map[string]payloadItem{}

	add := func(it payloadItem) error {
		if _, dup := byPath[it.tarName]; dup && it.typeflag != tar.TypeDir {
			return fmt.Errorf("duplicate payload path %q", it.tarName)
		}
		byPath[it.tarName] = it
		return nil
	}

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, warnings, err
		}
		name := hdr.Name
		if name == "" || name == "." || name == "./" {
			continue
		}
		// Reject absolute and escaping paths before any mapping.
		if _, err := mapPayloadPath(name); err != nil {
			// Directories that are just "./" variants were handled above;
			// anything mapPayloadPath rejects is fatal.
			if hdr.Typeflag == tar.TypeDir && path.Clean(strings.TrimPrefix(name, "./")) == "." {
				continue
			}
			return nil, warnings, err
		}
		payloadPath, _ := mapPayloadPath(name)

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := add(payloadItem{tarName: payloadPath + "/", mode: 0o755, typeflag: tar.TypeDir}); err != nil {
				return nil, warnings, err
			}
		case tar.TypeReg, tar.TypeRegA:
			body, err := io.ReadAll(tr)
			if err != nil {
				return nil, warnings, err
			}
			mode := sanitizeMode(hdr.Mode)
			if mode == 0 {
				mode = 0o644
			}
			if err := add(payloadItem{tarName: payloadPath, mode: mode, typeflag: tar.TypeReg, data: body}); err != nil {
				return nil, warnings, err
			}
		case tar.TypeSymlink:
			if err := add(payloadItem{tarName: payloadPath, mode: 0o777, typeflag: tar.TypeSymlink, linkname: hdr.Linkname}); err != nil {
				return nil, warnings, err
			}
		case tar.TypeLink:
			target, err := mapPayloadPath(hdr.Linkname)
			if err != nil {
				return nil, warnings, fmt.Errorf("hardlink %q: %w", name, err)
			}
			src, ok := byPath[target]
			if !ok || src.typeflag != tar.TypeReg {
				return nil, warnings, fmt.Errorf("hardlink %q target %q not yet emitted", name, hdr.Linkname)
			}
			mode := src.mode
			if err := add(payloadItem{tarName: payloadPath, mode: mode, typeflag: tar.TypeReg, data: src.data}); err != nil {
				return nil, warnings, err
			}
		default:
			// Char/block devices, FIFOs, etc.: skip with a warning count.
			warnings++
			_, _ = io.Copy(io.Discard, tr)
		}
	}

	for _, it := range byPath {
		items = append(items, it)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].tarName < items[j].tarName })
	return items, warnings, nil
}

// tomlQuote renders a TOML basic string with backslash/quote/control escapes.
func tomlQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, ch := range s {
		switch ch {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if ch < 0x20 {
				fmt.Fprintf(&b, `\u%04X`, ch)
			} else {
				b.WriteRune(ch)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func tomlStringArray(values []string) string {
	if len(values) == 0 {
		return "[]"
	}
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = tomlQuote(v)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

func buildPackageTOML(name, version, platform, goarch, license string, deps, entrypoints, scripts []string) string {
	var b strings.Builder
	b.WriteString("[package]\n")
	fmt.Fprintf(&b, "name = %s\n", tomlQuote(name))
	fmt.Fprintf(&b, "version = %s\n", tomlQuote(version))
	fmt.Fprintf(&b, "platform = %s\n", tomlQuote(platform))
	fmt.Fprintf(&b, "architecture = %s\n", tomlQuote(goarch))
	fmt.Fprintf(&b, "license = %s\n", tomlQuote(license))
	fmt.Fprintf(&b, "dependencies = %s\n", tomlStringArray(deps))
	fmt.Fprintf(&b, "entrypoints = %s\n", tomlStringArray(entrypoints))
	fmt.Fprintf(&b, "maintainer_scripts = %s\n", tomlStringArray(scripts))
	return b.String()
}

// spkgEntry is one entry of the output tar.
type spkgEntry struct {
	name     string
	mode     int64
	typeflag byte
	linkname string
	data     []byte
}

// RepackOne converts one .deb to a .spkg in opts.OutDir.
func RepackOne(ctx context.Context, debPath string, opts RepackOptions) (*RepackResult, error) {
	platform := opts.Platform
	if platform == "" {
		platform = "android"
	}
	if platform != "android" && platform != "linux" {
		return nil, fmt.Errorf("invalid platform %q (want android or linux)", platform)
	}
	if opts.OutDir == "" {
		return nil, fmt.Errorf("missing output directory (-out)")
	}

	deb, err := parseDeb(ctx, debPath)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(deb.control["package"])
	version := strings.TrimSpace(deb.control["version"])
	debArch := strings.TrimSpace(deb.control["architecture"])
	goarch := debArchToGOArch(debArch)
	deps := parseDepends(deb.control["depends"])

	license := resolveLicense(opts, debPath, name)
	if err := validateLicense(license); err != nil {
		return nil, err
	}

	dataRc, err := decompressTar(ctx, deb.dataName, deb.data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", debPath, err)
	}
	items, warnings, err := readPayload(dataRc)
	closeErr := dataRc.Close()
	if err != nil {
		return nil, fmt.Errorf("%s: data.tar: %w", debPath, err)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("%s: decompressing data.tar: %w", debPath, closeErr)
	}

	scripts := make([]string, 0, len(deb.scripts))
	for s := range deb.scripts {
		scripts = append(scripts, s)
	}
	sort.Strings(scripts)

	entrypoints := []string{}
	for _, it := range items {
		if it.typeflag == tar.TypeReg && strings.HasPrefix(it.tarName, "payload/bin/") {
			rest := strings.TrimPrefix(it.tarName, "payload/bin/")
			if rest != "" && !strings.Contains(rest, "/") {
				entrypoints = append(entrypoints, it.tarName)
			}
		}
	}
	sort.Strings(entrypoints)
	if deps == nil {
		deps = []string{}
	}

	// checksums.sha256: regular files by content hash, symlinks by the hash
	// of their target string bytes. Sorted by payload path (items are sorted).
	var checksums strings.Builder
	for _, it := range items {
		switch it.typeflag {
		case tar.TypeReg:
			sum := sha256.Sum256(it.data)
			fmt.Fprintf(&checksums, "%s  %s\n", hex.EncodeToString(sum[:]), it.tarName)
		case tar.TypeSymlink:
			sum := sha256.Sum256([]byte(it.linkname))
			fmt.Fprintf(&checksums, "%s  %s\n", hex.EncodeToString(sum[:]), it.tarName)
		}
	}

	pkgTOML := buildPackageTOML(name, version, platform, goarch, license, deps, entrypoints, scripts)

	entries := []spkgEntry{
		{name: "checksums.sha256", mode: 0o644, typeflag: tar.TypeReg, data: []byte(checksums.String())},
		{name: "format-version", mode: 0o644, typeflag: tar.TypeReg, data: []byte("SPKG/2")},
		{name: "package.toml", mode: 0o644, typeflag: tar.TypeReg, data: []byte(pkgTOML)},
	}
	for _, s := range scripts {
		entries = append(entries, spkgEntry{
			name: "maintainer/" + s, mode: 0o755, typeflag: tar.TypeReg, data: deb.scripts[s],
		})
	}
	for _, it := range items {
		entries = append(entries, spkgEntry{
			name: it.tarName, mode: it.mode, typeflag: it.typeflag, linkname: it.linkname, data: it.data,
		})
	}
	entries = addParentDirs(entries)
	sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })

	if err := os.MkdirAll(opts.OutDir, 0o755); err != nil {
		return nil, err
	}
	filename := fmt.Sprintf("%s_%s_%s.spkg", name, version, debArch)
	outPath := filepath.Join(opts.OutDir, filename)
	if err := writeSpkg(ctx, outPath, entries); err != nil {
		return nil, err
	}

	// Hash/size of the finished .spkg for the index.
	f, err := os.Open(outPath)
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	size, err := io.Copy(h, f)
	f.Close()
	if err != nil {
		return nil, err
	}

	return &RepackResult{
		Name: name, Version: version, DebArch: debArch, GOArch: goarch,
		License: license, Filename: filename, Path: outPath,
		SHA256: hex.EncodeToString(h.Sum(nil)), Size: size,
		Dependencies: deps, Entrypoints: entrypoints, Scripts: scripts,
		Warnings: warnings,
	}, nil
}

// addParentDirs synthesises any missing parent directory entries for tar
// entries (e.g. payload/, payload/bin/, maintainer/).
func addParentDirs(entries []spkgEntry) []spkgEntry {
	have := map[string]bool{}
	for _, e := range entries {
		have[e.name] = true
	}
	var extra []spkgEntry
	for _, e := range entries {
		dir := path.Dir(e.name)
		for dir != "." && dir != "/" && dir != "" {
			d := dir + "/"
			if !have[d] {
				have[d] = true
				extra = append(extra, spkgEntry{name: d, mode: 0o755, typeflag: tar.TypeDir})
			}
			dir = path.Dir(dir)
		}
	}
	return append(entries, extra...)
}

// writeSpkg writes entries as a deterministic tar piped through
// `zstd -19 -q -c` (single-threaded by default without -T). Output goes to a
// temp file in the same directory and is renamed into place.
func writeSpkg(ctx context.Context, outPath string, entries []spkgEntry) error {
	zstdPath, err := exec.LookPath("zstd")
	if err != nil {
		return fmt.Errorf("zstd binary not found in PATH (required to write .spkg): %w", err)
	}
	dir := filepath.Dir(outPath)
	tmp, err := os.CreateTemp(dir, ".tmp-*.spkg")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after successful rename

	cmd := exec.CommandContext(ctx, zstdPath, "-19", "-q", "-c")
	cmd.Stdout = tmp
	stdin, err := cmd.StdinPipe()
	if err != nil {
		tmp.Close()
		return err
	}
	if err := cmd.Start(); err != nil {
		tmp.Close()
		return fmt.Errorf("starting zstd: %w", err)
	}

	tw := tar.NewWriter(stdin)
	writeErr := func() error {
		for _, e := range entries {
			hdr := &tar.Header{
				Name:     e.name,
				Mode:     e.mode,
				Size:     int64(len(e.data)),
				Typeflag: e.typeflag,
				Linkname: e.linkname,
				ModTime:  time.Unix(0, 0).UTC(),
				Uid:      0,
				Gid:      0,
				Uname:    "",
				Gname:    "",
			}
			if e.typeflag == tar.TypeDir {
				hdr.Size = 0
			}
			if err := tw.WriteHeader(hdr); err != nil {
				return err
			}
			if e.typeflag == tar.TypeReg && len(e.data) > 0 {
				if _, err := tw.Write(e.data); err != nil {
					return err
				}
			}
		}
		return tw.Close()
	}()
	if cerr := stdin.Close(); writeErr == nil {
		writeErr = cerr
	}
	if werr := cmd.Wait(); writeErr == nil {
		writeErr = werr
	}
	if cerr := tmp.Close(); writeErr == nil {
		writeErr = cerr
	}
	if writeErr != nil {
		return fmt.Errorf("writing %s: %w", outPath, writeErr)
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmpName, outPath); err != nil {
		return err
	}
	return nil
}
