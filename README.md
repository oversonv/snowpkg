<p align="center">
  <img src="https://img.shields.io/badge/snowpkg-spkg%20channel-7c3aed?style=for-the-badge" alt="snowpkg — spkg channel">
  <img src="https://img.shields.io/badge/SPKG%2F2-format-00ADD8?style=for-the-badge" alt="SPKG/2 format">
  <img src="https://img.shields.io/badge/signed-index.json-format%202-2ea44f?style=for-the-badge" alt="Signed index.json, format 2">
</p>

<h1 align="center">❄️ snowpkg</h1>

<p align="center">
  The <code>spkg</code> channel repository for <a href="https://github.com/oversonv/snowman">Snowman</a>.<br>
  A signed <code>.spkg</code> package channel served via GitHub Pages.
</p>

<p align="center">
  <a href="#english">🇺🇸 English</a> · <a href="#русский">🇷🇺 Русский</a> ·
  <a href="FORMAT.md">Format SPKG/2</a> · <a href="https://oversonv.github.io/snowpkg/">Channel</a>
</p>

---

<a id="english"></a>
## 🇺🇸 English

This repository is the channel — not a package manager and not software to build.
Snowman reads it as the built-in channel named `spkg`: a signed index plus
`.spkg` packages (the SPKG/2 format, see [FORMAT.md](FORMAT.md)).

### Use

On a fresh Snowman install, `spkg` is already configured — no manual step is needed:

```sh
snowman env search spkg#python
snowman env install spkg#python#latest
snowman env list
```

`python` above is just an example package in the channel; package names are
written as `<channel>#<package>#<version|latest>`.

For a custom install, add the channel manually. The channel name is `spkg`:

```sh
snowman channel install --name spkg --format spkg --keyring "$PREFIX/share/snowman/snowpkg.gpg" https://oversonv.github.io/snowpkg
```

The signing public key is [`snowpkg.gpg`](snowpkg.gpg) in this repository
(fingerprint `76A4DEFDF813BE35`). Place it at
`$PREFIX/share/snowman/snowpkg.gpg` on Android, or
`~/.local/share/snowman/snowpkg.gpg` on Linux — or pass `--keyring <path>`
with the downloaded file instead. Snowman verifies `index.json` against this
key before trusting any package entry.

### Contents

| Path | Description |
|---|---|
| `index.json` + `index.json.sig` | Signed channel index, format 2 (served from the `gh-pages` branch) |
| `packages/*.spkg` | Packages; each entry carries its SHA-256 in the index |
| `snowpkg.gpg` | Channel signing public key, fingerprint `76A4DEFDF813BE35` |
| [FORMAT.md](FORMAT.md) | SPKG/2 package format |

### License & security

- Only free-software packages are published in this channel. Each index entry
  carries the upstream license identifier for its package.
- Package maintainer scripts are stored for transparency and are **never
  executed** — Snowman installs declaratively.

### Links

- [SPKG/2 format](FORMAT.md)
- [Signing key](snowpkg.gpg)
- [Channel (GitHub Pages)](https://oversonv.github.io/snowpkg/)
- [Snowman](https://github.com/oversonv/snowman)
- [Issues](https://github.com/oversonv/snowpkg/issues)

---

<a id="русский"></a>
## 🇷🇺 Русский

Этот репозиторий — канал, а не пакетный менеджер и не программа для сборки.
Snowman читает его как встроенный канал с именем `spkg`: подписанный индекс и
пакеты `.spkg` (формат SPKG/2, см. [FORMAT.md](FORMAT.md)).

### Использование

На свежей установке Snowman канал `spkg` уже настроен — вручную ничего
добавлять не нужно:

```sh
snowman env search spkg#python
snowman env install spkg#python#latest
snowman env list
```

`python` выше — просто пример пакета из канала; имена пакетов записываются как
`<канал>#<пакет>#<версия|latest>`.

Для пользовательской установки добавьте канал вручную. Имя канала — `spkg`:

```sh
snowman channel install --name spkg --format spkg --keyring "$PREFIX/share/snowman/snowpkg.gpg" https://oversonv.github.io/snowpkg
```

Публичный ключ подписи канала — [`snowpkg.gpg`](snowpkg.gpg) в этом репозитории
(отпечаток `76A4DEFDF813BE35`). Положите его в
`$PREFIX/share/snowman/snowpkg.gpg` на Android или в
`~/.local/share/snowman/snowpkg.gpg` на Linux — либо укажите скачанный файл
через `--keyring <path>`. Snowman проверяет `index.json` этим ключом, прежде
чем доверять записям пакетов.

### Содержимое

| Путь | Описание |
|---|---|
| `index.json` + `index.json.sig` | Подписанный индекс канала, формат 2 (отдаётся с ветки `gh-pages`) |
| `packages/*.spkg` | Пакеты; у каждой записи свой SHA-256 в индексе |
| `snowpkg.gpg` | Публичный ключ подписи канала, отпечаток `76A4DEFDF813BE35` |
| [FORMAT.md](FORMAT.md) | Формат пакета SPKG/2 |

### Лицензия и безопасность

- В этом канале публикуются только пакеты свободного ПО. У каждой записи
  индекса указан идентификатор лицензии исходного пакета.
- Maintainer-скрипты пакетов хранятся для прозрачности и **никогда не
  исполняются** — Snowman устанавливает пакеты декларативно.

### Ссылки

- [Формат SPKG/2](FORMAT.md)
- [Ключ подписи](snowpkg.gpg)
- [Канал (GitHub Pages)](https://oversonv.github.io/snowpkg/)
- [Snowman](https://github.com/oversonv/snowman)
- [Проблемы и предложения](https://github.com/oversonv/snowpkg/issues)
