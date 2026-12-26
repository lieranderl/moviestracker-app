package handlers_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/config"
	"github.com/lieranderl/moviestracker-app/internal/gstinstall"
	"github.com/lieranderl/moviestracker-app/internal/handlers"
	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
)

// withGStreamerDownload gives the server the macOS app's GStreamer installer,
// run by a script that downloads slowly until the test ends. installed are
// the versions it downloaded before; the script installs 1.28.7.
func withGStreamerDownload(t *testing.T, installed ...string) localOption {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the script download is the macOS app's; Windows downloads GStreamer's packages")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "install-gstreamer.sh")
	body := `#!/bin/sh
case "$1" in
  --version) echo 1.28.7; exit 0 ;;
  --size) echo 153594157; exit 0 ;;
esac
mkdir -p "$1/.download"
head -c 1000000 /dev/zero > "$1/.download/gstreamer.pkg"
sleep 30
`
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil { // #nosec G306 -- an executable fixture
		t.Fatal(err)
	}
	for _, version := range installed {
		lib := filepath.Join(dir, "gstreamer", version, "lib")
		if err := os.MkdirAll(lib, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(lib, "libgstreamer-1.0.0.dylib"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	inst := gstinstall.New(script, filepath.Join(dir, "gstreamer"), nil)
	t.Cleanup(inst.Close)
	return func(c *handlers.Config) { c.GStreamer = inst }
}

// withAppsSeedpipe makes seedpipe the engine, run by Moviestracker, and
// answering at a stand-in that reports whether its HLS conversion is on.
func withAppsSeedpipe(t *testing.T, hls bool) (func(*config.Store), localOption) {
	t.Helper()
	sp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/status" {
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprintf(w, `{"version":"0.7.0","hls":%t}`, hls)
	}))
	t.Cleanup(sp.Close)
	prepare := func(st *config.Store) {
		withAdmin(t)(st)
		if err := st.Update(func(s *config.State) error {
			s.Seedpipe.Mode = config.EngineManaged
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	opt := func(c *handlers.Config) {
		c.Seedpipe = seedpipe.NewEngine(sp.URL, "token")
		c.SeedpipeLauncher = seedpipe.NewLauncher(seedpipe.LaunchConfig{Binary: filepath.Join(t.TempDir(), "seedpipe"), Dir: t.TempDir()})
	}
	return prepare, opt
}

func TestTheAdminInstallsGStreamerForTheAppsSeedpipe(t *testing.T) {
	prepare, spOpt := withAppsSeedpipe(t, false)
	l := newLocal(t, prepare, spOpt, withGStreamerDownload(t))
	admin := l.admin(t)

	page := l.do(t, httptest.NewRequest(http.MethodGet, "/settings/sources", nil), admin).Body.String()
	if !strings.Contains(page, "Install GStreamer (146 MB)") || !strings.Contains(page, `/api/gstreamer`) {
		t.Fatalf("Sources page does not offer GStreamer for seedpipe:\n%s", page)
	}
	addAccount(t, l.store, "sam", config.RoleViewer)
	member := l.signIn(t, l.accounts.Lookup("sam"))
	if rr := l.action(t, "/api/gstreamer/install", `{}`, member); rr.Code != http.StatusForbidden {
		t.Errorf("a viewer starting the install got %d, want 403", rr.Code)
	}
	rr := l.action(t, "/api/gstreamer/install", `{}`, admin)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "Downloading GStreamer 1.28.7") {
		t.Fatalf("starting the install = %d:\n%s", rr.Code, rr.Body.String())
	}
}

func TestGStreamerIsNotOfferedForSomeoneElsesSeedpipe(t *testing.T) {
	prepare, spOpt := withAppsSeedpipe(t, false)
	l := newLocal(t, func(st *config.Store) {
		prepare(st)
		if err := st.Update(func(s *config.State) error {
			s.Seedpipe = config.Seedpipe{Mode: config.EngineExternal, URL: "http://127.0.0.1:1"}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}, spOpt, withGStreamerDownload(t))
	admin := l.admin(t)
	page := l.do(t, httptest.NewRequest(http.MethodGet, "/settings/sources", nil), admin).Body.String()
	if strings.Contains(page, "Install GStreamer") {
		t.Error("GStreamer is offered although Moviestracker does not run seedpipe")
	}
	if rr := l.action(t, "/api/gstreamer/install", `{}`, admin); rr.Code != http.StatusNotFound {
		t.Errorf("install without the managed seedpipe = %d, want 404", rr.Code)
	}
}

func TestTheDashboardOffersGStreamerWhenTheAppsSeedpipeLacksIt(t *testing.T) {
	prepare, spOpt := withAppsSeedpipe(t, false)
	l := newLocal(t, prepare, spOpt, withGStreamerDownload(t))
	admin := l.admin(t)
	if page := l.do(t, httptest.NewRequest(http.MethodGet, "/dashboard", nil), admin).Body.String(); !strings.Contains(page, `id="gst-setup"`) {
		t.Error("the dashboard has no place for the GStreamer card")
	}
	body := openStreams(t, l, admin, 300*time.Millisecond, "/api/dashboard?stream=true")[0]
	if !strings.Contains(body, "Install GStreamer (146 MB)") || !strings.Contains(body, "install?compact=1") {
		t.Errorf("dashboard stream does not offer GStreamer:\n%s", body)
	}
}

func TestClosingTheGStreamerMessageNeedsASignInAndLeavesAnInstallRunning(t *testing.T) {
	prepare, spOpt := withAppsSeedpipe(t, false)
	l := newLocal(t, prepare, spOpt, withGStreamerDownload(t))
	admin := l.admin(t)
	l.action(t, "/api/gstreamer/install", `{}`, admin)

	if rr := l.action(t, "/api/gstreamer/dismiss?compact=1", `{}`, nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("closing it signed out = %d, want 401", rr.Code)
	}
	rr := l.action(t, "/api/gstreamer/dismiss?compact=1", `{}`, admin)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "Downloading GStreamer 1.28.7") {
		t.Errorf("closing it during the download = %d, want the download still shown:\n%s", rr.Code, rr.Body.String())
	}
}

func TestTheGStreamerCardSaysSeedpipeConvertsOnceItsHLSIsOn(t *testing.T) {
	prepare, spOpt := withAppsSeedpipe(t, true)
	l := newLocal(t, prepare, spOpt, withGStreamerDownload(t))
	page := l.do(t, httptest.NewRequest(http.MethodGet, "/settings/sources", nil), l.admin(t)).Body.String()
	if strings.Contains(page, "Install GStreamer (") || !strings.Contains(page, "converts MKV files") {
		t.Errorf("with seedpipe's HLS on, the card should say MKV files play, not offer the download:\n%s", page)
	}
}

// withWindowsGStreamerDownload gives the server the Windows app's GStreamer
// installer, whose download does not end before the test does.
func withWindowsGStreamerDownload(t *testing.T) localOption {
	t.Helper()
	over := make(chan struct{})
	pypi := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { <-over }))
	inst := gstinstall.NewFromPackages(gstinstall.Release{
		Version:  "1.28.9",
		Packages: []gstinstall.Package{{Name: "gstreamer_libs", URL: pypi.URL, Size: 100 << 20}},
	}, filepath.Join(t.TempDir(), "gstreamer"), nil)
	t.Cleanup(func() {
		inst.Close()
		close(over)
		pypi.Close()
		for inst.Status().Running() {
			time.Sleep(time.Millisecond)
		}
	})
	return func(c *handlers.Config) { c.GStreamer = inst }
}

func TestTheAdminInstallsGStreamerForSeedpipeOnWindows(t *testing.T) {
	prepare, spOpt := withAppsSeedpipe(t, false)
	l := newLocal(t, prepare, spOpt, withWindowsGStreamerDownload(t))
	admin := l.admin(t)

	page := l.do(t, httptest.NewRequest(http.MethodGet, "/settings/sources", nil), admin).Body.String()
	if !strings.Contains(page, "Install GStreamer (100 MB)") || !strings.Contains(page, "From pypi.org, about 150 MB on disk") {
		t.Fatalf("Sources page does not offer GStreamer, its size and where it comes from:\n%s", page)
	}
	rr := l.action(t, "/api/gstreamer/install", `{}`, admin)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "Downloading GStreamer 1.28.9") {
		t.Fatalf("starting the install = %d:\n%s", rr.Code, rr.Body.String())
	}
}

