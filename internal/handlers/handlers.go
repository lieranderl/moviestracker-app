package handlers

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/a-h/templ"
	"github.com/lieranderl/moviestracker-app/internal/auth"
	"github.com/lieranderl/moviestracker-app/internal/config"
	"github.com/lieranderl/moviestracker-app/internal/engine"
	"github.com/lieranderl/moviestracker-app/internal/events"
	"github.com/lieranderl/moviestracker-app/internal/gateway"
	"github.com/lieranderl/moviestracker-app/internal/gstinstall"
	"github.com/lieranderl/moviestracker-app/internal/live"
	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
	"github.com/lieranderl/moviestracker-app/internal/sources"
	"github.com/lieranderl/moviestracker-app/internal/stats"
	"github.com/lieranderl/moviestracker-app/internal/store"
	"github.com/lieranderl/moviestracker-app/internal/streamlink"
	playback "github.com/lieranderl/moviestracker-app/internal/streams"
	"github.com/lieranderl/moviestracker-app/internal/tmdb"
	"github.com/lieranderl/moviestracker-app/internal/torrents"
	"github.com/lieranderl/moviestracker-app/internal/torrserver"
	"github.com/lieranderl/moviestracker-app/internal/update"
	"github.com/lieranderl/moviestracker-app/internal/views"
	webstatic "github.com/lieranderl/moviestracker-app/static"
)

// Server holds application state and dependencies for HTTP handling.
type Server struct {
	*Catalog           // the catalog's pages, for this server's accounts
	mux                *http.ServeMux
	handler            http.Handler // mux behind the setup gate and cross-origin (CSRF) protection
	sessions           *auth.SessionManager
	lanAddress         func() string
	presence           *presence
	events             *events.Recorder
	accounts           *auth.Accounts
	store              *config.Store
	env                config.Env
	connector          sources.Connector
	current            atomic.Pointer[sources.Clients] // replaced when Sources are saved
	secureCookies      bool
	loginLimiter       *loginLimiter
	loginRetryAfter    string
	trustedProxies     []netip.Prefix
	sseSlots           chan struct{}
	streams            context.Context // canceled by Close to end every SSE stream
	stopStreams        context.CancelFunc
	closeOnce          sync.Once
	catalogTimeout     time.Duration
	torrServer         *torrserver.Manager
	tsEngine           torrents.Engine                   // TorrServer behind the engine model
	spEngine           *seedpipe.Engine                  // seedpipe behind the engine model
	active             atomic.Pointer[activeEngine]      // the engine in use; one at a time
	engine             *engine.Supervisor                // nil without a TorrServer program
	spLauncher         *seedpipe.Launcher                // nil without a seedpipe program
	gst                *gstinstall.Installer             // downloads GStreamer in the macOS app; nil elsewhere
	updates            *update.Checker                   // new releases; nil never tells
	links              atomic.Pointer[streamlink.Signer] // signs the links external players open
	playing            atomic.Int64                      // media responses streaming through the proxy
	live               *live.Hub                         // shared pollers behind every live view
	progress           *Progress                         // where each account stopped watching
	titleStates        *TitleStates                      // what each account wants to watch or watched
	accountData        sync.RWMutex
	localPresets       *store.DiscoveryPresetFile
	localMappings      *store.EpisodeMappingFile
	customLists        *CustomLists        // the lists each account makes
	reviews            *Reviews            // each account's ratings and notes
	episodes           *Episodes           // each account's watched episodes
	feedback           store.FeedbackStore // each account's recommendation feedback
	follows            *Follows            // each account's followed series
	releaseFilterPrefs *ReleaseFilterPrefs // how each account last searched releases
	plays              *playback.Tracker   // what plays through the proxy
	sampler            *stats.Sampler      // this machine, for the dashboard
	startedAt          time.Time
	version            string
	hlsOutputs         hlsOutputCache         // what GStreamer serves, as seen by the stream proxy
	hlsPlays           hlsPlays               // who plays each seedpipe conversion
	setupCode          string                 // lets another device create the first admin
	titles             *TitleMatcher          // looks up torrents' titles on TMDB
	appsPort           *gateway.Port          // other apps' door to TorrServer; nil without one
	appsTLSPort        *gateway.Port          // the same door over HTTPS; nil without one
	appsProblem        atomic.Pointer[string] // why the apps port did not open at startup
	appsTLSProblem     atomic.Pointer[string] // why the apps HTTPS port did not open
}

