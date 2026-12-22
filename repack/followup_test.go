package main

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestPayloadMappingParityWithSnowman covers MUST-FIX 1: sbin/games fold
// into payload/bin (and qualify as entrypoints) and Android app prefixes
// are stripped, matching snowman's mapDebPayloadPath.
func TestPayloadMappingParityWithSnowman(t *testing.T) {
	skipIfNoZstd(t)
	dir := t.TempDir()
	entries := []testEntry{
		{name: "./data/", mode: 0o755, typeflag: tar.TypeDir},
		{name: "./data/data/", mode: 0o755, typeflag: tar.TypeDir},
		{name: "./data/data/com.termux/", mode: 0o755, typeflag: tar.TypeDir},
		{name: "./data/data/com.termux/files/", mode: 0o755, typeflag: tar.TypeDir},
		{name: "./data/data/com.termux/files/usr/", mode: 0o755, typeflag: tar.TypeDir},
		{name: "./usr/sbin/tool", mode: 0o755, typeflag: tar.TypeReg, body: []byte("sbin-tool")},
		{name: "./usr/games/game", mode: 0o755, typeflag: tar.TypeReg, body: []byte("game")},
		{name: "./usr/bin/main", mode: 0o755, typeflag: tar.TypeReg, body: []byte("main")},
		{name: "./sbin/direct", mode: 0o755, typeflag: tar.TypeReg, body: []byte("direct")},
		{name: "./data/data/com.termux/files/usr/lib/x.so", mode: 0o644, typeflag: tar.TypeReg, body: []byte("xso")},
		{name: "./data/data/com.termux/files/usr/bin/androidtool", mode: 0o755, typeflag: tar.TypeReg, body: []byte("atool")},
		{name: "/data/data/com.termux/files/usr/share/doc/readme", mode: 0o644, typeflag: tar.TypeReg, body: []byte("readme")},
		{name: "./data/user/0/com.termux/files/usr/lib/y.so", mode: 0o644, typeflag: tar.TypeReg, body: []byte("yso")},
	}
	debPath := writeDeb(t, dir, "parity.deb", buildDeb(t, testControl, nil, entries))
	res, err := RepackOne(context.Background(), debPath, RepackOptions{
		License: "MIT", OutDir: filepath.Join(dir, "out"),
	})
	if err != nil {
		t.Fatalf("RepackOne: %v", err)
	}
	spkg := readSpkg(t, res.Path)
	for _, want := range []string{
		"payload/bin/tool", "payload/bin/game", "payload/bin/main",
		"payload/bin/direct", "payload/bin/androidtool",
		"payload/lib/x.so", "payload/lib/y.so",
		"payload/share/doc/readme",
	} {
		if _, ok := spkg[want]; !ok {
			t.Errorf("missing %q (have %v)", want, keys(spkg))
		}
	}
	for name := range spkg {
		if strings.Contains(name, "data/data") || strings.Contains(name, "payload/data") || strings.Contains(name, "payload/usr") || strings.Contains(name, "payload/sbin") || strings.Contains(name, "payload/games") {
			t.Errorf("unmapped path leaked into spkg: %q", name)
		}
	}
	// sbin/games/root-sbin/android files under payload/bin are entrypoints.
	for _, ep := range []string{
		"payload/bin/tool", "payload/bin/game", "payload/bin/androidtool", "payload/bin/direct",
	} {
		found := false
		for _, e := range res.Entrypoints {
			if e == ep {
				found = true
			}
		}
		if !found {
			t.Errorf("entrypoint %q missing from %v", ep, res.Entrypoints)
		}
	}
}

