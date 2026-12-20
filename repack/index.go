package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// Index is index.json: deterministic JSON, keys in struct order.
type Index struct {
	Format   int            `json:"format"`
	Channel  string         `json:"channel"`
	Packages []IndexPackage `json:"packages"`
}

// IndexPackage is one channel entry, fields per FORMAT.md.
type IndexPackage struct {
	Name         string `json:"name"`
	Version      string `json:"version"`
	Architecture string `json:"architecture"`
	// Platform is the GOOS (android/linux) the .spkg was built for,
	// mirroring package.toml. omitempty keeps legacy entries loaded
	// from an old index (no platform field) unchanged until repacked.
	Platform          string   `json:"platform,omitempty"`
	License           string   `json:"license"`
	Filename          string   `json:"filename"`
	SHA256            string   `json:"sha256"`
	Size              int64    `json:"size"`
	Dependencies      []string `json:"dependencies"`
	Entrypoints       []string `json:"entrypoints"`
	MaintainerScripts []string `json:"maintainer_scripts"`
}

// loadIndex reads index.json, or returns a fresh index if the file is absent
// (or contains just "{}"). Missing format/channel default to 2/"snowpkg".
func loadIndex(path string) (*Index, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &Index{Format: 2, Channel: "snowpkg", Packages: []IndexPackage{}}, nil
		}
		return nil, err
	}
	if len(data) == 0 {
		data = []byte("{}")
	}
	var idx Index
	if err := json.Unmarshal(data, &idx); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	normalizeIndex(&idx)
	return &idx, nil
}

func normalizeIndex(idx *Index) {
	if idx.Format == 0 {
		idx.Format = 2
	}
	if idx.Channel == "" {
		idx.Channel = "snowpkg"
	}
	if idx.Packages == nil {
		idx.Packages = []IndexPackage{}
	}
	for i := range idx.Packages {
		p := &idx.Packages[i]
		if p.Dependencies == nil {
			p.Dependencies = []string{}
		}
		if p.Entrypoints == nil {
			p.Entrypoints = []string{}
		}
		if p.MaintainerScripts == nil {
			p.MaintainerScripts = []string{}
		}
	}
}

// upsertIndex replaces the entry with the same (name, version, architecture,
// platform) or appends, then sorts packages by that key. Including platform
// lets android/arm64 and linux/arm64 entries coexist in one index.
// Migration: if no exact-platform entry exists but a legacy entry with the
// same (name, version, architecture) and no platform does, the new
// platformed entry replaces it (the legacy slot migrates to the first
// platformed build; other platforms then append).
func upsertIndex(idx *Index, entry IndexPackage) {
	normalizeIndex(idx)
	if entry.Dependencies == nil {
		entry.Dependencies = []string{}
	}
	if entry.Entrypoints == nil {
		entry.Entrypoints = []string{}
	}
	if entry.MaintainerScripts == nil {
		entry.MaintainerScripts = []string{}
	}
	legacy := -1
	for i, p := range idx.Packages {
		if p.Name == entry.Name && p.Version == entry.Version && p.Architecture == entry.Architecture {
			if p.Platform == entry.Platform {
				idx.Packages[i] = entry
				sortIndex(idx)
				return
			}
			if p.Platform == "" && legacy < 0 {
				legacy = i
			}
		}
	}
	if legacy >= 0 && entry.Platform != "" {
		idx.Packages[legacy] = entry
		sortIndex(idx)
		return
	}
	idx.Packages = append(idx.Packages, entry)
	sortIndex(idx)
}

func sortIndex(idx *Index) {
	sort.Slice(idx.Packages, func(i, j int) bool {
		a, b := idx.Packages[i], idx.Packages[j]
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		if a.Version != b.Version {
			return a.Version < b.Version
		}
		if a.Architecture != b.Architecture {
			return a.Architecture < b.Architecture
		}
		return a.Platform < b.Platform
	})
}

// writeIndex writes deterministic JSON (2-space indent, trailing newline)
// via a temp file + rename in the same directory.
func writeIndex(path string, idx *Index) error {
	normalizeIndex(idx)
	sortIndex(idx)
	data, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	tmp, err := os.CreateTemp(dir, ".tmp-index-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// indexEntryFor converts a RepackResult into an index entry.
func indexEntryFor(r *RepackResult) IndexPackage {
	return IndexPackage{
		Name:              r.Name,
		Version:           r.Version,
		Architecture:      r.GOArch,
		Platform:          r.Platform,
		License:           r.License,
		Filename:          "packages/" + r.Filename,
		SHA256:            r.SHA256,
		Size:              r.Size,
		Dependencies:      r.Dependencies,
		Entrypoints:       r.Entrypoints,
		MaintainerScripts: r.Scripts,
	}
}
