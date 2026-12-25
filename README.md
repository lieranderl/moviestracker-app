# Moviestracker

**English** · [Русский](README.ru.md)

[![CI](https://github.com/lieranderl/moviestracker-app/actions/workflows/ci.yml/badge.svg)](https://github.com/lieranderl/moviestracker-app/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/lieranderl/moviestracker-app?sort=semver)](https://github.com/lieranderl/moviestracker-app/releases/latest)
[![License: AGPL-3.0](https://img.shields.io/badge/license-AGPL--3.0-blue)](LICENSE)
[![OpenSSF Best Practices](https://www.bestpractices.dev/projects/16384/badge)](https://www.bestpractices.dev/projects/16384)

A self-hosted movie and TV catalog with built-in streaming. Find something to
watch, pick a source, and play it in the browser or on a TV. Moviestracker runs
its torrent engine, [seedpipe](https://github.com/lieranderl/seedpipe), for
you, needs no cloud account, and keeps the engine's address and keys out of its
pages.

- **Discover:** trending titles, search, trailers, cast, seasons and IMDb ratings.
- **Find sources:** filter by quality and HDR, then by tracker and voice.
- **Play anywhere:** direct streams, or HLS through GStreamer, which repackages MKV
  and converts AC3 and DTS audio for the browser. HEVC (H.265) video needs a
  browser that supports it. Playlists and share links work with VLC and smart TVs.
- **Share it at home:** local accounts for administrators and viewers, and a
  live dashboard of what is playing.
- **English and Russian:** the interface and TMDB metadata in either language.

> Moviestracker does not host, upload, seed or distribute any media. Use it
> only for content you have the right to access. This product uses the TMDB
> API but is not endorsed or certified by TMDB.

## Get it

| Where | Get |
| --- | --- |
| **macOS 13+** (Apple Silicon, Intel), menu bar app | [`Moviestracker-<version>.dmg`](https://github.com/lieranderl/moviestracker-app/releases/latest) |
| **Windows 10/11** x64 (preview), tray app | [`Moviestracker-Setup-<version>-x64.exe`](https://github.com/lieranderl/moviestracker-app/releases/latest) |
| **Linux, NAS, home server** (`amd64`, `arm64`) | [Docker image](#docker): `ghcr.io/lieranderl/moviestracker` |
| **Any browser**, cloud version | [moviestracker.net](https://moviestracker.net) |

### macOS and Windows

1. Install the app and open it. The installers are not signed yet, so the
   system asks you to confirm once.
2. Create the administrator account on the setup page that opens.

seedpipe is bundled. To play MKV in the browser, download GStreamer from
**Settings → Sources** (Mac and Windows); the Docker image already has it.

### Docker

Save [compose.yaml](compose.yaml) in a folder, then run:

```bash
docker compose up -d
docker compose logs moviestracker   # shows the one-time setup code
```

Open `http://<host>:8095`, enter the code and create the administrator. Data
lives in the `/data` volume. To update:

```bash
docker compose pull && docker compose up -d
```

### Upgrading from a version with TorrServer

Earlier versions streamed with TorrServer; now seedpipe is the only torrent
engine in the app and the image. On the first start after the upgrade:

- the torrents of the TorrServer Moviestracker ran come over to seedpipe once,
  with where each account stopped watching;
- if you used a TorrServer of your own (a saved address or `TORRSERVER_URL`),
  Moviestracker runs its own seedpipe instead and the dashboard warns that
  that TorrServer's torrents were not brought over: add them again;
- `MT_ENGINE`, `TORRSERVER_URL`, `TORRSERVER_USER`, `TORRSERVER_PASSWORD`,
  `MT_TORRSERVER_BIN`, `MT_TORRSERVER_LISTEN` and `MT_TORRSERVER_TLS_LISTEN`
  are ignored, with a warning;
- **Other apps** (ports 8090 and 8091 for TorrServe, Lampa and similar apps)
  is gone; Lampa connects to seedpipe with seedpipe's own plugin;
- stream links shared before stop working once: share them again;
- on Windows, where TorrServer carried its own GStreamer, MKV files play
  Direct only until you download GStreamer from **Settings → Sources**.

### Other devices at home

Open the address shown in the app menu (for example `http://192.168.1.20:8095`)
and sign in with an account.

### Web version

Sign in with Google at [moviestracker.net](https://moviestracker.net). Favourites
and settings are kept in your account. The web version runs no torrent server:
your browser talks to your own seedpipe directly, which must be at an `https://`
address or on the same computer (for example `http://localhost:7373`). To play
MKV in the browser, install GStreamer and start seedpipe 1.6 or newer with
`--web-hls`; the Streaming page has the commands. The web version no longer works
with TorrServer: add a seedpipe on the Streaming page, then remove the TorrServer
saved there.

### Verify a download

Each [release](https://github.com/lieranderl/moviestracker-app/releases/latest) includes `checksums.txt` and build attestations:

```bash
gh attestation verify Moviestracker-<version>.dmg -R lieranderl/moviestracker-app
gh attestation verify oci://ghcr.io/lieranderl/moviestracker:<version> -R lieranderl/moviestracker-app
```

## Privacy and data

The self-hosted app has no analytics or telemetry. It contacts only these services:

- **TMDB, JacRed and the IMDb rating service** see the titles you look up.
- **YouTube** serves trailers and their thumbnails to your browser.
- **BitTorrent peers** connect to seedpipe while you play something.
- **GitHub** is asked once a day for a newer release. Turn this off in
  **Settings → Updates**.
- **GStreamer's download site** (the Mac app) or **PyPI** (the Windows app) is
  used to download GStreamer, only when you ask for it.

| App | Where your data is kept |
| --- | --- |
| macOS | `~/Library/Application Support/moviestracker` |
| Windows | `%LOCALAPPDATA%\Moviestracker` |
| Docker | the `/data` volume |

The web version stores your data in Google Cloud Firestore under your Google
account ID: see its [privacy policy](https://moviestracker.net/privacy).

## Help and contributing

- **Bugs and ideas:** [open an issue](https://github.com/lieranderl/moviestracker-app/issues/new/choose).
- **Security problems:** report them privately, as [SECURITY.md](SECURITY.md) explains.
- **Code:** read [CONTRIBUTING.md](CONTRIBUTING.md) first.

## Technology

| Layer | Stack |
| --- | --- |
| Language | Go 1.27, standard library `net/http` (`ServeMux`) |
| Views | [Templ](https://templ.guide), type-safe components compiled to Go |
| Interactivity | [Datastar](https://data-star.dev) v1: server-driven state over SSE, no client framework |
| Styling | [Tailwind CSS](https://tailwindcss.com) v4, [DaisyUI](https://daisyui.com) v5 |
| Icons | Lucide, rendered server-side |
| Custom JS | Only where Datastar cannot: hls.js player (`frontend/player.js`), browser-side seedpipe calls for the web app (`frontend/torrent-server.js`, `frontend/seedpipe.js`), theme (`frontend/theme.js`) |
| Frontend build | Bun (CSS, JS bundles, icon generation) |
| Streaming | seedpipe (child process) with its HLS worker and GStreamer |
| Data sources | TMDB (metadata), JacRed (sources), IMDb rating service |
| Local storage | One owner-only JSON state file, replaced atomically |
| Cloud app | `cmd/web` on Cloud Run, Google sign-in, Firestore (`internal/store`, `internal/releases`) |
| Desktop shells | macOS menu bar app in Swift (`macos/`), Windows tray app in Go with `fyne.io/systray` (`cmd/tray`) |
| Packaging | Docker image (`linux/amd64`, `linux/arm64`, runs as uid 1000), macOS DMG, Windows installer |
| CI/CD | GitHub Actions: tests, linters, CodeQL, release with attestations |

## How it works

- The server renders HTML with Templ and keeps pages live by streaming
  HTML/signal patches over Server-Sent Events. Shared topics (`internal/live`)
  poll the torrent engine once per topic instead of once per viewer.
- Auth is local: bcrypt-hashed accounts, persisted sessions (only token hashes
  stored), login rate limiting, host allowlist against DNS rebinding, and a
  strict CSP.
- seedpipe runs as a managed child process, bound to `127.0.0.1` behind a
  generated token and restarted with backoff.
- Share links are HMAC-signed and expire after 7 days.
- The self-hosted app and the cloud web app render the same `internal/views`
  components and use the same player; only adapters (auth, storage, browser-side
  torrent server calls) differ.
- Interface text is English in code and translated at render time
  (`internal/i18n`); a test fails if a Russian translation is missing.

```
cmd/server   self-hosted app          internal/handlers, views   HTTP + Templ UI
cmd/tray     Windows tray app         internal/seedpipe          torrent engine
macos/       macOS menu bar app       internal/update            release check
cmd/web      cloud app (Cloud Run)    internal/tmdb, jacred      data sources
frontend/    player, theme, icons     internal/auth, store       accounts, Firestore
```

## Development

Requires Go 1.27, [Bun](https://bun.sh) and [Air](https://github.com/air-verse/air)
(for `make dev`). Templ, golangci-lint, staticcheck, gosec and govulncheck run
through `go tool`. Docker is needed only for the image.

```bash
make dev        # dev server with Air hot reload
make web-dev    # cloud web app on http://localhost:8080
make test       # lint, then frontend and Go race tests
make lint       # generated files, vet, staticcheck, golangci-lint, gofmt
make ci         # full pipeline: format, lint, templ, assets, tests, security, build
make build      # lint, then a self-contained binary at bin/server
```

`make firestore` starts the Firestore emulator for `make test-store`. All
settings and environment variables are in
[docs/CONFIGURATION.md](docs/CONFIGURATION.md); design notes in
[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md), [docs/DATASTAR.md](docs/DATASTAR.md),
[docs/TESTING.md](docs/TESTING.md) and [docs/MAINTAINING.md](docs/MAINTAINING.md).
Changes go through pull requests on a feature branch; `main` is protected and
squash-merged once CI passes. See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

[AGPL-3.0-only](LICENSE). See [NOTICE](NOTICE) for bundled software. seedpipe,
shipped with the apps and the Docker image, is a separate Apache-2.0 program with
its licenses included.
