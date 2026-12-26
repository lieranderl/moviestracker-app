# Architecture & Backend Lifecycle

This document describes the architectural tiers, server lifecycles, admission controls, and memory invariants for the Moviestracker codebase. Moviestracker runs locally (a computer or home server) and is used from the LAN.

## 1. High-Level Tiers
The application follows a clean 3-tier server-rendered hypermedia architecture:

- **Presentation Layer (`cmd/server`, `internal/handlers`)**:
  - `net/http` standard library router (`http.ServeMux`) with method-based routing patterns.
  - Datastar Server-Sent Events (SSE) handlers streaming HTML fragment patches.
  - Security, recovery, request-logging and host-allowlist (DNS rebinding) HTTP middleware.
  - Setup gate: until the first account exists, every request except `/setup`, `/api/setup`, static assets and health probes redirects to `/setup`.
  - Dedicated unauthenticated health endpoints (`/healthz` and `/readyz`).
- **Application & Domain State (`internal/config`, `internal/auth`, `internal/sources`, `internal/tmdb`, `internal/jacred`, `internal/seedpipe`)**:
  - Data directory (`MT_DATA_DIR`): one owner-only JSON state file with accounts, sessions, sources and the seedpipe address, replaced atomically on every change.
  - Local accounts with bcrypt password hashes; the first one (created at setup) is the administrator. Unknown usernames cost the same bcrypt comparison as wrong passwords.
  - Session manager with bounded capacity and TTL eviction, persisted so sessions survive restarts; only SHA-256 hashes of tokens are stored, and users are resolved from the accounts on every request.
  - Disclaimer consent gate: `/api/login` refuses without the versioned `mt_consent` cookie; setup records consent itself.
  - Sources (TMDB key, JacRed URL/key, IMDb service, seedpipe address) are set by the administrator; each is checked live before it is saved, and the clients are swapped atomically so changes apply without a restart. Environment variables override them and make them read-only.
  - Upstream TMDB media catalog client with request coalescing, TTL caching, and bounded concurrency.
  - TMDB detail models (movie, TV, season, person, multi-search), one `append_to_response` request each, cached in a bounded (512 entries) TTL cache whose concurrent misses share one fetch; unknown ids surface as `tmdb.ErrNotFound` (404 page), other failures as a 502 page.
  - JacRed torrent search (on request only): movies are filtered by release year; series are searched one season at a time (`season=N`), keeping releases dated to the show's first year or that season's year. Releases are stripped of non-magnet or non-HTTP(S) links, deduped by info hash, sorted by seeders and cached for an hour (failures are not cached). `jacred.su` is searched through its search API (`api.jacred.su/api/search`, key as `Authorization: Bearer`, 120 results a page); other instances through the jacred-fdb API (`/api/v1.0/torrents`, key as `apikey`). Refusals become `jacred.ErrKeyNeeded` (401), `jacred.ErrBlocked` (403) and `*jacred.LimitError` (429, with `Retry-After`), which the title page and the Sources check explain; the check also reports the key's searches left today (`X-RateLimit-Remaining`). Quality (`?quality=2160,1080`, any of 2160/1080/720/480) and HDR (`?hdr=1`) are picked before searching: one quality and HDR are filtered by the search API (`quality=`, `videotype=hdr`), which then returns all such releases rather than the best-seeded 120; several qualities are one unfiltered search filtered here, since the API takes one. Tracker and voice filters work on the results in the browser.
  - The torrent engine is reached server-side at one address; releases are added with the TMDB title and poster. The stream proxy forwards only media paths to it.
  - Torrent engine: seedpipe only in the self-hosted app (managed by Moviestracker unless `SEEDPIPE_URL` or a saved external seedpipe is set). Shared code reaches it only through `internal/torrents` (`torrents.Engine`); `internal/seedpipe` is seedpipe's. `internal/torrents/boundary_test.go` lists the files that may use it directly. On the first start after an upgrade from TorrServer, `config.Open` reads the old TorrServer keys into `Store.Legacy()`, `cmd/server` warns about ignored variables and an external TorrServer, stops a TorrServer the earlier run left running, and `internal/tsimport` brings `engine/config.db`'s torrents over once seedpipe is ready; links shared before are cancelled once (a new link secret).
  - seedpipe (`internal/seedpipe`): a client of seedpipe's HTTP API (`/api/v1`, Bearer token) behind `torrents.Engine`. A TMDB title is kept in seedpipe's `description_url` (`https://www.themoviedb.org/{movie|tv}/{id}`), "series" is TMDB's "tv"; files are 0-based there, 1-based here; a torrent's files are fetched once and cached. Resume positions use seedpipe's own `resume_position_ms`. Managed mode runs it with `serve --listen 127.0.0.1:<port> --config <data>/seedpipe/config.json --state-dir <data>/seedpipe/state`, the token from `<data>/seedpipe/token` (0600) in `SEEDPIPE_TOKEN`, never on the command line; it is restarted with doubling backoff after a crash, a seedpipe of ours left by an earlier run is shut down on start, and it ends with Moviestracker (`internal/childproc`). The pinned release is in `internal/seedpipe/seedpipe.lock`. The program is `MT_SEEDPIPE_BIN`, else the newest of the bundled one and the complete downloads in `<data>/seedpipe/bin/<version>/` (with its HLS worker, same major, no older than the lock, not in `bad.json` nor `pending`; a damaged `bad.json` trusts no download; a tie goes to the bundled one), else `<data>/seedpipe/bin/seedpipe` (`seedpipe.Choose`); a version still `pending` at start is marked bad as interrupted, and the state copied before that switch (`<data>/seedpipe/state.previous`) is put back (`seedpipe.RecoverInterruptedSwitch`); until it is, no seedpipe starts (`MT_SEEDPIPE_BIN` aside) and the version stays pending. A switch is committed (its caller clears `pending`) before that copy is removed. `internal/spupdate` is that caller: it finds releases (daily, `/repos/lieranderl/seedpipe/releases`), downloads and checks one, marks it `pending` before it is complete, writes `.ok` last and switches; a version rolled back for a reason of its own goes to `bad.json`, one interrupted is only removed. Where no HLS worker passes its check (no GStreamer) a switch goes on without HLS. The launcher exists without a program too, so a first seedpipe can be installed (`Launcher.Available`). With `seedpipe-hls-worker` beside the program (and its `--check` passing) managed mode adds `--web-hls`. A start waits 15 s for that check; a slower one (GStreamer scanning its plugins after an install or upgrade) goes on for up to 3 minutes while seedpipe runs without HLS, and seedpipe restarts with `--web-hls` once it passes. A crashed seedpipe that does not start again with `--web-hls` (it exits, or does not answer in time) is started without it and gets it back the same way. seedpipe then converts MKV (and MK3D) files to HLS as per-viewer sessions (`/api/torrents/hls…` in the app relays start, status, rate and close; signed `/hls/…` media goes through the stream proxy). `frontend/player.js` `playHlsSession` drives a session: it reopens it for a seek outside the converted range or an audio switch, keeps it alive, maps media time to movie time and retimes WebVTT subtitles. The web app drives the same player straight against the user's seedpipe (`frontend/seedpipe.js` `hlsApi`). Session HLS has no share links or playlists.
  - Share links (`internal/streamlink`): `/s/<hash>.<file>.<expiry>.<hmac>/…` lets external players stream one file for 7 days without a session; the HMAC secret lives in the data directory. It was replaced once on the move to seedpipe, since older links name TorrServer's file numbers (`State.SeedpipeLinks` records it).
