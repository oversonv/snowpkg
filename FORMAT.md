# snowpkg package format v2 (SPKG/2)

A `.spkg` file is a zstd-compressed tar archive (magic `28 b5 2f fd`) with this layout:

```
format-version        text file containing exactly "SPKG/2"
package.toml          package metadata (TOML, [package] table)
checksums.sha256      "<sha256>  payload/<path>" lines for every payload file
maintainer/<name>     maintainer scripts, verbatim from the .deb control.tar
                      (any of preinst/postinst/prerm/postrm/config/triggers)
payload/<path>        package files, paths relative to the install prefix
                      (bin/..., lib/..., etc/..., share/...)
```

## package.toml

```toml
[package]
name = "fastfetch"
version = "1.8.0"
platform = "android"
architecture = "arm64"
license = "MIT"
dependencies = ["libc++", "openssl"]
entrypoints = ["payload/bin/fastfetch"]
maintainer_scripts = ["postinst"]
```

Rules:

- `name` — Debian package name (lowercase letters, digits, `+`, `-`, `.`).
- `version` — Debian version string.
- `platform` — `android` or `linux`.
- `architecture` — Go-style architecture (`arm64`, `amd64`) or `all`.
- `license` — upstream license identifier from the recipe
  (`MIT`, `GPL-3.0`, `Apache-2.0`, ...). `non-free` and proprietary
  licenses must never appear in this repository. The converter refuses
  such packages.
- `dependencies` — plain package names (no version relations in v1).
- `entrypoints` — payload binaries exposed as commands.
- `maintainer_scripts` — names of scripts under `maintainer/`, sorted.

## Payload paths

Payload paths are relative to the installation prefix. Absolute build-time
prefixes (`data/data/<app>/files/usr/`) are stripped by the converter, so
a package built for one application id installs cleanly into another
Bionic-style prefix. Symlinks are stored as symlinks.

## Determinism

Archives are built deterministically: entries sorted by path, `mtime` 0,
uid/gid 0, empty uname/gname, zstd level 19 single-threaded. The same
input .deb always produces byte-identical .spkg output.

## Checksums

`checksums.sha256` contains one `<hex>  payload/<path>` line per regular
payload file (symlinks are covered by their target string). Verifiers
must check every payload file against this list before use.

## Channel index

The channel root serves `index.json`:

```json
{
  "format": 2,
  "channel": "snowpkg",
  "packages": [
    {
      "name": "fastfetch",
      "version": "1.8.0",
      "architecture": "arm64",
      "license": "MIT",
      "filename": "packages/fastfetch_1.8.0_aarch64.spkg",
      "sha256": "…",
      "size": 1234567,
      "dependencies": ["openssl"],
      "entrypoints": ["payload/bin/fastfetch"],
      "maintainer_scripts": ["postinst"]
    }
  ]
}
```

`index.json.sig` is a detached PGP signature over the exact bytes of
`index.json`. Clients must verify the signature with the channel keyring
before trusting any package entry, and verify each downloaded package's
SHA-256 against the index.

## Maintainer scripts

Scripts are stored verbatim and **executed by the client** inside the
package prefix (`preinst install`, `postinst configure`, `prerm remove`,
`postrm remove`) with `PREFIX` pointing at the package payload root.
Execution failures are reported as warnings and do not abort the install,
matching the reality that many upstream scripts assume the original
Termux environment. `config` and `triggers` members are recorded for
visibility and are not executed in v1.
