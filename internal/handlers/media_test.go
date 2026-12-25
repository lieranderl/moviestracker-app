package handlers

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/i18n"
	"github.com/lieranderl/moviestracker-app/internal/jacred"
	"github.com/lieranderl/moviestracker-app/internal/tmdb"
)

// fakeTMDBDetails is the TMDB boundary for page handlers.
type fakeTMDBDetails struct {
	movies  map[int]*tmdb.MovieDetails
	series  map[int]*tmdb.TVDetails
	seasons map[string]*tmdb.Season
	people  map[int]*tmdb.Person
	search  map[string]*tmdb.SearchResults
	// searchIn answers searches made in a language other than English,
	// whose titles TMDB sends in that language.
	searchIn map[i18n.Lang]map[string]*tmdb.SearchResults
	lists    map[tmdb.List][]tmdb.MediaItem
	// pages is each list's page count for ListPage, which makes 20 titles a
	// page, ids page*100+n; pageItems overrides a page's titles.
	pages     map[tmdb.List]int
	pageItems map[tmdb.List]map[int][]tmdb.MediaItem
	err       error
	// discovered is what Discover answers: its titles and page count;
	// genres are each kind's genres.
	discovered    tmdb.Page
	discoverPages map[int][]tmdb.MediaItem // overrides discovered's titles by page
	genres        map[string][]tmdb.Genre
	genresErr     error

	titleIn  map[i18n.Lang]map[string]tmdb.MediaItem
	titleErr error

	mu       sync.Mutex
	asked    []string // "list page" asked of ListPage
	discover []string // "query page" asked of Discover
}

func (f *fakeTMDBDetails) Discover(_ context.Context, q tmdb.DiscoverQuery, page int) (tmdb.Page, error) {
	f.mu.Lock()
	f.discover = append(f.discover, fmt.Sprintf("%+v %d", q, page))
	f.mu.Unlock()
	if f.err != nil {
		return tmdb.Page{}, f.err
	}
	p := f.discovered
	p.Page = page
	if items, ok := f.discoverPages[page]; ok {
		p.Items = items
	}
	return p, nil
}

func (f *fakeTMDBDetails) Genres(_ context.Context, mediaType string) ([]tmdb.Genre, error) {
	if f.genresErr != nil {
		return nil, f.genresErr
	}
	return f.genres[mediaType], f.err
}

func (f *fakeTMDBDetails) ListPage(_ context.Context, list tmdb.List, page int) (tmdb.Page, error) {
	f.mu.Lock()
	f.asked = append(f.asked, fmt.Sprintf("%s %d", list, page))
	f.mu.Unlock()
	if f.err != nil {
		return tmdb.Page{}, f.err
	}
	total := f.pages[list]
	if page > total {
		return tmdb.Page{Page: page, TotalPages: total}, nil
	}
	mediaType := "movie"
	if strings.Contains(string(list), "tv/") {
		mediaType = "tv"
	}
	items, ok := f.pageItems[list][page]
	if !ok {
		for n := range 20 {
			items = append(items, tmdb.MediaItem{ID: page*100 + n, Title: fmt.Sprintf("Title %d", page*100+n), MediaType: mediaType})
		}
	}
	return tmdb.Page{Items: items, Page: page, TotalPages: total}, nil
}

func (f *fakeTMDBDetails) listsAsked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.asked...)
}

func (f *fakeTMDBDetails) List(_ context.Context, list tmdb.List) ([]tmdb.MediaItem, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.lists[list], nil
}

func lookup[T any](m map[int]*T, id int, err error) (*T, error) {
	if err != nil {
		return nil, err
	}
	if v, ok := m[id]; ok {
		return v, nil
	}
	return nil, tmdb.ErrNotFound
}

func (f *fakeTMDBDetails) Movie(_ context.Context, id int) (*tmdb.MovieDetails, error) {
	return lookup(f.movies, id, f.err)
}