// NewServer initializes all HTTP routes and returns the configured Server.
func NewServer(cfg Config) (*Server, error) {
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validate server config: %w", err)
	}
	trustedProxies, err := parseTrustedProxyCIDRs(cfg.TrustedProxyCIDRs)
	if err != nil {
		return nil, fmt.Errorf("parse trusted proxy CIDRs: %w", err)
	}
	retrySeconds := max(1, int((cfg.LoginWindow+time.Second-1)/time.Second))
	torrMgr := cfg.TorrServer
	if torrMgr == nil {
		torrMgr = torrserver.NewManagerFor(cfg.Env.Apply(cfg.Store.State()).TorrServer)
	}
	streams, stopStreams := context.WithCancel(context.Background())
	s := &Server{
		mux:             http.NewServeMux(),
		sessions:        cfg.Sessions,
		lanAddress:      cfg.LANAddress,
		events:          cfg.Events,
		accounts:        cfg.Accounts,
		store:           cfg.Store,
		env:             cfg.Env,
		connector:       cfg.Connector,
		secureCookies:   cfg.SecureCookies,
		loginLimiter:    newLoginLimiter(cfg.LoginClientKeys, cfg.LoginAttempts, cfg.LoginWindow),
		loginRetryAfter: strconv.Itoa(retrySeconds),
		trustedProxies:  trustedProxies,
		sseSlots:        make(chan struct{}, cfg.MaxSSEStreams),
		streams:         streams,
		stopStreams:     stopStreams,
		catalogTimeout:  cfg.CatalogTimeout,
		torrServer:      torrMgr,
		tsEngine:        torrserver.NewEngine(torrMgr),
		spEngine:        cfg.Seedpipe,
		engine:          cfg.Engine,
		spLauncher:      cfg.SeedpipeLauncher,
		gst:             cfg.GStreamer,
		updates:         cfg.Updates,
		setupCode:       normalizeSetupCode(cfg.SetupCode),
		appsPort:        cfg.AppsPort,
		appsTLSPort:     cfg.AppsTLSPort,
	}
	if s.spEngine == nil {
		sp := cfg.Env.Apply(cfg.Store.State()).Seedpipe
		s.spEngine = seedpipe.NewEngine(sp.URL, sp.Token)
	}
	s.useEngine(cfg.Env.Apply(cfg.Store.State()).EngineKind())
	s.letReachableDevicesInThroughApps()
	s.openAppsPort()
	signer, err := linkSigner(cfg.Store)
	if err != nil {
		return nil, err
	}
	s.links.Store(signer)
	s.plays = cfg.Plays
	if s.plays == nil {
		s.plays = playback.New(cmp.Or(cfg.StreamIdle, 30*time.Second))
	}
	s.sampler = stats.NewSampler()
	s.startedAt, s.version = time.Now(), cmp.Or(cfg.Version, "dev")
	views.SetVersion(s.version)
	s.live = live.New(s.liveTopic(cfg.LivePolling.withDefaults()))
	s.current.Store(&sources.Clients{Catalog: cfg.TMDB, Details: cfg.Details, Torrents: cfg.Torrents, IMDb: cfg.IMDb})
	s.Catalog = NewCatalog(s.clients, s.userFromRequest, "/login", s.catalogTimeout)
	s.titles = NewTitleMatcher(s.streams, func() tmdb.DetailsProvider { return s.clients().Details }, s.catalogTimeout,
		func(t torrents.Torrent) string { return strings.ToLower(t.Hash) }, savedTitles{s})
	presets, err := store.OpenDiscoveryPresetFile(filepath.Join(cfg.Store.Dir(), "discovery-presets.json"))
	if err != nil {
		return nil, err
	}
	s.localPresets = presets
	presetHandlers := NewDiscoveryPresets(presets, s.username, s.Catalog)
	presetHandlers.guard = &s.accountData
	s.KeepDiscoveryPresets(presetHandlers)
	progress, err := store.OpenProgressFile(filepath.Join(cfg.Store.Dir(), "progress.json"))
	if err != nil {
		return nil, err
	}
	titles, err := store.OpenTitleFile(filepath.Join(cfg.Store.Dir(), "titles.json"))
	if err != nil {
		return nil, err
	}
	s.titleStates = NewTitleStates(titles, s.username, s.Catalog)
	lists, err := store.OpenListFile(filepath.Join(cfg.Store.Dir(), "lists.json"))
	if err != nil {
		return nil, err
	}
	s.customLists = NewCustomLists(lists, nil, s.username, s.Catalog)
	episodes, err := store.OpenEpisodeFile(filepath.Join(cfg.Store.Dir(), "episodes.json"))
	if err != nil {
		return nil, err
	}
	s.episodes = NewEpisodes(episodes, s.username, s.Catalog)
	mappings, err := store.OpenEpisodeMappingFile(filepath.Join(cfg.Store.Dir(), "episode-mappings.json"))
	if err != nil {
		return nil, err
	}
	s.localMappings = mappings
	s.episodes.UseFileMappings(mappings)
	follows, err := store.OpenFollowFile(filepath.Join(cfg.Store.Dir(), "follows.json"))
	if err != nil {
		return nil, err
	}
	s.follows = NewFollows(follows, s.username, s.Catalog)
	reviews, err := store.OpenReviewFile(filepath.Join(cfg.Store.Dir(), "reviews.json"))
	if err != nil {
		return nil, err
	}
	s.reviews = NewReviews(reviews, titles, s.username, s.Catalog)
	s.titleStates.RateFrom(reviews)
	if s.feedback, err = store.OpenFeedbackFile(filepath.Join(cfg.Store.Dir(), "feedback.json")); err != nil {
		return nil, err
	}
	filters, err := store.OpenFilterFile(filepath.Join(cfg.Store.Dir(), "filters.json"))
	if err != nil {
		return nil, err
	}
	s.releaseFilterPrefs = NewReleaseFilterPrefs(filters, s.username)
	s.RememberReleaseFilters(s.releaseFilterPrefs)
	s.progress = NewProgress(progress, s.username, s.progressTorrent)
	s.ShowProgress(s.progress)
	s.progress.MarkFinishedMoviesIn(s.titleStates)
	s.progress.MarkFinishedEpisodesIn(s.episodes)
	s.progress.MirrorTo(func() Timecodes { return s.torrentEngine() })
	s.routes()
	// Rejects cross-origin POSTs (Sec-Fetch-Site / Origin), so no other site
	// can submit forms or Datastar actions with a visitor's cookies.
	s.presence = newPresence()
	s.handler = http.NewCrossOriginProtection().Handler(language(s.localSite(SignedIn(s.username, s.setupGate(s.presenceMiddleware(s.updateNotice(s.withEngine(s.mux))))))))
	return s, nil
}

