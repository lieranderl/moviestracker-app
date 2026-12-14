package seedpipe_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
)

// settingsFake is a seedpipe whose engine settings behave as 1.0.1's do: a
// PUT replaces every saved value, limits apply at once and the rest at a
// restart.
type settingsFake struct {
	mu       sync.Mutex
	saved    map[string]any
	defaults map[string]any
	running  map[string]any
	locked   []string
	puts     []map[string]any
	restarts int
	after    time.Duration // how long a restart takes; the old engine answers until then
	stuck    bool          // a restart never happens
	refuse   bool          // it refuses to restart
	slowGet  time.Duration // how long it takes to answer with its settings
	always   bool          // it asks for a restart even after one
	started  time.Time     // of the engine running now
}

func newSettingsFake() *settingsFake {
	defaults := map[string]any{
		"cache_mib": 64, "cache_burst_mib": 256, "peers": 80, "bt_port": 0, "dht": true, "upnp": true, "natpmp": true,
		"stall_timeout_secs": 30, "download_limit_kib": 0, "upload_limit_kib": 0, "update_check": true,
	}
	return &settingsFake{saved: map[string]any{}, defaults: defaults, running: maps.Clone(defaults), started: time.Now().Add(-time.Hour)}
}

// next is what the next start runs with.
func (f *settingsFake) next() map[string]any {
	out := maps.Clone(f.defaults)
	for key, value := range f.saved {
		if value != nil && !slices.Contains(f.locked, key) {
			out[key] = value
		}
	}
	return out
}

func (f *settingsFake) view() map[string]any {
	saved := map[string]any{}
	for key := range f.defaults {
		saved[key] = f.saved[key] // null when not saved
	}
	asJSON := func(v any) string { raw, _ := json.Marshal(v); return string(raw) }
	running := maps.Clone(f.running)
	if running["bt_port"] == 0 {
		running["bt_port"] = 51820 // the port bound, never 0
	}
	upcoming := f.next()
	if upcoming["bt_port"] == 0 {
		upcoming["bt_port"] = running["bt_port"] // an automatic port asks for no restart
	}
	return map[string]any{
		"saved": saved, "defaults": f.defaults, "running": running, "locked": f.locked,
		"persisted": true, "persistence_error": nil, "restart_supported": true,
		"restart_required": f.always || asJSON(upcoming) != asJSON(running), "bt_port_error": nil,
	}
}

func (f *settingsFake) engine(t *testing.T) *seedpipe.Engine {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.refuse && r.URL.Path == "/api/v1/restart" {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusNotImplemented)
			_, _ = w.Write([]byte(`{"type":"urn:seedpipe:problem:restart-unsupported","detail":"this build cannot restart"}`))
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/status":
			_, _ = w.Write([]byte(`{"version":"1.0.1","uptime_ms":` + jsonOf(time.Since(f.started).Milliseconds()) + `,"cache":{"configured_bytes":` + jsonOf(f.running["cache_mib"]) + `000000}}`))
		case "GET /api/v1/settings":
			_ = json.NewEncoder(w).Encode(f.view())
			if f.slowGet > 0 { // another save may ask meanwhile
				f.mu.Unlock()
				time.Sleep(f.slowGet)
				f.mu.Lock()
			}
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
			if !f.stuck {
				time.AfterFunc(f.after, func() {
					f.mu.Lock()
					defer f.mu.Unlock()
					f.running, f.started = f.next(), time.Now()
				})
			}
			w.WriteHeader(http.StatusAccepted)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	return seedpipe.NewEngine(ts.URL, token)
}

func jsonOf(v any) string { raw, _ := json.Marshal(v); return string(raw) }

func TestEngineSettingsAreWhatTheNextStartUses(t *testing.T) {
	f := newSettingsFake()
	f.saved = map[string]any{"cache_mib": 512, "dht": false}
	f.defaults["dht"], f.locked = true, []string{"dht"}

	got, err := f.engine(t).Settings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for field, want := range map[string]any{
		"cache_mib": int64(512), // saved
		"peers":     int64(80),  // seedpipe's default
		"bt_port":   int64(0),   // automatic, not the port bound now
		"dht":       true,       // fixed by a launch option: the saved value is ignored
	} {
		if got.Values[field] != want {
			t.Errorf("%s = %v, want %v", field, got.Values[field], want)
		}
	}
	if !got.Locked("dht") || got.Locked("peers") {
		t.Error("only dht is fixed by a launch option")
	}
	if !got.Persisted || !got.RestartSupported || !got.RestartRequired {
		t.Errorf("flags = %+v", got)
	}
}

func TestSavingAnEngineSettingKeepsTheOthers(t *testing.T) {
	f := newSettingsFake()
	f.saved = map[string]any{"download_limit_kib": 2048, "update_check": false}

	got, err := f.engine(t).SaveSettings(t.Context(), map[string]any{"cache_mib": int64(256)})
	if err != nil {
		t.Fatal(err)
	}
	if got.Values["cache_mib"] != int64(256) || got.Values["download_limit_kib"] != int64(2048) || got.Values["update_check"] != false {
		t.Errorf("after saving: %v", got.Values)
	}
	want := map[string]any{"cache_mib": float64(256), "download_limit_kib": float64(2048), "update_check": false}
	if sent := withoutNulls(f.puts[0]); !reflect.DeepEqual(sent, want) {
		t.Errorf("sent %v, want %v: defaults must not be saved as fixed values", sent, want)
	}
}

