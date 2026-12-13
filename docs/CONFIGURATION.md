# Configuration and reference

Most people never need this page: Moviestracker is set up in the browser
(Settings → Sources) and keeps everything in its data folder. This page is
for running it from source, on a server, or in a container.

## Pages and who can open them

| Route | Access | What it shows |
| --- | --- | --- |
| `/setup` | first run only | Disclaimer and the administrator account; every other page redirects here until it exists |
| `/login` | public | Disclaimer (accepted once per browser, versioned cookie), then sign-in with a local account |
| `/settings/sources` | admin | TMDB key (releases work out of the box with a shared key; add your own any time, with a how-to guide), JacRed instance, TorrServer (managed or existing), IMDb ratings; each is checked before it is saved |
| `/settings/{engine,streaming,storage,network,sharing,gstreamer,security}` | admin | TorrServer's settings grouped by topic, GStreamer settings, and cancelling shared links |
| `/settings/updates` | admin | This version, a newer release if GitHub has one (the DMG or installer to download, or the `docker pull` for the image), and the switch for the daily check |
| `/settings/users` | admin | Accounts: add viewers or administrators, reset passwords (signs that person out), change roles, delete; the last administrator stays |
| `/dashboard` | signed in | Live overview: what plays now, in Moviestracker and in other apps (and on which device), torrent totals with sparklines and each active torrent, engine, storage, system and source health |
| `/movies` | signed in | Home: trending billboard (dots pick the slide); a category bar that starts with "Help me choose" when TMDB details are set; then the user's own rows: Up next (unfinished files, then followed series with an episode this week), Recently added torrents, and one recommendation row of up to 20 titles mixing TMDB picks for the three titles the user watched last ("more like this" picks first, saved titles when fewer were watched) (each row hidden while empty); then a Movies rail (Trending / In theaters / Top rated) and a Series rail (Trending / Popular / Top rated), plus a Releases rail (Latest / HDR10 / Dolby Vision) in the web app; tabs pick the list shown, the lists after Trending stream in after the page, and each has an All link; a category bar that sticks under the navbar jumps to each rail and lights up the one in view, and a button returns to the top |
| `/browse/{list}` | signed in | A home rail whole: a poster grid (2–5 columns), 20 titles at a time as the page scrolls; trending lists switch between this week and today (`?window=day`); the category bar has home's groups (Movies, Series, and Releases in the web app), and tabs under the heading switch between the group's lists (Popular movies is a Movies tab here) |
| `/movie/{id}`, `/tv/{id}` | signed in | Title pages: hero, credits, seasons & episodes (TV), JacRed sources (quality and HDR picked before searching; tracker and voice filters), trailers, recommendations |
| `/person/{id}` | signed in | Biography, known-for rail, movie/TV filmography |
| `/search?q=` | signed in | Live multi-search across movies, TV and people; trending discovery when blank |
| `/torrents` | signed in | TorrServer torrent manager and player (in the web app, once the picked TorrServer answers, the page opens on its torrents under a one-line bar; its Servers and Settings buttons unfold the server list, where a saved server's name, address and login can be edited, connection details and settings; Direct or HLS per file, Play all and a playlist for torrents of several videos); Add Torrents takes magnet, http(s) `.torrent` and `torrs://` links, info-hashes and `.torrent` files |
| `/s/<token>/…` | anyone with the link | Signed 7-day stream links for VLC, TVs and `.m3u` playlists; one file each |

`/` sends signed-in users to `/movies` and everyone else to `/login`.

**Languages.** The interface is in English or Russian. A browser gets the language it prefers (`Accept-Language`) until someone picks one from the language menu in the navbar, which is remembered for that browser (`mt_lang` cookie, a year). TMDB titles, overviews, genres, logos and trailers come in the same language (`language=ru-RU`), each language cached on its own; a Russian page falls back to the English overview, tagline or biography when TMDB has no Russian one, and to English logos and trailers. JacRed searches with the original title first, as before.

**New releases.** Once a day Moviestracker asks GitHub for its latest stable release (`api.github.com`, with an ETag, so an unchanged answer is not sent again). When one is newer, administrators see it in the navbar and Settings → Updates, and the menu bar and tray apps offer **Download Moviestracker vX.Y.Z…**. Nothing is downloaded or installed by itself: the Mac DMG and the Windows installer install over the running version and keep accounts and settings; the image is updated with `docker compose pull && docker compose up -d`. TorrServer and GStreamer come with the release they were tested with. The request carries nothing about the install, its accounts or what plays; like any web request, GitHub sees the internet address it comes from. Turn the check off in Settings → Updates. Development builds never check.

## Environment variables

Everything is set in the browser under Settings → Sources and kept in the data directory. Environment variables (also read from `.env`):

| Variable | Default | Purpose |
| --- | --- | --- |
| `MT_LISTEN` | `:8095` | Listen address; the default serves every network interface so TVs and phones can connect |
| `MT_DATA_DIR` | `moviestracker` in the user config directory | Where accounts, sessions and sources are kept (the Mac app sets `~/Library/Application Support/moviestracker`, the Windows tray app `%LOCALAPPDATA%\Moviestracker`) |
| `MT_TORRSERVER_LISTEN` | `:8090` | Where TorrServer apps (TorrServe, Lampa) connect over HTTP once **Settings → Other apps** is on; nothing listens there until then |
| `MT_TORRSERVER_TLS_LISTEN` | `:8091` | The same over HTTPS, with TorrServer's certificate (**Settings → HTTPS**); the only way in from the internet |
| `MT_LAN_ADDRESS` | *(empty: found)* | The address TVs and phones use to reach this machine, put in links made while Moviestracker is opened as `localhost`; `off` keeps `localhost` (the Docker image's default) |
| `MT_HOSTNAMES` | *(empty)* | Extra hostnames to answer to (comma-separated) besides IP addresses, `localhost` and `<hostname>.local` |
| `MT_SECURE_COOKIES` | `false` | Secure cookies and HSTS, for HTTPS setups |
| `MT_TORRSERVER_BIN` | *(empty)* | TorrServer program for managed mode; otherwise `torrserver` (`torrserver.exe` on Windows) next to Moviestracker or `<data dir>/engine/bin/torrserver` |
| `MT_GSTREAMER_SCRIPT` | *(empty)* | macOS: the GStreamer install script for development runs; the app uses the one in its bundle |
| `TMDB_API_KEY`, `JACRED_URL`, `JACRED_APIKEY`, `IMDB_SERVICE_URL`, `TORRSERVER_URL` | *(empty)* | Override the matching Sources setting and make it read-only |
| `TORRSERVER_USER`, `TORRSERVER_PASSWORD` | *(empty)* | Login for an existing TorrServer started with `--httpauth` (also settable in Sources) |
| `MT_ENGINE` | *(empty)* | `torrserver` or `seedpipe`: fixes the torrent engine (otherwise chosen in Sources, even when `TORRSERVER_URL` or `SEEDPIPE_URL` fixes an address; TorrServer until then) |
| `MT_SEEDPIPE_BIN` | *(empty)* | seedpipe program for managed mode; otherwise `seedpipe` (`seedpipe.exe` on Windows) next to Moviestracker or `<data dir>/seedpipe/bin/seedpipe` |
| `SEEDPIPE_URL`, `SEEDPIPE_TOKEN` | *(empty)* | An existing seedpipe and its token; fixes the seedpipe address in Sources, where **Use seedpipe** still switches to it. A seedpipe on another machine must run with `--lan-control` and a `--token` |
| `TRUSTED_PROXY_CIDRS` | *(empty)* | Comma-separated trusted reverse proxy CIDRs (e.g. `127.0.0.1/32`) |

## External services

**TMDB key.** Releases carry a shared TMDB key, so search works right after setup; it is never shown in the pages. Every install shares it, so: should TMDB disable it (for example because someone misuses it), search stops until an update ships a new one; TMDB sees the requests as Moviestracker's; and busy moments elsewhere can slow it. A free key of your own (Settings → Sources) avoids all of that, and **Use the shared key instead** goes back. The key is built in by `scripts/macapp.sh` and `scripts/winapp.sh` from `MT_SHARED_TMDB_KEY` or the git-ignored `.tmdb-shared-key` file, and by the `Dockerfile` from the `tmdb_key` build secret, never from git; like any key inside a program, it can be read out of the binary, so use a key made for this purpose only. Development builds use `TMDB_API_KEY` from `.env`.

Streaming is local, but discovery needs outbound internet access to TMDB (`api.themoviedb.org`, `image.tmdb.org`) and a JacRed instance (the public `https://jacred.su` by default, or your own [jacred-fdb/jacred](https://github.com/jacred-fdb/jacred)). Public jacred.su searches also use `jac.red` as a backup.

**JacRed key.** From 9 October 2026 (00:00 Moscow time) jacred.su answers searches only with a key. Releases carry Moviestracker's jacred.su project key, with unlimited searches, so search works without setup; it is used for jacred.su only (never sent to another JacRed), never shown, and built in like the TMDB key (`MT_SHARED_JACRED_KEY` or the git-ignored `.jacred-shared-key`, the `jacred_key` Docker build secret). A key of your own replaces it, and **Use Moviestracker's key instead** goes back. A free personal key, from «Мой ключ» at [jacred.su/account](https://jacred.su/account), allows 100 searches a day; add it in Settings → Sources (or `JACRED_APIKEY`). Opening a title's sources uses one search per quality searched: four with no quality picked (JacRed filters one quality at a time, and its page of everything can be crowded with other titles of the same name), otherwise one per quality picked; so 100 searches a day are about 25 titles. Repeats within an hour come from the cache. Moviestracker talks to jacred.su through `api.jacred.su`, sending the key as a Bearer header; a private jacred-fdb instance gets it as `apikey`. IMDb ratings come from a small public rating service and are optional.

**JacRed fallback.** App and web searches on jacred.su automatically try jac.red's keyless v2 API after a primary error or a five-second timeout. The backup never receives the primary key. Successful empty searches and cancelled requests do not trigger fallback. Season-specific backup searches require matching season metadata, so unscoped releases are excluded. Custom/private instances remain single-source. Settings checks still validate the chosen primary directly. If both sources fail, the title page reports the error; the public backup can also rate-limit searches.

## Docker

The image (`ghcr.io/lieranderl/moviestracker`, linux/amd64 and linux/arm64) is how Moviestracker runs on Linux, a NAS or a home server; [compose.yaml](../compose.yaml) runs it. It holds `moviestracker`, TorrServer's GStreamer build (pinned in `scripts/torrserver.lock`) and Debian 13's GStreamer 1.26 with the plugin sets TorrServer lists.

- **Processes:** `tini` (PID 1) runs `moviestracker`, which runs TorrServer on `127.0.0.1` behind generated credentials and restarts it if it stops, as the native apps do. Everything runs as uid 1000. Only port 8095 is published; publish 8090 as well for TorrServer apps (Settings → Other apps).
- **Storage:** `/data` is the only volume: `moviestracker.json` (accounts, sessions, sources) and `engine/` (TorrServer's database, settings and log). The root filesystem can be read-only; GStreamer's plugin registry goes to `/tmp`, a tmpfs. A bind-mounted folder must be writable by uid 1000 (or run the container as its owner with `user:`); otherwise Moviestracker stops with a message saying so.
- **Health and shutdown:** `moviestracker --health` asks `/healthz` (the image's `HEALTHCHECK`; passing probes are not logged). `SIGTERM` closes open pages, then stops TorrServer; allow 30 seconds (`stop_grace_period`).
- **Setup:** a browser reaching the container through Docker's network is never "this machine", so the first account needs the setup code from `docker compose logs moviestracker`.
- **Links for TVs:** the image sets `MT_LAN_ADDRESS=off`, because the container's own address is not one other devices can reach; set it to the host's address if you open Moviestracker as `localhost`.
- **External TorrServer:** `TORRSERVER_URL` (with `TORRSERVER_USER` and `TORRSERVER_PASSWORD` if it uses `--httpauth`) or Settings → Sources; the bundled one then does not run.
- **seedpipe:** the image also holds seedpipe (pinned in `scripts/seedpipe.lock`). Choose it in Settings → Sources, or set `MT_ENGINE=seedpipe`; Moviestracker then runs it on `127.0.0.1` with its own token and state in `/data/seedpipe`, and TorrServer does not run. `SEEDPIPE_URL` and `SEEDPIPE_TOKEN` use an existing seedpipe instead. Its HLS worker (`seedpipe-hls-worker`, from the same release) sits beside it and uses the image's GStreamer: when its `--check` passes, Moviestracker starts seedpipe with `--web-hls`, and the player converts MKV files to HLS through seedpipe's per-viewer sessions (no shareable HLS links or playlists). The Mac and Windows apps ship the worker too; the worker is not built with GStreamer, it loads one at run time. On a Mac it uses the GStreamer Moviestracker downloads (Settings → Sources, the Streaming page or the dashboard offer it while Moviestracker runs TorrServer or seedpipe; with seedpipe, seedpipe restarts when it is ready and the worker's check passes), or the official installer's `/Library/Frameworks/GStreamer.framework`. The download holds the parts TorrServer uses plus the multifile plugin (`splitmuxsink`) the worker needs; a download made before it lacks that plugin, so with seedpipe the card offers it again. On Windows the installer ships no GStreamer: install the official [GStreamer MSVC runtime](https://gstreamer.freedesktop.org/download/) for your CPU, then restart Moviestracker. It puts the runtime's `bin` folder, named by the installer's per-user `GSTREAMER_1_0_ROOT_MSVC_X86_64` (or `_ARM64`) variable, first on the worker's `PATH`; a GStreamer `bin` already on `PATH` works too, since the worker inherits it. Without a GStreamer the check fails, seedpipe runs without HLS and its files play Direct. HTTPS and Other apps belong to TorrServer and are not offered with seedpipe; Lampa connects to seedpipe with seedpipe's own plugin.
- **Licences:** `/usr/share/doc/moviestracker/` holds Moviestracker's AGPL-3.0 licence and NOTICE, TorrServer's GPL-3.0 licence and source link, seedpipe's Apache-2.0 licence, NOTICE and third-party licences, and `GSTREAMER.txt`; every Debian package's licence is in `/usr/share/doc/<package>/copyright`.

`make docker-build` builds it locally (with Docker, or Apple's `container` CLI; `make container-run` runs it that way), and `make docker-smoke` runs `scripts/ci/docker-e2e.sh`, the end-to-end test CI runs.

## Building releases

`make dmg VERSION=v0.1.0` builds the Mac app and its DMG (`scripts/macapp.sh`): universal `moviestracker-server` and `torrserver` joined with `lipo`, the Swift menu bar app from `macos/Moviestracker/main.swift` (Command Line Tools are enough), icons drawn from Lucide's clapperboard by `macos/icon.swift`, all signed ad hoc. Each TorrServer build is downloaded and checked against the SHA-256 in `scripts/torrserver.lock`; its GPL-3.0 license and source link travel with it. seedpipe's universal build is checked against `scripts/seedpipe.lock` (`scripts/fetch-seedpipe.sh`) and ships with its licences.

`make winapp VERSION=v0.1.0` builds the Windows installer (`scripts/winapp.sh`, in Git Bash on Windows): `moviestracker-server.exe`, the tray app `Moviestracker.exe` from `cmd/tray` (Go, [fyne.io/systray](https://github.com/fyne-io/systray); its portable part is `internal/tray`), TorrServer's `TorrServer-gst-windows-amd64.exe`, which carries GStreamer inside, and `seedpipe.exe` with its HLS worker `seedpipe-hls-worker.exe` (which uses a GStreamer runtime the user installs) and its licences. [Inno Setup 7](https://jrsoftware.org/isinfo.php) packs them with `packaging/windows/moviestracker.iss` into `Moviestracker-Setup-<version>-x64.exe`, a per-user install without administrator rights. The programs build anywhere (`GOOS=windows`); only the installer needs Windows. `scripts/windows-icon.sh` redraws the tray and program icon, `cmd/tray/moviestracker.ico`, on a Mac.

Official releases are built by GitHub Actions when a version tag is pushed; see [MAINTAINING.md](MAINTAINING.md).
