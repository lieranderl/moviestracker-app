package handlers

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/lieranderl/moviestracker-app/internal/config"
	"github.com/lieranderl/moviestracker-app/internal/tmdb"
)

const seedpipeTestToken = "sp-token"

// fakeSeedpipe records the torrents added to it and lists none.
func fakeSeedpipe(t *testing.T) (*httptest.Server, *[]map[string]string) {
	t.Helper()
	var mu sync.Mutex
	var adds []map[string]string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+seedpipeTestToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/api/v1/status":
			_, _ = w.Write([]byte(`{"version":"0.2.0","cache":{"configured_bytes":67108864}}`))
		case r.URL.Path == "/api/v1/torrents" && r.Method == http.MethodPost:
			var body map[string]string
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &body)
			mu.Lock()
			adds = append(adds, body)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
		case r.URL.Path == "/api/v1/torrents", r.URL.Path == "/api/v1/adds":
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	return ts, &adds
}

// newSeedpipeServer is a server whose saved engine is the seedpipe at url;
// its TorrServer records any add, which must never come.
func newSeedpipeServer(t *testing.T, details *fakeTMDBDetails, url string, set ...func(*Config)) (*Server, *[]map[string]any) {
	t.Helper()
	ts, torrServerAdds := fakeTorrServer(t)
	cfg := validTestConfig(t)
	cfg.Details = details
	cfg.Torrents = &fakeJacRed{}
	if err := cfg.Store.Update(func(st *config.State) error {
		st.Engine = config.EngineSeedpipe
		st.Seedpipe = config.Seedpipe{Mode: config.EngineExternal, URL: url, Token: seedpipeTestToken}
		st.TorrServer = config.TorrServer{Mode: config.EngineExternal, URL: ts.URL}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cfg.TorrServer = nil
	for _, f := range set {
		f(&cfg)
	}
	return newTestServerWithConfig(t, cfg), torrServerAdds
}

func TestATitleAddedWhileSeedpipeIsTheEngineGoesToSeedpipe(t *testing.T) {
	sp, adds := fakeSeedpipe(t)
	server, torrServerAdds := newSeedpipeServer(t, &fakeTMDBDetails{movies: map[int]*tmdb.MovieDetails{27205: inception}}, sp.URL)

	magnet := "magnet:?xt=urn:btih:911F37B11FDC42B79A0C77AEF2F9289E9D73ECD9&dn=x"
	rec := postSignals(t, server, "/api/torrents/add?type=movie&id=27205", `{"torrMagnet":"`+magnet+`"}`)

	if len(*torrServerAdds) != 0 {
		t.Errorf("TorrServer got %d adds while seedpipe is the engine", len(*torrServerAdds))
	}
	if len(*adds) != 1 {
		t.Fatalf("seedpipe adds = %d, want 1 (%s)", len(*adds), rec.Body.String())
	}
	if add := (*adds)[0]; add["link"] != magnet || add["title"] != "Inception (2010)" || add["description_url"] != "https://www.themoviedb.org/movie/27205" {
		t.Errorf("add = %+v", add)
	}
	if body := rec.Body.String(); !strings.Contains(body, "Added to seedpipe") {
		t.Errorf("toast: %q", body)
	}
}

func TestAdminsSwitchTheEngineInSources(t *testing.T) {
	sp, spAdds := fakeSeedpipe(t)
	ts, tsAdds := fakeTorrServer(t)
	cfg := validTestConfig(t)
	cfg.Details = &fakeTMDBDetails{movies: map[int]*tmdb.MovieDetails{27205: inception}}
	cfg.Torrents = &fakeJacRed{}
	if err := cfg.Store.Update(func(st *config.State) error {
		st.TorrServer = config.TorrServer{Mode: config.EngineExternal, URL: ts.URL}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cfg.TorrServer = nil
	server := newTestServerWithConfig(t, cfg)
	add := func() {
		t.Helper()
		postSignals(t, server, "/api/torrents/add?type=movie&id=27205", `{"torrMagnet":"magnet:?xt=urn:btih:911F37B11FDC42B79A0C77AEF2F9289E9D73ECD9"}`)
	}

	rec := postSignals(t, server, "/api/settings/sources/seedpipe", `{"seedpipeMode":"external","seedpipeUrl":"`+sp.URL+`","seedpipeToken":"`+seedpipeTestToken+`"}`)
	if !strings.Contains(rec.Body.String(), "Connected to seedpipe 0.2.0.") {
		t.Fatalf("switch to seedpipe: %s", rec.Body.String())
	}
	if st := cfg.Store.State(); st.Engine != config.EngineSeedpipe || st.Seedpipe.URL != sp.URL || st.Seedpipe.Token != seedpipeTestToken {
		t.Errorf("saved %q %+v", st.Engine, st.Seedpipe)
	}
	add()
	if len(*spAdds) != 1 || len(*tsAdds) != 0 {
		t.Fatalf("after switching to seedpipe: seedpipe %d adds, TorrServer %d", len(*spAdds), len(*tsAdds))
	}
	if rec := get(t, server, "/settings/gstreamer", true); rec.Code != http.StatusNotFound {
		t.Errorf("GStreamer settings with seedpipe = %d, want 404", rec.Code)
	}
	if body := get(t, server, "/settings/sources", true).Body.String(); strings.Contains(body, `href="/settings/gstreamer"`) || strings.Contains(body, `href="/settings/apps"`) {
		t.Error("the settings menu offers TorrServer's pages while seedpipe is the engine")
	}

	rec = postSignals(t, server, "/api/settings/sources/torrserver", `{"torrserverMode":"external","torrserverUrl":"`+ts.URL+`"}`)
	if !strings.Contains(rec.Body.String(), "Connected to TorrServer") {
		t.Fatalf("switch back to TorrServer: %s", rec.Body.String())
	}
	if st := cfg.Store.State(); st.Engine != config.EngineTorrServer {
		t.Errorf("engine saved as %q", st.Engine)
	}
	add()
	if len(*spAdds) != 1 || len(*tsAdds) != 1 {
		t.Errorf("after switching back: seedpipe %d adds, TorrServer %d", len(*spAdds), len(*tsAdds))
	}
	if body := get(t, server, "/settings/sources", true).Body.String(); !strings.Contains(body, `href="/settings/gstreamer"`) {
		t.Error("TorrServer's pages are gone from the menu after switching back")
	}
}

func TestASeedpipeRefusingTheTokenIsNotSaved(t *testing.T) {
	sp, _ := fakeSeedpipe(t)
	server := newTestServer(t)
	rec := postSignals(t, server, "/api/settings/sources/seedpipe", `{"seedpipeMode":"external","seedpipeUrl":"`+sp.URL+`","seedpipeToken":"wrong"}`)
	if !strings.Contains(rec.Body.String(), "refused the token") {
		t.Errorf("answer: %s", rec.Body.String())
	}
	if st := server.store.State(); st.Engine == config.EngineSeedpipe {
		t.Error("a seedpipe that refused the token became the engine")
	}
}

func TestMTEngineFixesTheEngine(t *testing.T) {
	sp, _ := fakeSeedpipe(t)
	cfg := validTestConfig(t)
	cfg.Env.Engine = config.EngineTorrServer
	server := newTestServerWithConfig(t, cfg)
	rec := postSignals(t, server, "/api/settings/sources/seedpipe", `{"seedpipeMode":"external","seedpipeUrl":"`+sp.URL+`","seedpipeToken":"`+seedpipeTestToken+`"}`)
	if rec.Code != http.StatusConflict {
		t.Errorf("switching away from MT_ENGINE = %d, want 409", rec.Code)
	}
}

func TestTheAddResultNamesTheEngineInUse(t *testing.T) {
	msg, kind := TorrentAddResult(t.Context(), "seedpipe", 2, nil, []string{"bad.torrent"})
	if want := "Added to seedpipe: 2 torrents. seedpipe could not add: bad.torrent."; msg != want || kind != "warning" {
		t.Errorf("got %q (%s), want %q (warning)", msg, kind, want)
	}
}

func TestAnEngineWhoseAddressTheEnvironmentFixesCanStillBeChosen(t *testing.T) {
	sp, spAdds := fakeSeedpipe(t)
	ts, tsAdds := fakeTorrServer(t)
	cfg := validTestConfig(t)
	cfg.Details = &fakeTMDBDetails{movies: map[int]*tmdb.MovieDetails{27205: inception}}
	cfg.Torrents = &fakeJacRed{}
	cfg.Env.TorrServerURL = ts.URL
	cfg.Env.SeedpipeURL, cfg.Env.SeedpipeToken = sp.URL, seedpipeTestToken
	cfg.TorrServer = nil
	server := newTestServerWithConfig(t, cfg)
	add := func() {
		t.Helper()
		postSignals(t, server, "/api/torrents/add?type=movie&id=27205", `{"torrMagnet":"magnet:?xt=urn:btih:911F37B11FDC42B79A0C77AEF2F9289E9D73ECD9"}`)
	}

	page := get(t, server, "/settings/sources", true).Body.String()
	if !strings.Contains(page, "@post('/api/settings/sources/engine'") {
		t.Fatal("Sources offers no way to choose an engine whose address is fixed")
	}
	rec := postSignals(t, server, "/api/settings/sources/engine", `{"engineKind":"seedpipe"}`)
	if !strings.Contains(rec.Body.String(), "Moviestracker now uses seedpipe 0.2.0 at "+sp.URL+".") {
		t.Fatalf("choose seedpipe: %d %s", rec.Code, rec.Body.String())
	}
	add()
	if len(*spAdds) != 1 || len(*tsAdds) != 0 {
		t.Fatalf("after choosing seedpipe: seedpipe %d adds, TorrServer %d", len(*spAdds), len(*tsAdds))
	}
	rec = postSignals(t, server, "/api/settings/sources/engine", `{"engineKind":"torrserver"}`)
	if !strings.Contains(rec.Body.String(), "Moviestracker now uses TorrServer") {
		t.Fatalf("choose TorrServer back: %d %s", rec.Code, rec.Body.String())
	}
	add()
	if len(*spAdds) != 1 || len(*tsAdds) != 1 {
		t.Errorf("after choosing TorrServer: seedpipe %d adds, TorrServer %d", len(*spAdds), len(*tsAdds))
	}
	if st := cfg.Store.State(); st.Engine != config.EngineTorrServer || st.Seedpipe != (config.Seedpipe{}) || st.TorrServer.URL == ts.URL {
		t.Errorf("choosing an engine saved more than the choice: %+v", st)
	}
}

func TestOnlyAnEngineWhoseAddressTheEnvironmentFixesIsChosenWithoutItsSettings(t *testing.T) {
	server := newTestServerWithConfig(t, validTestConfig(t))
	if rec := postSignals(t, server, "/api/settings/sources/engine", `{"engineKind":"seedpipe"}`); rec.Code != http.StatusConflict {
		t.Errorf("choosing seedpipe without its settings = %d, want 409", rec.Code)
	}
	cfg := validTestConfig(t)
	cfg.Env.Engine = config.EngineTorrServer
	cfg.Env.SeedpipeURL = "http://127.0.0.1:1"
	if rec := postSignals(t, newTestServerWithConfig(t, cfg), "/api/settings/sources/engine", `{"engineKind":"seedpipe"}`); rec.Code != http.StatusConflict {
		t.Errorf("choosing seedpipe against MT_ENGINE = %d, want 409", rec.Code)
	}
}