// Title answers names in the language asked: titleIn holds them by
// language and "kind-id"; titleErr fails every lookup.
func (f *fakeTMDBDetails) Title(ctx context.Context, kind string, id int) (tmdb.MediaItem, error) {
	if f.titleErr != nil {
		return tmdb.MediaItem{}, f.titleErr
	}
	if it, ok := f.titleIn[i18n.FromContext(ctx)][fmt.Sprintf("%s-%d", kind, id)]; ok {
		return it, nil
	}
	return tmdb.MediaItem{}, tmdb.ErrNotFound
}

func (f *fakeTMDBDetails) TV(_ context.Context, id int) (*tmdb.TVDetails, error) {
	return lookup(f.series, id, f.err)
}

func (f *fakeTMDBDetails) Season(_ context.Context, tvID, n int) (*tmdb.Season, error) {
	if s, ok := f.seasons[fmt.Sprintf("%d/%d", tvID, n)]; ok {
		return s, nil
	}
	return nil, tmdb.ErrNotFound
}

func (f *fakeTMDBDetails) Person(_ context.Context, id int) (*tmdb.Person, error) {
	return lookup(f.people, id, f.err)
}

func (f *fakeTMDBDetails) Search(ctx context.Context, q string) (*tmdb.SearchResults, error) {
	if f.err != nil {
		return nil, f.err
	}
	if lang := i18n.FromContext(ctx); lang != i18n.English {
		if r, ok := f.searchIn[lang][q]; ok {
			return r, nil
		}
		return &tmdb.SearchResults{Query: q}, nil
	}
	if r, ok := f.search[q]; ok {
		return r, nil
	}
	return &tmdb.SearchResults{Query: q}, nil
}

// fakeJacRed is the JacRed boundary.
type fakeJacRed struct {
	mu      sync.Mutex
	queries []jacred.Query
	results []jacred.Result
	err     error
}

func (f *fakeJacRed) Search(_ context.Context, q jacred.Query) ([]jacred.Result, error) {
	f.mu.Lock()
	f.queries = append(f.queries, q)
	f.mu.Unlock()
	return f.results, f.err
}

var inception = &tmdb.MovieDetails{
	MediaItem: tmdb.MediaItem{
		ID: 27205, Title: "Inception", MediaType: "movie", ReleaseDate: "2010-07-15",
		Overview: "Cobb steals secrets from dreams.", PosterPath: "/poster.jpg", BackdropPath: "/backdrop.jpg",
		VoteAverage: 8.4, VoteCount: 37000, ImdbID: "tt1375666", TrailerKey: "YoHD9XEInc0",
	},
	OriginalTitle: "Inception", EnglishTitle: "Inception", Tagline: "Your mind is the scene of the crime.", Runtime: 148, Certification: "PG-13",
	Homepage:        "https://www.warnerbros.com/movies/inception",
	Links:           tmdb.ExternalIDs{IMDb: "tt1375666", Instagram: "inceptionmovie", Twitter: "Bad handle/../x", Wikidata: "Q25188"},
	Genres:          []tmdb.Genre{{ID: 28, Name: "Action"}},
	Cast:            []tmdb.CastMember{{ID: 6193, Name: "Leonardo DiCaprio", Character: "Cobb"}},
	Directors:       []tmdb.CrewMember{{ID: 525, Name: "Christopher Nolan", Job: "Director"}},
	Videos:          []tmdb.Video{{Key: "YoHD9XEInc0", Name: "Official Trailer", Type: "Trailer"}},
	Recommendations: []tmdb.MediaItem{{ID: 157336, Title: "Interstellar", MediaType: "movie"}},
}

// newMediaServer is a server whose engine is the seedpipe at seedpipeURL,
// when given.
func newMediaServer(t *testing.T, details *fakeTMDBDetails, torrents *fakeJacRed, seedpipeURL string) *Server {
	t.Helper()
	cfg := validTestConfig(t)
	cfg.Details = details
	cfg.Torrents = torrents
	if seedpipeURL != "" {
		WithSeedpipeAt(t, &cfg, seedpipeURL)
	}
	return newTestServerWithConfig(t, cfg)
}

