package handlers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/handlers"
)

// fastLive polls every 40ms so a test sees many rounds quickly.
func fastLive(c *handlers.Config) {
	c.LivePolling = handlers.LivePolling{Engine: 40 * time.Millisecond, Torrents: 40 * time.Millisecond, Player: 40 * time.Millisecond}
}

// openStreams holds the given SSE streams open together for d and returns their bodies.
func openStreams(t *testing.T, l *local, cookie *http.Cookie, d time.Duration, paths ...string) []string {
	t.Helper()
	bodies := make([]string, len(paths))
	var wg sync.WaitGroup
	for i, path := range paths {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), d)
			defer cancel()
			bodies[i] = l.do(t, httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx), cookie).Body.String()
		})
	}
	wg.Wait()
	return bodies
}

// listCalls counts the engine's list requests.
func listCalls(engine *handlers.SeedpipeDouble) int {
	return len(engine.Asked(http.MethodGet, "/api/v1/torrents?"))
}

func TestManyOpenTorrentListsShareOneEnginePoll(t *testing.T) {
	engine := handlers.NewSeedpipeDouble(t, duneOnSeedpipe())
	l := newLocal(t, withAdmin(t), withSeedpipeAt(t, engine.URL), fastLive)
	stream := "/api/torrents/torrents?stream=true"

	bodies := openStreams(t, l, l.admin(t), 400*time.Millisecond, stream, stream, stream, stream)
	for i, body := range bodies {
		if !strings.Contains(body, "Dune") {
			t.Errorf("stream %d never showed the torrent list:\n%s", i, body)
		}
	}
	// Four viewers for ~10 intervals: one shared poll is ~10 list calls; four
	// separate pollers would make ~40.
	if calls := listCalls(engine); calls > 16 {
		t.Errorf("%d engine list calls for 4 open lists, want one shared poll (≤16)", calls)
	}
}

func TestTheDownloadCardAsksTheEngineNothingOfItsOwn(t *testing.T) {
	engine := handlers.NewSeedpipeDouble(t, duneOnSeedpipe())
	l := newLocal(t, withAdmin(t), withSeedpipeAt(t, engine.URL), fastLive)

	bodies := openStreams(t, l, l.admin(t), 400*time.Millisecond,
		"/api/torrents/torrents?stream=true",
		"/api/torrents/torrent-stats?hash="+duneHash+"&stream=true")
	if !strings.Contains(bodies[1], `id="torr-activity-stats"`) || !strings.Contains(bodies[1], "Working") {
		t.Errorf("download card stream shows no stats:\n%s", bodies[1])
	}
	if calls := listCalls(engine); calls > 16 {
		t.Errorf("%d list calls: the card polled on its own instead of sharing the list", calls)
	}
	// The list reads a torrent's files once; anything else is the card's own.
	var own []string
	for _, uri := range engine.Asked(http.MethodGet, "/api/v1/torrents/"+duneHash) {
		if uri != "/api/v1/torrents/"+duneHash+"/files" {
			own = append(own, uri)
		}
	}
	if len(own) != 0 {
		t.Errorf("the card asked the engine about its torrent itself: %q", own)
	}
}

func TestThePlayerStreamKeepsTheGStreamerPipelineAliveItself(t *testing.T) {
	engine := newFakeEngine(t, true)
	l := newLocal(t, withAdmin(t), withEngineAt(engine.URL), fastLive)

	body := openStreams(t, l, l.admin(t), 400*time.Millisecond,
		"/api/torrents/player-stats?stream=true&gst=1&hash="+duneHash+"&index=1&audio=0")[0]
	if !strings.Contains(body, `id="torr-player-stats"`) {
		t.Errorf("player stream shows no stats:\n%s", body)
	}
	if beats := len(engine.asked("/gst/" + duneHash + "/heartbeat")); beats < 3 {
		t.Errorf("%d GStreamer heartbeats in ~10 intervals, want the server to send them", beats)
	}
}

func TestClosingThePlayerEndsItsStream(t *testing.T) {
	engine := handlers.NewSeedpipeDouble(t, duneOnSeedpipe())
	l := newLocal(t, withAdmin(t), withSeedpipeAt(t, engine.URL), fastLive)
	rr := l.do(t, httptest.NewRequest(http.MethodGet, "/api/torrents/player-stats?stop=1", nil), l.admin(t))
	if rr.Code != http.StatusNoContent {
		t.Errorf("stop request = %d, want an immediate 204", rr.Code)
	}
}

// settledCalls waits for the engine's first poll, a chain of requests, to
// end and returns how many requests it got.
func settledCalls(t *testing.T, engine *handlers.SeedpipeDouble) int {
	t.Helper()
	last := -1
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		n := len(engine.Asked("", "/"))
		if n > 0 && n == last {
			return n
		}
		last = n
	}
	t.Fatal("the engine's first poll never settled")
	return 0
}

func TestReconnectingListsDoNotCallTheEngineThemselves(t *testing.T) {
	engine := handlers.NewSeedpipeDouble(t, duneOnSeedpipe())
	slow := func(c *handlers.Config) {
		c.LivePolling = handlers.LivePolling{Engine: time.Hour, Torrents: time.Hour, Player: time.Hour}
	}
	l := newLocal(t, withAdmin(t), withSeedpipeAt(t, engine.URL), slow)
	admin := l.admin(t)
	stream := "/api/torrents/torrents?stream=true"

	// One page keeps the topics alive; they poll once, then not for an hour.
	holder, stop := context.WithCancel(context.Background())
	defer stop()
	go l.do(t, httptest.NewRequest(http.MethodGet, stream, nil).WithContext(holder), admin)
	before := settledCalls(t, engine)

	// A hidden tab or a flaky network reconnects over and over.
	for range 5 {
		body := openStreams(t, l, admin, 50*time.Millisecond, stream)[0]
		if !strings.Contains(body, "Dune") {
			t.Fatalf("a reconnected stream shows no list:\n%s", body)
		}
	}
	if after := engine.Asked("", "/"); len(after) != before {
		t.Errorf("5 reconnects made the engine calls %q, want none: they must start from the shared snapshot", after[before:])
	}
}
