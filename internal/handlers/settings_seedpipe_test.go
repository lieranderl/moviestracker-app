package handlers

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/auth"
	"github.com/lieranderl/moviestracker-app/internal/config"
)

// settingsSeedpipe is a seedpipe whose engine settings the test controls.
type settingsSeedpipe struct {
	mu        sync.Mutex
	defaults  map[string]any
	saved     map[string]any
	running   map[string]any
	locked    []string
	puts      []map[string]any
	restarts  int
	noRestart bool   // it cannot restart itself
	noStore   bool   // it runs without a state folder
	badStore  string // why it could not open its state folder
	portError string // why the peer port could not be opened
	noPort    bool   // no other peer port could be opened either
	refuse    string // a problem every call is refused with, 403
	metrics   string // what /metrics answers; empty for none
	torrents  string // its torrents; empty for none
	noHLS     bool
	down      bool   // it answers nothing useful
	tooOld    bool   // it has no settings API
	refusePut string // the detail a save is refused with
	noStart   string // the detail a restart is refused with
	onPut     func() // runs after a save
	// streaming gets a value when a file's stream began; the stream then
	// stays open until its player leaves.
	streaming chan struct{}
	started   time.Time
}

func newSettingsSeedpipe(saved map[string]any) *settingsSeedpipe {
	f := &settingsSeedpipe{started: time.Now().Add(-2 * time.Hour), saved: map[string]any{}, defaults: map[string]any{
		"cache_mib": 64, "cache_burst_mib": 256, "peers": 80, "bt_port": 0, "dht": true, "upnp": true, "natpmp": true,
		"public_trackers": true, "stall_timeout_secs": 30, "download_limit_kib": 0, "upload_limit_kib": 0, "no_upload": false, "update_check": true,
	}}
	maps.Copy(f.saved, saved)
	f.running = f.next()
	return f
}

// next is what the next start runs with.
func (f *settingsSeedpipe) next() map[string]any {
	out := maps.Clone(f.defaults)
	for key, value := range f.saved {
		if value != nil && !slices.Contains(f.locked, key) {
			out[key] = value
		}
	}
	return out
}

func (f *settingsSeedpipe) view() map[string]any {
	encode := func(v any) string { raw, _ := json.Marshal(v); return string(raw) }
	var portError any
	if f.portError != "" {
		portError = f.portError
	}
	var storeError any
	if f.badStore != "" {
		storeError = f.badStore
	}
	running, upcoming := maps.Clone(f.running), f.next()
	if f.portError != "" || running["bt_port"] == 0 {
		running["bt_port"] = 51820 // the port bound instead
	}
	if f.noPort {
		running["bt_port"] = 0
	}
	if upcoming["bt_port"] == 0 {
		upcoming["bt_port"] = f.running["bt_port"] // an automatic port asks for no restart
	}
	return map[string]any{
		"saved": f.saved, "defaults": f.defaults, "running": running, "locked": f.locked,
		"persisted": !f.noStore && f.badStore == "", "persistence_error": storeError, "restart_supported": !f.noRestart,
		"restart_required": encode(upcoming) != encode(f.running), "bt_port_error": portError,
	}
}