func get(t *testing.T, server *Server, path string, signedInUser bool) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if signedInUser {
		req.AddCookie(signedIn(t, server))
	}
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	return rec
}

func TestMoviePageRequiresSignIn(t *testing.T) {
	server := newMediaServer(t, &fakeTMDBDetails{movies: map[int]*tmdb.MovieDetails{27205: inception}}, &fakeJacRed{}, "")

	rec := get(t, server, "/movie/27205", false)

	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("got %d %q, want 303 /login", rec.Code, rec.Header().Get("Location"))
	}
}

func TestMoviePageShowsDetailsCreditsAndSources(t *testing.T) {
	server := newMediaServer(t, &fakeTMDBDetails{movies: map[int]*tmdb.MovieDetails{27205: inception}}, &fakeJacRed{}, "")

	rec := get(t, server, "/movie/27205", true)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := html.UnescapeString(rec.Body.String())
	for _, want := range []string{
		"<title>Inception (2010) · Moviestracker</title>",
		"2h 28m", "PG-13", "Action",
		"Your mind is the scene of the crime.",
		"Christopher Nolan", `href="/person/525"`,
		"Leonardo DiCaprio", "Cobb", `href="/person/6193"`,
		`href="/movie/157336"`,
		`data-video="YoHD9XEInc0"`,
		`@get('/api/torrents?type=movie&id=27205', {filterSignals: {include: /^(sort|qual|hdr|sourceSeason)$/}})`,
		`data-init="@get('/api/torrents/status')"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("movie page missing %q", want)
		}
	}
}

func TestMoviePageShowsOverviewOnceAndOfficialLinks(t *testing.T) {
	server := newMediaServer(t, &fakeTMDBDetails{movies: map[int]*tmdb.MovieDetails{27205: inception}}, &fakeJacRed{}, "")

	body := html.UnescapeString(get(t, server, "/movie/27205", true).Body.String())

	if n := strings.Count(body, "Cobb steals secrets from dreams."); n != 1 {
		t.Errorf("overview rendered %d times, want once", n)
	}
	if strings.Contains(body, "themoviedb.org/movie") {
		t.Error("title pages must not link to TMDB")
	}
	for _, want := range []string{
		`href="https://www.warnerbros.com/movies/inception"`,
		`href="https://www.imdb.com/title/tt1375666/"`,
		`href="https://www.instagram.com/inceptionmovie/"`,
		`href="https://www.wikidata.org/wiki/Q25188"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("movie page missing link %s", want)
		}
	}
	if strings.Contains(body, "x.com/") {
		t.Error("profile ids with unexpected characters must be dropped")
	}
}

func TestSourcesAreSearchedOnlyOnRequest(t *testing.T) {
	server := newMediaServer(t, &fakeTMDBDetails{movies: map[int]*tmdb.MovieDetails{27205: inception}}, &fakeJacRed{}, "")

	body := html.UnescapeString(get(t, server, "/movie/27205", true).Body.String())

	if strings.Contains(body, `data-init="@get('/api/torrents?`) {
		t.Error("JacRed must not be queried until the user asks for sources")
	}
	if !strings.Contains(body, "Find sources") {
		t.Error("expected a Find sources button")
	}
}

