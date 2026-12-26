// Package web is Moviestracker's cloud web app (cmd/web): the catalog and
// accounts are served from Cloud Run, while each visitor's browser talks to
// their own torrent server. The server never reaches a visitor's torrent server.
package web

import (
	"cmp"
	"context"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/a-h/templ"
	"github.com/lieranderl/moviestracker-app/internal/auth"
	"github.com/lieranderl/moviestracker-app/internal/config"
	"github.com/lieranderl/moviestracker-app/internal/handlers"
	"github.com/lieranderl/moviestracker-app/internal/i18n"
	"github.com/lieranderl/moviestracker-app/internal/releases"
	"github.com/lieranderl/moviestracker-app/internal/sources"
	"github.com/lieranderl/moviestracker-app/internal/store"
	"github.com/lieranderl/moviestracker-app/internal/tmdb"
	"github.com/lieranderl/moviestracker-app/internal/views"
	webstatic "github.com/lieranderl/moviestracker-app/static"
)

// Config holds what the web app needs to serve requests.
type Config struct {
	// BaseURL is where visitors reach the app (https://… on Cloud Run,
	// http://localhost:8080 locally); Google sends them back under it.
	BaseURL string
	// SessionKey signs the cookies of signed-in visitors.
	SessionKey []byte
	// Google is the OAuth client visitors sign in with.
	Google Google
	// Store keeps each user's preferences and favourites; nil keeps them in
	// memory until the app stops.
	Store store.Store
	// Sources are the TMDB, JacRed and IMDb clients of the catalog; a nil
	// one is a service not configured.
	Sources sources.Clients
	// Releases are the backend's release feeds, shown as catalog rows; nil
	// has none.
	Releases releases.Source
	// Now is the clock; nil is the wall clock.
	Now func() time.Time
}

// app is the web app's state behind its routes.
type app struct {
	cfg          Config
	signer       signer
	catalog      *handlers.Catalog
	progress     *handlers.Progress
	library      *handlers.Library      // users' library summaries, kept until their library changes
	feeds        *cachedFeeds           // the backend's release feeds, as the home rows read them
	titles       *titleMatches          // titles matched to the names of visitors' torrents
	titleMatcher *handlers.TitleMatcher // looks the names' titles up on TMDB
}

func (a *app) now() time.Time {
	if a.cfg.Now != nil {
		return a.cfg.Now()
	}
	return time.Now()
}

// signInReady says whether visitors can sign in: the Google client and a
// session key long enough to sign with are set.
func (a *app) signInReady() bool {
	return a.cfg.Google.ClientID != "" && a.cfg.Google.ClientSecret != "" && a.cfg.BaseURL != "" && len(a.cfg.SessionKey) >= 32
}

