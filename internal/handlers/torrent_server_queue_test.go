package handlers_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lieranderl/moviestracker-app/internal/handlers"
)

const showHash = "56f590f136968628d49fe8047c9664f01296eeb1"

// The player's playlist is the torrent's videos, in order: the menu to jump
// between them and $_queue, which Next and the end of a file follow.
func TestThePlayerGetsTheTorrentsVideosAsItsPlaylist(t *testing.T) {
	season := handlers.NewSeedpipeDouble(t, handlers.SeedpipeTorrent{Hash: showHash, Title: "Show", Files: []handlers.SeedpipeFile{
		{Path: "Show/e01.mkv", Bytes: 1000}, {Path: "Show/e01.srt", Bytes: 10}, {Path: "Show/e02.mkv", Bytes: 1000},
	}})
	srv, sessions := setupTestServerWithSeedpipe(t, season.URL)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, signedIn(t, sessions, httptest.NewRequest(http.MethodGet, "/api/torrents/queue?hash="+showHash, nil)))
	body := rr.Body.String()
	for _, want := range []string{`"_queueHash":"` + showHash + `"`, `"index":1`, `"index":3`, `"mkv":true`, `"title":"E02 · e02.mkv"`, `id="torr-playlist"`, `data-at="1"`} {
		if !strings.Contains(body, want) {
			t.Errorf("playlist lacks %s:\n%s", want, body)
		}
	}
	if strings.Contains(body, `"index":2`) {
		t.Errorf("subtitles are not in the playlist:\n%s", body)
	}
}

func TestAnUnknownTorrentHasNoPlaylist(t *testing.T) {
	srv, sessions := setupTestServerWithSeedpipe(t, handlers.NewSeedpipeDouble(t).URL)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, signedIn(t, sessions, httptest.NewRequest(http.MethodGet, "/api/torrents/queue?hash="+showHash, nil)))
	if body := rr.Body.String(); !strings.Contains(body, `"_queue":[]`) || strings.Contains(body, "data-at=") {
		t.Errorf("want an empty playlist, got:\n%s", body)
	}
}