func TestTorrentResultsCanBeSortedByDateSeedersOrSize(t *testing.T) {
	jr := &fakeJacRed{results: []jacred.Result{
		{Tracker: "a", Title: "Small popular", SourceURL: "https://a.example/1", Magnet: "magnet:?xt=urn:btih:aaaa", Seeders: 90, Size: 1 << 30},
		{Tracker: "b", Title: "Huge rare", SourceURL: "https://b.example/2", Magnet: "magnet:?xt=urn:btih:bbbb", Seeders: 2, Size: 60 << 30},
	}}
	server := newMediaServer(t, &fakeTMDBDetails{movies: map[int]*tmdb.MovieDetails{27205: inception}}, jr, "")

	bySize := get(t, server, "/api/torrents?type=movie&id=27205&sort=size", true).Body.String()
	if strings.Index(bySize, "Huge rare") > strings.Index(bySize, "Small popular") {
		t.Error("sort=size should list the largest release first")
	}
	bySeeders := html.UnescapeString(get(t, server, "/api/torrents?type=movie&id=27205", true).Body.String())
	if strings.Index(bySeeders, "Small popular") > strings.Index(bySeeders, "Huge rare") {
		t.Error("default sort should list the most seeded release first")
	}
	for _, want := range []string{"$sort = 'date'", "$sort = 'seeders'", "$sort = 'size'"} {
		if !strings.Contains(bySeeders, want) {
			t.Errorf("results missing sort control %q", want)
		}
	}
}

func TestUnknownMovieIsNotFound(t *testing.T) {
	server := newMediaServer(t, &fakeTMDBDetails{}, &fakeJacRed{}, "")

	for _, path := range []string{"/movie/1", "/movie/abc", "/movie/-5"} {
		if rec := get(t, server, path, true); rec.Code != http.StatusNotFound {
			t.Errorf("%s status = %d, want 404", path, rec.Code)
		}
	}
}

func TestMoviePageDegradesWhenTMDBFails(t *testing.T) {
	server := newMediaServer(t, &fakeTMDBDetails{err: errors.New("tmdb down")}, &fakeJacRed{}, "")

	rec := get(t, server, "/movie/27205", true)

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "TMDB") {
		t.Error("expected an explanation that TMDB is unavailable")
	}
}

func TestTorrentSearchStreamsProgressThenResults(t *testing.T) {
	jr := &fakeJacRed{results: []jacred.Result{
		{Tracker: "kinozal", Title: "Inception 2010 2160p HDR", SourceURL: "https://kinozal.tv/details.php?id=2",
			Magnet: "magnet:?xt=urn:btih:bbbb&dn=b", SizeName: "43.99 GB", Seeders: 40, Quality: 2160, HDR: true},
	}}
	server := newMediaServer(t, &fakeTMDBDetails{movies: map[int]*tmdb.MovieDetails{27205: inception}}, jr, "")

	rec := get(t, server, "/api/torrents?type=movie&id=27205", true)

	body := rec.Body.String()
	searching := strings.Index(body, "Searching JacRed")
	result := strings.Index(body, "Inception 2010 2160p HDR")
	if searching < 0 || result < 0 || searching > result {
		t.Fatalf("expected a searching patch followed by results, got %q", body)
	}
	if strings.Count(body, "event: datastar-patch-elements") < 2 {
		t.Errorf("expected at least two element patches")
	}
	for _, want := range []string{`data-magnet="magnet:?xt=urn:btih:bbbb&amp;dn=b"`, `href="https://kinozal.tv/details.php?id=2"`, "4K", "40"} {
		if !strings.Contains(body, want) {
			t.Errorf("results missing %q", want)
		}
	}
	if len(jr.queries) != 1 || jr.queries[0].OriginalTitle != "Inception" || jr.queries[0].Year != 2010 ||
		jr.queries[0].EnglishTitle != "Inception" || jr.queries[0].IMDbID != "tt1375666" {
		t.Errorf("JacRed queries = %+v", jr.queries)
	}
}

func TestTorrentSearchExplainsUpstreamFailure(t *testing.T) {
	server := newMediaServer(t, &fakeTMDBDetails{movies: map[int]*tmdb.MovieDetails{27205: inception}}, &fakeJacRed{err: errors.New("timeout")}, "")

	body := get(t, server, "/api/torrents?type=movie&id=27205", true).Body.String()

	if !strings.Contains(body, "JacRed is not responding") {
		t.Errorf("expected upstream failure message, got %q", body)
	}
}

