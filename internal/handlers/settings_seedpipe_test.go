package handlers

import (
	"cmp"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/config"
	playback "github.com/lieranderl/moviestracker-app/internal/streams"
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
	started   time.Time
}

func newSettingsSeedpipe(saved map[string]any) *settingsSeedpipe {
	f := &settingsSeedpipe{started: time.Now().Add(-2 * time.Hour), saved: map[string]any{}, defaults: map[string]any{
		"cache_mib": 64, "cache_burst_mib": 256, "peers": 80, "bt_port": 0, "dht": true, "upnp": true, "natpmp": true,
		"stall_timeout_secs": 30, "download_limit_kib": 0, "upload_limit_kib": 0, "update_check": true,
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
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.refuse != "" {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"type":"urn:seedpipe:problem:` + f.refuse + `","status":403}`))
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/status":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": "1.0.1", "hls": !f.noHLS, "uptime_ms": time.Since(f.started).Milliseconds(),
				"cache": map[string]any{"configured_bytes": 67108864},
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
		case "GET /api/v1/settings":
			_ = json.NewEncoder(w).Encode(f.view())
		case "PUT /api/v1/settings":
			body := map[string]any{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.puts, f.saved = append(f.puts, body), body
			for _, live := range []string{"download_limit_kib", "upload_limit_kib", "update_check"} {
				f.running[live] = f.next()[live]
			}
			_ = json.NewEncoder(w).Encode(f.view())
		case "POST /api/v1/restart":
			f.restarts++
			f.running, f.started = f.next(), time.Now()
			w.WriteHeader(http.StatusAccepted)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	server, _ := newSeedpipeServer(t, &fakeTMDBDetails{}, ts.URL, set...)
	return server
}

func TestWithSeedpipeTheSettingsPagesShowSeedpipesSettings(t *testing.T) {
	f := newSettingsSeedpipe(map[string]any{"cache_mib": 512})
	server := f.server(t)

	for section, fields := range map[string][]string{
		"engine":    {"peers", "download_limit_kib", "upload_limit_kib"},
		"streaming": {"cache_mib", "cache_burst_mib", "stall_timeout_secs"},
		"network":   {"bt_port", "dht", "upnp", "natpmp"},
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
			t.Errorf("/settings/%s shows TorrServer's settings", section)
		}
	}
	page := get(t, server, "/settings/streaming", true).Body.String()
	if !strings.Contains(page, "512") {
		t.Error("the saved cache size is not shown")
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
	f.running = f.next()
	page := get(t, f.server(t), "/settings/streaming", true).Body.String()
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
		"a locked folder":    {func(f *settingsSeedpipe) { f.badStore = "Permission denied" }, "could not open its state folder"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSettingsSeedpipe(nil)
			tc.set(f)
			page := get(t, f.server(t), "/settings/engine", true).Body.String()
			if !strings.Contains(page, tc.want) || strings.Contains(page, `id="setting-engine-peers"`) {
				t.Errorf("the page must say %q instead of a form", tc.want)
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
	server := newSettingsSeedpipe(nil).server(t)
	server.playing.Add(1)
	if page := get(t, server, "/settings/streaming", true).Body.String(); !strings.Contains(page, "1 stream is playing and will stop if seedpipe restarts.") {
		t.Error("the page does not warn about the stream playing")
	}
}

func TestSeedpipeSettingsWarnBetweenTheSegmentsOfAConversion(t *testing.T) {
	f := newSettingsSeedpipe(nil)
	server := f.server(t)
	server.plays.Observe(playback.Request{Client: "192.0.2.1", Hash: hlsTestHash, File: 1, Kind: playback.HLS, Segment: 3})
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
	req := httptest.NewRequest(http.MethodPost, "/api/settings/seedpipe/engine", strings.NewReader(`{"engine":{"peers":100}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Datastar-Request", "true")
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || len(f.puts) != 0 {
		t.Errorf("code = %d, sent %v", rec.Code, f.puts)
	}
}

func TestSeedpipesSettingsAreOnlySavedWhileItIsTheEngine(t *testing.T) {
	f := newSettingsSeedpipe(nil)
	server := f.server(t)
	server.useEngine(config.EngineTorrServer)
	rec := postSignals(t, server, "/api/settings/seedpipe/engine", `{"engine":{"peers":100}}`)
	if rec.Code != http.StatusNotFound || len(f.puts) != 0 {
		t.Errorf("code = %d, sent %v", rec.Code, f.puts)
	}
}
