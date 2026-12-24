// Command repack converts Debian .deb packages to SPKG/2 .spkg files
// (see ../FORMAT.md). It never executes maintainer scripts.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	exitOK    = 0
	exitFail  = 1
	exitUsage = 2
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	fs := flag.NewFlagSet("repack", flag.ContinueOnError)
	debPath := fs.String("deb", "", "single .deb file to repack")
	tarPath := fs.String("targz", "", "single .tar.gz file to repack (requires -name, -version and -arch)")
	versionFlag := fs.String("version", "", "package version (tar.gz mode; optional override in single-.deb mode)")
	archFlag := fs.String("arch", "", "package architecture: amd64, arm64 or all (tar.gz mode only)")
	depsFlag := fs.String("dependencies", "", "comma-separated package dependencies (tar.gz mode only)")
	treeFlag := fs.Bool("tree", false, "preserve directory tree under top-level dir in tar.gz mode (tar.gz mode only)")
	batchDir := fs.String("batch", "", "directory of .deb files to repack (batch mode)")
	license := fs.String("license", "", "free license identifier applied to the package (fallback in batch mode)")
	licenseMapPath := fs.String("license-map", "", "JSON file mapping package name -> license (batch mode)")
	platform := fs.String("platform", "android", "platform: android or linux")
	nameOverride := fs.String("name", "", "override package name from .deb control (single-.deb mode only); required in tar.gz mode")
	outDir := fs.String("out", "", "output directory for .spkg files")
	indexPath := fs.String("index", "", "index.json to update with repacked packages")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Usage:\n")
		fmt.Fprintf(fs.Output(), "  repack -deb PIECE.deb -license MIT [-platform android|linux] [-name NAME] [-version VER] -out DIR [-index index.json]\n")
		fmt.Fprintf(fs.Output(), "  repack -targz PIECE.tar.gz -name NAME -version VER -arch amd64|arm64 -license LICENSE [-platform linux] [-dependencies a,b] [-tree] -out DIR [-index index.json]\n")
		fmt.Fprintf(fs.Output(), "  repack -batch DIR -license-map licenses.json -out DIR [-index index.json]\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "error: unexpected arguments: %v\n", fs.Args())
		return exitUsage
	}
	if *outDir == "" {
		fmt.Fprintln(os.Stderr, "error: missing required -out flag")
		fs.Usage()
		return exitUsage
	}
	if *platform != "android" && *platform != "linux" {
		fmt.Fprintf(os.Stderr, "error: invalid -platform %q (want android or linux)\n", *platform)
		return exitUsage
	}
	modes := 0
	for _, p := range []string{*debPath, *tarPath, *batchDir} {
		if p != "" {
			modes++
		}
	}
	if modes != 1 {
		fmt.Fprintln(os.Stderr, "error: exactly one of -deb, -targz or -batch is required")
		fs.Usage()
		return exitUsage
	}
	if *tarPath != "" {
		if *nameOverride == "" || *versionFlag == "" || *archFlag == "" {
			fmt.Fprintln(os.Stderr, "error: tar.gz mode requires -name, -version and -arch")
			fs.Usage()
			return exitUsage
		}
		if err := validateVersion(*versionFlag); err != nil {
			fmt.Fprintf(os.Stderr, "error: invalid -version: %v\n", err)
			return exitUsage
		}
		if *archFlag != "amd64" && *archFlag != "arm64" && *archFlag != "all" {
			fmt.Fprintf(os.Stderr, "error: invalid -arch %q (want amd64, arm64 or all)\n", *archFlag)
			return exitUsage
		}
	} else if (*versionFlag != "" && *debPath == "") || *archFlag != "" || *depsFlag != "" || *treeFlag {
		fmt.Fprintln(os.Stderr, "error: -arch, -dependencies and -tree are only valid with -targz; -version is only valid with -targz or a single -deb")
		return exitUsage
	}
	if *debPath != "" && *versionFlag != "" {
		if err := validateVersion(*versionFlag); err != nil {
			fmt.Fprintf(os.Stderr, "error: invalid -version: %v\n", err)
			return exitUsage
		}
	}
	if *debPath != "" && *licenseMapPath != "" {
		fmt.Fprintln(os.Stderr, "error: -license-map is only valid with -batch")
		return exitUsage
	}
	if *tarPath != "" && *licenseMapPath != "" {
		fmt.Fprintln(os.Stderr, "error: -license-map is only valid with -batch")
		return exitUsage
	}
	if *batchDir != "" && *nameOverride != "" {
		fmt.Fprintln(os.Stderr, "error: -name is only valid with -deb or -targz (single-package mode)")
		return exitUsage
	}
	if *nameOverride != "" {
		if err := validatePackageName(*nameOverride); err != nil {
			fmt.Fprintf(os.Stderr, "error: invalid -name: %v\n", err)
			return exitUsage
		}
	}
	if (*debPath != "" || *tarPath != "") && strings.TrimSpace(*license) == "" {
		fmt.Fprintln(os.Stderr, "error: missing required -license flag")
		fs.Usage()
		return exitUsage
	}
	if *batchDir != "" && *licenseMapPath == "" && strings.TrimSpace(*license) == "" {
		fmt.Fprintln(os.Stderr, "error: batch mode requires -license-map or -license")
		fs.Usage()
		return exitUsage
	}

	var licenseMap map[string]string
	if *licenseMapPath != "" {
		data, err := os.ReadFile(*licenseMapPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: reading -license-map: %v\n", err)
			return exitUsage
		}
		if err := json.Unmarshal(data, &licenseMap); err != nil {
			fmt.Fprintf(os.Stderr, "error: parsing -license-map: %v\n", err)
			return exitUsage
		}
		if licenseMap == nil {
			licenseMap = map[string]string{}
		}
	}

	var tarDeps []string
	if *depsFlag != "" {
		tarDeps = strings.Split(*depsFlag, ",")
	}
	opts := RepackOptions{
		License:      *license,
		LicenseMap:   licenseMap,
		Platform:     *platform,
		OutDir:       *outDir,
		NameOverride: *nameOverride,
		Version:      *versionFlag,
		GOArch:       *archFlag,
		Dependencies: tarDeps,
		Tree:         *treeFlag,
	}
	ctx := context.Background()

	var results []*RepackResult
	failed := 0
	repacked := 0

	if *tarPath != "" {
		res, err := RepackTarGz(ctx, *tarPath, opts)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %s: %v\n", *tarPath, err)
			return exitFail
		}
		repacked++
		results = append(results, res)
		reportWarnings(*tarPath, res)
		fmt.Printf("repacked %s -> %s\n", *tarPath, res.Path)
	} else if *debPath != "" {
		res, err := RepackOne(ctx, *debPath, opts)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %s: %v\n", *debPath, err)
			return exitFail
		}
		repacked++
		results = append(results, res)
		reportWarnings(*debPath, res)
		fmt.Printf("repacked %s -> %s\n", *debPath, res.Path)
	} else {
		entries, err := os.ReadDir(*batchDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: reading -batch dir: %v\n", err)
			return exitUsage
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".deb") {
				continue
			}
			path := filepath.Join(*batchDir, e.Name())
			res, err := RepackOne(ctx, path, opts)
			if err != nil {
				fmt.Fprintf(os.Stderr, "error: %s: %v\n", e.Name(), err)
				failed++
				continue
			}
			repacked++
			results = append(results, res)
			reportWarnings(e.Name(), res)
		}
		fmt.Printf("repacked %d, failed %d\n", repacked, failed)
	}

	if *indexPath != "" && len(results) > 0 {
		idx, err := loadIndex(*indexPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return exitFail
		}
		for _, res := range results {
			upsertIndex(idx, indexEntryFor(res))
		}
		if err := writeIndex(*indexPath, idx); err != nil {
			fmt.Fprintf(os.Stderr, "error: writing index: %v\n", err)
			return exitFail
		}
	}

	if failed > 0 {
		return exitFail
	}
	return exitOK
}

func reportWarnings(file string, res *RepackResult) {
	if res.Warnings > 0 {
		fmt.Fprintf(os.Stderr, "warning: %s: skipped %d special file(s) in data.tar\n", file, res.Warnings)
	}
}