// server is Moviestracker with this seedpipe as its engine.
func (f *settingsSeedpipe) server(t *testing.T, set ...func(*Config)) *Server {
	t.Helper()
	media := "/hls/" + hlsTestID + "/1900000000/" + hlsTestSig + "/"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if f.streaming != nil && r.URL.Path == "/stream/"+hlsTestHash+"/0" {
			_, _ = w.Write([]byte("film"))
			_ = http.NewResponseController(w).Flush()
			f.streaming <- struct{}{}
			<-r.Context().Done()
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.refuse != "" {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"type":"urn:seedpipe:problem:` + f.refuse + `","status":403}`))
			return
		}
		refused := func(status int, kind, detail string) {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"type": "urn:seedpipe:problem:" + kind, "status": status, "detail": detail})
		}
		call := r.Method + " " + r.URL.Path
		switch {
		case f.down:
			w.WriteHeader(http.StatusBadGateway)
			return
		case f.tooOld && r.URL.Path == "/api/v1/settings":
			refused(http.StatusNotFound, "not-found", "")
			return
		case f.refusePut != "" && call == "PUT /api/v1/settings":
			refused(http.StatusUnprocessableEntity, "invalid-settings", f.refusePut)
			return
		case f.noStart != "" && call == "POST /api/v1/restart":
			refused(http.StatusNotImplemented, "restart-unsupported", f.noStart)
			return
		}
		switch call {
		case "GET /api/v1/status":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": "1.0.1", "hls": !f.noHLS, "uptime_ms": time.Since(f.started).Milliseconds(),
				"cache":   map[string]any{"configured_bytes": 67108864},
				"network": map[string]any{"bt_port_error": f.view()["bt_port_error"]},
			})
		case "GET /metrics":
			if f.metrics == "" {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(f.metrics))
		case "GET /api/v1/torrents":
			_, _ = w.Write([]byte(cmp.Or(f.torrents, `[]`)))
		case "GET /api/v1/adds":
			_, _ = w.Write([]byte(`[]`))
		case "GET /api/v1/torrents/" + hlsTestHash + "/files":
			_, _ = w.Write([]byte(`[{"index":0,"path":["Movie.mkv"],"bytes":1000000}]`))
		case "POST /api/v1/torrents/" + hlsTestHash + "/files/0/hls":
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"id":"` + hlsTestID + `","status":"/api/v1/hls/` + hlsTestID + `","stream":"` + media + `index.m3u8"}`))
		case "GET " + media + "segment00000.ts":
			_, _ = w.Write([]byte("segment"))
		case "GET /api/v1/settings":
			_ = json.NewEncoder(w).Encode(f.view())
		case "PUT /api/v1/settings":
			body := map[string]any{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.puts, f.saved = append(f.puts, body), body
			for _, live := range []string{"download_limit_kib", "upload_limit_kib", "no_upload", "update_check"} {
				f.running[live] = f.next()[live]
			}
			_ = json.NewEncoder(w).Encode(f.view())
			if f.onPut != nil {
				f.onPut()
			}
		case "POST /api/v1/restart":
			f.restarts++
			f.running, f.started = f.next(), time.Now()
			w.WriteHeader(http.StatusAccepted)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	server := newSeedpipeServer(t, &fakeTMDBDetails{}, ts.URL, set...)
	return server
}

func TestWithSeedpipeTheSettingsPagesShowSeedpipesSettings(t *testing.T) {
	f := newSettingsSeedpipe(map[string]any{"cache_mib": 512})
	server := f.server(t)

	for section, fields := range map[string][]string{
		"engine":    {"peers", "download_limit_kib", "upload_limit_kib", "no_upload"},
		"streaming": {"cache_mib", "cache_burst_mib", "stall_timeout_secs"},
		"network":   {"bt_port", "dht", "public_trackers", "upnp", "natpmp"},
	} {
		rec := get(t, server, "/settings/"+section, true)
		if rec.Code != http.StatusOK {
			t.Errorf("/settings/%s = %d, want 200", section, rec.Code)
			continue
		}
		page := rec.Body.String()
		for _, field := range fields {
			if !strings.Contains(page, `id="setting-`+section+"-"+field+`"`) {
				t.Errorf("/settings/%s does not offer %s", section, field)
			}
		}
		if !strings.Contains(page, `href="/settings/`+section+`"`) {
			t.Errorf("the settings menu does not offer %s", section)
		}
		if strings.Contains(page, "reconnect") || strings.Contains(page, "ConnectionsLimit") {
			t.Errorf("/settings/%s shows TorrentServer's settings", section)
		}
	}
	page := get(t, server, "/settings/streaming", true).Body.String()
	if !strings.Contains(page, "512") {
		t.Error("the saved cache size is not shown")
	}
	limits := get(t, server, "/settings/engine", true).Body.String()
	if strings.Count(limits, `min="0"`) != 2 { // both limits can be turned off
		t.Error("a limit cannot be set to 0")
	}
	const atOnce = "Upload and download settings apply at once."
	if !strings.Contains(limits, atOnce) || strings.Contains(page, atOnce) {
		t.Error("only the Torrent engine page has settings that apply at once")
	}
	// The browser would post an emptied number as 0, which turns some off.
	if fields := strings.Count(page, `type="number"`); fields != 3 || strings.Count(page, ` required min="`) != fields {
		t.Error("a number can be left empty")
	}
	for _, section := range []string{"storage", "sharing", "https", "gstreamer", "apps", "nope"} {
		if rec := get(t, server, "/settings/"+section, true); rec.Code != http.StatusNotFound {
			t.Errorf("/settings/%s = %d with seedpipe, want 404", section, rec.Code)
		}
	}
}