func TestTorrentSearchRequiresSignIn(t *testing.T) {
	server := newMediaServer(t, &fakeTMDBDetails{}, &fakeJacRed{}, "")

	if rec := get(t, server, "/api/torrents?type=movie&id=27205", false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func postSignals(t *testing.T, server *Server, path, signals string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(signals))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Datastar-Request", "true")
	req.AddCookie(signedIn(t, server))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	return rec
}

func TestSendingAReleaseToTheEngineUsesTMDBTitleAndPoster(t *testing.T) {
	sp := NewSeedpipeDouble(t)
	server := newMediaServer(t, &fakeTMDBDetails{movies: map[int]*tmdb.MovieDetails{27205: inception}}, &fakeJacRed{}, sp.URL)

	magnet := "magnet:?xt=urn:btih:911F37B11FDC42B79A0C77AEF2F9289E9D73ECD9&dn=x"
	rec := postSignals(t, server, "/api/torrents/add?type=movie&id=27205", `{"torrMagnet":"`+magnet+`"}`)

	adds := sp.Adds()
	if len(adds) != 1 {
		t.Fatalf("engine adds = %d, want 1", len(adds))
	}
	add := adds[0]
	if add["link"] != magnet || add["title"] != "Inception (2010)" || add["poster_url"] != "https://image.tmdb.org/t/p/w500/poster.jpg" ||
		add["category"] != "movie" || add["description_url"] != "https://www.themoviedb.org/movie/27205" {
		t.Errorf("add payload = %+v", add)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Added to seedpipe") {
		t.Errorf("expected success toast, got %q", body)
	}
	if !strings.Contains(body, "/api/torrents/torrent-stats?hash=911f37b11fdc42b79a0c77aef2f9289e9d73ecd9") {
		t.Errorf("expected live progress stream for the added torrent, got %q", body)
	}
}

func TestSendingNonMagnetLinkIsRejected(t *testing.T) {
	sp := NewSeedpipeDouble(t)
	server := newMediaServer(t, &fakeTMDBDetails{movies: map[int]*tmdb.MovieDetails{27205: inception}}, &fakeJacRed{}, sp.URL)

	rec := postSignals(t, server, "/api/torrents/add?type=movie&id=27205", `{"torrMagnet":"javascript:alert(1)"}`)

	if adds := sp.Adds(); len(adds) != 0 {
		t.Fatalf("engine adds = %d, want 0", len(adds))
	}
	if !strings.Contains(rec.Body.String(), "not a magnet link") {
		t.Errorf("expected rejection toast, got %q", rec.Body.String())
	}
}

// A source search answers in the visitor's language: the season it looks
// in, and why it cannot look.
func TestASourceSearchSpeaksTheVisitorsLanguage(t *testing.T) {
	ask := func(s *Server, method, path, signals string) string {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(signals))
		req.Header.Set("Datastar-Request", "true")
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(signedIn(t, s))
		req.AddCookie(&http.Cookie{Name: "mt_lang", Value: "ru", Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		return html.UnescapeString(rec.Body.String())
	}
	series := &fakeTMDBDetails{series: map[int]*tmdb.TVDetails{1396: breakingBad}}
	noJacRed := validTestConfig(t)
	noJacRed.Details, noJacRed.Torrents = series, nil
	for name, tc := range map[string]struct {
		server                *Server
		method, path, signals string
		want                  string
	}{
		"the season searched": {newMediaServer(t, series, &fakeJacRed{}, ""), http.MethodGet, "/api/torrents?type=tv&id=1396&season=2", "", "Breaking Bad (2008) · Сезон 2"},
		"no season":           {newMediaServer(t, series, &fakeJacRed{}, ""), http.MethodGet, "/api/torrents?type=tv&id=1396", "", "Выберите сезон, чтобы искать источники."},
		"TMDB down":           {newMediaServer(t, &fakeTMDBDetails{err: errors.New("tmdb down")}, &fakeJacRed{}, ""), http.MethodGet, "/api/torrents?type=tv&id=1396&season=2", "", "Не удалось загрузить это название из TMDB, поэтому искать источники нельзя."},
		"no JacRed":           {newTestServerWithConfig(t, noJacRed), http.MethodGet, "/api/torrents?type=tv&id=1396&season=2", "", "Поиск торрентов на этом сервере не настроен."},
		"not a magnet link":   {newMediaServer(t, series, &fakeJacRed{}, ""), http.MethodPost, "/api/torrents/add?type=tv&id=1396", `{"torrMagnet":"javascript:alert(1)"}`, "Это не magnet-ссылка."},
	} {
		if body := ask(tc.server, tc.method, tc.path, tc.signals); !strings.Contains(body, tc.want) {
			t.Errorf("%s: the Russian answer lacks %q:\n%s", name, tc.want, body)
		}
	}
}

func TestTheEngineStatusReportsVersionOrOffline(t *testing.T) {
	online := newMediaServer(t, &fakeTMDBDetails{}, &fakeJacRed{}, NewSeedpipeDouble(t).URL)
	if body := get(t, online, "/api/torrents/status", true).Body.String(); !strings.Contains(body, "0.2.0") {
		t.Errorf("online status = %q, want version", body)
	}

	offline := newMediaServer(t, &fakeTMDBDetails{}, &fakeJacRed{}, "http://127.0.0.1:1")
	if body := get(t, offline, "/api/torrents/status", true).Body.String(); !strings.Contains(body, "seedpipe offline") {
		t.Errorf("offline status = %q, want seedpipe offline", body)
	}
}

// From 9 Oct 2026 jacred.su answers only with a key, and a personal key has
// a daily limit: the title page says which, and what to do.
func TestTorrentSearchSaysWhenJacRedWantsAKeyOrItsLimitIsReached(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want []string
	}{
		{jacred.ErrKeyNeeded, []string{"JacRed needs a key", "Settings → Sources"}},
		{&jacred.LimitError{Retry: 3 * time.Hour}, []string{"used up", "about 3 hours"}},
		{&jacred.LimitError{Retry: 20 * time.Minute}, []string{"used up", "20 minutes"}},
	} {
		server := newMediaServer(t, &fakeTMDBDetails{movies: map[int]*tmdb.MovieDetails{27205: inception}}, &fakeJacRed{err: tc.err}, "")
		body := get(t, server, "/api/torrents?type=movie&id=27205", true).Body.String()
		for _, want := range tc.want {
			if !strings.Contains(body, want) {
				t.Errorf("%v: page lacks %q:\n%s", tc.err, want, body)
			}
		}
	}
}

// The qualities and HDR picked before searching go to JacRed; anything else
// in ?quality= is ignored.
func TestTorrentSearchAsksForThePickedQualitiesAndHDR(t *testing.T) {
	jr := &fakeJacRed{}
	server := newMediaServer(t, &fakeTMDBDetails{movies: map[int]*tmdb.MovieDetails{27205: inception}}, jr, "")
	get(t, server, "/api/torrents?type=movie&id=27205&quality=2160,1080,999,x&hdr=1", true)
	if len(jr.queries) != 1 {
		t.Fatalf("queries = %+v", jr.queries)
	}
	q := jr.queries[0]
	if fmt.Sprint(q.Qualities) != "[2160 1080]" || !q.HDR {
		t.Errorf("query = %+v, want qualities [2160 1080] and HDR", q)
	}
}

// Quality and HDR are picked before searching: JacRed filters them, and
// changing them searches again.
func TestSourcesOfferQualityAndHDRBeforeSearching(t *testing.T) {
	server := newMediaServer(t, &fakeTMDBDetails{movies: map[int]*tmdb.MovieDetails{27205: inception}}, &fakeJacRed{}, "")
	body := html.UnescapeString(get(t, server, "/movie/27205", true).Body.String())
	for _, want := range []string{
		`aria-label="Search for qualities"`, `value="2160"`, `value="1080"`, `value="720"`, `value="480"`,
		`data-bind="qual"`, `data-bind:hdr`, "HDR only",
		`data-on:change="if ($sourcesRequested) { $sourcesRequested = true; @get(`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("sources lack %q", want)
		}
	}
}

