package handlers_test

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/lieranderl/moviestracker-app/internal/handlers"
)

const duneHash = "dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c"

var shareLink = regexp.MustCompile(`/s/[0-9a-f]{40}\.\d+\.\d+\.[A-Za-z0-9_-]+/[^"'\s<]*`)

func TestTheTorrentsPageGivesSignedLinksAndNeverTheEngineAddress(t *testing.T) {
	engine := handlers.NewSeedpipeDouble(t, duneOnSeedpipe())
	l := newLocal(t, withAdmin(t), withSeedpipeAt(t, engine.URL))

	page := l.do(t, httptest.NewRequest(http.MethodGet, "/torrents", nil), l.admin(t)).Body.String()
	if strings.Contains(page, engine.URL) || strings.Contains(page, strings.TrimPrefix(engine.URL, "http://")) {
		t.Fatalf("the torrents page contains the engine address %s", engine.URL)
	}
	link := shareLink.FindString(page)
	if link == "" {
		t.Fatalf("no signed /s/ link on the page")
	}

	// VLC or a TV opens it without any Moviestracker session.
	rr := l.do(t, httptest.NewRequest(http.MethodGet, link, nil), nil)
	if rr.Code != http.StatusOK || rr.Body.String() != "video bytes" {
		t.Fatalf("GET %s = %d %q, want the stream", link, rr.Code, rr.Body.String())
	}
	if asked := engine.Asked(http.MethodGet, "/stream/"); len(asked) != 1 || asked[0] != "/stream/"+duneHash+"/0" {
		t.Errorf("engine was asked %q, want the stream of file 1 of %s", asked, duneHash)
	}
}

func TestAChangedLinkReachesNothing(t *testing.T) {
	engine := handlers.NewSeedpipeDouble(t, duneOnSeedpipe())
	l := newLocal(t, withAdmin(t), withSeedpipeAt(t, engine.URL))
	link := shareLink.FindString(l.do(t, httptest.NewRequest(http.MethodGet, "/torrents", nil), l.admin(t)).Body.String())
	if link == "" {
		t.Fatal("no signed link on the page")
	}
	parts := strings.SplitN(strings.TrimPrefix(link, "/s/"), "/", 2)
	token := strings.Split(parts[0], ".")
	for name, bad := range map[string]string{
		"other file":   "/s/" + strings.Join([]string{token[0], "2", token[2], token[3]}, ".") + "/x.mkv",
		"bad mac":      "/s/" + strings.Join([]string{token[0], token[1], token[2], "AAAA"}, ".") + "/x.mkv",
		"engine paths": "/s/" + parts[0] + "/../../settings",
		"no token":     "/s/",
	} {
		rr := l.do(t, httptest.NewRequest(http.MethodGet, bad, nil), nil)
		if rr.Code == http.StatusOK {
			t.Errorf("%s: GET %s = 200, want refused", name, bad)
		}
	}
	if asked := engine.Asked("", "/stream"); len(asked) != 0 {
		t.Errorf("changed links reached the engine: %q", asked)
	}
	if asked := engine.Asked("", "/api/v1/settings"); len(asked) != 0 {
		t.Errorf("a link reached the engine's settings: %q", asked)
	}
}

func TestAPlaylistListsTheSignedLinkOfEachFileToPlayDirect(t *testing.T) {
	for _, kind := range []string{"", "direct"} {
		engine := handlers.NewSeedpipeDouble(t, duneOnSeedpipe())
		l := newLocal(t, withAdmin(t), withSeedpipeAt(t, engine.URL))
		req := httptest.NewRequest(http.MethodGet, "/api/torrents/playlist?hash="+duneHash+"&kind="+kind, nil)
		req.Host = "192.168.1.20:8095"
		rr := l.do(t, req, l.admin(t))
		body := rr.Body.String()
		if !strings.Contains(rr.Header().Get("Content-Disposition"), `attachment; filename="Dune.m3u8"`) {
			t.Errorf("kind=%q: playlist is not a Dune.m3u8 download: %q", kind, rr.Header().Get("Content-Disposition"))
		}
		if strings.Contains(body, engine.URL) {
			t.Errorf("kind=%q: playlist contains the engine address:\n%s", kind, body)
		}
		var entries []string
		for line := range strings.Lines(body) {
			if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
				entries = append(entries, line)
			}
		}
		if len(entries) != 1 || !strings.HasPrefix(entries[0], "http://192.168.1.20:8095/s/") || !strings.HasSuffix(entries[0], "/Dune.2021.mkv") {
			t.Errorf("kind=%q: entries %q, want one signed link ending in /Dune.2021.mkv", kind, entries)
		}
	}
}

