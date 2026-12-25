package handlers_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/config"
	"github.com/lieranderl/moviestracker-app/internal/handlers"
	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
	"github.com/lieranderl/moviestracker-app/internal/spupdate"
)

// nextSeedpipe is a release after the bundled one that Moviestracker runs.
func nextSeedpipe(t *testing.T) string {
	t.Helper()
	v, ok := seedpipe.ParseVersion(seedpipe.Bundled().Version)
	if !ok {
		t.Fatal("the lock names no version")
	}
	return seedpipe.Version{Major: v.Major, Minor: v.Minor + 1}.String()
}

// withSeedpipeRelease has GitHub's newest seedpipe be version, already seen;
// its download never answers. program "" is an install without seedpipe.
func withSeedpipeRelease(t *testing.T, version, program string) localOption {
	t.Helper()
	asset, ok := seedpipe.AssetName(version, runtime.GOOS, runtime.GOARCH)
	if !ok {
		t.Skip("seedpipe has no build for this platform")
	}
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/repos/") {
			<-r.Context().Done()
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{"tag_name": "v" + version, "assets": []map[string]any{
			{"name": asset, "size": 1000}, {"name": "SHA256SUMS", "size": 80},
		}}})
	}))
	t.Cleanup(gh.Close)
	return func(c *handlers.Config) {
		launcher := seedpipe.NewLauncher(seedpipe.LaunchConfig{Binary: program, Version: seedpipe.Bundled().Version, Dir: t.TempDir()})
		store, env := c.Store, c.Env
		u := spupdate.New(spupdate.Config{
			DataDir: t.TempDir(), Launcher: launcher,
			Managed: func() bool { return env.SeedpipeURL == "" && store.State().Seedpipe.Mode != config.EngineExternal },
		}, spupdate.WithGitHub(gh.URL, gh.URL), spupdate.WithRetry(time.Millisecond, time.Minute))
		t.Cleanup(u.Close)
		if err := u.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		c.SeedpipeLauncher, c.SeedpipeUpdates = launcher, u
	}
}

func TestAnAdminIsToldOfANewSeedpipeAndInstallsIt(t *testing.T) {
	v := nextSeedpipe(t)
	l := newLocal(t, withAdmin(t), withSeedpipeRelease(t, v, filepath.Join(t.TempDir(), "seedpipe")))
	admin := l.admin(t)

	if page := l.do(t, httpGet("/search"), admin).Body.String(); !strings.Contains(page, "seedpipe "+v+" is available") || !strings.Contains(page, `href="/settings/sources#seedpipe-update"`) {
		t.Error("pages do not tell an administrator about the new seedpipe")
	}
	page := l.do(t, httpGet("/settings/sources"), admin).Body.String()
	if !strings.Contains(page, "Update seedpipe") || !strings.Contains(page, "/releases/tag/v"+v) {
		t.Fatalf("Sources does not offer seedpipe %s:\n%s", v, page)
	}
	addAccount(t, l.store, "sam", config.RoleViewer)
	member := l.signIn(t, l.accounts.Lookup("sam"))
	if page := l.do(t, httpGet("/search"), member).Body.String(); strings.Contains(page, "seedpipe "+v) {
		t.Error("a viewer, who cannot update, is told about the new seedpipe")
	}
	if rr := l.action(t, "/api/seedpipe/update", `{}`, member); rr.Code != http.StatusForbidden {
		t.Errorf("a viewer starting the update got %d, want 403", rr.Code)
	}

	if rr := l.action(t, "/api/seedpipe/update", `{}`, admin); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "Downloading seedpipe") {
		t.Fatalf("starting the update = %d:\n%s", rr.Code, rr.Body.String())
	}
	// What would upset the update, or be lost if it is rolled back, waits.
	for _, path := range []string{"/api/settings/seedpipe/restart", "/api/settings/sources/seedpipe", "/api/settings/seedpipe/seedpipe-streaming"} {
		if rr := l.action(t, path, `{"seedpipeMode":"external","seedpipeUrl":"http://127.0.0.1:1"}`, admin); rr.Code != http.StatusNotFound && !strings.Contains(rr.Body.String(), "seedpipe is being updated") {
			t.Errorf("%s during the update = %d:\n%s", path, rr.Code, rr.Body.String())
		}
	}
	if mode := l.store.State().Seedpipe.Mode; mode == config.EngineExternal {
		t.Error("the engine was changed during the update")
	}
}

func TestAnInstallWithoutSeedpipeOffersToInstallIt(t *testing.T) {
	l := newLocal(t, withAdmin(t), withSeedpipeRelease(t, nextSeedpipe(t), ""))
	page := l.do(t, httpGet("/settings/sources"), l.admin(t)).Body.String()
	if !strings.Contains(page, "Download and install") {
		t.Errorf("Sources does not offer to install seedpipe:\n%s", page)
	}
}

func TestSomeoneElsesSeedpipeIsNotUpdated(t *testing.T) {
	v := nextSeedpipe(t)
	l := newLocal(t, func(st *config.Store) {
		withAdmin(t)(st)
		if err := st.Update(func(s *config.State) error {
			s.Seedpipe = config.Seedpipe{Mode: config.EngineExternal, URL: "http://127.0.0.1:1"}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}, withSeedpipeRelease(t, v, filepath.Join(t.TempDir(), "seedpipe")))
	admin := l.admin(t)
	if page := l.do(t, httpGet("/settings/sources"), admin).Body.String(); strings.Contains(page, v) {
		t.Error("an update is offered for a seedpipe Moviestracker does not run")
	}
	if rr := l.action(t, "/api/seedpipe/update", `{}`, admin); rr.Code != http.StatusNotFound {
		t.Errorf("updating it = %d, want 404", rr.Code)
	}
}