func TestTheOpenGStreamerCardFollowsAnExternalSeedpipe(t *testing.T) {
	own := handlers.NewSeedpipeDouble(t)
	prepare, spOpt := withAppsSeedpipe(t, false)
	l := newLocal(t, prepare, spOpt, withWindowsGStreamerDownload(t), fastLive)
	admin := l.admin(t)
	time.AfterFunc(500*time.Millisecond, func() {
		l.action(t, "/api/settings/sources/seedpipe", `{"seedpipeMode":"external","seedpipeUrl":"`+own.URL+`","seedpipeToken":"`+handlers.SeedpipeTestToken+`"}`, admin)
	})
	body := openStreams(t, l, admin, 2*time.Second, "/api/gstreamer")[0]
	offer, gone := strings.Index(body, "Install GStreamer (100 MB)"), strings.LastIndex(body, `<div id="gst-setup"></div>`)
	if offer < 0 || gone < offer {
		t.Errorf("the open card does not follow the engine (offer at %d, gone at %d):\n%s", offer, gone, body)
	}
}

func TestTheStreamingPageOffersGStreamerForSeedpipe(t *testing.T) {
	prepare, spOpt := withAppsSeedpipe(t, false)
	l := newLocal(t, prepare, spOpt, withWindowsGStreamerDownload(t))
	page := l.do(t, httptest.NewRequest(http.MethodGet, "/torrents", nil), l.admin(t)).Body.String()
	if !strings.Contains(page, "Install GStreamer (100 MB)") {
		t.Error("the Streaming page does not offer GStreamer, though MKV files do not play there")
	}
}