func TestSavingASeedpipeSettingRestartsSeedpipe(t *testing.T) {
	f := newSettingsSeedpipe(map[string]any{"upload_limit_kib": 1024})

	body := postSignals(t, f.server(t), "/api/settings/seedpipe/streaming", `{"streaming":{"cache_mib":256,"cache_burst_mib":256,"stall_timeout_secs":30}}`).Body.String()

	if !strings.Contains(body, "Saved. seedpipe restarted.") {
		t.Errorf("status: %s", body)
	}
	if f.restarts != 1 {
		t.Errorf("restarts = %d, want 1", f.restarts)
	}
	if len(f.puts) != 1 || f.puts[0]["cache_mib"] != float64(256) || f.puts[0]["upload_limit_kib"] != float64(1024) || f.puts[0]["stall_timeout_secs"] != nil {
		t.Errorf("sent %v: want the new cache, the limit saved before and no default", f.puts)
	}
}

func TestASpeedLimitAppliesWithoutRestartingSeedpipe(t *testing.T) {
	f := newSettingsSeedpipe(nil)
	body := postSignals(t, f.server(t), "/api/settings/seedpipe/engine", `{"engine":{"peers":80,"download_limit_kib":2048,"upload_limit_kib":0}}`).Body.String()
	if !strings.Contains(body, "Saved. seedpipe uses it now.") || f.restarts != 0 {
		t.Errorf("restarts = %d, status: %s", f.restarts, body)
	}
	if f.running["download_limit_kib"] != float64(2048) {
		t.Errorf("limit = %v", f.running["download_limit_kib"])
	}
}

func TestUploadingToOtherPeersCanBeTurnedOffWithoutRestartingSeedpipe(t *testing.T) {
	f := newSettingsSeedpipe(nil)
	server := f.server(t)
	if page := get(t, server, "/settings/engine", true).Body.String(); !strings.Contains(page, "Disable uploading") {
		t.Error("the page does not offer to turn uploading off")
	}
	body := postSignals(t, server, "/api/settings/seedpipe/engine", `{"engine":{"no_upload":true}}`).Body.String()
	if !strings.Contains(body, "Saved. seedpipe uses it now.") || f.restarts != 0 || f.running["no_upload"] != true {
		t.Errorf("restarts = %d, no_upload = %v, status: %s", f.restarts, f.running["no_upload"], body)
	}
}

func TestUnchangedSeedpipeSettingsAreNotSaved(t *testing.T) {
	f := newSettingsSeedpipe(nil)
	body := postSignals(t, f.server(t), "/api/settings/seedpipe/network", `{"network":{"bt_port":0,"dht":true,"upnp":true,"natpmp":true}}`).Body.String()
	if !strings.Contains(body, "Nothing changed.") || len(f.puts) != 0 || f.restarts != 0 {
		t.Errorf("puts %v, restarts %d, status: %s", f.puts, f.restarts, body)
	}
}

func TestSavingAppliesSeedpipeSettingsThatWaitForARestart(t *testing.T) {
	f := newSettingsSeedpipe(nil)
	f.saved["cache_mib"] = 512 // saved elsewhere, such as in seedpipe's console
	server := f.server(t)
	if page := get(t, server, "/settings/streaming", true).Body.String(); !strings.Contains(page, "wait for seedpipe to restart") {
		t.Error("the page does not say a restart is due")
	}
	body := postSignals(t, server, "/api/settings/seedpipe/streaming", `{"streaming":{"cache_mib":512}}`).Body.String()
	if !strings.Contains(body, "Saved. seedpipe restarted.") || f.restarts != 1 {
		t.Errorf("restarts = %d, status: %s", f.restarts, body)
	}
}