// torrServerClient is the TorrServer client behind the engine, for what only
// TorrServer does (GStreamer, probes, its settings, HTTPS); false for another
// engine.
func (s *Server) torrServerClient() (*torrserver.Client, bool) {
	return torrserver.ClientOf(s.torrentEngine())
}

// clients returns the TMDB/JacRed/IMDb clients currently in use.
func (s *Server) clients() *sources.Clients { return s.current.Load() }

// Close ends open SSE streams and releases resources owned by the server.
// Register it with http.Server.RegisterOnShutdown: Shutdown alone waits for
// streams, which never go idle. It is safe to call concurrently.
func (s *Server) Close() {
	s.closeOnce.Do(func() {
		s.stopStreams()
		s.live.Close()
		s.sessions.Close()
	})
}

// streamContext bounds a long-lived SSE stream: it ends when the client goes
// away or the server closes.
func (s *Server) streamContext(r *http.Request) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(r.Context())
	stop := context.AfterFunc(s.streams, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

func (s *Server) acquireSSE() bool { return tryAcquire(s.sseSlots) }

func (s *Server) releaseSSE() { <-s.sseSlots }

func tryAcquire(slots chan struct{}) bool {
	select {
	case slots <- struct{}{}:
		return true
	default:
		return false
	}
}

// appSite is the app's pages: the server runs or reaches TorrServer, so the
// navbar asks it whether TorrServer answers, once a page (timers never ask
// the server).
var appSite = views.Site{
	TorrServerCheck: templ.OrderedAttributes{{Key: "data-init", Value: "@get('/api/torrents/state')"}},
	RecentTorrents:  templ.OrderedAttributes{{Key: "data-init", Value: "@get('/api/torrents/recent')"}},
}

// SignedIn marks the pages of visitors user signs in (views.WithSignedIn).
func SignedIn(user func(*http.Request) (string, bool), next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := user(r); ok {
			r = r.WithContext(views.WithSignedIn(r.Context()))
		}
		next.ServeHTTP(w, r)
	})
}

