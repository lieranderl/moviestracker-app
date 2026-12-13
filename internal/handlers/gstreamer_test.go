package handlers_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/config"
	"github.com/lieranderl/moviestracker-app/internal/gstinstall"
	"github.com/lieranderl/moviestracker-app/internal/handlers"
	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
)

// withGStreamerDownload gives the server the macOS app's GStreamer installer,
// run by a script that downloads slowly until the test ends.
func withGStreamerDownload(t *testing.T) localOption {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the GStreamer download is part of the macOS app; Windows' TorrServer carries GStreamer")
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
	inst := gstinstall.New(script, filepath.Join(dir, "gstreamer"), nil)
	t.Cleanup(inst.Close)
	return func(c *handlers.Config) { c.GStreamer = inst }
}

func TestTheAdminInstallsGStreamerFromTheSourcesPage(t *testing.T) {
	engineOpt, _ := withEngine(t)
	l := newLocal(t, withAdmin(t), engineOpt, withGStreamerDownload(t))
	admin := l.admin(t)
	l.action(t, "/api/settings/sources/torrserver", `{"torrserverMode":"managed"}`, admin)
	if l.store.State().TorrServer.Mode != config.EngineManaged {
		t.Fatal("the managed engine did not start")
	}

	page := l.do(t, httptest.NewRequest(http.MethodGet, "/settings/sources", nil), admin).Body.String()
	if !strings.Contains(page, "Install GStreamer (146 MB)") || !strings.Contains(page, `/api/gstreamer`) {
		t.Fatalf("Sources page does not offer GStreamer:\n%s", page)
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

func TestGStreamerIsNotOfferedForSomeoneElsesTorrServer(t *testing.T) {
	engineOpt, _ := withEngine(t)
	l := newLocal(t, withAdmin(t), engineOpt, withGStreamerDownload(t))
	admin := l.admin(t)
	if err := l.store.Update(func(st *config.State) error {
		st.TorrServer.Mode, st.TorrServer.URL = config.EngineExternal, "http://127.0.0.1:1"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	page := l.do(t, httptest.NewRequest(http.MethodGet, "/settings/sources", nil), admin).Body.String()
	if strings.Contains(page, "Install GStreamer") {
		t.Error("GStreamer is offered although Moviestracker does not run TorrServer")
	}
	if rr := l.action(t, "/api/gstreamer/install", `{}`, admin); rr.Code != http.StatusNotFound {
		t.Errorf("install without the managed engine = %d, want 404", rr.Code)
	}
}

func TestTheDashboardOffersGStreamerWhenTheAppsTorrServerLacksIt(t *testing.T) {
	engineOpt, _ := withEngine(t)
	l := newLocal(t, withAdmin(t), engineOpt, withGStreamerDownload(t))
	admin := l.admin(t)
	l.action(t, "/api/settings/sources/torrserver", `{"torrserverMode":"managed"}`, admin)
	if page := l.do(t, httptest.NewRequest(http.MethodGet, "/dashboard", nil), admin).Body.String(); !strings.Contains(page, `id="gst-setup"`) {
		t.Error("the dashboard has no place for the GStreamer card")
	}
	body := openStreams(t, l, admin, 300*time.Millisecond, "/api/dashboard?stream=true")[0]
	if !strings.Contains(body, "Install GStreamer (146 MB)") || !strings.Contains(body, "install?compact=1") {
		t.Errorf("dashboard stream does not offer GStreamer:\n%s", body)
	}
}

func TestClosingTheGStreamerMessageNeedsASignInAndLeavesAnInstallRunning(t *testing.T) {
	engineOpt, _ := withEngine(t)
	l := newLocal(t, withAdmin(t), engineOpt, withGStreamerDownload(t))
	admin := l.admin(t)
	l.action(t, "/api/settings/sources/torrserver", `{"torrserverMode":"managed"}`, admin)
	l.action(t, "/api/gstreamer/install", `{}`, admin)

	if rr := l.action(t, "/api/gstreamer/dismiss?compact=1", `{}`, nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("closing it signed out = %d, want 401", rr.Code)
	}
	rr := l.action(t, "/api/gstreamer/dismiss?compact=1", `{}`, admin)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "Downloading GStreamer 1.28.7") {
		t.Errorf("closing it during the download = %d, want the download still shown:\n%s", rr.Code, rr.Body.String())
	}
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
			s.Engine = config.EngineSeedpipe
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
	if !strings.Contains(page, "Install GStreamer (146 MB)") {
		t.Fatalf("Sources page does not offer GStreamer for seedpipe:\n%s", page)
	}
	rr := l.action(t, "/api/gstreamer/install", `{}`, admin)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "Downloading GStreamer 1.28.7") {
		t.Fatalf("starting the install = %d:\n%s", rr.Code, rr.Body.String())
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

// Windows' TorrServer carries a GStreamer of its own.
func TestGStreamerIsNotOfferedForTorrServerOnWindows(t *testing.T) {
	engineOpt, _ := withEngine(t)
	l := newLocal(t, withAdmin(t), engineOpt, withWindowsGStreamerDownload(t))
	admin := l.admin(t)
	l.action(t, "/api/settings/sources/torrserver", `{"torrserverMode":"managed"}`, admin)
	page := l.do(t, httptest.NewRequest(http.MethodGet, "/settings/sources", nil), admin).Body.String()
	if strings.Contains(page, "Install GStreamer") {
		t.Error("GStreamer is offered for a TorrServer that has it")
	}
	if rr := l.action(t, "/api/gstreamer/install", `{}`, admin); rr.Code != http.StatusNotFound {
		t.Errorf("installing it for TorrServer = %d, want 404", rr.Code)
	}
}

func TestChoosingSeedpipeBringsUpTheGStreamerOfferOnTheOpenPage(t *testing.T) {
	prepare, spOpt := withAppsSeedpipe(t, false)
	l := newLocal(t, func(st *config.Store) {
		prepare(st)
		if err := st.Update(func(s *config.State) error { s.Engine = config.EngineTorrServer; return nil }); err != nil {
			t.Fatal(err)
		}
	}, spOpt, withWindowsGStreamerDownload(t))
	admin := l.admin(t)

	for _, path := range []string{"/settings/sources", "/torrents"} {
		page := l.do(t, httptest.NewRequest(http.MethodGet, path, nil), admin).Body.String()
		if strings.Contains(page, "Install GStreamer (") {
			t.Errorf("%s offers GStreamer before seedpipe is chosen", path)
		}
		if !strings.Contains(page, `id="gst-setup"`) || !strings.Contains(page, `/api/gstreamer`) {
			t.Errorf("%s has no place for the offer, nor follows it", path)
		}
	}
}

func TestTheOpenGStreamerCardFollowsAChangeOfEngine(t *testing.T) {
	ts := newFakeEngine(t, false)
	prepare, spOpt := withAppsSeedpipe(t, false)
	l := newLocal(t, prepare, spOpt, withWindowsGStreamerDownload(t), fastLive)
	admin := l.admin(t)
	time.AfterFunc(500*time.Millisecond, func() {
		l.action(t, "/api/settings/sources/torrserver", `{"torrserverMode":"external","torrserverUrl":"`+ts.URL+`"}`, admin)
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