func TestSeedpipeSettingsOutOfRangeAreRefusedBeforeSaving(t *testing.T) {
	for name, tc := range map[string]struct{ section, values, want string }{
		"too many peers":       {"engine", `{"peers":501}`, "must be between 1 and 500"},
		"a limit below 16":     {"engine", `{"download_limit_kib":8}`, "must be 0 or between 16 and 4194304 KB/s"},
		"a burst below 16":     {"streaming", `{"cache_burst_mib":4}`, "must be 0 or between 16 and 4096 MB"},
		"no peers":             {"engine", `{"peers":0}`, "must be between 1 and 500"},
		"no cache":             {"streaming", `{"cache_mib":0}`, "must be between 16 and 4096 MB"},
		"not a number":         {"streaming", `{"cache_mib":"lots"}`, "must be a whole number"},
		"one bad, one good":    {"streaming", `{"stall_timeout_secs":60,"cache_mib":1}`, "must be between 16 and 4096 MB"},
		"a switch, not on/off": {"network", `{"dht":"maybe"}`, "must be on or off"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSettingsSeedpipe(nil)
			body := postSignals(t, f.server(t), "/api/settings/seedpipe/"+tc.section, `{"`+tc.section+`":`+tc.values+`}`).Body.String()
			if !strings.Contains(body, tc.want) {
				t.Errorf("status: %s", body)
			}
			if len(f.puts) != 0 || f.restarts != 0 {
				t.Errorf("saved %v, restarted %d times", f.puts, f.restarts)
			}
		})
	}
}

func TestZeroTurnsASeedpipeLimitOff(t *testing.T) {
	f := newSettingsSeedpipe(map[string]any{"download_limit_kib": 2048})
	postSignals(t, f.server(t), "/api/settings/seedpipe/engine", `{"engine":{"download_limit_kib":0}}`)
	if len(f.puts) != 1 || f.puts[0]["download_limit_kib"] != nil {
		t.Errorf("sent %v, want the limit gone", f.puts)
	}
}

func TestASeedpipeSettingALaunchOptionFixesIsReadOnly(t *testing.T) {
	f := newSettingsSeedpipe(nil)
	f.locked = []string{"dht"}
	server := f.server(t)

	if page := get(t, server, "/settings/network", true).Body.String(); !strings.Contains(page, "Fixed by an option seedpipe was started with") {
		t.Error("the page does not say why DHT cannot be changed")
	}
	postSignals(t, server, "/api/settings/seedpipe/network", `{"network":{"dht":false,"upnp":false}}`)
	if len(f.puts) != 1 {
		t.Fatalf("saved %d times, want once", len(f.puts))
	}
	if _, sent := f.puts[0]["dht"]; sent || f.puts[0]["upnp"] != false {
		t.Errorf("sent %v, want only UPnP", f.puts)
	}
}

func TestAnOlderSeedpipeShowsOnlyTheSettingsItHas(t *testing.T) {
	f := newSettingsSeedpipe(nil)
	delete(f.defaults, "cache_burst_mib") // seedpipe 0.7
	delete(f.defaults, "no_upload")       // seedpipe 1.5
	f.running = f.next()
	server := f.server(t)
	if engine := get(t, server, "/settings/engine", true).Body.String(); strings.Contains(engine, "no_upload") || !strings.Contains(engine, `id="setting-engine-peers"`) {
		t.Error("the page must offer the connections and not the uploading a seedpipe before 1.6 lacks")
	}
	page := get(t, server, "/settings/streaming", true).Body.String()
	if strings.Contains(page, "cache_burst_mib") || !strings.Contains(page, `id="setting-streaming-cache_mib"`) {
		t.Error("the page must offer the cache and not its growth")
	}
}

func TestASeedpipeThatCannotRestartItselfSaysSo(t *testing.T) {
	f := newSettingsSeedpipe(nil)
	f.noRestart = true
	body := postSignals(t, f.server(t), "/api/settings/seedpipe/streaming", `{"streaming":{"cache_mib":256}}`).Body.String()
	if !strings.Contains(body, "Saved. Restart seedpipe yourself to apply it.") || f.restarts != 0 {
		t.Errorf("restarts = %d, status: %s", f.restarts, body)
	}
}

