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
repack -targz PIECE.tar.gz -name NAME -version VER -arch amd64|arm64 -license LICENSE [-platform linux] [-tree] -out DIR [-index index.json]
```

Tarball mode strips the single top-level directory. By default root-level
files are mapped to `payload/bin/` (single-binary archives such as uv).
With `-tree`, the directory structure under the top level is preserved
verbatim (`payload/bin/...`, `payload/pkg/...`, root files at the payload
root), for full toolchain trees such as Go.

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
Licenses matching (case-insensitively, ignoring spaces/hyphens)
`nonfree`, `notfree`, `proprietary`, `unlicensed` or `unknown` are refused,
as is a missing license. License validation happens before any output is
written. Only the architectures `aarch64`/`arm64`, `x86_64`/`amd64` and
`all` are accepted; anything else is refused as unsupported.

## Determinism

The same input `.deb` always produces a byte-identical `.spkg`:

- tar entries sorted by full path, `mtime` 0, uid/gid 0, empty uname/gname
- modes sanitised (`& 0o777 &^ 0o002`; directories `0o755`)
- compressed with `zstd -19 -q -c -T1` (explicitly single-threaded)

Payload paths are mapped exactly like the Snowman deb converter
(`mapDebPayloadPath`): `usr/bin`, `usr/sbin` and `usr/games` (and root-level
`bin`/`sbin`/`games`) all fold into `payload/bin/...`, so sbin/games tools
are entrypoints; other `usr/*` paths become `payload/usr/*`; Android app
prefixes (`data/data/<app>/files/usr/`, `data/user/<u>/<app>/files/usr/`)
are stripped so no `payload/data/...` paths leak. Absolute paths and paths
escaping the prefix with `..` are rejected. Symlink targets are rewritten
the same way (absolute targets are mapped into the payload namespace and
relativised, relative targets are resolved against the link's deb
directory and mapped); a target that escapes the package root is rejected.
The checksum of a symlink is the SHA-256 of its *stored* (rewritten) target
string. Hardlinks are materialised when their target was already emitted,
otherwise conversion fails. Special files (devices, FIFOs) are skipped with
a warning count. The decompressed data tar is capped at 512 MiB. Package
name and version from the control file are validated against their allowed
charsets before the output filename is built, so a crafted `.deb` cannot
write outside `-out`.

## Exit codes

| Code | Meaning |
|------|---------|
| 0 | all packages repacked |
| 1 | at least one package failed (batch continues; `error: <file>: <err>` lines on stderr, then a `repacked X, failed Y` summary) |
| 2 | usage error (missing flags/license, bad `-license-map`, …) |
