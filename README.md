# snowpkg

Snowpkg package repository for Bionic / Snow VS Code: own package format,
signed channel index, and publishing tooling.

This repository has two planes:

- **`main` branch** — format specification, converter and publisher tools.
  This is the source you are reading.
- **`gh-pages` branch** — the published channel content served at
  <https://oversonv.github.io/snowpkg/>: `index.json`, its detached signature
  `index.json.sig`, and the `packages/*.spkg` files referenced by the index.

Snowman (https://github.com/oversonv/snowman) consumes this channel with:

```sh
snowman env install snowpkg#fastfetch#latest
```

## How packages are made

1. **Build the .deb** from a termux-packages recipe for the Bionic prefix
   (the existing Docker pipeline in the snow-vscode repository does this):

   ```sh
   ./build-package.sh -a aarch64 <name>
   ```

2. **Convert** the .deb into the snowpkg format:

   ```sh
   python3 tools/deb-to-snowpkg.py <name>_<version>_<arch>.deb packages/
   ```

   The converter strips the deb (ar + control.tar + data.tar), drops
   `data/data/<app>/files/usr/` from payload paths, writes `package.toml`
   (name, version, architecture, dependencies, entrypoints, license,
   maintainer scripts), embeds maintainer scripts verbatim under
   `maintainer/`, and writes `checksums.sha256` over the payload.

3. **Rebuild the index and publish:**

   ```sh
   python3 tools/build-index.py packages/ --sign-key <key-id>
   git checkout --orphan gh-pages   # or use the publish workflow
   # copy index.json, index.json.sig and packages/ here, commit, push
   ```

   The index lists every package with filename, SHA-256, size, license
   and dependencies. It is signed with a detached PGP signature
   (`index.json.sig`); Snowman verifies it with the channel keyring
   shipped in the Bionic bootstrap (`share/snowman/snowpkg.gpg`).

## License policy

Only free-licensed recipes are converted. The converter copies the
recipe's `TERMUX_PKG_LICENSE` into the package manifest and **refuses**
`non-free` and proprietary packages. Redistribution follows each upstream
license (MIT/BSD/Apache/GPL family): copyright notices and license texts
ship with the app (`NOTICE.md`, `licenses/`), and GPL source obligations
are met by the public recipe+patch trees (termux-packages recipes and the
snow-vscode `termux-build/patches/`). No per-author permission is needed
for compliant open-source redistribution.

See [FORMAT.md](FORMAT.md) for the package format specification.