func TestSeedpipeSettingsThatCannotBeShownExplainWhy(t *testing.T) {
	for name, tc := range map[string]struct {
		set  func(*settingsSeedpipe)
		want string
	}{
		"management refused": {func(f *settingsSeedpipe) { f.refuse = "local-control-only" }, "--lan-control"},
		"no state folder":    {func(f *settingsSeedpipe) { f.noStore = true }, "without a state folder"},
		"seedpipe is down":   {func(f *settingsSeedpipe) { f.down = true }, "seedpipe is not answering"},
		"no settings API":    {func(f *settingsSeedpipe) { f.tooOld = true }, "Update it to a newer version"},
		"a locked folder":    {func(f *settingsSeedpipe) { f.badStore = "Permission denied" }, "could not open its state folder"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSettingsSeedpipe(nil)
			tc.set(f)
			page := get(t, f.server(t), "/settings/engine", true).Body.String()
			if !strings.Contains(page, tc.want) || strings.Contains(page, `id="setting-engine-peers"`) {
				t.Errorf("the page must say %q instead of a form", tc.want)
			}
			// It may have stopped answering after the page was opened.
			body := postSignals(t, f.server(t), "/api/settings/seedpipe/engine", `{"engine":{"peers":100}}`).Body.String()
			if !strings.Contains(body, tc.want) || strings.Contains(body, "Nothing changed.") || strings.Contains(body, "Saved.") || len(f.puts) != 0 {
				t.Errorf("a save must say %q; sent %v: %s", tc.want, f.puts, body)
			}
		})
	}
}

func TestAPeerPortSeedpipeCouldNotOpenIsShown(t *testing.T) {
	f := newSettingsSeedpipe(map[string]any{"bt_port": 51413})
	f.portError = "address already in use"
	server := f.server(t)
	if page := get(t, server, "/settings/network", true).Body.String(); !strings.Contains(page, "could not open this peer port and uses 51820 instead: address already in use") {
		t.Error("the page does not name the port in use and why")
	}
	if page := get(t, server, "/settings/streaming", true).Body.String(); strings.Contains(page, "address already in use") {
		t.Error("the Streaming page shows the peer port's trouble")
	}
	f.noPort = true
	if page := get(t, server, "/settings/network", true).Body.String(); !strings.Contains(page, "could not open any peer port, so peers cannot connect to it: address already in use") {
		t.Error("the page does not say that no port is open")
	}
}

// seedpipe asks for no restart when the port becomes random, but keeps the
// old one until it gets one.
func TestARandomPeerPortIsUsedAtOnce(t *testing.T) {
	f := newSettingsSeedpipe(map[string]any{"bt_port": 51413})
	body := postSignals(t, f.server(t), "/api/settings/seedpipe/network", `{"network":{"bt_port":0}}`).Body.String()
	if !strings.Contains(body, "Saved. seedpipe restarted.") || f.restarts != 1 {
		t.Errorf("restarts = %d, status: %s", f.restarts, body)
	}

	f = newSettingsSeedpipe(map[string]any{"bt_port": 51413})
	f.noRestart = true
	body = postSignals(t, f.server(t), "/api/settings/seedpipe/network", `{"network":{"bt_port":0}}`).Body.String()
	if !strings.Contains(body, "Saved. Restart seedpipe yourself to apply it.") || f.restarts != 0 {
		t.Errorf("restarts = %d, status: %s", f.restarts, body)
	}
}

func TestSeedpipeSettingsWarnWhileSomethingIsPlaying(t *testing.T) {
	f := newSettingsSeedpipe(nil)
	f.streaming = make(chan struct{}, 1)
	server := f.server(t)
	const warning = "stream is playing and will stop if seedpipe restarts."
	if page := get(t, server, "/settings/streaming", true).Body.String(); strings.Contains(page, warning) {
		t.Error("the page warns while nothing plays")
	}

	ctx, leave := context.WithCancel(t.Context())
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/torrents/stream/stream?link="+hlsTestHash+"&index=1&play", nil)
	req.AddCookie(signedIn(t, server))
	left := make(chan struct{})
	go func() {
		defer close(left)
		server.ServeHTTP(httptest.NewRecorder(), req)
	}()
	defer func() { leave(); <-left }()
	select {
	case <-f.streaming:
	case <-left:
		t.Fatal("the stream ended before it began")
	case <-time.After(5 * time.Second):
		t.Fatal("seedpipe was never asked for the stream")
	}
	// The app counts the stream once seedpipe's answer reached it.
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if strings.Contains(get(t, server, "/settings/streaming", true).Body.String(), "1 "+warning) {
			return
		}
		if time.Now().After(end) {
			t.Fatal("the page does not warn about the stream playing")
		}
	}
}

