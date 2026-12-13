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
snowman channel install --name snowpkg --keyring snowpkg.gpg https://oversonv.github.io/snow-vscode/
snowman env search snowpkg#fastfetch
snowman env install snowpkg#fastfetch#latest
snowman env list
```

`snowpkg.gpg` in this repository is the channel signing public key
(fingerprint `76A4DEFDF813BE35`).

## Contents

- `index.json` + `index.json.sig` — signed channel index (format 2)
- `packages/*.spkg` — verified packages, SHA-256 in the index
- Serving branch: `gh-pages`

## License policy

Only free-licensed packages are published. Each index entry carries the
upstream license identifier; copyright notices and license texts ship
with the application (see the snow-vscode `NOTICE.md` and `licenses/`).
Maintainer scripts inside packages are executed by Snowman in the
package prefix; failures are reported as warnings.