// localSite marks every page as the app's, with the engine in use.
func (s *Server) localSite(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		site := appSite
		site.Seedpipe = !s.usingTorrServer()
		next.ServeHTTP(w, r.WithContext(views.WithSite(r.Context(), site)))
	})
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

func (s *Server) routes() {
	// Health Endpoints
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /readyz", s.handleReadyz)

	// Static Assets
	fileServer := http.FileServer(http.FS(webstatic.Files))
	s.mux.Handle("GET /static/", http.StripPrefix("/static/", fileServer))

	// Web Pages
	s.Register(s.mux, homePath)
	s.mux.HandleFunc("GET /{$}", s.handleRoot)
	s.mux.HandleFunc("GET /setup", s.handleSetupPage)
	s.mux.HandleFunc("GET /login", s.handleLoginPage)
	s.mux.HandleFunc("GET /settings", s.handleSettingsIndex)
	s.mux.HandleFunc("GET /settings/sources", s.handleSourcesPage)
	s.mux.HandleFunc("GET /settings/updates", s.handleUpdatesPage)
	s.mux.HandleFunc("GET /settings/{section}", s.handleSettingsPage)
	s.mux.HandleFunc("GET /dashboard", s.handleDashboardPage)
	s.mux.HandleFunc("GET /torrents", s.handleTorrServerPage)
	s.mux.HandleFunc("GET /torrserver", MovedTo("/torrents"))

	// API Endpoints
	s.mux.HandleFunc("POST /api/language", s.handleLanguage)
	s.mux.HandleFunc("POST /api/consent", s.handleConsent)
	s.mux.HandleFunc("POST /api/setup", s.handleSetup)
	s.mux.HandleFunc("POST /api/login", s.handleLogin)
	s.mux.HandleFunc("POST /api/logout", s.handleLogout)
	s.mux.HandleFunc("POST /api/settings/sources/tmdb", s.handleSaveTMDB)
	s.mux.HandleFunc("POST /api/settings/sources/tmdb/shared", s.handleUseSharedTMDB)
	s.mux.HandleFunc("POST /api/settings/sources/jacred/shared", s.handleUseSharedJacRed)
	s.mux.HandleFunc("POST /api/settings/sources/jacred", s.handleSaveJacRed)
	s.mux.HandleFunc("POST /api/settings/sources/imdb", s.handleSaveIMDb)
	s.mux.HandleFunc("POST /api/settings/sources/torrserver", s.handleSaveTorrServer)
	s.mux.HandleFunc("POST /api/settings/sources/seedpipe", s.handleSaveSeedpipe)
	s.mux.HandleFunc("POST /api/settings/sources/engine", s.handleChooseEngine)
	s.mux.HandleFunc("POST /api/settings/seedpipe/restart", s.handleRestartSeedpipe)
	s.mux.HandleFunc("POST /api/settings/engine/restart", s.torrServerOnly(s.handleRestartEngine))
	s.mux.HandleFunc("POST /api/settings/https/certificate", s.torrServerOnly(s.handleUploadCertificate))
	s.mux.HandleFunc("POST /api/settings/https/certificate/files", s.torrServerOnly(s.handleCertificateFiles))
	s.mux.HandleFunc("POST /api/settings/https/certificate/self-signed", s.torrServerOnly(s.handleSelfSignedCertificate))
	s.mux.HandleFunc("POST /api/settings/https/certificate/regenerate", s.torrServerOnly(s.handleRegenerateCertificate))
	s.mux.HandleFunc("GET /api/settings/https/certificate", s.torrServerOnly(s.handleDownloadCertificate))
	s.mux.HandleFunc("POST /api/settings/engine/{section}", s.torrServerOnly(s.handleSaveEngineSettings))
	s.mux.HandleFunc("POST /api/settings/seedpipe/{section}", s.handleSaveSeedpipeSettings)
	s.mux.HandleFunc("POST /api/settings/gstreamer", s.torrServerOnly(s.handleSaveGStreamer))
	s.mux.HandleFunc("POST /api/settings/gstreamer/reset", s.torrServerOnly(s.handleResetGStreamer))
	s.mux.HandleFunc("POST /api/gstreamer/install", s.handleGStreamerInstall)
	s.mux.HandleFunc("POST /api/gstreamer/dismiss", s.handleGStreamerDismiss)
	s.mux.HandleFunc("GET /api/gstreamer", s.handleGStreamerStream)
	s.mux.HandleFunc("POST /api/settings/security/cancel-links", s.handleCancelLinks)
	s.mux.HandleFunc("POST /api/settings/updates", s.handleSaveUpdates)
	s.mux.HandleFunc("GET /api/update", s.handleUpdateForApps)
	s.mux.HandleFunc("POST /api/settings/apps", s.torrServerOnly(s.handleSwitchApps))
	s.mux.HandleFunc("POST /api/settings/apps/logins", s.torrServerOnly(s.handleAddAppLogin))
	s.mux.HandleFunc("POST /api/settings/apps/logins/{user}/revoke", s.torrServerOnly(s.handleRevokeAppLogin))
	s.mux.HandleFunc("POST /api/settings/users", s.handleCreateUser)
	s.mux.HandleFunc("POST /api/settings/users/{username}/role/{role}", s.handleUserAction)
	s.mux.HandleFunc("POST /api/settings/users/{username}/{action}", s.handleUserAction)
	s.mux.HandleFunc("GET /api/dashboard", s.handleDashboardStream)
	s.mux.HandleFunc("POST /api/torrents/add", s.handleTorrentAdd)

	// TorrServer API Endpoints
	s.mux.HandleFunc("GET /api/torrents/torrents", s.handleTorrServerTorrents)
	s.mux.HandleFunc("GET /api/torrents/readiness", s.handlePlaybackReadiness)
	s.mux.HandleFunc("POST /api/torrents/import", s.handleTorrServerAdd)
	s.mux.HandleFunc("POST /api/torrents/action", s.handleTorrServerAction)
	s.mux.HandleFunc("GET /api/torrents/files", s.handleTorrServerFiles)
	s.mux.HandleFunc("POST /api/torrents/files", s.handleTorrServerFiles)
	s.mux.HandleFunc("GET /api/torrserver/probe", s.torrServerOnly(s.handleTorrServerProbe))
	s.mux.HandleFunc("GET /api/torrserver/tracks", s.handleTorrServerTracks)
	s.mux.HandleFunc("POST /api/torrents/hls", s.handleStartHLS)
	s.mux.HandleFunc("GET /api/torrents/hls/{id}", s.handleHLSStatus)
	s.mux.HandleFunc("DELETE /api/torrents/hls/{id}", s.handleCloseHLS)
	s.mux.HandleFunc("POST /api/torrents/hls/{id}/rate", s.handleHLSRate)
	s.mux.HandleFunc("GET /api/torrents/playlist", s.handleTorrServerPlaylist)
	s.mux.HandleFunc("GET /api/torrents/queue", s.handleTorrServerQueue)
	s.mux.HandleFunc("GET /api/torrents/player-stats", s.handleTorrServerPlayerStats)
	s.mux.HandleFunc("GET /api/torrents/status", s.handleTorrServerStatus)
	s.mux.HandleFunc("GET /api/torrents/state", s.handleTorrServerState)
	s.mux.HandleFunc("GET /api/torrents/recent", s.handleRecentTorrents)
	s.mux.HandleFunc("GET /api/torrents/torrent-stats", s.handleTorrentStats)
	s.progress.Register(s.mux)
	NewCompletion(s.progress.store, s.reviews.store, s.titleStates.store, s.username).Register(s.mux)
	s.titleStates.Register(s.mux)
	s.customLists.Register(s.mux)
	s.reviews.Register(s.mux)
	s.episodes.Register(s.mux)
	mappingHandlers := NewEpisodeMappings(s.localMappings, s.username, s.Catalog, s.progressTorrent)
	mappingHandlers.guard = &s.accountData
	mappingHandlers.Register(s.mux)
	library := NewLibrary(s.titleStates.store, nil, nil)
	library.Consider(s.feedback, s.reviews.store)
	NewRecommendations(library, s.username, s.Catalog).Register(s.mux)
	s.follows.Register(s.mux)
	s.ExcludeFromPicks(library.MarkedFor(s.username))
	s.PickFromWatchlist(s.titleStates.store, s.username)
	s.releaseFilterPrefs.Register(s.mux)
	s.mux.HandleFunc("GET /api/torrents/stream/", s.handleTorrServerStreamProxy)

	// Signed links for external players (VLC, TVs, playlists): no session.
	s.mux.HandleFunc("GET /s/{rest...}", s.handleShareLink)
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, "ok\n")
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, "ready\n")
}

