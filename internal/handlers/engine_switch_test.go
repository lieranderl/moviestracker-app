package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lieranderl/moviestracker-app/internal/tmdb"
)

func TestATitleAddedGoesToSeedpipe(t *testing.T) {
	sp, adds := fakeSeedpipe(t)
	server := newSeedpipeServer(t, &fakeTMDBDetails{movies: map[int]*tmdb.MovieDetails{27205: inception}}, sp.URL)

	magnet := "magnet:?xt=urn:btih:911F37B11FDC42B79A0C77AEF2F9289E9D73ECD9&dn=x"
	rec := postSignals(t, server, "/api/torrents/add?type=movie&id=27205", `{"torrMagnet":"`+magnet+`"}`)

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

func TestAdminsChooseTheirOwnSeedpipeInSources(t *testing.T) {
	sp, adds := fakeSeedpipe(t)
	cfg := validTestConfig(t)
	cfg.Details = &fakeTMDBDetails{movies: map[int]*tmdb.MovieDetails{27205: inception}}
	cfg.Torrents = &fakeJacRed{}
	server := newTestServerWithConfig(t, cfg)

	page := get(t, server, "/settings/sources", true).Body.String()
	if strings.Contains(page, "/api/settings/sources/torrserver") || strings.Contains(page, "/api/settings/sources/engine") || strings.Contains(page, "engineKind") {
		t.Error("Sources still offers TorrentServer or a choice of engine")
	}
	rec := postSignals(t, server, "/api/settings/sources/seedpipe", `{"seedpipeMode":"external","seedpipeUrl":"`+sp.URL+`","seedpipeToken":"`+seedpipeTestToken+`"}`)
	if !strings.Contains(rec.Body.String(), "Connected to seedpipe 0.2.0.") {
		t.Fatalf("save seedpipe: %s", rec.Body.String())
	}
	if st := cfg.Store.State(); st.Seedpipe.URL != sp.URL || st.Seedpipe.Token != seedpipeTestToken {
		t.Errorf("saved %+v", st.Seedpipe)
	}
	postSignals(t, server, "/api/torrents/add?type=movie&id=27205", `{"torrMagnet":"magnet:?xt=urn:btih:911F37B11FDC42B79A0C77AEF2F9289E9D73ECD9"}`)
	if len(*adds) != 1 {
		t.Fatalf("after saving seedpipe: %d adds, want 1", len(*adds))
	}
}

func TestASeedpipeRefusingTheTokenIsNotSaved(t *testing.T) {
	sp, _ := fakeSeedpipe(t)
	server := newTestServer(t)
	rec := postSignals(t, server, "/api/settings/sources/seedpipe", `{"seedpipeMode":"external","seedpipeUrl":"`+sp.URL+`","seedpipeToken":"wrong"}`)
	if !strings.Contains(rec.Body.String(), "refused the token") {
		t.Errorf("answer: %s", rec.Body.String())
	}
	if st := server.store.State(); st.Seedpipe.URL == sp.URL {
		t.Error("a seedpipe that refused the token was saved")
	}
}

// seedpipe refuses management from another device before it looks at the
// token, so its answer says nothing about the token.
func TestASeedpipeThatOnlyItsOwnMachineManagesIsNotBlamedOnTheToken(t *testing.T) {
	sp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"type":"urn:seedpipe:problem:local-control-only","status":403}`))
	}))
	t.Cleanup(sp.Close)
	for _, token := range []string{seedpipeTestToken, ""} {
		server := newTestServer(t)
		body := postSignals(t, server, "/api/settings/sources/seedpipe", `{"seedpipeMode":"external","seedpipeUrl":"`+sp.URL+`","seedpipeToken":"`+token+`"}`).Body.String()
		if !strings.Contains(body, "Start it with --lan-control and a --token") || strings.Contains(body, "refused the token") || strings.Contains(body, "asks for a token") {
			t.Errorf("with token %q the page does not tell about --lan-control: %s", token, body)
		}
		if st := server.store.State(); st.Seedpipe.URL == sp.URL {
			t.Error("a seedpipe that cannot be managed was saved")
		}
	}
}

// A seedpipe started without a token refuses every host name but localhost,
// such as one a proxy passes on, and no token helps until it is started with
// one.
func TestASeedpipeWithoutATokenUnderAnotherAddressIsToldToGetOne(t *testing.T) {
	sp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"type":"urn:seedpipe:problem:host-not-allowed","status":403}`))
	}))
	t.Cleanup(sp.Close)
	for _, token := range []string{seedpipeTestToken, ""} {
		server := newTestServer(t)
		body := postSignals(t, server, "/api/settings/sources/seedpipe", `{"seedpipeMode":"external","seedpipeUrl":"`+sp.URL+`","seedpipeToken":"`+token+`"}`).Body.String()
		if !strings.Contains(body, "To use seedpipe under this address, start it with --token and enter that token here.") || strings.Contains(body, "refused the token") || strings.Contains(body, "asks for a token") {
			t.Errorf("with token %q the page does not say to start seedpipe with one: %s", token, body)
		}
		if st := server.store.State(); st.Seedpipe.URL == sp.URL {
			t.Error("a seedpipe that refuses this address was saved")
		}
	}
}

func TestTheAddResultNamesTheEngineInUse(t *testing.T) {
	msg, kind := TorrentAddResult(t.Context(), "seedpipe", 2, nil, []string{"bad.torrent"})
	if want := "Added to seedpipe: 2 torrents. seedpipe could not add: bad.torrent."; msg != want || kind != "warning" {
		t.Errorf("got %q (%s), want %q (warning)", msg, kind, want)
	}
}