// TestSymlinkTargetRewriting covers MUST-FIX 2: absolute targets are mapped
// into the payload namespace and relativised; relative targets are resolved
// against the link's deb directory; escaping relative targets are rejected.
func TestSymlinkTargetRewriting(t *testing.T) {
	skipIfNoZstd(t)
	dir := t.TempDir()
	entries := []testEntry{
		{name: "./usr/bin/hello", mode: 0o755, typeflag: tar.TypeReg, body: []byte("hello-bin")},
		// Absolute target inside the prefix: /usr/bin/hello from payload/bin/x.
		{name: "./usr/bin/x", mode: 0o777, typeflag: tar.TypeSymlink, linkname: "/usr/bin/hello"},
		{name: "./usr/lib/liby.so", mode: 0o644, typeflag: tar.TypeReg, body: []byte("ylib")},
		// Absolute target into usr/lib: stored relative to payload/usr/lib/.
		{name: "./usr/lib/link-to-lib", mode: 0o777, typeflag: tar.TypeSymlink, linkname: "/usr/lib/liby.so"},
		// Relative cross-directory target.
		{name: "./usr/bin/rel", mode: 0o777, typeflag: tar.TypeSymlink, linkname: "../lib/liby.so"},
		// Relative same-directory target (unchanged form expected).
		{name: "./usr/bin/same", mode: 0o777, typeflag: tar.TypeSymlink, linkname: "hello"},
	}
	debPath := writeDeb(t, dir, "links.deb", buildDeb(t, testControl, nil, entries))
	res, err := RepackOne(context.Background(), debPath, RepackOptions{
		License: "MIT", OutDir: filepath.Join(dir, "out"),
	})
	if err != nil {
		t.Fatalf("RepackOne: %v", err)
	}
	spkg := readSpkg(t, res.Path)
	cases := map[string]string{
		"payload/bin/x":           "hello",
		"payload/lib/link-to-lib": "liby.so",
		"payload/bin/rel":         "../lib/liby.so",
		"payload/bin/same":        "hello",
	}
	for link, wantTarget := range cases {
		e, ok := spkg[link]
		if !ok {
			t.Errorf("missing symlink %q", link)
			continue
		}
		if e.typeflag != tar.TypeSymlink {
			t.Errorf("%q: typeflag %q, want symlink", link, e.typeflag)
		}
		if e.linkname != wantTarget {
			t.Errorf("%q: stored target %q, want %q", link, e.linkname, wantTarget)
		}
		if strings.HasPrefix(e.linkname, "/") {
			t.Errorf("%q: absolute target stored verbatim %q", link, e.linkname)
		}
	}
	// Checksum for the rewritten absolute-origin link is sha256(stored target).
	sum := sha256.Sum256([]byte("hello"))
	wantLine := hex.EncodeToString(sum[:]) + "  payload/bin/x\n"
	checksums := string(spkg["checksums.sha256"].body)
	if !strings.Contains(checksums, wantLine) {
		t.Errorf("checksums.sha256 missing rewritten-target line %q:\n%s", wantLine, checksums)
	}

	// Escaping relative target is a hard error for the package.
	escEntries := []testEntry{
		{name: "./usr/bin/bad", mode: 0o777, typeflag: tar.TypeSymlink, linkname: "../../../etc/passwd"},
	}
	escPath := writeDeb(t, dir, "escape.deb", buildDeb(t, testControl, nil, escEntries))
	if _, err := RepackOne(context.Background(), escPath, RepackOptions{
		License: "MIT", OutDir: filepath.Join(dir, "out2"),
	}); err == nil {
		t.Errorf("escaping symlink target: expected error, got nil")
	}
}

// TestFilenameTraversalRejected covers MUST-FIX 3: crafted Package/Version
// values that would escape -out are rejected before any file is written.
func TestFilenameTraversalRejected(t *testing.T) {
	skipIfNoZstd(t)
	dir := t.TempDir()
	outDir := filepath.Join(dir, "out", "sub")

	evilControls := []struct {
		name    string
		control string
	}{
		{"package traversal", "Package: ../../evil\nVersion: 1\nArchitecture: all\n"},
		{"package slash", "Package: a/b\nVersion: 1\nArchitecture: all\n"},
		{"package leading dot", "Package: .hidden\nVersion: 1\nArchitecture: all\n"},
		{"version traversal", "Package: hello\nVersion: ../../evil\nArchitecture: all\n"},
		{"version dotdot", "Package: hello\nVersion: 1..2\nArchitecture: all\n"},
		{"version leading dot", "Package: hello\nVersion: .1\nArchitecture: all\n"},
	}
	dataEntries := []testEntry{
		{name: "./usr/bin/hello", mode: 0o755, typeflag: tar.TypeReg, body: []byte("hi")},
	}
	for _, tc := range evilControls {
		t.Run(tc.name, func(t *testing.T) {
			debPath := writeDeb(t, dir, "evil.deb", buildDeb(t, tc.control, nil, dataEntries))
			if _, err := RepackOne(context.Background(), debPath, RepackOptions{
				License: "MIT", OutDir: outDir,
			}); err == nil {
				t.Fatalf("expected rejection of %s", tc.name)
			}
			// Nothing may have been written anywhere under dir (incl. the
			// locations a traversal filename would have escaped to).
			found := []string{}
			_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
				if err == nil && !info.IsDir() && strings.HasSuffix(p, ".spkg") {
					found = append(found, p)
				}
				return nil
			})
			if len(found) > 0 {
				t.Errorf("spkg written despite invalid identity: %v", found)
			}
			if _, err := os.Stat(filepath.Join(dir, "evil_1_all.spkg")); !os.IsNotExist(err) {
				t.Errorf("traversal target exists (stat err=%v)", err)
			}
		})
	}
}

