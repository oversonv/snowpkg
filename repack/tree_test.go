package main

import (
	"archive/tar"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestTarGzTreeModePreservesStructure(t *testing.T) {
	skipIfNoZstd(t)
	dir := t.TempDir()
	entries := []testEntry{
		{name: "go/", mode: 0o755, typeflag: tar.TypeDir},
		{name: "go/bin/", mode: 0o755, typeflag: tar.TypeDir},
		{name: "go/bin/go", mode: 0o755, typeflag: tar.TypeReg, body: []byte("go-bin")},
		{name: "go/bin/gofmt", mode: 0o755, typeflag: tar.TypeReg, body: []byte("gofmt-bin")},
		{name: "go/pkg/tool/linux_amd64/compile", mode: 0o755, typeflag: tar.TypeReg, body: []byte("compile")},
		{name: "go/src/fmt/print.go", mode: 0o644, typeflag: tar.TypeReg, body: []byte("package fmt")},
		{name: "go/VERSION", mode: 0o644, typeflag: tar.TypeReg, body: []byte("go1.27.5")},
		{name: "go/LICENSE", mode: 0o644, typeflag: tar.TypeReg, body: []byte("BSD")},
		{name: "go/api/go1.txt", mode: 0o644, typeflag: tar.TypeReg, body: []byte("api")},
	}
	p := filepath.Join(dir, "go.tar.gz")
	if err := os.WriteFile(p, makeTarGz(t, entries), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := RepackTarGz(context.Background(), p, RepackOptions{
		License: "BSD-3-Clause", OutDir: filepath.Join(dir, "out"),
		NameOverride: "golang", Version: "1.27.5", GOArch: "amd64", Platform: "linux", Tree: true,
	})
	if err != nil {
		t.Fatalf("RepackTarGz: %v", err)
	}
	spkg := readSpkg(t, res.Path)
	for _, want := range []string{
		"payload/bin/go", "payload/bin/gofmt",
		"payload/pkg/tool/linux_amd64/compile",
		"payload/src/fmt/print.go", "payload/VERSION", "payload/LICENSE", "payload/api/go1.txt",
	} {
		if _, ok := spkg[want]; !ok {
			t.Errorf("missing %q (have %v)", want, keys(spkg))
		}
	}
	for _, bad := range []string{"payload/bin/VERSION", "payload/bin/LICENSE", "payload/bin/api", "payload/go/bin/go"} {
		if _, ok := spkg[bad]; ok {
			t.Errorf("unexpected flattened path %q", bad)
		}
	}
	if len(res.Entrypoints) != 2 {
		t.Errorf("entrypoints = %v, want 2 bin entries", res.Entrypoints)
	}
	if res.Filename != "golang_1.27.5_amd64.spkg" {
		t.Errorf("filename = %q", res.Filename)
	}
}

func TestTarGzFlatModeUnchanged(t *testing.T) {
	skipIfNoZstd(t)
	dir := t.TempDir()
	entries := []testEntry{
		{name: "uvdir/", mode: 0o755, typeflag: tar.TypeDir},
		{name: "uvdir/uv", mode: 0o755, typeflag: tar.TypeReg, body: []byte("uv-bin")},
	}
	p := filepath.Join(dir, "uv.tar.gz")
	if err := os.WriteFile(p, makeTarGz(t, entries), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := RepackTarGz(context.Background(), p, RepackOptions{
		License: "Apache-2.0", OutDir: filepath.Join(dir, "out"),
		NameOverride: "uv", Version: "0.14.0", GOArch: "amd64", Platform: "linux",
	})
	if err != nil {
		t.Fatalf("RepackTarGz: %v", err)
	}
	spkg := readSpkg(t, res.Path)
	if _, ok := spkg["payload/bin/uv"]; !ok {
		t.Errorf("missing payload/bin/uv (have %v)", keys(spkg))
	}
}