// A tracker or voice picked among one search's releases may have none in the
// next: another season, quality or HDR starts with none picked, while
// sorting the same releases keeps the picks.
func TestAnotherSearchStartsWithNoTrackerOrVoicePicked(t *testing.T) {
	jr := &fakeJacRed{results: []jacred.Result{{Tracker: "rutor", Title: "A", Magnet: "magnet:?xt=urn:btih:aaaa"}}}
	server := newMediaServer(t, tvDetails(), jr, "")
	const none = "$trackers = $trackers.map(() => ''); $voices = $voices.map(() => '')"
	page := html.UnescapeString(get(t, server, "/tv/1396", true).Body.String())
	changes := regexp.MustCompile(`data-on:change="if \(\$sourcesRequested\)[^"]*"`).FindAllString(page, -1)
	if len(changes) != 2 {
		t.Fatalf("%d controls search again, want the season and the quality filters", len(changes))
	}
	for _, c := range changes {
		if !strings.Contains(c, none) {
			t.Errorf("a new search keeps the picked trackers and voices: %s", c)
		}
	}
	results := html.UnescapeString(get(t, server, "/api/torrents?type=tv&id=1396&season=1", true).Body.String())
	if sort := regexp.MustCompile(`data-on:click="\$sort = 'size'[^"]*"`).FindString(results); sort == "" || strings.Contains(sort, "$trackers") {
		t.Errorf("sorting drops the picked trackers: %q", sort)
	}
}

