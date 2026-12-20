# snowpkg

Package channel for [Snowman](https://github.com/oversonv/snowman) on
Bionic: signed index plus `.spkg` packages (own format, SPKG/2 —
see [FORMAT.md](FORMAT.md)).

This repository is the channel. Packages are built and published by CI;
nothing here needs to be built by end users.

## Use it

Snow VS Code ships with this channel configured by default. On a plain
Snowman install, add it manually:

```sh
snowman channel install --name snowpkg --keyring snowpkg.gpg https://oversonv.github.io/snowpkg
snowman env search snowpkg#fastfetch
snowman env install snowpkg#fastfetch#latest
snowman env list
```

`snowpkg.gpg` in this repository is the channel signing public key
(fingerprint `76A4DEFDF813BE35`). Place it at
`$PREFIX/share/snowman/snowpkg.gpg` on Android, or
`~/.local/share/snowman/snowpkg.gpg` on Linux — or pass
`--keyring <path>` to `channel install` instead.

## Contents

- `index.json` + `index.json.sig` — signed channel index (format 2)
- `packages/*.spkg` — verified packages, SHA-256 in the index
- Serving branch: `gh-pages`

## License policy

Only free-licensed packages are published. Each index entry carries the
upstream license identifier; copyright notices and license texts ship
with the application (see the snow-vscode `NOTICE.md` and `licenses/`).
License enforcement is publisher-side: the repacker refuses non-free or
missing licenses, while clients record the license from `package.toml`
and do not enforce it. Maintainer scripts inside packages are stored
verbatim for transparency/audit and are never executed by Snowman,
which installs declaratively.

## Publishing

Publishing is manual via the **Publish packages** workflow
(`.github/workflows/publish.yml`, `workflow_dispatch`) on GitHub:

- Inputs: `deb_urls` (required, multiline — one `.deb` URL per line),
  `license` (required, e.g. `MIT`; applied to every package in the batch) and
  `platform` (optional, `android` by default or `linux`; stamped into the
  repacked packages via the repacker's `-platform` flag).
- What it does: builds `repack/`, downloads the `.deb`s, batch-repacks
  them into `packages/` on the `gh-pages` branch, merges the results
  into `index.json`, detach-signs it as `index.json.sig` (armored PGP,
  matching the format already published), and pushes `gh-pages`.
- Required secret: `SNOWPKG_GPG_PRIVATE_KEY` — the armored channel
  signing private key, with no passphrase.
- Repacker exit semantics: successful packages are repacked, indexed,
  signed and published even if others fail, but the job is marked failed
  if any package failed (batch continues per-package; summary
  `repacked X, failed Y`). Fix the offending input and re-run.

## Building Python

CPython is built from source by the **Build Python** workflow
(`.github/workflows/build-python.yml`, `workflow_dispatch`):

- Input: `python_version` (default `3.15.2`). The tarball downloaded from
  python.org is verified against a pinned SHA-256 in the workflow
  (`EXPECTED_SHA256`, fail-closed) — dispatching any other version fails
  until the pin is updated for it.
- Targets (matrix): `linux-amd64` and `linux-arm64` (native builds,
  prefix `/usr`) and `android-arm64` (cross-built with Android NDK r27c —
  the version pinned by CPython 3.15.2's own `Platforms/Android` — prefix
  `/data/data/com.termux/files/usr`). Each target produces a
  `python3.15_<version>_<arch>.deb` which is repacked into a `.spkg` with
  license `PSF` (Python Software Foundation License): the built `.deb` and
  `.spkg` are uploaded as workflow artifacts
  (`python-<version>-<target>`).
- The generated `.deb` has no `Depends:` field: runtime libraries (libc,
  libssl, …) are assumed present on the target system.

Publishing Python is manual via the **Publish Python** workflow
(`.github/workflows/publish-python.yml`, `workflow_dispatch`):

- Inputs: `run_id` (a successful Build Python run) and `python_version`.
  It downloads that run's artifacts with `gh run download`, repacks each
  `.deb` with the repacker's `-name python` override (the `.deb` control
  name is `python3.15`, but the snowman spkg loader has no
  Provides/virtual-package support and checks the manifest name against
  the requested name), merges the results into `index.json` on
  `gh-pages`, signs it with `SNOWPKG_GPG_PRIVATE_KEY`, and pushes.
- Result: `snowman env install spkg#python#latest`.
- Platform handling: index entries carry a `platform` field
  (`android`/`linux`, from the repacker's `-platform` flag) and the
  snowman loader filters candidates by GOOS in addition to GOARCH, so
  android-arm64 and linux-arm64 (both GOARCH `arm64`) coexist in the
  index and each client selects its own build. Artifact filenames
  remain distinct (`python_<version>_aarch64.spkg` / `_arm64.spkg` /
  `_amd64.spkg`). Caveat: snowman binaries built before platform
  filtering see android-arm64 and linux-arm64 as conflicting duplicates
  and will fail to load the index on arm64 — update snowman first.