// responseWriterRecorder wraps http.ResponseWriter to capture the status code
// while fully supporting http.Flusher (SSE streaming) and Go 1.20+ ResponseController unwrap.
type responseWriterRecorder struct {
	http.ResponseWriter
	statusCode  int
	wroteHeader bool
}

func (rw *responseWriterRecorder) WriteHeader(code int) {
	if rw.wroteHeader {
		return
	}
	rw.wroteHeader = true
	rw.statusCode = code
	rw.ResponseWriter.WriteHeader(code)
}

func (rw *responseWriterRecorder) Write(p []byte) (int, error) {
	if !rw.wroteHeader {
		rw.WriteHeader(http.StatusOK)
	}
	return rw.ResponseWriter.Write(p)
}

// Unwrap provides access to the underlying ResponseWriter for http.ResponseController.
func (rw *responseWriterRecorder) Unwrap() http.ResponseWriter {
	return rw.ResponseWriter
}

// Flush forwards flush events to the underlying writer, preserving SSE streaming behavior.
func (rw *responseWriterRecorder) Flush() {
	if !rw.wroteHeader {
		rw.WriteHeader(http.StatusOK)
	}
	if flusher, ok := rw.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

// SecurityHeadersMiddleware adds defensive HTTP security headers according to OWASP guidelines.
func SecurityHeadersMiddleware(secure bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-eval'; style-src 'self'; img-src 'self' data: https: http:; media-src 'self' blob: data: http: https:; frame-src 'self' https://www.youtube-nocookie.com https://www.youtube.com; connect-src 'self' http: https:; object-src 'none'; base-uri 'self'; frame-ancestors 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Permissions-Policy", "accelerometer=(), camera=(), geolocation=(), gyroscope=(), magnetometer=(), microphone=(), payment=(), usb=()")
		if secure {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

// LoggingMiddleware logs incoming HTTP requests with timing and status code using structured slog.
func LoggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rw := &responseWriterRecorder{
			ResponseWriter: w,
			statusCode:     http.StatusOK,
		}
		next.ServeHTTP(rw, r)
		// Health checks (Docker's every 30 seconds) are logged only when failing.
		if (r.URL.Path == "/healthz" || r.URL.Path == "/readyz") && rw.statusCode == http.StatusOK {
			return
		}

		slog.Info("http request",
			"method", r.Method,
			"path", logPath(r.URL.Path),
			"status", rw.statusCode,
			"duration", time.Since(start),
		)
	})
}

