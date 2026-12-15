package handlers_test

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lieranderl/moviestracker-app/internal/config"
)

func TestOtherAppsIsGoneFromSettings(t *testing.T) {
	l := newLocal(t, withAdmin(t))
	admin := l.admin(t)

	if rr := l.do(t, httptest.NewRequest(http.MethodGet, "/settings/apps", nil), admin); rr.Code != http.StatusNotFound {
		t.Errorf("/settings/apps = %d, want 404", rr.Code)
	}
	for _, path := range []string{"/api/settings/apps", "/api/settings/apps/logins", "/api/settings/apps/logins/livingroomtv/revoke"} {
		if rr := l.action(t, path, `{"appsOn":true,"appsInternet":false,"appName":"Living room TV"}`, admin); rr.Code != http.StatusNotFound {
			t.Errorf("POST %s = %d, want 404", path, rr.Code)
		}
	}
	if page := l.do(t, httptest.NewRequest(http.MethodGet, "/settings/security", nil), admin).Body.String(); strings.Contains(page, `href="/settings/apps"`) {
		t.Error("the settings menu still links to Other apps")
	}
}

func TestAnAdminWhoHadOtherAppsOnIsToldOnceThatItWasRemoved(t *testing.T) {
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	var store *config.Store
	newLocal(t, func(s *config.Store) {
		store = s
		withAdmin(t)(s)
		_ = s.Update(func(st *config.State) error { st.Gateway.Enabled = true; return nil })
	})
	if out := logged.String(); !strings.Contains(out, "level=WARN") || !strings.Contains(out, "Other apps was removed") {
		t.Fatalf("starting with Other apps on logged:\n%s", out)
	}
	if store.State().Gateway.Enabled {
		t.Error("Other apps is still saved as on")
	}

	logged.Reset()
	newLocal(t, func(s *config.Store) {
		_ = s.Update(func(st *config.State) error { *st = store.State(); return nil })
	})
	if strings.Contains(logged.String(), "Other apps was removed") {
		t.Errorf("the next start warned again:\n%s", logged.String())
	}
}
