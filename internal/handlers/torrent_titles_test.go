package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/i18n"
	"github.com/lieranderl/moviestracker-app/internal/tmdb"
)

// listingSeedpipe is a seedpipe that holds torrents and lists the ones
// added to it.
func listingSeedpipe(t *testing.T, torrents ...SeedpipeTorrent) string {
	t.Helper()
	sp := NewSeedpipeDouble(t, torrents...)
	sp.ListAdds()
	return sp.URL
}

// titleLinks waits for the torrents page to link to want (or to settle).
func titleLinks(t *testing.T, server *Server, want ...string) string {
	t.Helper()
	var page string
	cookie := signedIn(t, server)
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		req := httptest.NewRequest(http.MethodGet, "/torrents", nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		page = rec.Body.String()
		missing := false
		for _, w := range want {
			missing = missing || !strings.Contains(page, w)
		}
		if !missing {
			break
		}
	}
	return page
}

func TestAReleaseSentFromATitlePageLinksBackToIt(t *testing.T) {
	server := newMediaServer(t, &fakeTMDBDetails{movies: map[int]*tmdb.MovieDetails{27205: inception}}, &fakeJacRed{}, listingSeedpipe(t))

	postSignals(t, server, "/api/torrents/add?type=movie&id=27205", `{"torrMagnet":"magnet:?xt=urn:btih:911F37B11FDC42B79A0C77AEF2F9289E9D73ECD9&dn=x"}`)

	page := titleLinks(t, server, `href="/movie/27205"`)
	if strings.Count(page, `href="/movie/27205"`) != 2 {
		t.Errorf("the torrent's title and its movie icon should both open /movie/27205:\n%s", page)
	}
	if !strings.Contains(page, `aria-label="Open the movie page"`) {
		t.Error("the movie icon has no label")
	}
}

// Torrents added before Moviestracker remembered titles, or by hand with a
// title and category, are looked up on TMDB once: by exact title and year.
func TestEarlierTorrentsAreMatchedToTheirTitleByNameAndYear(t *testing.T) {
	details := &fakeTMDBDetails{search: map[string]*tmdb.SearchResults{
		"Dune":         {Movies: []tmdb.MediaItem{{ID: 841, Title: "Dune", ReleaseDate: "1984-12-14"}}},
		"Extraction 2": {Movies: []tmdb.MediaItem{{ID: 1, Title: "Extraction", ReleaseDate: "2020-04-24"}, {ID: 697843, Title: "Extraction 2", ReleaseDate: "2023-06-09"}}},
		"Lanterns":     {Series: []tmdb.MediaItem{{ID: 94997, Title: "Lanterns", ReleaseDate: "2026-08-16"}}},
		"Heat":         {Movies: []tmdb.MediaItem{{ID: 949, Title: "Heat", ReleaseDate: "1995-12-15"}}},
	}}
	asleep := func(hash, title, category string) SeedpipeTorrent {
		return SeedpipeTorrent{Hash: hash, Title: title, Category: category, Asleep: true, Files: []SeedpipeFile{{Path: title + ".mkv"}}}
	}
	engine := listingSeedpipe(t,
		asleep(strings.Repeat("a", 40), "Dune (2021)", "movie"),
		asleep(strings.Repeat("h", 40), "Heat (1995)", ""),
		asleep(strings.Repeat("b", 40), "Extraction 2 (2023)", "movie"),
		asleep(strings.Repeat("c", 40), "Lanterns (2026)", "series"),
	)
	server := newMediaServer(t, details, &fakeJacRed{}, engine)

	page := titleLinks(t, server, `href="/movie/697843"`, `href="/tv/94997"`)
	for _, want := range []string{`href="/movie/697843"`, `href="/tv/94997"`, `aria-label="Open the TV page"`} {
		if !strings.Contains(page, want) {
			t.Errorf("torrents page lacks %s", want)
		}
	}
	for _, wrong := range []string{`href="/movie/841"`, `href="/movie/1"`, `href="/movie/949"`} {
		if strings.Contains(page, wrong) {
			t.Errorf("torrents page links %s: a different year, a different title, or a torrent without a category", wrong)
		}
	}
}

// Releases sent from a Russian page are named in Russian: they are matched
// in the language their name is in.
func TestTorrentsNamedInRussianAreMatchedToTheirTitle(t *testing.T) {
	details := &fakeTMDBDetails{
		search: map[string]*tmdb.SearchResults{
			"Дюна": {Movies: []tmdb.MediaItem{{ID: 438631, Title: "Dune", ReleaseDate: "2021-09-15"}}},
		},
		searchIn: map[i18n.Lang]map[string]*tmdb.SearchResults{i18n.Russian: {
			"Дюна": {Movies: []tmdb.MediaItem{{ID: 438631, Title: "Дюна", ReleaseDate: "2021-09-15"}}},
		}},
	}
	engine := listingSeedpipe(t, SeedpipeTorrent{Hash: strings.Repeat("d", 40), Title: "Дюна (2021)", Category: "movie", Asleep: true, Files: []SeedpipeFile{{Path: "Dune.mkv"}}})
	server := newMediaServer(t, details, &fakeJacRed{}, engine)

	if page := titleLinks(t, server, `href="/movie/438631"`); !strings.Contains(page, `href="/movie/438631"`) {
		t.Error("a torrent named in Russian is not linked to its movie")
	}
}
