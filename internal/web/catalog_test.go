package web_test

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/config"
	"github.com/lieranderl/moviestracker-app/internal/releases"
	"github.com/lieranderl/moviestracker-app/internal/sources"
	"github.com/lieranderl/moviestracker-app/internal/tmdb"
	"github.com/lieranderl/moviestracker-app/internal/web"
)

// withTMDB is cfg with the catalog served by a stand-in for TMDB (the
// external boundary), which knows Dune and Severance and whose search finds
// Dune.
func withTMDB(t *testing.T, cfg web.Config) web.Config {
	t.Helper()
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/3/movie/438631":
			_, _ = w.Write([]byte(`{"id":438631,"title":"Dune","original_title":"Dune","poster_path":"/d.jpg","release_date":"2021-09-15","recommendations":{"results":[{"id":329865,"title":"Arrival","poster_path":"/a.jpg","release_date":"2016-11-10"},{"id":335984,"title":"Blade Runner 2049","poster_path":"/b.jpg","release_date":"2017-10-04"}]}}`))
			return
		case "/3/tv/95396":
			_, _ = w.Write([]byte(`{"id":95396,"name":"Severance","original_name":"Severance","poster_path":"/s.jpg","first_air_date":"2022-02-17","seasons":[{"season_number":1,"name":"Season 1","air_date":"2022-02-17","episode_count":9}],"last_episode_to_air":{"season_number":1,"episode_number":9,"name":"The We We Are","air_date":"2026-09-30"}}`))
			return
		case "/3/movie/1":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"status_code":34}`))
			return
		}
		if r.URL.Path == "/3/search/multi" {
			_, _ = w.Write([]byte(`{"page":1,"total_pages":1,"results":[{"media_type":"movie","id":438631,"title":"Dune","original_title":"Dune","release_date":"2021-09-15"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"page":1,"total_pages":1,"results":[]}`))
	}))
	t.Cleanup(fake.Close)
	cfg.Sources = sources.Connector{TMDBBaseURL: fake.URL}.Connect(config.Sources{TMDBKey: "tmdb-key"})
	return cfg
}

func TestASignedInUserSearchesTheCatalog(t *testing.T) {
	g := newGoogle(t)
	h := web.New(withTMDB(t, g.config()))
	page := getWith(t, h, "/search?q=dune", signIn(t, h))
	body := page.Body.String()
	if page.Code != http.StatusOK || !strings.Contains(body, `href="/movie/438631"`) {
		t.Fatalf("GET /search?q=dune = %d, want a page linking to Dune", page.Code)
	}
	for _, local := range []string{`href="/dashboard"`, `href="/movies"`, `href="/settings`} {
		if strings.Contains(body, local) {
			t.Errorf("the web app's page links to the local app's %s", local)
		}
	}
}

// tmdbDown is cfg with a TMDB that answers no request.
func tmdbDown(t *testing.T, cfg web.Config) web.Config {
	t.Helper()
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(fake.Close)
	cfg.Sources = sources.Connector{TMDBBaseURL: fake.URL}.Connect(config.Sources{TMDBKey: "tmdb-key"})
	return cfg
}

func TestHomeOffersToTryAgainWhenTMDBDoesNotAnswer(t *testing.T) {
	h := web.New(tmdbDown(t, newGoogle(t).config()))
	page := html.UnescapeString(getWith(t, h, "/", signIn(t, h)).Body.String())
	if !strings.Contains(page, "TMDB is not responding right now. Please try again.") || !strings.Contains(page, "Try again") {
		t.Error("the home page does not say TMDB is down with a way to try again")
	}
	if strings.Contains(page, "TMDB_API_KEY") || strings.Contains(page, "/settings/sources") {
		t.Error("a visitor of the cloud site is told to set TMDB up")
	}
}

func TestSignedOutVisitorsAreSentToSignIn(t *testing.T) {
	g := newGoogle(t)
	h := web.New(withTMDB(t, g.config()))
	for _, path := range []string{"/search?q=dune", "/movie/438631", "/tv/95396", "/browse/trending-movies"} {
		res := get(t, h, path)
		if want := "/?next=" + url.QueryEscape(path); res.Code != http.StatusSeeOther || res.Header().Get("Location") != want {
			t.Errorf("GET %s signed out = %d to %q, want 303 to %s", path, res.Code, res.Header().Get("Location"), want)
		}
	}
}

// withReleases is cfg with the backend's latest-releases feed holding Dune.
func withReleases(cfg web.Config) web.Config {
	cfg.Releases = releases.NewMemory(map[releases.Feed][]releases.Release{
		releases.Latest: {{ID: 438631, Title: "Дюна", OriginalTitle: "Dune", PosterPath: "/d.jpg", FoundAt: now}},
	})
	return cfg
}

func TestTheHomeRowsShowTheLatestReleases(t *testing.T) {
	g := newGoogle(t)
	h := web.New(withReleases(withTMDB(t, g.config())))
	session := signIn(t, h)
	rows := getWith(t, h, "/api/discover", session).Body.String()
	if !strings.Contains(rows, `id="discover-latest-releases"`) || !strings.Contains(rows, `href="/movie/438631"`) {
		t.Error("the home rows do not show the latest releases with Dune")
	}
	page := getWith(t, h, "/browse/latest-releases", session)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `href="/movie/438631"`) {
		t.Errorf("GET /browse/latest-releases = %d, want the whole list with Dune", page.Code)
	}
}

