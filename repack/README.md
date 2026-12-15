# repack — deb → spkg converter

`repack` converts Debian `.deb` packages into SPKG/2 `.spkg` files
(zstd-compressed tar, see [`../FORMAT.md`](../FORMAT.md)). It only reads
packages; it never executes maintainer scripts, which are copied verbatim
into `maintainer/<name>`.

Standard library only — the only external programs used (via `exec`) are
`zstd` (writing `.spkg`, and reading `data.tar.zst`) and `xz` (reading
`data.tar.xz`); gzip members are handled by `compress/gzip`.

## Requirements

- Go ≥ 1.20 to build
- `zstd` in `PATH` (required to write output)
- `xz` in `PATH` (only needed for `.deb`s whose data tar is xz-compressed)

```sh
go build -o repack .
```

## Usage

Single package:

```sh
repack -deb PIECE.deb -license MIT [-platform android|linux] -out DIR [-index index.json]
```

Batch (every `*.deb` in a directory; failures are reported per file and do
not stop the batch):

```sh
repack -batch DIR -license-map licenses.json -out DIR [-index index.json]
```

`licenses.json` maps **package name** → license identifier string, e.g.
`{"fastfetch": "MIT", "openssl": "Apache-2.0"}`. A `.deb` basename key is
also tolerated. If a package has no entry in the map, the single `-license`
flag (if given) is used as a fallback; otherwise that package fails.

Output files are named `<name>_<version>_<debian-arch>.spkg` (debian arch
as in the deb control file, e.g. `aarch64`). `-platform` defaults to
`android`.

With `-index`, the given `index.json` is loaded (or created fresh with
`format: 2`, `channel: "snowpkg"` if absent), each repacked package is
upserted (same name+version+GOARCH replaces the old entry), packages are
sorted by (name, version, architecture), and the file is rewritten
deterministically (2-space indent, trailing newline).

## License policy

`.spkg` packages may only carry free licenses. A license identifier is
**required** for every package: in single mode `-license` is mandatory; in
batch mode it comes from `-license-map` (or the `-license` fallback).
Licenses matching (case-insensitively) `non-free`, `proprietary`,
`unlicensed` or `unknown` are refused, as is a missing license. License
validation happens before any output is written.

## Determinism

The same input `.deb` always produces a byte-identical `.spkg`:

- tar entries sorted by full path, `mtime` 0, uid/gid 0, empty uname/gname
- modes sanitised (`& 0o777 &^ 0o002`; directories `0o755`)
- compressed with `zstd -19 -q -c` (single-threaded by default)

Payload paths are mapped like the Snowman deb converter: `usr/bin`,
`usr/sbin` and `usr/games` lose their `usr/` prefix (`payload/bin/...`),
everything else becomes `payload/<path>`. Absolute paths and paths escaping
the prefix with `..` are rejected. Symlinks stay symlinks (their checksum
is the SHA-256 of the target string); hardlinks are materialised when their
target was already emitted, otherwise conversion fails. Special files
(devices, FIFOs) are skipped with a warning count. The decompressed data
tar is capped at 512 MiB.

## Exit codes

| Code | Meaning |
|------|---------|
| 0 | all packages repacked |
| 1 | at least one package failed (batch continues; `error: <file>: <err>` lines on stderr, then a `repacked X, failed Y` summary) |
| 2 | usage error (missing flags/license, bad `-license-map`, …) |