// seedpipe converts to HLS only for the player here: there are no HLS
// playlists or links for other players.
func TestThereAreNoHLSLinksForOtherPlayers(t *testing.T) {
	engine := handlers.NewSeedpipeDouble(t, duneOnSeedpipe())
	engine.SetHLS(true)
	l := newLocal(t, withAdmin(t), withSeedpipeAt(t, engine.URL))
	admin := l.admin(t)
	rr := l.do(t, httptest.NewRequest(http.MethodGet, "/api/torrents/playlist?hash="+duneHash+"&kind=hls", nil), admin)
	if rr.Code != http.StatusConflict || shareLink.MatchString(rr.Body.String()) {
		t.Errorf("HLS playlist = %d %q, want 409 and no links", rr.Code, rr.Body.String())
	}
	direct := shareLink.FindString(l.do(t, httptest.NewRequest(http.MethodGet, "/torrents", nil), admin).Body.String())
	if direct == "" {
		t.Fatal("no share link on the page")
	}
	token := direct[:strings.LastIndex(direct, "/")]
	for _, path := range []string{"/hls/master.m3u8", "/hls/video.m3u8?audio=0", "/hls/seg/0.m4s?audio=0"} {
		if rr := l.do(t, httptest.NewRequest(http.MethodGet, token+path, nil), nil); rr.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, rr.Code)
		}
	}
	if asked := engine.Asked("", "/stream"); len(asked) != 0 {
		t.Errorf("HLS link requests reached the engine: %q", asked)
	}
}

func TestAPlayerThatHangsUpIsNotReportedAsAnEngineFailure(t *testing.T) {
	engine := handlers.NewSeedpipeDouble(t, duneOnSeedpipe())
	l := newLocal(t, withAdmin(t), withSeedpipeAt(t, engine.URL))
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the player closed before the proxy reached the engine
	rr := l.do(t, httptest.NewRequest(http.MethodGet, "/api/torrents/stream/stream/x.mkv?link="+duneHash+"&index=1&play", nil).WithContext(ctx), l.admin(t))
	if rr.Code == http.StatusBadGateway {
		t.Errorf("a cancelled request was answered 502 %q, as if the engine had failed", rr.Body.String())
	}
}

// withLAN makes this machine's network address ip.
func withLAN(ip string) localOption {
	return func(c *handlers.Config) { c.LANAddress = func() string { return ip } }
}

func TestLinksCopiedOnThisMachineUseItsNetworkAddressNotLocalhost(t *testing.T) {
	engine := handlers.NewSeedpipeDouble(t, duneOnSeedpipe())
	l := newLocal(t, withAdmin(t), withSeedpipeAt(t, engine.URL), withLAN("192.168.0.170"))
	cookie := l.admin(t)
	for host, want := range map[string]string{
		"localhost:8095":     "http://192.168.0.170:8095/s/",
		"127.0.0.1:8095":     "http://192.168.0.170:8095/s/",
		"[::1]:8095":         "http://192.168.0.170:8095/s/",
		"192.168.0.170:8095": "http://192.168.0.170:8095/s/",
		"media.local:8095":   "http://media.local:8095/s/", // a name devices already reach
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/torrents/playlist?hash="+duneHash, nil)
		req.Host = host
		rr := l.do(t, req, cookie)
		if body := rr.Body.String(); !strings.Contains(body, want) {
			t.Errorf("opened as %s: playlist links do not start with %s:\n%s", host, want, body)
		}
		// Its links are signed for a while: never a cached copy with old ones.
		if cc := rr.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("playlist Cache-Control = %q, want no-store", cc)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/torrents", nil)
	req.Host = "localhost:8095"
	if page := html.UnescapeString(l.do(t, req, cookie).Body.String()); !strings.Contains(page, `linkOrigin: "http://192.168.0.170:8095"`) {
		t.Error("the torrents page does not give copy buttons and players the network address")
	}
}

func TestWithoutANetworkLinksKeepTheAddressInUse(t *testing.T) {
	engine := handlers.NewSeedpipeDouble(t, duneOnSeedpipe())
	l := newLocal(t, withAdmin(t), withSeedpipeAt(t, engine.URL), withLAN(""))
	req := httptest.NewRequest(http.MethodGet, "/api/torrents/playlist?hash="+duneHash, nil)
	req.Host = "localhost:8095"
	if body := l.do(t, req, l.admin(t)).Body.String(); !strings.Contains(body, "http://localhost:8095/s/") {
		t.Errorf("with no network, links should stay on localhost:\n%s", body)
	}
}