// logValue is a value from a request as logs show it: line breaks encoded,
// so it cannot start a log line of its own.
func logValue(v string) string {
	return strings.ReplaceAll(strings.ReplaceAll(v, "\r", "%0D"), "\n", "%0A")
}

// LogError is an error as logs show it: its line breaks encoded, as it can
// quote request values. The web app logs errors with it too.
func LogError(err error) string { return logError(err) }

// logError is an error as logs show it: it can quote request values (a
// hash, an address), so its line breaks are encoded like logValue's.
func logError(err error) string {
	if err == nil {
		return ""
	}
	return logValue(err.Error())
}

// logPath is a request path as logs show it: a share link's token, which
// works for anyone holding it, is left out, and line breaks are shown
// encoded, as they were sent.
func logPath(path string) string {
	path = logValue(path)
	if rest, ok := strings.CutPrefix(path, "/s/"); ok {
		if _, file, found := strings.Cut(rest, "/"); found {
			return "/s/…/" + file
		}
		return "/s/…"
	}
	return path
}

// RecoveryMiddleware gracefully catches panics in any downstream handler,
// logs a structured stack trace via slog, and returns HTTP 500 without crashing the server.
func RecoveryMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rw := &responseWriterRecorder{ResponseWriter: w}
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("panic recovered in HTTP handler",
					"method", r.Method,
					"path", logPath(r.URL.Path),
					"panic", fmt.Sprintf("%v", rec),
				)
				if !rw.wroteHeader {
					http.Error(rw, "Internal Server Error", http.StatusInternalServerError)
				}
			}
		}()
		next.ServeHTTP(rw, r)
	})
}

func logSSEError(r *http.Request, operation string, err error) {
	if err == nil || errors.Is(err, context.Canceled) || r.Context().Err() != nil {
		return
	}
	slog.Warn("SSE write failed", "operation", operation, "path", logPath(r.URL.Path), "error", err)
}

// MovedTo answers a page that moved with a permanent redirect to path,
// keeping the query, so saved links still open it.
func MovedTo(path string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		to := path
		if r.URL.RawQuery != "" {
			to += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, to, http.StatusMovedPermanently) // #nosec G710 -- a fixed path on this server; only the query is the visitor's
	}
}
