package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The index entry emitted for a repacked package must carry the
// platform (-platform value) so clients can distinguish e.g.
// android/arm64 from linux/arm64.
func TestIndexEntryIncludesPlatform(t *testing.T) {
	for _, platform := range []string{"android", "linux"} {
		entry := indexEntryFor(&RepackResult{
			Name: "python", Version: "3.15.2", GOArch: "arm64", Platform: platform,
			License: "PSF", Filename: "python_3.15.2_aarch64.spkg", SHA256: "abc", Size: 1,
		})
		if entry.Platform != platform {
			t.Fatalf("platform %q: entry.Platform = %q", platform, entry.Platform)
		}
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"platform":"`+platform+`"`) {
			t.Errorf("platform %q: marshaled entry lacks platform field: %s", platform, raw)
		}
	}
}

// android/arm64 and linux/arm64 entries for the same name+version
// coexist; re-upserting one platform replaces only that platform.
func TestUpsertIndexPlatformCoexistence(t *testing.T) {
	dir := t.TempDir()
	indexPath := filepath.Join(dir, "index.json")
	idx := &Index{Format: 2, Channel: "snowpkg", Packages: []IndexPackage{}}
	upsertIndex(idx, IndexPackage{Name: "python", Version: "3.15.2", Architecture: "arm64", Platform: "android", SHA256: "aaa"})
	upsertIndex(idx, IndexPackage{Name: "python", Version: "3.15.2", Architecture: "arm64", Platform: "linux", SHA256: "bbb"})
	if len(idx.Packages) != 2 {
		t.Fatalf("want 2 coexisting platform entries, got %+v", idx.Packages)
	}
	upsertIndex(idx, IndexPackage{Name: "python", Version: "3.15.2", Architecture: "arm64", Platform: "linux", SHA256: "ccc"})
	if len(idx.Packages) != 2 || idx.Packages[0].SHA256 != "aaa" || idx.Packages[1].SHA256 != "ccc" {
		t.Fatalf("same-platform upsert must replace only its entry: %+v", idx.Packages)
	}
	if err := writeIndex(indexPath, idx); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"platform": "android"`, `"platform": "linux"`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("written index lacks %s:\n%s", want, raw)
		}
	}
	// Round-trip: loading preserves platform.
	loaded, err := loadIndex(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Packages) != 2 || loaded.Packages[0].Platform != "android" || loaded.Packages[1].Platform != "linux" {
		t.Errorf("round-trip platforms lost: %+v", loaded.Packages)
	}
}

// A legacy entry without platform is migrated (replaced) by the first
// platformed upsert for its (name, version, architecture); the other
// platform then appends — no duplicates.
func TestUpsertIndexMigratesLegacyEntry(t *testing.T) {
	idx := &Index{Format: 2, Channel: "snowpkg", Packages: []IndexPackage{
		{Name: "python", Version: "3.15.2", Architecture: "arm64", SHA256: "legacy"},
		{Name: "python", Version: "3.15.2", Architecture: "amd64", SHA256: "legacy64"},
	}}
	upsertIndex(idx, IndexPackage{Name: "python", Version: "3.15.2", Architecture: "arm64", Platform: "android", SHA256: "aaa"})
	upsertIndex(idx, IndexPackage{Name: "python", Version: "3.15.2", Architecture: "arm64", Platform: "linux", SHA256: "bbb"})
	upsertIndex(idx, IndexPackage{Name: "python", Version: "3.15.2", Architecture: "amd64", Platform: "linux", SHA256: "ccc"})
	if len(idx.Packages) != 3 {
		t.Fatalf("want 3 entries after migration, got %+v", idx.Packages)
	}
	for _, p := range idx.Packages {
		if p.Platform == "" {
			t.Errorf("legacy entry survived migration: %+v", p)
		}
	}
	// Re-upserting linux/arm64 replaces only itself.
	upsertIndex(idx, IndexPackage{Name: "python", Version: "3.15.2", Architecture: "arm64", Platform: "linux", SHA256: "ddd"})
	linuxArm := -1
	for i, p := range idx.Packages {
		if p.Architecture == "arm64" && p.Platform == "linux" {
			linuxArm = i
		}
	}
	if len(idx.Packages) != 3 || linuxArm < 0 || idx.Packages[linuxArm].SHA256 != "ddd" {
		t.Fatalf("linux/arm64 upsert wrong: %+v", idx.Packages)
	}
}

// RepackOne stamps the -platform value onto the result (and hence the
// index entry), for both platforms.
func TestRepackResultCarriesPlatform(t *testing.T) {
	skipIfNoZstd(t)
	dir := t.TempDir()
	debPath := writeDeb(t, dir, "hello.deb", buildDeb(t, testControl, nil, happyDataEntries()))
	for _, platform := range []string{"android", "linux"} {
		res, err := RepackOne(context.Background(), debPath, RepackOptions{
			License: "MIT", Platform: platform, OutDir: filepath.Join(dir, "out-"+platform),
		})
		if err != nil {
			t.Fatalf("platform %s: RepackOne: %v", platform, err)
		}
		if res.Platform != platform {
			t.Errorf("platform %s: res.Platform = %q", platform, res.Platform)
		}
		if got := indexEntryFor(res).Platform; got != platform {
			t.Errorf("platform %s: index entry platform = %q", platform, got)
		}
	}
}
