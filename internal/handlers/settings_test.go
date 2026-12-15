package handlers_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lieranderl/moviestracker-app/internal/handlers"
)

// seedpipe is the only engine: TorrServer's settings pages, its GStreamer
// settings and the engine switch answer plain 404.
func TestTorrServersSettingsAreGone(t *testing.T) {
	engine := handlers.NewSeedpipeDouble(t, duneOnSeedpipe())
	l := newLocal(t, withAdmin(t), withSeedpipeAt(t, engine.URL))
	admin := l.admin(t)
	for _, path := range []string{"/settings/storage", "/settings/sharing", "/settings/gstreamer", "/settings/https", "/settings/apps"} {
		if rr := l.do(t, httptest.NewRequest(http.MethodGet, path, nil), admin); rr.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, rr.Code)
		}
	}
	for _, path := range []string{
		"/api/settings/sources/torrserver", "/api/settings/sources/engine", "/api/settings/engine/restart",
		"/api/settings/engine/streaming", "/api/settings/gstreamer", "/api/settings/gstreamer/reset",
	} {
		if rr := l.action(t, path, `{"torrserverMode":"managed","engineKind":"torrserver"}`, admin); rr.Code != http.StatusNotFound {
			t.Errorf("POST %s = %d, want 404", path, rr.Code)
		}
	}
	if rr := l.do(t, httptest.NewRequest(http.MethodGet, "/api/torrserver/probe?hash="+duneHash+"&index=1", nil), admin); rr.Code != http.StatusNotFound {
		t.Errorf("GET /api/torrserver/probe = %d, want 404", rr.Code)
	}
	page := l.do(t, httptest.NewRequest(http.MethodGet, "/settings/sources", nil), admin).Body.String()
	for _, path := range []string{"/settings/storage", "/settings/sharing", "/settings/gstreamer"} {
		if strings.Contains(page, `href="`+path+`"`) {
			t.Errorf("the settings menu still links to %s", path)
		}
	}
	for _, path := range []string{"/settings/engine", "/settings/streaming", "/settings/network"} {
		if !strings.Contains(page, `href="`+path+`"`) {
			t.Errorf("the settings menu lost seedpipe's %s", path)
		}
	}
}

func TestCancellingSharedLinksStopsTheOldOnes(t *testing.T) {
	engine := handlers.NewSeedpipeDouble(t, duneOnSeedpipe())
	l := newLocal(t, withAdmin(t), withSeedpipeAt(t, engine.URL))
	admin := l.admin(t)
	old := shareLink.FindString(l.do(t, httptest.NewRequest(http.MethodGet, "/torrents", nil), admin).Body.String())
	if old == "" {
		t.Fatal("no share link on the page")
	}
	l.action(t, "/api/settings/security/cancel-links", `{}`, admin)
	if rr := l.do(t, httptest.NewRequest(http.MethodGet, old, nil), nil); rr.Code == http.StatusOK {
		t.Error("a cancelled link still streams")
	}
	fresh := shareLink.FindString(l.do(t, httptest.NewRequest(http.MethodGet, "/torrents", nil), admin).Body.String())
	if rr := l.do(t, httptest.NewRequest(http.MethodGet, fresh, nil), nil); rr.Code != http.StatusOK {
		t.Errorf("a new link after cancelling: %d, want 200", rr.Code)
	}
}
