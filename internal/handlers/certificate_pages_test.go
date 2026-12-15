package handlers_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The app no longer manages a TorrServer certificate: its pages and API
// answer plain 404, even while TorrServer is still the engine.
func TestTheAppHasNoCertificatePagesAnyMore(t *testing.T) {
	l, _, admin := managedLocal(t)
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/settings/https"},
		{http.MethodPost, "/api/settings/engine/https"},
		{http.MethodGet, "/api/settings/https/certificate"},
		{http.MethodPost, "/api/settings/https/certificate"},
		{http.MethodPost, "/api/settings/https/certificate/files"},
		{http.MethodPost, "/api/settings/https/certificate/self-signed"},
		{http.MethodPost, "/api/settings/https/certificate/regenerate"},
	} {
		req := httptest.NewRequest(c.method, c.path, strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Datastar-Request", "true")
		if rr := l.do(t, req, admin); rr.Code != http.StatusNotFound {
			t.Errorf("%s %s = %d, want 404", c.method, c.path, rr.Code)
		}
	}
	page := l.do(t, httptest.NewRequest(http.MethodGet, "/settings/sources", nil), admin).Body.String()
	if strings.Contains(page, `href="/settings/https"`) {
		t.Errorf("the settings menu still links to the removed HTTPS page")
	}
}