func TestAnEngineSettingPutBackToItsDefaultIsNoLongerSaved(t *testing.T) {
	f := newSettingsFake()
	f.saved = map[string]any{"cache_mib": 512, "dht": false}

	if _, err := f.engine(t).SaveSettings(t.Context(), map[string]any{"cache_mib": int64(64), "dht": true}); err != nil {
		t.Fatal(err)
	}
	if sent := withoutNulls(f.puts[0]); len(sent) != 0 {
		t.Errorf("sent %v, want nothing saved", sent)
	}
}

func TestAnEngineSettingSeedpipeDoesNotHaveIsNotSent(t *testing.T) {
	f := newSettingsFake()
	delete(f.defaults, "cache_burst_mib") // seedpipe 0.7

	if _, err := f.engine(t).SaveSettings(t.Context(), map[string]any{"cache_burst_mib": int64(512)}); err == nil {
		t.Error("saving a setting this seedpipe does not have succeeded")
	}
	if len(f.puts) != 0 {
		t.Errorf("sent %v", f.puts)
	}
}

func TestARestartIsOverOnceSeedpipeRunsWithTheSavedSettings(t *testing.T) {
	f := newSettingsFake()
	f.after = 250 * time.Millisecond
	e := f.engine(t)
	if size, err := e.CacheSize(t.Context()); err != nil || size != 64000000 {
		t.Fatalf("cache before = %d, %v", size, err)
	}
	if _, err := e.SaveSettings(t.Context(), map[string]any{"cache_mib": int64(256)}); err != nil {
		t.Fatal(err)
	}
	if err := e.Restart(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := e.Settings(t.Context())
	if err != nil || got.RestartRequired {
		t.Errorf("after the restart: required = %v, %v", got.RestartRequired, err)
	}
	if size, err := e.CacheSize(t.Context()); err != nil || size != 256000000 {
		t.Errorf("cache after = %d, %v: the old size is remembered", size, err)
	}
}

// A random peer port asks for no restart, and a seedpipe that sends its
// peers through a proxy always asks for one: neither says it is over.
func TestARestartIsOverOnceANewEngineRuns(t *testing.T) {
	f := newSettingsFake()
	f.after = 250 * time.Millisecond
	f.saved, f.running["bt_port"] = map[string]any{"bt_port": 51413}, 51413
	e := f.engine(t)
	if set, err := e.SaveSettings(t.Context(), map[string]any{"bt_port": int64(0)}); err != nil || set.RestartRequired {
		t.Fatalf("after saving: %+v, %v", set, err)
	}
	if err := e.Restart(t.Context()); err != nil {
		t.Fatal(err)
	}
	if set, err := e.Settings(t.Context()); err != nil || set.PeerPort != 51820 {
		t.Errorf("the port after the restart = %d, %v: the old engine still runs", set.PeerPort, err)
	}

	f.always = true
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := e.Restart(ctx); err != nil {
		t.Errorf("a restart that happened is an error: %v", err)
	}
}

func TestARestartThatDoesNotHappenIsAnError(t *testing.T) {
	f := newSettingsFake()
	f.stuck = true
	e := f.engine(t)
	if _, err := e.SaveSettings(t.Context(), map[string]any{"cache_mib": int64(256)}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 400*time.Millisecond)
	defer cancel()
	if err := e.Restart(ctx); err == nil {
		t.Error("a restart that never happened succeeded")
	}
}

func withoutNulls(m map[string]any) map[string]any {
	out := maps.Clone(m)
	maps.DeleteFunc(out, func(_ string, v any) bool { return v == nil })
	return out
}

func TestARefusedRestartSaysWhyAtOnce(t *testing.T) {
	f := newSettingsFake()
	f.refuse = true
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err := f.engine(t).Restart(ctx)
	if err == nil || !strings.Contains(err.Error(), "this build cannot restart") || ctx.Err() != nil {
		t.Errorf("err = %v", err)
	}
}

// seedpipe replaces every saved value at once, so two saves must not read
// the same old ones.
func TestTwoSavesAtOnceKeepBothChanges(t *testing.T) {
	f := newSettingsFake()
	f.slowGet = 50 * time.Millisecond
	e := f.engine(t)
	var wg sync.WaitGroup
	for field, value := range map[string]int64{"cache_mib": 256, "peers": 120} {
		wg.Go(func() {
			if _, err := e.SaveSettings(t.Context(), map[string]any{field: value}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if saved := withoutNulls(f.saved); saved["cache_mib"] != float64(256) || saved["peers"] != float64(120) {
		t.Errorf("saved %v, want both changes", saved)
	}
}
