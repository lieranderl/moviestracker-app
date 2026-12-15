package handlers_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/handlers"
	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
)

func getSignedOutReadiness(h http.Handler) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/torrents/readiness", nil))
	return w
}

func TestAReadinessReplyFromAReplacedServerCannotOverwriteTheCurrentConnection(t *testing.T) {
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/status" {
			once.Do(func() { close(started) })
			<-release
			_, _ = w.Write([]byte(`{"version":"0.7.0","hls":true}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer fake.Close()
	engine := seedpipe.NewEngine(fake.URL, handlers.SeedpipeTestToken)
	l := newLocal(t, withAdmin(t), func(cfg *handlers.Config) { cfg.Seedpipe = engine })
	req := httptest.NewRequest(http.MethodGet, "/api/torrents/readiness", nil)
	req.AddCookie(l.admin(t))
	w := httptest.NewRecorder()
	go func() { defer close(done); l.server.ServeHTTP(w, req) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("readiness never reached the external server")
	}
	if err := engine.SetEndpoint("http://127.0.0.1:1", ""); err != nil {
		close(release)
		t.Fatal(err)
	}
	close(release)
	<-done
	if w.Code != http.StatusNoContent || strings.Contains(w.Body.String(), "torrConnected") {
		t.Errorf("replaced server patched readiness: %d %s", w.Code, w.Body.String())
	}
}

func TestReadinessAsksTheEngineOnlyWhatItCanDo(t *testing.T) {
	sp := handlers.NewSeedpipeDouble(t)
	sp.SetHLS(true)
	srv, sessions := setupTestServerWithSeedpipe(t, sp.URL)
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, signedIn(t, sessions, httptest.NewRequest(http.MethodGet, "/api/torrents/readiness", nil)))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"gst":true,"gstKnown":true,"hlsSession":true,"torrConnected":true`) {
		t.Errorf("ready refresh = %d: %s", w.Code, w.Body.String())
	}
	if asked := sp.Asked("", "/"); !slices.Equal(asked, []string{"/api/v1/status"}) {
		t.Errorf("refresh requests = %v; want the engine's status only", asked)
	}
	if got := getSignedOutReadiness(srv); got.Code != http.StatusUnauthorized {
		t.Errorf("signed-out readiness = %d", got.Code)
	}
}

func TestReadinessTellsADisconnectedEngineFromOneThatConvertsNothing(t *testing.T) {
	for _, tc := range []struct {
		name      string
		down, hls bool
		want      string
	}{
		{"disconnected", true, true, `"gst":false,"gstKnown":false,"hlsSession":false,"torrConnected":false`},
		{"conversion off", false, false, `"gst":false,"gstKnown":true,"hlsSession":true,"torrConnected":true`},
		{"conversion on", false, true, `"gst":true,"gstKnown":true,"hlsSession":true,"torrConnected":true`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp := handlers.NewSeedpipeDouble(t)
			sp.SetDown(tc.down)
			sp.SetHLS(tc.hls)
			srv, sessions := setupTestServerWithSeedpipe(t, sp.URL)
			w := httptest.NewRecorder()
			srv.ServeHTTP(w, signedIn(t, sessions, httptest.NewRequest(http.MethodGet, "/api/torrents/readiness", nil)))
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), tc.want) || w.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("readiness = %d: %s", w.Code, w.Body.String())
			}
		})
	}
}
