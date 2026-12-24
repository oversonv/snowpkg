package main

import (
	"archive/tar"
	"compress/gzip"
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
	// NameOverride, when non-empty, replaces the .deb control Package
	// name in package.toml, the output filename and the index entry.
	// Used to publish the CPython builds (control name python3.15) as
	// `python`, the name snowman users install (spkg#python#latest);
	// the spkg loader has no Provides/virtual-package support, so the
	// manifest name itself must match the requested name.
	NameOverride string
	Version      string
	GOArch       string
	Dependencies []string
	Tree         bool
}

// RepackResult describes a produced .spkg.
type RepackResult struct {
	Name         string
	Version      string
	DebArch      string // as in deb control (aarch64/x86_64/all)
	GOArch       string // arm64/amd64/all
	Platform     string // GOOS stamped in package.toml: android or linux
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
// and must not be non-free/proprietary/unlicensed/unknown. Matching is
// case-insensitive and insensitive to spaces/hyphens/underscores, so
// spellings like "non free", "NotFree" and "not-free" are also refused.
func validateLicense(license string) error {
	lic := strings.TrimSpace(license)
	if lic == "" {
		return fmt.Errorf("missing license: a free license identifier is required (-license or license map)")
	}
	norm := strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\t', '-', '_':
			return -1
		}
		return r
	}, strings.ToLower(lic))
	for _, bad := range []string{"nonfree", "notfree", "proprietary", "unlicensed", "unknown"} {
		if strings.Contains(norm, bad) {
			return fmt.Errorf("refusing non-free or unknown license %q", license)
		}
	}
	return nil
}

// validatePackageName checks a Debian package name before it is used in an
// output filename: lowercase letters, digits, '+', '-', '.'; must start
// with a letter or digit. Anything else (notably '/' or "..") is rejected.
func validatePackageName(name string) error {
	if name == "" {
		return fmt.Errorf("invalid package name %q: empty", name)
	}
	for i, ch := range name {
		isAlnum := ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9'
		if i == 0 {
			if !isAlnum {
				return fmt.Errorf("invalid package name %q: must start with a lowercase letter or digit", name)
			}
			continue
		}
		if !isAlnum && ch != '+' && ch != '-' && ch != '.' {
			return fmt.Errorf("invalid package name %q: character %q not allowed", name, ch)
		}
	}
	return nil
}

