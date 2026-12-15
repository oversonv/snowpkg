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

- Inputs: `deb_urls` (required, multiline — one `.deb` URL per line) and
  `license` (required, e.g. `MIT`; applied to every package in the batch).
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
