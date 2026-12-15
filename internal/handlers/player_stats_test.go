package handlers_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lieranderl/moviestracker-app/internal/handlers"
)

// workingOnSeedpipe is an episode downloading from 7 peers, 5 of them
// seeders, with half of a 64 MB cache's worth read ahead.
func workingOnSeedpipe() handlers.SeedpipeTorrent {
	return handlers.SeedpipeTorrent{Hash: duneHash, Title: "Movie 1", Size: 67108864, Peers: 7, Seeders: 5,
		Download: 558359, Resident: 1, Pieces: 2, Files: []handlers.SeedpipeFile{{Path: "season1/ep1.mkv", Bytes: 67108864}}}
}

func TestTheEnginesConversionIsPushedAsSignal(t *testing.T) {
	for _, tc := range []struct {
		hls  bool
		want string
	}{{true, `"gst":true,"gstKnown":true`}, {false, `"gst":false,"gstKnown":true`}} {
		sp := handlers.NewSeedpipeDouble(t, workingOnSeedpipe())
		sp.SetHLS(tc.hls)
		srv, sessions := setupTestServerWithSeedpipe(t, sp.URL)
		rr := httptest.NewRecorder()
		srv.ServeHTTP(rr, signedIn(t, sessions, httptest.NewRequest(http.MethodGet, "/api/torrents/torrents", nil)))
		if !strings.Contains(rr.Body.String(), tc.want) {
			t.Errorf("hls=%v: expected %s in stream, got:\n%s", tc.hls, tc.want, rr.Body.String())
		}
	}
}

func TestThePlayerShowsLiveTorrentStatsUnderTheVideo(t *testing.T) {
	sp := handlers.NewSeedpipeDouble(t, workingOnSeedpipe())
	srv, sessions := setupTestServerWithSeedpipe(t, sp.URL)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, signedIn(t, sessions, httptest.NewRequest(http.MethodGet, "/api/torrents/player-stats?hash="+duneHash, nil)))
	body := rr.Body.String()
	for _, want := range []string{
		`id="torr-player-stats"`,
		`Peers 7/7`,
		`Seeds 5`,
		`545.27 KB/s`,
		`Buffer 50%`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("expected %q in:\n%s", want, body)
		}
	}
}

func TestPlayerStatsShowUnavailableWhenTheEngineFails(t *testing.T) {
	sp := handlers.NewSeedpipeDouble(t, workingOnSeedpipe())
	sp.SetFailing(true)
	srv, sessions := setupTestServerWithSeedpipe(t, sp.URL)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, signedIn(t, sessions, httptest.NewRequest(http.MethodGet, "/api/torrents/player-stats?hash="+duneHash, nil)))
	if !strings.Contains(rr.Body.String(), "Stats unavailable") {
		t.Fatalf("expected unavailable badge, got:\n%s", rr.Body.String())
	}
}