- **Cloud web app (`cmd/web`, `internal/web`)**: the same catalog pages (`handlers.Catalog`, which the local `Server` embeds) for visitors signed in with Google, on Cloud Run; `views.WithSite` gives shared views its navigation and hides what only the local app can do. Users' preferences and favourites live in Firestore (`internal/store`). See docs/MAINTAINING.md → Web app on Cloud Run. A user's seedpipe is reached from their browser (`frontend/torrent-server.js`, `frontend/seedpipe.js`), never from Cloud Run: the browser relays seedpipe's own JSON and `internal/web` renders it. Its token is kept only in that browser, by address: saving a server sends its name and address, and only once it is saved does the browser keep the token (`$_tsSaved` → `tsEditToken`) and forget the old address's (`$tsForget`). Servers saved while the web app also spoke to TorrServer have no `engine` in Firestore: they are listed as not supported and can only be removed. Their collection, `users/{uid}/torrservers`, keeps its name.
- **Languages (`internal/i18n`)**:
  - English is the key: pages call `tr(ctx, "Sign in")` and get the text in the request's language, English when it lacks a translation. Russian lives in one catalog (`ru.go`, with one/few/many plural forms); a test fails when a translated text has no Russian.
  - A middleware puts the language in every request's context: the `mt_lang` cookie (set by `POST /api/language`, which sends the visitor back to the page) or else `Accept-Language`. SSE streams render with it too.
  - The TMDB client reads the same context: requests carry `language`, and the catalog and detail caches are keyed by language.