// TestUnsupportedArchitecture covers the arch minor: only
// aarch64|arm64→arm64, x86_64|amd64→amd64 and all→all are accepted.
func TestUnsupportedArchitecture(t *testing.T) {
	dir := t.TempDir()
	for _, arch := range []string{"riscv64", "armhf", "i386"} {
		control := "Package: hello\nVersion: 1.0\nArchitecture: " + arch + "\n"
		debPath := writeDeb(t, dir, "arch.deb", buildDeb(t, control, nil, happyDataEntries()))
		_, err := RepackOne(context.Background(), debPath, RepackOptions{
			License: "MIT", OutDir: filepath.Join(dir, "out"),
		})
		if err == nil || !strings.Contains(err.Error(), "unsupported architecture") {
			t.Errorf("arch %s: want unsupported-architecture error, got %v", arch, err)
			continue
		}
	}
	// Accepted spellings still map correctly.
	for debArch, want := range map[string]string{
		"aarch64": "arm64", "arm64": "arm64", "x86_64": "amd64", "amd64": "amd64", "all": "all",
	} {
		got, err := debArchToGOArch(debArch)
		if err != nil || got != want {
			t.Errorf("debArchToGOArch(%q) = %q, %v; want %q", debArch, got, err, want)
		}
	}
}

func TestLicenseRefusalSpellings(t *testing.T) {
	for _, lic := range []string{
		"non free", "NotFree", "not free", "not-free", "NON-FREE", "Non-Free License", "proprietary", "Unlicensed",
	} {
		if err := validateLicense(lic); err == nil {
			t.Errorf("license %q: expected refusal", lic)
		}
	}
	for _, lic := range []string{"MIT", "Apache-2.0", "GPL-3.0-only", "BSD-3-Clause"} {
		if err := validateLicense(lic); err != nil {
			t.Errorf("license %q: unexpected refusal: %v", lic, err)
		}
	}
}

// TestArDeclaredSizeCaps covers the ar minor: a GNU long-name table (or BSD
// long name) declaring a huge size in a tiny file is rejected before any
// size-based allocation.
func TestArDeclaredSizeCaps(t *testing.T) {
	dir := t.TempDir()
	// Header-only archive: "//" member claiming 2 MiB (over the 1 MiB cap /
	// beyond the actual file).
	var buf bytes.Buffer
	buf.WriteString("!<arch>\n")
	hdr := make([]byte, 0, 60)
	hdr = append(hdr, []byte(padRight("//", 16))...)
	hdr = append(hdr, []byte(padRight("1700000000", 12))...)
	hdr = append(hdr, []byte(padRight("0", 6))...)
	hdr = append(hdr, []byte(padRight("0", 6))...)
	hdr = append(hdr, []byte(padRight("100644", 8))...)
	hdr = append(hdr, []byte(padRight(itoa(2<<20), 10))...)
	hdr = append(hdr, '`', '\n')
	buf.Write(hdr)
	buf.WriteString("tiny")
	p := writeDeb(t, dir, "huge.deb", buf.Bytes())
	if _, err := RepackOne(context.Background(), p, RepackOptions{
		License: "MIT", OutDir: filepath.Join(dir, "out"),
	}); err == nil {
		t.Errorf("oversized declared ar member: expected error, got nil")
	}
}