// With seedpipe down nobody knows whether GStreamer works: the pages say so,
// and do not send the administrator to download it again.
func TestAnInstalledGStreamerIsNotOfferedAgainWhileSeedpipeIsDown(t *testing.T) {
	prepare, spOpt := withAppsSeedpipe(t, true)
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	l := newLocal(t, prepare, spOpt, withGStreamerDownload(t, "1.28.7"), fastLive, func(c *handlers.Config) {
		c.Seedpipe = seedpipe.NewEngine(down.URL, "token")
	})
	admin := l.admin(t)
	get := func(path string) string {
		return l.do(t, httptest.NewRequest(http.MethodGet, path, nil), admin).Body.String()
	}
	const why = "GStreamer 1.28.7 is installed, but the torrent server is not answering"
	for where, body := range map[string]string{
		"Sources":            get("/settings/sources"),
		"Streaming":          get("/torrents"),
		"the open card":      openStreams(t, l, admin, 500*time.Millisecond, "/api/gstreamer")[0],
		"the open dashboard": dashboardUntil(t, l, admin, why),
	} {
		if !strings.Contains(body, why) {
			t.Errorf("%s does not say that the torrent server is not answering", where)
		}
		if strings.Contains(body, "Install GStreamer (") || strings.Contains(body, "Not installed") {
			t.Errorf("%s offers the installed GStreamer again", where)
		}
	}
}