// The Releases rail opens on Latest. When Latest has nothing, it moves on
// to the first list that has titles, unless the user already picked one;
// with no releases at all, the rail and its chip go away.
func TestTheReleasesRailOpensOnAListThatHasTitles(t *testing.T) {
	g := newGoogle(t)
	cfg := withTMDB(t, g.config())
	cfg.Releases = releases.NewMemory(map[releases.Feed][]releases.Release{
		releases.HDR10: {{ID: 438631, Title: "Дюна", OriginalTitle: "Dune", PosterPath: "/d.jpg", FoundAt: now}},
	})
	h := web.New(cfg)
	session := signIn(t, h)

	home := getWith(t, h, "/", session).Body.String()
	if !strings.Contains(home, `id="settle-home-releases"`) {
		t.Fatal("the releases rail has nowhere to be settled once its lists arrive")
	}
	rows := html.UnescapeString(getWith(t, h, "/api/discover", session).Body.String())
	if !strings.Contains(rows, `id="tab-discover-latest-releases" class="hidden"`) {
		t.Error("the empty Latest list keeps its tab")
	}
	want := `data-init="$homeTabReleases == 'discover-latest-releases' && ($homeTabReleases = 'discover-hdr10-releases')"`
	if !strings.Contains(rows, want) {
		t.Errorf("the releases rail does not move on to HDR10; want %s in\n%s", want, rows)
	}
}

func TestARailWithNoTitlesAtAllGoesAwayWithItsChip(t *testing.T) {
	g := newGoogle(t)
	cfg := withTMDB(t, g.config())
	cfg.Releases = releases.NewMemory(nil)
	h := web.New(cfg)
	session := signIn(t, h)

	home := getWith(t, h, "/", session).Body.String()
	if !strings.Contains(home, `id="chip-home-releases"`) {
		t.Fatal("the releases chip has no id to hide it by")
	}
	rows := getWith(t, h, "/api/discover", session).Body.String()
	for _, want := range []string{`id="home-releases" class="hidden"`, `id="chip-home-releases" class="hidden"`} {
		if !strings.Contains(rows, want) {
			t.Errorf("an empty releases rail lacks %s", want)
		}
	}
}

// countingFeeds is a stand-in for Firestore's feeds that counts its reads.
type countingFeeds struct {
	mu    sync.Mutex
	reads int
}

// Page counts the read and, like Firestore, takes a moment to answer.
func (c *countingFeeds) Page(context.Context, releases.Feed, int) (tmdb.Page, error) {
	c.mu.Lock()
	c.reads++
	c.mu.Unlock()
	time.Sleep(50 * time.Millisecond)
	return tmdb.Page{Page: 1, TotalPages: 1}, nil
}

func (c *countingFeeds) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reads
}

func TestReleaseFeedsAreReadAtMostEveryFiveMinutes(t *testing.T) {
	g := newGoogle(t)
	feeds := &countingFeeds{}
	cfg := withTMDB(t, g.config())
	cfg.Releases = feeds
	clock := now
	cfg.Now = func() time.Time { return clock }
	h := web.New(cfg)
	session := signIn(t, h)

	getWith(t, h, "/api/discover", session)
	first := feeds.count()
	clock = clock.Add(4 * time.Minute)
	getWith(t, h, "/api/discover", session)
	if got := feeds.count(); got != first {
		t.Errorf("feeds read %d times within five minutes, want %d", got, first)
	}
	clock = clock.Add(2 * time.Minute)
	getWith(t, h, "/api/discover", session)
	if got := feeds.count(); got != 2*first {
		t.Errorf("feeds read %d times after five minutes, want %d", got, 2*first)
	}
}

func TestManyHomePagesAtOnceReadEachFeedOnce(t *testing.T) {
	g := newGoogle(t)
	feeds := &countingFeeds{}
	cfg := withTMDB(t, g.config())
	cfg.Releases = feeds
	h := web.New(cfg)
	cookie := sessionCookie(signIn(t, h))

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			req := httptest.NewRequest(http.MethodGet, "/api/discover", nil)
			req.AddCookie(cookie)
			h.ServeHTTP(httptest.NewRecorder(), req)
		})
	}
	wg.Wait()
	if got := feeds.count(); got != 3 {
		t.Errorf("8 home pages at once read the feeds %d times, want 3 (once each)", got)
	}
}

