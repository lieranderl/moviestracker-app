package handlers

import (
	"html"
	"net/http"
	"strings"
	"testing"
)

// goneServer is a local app whose user watched part of Dune's file 2,
// added from Dune's title page; a test empties its engine with Hold.
func goneServer(t *testing.T) (*Server, *SeedpipeDouble) {
	t.Helper()
	sp := NewSeedpipeDouble(t, SeedpipeTorrent{Hash: duneHash, Title: "Dune",
		Files: []SeedpipeFile{{Path: "Dune.2021.Sample.mkv"}, {Path: "Dune.2021.2160p.mkv"}}})
	cfg := validTestConfig(t)
	WithSeedpipeAt(t, &cfg, sp.URL)
	s := newTestServerWithConfig(t, cfg)
	s.rememberTitle(duneHash, "movie", 438631)
	postProgress(t, s, `{"hash":"`+duneHash+`","index":2,"position":2530.4,"duration":9360.2}`, true)
	return s, sp
}

// Continuing a file the engine no longer has explains it and leads back to
// the title's sources, instead of opening a player with nothing to play.
func TestContinuingAFileTheEngineNoLongerHasLeadsBackToItsSources(t *testing.T) {
	s, sp := goneServer(t)
	sp.Hold()
	page := html.UnescapeString(get(t, s, "/torrents?play="+duneHash+"&file=2", true).Body.String())
	if strings.Contains(page, `id="torr-autoplay"`) {
		t.Error("the player opens on a file the engine does not have")
	}
	for _, want := range []string{`id="resume-missing"`, "is no longer on your torrent server", `href="/movie/438631#sources"`, "Dune", "Find it again"} {
		if !strings.Contains(page, want) {
			t.Errorf("the torrents page lacks %q", want)
		}
	}
}

// A torrent added again whose magnet no peer answers has no file to play
// either, and nothing to save over where the account stopped.
func TestContinuingATorrentThatFailedLeadsBackToItsSources(t *testing.T) {
	s, sp := goneServer(t)
	sp.Hold(SeedpipeTorrent{Hash: duneHash, Failed: true})
	page := html.UnescapeString(get(t, s, "/torrents?play="+duneHash+"&file=2", true).Body.String())
	if strings.Contains(page, `id="torr-autoplay"`) || !strings.Contains(page, `id="resume-missing"`) {
		t.Error("the player opens on a torrent that failed")
	}
	if code := postProgress(t, s, `{"hash":"`+duneHash+`","index":2,"position":9,"duration":9360.2}`, true).Code; code != http.StatusBadRequest {
		t.Errorf("saving progress in a torrent that failed = %d, want 400", code)
	}
}

// A file never kept by title is looked for by its name.
func TestContinuingAnUnknownMissingFileSearchesForIt(t *testing.T) {
	s, sp := goneServer(t)
	sp.Hold()
	page := html.UnescapeString(get(t, s, "/torrents?play="+duneHash+"&file=5", true).Body.String())
	if strings.Contains(page, `id="torr-autoplay"`) || !strings.Contains(page, `id="resume-missing"`) || !strings.Contains(page, `href="/search"`) {
		t.Error("a missing file with no title should offer search, not the player")
	}
}

// A torrent the engine lists without its file metadata (a magnet still
// resolving) may still hold the file: Continue watching plays it rather
// than calling it gone.
func TestContinuingATorrentListedWithoutFilesStillPlays(t *testing.T) {
	sp := NewSeedpipeDouble(t, SeedpipeTorrent{Hash: duneHash, Title: "Dune"})
	cfg := validTestConfig(t)
	WithSeedpipeAt(t, &cfg, sp.URL)
	s := newTestServerWithConfig(t, cfg)
	page := html.UnescapeString(get(t, s, "/torrents?play="+duneHash+"&file=2", true).Body.String())
	if strings.Contains(page, `id="resume-missing"`) || !strings.Contains(page, `id="torr-autoplay"`) {
		t.Error("a torrent listed without file metadata was called gone")
	}
}