// A GStreamer from Homebrew or its own installer is known only by seedpipe:
// while that is down the pages do not call it missing, nor offer another.
func TestGStreamerIsNotCalledMissingWhileSeedpipeIsDown(t *testing.T) {
	prepare, spOpt := withAppsSeedpipe(t, true)
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	l := newLocal(t, prepare, spOpt, withGStreamerDownload(t), fastLive, func(c *handlers.Config) {
		c.Seedpipe = seedpipe.NewEngine(down.URL, "token")
	})
	admin := l.admin(t)
	const why = "The torrent server is not answering, so it is not known whether GStreamer works."
	for _, c := range []struct {
		where string
		body  func() string
	}{
		{"Sources", func() string {
			return l.do(t, httptest.NewRequest(http.MethodGet, "/settings/sources", nil), admin).Body.String()
		}},
		{"Streaming", func() string {
			return l.do(t, httptest.NewRequest(http.MethodGet, "/torrents", nil), admin).Body.String()
		}},
		{"the open card", func() string { return openStreams(t, l, admin, 500*time.Millisecond, "/api/gstreamer")[0] }},
		{"the open dashboard", func() string { return dashboardUntil(t, l, admin, `id="gst-setup-title"`) }},
	} {
		body := c.body()
		if !strings.Contains(body, why) || !strings.Contains(body, "Not checked") {
			t.Errorf("%s does not say that nobody knows whether GStreamer works", c.where)
		}
		if strings.Contains(body, "Install GStreamer (") || strings.Contains(body, "Not installed") {
			t.Errorf("%s calls GStreamer missing", c.where)
		}
	}
}

// Someone who really has no GStreamer gets the button once seedpipe says so.
func TestTheOpenPagesOfferGStreamerOnceSeedpipeAnswersWithoutIt(t *testing.T) {
	const unknown, offer = "it is not known whether GStreamer works", "Install GStreamer (146 MB)"
	for where, path := range map[string]string{"the open card": "/api/gstreamer", "the open dashboard": "/api/dashboard?stream=true"} {
		var started atomic.Bool
		sp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if !started.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(`{"version":"1.6.0","hls":false}`))
		}))
		t.Cleanup(sp.Close)
		prepare, spOpt := withAppsSeedpipe(t, false)
		l := newLocal(t, prepare, spOpt, withGStreamerDownload(t), fastLive, func(c *handlers.Config) {
			c.Seedpipe = seedpipe.NewEngine(sp.URL, "token")
		})
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		page := &dashboardResponse{ResponseRecorder: httptest.NewRecorder(), cancel: cancel, done: func(body string) bool {
			if strings.Contains(body, unknown) {
				started.Store(true)
			}
			return strings.Contains(body, offer)
		}}
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
		req.AddCookie(l.admin(t))
		l.server.ServeHTTP(page, req)
		first, then := strings.Index(page.Body.String(), unknown), strings.Index(page.Body.String(), offer)
		if first < 0 || then < first {
			t.Errorf("%s says that it is not known at %d and offers GStreamer at %d, want the offer after it", where, first, then)
		}
	}
}

// Until seedpipe's first answer the open pages wait, rather than say for a
// moment that it does not answer.
func TestTheGStreamerCardWaitsForSeedpipesFirstAnswer(t *testing.T) {
	for whose, installed := range map[string][]string{"downloaded by Moviestracker": {"1.28.7"}, "installed by the user": nil} {
		prepare, spOpt := withAppsSeedpipe(t, true)
		slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(300 * time.Millisecond)
			_, _ = w.Write([]byte(`{"version":"1.6.0","hls":true}`))
		}))
		t.Cleanup(slow.Close)
		l := newLocal(t, prepare, spOpt, withGStreamerDownload(t, installed...), fastLive, func(c *handlers.Config) {
			c.Seedpipe = seedpipe.NewEngine(slow.URL, "token")
		})
		admin := l.admin(t)
		bodies := openStreams(t, l, admin, 1500*time.Millisecond, "/api/gstreamer", "/api/dashboard?stream=true")
		for i, where := range []string{"the open card", "the open dashboard"} {
			if strings.Contains(bodies[i], "is not answering") || strings.Contains(bodies[i], "Install GStreamer (") {
				t.Errorf("%s judged the GStreamer %s before seedpipe answered", where, whose)
			}
		}
		if !strings.Contains(bodies[0], "converts MKV files") {
			t.Errorf("the open card never says that the GStreamer %s works:\n%s", whose, bodies[0])
		}
	}
}