- **View Layer (`internal/views`)**:
  - Type-safe, compile-time HTML components generated by [Templ](https://templ.guide).
  - Semantic DaisyUI 5 utility classes and components.
  - Pinned, embedded static assets (Datastar v1.0.4, Tailwind CSS, Lucide icons).

## 2. Server Lifecycle & Graceful Shutdown
- **Entrypoint (`cmd/server/main.go`)**:
  - Configures explicit server timeouts:
    - `ReadHeaderTimeout`: 5s (mitigates Slowloris attacks)
    - `IdleTimeout`: 120s (keeps keep-alive connections bounded)
    - `MaxHeaderBytes`: 1 MB
  - `WriteTimeout` is left disabled on the server struct to allow long-lived SSE streaming. External unary dependencies enforce explicit context deadlines (e.g. an 8-second deadline for TMDB catalog retrieval).
- **Graceful Shutdown**:
  - Traps `SIGINT`, `SIGTERM`, `SIGHUP`, and `SIGQUIT`.
  - Initiates `server.Shutdown(ctx)` with a 10-second grace period.
  - Active SSE streams observe context cancellation and release permits, and background session managers close cleanly before process exit.

## 3. Admission Controls & Resource Bounding
- **Concurrent SSE Stream Limiter**:
  - SSE connections consume open sockets and goroutines. The server enforces a strict concurrency ceiling (`MaxSSEStreams`, defaulting to 128 in production).
  - Incoming stream requests acquire a slot; if full, the server immediately returns `HTTP 429 Too Many Requests` with a `Retry-After` header.
  - Every stream requires a signed-in user.
- **Login Rate Limiter & Trusted Proxies**:
  - Protects against brute-force attacks using a token-bucket rate limiter per client IP.
  - Client IP state is tracked in a bounded map with periodic eviction to prevent memory growth under IP churn.
  - When `TRUSTED_PROXY_CIDRS` is configured, client identity is resolved by traversing `X-Forwarded-For` right-to-left, selecting the first untrusted IP. If no trusted proxy is configured or the header is malformed, the peer `RemoteAddr` is used.
- **Live Topics (`internal/live`)**:
  - Every live view (the torrents list, a title's download card, the player's stats and media info) subscribes to shared topics instead of polling: `engine` (every 5s), `torrents` (2s) and `player:<hash>` (1s).
  - One goroutine polls a topic while anyone watches it and stops 30s after the last viewer leaves; subscribers are told only when the snapshot changes (one-slot mailbox, newest wins) and a new or reconnecting stream starts from the current snapshot, so reconnects never reach the engine.
  - The player opens one stats stream with `data-effect`; changing file or audio track reopens it and closing the player sends `stop=1`.
- **Torrents page player (`/torrents`)**:
  - Each file plays as Direct (the original, streamed as is) or HLS (seedpipe's per-viewer conversion of MKV files, with an audio-track pick); cards have no Play of their own, only their files do.
  - Opening the player on a torrent asks `/api/torrents/queue` for its videos: the server patches the Playlist menu and the `$_queue` signal, which the video's `ended` event and Next follow; Play all starts the first video.
  - Keyboard (Space/K, arrows, M, F) and wheel volume are Datastar handlers on the player; the wheel follows Macs' inverted "natural" scrolling (`webkitDirectionInvertedFromDevice`, else assumed on a Mac). In fullscreen a top bar shows the title and its place in the playlist.
  - VLC and IINA open through their URL schemes (`frontend/player.js`); browsers do not say whether that worked, so a page that keeps the focus for 1.5s reports that the player did not open.
- **Dashboard (`/dashboard`)**:
  - One SSE stream keeps six cards current from shared topics: `engine`, `torrents` (whose poller also keeps 2-minute speed histories for the sparklines), `plays` (sessions from the stream proxy), `system` (gopsutil every 5s; the engine's cache size at most every minute) and `sources` (outcome of real TMDB/JacRed/IMDb calls, recorded by wrappers around their clients).
  - The `seedpipe` topic reads seedpipe's own Prometheus figures (`/metrics`, every 5s) for its memory, CPU, cache, peer port, DHT, totals and stalls, wherever it runs. They count from seedpipe's last start, which changing any of its settings but the speed limits and Disable uploading causes. Its HLS conversions are separate programs and are not in those figures.
  - Playback sessions (`internal/streams`) are keyed by device and torrent; direct streams report the byte range read, HLS the segment requested (for seedpipe, whose signed media names only the conversion, `hls_plays.go` remembers who started it and adds up the manifests' segment lengths for the position); a session ends 30s after its last request unless a response is still being sent.
  - The Torrents card lists each active torrent (preloading, active, or moving data), busiest first: speeds, peers, buffer, size, data since connected, and which of its files play and for whom. It is read-only.
- **Settings (`internal/handlers/settings_seedpipe.go`, `settings_spec.go`)**:
  - Each setting is described once (key, label, range, unit, inverted switches, format check) and the page, validation and conversion come from that description. Everything posted is checked before anything is saved.
  - `settings_spec.go` describes how a settings field is shown and checked; `settings_seedpipe.go` lists seedpipe's.
  - Player stats: `live.go` polls the playing file's torrent once for everyone watching it and patches `TorrPlayerStats` (health, buffer, needed speed, peers, seeds, speeds) and `TorrMediaInfo` (container, tracks, bitrate, from `torrents.MediaInspector`). The web app renders the same two views from what the browser relays.
  - The Torrent engine, Streaming and Network pages show seedpipe's engine settings (`/api/v1/settings`) through the same descriptions and form. The page shows what its next start uses (saved, else its default), never the running values: those hold the bound port. A PUT replaces every saved value, so the client reads them first and sends them back; a value equal to seedpipe's default is left unsaved. Speed limits and Disable uploading apply at once; for the rest the engine restarts in place (`/api/v1/restart`, the same process, so the launcher sees no crash), over once `restart_required` is false. Fields fixed by launch options are read-only, fields an older seedpipe lacks are left out. Settings stay in seedpipe's own state folder. Its API has no HLS settings.
- **Bounded Request Readers**:
  - All JSON/form request bodies are wrapped with `http.MaxBytesReader(w, r.Body, 1<<20)` (1 MB limit) before decoding.

## 4. TMDB Media Catalog & Resilience
- **Coalesced TTL Caching**:
  - Media catalog queries are cached in-memory with a 10-minute TTL.
  - Concurrent requests coalesce via `golang.org/x/sync/singleflight` so that simultaneous cold misses result in exactly one upstream fetch cycle.
- **Cold Request Ceiling**:
  - A cold catalog fetch executes at most 9 external HTTP requests: 1 for trending movies, 1 for trending TV series, and up to 7 hero item enrichments (details + videos) with at most 3 in flight.
- **Stale Fallback**:
  - If a refresh fails while expired cached catalog data is available, the client logs a warning and returns the stale catalog data to maintain availability.
- **Latency Bounding**:
  - The `/movies` route bounds catalog retrieval with an 8-second context timeout, rendering a degraded dashboard gracefully if the upstream provider exceeds the deadline.

## 5. Title Pages & Upstream Boundaries
- Title handlers (`/movie/{id}`, `/tv/{id}`, `/person/{id}`, `/search`) share one prologue: signed-in user, positive integer id, configured provider, `CatalogTimeout` deadline.
- Torrent search and the hand-off to the torrent engine resolve the title server-side from `?type=movie|tv&id=N`, so clients can only search for real TMDB titles; magnets are accepted only with a 40-hex BTIH.
- The per-torrent stats stream (`/api/torrents/torrent-stats?stream=true`) takes an SSE slot, follows the shared `torrents` topic and patches only when the rendered HTML changes.

## 6. Health Probes
- **Liveness (`GET /healthz`)**:
  - Returns `200 OK`, `Content-Type: text/plain; charset=utf-8`, and body `ok\n`.
  - Verifies basic HTTP listener responsiveness.
- **Readiness (`GET /readyz`)**:
  - Returns `200 OK`, `Content-Type: text/plain; charset=utf-8`, and body `ready\n`.
  - Verifies that routing and internal stores are initialized and ready to accept traffic.

## 7. Frontend Styling & Intentional Exceptions
- **DaisyUI Semantic Tokens**:
  - Semantic tokens (`bg-base-100`, `text-base-content`, `primary`, `neutral`) remain mandatory in all templates.
- **Centralized Themes**:
  - Literal hex colors are allowed only inside a centralized DaisyUI theme definition in `frontend/app.css`.
- **Authored Utilities Exception**:
  - Small authored CSS utilities are allowed strictly for capabilities not expressible clearly with DaisyUI/Tailwind, such as third-party iframe transition choreography for hero video playback.
- **Imperative JavaScript Exception**:
  - Imperative JavaScript remains strictly limited to third-party/browser APIs (hls.js playback, clipboard, native `<dialog>` and popover calls, YouTube `postMessage` player control).

## 8. Running Locally & in a Container
- **Local binary**: `make build` then run `bin/server`; it listens on `:8095` (`MT_LISTEN`) and keeps its state in `MT_DATA_DIR`. Plain HTTP on the LAN is the default; set `MT_SECURE_COOKIES=true` behind HTTPS.
- **Docker (Linux, NAS, home servers)**: the `Dockerfile` builds a multi-arch image (linux/amd64, linux/arm64) with `moviestracker`, seedpipe and its HLS worker (pinned in `internal/seedpipe/seedpipe.lock`) and Debian's GStreamer; `tini` is PID 1, everything runs as uid 1000, the root filesystem can be read-only (`/tmp` a tmpfs), and `/data` is the one volume: Moviestracker's state and seedpipe's (`/data/seedpipe`; `/data/engine` is what TorrServer left, read once by `internal/tsimport`). Moviestracker runs seedpipe exactly as the native apps do (loopback only), so only port 8095 is published; `SEEDPIPE_URL` switches to an existing one. `moviestracker --health` is the health check. `compose.yaml` runs it; `scripts/ci/docker-e2e.sh` tests it.
- **Native apps**: on a Mac, `scripts/macapp.sh` builds `Moviestracker.app` in a DMG: a Swift menu bar app (`macos/Moviestracker`) that runs the bundled server with `MT_PARENT_PID`, so the server stops when the app is gone, and restarts it with backoff if it exits. The server restarts seedpipe and shuts down one left by a crash. On macOS the server can download GStreamer's official runtime for its managed seedpipe (`internal/gstinstall` runs the bundle's `macos/install-gstreamer.sh`: pinned version and SHA-256, only the parts seedpipe's HLS worker uses) into the data folder; admins start it from Settings → Sources, the torrents page or the dashboard, which follow its progress on the `gstreamer` live topic. On Windows it does the same without a script: it unpacks the GStreamer project's own PyPI packages (wheels, which are zip files; pinned in `internal/gstinstall/windows.lock`), all their libraries but only the plugins the HLS worker uses, so there is no setup program and nothing outside the data folder. When it is done, seedpipe restarts, and its HLS worker loads it at each start.
- **New releases** (`internal/update`): the server asks GitHub's `releases/latest` once a day (ETag; failed checks retried hourly; never from a `dev` build or while an admin has it off) and keeps the newer release with this platform's file (the DMG on macOS, the installer on Windows, none on Linux, which is the Docker image). A middleware puts it in the request context, so every page's navbar announces it to administrators; Settings → Updates shows the download. The menu bar and tray apps read `GET /api/update` (from this machine only, no session; 204 when nothing is newer) every 10 minutes and open the download on click; only `https://github.com/` links are offered. Nothing is installed automatically.
- **Single process**: sessions, SSE slots and caches are process-local; run one instance per data directory.
- **Outbound access**: TMDB and the configured JacRed instance must be reachable from the machine for discovery; streaming stays on the LAN.

## 9. Packages

The project is layered:

- `cmd/server`: process configuration, HTTP lifecycle, and graceful shutdown (10s grace period); it also stops when the app that started it goes away (`MT_PARENT_PID` from the Mac app, `MT_STOP_WITH_STDIN` from the Windows tray app)
- `cmd/tray` (Windows only): the tray app `Moviestracker.exe`; `internal/tray` is its portable part (runs and restarts the server, the menu) and is tested on every OS
- `internal/config`: the data directory's state file (accounts, sessions, sources, seedpipe address), written atomically with owner-only permissions; environment overrides and the keys built into releases. `Store.State()` returns a snapshot sharing no slice or map with the stored state, so pages can read it while `Update` runs
- `internal/auth`: local accounts (bcrypt) and sessions that survive restarts (only token hashes are stored)
- `internal/sources`: builds the TMDB/JacRed/IMDb clients from the saved sources and checks new ones before saving
- `internal/handlers`: routing, setup gate, request validation, middleware (host allowlist, CSRF), SSE admission control (ceiling 128 streams with 429 Retry-After), and health probes (`/healthz`, `/readyz`)
- `internal/i18n`: interface languages (English, Russian), the request's language in its context, the Russian catalog and plural rules
- `internal/tmdb`: resilient media catalog provider with coalesced caching (10m TTL), cold ceiling of 9 requests (7 hero slides), stale fallback (a trending list that fails is the one before, when there is one; TMDB is asked again after 5s), and an 8s deadline; movie, TV, season, person and search details fetched in one `append_to_response` call each through a bounded, coalescing TTL cache
- `internal/jacred`: JacRed torrent search (jacred.su search API or jacred-fdb API, year filter, unsafe-link rejection, info-hash dedupe, 1h cache)
- `internal/torrents`: the engine-neutral torrent model (`Engine`, `Torrent`, `File`, states) every shared feature uses
- `internal/seedpipe`: seedpipe's client, its engine adapter and the managed seedpipe launcher
- `internal/spupdate`: installs newer seedpipe releases into the data folder and switches to them, with a rollback; its progress is the `seedpipe-update` live topic
- `internal/tsimport`: brings the torrents of the TorrServer Moviestracker ran into its managed seedpipe, once each, whenever that seedpipe starts. It reads `<data>/engine/config.db` (a bbolt database, never changed) page by page with every offset checked (`pages.go`), and opens it with bbolt only for its lock: bbolt reads through a memory map, where a damaged file can end the whole program on Windows. It rebuilds each `.torrent` from the info TorrServer kept, so it needs neither TorrServer nor peers; a torrent kept without its info goes over as a magnet. `<data>/torrserver-import.json` lists the ones done, so a torrent deleted later stays deleted and an interrupted import goes on. TorrServer numbers a torrent's files by sorted path (starting with the torrent's name), seedpipe by their order in the torrent: saved positions and confirmed episodes are moved to the new number by file path (`store.Locate`), again at each start for what was watched back in TorrServer since
- `internal/childproc`: what every managed engine program needs: ending with Moviestracker and a free loopback port
- `internal/update`: asks GitHub whether a newer stable release is out, and picks this platform's download
- `internal/streamlink`: signs the stream links external players open
- `internal/live`: shared pollers behind every live view (one engine call per topic, whatever the number of open pages)
- `internal/streams`: playback sessions seen by the stream proxy, for the dashboard
- `internal/stats`: torrent totals, sparkline histories and machine stats (gopsutil)
- `internal/views`: Templ pages and patchable fragments; carousels share one `carousel` component with back/forward buttons for mouse screens (`pointer-fine`)
- `frontend` and `static`: pinned asset sources and generated embedded assets