// validateVersion checks a Debian version before it is used in an output
// filename: non-empty, no leading dot, no ".." sequence and no '/'; allowed
// charset is [0-9A-Za-z.+:~-].
func validateVersion(version string) error {
	if version == "" {
		return fmt.Errorf("invalid version %q: empty", version)
	}
	if strings.HasPrefix(version, ".") {
		return fmt.Errorf("invalid version %q: leading dot", version)
	}
	if strings.Contains(version, "..") || strings.Contains(version, "/") {
		return fmt.Errorf("invalid version %q: contains path separator or ..", version)
	}
	for _, ch := range version {
		ok := ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' ||
			ch == '.' || ch == '+' || ch == ':' || ch == '~' || ch == '-'
		if !ok {
			return fmt.Errorf("invalid version %q: character %q not allowed", version, ch)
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
// package.toml / index.json. Only the architectures FORMAT.md allows are
// accepted; anything else is an error.
func debArchToGOArch(debArch string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(debArch)) {
	case "aarch64", "arm64":
		return "arm64", nil
	case "x86_64", "amd64":
		return "amd64", nil
	case "all":
		return "all", nil
	default:
		return "", fmt.Errorf("unsupported architecture %q", debArch)
	}
}

// --- Payload path mapping -----------------------------------------------
//
// These functions are a faithful port of snowman's deb consumer mapping
// (snowman/internal/archive/deb/payload.go: normalizeDebPayloadPath,
// trimAndroidAppPrefix, isAndroidAppUsrRoot, mapDebPayloadPath,
// mapDebPayloadDirectoryPath, normalizeDebSymlinkTarget), so a .spkg
// produced here installs exactly as snowman would convert the same .deb.
// The one deliberate superset: payload paths with a leading slash that
// carry an Android app prefix ("/data/data/<app>/files/usr/...",
// "/data/user/<u>/<app>/files/usr/...") have the slash stripped and are
// then processed like their relative form; snowman rejects any leading
// slash. All other absolute paths are rejected.

// normalizePayloadPath ports snowman's normalizeDebPayloadPath. It returns
// "" (no error) for paths that clean to the package root ("." entries).
func normalizePayloadPath(raw string) (string, error) {
	if raw == "" || strings.Contains(raw, "\\") {
		return "", fmt.Errorf("unsafe absolute or empty Debian payload path %q", raw)
	}
	if strings.HasPrefix(raw, "/data/data/") || strings.HasPrefix(raw, "/data/user/") {
		raw = strings.TrimPrefix(raw, "/")
	} else if strings.HasPrefix(raw, "/") {
		return "", fmt.Errorf("unsafe absolute or empty Debian payload path %q", raw)
	}
	value := raw
	for strings.HasPrefix(value, "./") {
		value = strings.TrimPrefix(value, "./")
	}
	clean := path.Clean(value)
	if clean == "." || clean == "" {
		return "", nil
	}
	if clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return "", fmt.Errorf("Debian payload path escapes package root: %q", raw)
	}
	return clean, nil
}

// trimAndroidAppPrefix ports snowman's trimAndroidAppPrefix: strips
// "data/data/<app>/files/usr/" and "data/user/<u>/<app>/files/usr/".
func trimAndroidAppPrefix(raw string) (string, bool) {
	if strings.HasPrefix(raw, "data/data/") {
		rest := strings.TrimPrefix(raw, "data/data/")
		if idx := strings.Index(rest, "/files/usr/"); idx > 0 {
			return rest[idx+len("/files/usr/"):], true
		}
	}
	if strings.HasPrefix(raw, "data/user/") {
		rest := strings.TrimPrefix(raw, "data/user/")
		if slash := strings.IndexByte(rest, '/'); slash > 0 {
			appRest := rest[slash+1:]
			if idx := strings.Index(appRest, "/files/usr/"); idx > 0 {
				return appRest[idx+len("/files/usr/"):], true
			}
		}
	}
	return raw, false
}

func isAndroidAppUsrRoot(raw string) bool {
	if strings.HasPrefix(raw, "data/data/") && strings.HasSuffix(raw, "/files/usr") {
		return strings.Count(raw, "/") == 4
	}
	if strings.HasPrefix(raw, "data/user/") && strings.HasSuffix(raw, "/files/usr") {
		return strings.Count(raw, "/") == 5
	}
	return false
}

func isAndroidAppPrefixDir(raw string) bool {
	if raw == "usr" {
		return true
	}
	parts := strings.Split(raw, "/")
	if len(parts) == 0 || parts[0] != "data" {
		return false
	}
	if len(parts) == 1 {
		return true
	}
	switch parts[1] {
	case "data":
		// data/data, data/data/<app>, data/data/<app>/files, data/data/<app>/files/usr
		if len(parts) <= 3 {
			return true
		}
		if len(parts) == 4 && parts[3] == "files" {
			return true
		}
		if len(parts) == 5 && parts[3] == "files" && parts[4] == "usr" {
			return true
		}
	case "user":
		// data/user, data/user/<u>, data/user/<u>/<app>, data/user/<u>/<app>/files, data/user/<u>/<app>/files/usr
		if len(parts) <= 4 {
			return true
		}
		if len(parts) == 5 && parts[4] == "files" {
			return true
		}
		if len(parts) == 6 && parts[4] == "files" && parts[5] == "usr" {
			return true
		}
	}
	return false
}

// mapNormalizedPayloadPath strips Android app prefixes and leading "usr/"
// so SPKG/2 payload paths are always prefix-relative (payload/bin, payload/lib,
// payload/share, payload/etc, ...). raw must already be normalized and non-empty.
func mapNormalizedPayloadPath(raw string) (string, error) {
	value, _ := trimAndroidAppPrefix(raw)
	if strings.HasPrefix(value, "usr/") {
		value = strings.TrimPrefix(value, "usr/")
	}
	if value == "" || value == "." || value == ".." || strings.HasPrefix(value, "../") {
		return "", fmt.Errorf("invalid Debian payload path %q", raw)
	}
	parts := strings.Split(value, "/")
	switch parts[0] {
	case "bin", "sbin", "games":
		// sbin and games fold into payload/bin so every binary tool is
		// reachable as an entrypoint. A bin/foo vs sbin/foo collision is a
		// fatal duplicate-path error in readPayload, never a silent overwrite.
		remaining := strings.TrimPrefix(value, parts[0])
		remaining = strings.TrimPrefix(remaining, "/")
		if remaining == "" {
			return "", fmt.Errorf("invalid Debian binary payload path %q", raw)
		}
		return "payload/bin/" + remaining, nil
	}
	return "payload/" + path.Clean(value), nil
}

// mapPayloadDirectoryPath maps special directory entries into the
// prefix-relative payload layout.
func mapPayloadDirectoryPath(raw string) (string, bool) {
	if isAndroidAppUsrRoot(raw) {
		return "payload", true
	}
	value, _ := trimAndroidAppPrefix(raw)
	if strings.HasPrefix(value, "usr/") {
		value = strings.TrimPrefix(value, "usr/")
	}
	switch value {
	case "bin", "sbin", "games":
		return "payload/bin", true
	default:
		return "", false
	}
}

// mapPayloadPath maps a raw data-tar path to its payload path: normalize,
// then map. Used for hardlink targets and tests; readPayload uses the
// split form so it can apply directory mapping.
func mapPayloadPath(in string) (string, error) {
	normalized, err := normalizePayloadPath(in)
	if err != nil {
		return "", err
	}
	if normalized == "" {
		return "", fmt.Errorf("empty payload path %q", in)
	}
	return mapNormalizedPayloadPath(normalized)
}

// safeArchivePath ports snowman's platform.SafeArchivePath.
func safeArchivePath(name string) bool {
	if name == "" || strings.Contains(name, "\\") || strings.HasPrefix(name, "/") ||
		strings.HasPrefix(name, "../") || name == ".." {
		return false
	}
	clean := path.Clean(name)
	return clean == name && !strings.HasPrefix(clean, "../")
}

// safeSymlinkTarget ports snowman's platform.SafeSymlinkTarget.
func safeSymlinkTarget(linkName, target string) bool {
	if target == "" || strings.Contains(target, "\\") || strings.HasPrefix(target, "/") {
		return false
	}
	resolved := path.Clean(path.Join(path.Dir(linkName), target))
	return resolved != "." && resolved != ".." && !strings.HasPrefix(resolved, "../") && safeArchivePath(resolved)
}

// normalizeSymlinkTarget ports snowman's normalizeDebSymlinkTarget:
// absolute targets are mapped into the payload namespace, relative targets
// are resolved against the link's original (deb) directory and mapped; the
// mapped target is then relativised against the link's stored location.
// StoredName is the payload path of the link; originalName its normalized
// deb path. The result is always relative and resolves inside payload/.
func normalizeSymlinkTarget(storedName, originalName, rawTarget string) (string, error) {
	var mappedTarget string
	if strings.HasPrefix(rawTarget, "/") {
		if strings.Contains(rawTarget, "\\") {
			return "", fmt.Errorf("invalid symlink target")
		}
		trimmed := strings.TrimPrefix(path.Clean(rawTarget), "/")
		if trimmed == "" || trimmed == "." {
			return "", fmt.Errorf("invalid symlink target")
		}
		target, err := mapPayloadPath(trimmed)
		if err != nil {
			return "", err
		}
		mappedTarget = target
	} else {
		if strings.Contains(rawTarget, "\\") || rawTarget == "" {
			return "", fmt.Errorf("invalid symlink target")
		}
		resolved := path.Clean(path.Join(path.Dir(originalName), rawTarget))
		normalized, err := normalizePayloadPath(resolved)
		if err != nil || normalized == "" {
			return "", fmt.Errorf("relative symlink target escapes package root")
		}
		mappedTarget, err = mapNormalizedPayloadPath(normalized)
		if err != nil {
			return "", err
		}
	}
	relative, err := filepath.Rel(filepath.FromSlash(path.Dir(storedName)), filepath.FromSlash(mappedTarget))
	if err != nil {
		return "", err
	}
	return filepath.ToSlash(relative), nil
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
	return readPayloadMode(r, false, false)
}

func transformTarTreeName(name string, isDir bool) (string, bool) {
	parts := strings.Split(name, "/")
	if len(parts) == 1 {
		if isDir {
			return "", true
		}
		return parts[0], false
	}
	rest := strings.Join(parts[1:], "/")
	if rest == "" {
		return "", true
	}
	return rest, false
}

func transformTarGzName(name string, isDir bool) (string, bool) {
	parts := strings.Split(name, "/")
	var rest string
	if len(parts) == 1 {
		if isDir {
			return "", true
		}
		rest = parts[0]
	} else {
		rest = strings.Join(parts[1:], "/")
	}
	if rest == "" {
		return "", true
	}
	if isDir && !strings.Contains(rest, "/") {
		return rest, false
	}
	if !strings.Contains(rest, "/") {
		base := strings.ToUpper(rest)
		if strings.HasPrefix(base, "LICENSE") || strings.HasPrefix(base, "COPYING") {
			return "", true
		}
		return "bin/" + rest, false
	}
	return rest, false
}

func readPayloadMode(r io.Reader, tarMode bool, treeMode bool) (items []payloadItem, warnings int, err error) {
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
		name, err := normalizePayloadPath(hdr.Name)
		if err != nil {
			return nil, warnings, err
		}
		if name == "" {
			continue
		}
		if tarMode {
			var mapped string
			var skip bool
			if treeMode {
				mapped, skip = transformTarTreeName(name, hdr.Typeflag == tar.TypeDir)
			} else {
				mapped, skip = transformTarGzName(name, hdr.Typeflag == tar.TypeDir)
			}
			if skip {
				_, _ = io.Copy(io.Discard, tr)
				continue
			}
			name = mapped
		}
		// Directories: skip Debian "usr/" and Android app prefix wrapper
		// directories so empty payload/data/data/... or payload/usr/ trees
		// are never emitted; fold bin/sbin/games into payload/bin.
		var payloadPath string
		if hdr.Typeflag == tar.TypeDir {
			if !tarMode && isAndroidAppPrefixDir(name) {
				continue
			}
			if dirPath, ok := mapPayloadDirectoryPath(name); ok {
				payloadPath = dirPath
			} else {
				payloadPath, err = mapNormalizedPayloadPath(name)
				if err != nil {
					return nil, warnings, err
				}
			}
		} else {
			payloadPath, err = mapNormalizedPayloadPath(name)
			if err != nil {
				return nil, warnings, err
			}
		}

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
			target, targetErr := normalizeSymlinkTarget(payloadPath, name, hdr.Linkname)
			if targetErr != nil || !safeSymlinkTarget(payloadPath, target) {
				return nil, warnings, fmt.Errorf("unsafe symlink %q -> %q", payloadPath, hdr.Linkname)
			}
			if err := add(payloadItem{tarName: payloadPath, mode: 0o777, typeflag: tar.TypeSymlink, linkname: target}); err != nil {
				return nil, warnings, err
			}
		case tar.TypeLink:
			linkName := hdr.Linkname
			if tarMode {
				normalized, nerr := normalizePayloadPath(linkName)
				if nerr != nil {
					return nil, warnings, fmt.Errorf("hardlink %q: %w", name, nerr)
				}
				var transformed string
				var skip bool
				if treeMode {
					transformed, skip = transformTarTreeName(normalized, false)
				} else {
					transformed, skip = transformTarGzName(normalized, false)
				}
				if skip {
					return nil, warnings, fmt.Errorf("hardlink %q target %q not yet emitted", name, hdr.Linkname)
				}
				linkName = transformed
			}
			target, err := mapPayloadPath(linkName)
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
	if opts.NameOverride != "" {
		name = strings.TrimSpace(opts.NameOverride)
	}
	version := strings.TrimSpace(deb.control["version"])
	if opts.Version != "" {
		version = strings.TrimSpace(opts.Version)
	}
	debArch := strings.TrimSpace(deb.control["architecture"])
	// Validate identity fields before they can reach an output filename:
	// a crafted Package/Version must never escape the output directory.
	if err := validatePackageName(name); err != nil {
		return nil, err
	}
	if err := validateVersion(version); err != nil {
		return nil, err
	}
	goarch, err := debArchToGOArch(debArch)
	if err != nil {
		return nil, err
	}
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

	return writePackage(ctx, opts, platform, name, version, debArch, goarch, license, deps, deb.scripts, scripts, items, warnings)
}

func writePackage(ctx context.Context, opts RepackOptions, platform, name, version, debArch, goarch, license string, deps []string, scriptsData map[string][]byte, scripts []string, items []payloadItem, warnings int) (*RepackResult, error) {
	entrypoints := []string{}
	for _, it := range items {
		if (it.typeflag == tar.TypeReg || it.typeflag == tar.TypeSymlink) && strings.HasPrefix(it.tarName, "payload/bin/") {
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
			name: "maintainer/" + s, mode: 0o755, typeflag: tar.TypeReg, data: scriptsData[s],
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
	if filepath.Base(filename) != filename {
		return nil, fmt.Errorf("invalid output filename %q", filename)
	}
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
		Name: name, Version: version, DebArch: debArch, GOArch: goarch, Platform: platform,
		License: license, Filename: filename, Path: outPath,
		SHA256: hex.EncodeToString(h.Sum(nil)), Size: size,
		Dependencies: deps, Entrypoints: entrypoints, Scripts: scripts,
		Warnings: warnings,
	}, nil
}

func RepackTarGz(ctx context.Context, tarPath string, opts RepackOptions) (*RepackResult, error) {
	platform := opts.Platform
	if platform == "" {
		platform = "linux"
	}
	if platform != "android" && platform != "linux" {
		return nil, fmt.Errorf("invalid platform %q (want android or linux)", platform)
	}
	if opts.OutDir == "" {
		return nil, fmt.Errorf("missing output directory (-out)")
	}
	name := strings.TrimSpace(opts.NameOverride)
	if err := validatePackageName(name); err != nil {
		return nil, err
	}
	version := strings.TrimSpace(opts.Version)
	if err := validateVersion(version); err != nil {
		return nil, err
	}
	goarch := strings.TrimSpace(opts.GOArch)
	if goarch != "amd64" && goarch != "arm64" && goarch != "all" {
		return nil, fmt.Errorf("invalid architecture %q (want amd64, arm64 or all)", goarch)
	}
	license := strings.TrimSpace(opts.License)
	if err := validateLicense(license); err != nil {
		return nil, err
	}
	deps := []string{}
	for _, d := range opts.Dependencies {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		if err := validatePackageName(d); err != nil {
			return nil, err
		}
		deps = append(deps, d)
	}
	f, err := os.Open(tarPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", tarPath, err)
	}
	items, warnings, err := readPayloadMode(gz, true, opts.Tree)
	closeErr := gz.Close()
	if err != nil {
		return nil, fmt.Errorf("%s: tar.gz: %w", tarPath, err)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("%s: decompressing tar.gz: %w", tarPath, closeErr)
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("%s: no payload files", tarPath)
	}
	return writePackage(ctx, opts, platform, name, version, goarch, goarch, license, deps, map[string][]byte{}, []string{}, items, warnings)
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
// `zstd -19 -q -c -T1` (explicitly single-threaded). Output goes to a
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

	cmd := exec.CommandContext(ctx, zstdPath, "-19", "-q", "-c", "-T1")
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