func TestSeedpipeSettingsWarnBetweenTheSegmentsOfAConversion(t *testing.T) {
	f := newSettingsSeedpipe(nil)
	server := f.server(t)
	if rec := hlsCall(t, server, http.MethodPost, "/api/torrents/hls?hash="+hlsTestHash+"&index=1", `{"start_ms":0,"audio":5}`); rec.Code != http.StatusAccepted {
		t.Fatalf("start = %d %s", rec.Code, rec.Body)
	}
	if rec := hlsCall(t, server, http.MethodGet, "/api/torrents/stream/hls/"+hlsTestID+"/1900000000/"+hlsTestSig+"/segment00000.ts", ""); rec.Body.String() != "segment" {
		t.Fatalf("segment = %d %s", rec.Code, rec.Body)
	}
	const warning = "1 stream is playing and will stop if seedpipe restarts."
	if page := get(t, server, "/settings/streaming", true).Body.String(); !strings.Contains(page, warning) {
		t.Error("the page does not warn about the conversion playing")
	}
	body := postSignals(t, server, "/api/settings/seedpipe/streaming", `{"streaming":{"cache_mib":256}}`).Body.String()
	if !strings.Contains(body, "Saved. seedpipe restarted.") || strings.Contains(body, warning) {
		t.Errorf("after the restart that ended the stream: %s", body)
	}
}

func TestOnlyAnAdminSeesOrSavesSeedpipeSettings(t *testing.T) {
	f := newSettingsSeedpipe(nil)
	server := f.server(t)
	if rec := get(t, server, "/settings/engine", false); rec.Code == http.StatusOK {
		t.Error("a signed-out visitor sees the settings")
	}
	addTestAccount(t, server.store, "kid", "Kid", config.RoleViewer, testPassword)
	token, err := server.sessions.CreateSession(server.accounts.Lookup("kid"))
	if err != nil {
		t.Fatal(err)
	}
	viewer := &http.Cookie{Name: auth.SessionCookieName, Value: token, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode}
	as := func(cookie *http.Cookie, method, path string) int {
		req := httptest.NewRequest(method, path, strings.NewReader(`{"engine":{"peers":100}}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Datastar-Request", "true")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := as(viewer, http.MethodGet, "/settings/engine"); code != http.StatusForbidden {
		t.Errorf("a viewer opens the settings: %d, want 403", code)
	}
	if code := as(viewer, http.MethodPost, "/api/settings/seedpipe/engine"); code != http.StatusForbidden {
		t.Errorf("a viewer saves the settings: %d, want 403", code)
	}
	if code := as(nil, http.MethodPost, "/api/settings/seedpipe/engine"); code != http.StatusUnauthorized {
		t.Errorf("a signed-out visitor saves the settings: %d, want 401", code)
	}
	if len(f.puts) != 0 || f.restarts != 0 {
		t.Errorf("sent %v, restarted %d times", f.puts, f.restarts)
	}
}

func TestASeedpipeThatRefusesASaveOrARestartSaysWhy(t *testing.T) {
	const change = `{"streaming":{"cache_mib":256}}`
	f := newSettingsSeedpipe(nil)
	f.refusePut = "cache_mib is too large for this host"
	body := postSignals(t, f.server(t), "/api/settings/seedpipe/streaming", change).Body.String()
	if !strings.Contains(body, "seedpipe did not accept the settings") || !strings.Contains(body, f.refusePut) || strings.Contains(body, "Saved.") || f.restarts != 0 {
		t.Errorf("restarts = %d, status: %s", f.restarts, body)
	}

	f = newSettingsSeedpipe(nil)
	f.noStart = "this build cannot restart"
	body = postSignals(t, f.server(t), "/api/settings/seedpipe/streaming", change).Body.String()
	if !strings.Contains(body, "Saved, but seedpipe did not restart") || !strings.Contains(body, f.noStart) || strings.Contains(body, "seedpipe restarted.") {
		t.Errorf("status: %s", body)
	}
}

func TestLeavingThePageDoesNotStopBetweenSavingAndRestarting(t *testing.T) {
	f := newSettingsSeedpipe(nil)
	server := f.server(t)
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	f.onPut = leave
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/settings/seedpipe/streaming", strings.NewReader(`{"streaming":{"cache_mib":256}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Datastar-Request", "true")
	req.AddCookie(signedIn(t, server))
	server.ServeHTTP(httptest.NewRecorder(), req)
	if f.restarts != 1 {
		t.Errorf("restarts = %d, want 1", f.restarts)
	}
}
