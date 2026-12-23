package handlers

import (
	"html"
	"net/http"
	"strings"
	"testing"

	"github.com/lieranderl/moviestracker-app/internal/tmdb"
)

func TestTheNavbarShowsWhetherTheEngineAnswers(t *testing.T) {
	online := newMediaServer(t, &fakeTMDBDetails{movies: map[int]*tmdb.MovieDetails{27205: inception}}, &fakeJacRed{}, NewSeedpipeDouble(t).URL)

	page := html.UnescapeString(get(t, online, "/movie/27205", true).Body.String())
	for _, want := range []string{`id="ts-nav-status"`, `@get('/api/torrents/state')`} {
		if !strings.Contains(page, want) {
			t.Errorf("the navbar lacks %q", want)
		}
	}
	if body := get(t, online, "/api/torrents/state", true).Body.String(); !strings.Contains(body, `"_tsNav":"online"`) {
		t.Errorf("state of an answering engine = %q, want online", body)
	}

	offline := newMediaServer(t, &fakeTMDBDetails{}, &fakeJacRed{}, "http://127.0.0.1:1")
	if body := get(t, offline, "/api/torrents/state", true).Body.String(); !strings.Contains(body, `"_tsNav":"offline"`) {
		t.Errorf("state of a silent engine = %q, want offline", body)
	}
	if rec := get(t, offline, "/api/torrents/state", false); rec.Code == 200 && strings.Contains(rec.Body.String(), "_tsNav") {
		t.Error("a signed-out visitor should not learn the engine's state")
	}
}

func TestTheAppsHomeListsWhatWasAddedToTheEngineLast(t *testing.T) {
	// seedpipe, the external boundary, lists two torrents.
	sp := NewSeedpipeDouble(t,
		SeedpipeTorrent{Hash: strings.Repeat("a", 40), Title: "Older", AddedAt: 1, Files: []SeedpipeFile{{Path: "older.mkv"}}},
		SeedpipeTorrent{Hash: strings.Repeat("b", 40), Title: "Newer", AddedAt: 2, Files: []SeedpipeFile{{Path: "newer.mkv"}}},
	)
	server := newMediaServer(t, &fakeTMDBDetails{}, &fakeJacRed{}, sp.URL)

	page := html.UnescapeString(get(t, server, "/movies", true).Body.String())
	if !strings.Contains(page, `id="trending-movies"`) {
		t.Fatal("the app's home did not render its rows")
	}
	if !strings.Contains(page, `id="recent-torrents"`) || !strings.Contains(page, "@get('/api/torrents/recent')") {
		t.Error("the app's home has no row of what was added to the engine last, loaded from its server")
	}
	row := get(t, server, "/api/torrents/recent", true).Body.String()
	if !strings.Contains(row, "Recently added torrents") || strings.Index(row, "Newer") > strings.Index(row, "Older") {
		t.Errorf("the row does not list the engine's torrents newest first:\n%s", row)
	}
	if rec := get(t, server, "/api/torrents/recent", false); strings.Contains(rec.Body.String(), "Newer") {
		t.Error("a signed-out visitor sees the engine's torrents")
	}
}

// The torrents page moved from /torrserver; bookmarks and Up next links
// saved before keep working, query and all.
func TestTheOldTorrentServerAddressLeadsToTheTorrentsPage(t *testing.T) {
	server := newMediaServer(t, &fakeTMDBDetails{}, &fakeJacRed{}, NewSeedpipeDouble(t).URL)
	rec := get(t, server, "/torrserver?play="+duneHash+"&file=2", true)
	if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != "/torrents?play="+duneHash+"&file=2" {
		t.Errorf("GET /torrserver = %d to %q, want 301 to /torrents with the query", rec.Code, rec.Header().Get("Location"))
	}
}