// New returns the web app's HTTP handler: panic recovery, the security
// headers (HSTS too, as Cloud Run serves HTTPS only), request logs,
// cross-origin (CSRF) protection and the visitor's language around the
// routes.
func New(cfg Config) http.Handler {
	cfg.Google.AuthURL = cmp.Or(cfg.Google.AuthURL, "https://accounts.google.com/o/oauth2/v2/auth")
	cfg.Google.TokenURL = cmp.Or(cfg.Google.TokenURL, "https://oauth2.googleapis.com/token")
	if cfg.Store == nil {
		cfg.Store = store.NewMemory()
	}
	if cfg.Releases == nil {
		cfg.Releases = releases.NewMemory(nil)
	}
	clock := cfg.Now
	if clock == nil {
		clock = time.Now
	}
	var posters tmdb.PosterProvider
	if cfg.Sources.Details != nil {
		posters = posterProvider(cfg.Sources.Details)
	}
	feeds := newCachedFeeds(cfg.Releases, posters, clock)
	if cfg.Sources.Details != nil {
		cfg.Sources.Details = releaseLists{DetailsProvider: cfg.Sources.Details, feeds: feeds}
	}
	a := &app{cfg: cfg, signer: signer{key: cfg.SessionKey}, feeds: feeds}
	a.titles = &titleMatches{pages: map[string]string{}}
	a.titleMatcher = a.newTitleMatcher(a.titles)
	a.catalog = handlers.NewCatalog(func() *sources.Clients { return &a.cfg.Sources }, a.catalogUser, "/", catalogTimeout)
	a.catalog.KeepDiscoveryPresets(handlers.NewDiscoveryPresets(a.cfg.Store, a.userID, a.catalog))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "ready\n")
	})
	mux.Handle("GET /static/", webstatic.Handler())
	mux.HandleFunc("GET /{$}", a.handleHome)
	mux.HandleFunc("GET "+views.PrivacyPath, a.handlePrivacy)
	mux.HandleFunc("GET /robots.txt", a.handleRobots)
	mux.HandleFunc("GET /sitemap.xml", a.handleSitemap)
	a.catalog.Register(mux, "")
	mux.HandleFunc("GET "+signInPath, a.handleSignIn)
	mux.HandleFunc("GET "+signInPath+"/callback", a.handleSignInCallback)
	mux.HandleFunc("POST /api/logout", a.handleSignOut)
	mux.HandleFunc("GET /favorites", a.handleFavoritesPage)
	mux.HandleFunc("GET "+views.AccountPath, a.handleAccountPage)
	mux.HandleFunc("GET /account/export", a.handleAccountExport)
	mux.HandleFunc("POST /api/account/delete", a.handleAccountDelete)
	mux.HandleFunc("GET /alerts", a.handleAlertsPage)
	mux.HandleFunc("GET /api/alerts/count", a.handleAlertsCount)
	mux.HandleFunc("POST /api/alerts/seen", a.handleMarkAllAlertsSeen)
	mux.HandleFunc("POST /api/alerts/mute", a.handleMuteAlerts)
	mux.HandleFunc("POST /api/alerts/feeds", a.handleAlertFeed)
	mux.HandleFunc("GET /api/favorites/state", a.handleFavoriteState)
	mux.HandleFunc("POST /api/favorites", a.handleAddFavorite)
	mux.HandleFunc("DELETE /api/favorites", a.handleRemoveFavorite)
	mux.HandleFunc("GET /torrents", a.handleTorrentServerPage)
	mux.HandleFunc("GET /torrserver", handlers.MovedTo("/torrents"))
	mux.HandleFunc("GET /api/ts/selector", a.handleTorrentServerSelector)
	mux.HandleFunc("POST /api/torrservers", a.handleAddTorrentServer)
	mux.HandleFunc("PUT /api/torrservers/{id}", a.handleEditTorrentServer)
	mux.HandleFunc("DELETE /api/torrservers/{id}", a.handleRemoveTorrentServer)
	mux.HandleFunc("POST /api/ts/torrents", a.handleTorrents)
	mux.HandleFunc("POST /api/ts/recent", a.handleRecentTorrents)
	mux.HandleFunc("POST /api/ts/player", a.handlePlayer)
	mux.HandleFunc("POST /api/ts/player-stats", a.handlePlayerStats)
	mux.HandleFunc("POST /api/ts/files", a.handlePlayerFiles)
	mux.HandleFunc("POST /api/ts/add-result", a.handleBrowserAddResult)
	a.progress = handlers.NewProgress(a.cfg.Store, a.userID, nil)
	a.progress.ReadRelayedWith(relayedTorrent)
	a.progress.Register(mux)
	handlers.NewCompletion(a.cfg.Store, a.cfg.Store, a.cfg.Store, a.userID).Register(mux)
	a.catalog.ShowProgress(a.progress)
	filters := handlers.NewReleaseFilterPrefs(a.cfg.Store, a.userID)
	filters.Register(mux)
	a.catalog.RememberReleaseFilters(filters)
	titleStates := handlers.NewTitleStates(a.cfg.Store, a.userID, a.catalog)
	titleStates.RateFrom(a.cfg.Store)
	a.library = handlers.NewLibrary(a.cfg.Store, a.cfg.Store.Favorites, a.cfg.Store.LibraryStamp)
	a.library.Consider(a.cfg.Store, a.cfg.Store)
	handlers.NewRecommendations(a.library, a.userID, a.catalog).Register(mux)
	a.catalog.ExcludeFromPicks(a.library.MarkedFor(a.userID))
	a.catalog.PickFromWatchlist(a.cfg.Store, a.userID)
	titleStates.Register(mux)
	episodes := handlers.NewEpisodes(a.cfg.Store, a.userID, a.catalog)
	episodes.UseFileMappings(a.cfg.Store)
	episodes.Register(mux)
	handlers.NewEpisodeMappings(a.cfg.Store, a.userID, a.catalog, nil).Register(mux)
	handlers.NewFollows(a.cfg.Store, a.userID, a.catalog).Register(mux)
	handlers.NewReviews(a.cfg.Store, a.cfg.Store, a.userID, a.catalog).Register(mux)
	handlers.NewCustomLists(a.cfg.Store, a.cfg.Store, a.userID, a.catalog).Register(mux)
	a.progress.MarkFinishedMoviesIn(titleStates)
	a.progress.MarkFinishedEpisodesIn(episodes)
	mux.HandleFunc("POST /api/language", handlers.SetLanguage(a.secure(), a.saveLanguage))
	app := http.NewCrossOriginProtection().Handler(handlers.Language(webSite(handlers.SignedIn(a.userID, mux), cfg.BaseURL)))
	return handlers.RecoveryMiddleware(handlers.SecurityHeadersMiddleware(true, handlers.LoggingMiddleware(a.sessionContext(app))))
}

// handleHome is the catalog's home page for a signed-in visitor, and the
// sign-in page for the others, leading back to the page that sent them
// (?next=). While the store cannot tell which of the two someone is, it says
// so: signing in again would not help.
func (a *app) handleHome(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := a.currentUser(r); ok {
		a.catalog.Home(w, r)
		return
	}
	if a.checked(r).unread {
		w.WriteHeader(http.StatusServiceUnavailable)
		if err := views.WebAccountUnread().Render(r.Context(), w); err != nil {
			slog.Warn("render failed", "page", "home", "error", err)
		}
		return
	}
	if err := views.WebSignIn(a.signInPosters(r.Context()), r.URL.Query().Get("next")).Render(r.Context(), w); err != nil {
		slog.Warn("render failed", "page", "home", "error", err)
	}
}