func TestASearchItsFiltersEmptySaysSoAndOffersAllQualities(t *testing.T) {
	server := newMediaServer(t, &fakeTMDBDetails{movies: map[int]*tmdb.MovieDetails{27205: inception}}, &fakeJacRed{}, "")
	filtered := html.UnescapeString(get(t, server, "/api/torrents?type=movie&id=27205&quality=2160,1080", true).Body.String())
	if !strings.Contains(filtered, "No releases match your filters.") || !strings.Contains(filtered, "$qual = $qual.map(() => '')") {
		t.Errorf("a filtered search with no releases does not say the filters hid them, with a way to clear them:\n%s", filtered)
	}
	if hdr := html.UnescapeString(get(t, server, "/api/torrents?type=movie&id=27205&hdr=1", true).Body.String()); !strings.Contains(hdr, "No releases match your filters.") {
		t.Error("an HDR search with no releases blames JacRed, not the filter")
	}
	plain := html.UnescapeString(get(t, server, "/api/torrents?type=movie&id=27205", true).Body.String())
	if !strings.Contains(plain, "No releases found on JacRed for this title.") || strings.Contains(plain, "match your filters") {
		t.Errorf("an unfiltered search with no releases says:\n%s", plain)
	}
}

// JacRed's best-seeded page of everything can be crowded with other titles
// of the same name, so a search with no quality picked asks for each
// quality on its own, as several picked ones are.
func TestASearchWithNoQualityPickedAsksForEveryQuality(t *testing.T) {
	torrents := &fakeJacRed{}
	server := newMediaServer(t, &fakeTMDBDetails{movies: map[int]*tmdb.MovieDetails{27205: inception}}, torrents, "")
	get(t, server, "/api/torrents?type=movie&id=27205", true)
	get(t, server, "/api/torrents?type=movie&id=27205&quality=720", true)
	torrents.mu.Lock()
	defer torrents.mu.Unlock()
	if len(torrents.queries) != 2 {
		t.Fatalf("%d searches, want 2", len(torrents.queries))
	}
	if got := torrents.queries[0].Qualities; !slices.Equal(got, []int{2160, 1080, 720, 480}) {
		t.Errorf("no quality picked searched %v, want every quality", got)
	}
	if got := torrents.queries[1].Qualities; !slices.Equal(got, []int{720}) {
		t.Errorf("720p picked searched %v, want 720 only", got)
	}
}