func TestReleaseRowsShowPostersInTheVisitorsLanguage(t *testing.T) {
	// TMDB, the external boundary, has Dune's poster in each language; the
	// backend keeps the Russian one with the release.
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/3/movie/438631" {
			poster := "/dune-en.jpg"
			if strings.HasPrefix(r.URL.Query().Get("language"), "ru") {
				poster = "/dune-ru.jpg"
			}
			_, _ = w.Write([]byte(`{"id":438631,"title":"Dune","poster_path":"` + poster + `"}`))
			return
		}
		_, _ = w.Write([]byte(`{"page":1,"total_pages":1,"results":[]}`))
	}))
	t.Cleanup(fake.Close)
	g := newGoogle(t)
	cfg := g.config()
	cfg.Sources = sources.Connector{TMDBBaseURL: fake.URL}.Connect(config.Sources{TMDBKey: "tmdb-key"})
	cfg.Releases = releases.NewMemory(map[releases.Feed][]releases.Release{
		releases.Latest: {{ID: 438631, Title: "Дюна", OriginalTitle: "Dune", PosterPath: "/dune-ru.jpg", FoundAt: now}},
	})
	h := web.New(cfg)
	session := signIn(t, h)

	for lang, want := range map[string]string{"en": "/dune-en.jpg", "ru": "/dune-ru.jpg"} {
		req := httptest.NewRequest(http.MethodGet, "/api/discover", nil)
		req.Header.Set("Accept-Language", lang)
		for _, c := range session.Result().Cookies() {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if body := rec.Body.String(); !strings.Contains(body, want) {
			t.Errorf("%s visitor: the latest releases lack the poster %s; images: %v", lang, want, regexp.MustCompile(`image.tmdb.org[^"]*`).FindAllString(body, -1))
		}
	}
}

func TestEverySignedInPageCanCheckTheVisitorsTorrentServer(t *testing.T) {
	g := newGoogle(t)
	h := web.New(withTMDB(t, g.config()))
	session := signIn(t, h)
	for _, path := range []string{"/", "/search?q=dune", "/favorites", "/movie/438631", "/torrents"} {
		body := getWith(t, h, path, session).Body.String()
		for _, want := range []string{`id="ts-nav-status"`, "tsCheck(el, $_tsNavUrl)", "localStorage.getItem(&#39;mt-ts-selected&#39;)"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: the navbar does not check the picked TorrentServer from the browser: lacks %q", path, want)
			}
		}
		if strings.Contains(body, "/api/torrents/state") {
			t.Errorf("%s asks the server for a TorrentServer only the browser can reach", path)
		}
		helpers, datastar := strings.Index(body, `src="/static/torrent-server.js?v=`), strings.Index(body, `src="/static/datastar.js?v=`)
		if helpers < 0 || helpers > datastar {
			t.Errorf("%s loads torrent-server.js at %d and datastar.js at %d: the navbar's check needs the helpers first", path, helpers, datastar)
		}
		if n := strings.Count(body, `src="/static/torrent-server.js?v=`); n > 1 {
			t.Errorf("%s loads torrent-server.js %d times", path, n)
		}
	}
}

func TestPickingAnotherTorrentServerChecksItInTheNavbarAtOnce(t *testing.T) {
	g := newGoogle(t)
	h := web.New(withTMDB(t, g.config()))
	session := signIn(t, h)
	for _, path := range []string{"/torrents", "/movie/438631"} {
		if body := getWith(t, h, path, session).Body.String(); !strings.Contains(body, "$_tsNavUrl = $tsSelected") {
			t.Errorf("%s: picking a TorrentServer does not tell the navbar", path)
		}
	}
}

func TestASlowTMDBDoesNotHoldUpTheReleaseRows(t *testing.T) {
	// TMDB answers Dune's poster at once but never Arrival's.
	stuck := make(chan struct{})
	t.Cleanup(func() { close(stuck) })
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/3/movie/438631":
			_, _ = w.Write([]byte(`{"id":438631,"poster_path":"/dune-en.jpg"}`))
		case "/3/movie/329865":
			select {
			case <-stuck:
			case <-r.Context().Done():
			}
		default:
			_, _ = w.Write([]byte(`{"page":1,"total_pages":1,"results":[]}`))
		}
	}))
	t.Cleanup(fake.Close)
	g := newGoogle(t)
	cfg := g.config()
	cfg.Sources = sources.Connector{TMDBBaseURL: fake.URL}.Connect(config.Sources{TMDBKey: "tmdb-key"})
	cfg.Releases = releases.NewMemory(map[releases.Feed][]releases.Release{
		releases.Latest: {
			{ID: 438631, Title: "Дюна", OriginalTitle: "Dune", PosterPath: "/dune-ru.jpg", FoundAt: now},
			{ID: 329865, Title: "Прибытие", OriginalTitle: "Arrival", PosterPath: "/arrival-ru.jpg", FoundAt: now.Add(-time.Hour)},
		},
	})
	h := web.New(cfg)
	session := signIn(t, h)

	start := time.Now()
	body := getWith(t, h, "/api/discover", session).Body.String()
	if took := time.Since(start); took > 4*time.Second {
		t.Errorf("the release rows took %s: a slow poster should not hold them up past the page's wait", took.Round(time.Second))
	}
	for _, want := range []string{"/dune-en.jpg", "/arrival-ru.jpg"} {
		if !strings.Contains(body, want) {
			t.Errorf("the latest releases lack %s: an answered poster is used, an unanswered one stays the backend's", want)
		}
	}
}