// handlePrivacy is the privacy policy, for everyone.
func (a *app) handlePrivacy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := views.WebPrivacy().Render(r.Context(), w); err != nil {
		slog.Warn("render failed", "page", "privacy", "error", err)
	}
}

// signInPosters are this week's trending posters for the sign-in page, or
// none when TMDB is not set up or does not answer in time. The catalog is
// the one the signed-in home page shows and caches, so it is fetched with
// the home page's own timeout, apart from this request: the page waits for
// it only briefly, and a slow TMDB still leaves a whole catalog behind.
func (a *app) signInPosters(ctx context.Context) []tmdb.MediaItem {
	provider := a.cfg.Sources.Catalog
	if provider == nil {
		return nil
	}
	fetched := make(chan []tmdb.MediaItem, 1)
	go func() {
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), catalogTimeout)
		defer cancel()
		c, err := provider.GetCatalog(fetchCtx)
		if err != nil {
			slog.Warn("sign-in posters unavailable", "error", err)
		}
		fetched <- views.SignInPosters(c)
	}()
	select {
	case posters := <-fetched:
		return posters
	case <-time.After(signInPostersWait):
		return nil
	case <-ctx.Done():
		return nil
	}
}

// signInPostersWait keeps a slow TMDB from holding up the sign-in page.
const signInPostersWait = 2 * time.Second

// saveLanguage keeps the language a signed-in user picked, so their other
// browsers follow it when they sign in there.
func (a *app) saveLanguage(r *http.Request, lang i18n.Lang) {
	user, ok := a.currentUser(r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	if err := a.cfg.Store.SavePreferences(ctx, user.ID, store.Preferences{Language: string(lang)}); err != nil {
		slog.Warn("saving a user's language failed", "error", err)
	}
}

// handleSignOut forgets the visitor's session.
func (a *app) handleSignOut(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, a.cookie(sessionCookie, "", "/", -1))
	handlers.Navigate(w, r, "/")
}

// catalogTimeout bounds the TMDB lookups of one catalog page, as in the
// local app.
const catalogTimeout = 8 * time.Second

// catalogUser is the signed-in visitor as the catalog's pages show them:
// their Google name and email, never an administrator.
func (a *app) catalogUser(r *http.Request) *auth.User {
	user, ok := a.currentUser(r)
	if !ok {
		return nil
	}
	return &auth.User{Username: user.Email, Name: user.Name, Role: config.RoleViewer, Picture: user.Picture}
}

// posterProvider is details' posters by language, when it gives them.
func posterProvider(details tmdb.DetailsProvider) tmdb.PosterProvider {
	posters, _ := details.(tmdb.PosterProvider)
	return posters
}

// torrentServerCheck is how the web app's navbar learns whether the visitor's
// torrent server answers: this server cannot reach it, so the browser checks the
// one last picked ($_tsNavUrl, which the pages that pick one update), at
// once when the pick changes and again every minute. tsCheck fires
// ts-status on the element.
var torrentServerCheck = templ.OrderedAttributes{
	{Key: "data-signals:_ts-nav-url", Value: "localStorage.getItem('mt-ts-selected') || ''"},
	{Key: "data-effect", Value: "$_tsNavUrl ? tsCheck(el, $_tsNavUrl) : ($_tsNav = 'none')"},
	{Key: "data-on-interval__duration.60s", Value: "$_tsNavUrl && tsCheck(el, $_tsNavUrl)"},
	{Key: "data-on:ts-status", Value: "$_tsNav = evt.detail.checking ? 'checking' : (evt.detail.ok ? 'online' : 'offline')"},
}

// recentTorrents lists, for home's first row, the torrents of the server
// last picked: the browser lists them (this server cannot reach it) and
// posts them to /api/ts/recent, which renders the row; again while their
// titles are being matched (_tsRecentMatching).
var recentTorrents = templ.OrderedAttributes{
	{Key: "data-signals:_ts-recent-url", Value: "localStorage.getItem('mt-ts-selected') || ''"},
	{Key: "data-signals:_ts-recent-matching", Value: "false"},
	{Key: "data-effect", Value: "$_tsRecentUrl && tsList(el, $_tsRecentUrl)"},
	{Key: "data-on-interval__duration.3s", Value: "$_tsRecentUrl && $_tsRecentMatching && tsList(el, $_tsRecentUrl, true)"},
	{Key: "data-on:ts-torrents", Value: "@post('/api/ts/recent', {payload: evt.detail})"},
}

// webSite marks every page as the web app's, served at baseURL, so shared
// views show its navigation and canonical addresses, and lead back to the
// page after signing in.
func webSite(next http.Handler, baseURL string) http.Handler {
	site := views.Site{Cloud: true, BaseURL: baseURL, TorrentServerCheck: torrentServerCheck, RecentTorrents: recentTorrents}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		site := site
		site.SignIn = handlers.SignInFrom(r, "/")
		next.ServeHTTP(w, r.WithContext(views.WithSite(r.Context(), site)))
	})
}
