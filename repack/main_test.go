package main

import (
	"archive/tar"
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestArLongNameTable ensures a GNU "//" string-table member and a
// "/<offset>" long-name member before the real members parse correctly.
func TestArLongNameTable(t *testing.T) {
	dir := t.TempDir()
	controlEntries := []testEntry{{name: "./control", mode: 0o644, typeflag: tar.TypeReg, body: []byte(testControl)}}
	longName := "dummy-long-name-for-testing"
	var buf bytes.Buffer
	buf.WriteString("!<arch>\n")
	buf.Write(testArMemberRaw("//", []byte(longName+"/\n")))
	buf.Write(testArMemberRaw("/0", []byte("dummy payload\n")))
	buf.Write(testArMember("debian-binary", []byte("2.0\n")))
	buf.Write(testArMember("control.tar.gz", makeTarGz(t, controlEntries)))
	buf.Write(testArMember("data.tar.gz", makeTarGz(t, happyDataEntries())))
	debPath := writeDeb(t, dir, "longname.deb", buf.Bytes())

	if _, err := RepackOne(context.Background(), debPath, RepackOptions{
		License: "MIT", OutDir: filepath.Join(dir, "out"),
	}); err != nil {
		t.Fatalf("GNU long-name ar member not handled: %v", err)
	}
}

// testArMemberRaw writes an ar member with the exact name field given
// (no trailing-slash GNU short-name decoration).
func testArMemberRaw(name string, data []byte) []byte {
	hdr := make([]byte, 0, 60)
	hdr = append(hdr, []byte(padRight(name, 16))...)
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

// TestXZDataTar exercises the external xz decompressor path.
func TestXZDataTar(t *testing.T) {
	xzPath, err := exec.LookPath("xz")
	if err != nil {
		t.Skip("xz binary not available")
	}
	skipIfNoZstd(t)
	dir := t.TempDir()

	rawTar := makeTar(t, happyDataEntries())
	cmd := exec.Command(xzPath, "-c")
	cmd.Stdin = bytes.NewReader(rawTar)
	xzData, err := cmd.Output()
	if err != nil {
		t.Fatalf("xz -c: %v", err)
	}
	controlEntries := []testEntry{{name: "./control", mode: 0o644, typeflag: tar.TypeReg, body: []byte(testControl)}}
	var buf bytes.Buffer
	buf.WriteString("!<arch>\n")
	buf.Write(testArMember("debian-binary", []byte("2.0\n")))
	buf.Write(testArMember("control.tar.gz", makeTarGz(t, controlEntries)))
	buf.Write(testArMember("data.tar.xz", xzData))
	debPath := writeDeb(t, dir, "xz.deb", buf.Bytes())

	res, err := RepackOne(context.Background(), debPath, RepackOptions{
		License: "MIT", OutDir: filepath.Join(dir, "out"),
	})
	if err != nil {
		t.Fatalf("RepackOne xz: %v", err)
	}
	if _, ok := readSpkg(t, res.Path)["payload/bin/hello"]; !ok {
		t.Errorf("xz-converted spkg missing payload/bin/hello")
	}
}

func TestDebVersionOverride(t *testing.T) {
	skipIfNoZstd(t)
	dir := t.TempDir()
	debPath := writeDeb(t, dir, "hello.deb", buildDeb(t, testControl, nil, happyDataEntries()))
	outDir := filepath.Join(dir, "out")
	res, err := RepackOne(context.Background(), debPath, RepackOptions{
		License: "MIT", Platform: "android", OutDir: outDir, Version: "1.0",
	})
	if err != nil {
		t.Fatalf("RepackOne: %v", err)
	}
	if res.Version != "1.0" {
		t.Errorf("res.Version = %q, want 1.0", res.Version)
	}
	if res.Filename != "hello_1.0_aarch64.spkg" {
		t.Errorf("res.Filename = %q, want hello_1.0_aarch64.spkg", res.Filename)
	}
	if code := run([]string{"-deb", debPath, "-license", "MIT", "-version", "2.0", "-out", filepath.Join(dir, "out2")}); code != exitOK {
		t.Errorf("run -deb -version: exit %d, want %d", code, exitOK)
	}
	if _, err := os.Stat(filepath.Join(dir, "out2", "hello_2.0_aarch64.spkg")); err != nil {
		t.Errorf("override output missing: %v", err)
	}
	if code := run([]string{"-deb", debPath, "-license", "MIT", "-version", "1/2", "-out", outDir}); code != exitUsage {
		t.Errorf("run -deb -version 1/2: exit %d, want %d", code, exitUsage)
	}
	if code := run([]string{"-batch", dir, "-license", "MIT", "-version", "2.0", "-out", outDir}); code != exitUsage {
		t.Errorf("run -batch -version: exit %d, want %d", code, exitUsage)
	}
}

func TestRunExitCodes(t *testing.T) {
	skipIfNoZstd(t)
	dir := t.TempDir()
	debPath := writeDeb(t, dir, "hello.deb", buildDeb(t, testControl, nil, happyDataEntries()))
	outDir := filepath.Join(dir, "out")

	// Missing license in single mode is a usage error (2).
	if code := run([]string{"-deb", debPath, "-out", outDir}); code != exitUsage {
		t.Errorf("missing license: exit %d, want %d", code, exitUsage)
	}
	// Missing -out is a usage error.
	if code := run([]string{"-deb", debPath, "-license", "MIT"}); code != exitUsage {
		t.Errorf("missing -out: exit %d, want %d", code, exitUsage)
	}
	// Both -deb and -batch is a usage error.
	if code := run([]string{"-deb", debPath, "-batch", dir, "-license", "MIT", "-out", outDir}); code != exitUsage {
		t.Errorf("both modes: exit %d, want %d", code, exitUsage)
	}
	// Happy single run.
	if code := run([]string{"-deb", debPath, "-license", "MIT", "-out", outDir}); code != exitOK {
		t.Errorf("single happy: exit %d, want %d", code, exitOK)
	}
	// Non-free license is a package failure (1).
	if code := run([]string{"-deb", debPath, "-license", "non-free", "-out", outDir}); code != exitFail {
		t.Errorf("non-free: exit %d, want %d", code, exitFail)
	}

	// Batch: one good (via map), one bad deb; exit 1, good one repacked,
	// index updated with it.
	batchDir := filepath.Join(dir, "batch")
	if err := os.MkdirAll(batchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeDeb(t, batchDir, "hello.deb", buildDeb(t, testControl, nil, happyDataEntries()))
	writeDeb(t, batchDir, "broken.deb", []byte("not a deb at all........"))
	mapPath := writeDeb(t, dir, "licenses.json", []byte(`{"hello": "MIT"}`))
	indexPath := filepath.Join(dir, "index.json")
	batchOut := filepath.Join(dir, "batch-out")
	code := run([]string{"-batch", batchDir, "-license-map", mapPath, "-out", batchOut, "-index", indexPath})
	if code != exitFail {
		t.Errorf("batch with failure: exit %d, want %d", code, exitFail)
	}
	if _, err := os.Stat(filepath.Join(batchOut, "hello_1.0-1_aarch64.spkg")); err != nil {
		t.Errorf("batch good package missing: %v", err)
	}
	idx, err := loadIndex(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range idx.Packages {
		if p.Name == "hello" && strings.Contains(p.Filename, "hello_1.0-1_aarch64.spkg") {
			found = true
		}
	}
	if !found {
		t.Errorf("index missing hello entry: %+v", idx.Packages)
	}
}
