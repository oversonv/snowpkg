package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type testEntry struct {
	name     string
	mode     int64
	typeflag byte
	linkname string
	body     []byte
}

func makeTar(t *testing.T, entries []testEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		hdr := &tar.Header{
			Name:     e.name,
			Mode:     e.mode,
			Size:     int64(len(e.body)),
			Typeflag: e.typeflag,
			Linkname: e.linkname,
			ModTime:  time.Unix(0, 0).UTC(),
		}
		if e.typeflag == tar.TypeDir {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar header %s: %v", e.name, err)
		}
		if e.typeflag == tar.TypeReg && len(e.body) > 0 {
			if _, err := tw.Write(e.body); err != nil {
				t.Fatalf("tar write %s: %v", e.name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeTarGz(t *testing.T, entries []testEntry) []byte {
	t.Helper()
	raw := makeTar(t, entries)
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func testArMember(name string, data []byte) []byte {
	hdr := make([]byte, 0, 60)
	nameField := name + "/"
	if len(nameField) > 16 {
		nameField = nameField[:16]
	}
	hdr = append(hdr, []byte(padRight(nameField, 16))...)
	hdr = append(hdr, []byte(padRight("1700000000", 12))...)
	hdr = append(hdr, []byte(padRight("0", 6))...)
	hdr = append(hdr, []byte(padRight("0", 6))...)
	hdr = append(hdr, []byte(padRight("100644", 8))...)
	hdr = append(hdr, []byte(padRight(itoa(len(data)), 10))...)
	hdr = append(hdr, '`', '\n')
	out := append(hdr, data...)
	if len(data)%2 == 1 {
		out = append(out, '\n')
	}
	return out
}

func padRight(s string, width int) string {
	for len(s) < width {
		s += " "
	}
	return s[:width]
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	digits := ""
	for n > 0 {
		digits = string(rune('0'+n%10)) + digits
		n /= 10
	}
	return digits
}

// buildDeb builds a synthetic .deb with a gzipped control and data tar.
func buildDeb(t *testing.T, control string, scripts map[string]string, dataEntries []testEntry) []byte {
	t.Helper()
	controlEntries := []testEntry{
		{name: "./control", mode: 0o644, typeflag: tar.TypeReg, body: []byte(control)},
	}
	for name, body := range scripts {
		controlEntries = append(controlEntries, testEntry{
			name: "./" + name, mode: 0o755, typeflag: tar.TypeReg, body: []byte(body),
		})
	}
	var buf bytes.Buffer
	buf.WriteString("!<arch>\n")
	buf.Write(testArMember("debian-binary", []byte("2.0\n")))
	buf.Write(testArMember("control.tar.gz", makeTarGz(t, controlEntries)))
	buf.Write(testArMember("data.tar.gz", makeTarGz(t, dataEntries)))
	return buf.Bytes()
}

const testControl = `Package: hello
Version: 1.0-1
Architecture: aarch64
Depends: libc6 (>= 2.34), libfoo:any, libc6, bar [amd64]
Maintainer: Test <t@example.com>
`

func happyDataEntries() []testEntry {
	return []testEntry{
		{name: "./usr/", mode: 0o755, typeflag: tar.TypeDir},
		{name: "./usr/bin/", mode: 0o755, typeflag: tar.TypeDir},
		{name: "./usr/bin/hello", mode: 0o777, typeflag: tar.TypeReg, body: []byte("#!/bin/sh\necho hello\n")},
		{
			name: "./usr/bin/hello-link", mode: 0o777, typeflag: tar.TypeSymlink, linkname: "hello",
		},
		{name: "./usr/bin/hello-copy", mode: 0o755, typeflag: tar.TypeLink, linkname: "./usr/bin/hello"},
		{name: "./usr/lib/libhello.so", mode: 0o664, typeflag: tar.TypeReg, body: []byte("ELF-fake")},
		{name: "./etc/hello.conf", mode: 0o644, typeflag: tar.TypeReg, body: []byte("greeting=hi\n")},
		{name: "./usr/share/doc/hello/README", mode: 0o644, typeflag: tar.TypeReg, body: []byte("docs\n")},
	}
}

func writeDeb(t *testing.T, dir, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func skipIfNoZstd(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("zstd"); err != nil {
		t.Skip("zstd binary not available")
	}
}

func readSpkg(t *testing.T, path string) map[string]testEntry {
	t.Helper()
	skipIfNoZstd(t)
	cmd := exec.Command("zstd", "-d", "-c", path)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("zstd -d: %v", err)
	}
	tr := tar.NewReader(bytes.NewReader(out))
	entries := map[string]testEntry{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		entries[hdr.Name] = testEntry{
			name: hdr.Name, mode: hdr.Mode, typeflag: hdr.Typeflag, linkname: hdr.Linkname, body: body,
		}
		if hdr.ModTime.Unix() != 0 || hdr.Uid != 0 || hdr.Gid != 0 || hdr.Uname != "" || hdr.Gname != "" {
			t.Errorf("entry %s not deterministic-normalised: %+v", hdr.Name, hdr)
		}
	}
	return entries
}

func TestHappyPath(t *testing.T) {
	skipIfNoZstd(t)
	dir := t.TempDir()
	debBytes := buildDeb(t, testControl,
		map[string]string{"postinst": "#!/bin/sh\necho installed\n"},
		happyDataEntries())
	debPath := writeDeb(t, dir, "hello.deb", debBytes)

	opts := RepackOptions{License: "MIT", Platform: "android", OutDir: filepath.Join(dir, "out")}
	res, err := RepackOne(context.Background(), debPath, opts)
	if err != nil {
		t.Fatalf("RepackOne: %v", err)
	}
	if res.Filename != "hello_1.0-1_aarch64.spkg" {
		t.Errorf("filename = %q", res.Filename)
	}
	if res.GOArch != "arm64" {
		t.Errorf("GOArch = %q, want arm64", res.GOArch)
	}
	wantDeps := []string{"libc6", "libfoo", "bar"}
	if strings.Join(res.Dependencies, ",") != strings.Join(wantDeps, ",") {
		t.Errorf("deps = %v, want %v", res.Dependencies, wantDeps)
	}

	entries := readSpkg(t, res.Path)
	for _, name := range []string{
		"format-version", "package.toml", "checksums.sha256",
		"maintainer/postinst", "payload/bin/hello", "payload/bin/hello-copy",
		"payload/usr/lib/libhello.so", "payload/etc/hello.conf",
		"payload/usr/share/doc/hello/README",
	} {
		if _, ok := entries[name]; !ok {
			t.Errorf("missing spkg entry %q (have %v)", name, keys(entries))
		}
	}
	if string(entries["format-version"].body) != "SPKG/2" {
		t.Errorf("format-version = %q", entries["format-version"].body)
	}
	if string(entries["maintainer/postinst"].body) != "#!/bin/sh\necho installed\n" {
		t.Errorf("postinst not verbatim: %q", entries["maintainer/postinst"].body)
	}
	if entries["payload/bin/hello-link"].typeflag != tar.TypeSymlink ||
		entries["payload/bin/hello-link"].linkname != "hello" {
		t.Errorf("symlink not preserved: %+v", entries["payload/bin/hello-link"])
	}
	// Hardlink materialised as a regular copy.
	if entries["payload/bin/hello-copy"].typeflag != tar.TypeReg ||
		!bytes.Equal(entries["payload/bin/hello-copy"].body, entries["payload/bin/hello"].body) {
		t.Errorf("hardlink not materialised: %+v", entries["payload/bin/hello-copy"])
	}
	// Mode sanitisation: 0664 -> 0664 &^ 0002 = 0664? 0664 has no other-write, stays.
	// 0777 runtime -> single check that o+w is cleared on the lib (0666 would lose it);
	// assert no entry has other-write bit set.
	for name, e := range entries {
		if e.typeflag == tar.TypeSymlink {
			continue // symlinks conventionally carry mode 0777
		}
		if e.mode&0o002 != 0 {
			t.Errorf("entry %s mode %#o has other-write bit", name, e.mode)
		}
	}

	toml := string(entries["package.toml"].body)
	for _, want := range []string{
		`name = "hello"`, `version = "1.0-1"`, `platform = "android"`,
		`architecture = "arm64"`, `license = "MIT"`,
		`dependencies = ["libc6", "libfoo", "bar"]`,
		`entrypoints = ["payload/bin/hello", "payload/bin/hello-copy"]`,
		`maintainer_scripts = ["postinst"]`,
	} {
		if !strings.Contains(toml, want) {
			t.Errorf("package.toml missing %q:\n%s", want, toml)
		}
	}

	// Verify every checksum line (regular files by content, symlink by target).
	checksums := string(entries["checksums.sha256"].body)
	for _, line := range strings.Split(strings.TrimSpace(checksums), "\n") {
		sumHex, p, ok := strings.Cut(line, "  ")
		if !ok {
			t.Fatalf("bad checksum line %q", line)
		}
		e, ok := entries[p]
		if !ok {
			t.Fatalf("checksum for missing entry %q", p)
		}
		var got [32]byte
		if e.typeflag == tar.TypeSymlink {
			got = sha256.Sum256([]byte(e.linkname))
		} else {
			got = sha256.Sum256(e.body)
		}
		if hex.EncodeToString(got[:]) != sumHex {
			t.Errorf("checksum mismatch for %s", p)
		}
	}
	if !strings.Contains(checksums, "payload/bin/hello-link") {
		t.Errorf("symlink missing from checksums.sha256:\n%s", checksums)
	}

	// Determinism: building again yields byte-identical output.
	out2 := filepath.Join(dir, "out2")
	res2, err := RepackOne(context.Background(), debPath, RepackOptions{
		License: "MIT", Platform: "android", OutDir: out2,
	})
	if err != nil {
		t.Fatal(err)
	}
	b1, _ := os.ReadFile(res.Path)
	b2, _ := os.ReadFile(res2.Path)
	if !bytes.Equal(b1, b2) {
		t.Errorf("output not deterministic (%d vs %d bytes)", len(b1), len(b2))
	}
	if res.SHA256 != hex.EncodeToString(sha256Of(b1)) {
		t.Errorf("result SHA256 does not match file")
	}
}

func sha256Of(b []byte) []byte {
	s := sha256.Sum256(b)
	return s[:]
}

func keys(m map[string]testEntry) []string {
	out := []string{}
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestLicenseRefusal(t *testing.T) {
	skipIfNoZstd(t)
	dir := t.TempDir()
	debPath := writeDeb(t, dir, "hello.deb", buildDeb(t, testControl, nil, happyDataEntries()))

	cases := []struct {
		name string
		opts RepackOptions
	}{
		{"missing", RepackOptions{OutDir: filepath.Join(dir, "o1")}},
		{"map absent", RepackOptions{LicenseMap: map[string]string{"other": "MIT"}, OutDir: filepath.Join(dir, "o2")}},
		{"non-free", RepackOptions{License: "Non-Free", OutDir: filepath.Join(dir, "o3")}},
		{"proprietary", RepackOptions{License: "Proprietary EULA", OutDir: filepath.Join(dir, "o4")}},
		{"unknown", RepackOptions{License: "unknown", OutDir: filepath.Join(dir, "o5")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := RepackOne(context.Background(), debPath, tc.opts); err == nil {
				t.Errorf("expected license refusal error, got nil")
			}
			// No .spkg must have been produced (validation precedes writing).
			ents, _ := os.ReadDir(tc.opts.OutDir)
			for _, e := range ents {
				if strings.HasSuffix(e.Name(), ".spkg") {
					t.Errorf("spkg produced despite license refusal: %s", e.Name())
				}
			}
		})
	}

	// Map by package name works.
	res, err := RepackOne(context.Background(), debPath, RepackOptions{
		LicenseMap: map[string]string{"hello": "Apache-2.0"},
		OutDir:     filepath.Join(dir, "o6"),
	})
	if err != nil {
		t.Fatalf("license map by package name: %v", err)
	}
	if res.License != "Apache-2.0" {
		t.Errorf("license = %q", res.License)
	}
}

func TestBadDeb(t *testing.T) {
	dir := t.TempDir()
	p := writeDeb(t, dir, "bad.deb", []byte("this is not an ar archive at all........"))
	if _, err := RepackOne(context.Background(), p, RepackOptions{
		License: "MIT", OutDir: filepath.Join(dir, "out"),
	}); err == nil || !strings.Contains(err.Error(), "ar archive") {
		t.Errorf("want bad-ar-magic error, got %v", err)
	}
	// Truncated ar.
	p2 := writeDeb(t, dir, "trunc.deb", []byte("!<arch>\nshort"))
	if _, err := RepackOne(context.Background(), p2, RepackOptions{
		License: "MIT", OutDir: filepath.Join(dir, "out"),
	}); err == nil {
		t.Errorf("want truncated error, got nil")
	}
}

func TestTraversalRejected(t *testing.T) {
	dir := t.TempDir()
	for i, badName := range []string{"../evil.txt", "/abs/path.txt", "./usr/bin/../../evil.txt"} {
		// Note: ./usr/bin/../../evil.txt cleans inside the root under our
		// mapping (path.Clean of "/usr/bin/../../evil.txt" = "/evil.txt"),
		// so only leading-../ and absolute forms must be rejected; adjust
		// expectations per-name below.
		entries := []testEntry{
			{name: badName, mode: 0o644, typeflag: tar.TypeReg, body: []byte("x")},
		}
		debPath := writeDeb(t, dir, "bad"+itoa(i)+".deb", buildDeb(t, testControl, nil, entries))
		_, err := RepackOne(context.Background(), debPath, RepackOptions{
			License: "MIT", OutDir: filepath.Join(dir, "out"),
		})
		if strings.HasPrefix(badName, "./") {
			// Cleaned to payload/evil.txt: acceptable, must not escape.
			if err != nil {
				t.Errorf("%q: unexpected error %v", badName, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%q: expected traversal rejection, got nil", badName)
		}
	}
}

func TestIndexUpsert(t *testing.T) {
	dir := t.TempDir()
	indexPath := filepath.Join(dir, "index.json")
	idx := &Index{Format: 2, Channel: "snowpkg", Packages: []IndexPackage{
		{Name: "zed", Version: "1.0", Architecture: "arm64", License: "MIT", Filename: "packages/zed_1.0_aarch64.spkg", SHA256: "aaa", Size: 1},
		{Name: "hello", Version: "1.0-1", Architecture: "arm64", License: "BSD", Filename: "packages/hello_1.0-1_aarch64.spkg", SHA256: "old", Size: 2},
	}}
	if err := writeIndex(indexPath, idx); err != nil {
		t.Fatal(err)
	}

	loaded, err := loadIndex(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	// Same name+version+architecture replaces.
	upsertIndex(loaded, IndexPackage{
		Name: "hello", Version: "1.0-1", Architecture: "arm64", License: "MIT",
		Filename: "packages/hello_1.0-1_aarch64.spkg", SHA256: "new", Size: 3,
		Dependencies: []string{"libc6"}, Entrypoints: []string{"payload/bin/hello"},
		MaintainerScripts: []string{},
	})
	// New package appends; another hello version also appends.
	upsertIndex(loaded, IndexPackage{Name: "abc", Version: "0.1", Architecture: "all", License: "MIT"})
	upsertIndex(loaded, IndexPackage{Name: "hello", Version: "2.0", Architecture: "arm64", License: "MIT"})

	if len(loaded.Packages) != 4 {
		t.Fatalf("want 4 packages, got %d: %+v", len(loaded.Packages), loaded.Packages)
	}
	if loaded.Packages[1].Name != "hello" || loaded.Packages[1].SHA256 != "new" {
		t.Errorf("upsert did not replace in place/sort: %+v", loaded.Packages)
	}
	wantOrder := [][3]string{
		{"abc", "0.1", "all"}, {"hello", "1.0-1", "arm64"},
		{"hello", "2.0", "arm64"}, {"zed", "1.0", "arm64"},
	}
	for i, w := range wantOrder {
		p := loaded.Packages[i]
		if p.Name != w[0] || p.Version != w[1] || p.Architecture != w[2] {
			t.Errorf("order[%d] = %s %s %s, want %v", i, p.Name, p.Version, p.Architecture, w)
		}
	}

	if err := writeIndex(indexPath, loaded); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(raw, []byte("\n")) {
		t.Errorf("index.json lacks trailing newline")
	}
	if !strings.Contains(string(raw), `"sha256": "new"`) {
		t.Errorf("replaced entry not persisted:\n%s", raw)
	}
	if strings.Contains(string(raw), "null") {
		t.Errorf("index.json contains null slices:\n%s", raw)
	}

	// Absent and "{}" indexes load as fresh format-2 indexes.
	fresh, err := loadIndex(filepath.Join(dir, "absent.json"))
	if err != nil || fresh.Format != 2 || fresh.Channel != "snowpkg" || len(fresh.Packages) != 0 {
		t.Errorf("absent index: %+v err=%v", fresh, err)
	}
	emptyPath := writeDeb(t, dir, "empty.json", []byte("{}"))
	fresh2, err := loadIndex(emptyPath)
	if err != nil || fresh2.Format != 2 || fresh2.Channel != "snowpkg" {
		t.Errorf("{} index: %+v err=%v", fresh2, err)
	}
}

func TestMapPayloadPath(t *testing.T) {
	// Expectations follow snowman's mapDebPayloadPath exactly (INT-12:
	// sbin/games fold into payload/bin; Android app prefixes stripped).
	cases := map[string]string{
		"./usr/bin/x":       "payload/bin/x",
		"usr/sbin/y":        "payload/bin/y",
		"./usr/games/z":     "payload/bin/z",
		"./usr/lib/liba.so": "payload/usr/lib/liba.so",
		"./usr/share/doc/r": "payload/usr/share/doc/r",
		"./etc/conf":        "payload/etc/conf",
		"bin/direct":        "payload/bin/direct",
		"sbin/direct":       "payload/bin/direct",
		"games/direct":      "payload/bin/direct",

		"data/data/com.termux/files/usr/lib/x.so":     "payload/usr/lib/x.so",
		"data/data/com.termux/files/usr/bin/tool":     "payload/bin/tool",
		"data/data/com.termux/files/usr/sbin/tool":    "payload/bin/tool",
		"data/data/com.termux/files/usr/share/doc/r":  "payload/usr/share/doc/r",
		"data/user/0/com.termux/files/usr/lib/x.so":   "payload/usr/lib/x.so",
		"data/user/0/com.termux/files/usr/games/tool": "payload/bin/tool",
		"/data/data/com.termux/files/usr/lib/x.so":    "payload/usr/lib/x.so",
		"/data/user/0/com.termux/files/usr/bin/tool":  "payload/bin/tool",
		"./data/data/com.termux/files/usr/lib/x.so":   "payload/usr/lib/x.so",
	}
	for in, want := range cases {
		got, err := mapPayloadPath(in)
		if err != nil || got != want {
			t.Errorf("mapPayloadPath(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"/etc/passwd", "../evil", "./../../evil"} {
		if _, err := mapPayloadPath(bad); err == nil {
			t.Errorf("mapPayloadPath(%q): want error", bad)
		}
	}
}

func TestParseDepends(t *testing.T) {
	got := parseDepends("libc6 (>= 2.34), libfoo:any | libbar, libc6, baz [amd64], qux (<< 2)")
	want := "libc6,libfoo,baz,qux"
	if strings.Join(got, ",") != want {
		t.Errorf("got %v want %s", got, want)
	}
}

func TestHardlinkBeforeTargetRejected(t *testing.T) {
	dir := t.TempDir()
	entries := []testEntry{
		{name: "./usr/bin/early", mode: 0o755, typeflag: tar.TypeLink, linkname: "./usr/bin/late"},
		{name: "./usr/bin/late", mode: 0o755, typeflag: tar.TypeReg, body: []byte("x")},
	}
	debPath := writeDeb(t, dir, "hl.deb", buildDeb(t, testControl, nil, entries))
	if _, err := RepackOne(context.Background(), debPath, RepackOptions{
		License: "MIT", OutDir: filepath.Join(dir, "out"),
	}); err == nil || !strings.Contains(err.Error(), "not yet emitted") {
		t.Errorf("want hardlink-order error, got %v", err)
	}
}
