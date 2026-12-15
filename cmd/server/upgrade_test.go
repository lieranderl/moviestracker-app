package main

import (
	"bytes"
	"context"
	"crypto/sha1" // #nosec G505 -- BitTorrent v1 names torrents by SHA-1
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.etcd.io/bbolt"

	"github.com/lieranderl/moviestracker-app/internal/config"
	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
	mtstore "github.com/lieranderl/moviestracker-app/internal/store"
	"github.com/lieranderl/moviestracker-app/internal/tsimport"
)

// fakeSeedpipeEnv makes this test program a stand-in seedpipe; the launcher
// drops SEEDPIPE_* from its environment, so the name avoids that prefix.
const fakeSeedpipeEnv = "MT_TEST_FAKE_SEEDPIPE"

// standInEnv makes this test program wait, standing in for a program run
// with the arguments it was given.
const standInEnv = "MT_TEST_STAND_IN"

func TestMain(m *testing.M) {
	if os.Getenv(fakeSeedpipeEnv) == "1" {
		runFakeSeedpipe()
		return
	}
	if os.Getenv(standInEnv) == "1" {
		time.Sleep(time.Minute)
		return
	}
	os.Exit(m.Run())
}

// runFakeSeedpipe answers what the launcher asks of a seedpipe.
func runFakeSeedpipe() {
	listen := ""
	for i, a := range os.Args {
		if a == "--listen" && i+1 < len(os.Args) {
			listen = os.Args[i+1]
		}
	}
	token := os.Getenv("SEEDPIPE_TOKEN")
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		os.Exit(2)
	}
	mux := http.NewServeMux()
	authed := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+token {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			h(w, r)
		}
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.HandleFunc("GET /api/v1/status", authed(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"version":"0.7.0","cache":{"configured_bytes":67108864}}`))
	}))
	// Torrents it is given, as seedpipe takes them: added, then read back.
	mux.HandleFunc("POST /api/v1/torrents", authed(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))
	mux.HandleFunc("GET /api/v1/torrents/{hash}/files", authed(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"index":0,"path":["film.mkv"],"bytes":5}]`))
	}))
	mux.HandleFunc("GET /api/v1/torrents/{hash}/status", authed(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	mux.HandleFunc("GET /api/v1/torrents/{hash}", authed(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"info_hash": r.PathValue("hash"), "name": "Old film", "file_count": 1})
	}))
	mux.HandleFunc("POST /api/v1/shutdown", authed(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		go func() { time.Sleep(20 * time.Millisecond); os.Exit(0) }()
	}))
	_ = http.Serve(ln, mux) // #nosec G114 -- a test stand-in
}

// oldTorrent puts one torrent into the database of the TorrServer that a
// TorrServer-era Moviestracker ran in dir, as TorrServer MatriX kept it, and
// returns its info hash.
func oldTorrent(t *testing.T, dir string) string {
	t.Helper()
	const name = "Old film.mkv"
	info := fmt.Appendf(nil, "d6:lengthi5e4:name%d:%s12:piece lengthi65536e6:pieces20:aaaaaaaaaaaaaaaaaaaae", len(name), name)
	sum := sha1.Sum(info) // #nosec G401 -- BitTorrent v1 names torrents by SHA-1
	hash := hex.EncodeToString(sum[:])
	raw, err := json.Marshal(map[string]any{"InfoBytes": info, "InfoHash": hash, "DisplayName": name, "title": name, "category": "movie", "timestamp": 1767225600})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "engine"), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := bbolt.Open(filepath.Join(dir, "engine", "config.db"), 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.Update(func(tx *bbolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists([]byte("Torrents"))
		if err != nil {
			return err
		}
		return b.Put([]byte(hash), raw)
	}); err != nil {
		t.Fatal(err)
	}
	return hash
}

// torrServerEraDir is a data directory as a TorrServer-era Moviestracker
// left it: engine is the saved engine ("" for a file from before the
// choice), mode how TorrServer ran.
func torrServerEraDir(t *testing.T, engine, mode string) string {
	t.Helper()
	dir := t.TempDir()
	engineKey := ""
	if engine != "" {
		engineKey = fmt.Sprintf(`"engine": %q,`, engine)
	}
	raw := fmt.Sprintf(`{
  "users": [{"username": "admin", "name": "Admin", "role": "admin", "passwordHash": "$2a$10$abcdefghijklmnopqrstuv", "createdAt": "2026-01-02T03:04:05Z"}],
  %s
  "torrserver": {"mode": %q, "url": "http://127.0.0.1:8090", "startup": {"reachable": false}},
  "linkSecret": "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
}`, engineKey, mode)
	if err := os.WriteFile(filepath.Join(dir, "moviestracker.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestAnUpgradeFromTorrServerRunsSeedpipeAndBringsTheOldTorrentsOver(t *testing.T) {
	t.Setenv("MT_SEEDPIPE_BIN", os.Args[0])
	t.Setenv(fakeSeedpipeEnv, "1")
	for _, tc := range []struct{ name, engine, mode string }{
		{"TorrServer chosen", "torrserver", "managed"},
		{"no engine saved yet", "", "managed"},
		{"the admin's own TorrServer", "torrserver", "external"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := torrServerEraDir(t, tc.engine, tc.mode)
			store, err := config.Open(dir)
			if err != nil {
				t.Fatalf("Open(): %v", err)
			}
			if sp := store.State().Seedpipe; sp.Mode != "" && sp.Mode != config.EngineManaged {
				t.Fatalf("seedpipe mode %q, want the one Moviestracker runs", sp.Mode)
			}
			hash := oldTorrent(t, dir)
			record := filepath.Join(dir, "torrserver-import.json")
			oldTorrents := tsimport.New(filepath.Join(dir, "engine", "config.db"), record, tsimport.WithRetries(5, 20*time.Millisecond), tsimport.WithSpacing(time.Millisecond))
			ctx, stop := context.WithCancel(t.Context())
			ended := make(chan struct{})
			go func() { defer close(ended); oldTorrents.Run(ctx, func(string, mtstore.Locate) error { return nil }) }()
			t.Cleanup(func() { stop(); <-ended })
			env := config.EnvFrom(os.Getenv)
			l := newSeedpipe(dir, seedpipe.NewEngine("", ""), oldTorrents)
			if l == nil {
				t.Fatal("no seedpipe program found")
			}
			t.Cleanup(func() { _ = l.Stop() })
			if !startSeedpipe(env, store.State().Seedpipe, l) {
				t.Fatal("seedpipe did not start for an install from the TorrServer days")
			}
			for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				raw, _ := os.ReadFile(record) // #nosec G304 -- the test's own file
				if strings.Contains(string(raw), hash) {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("the old torrent %s never came over; the record says %q", hash, raw)
				}
			}
		})
	}
}

// logged collects what a logger writes, one record a line.
func logged() (*slog.Logger, *bytes.Buffer) {
	var b bytes.Buffer
	return slog.New(slog.NewTextHandler(&b, nil)), &b
}

func env(vars map[string]string) func(string) string {
	return func(name string) string { return vars[name] }
}

func TestTheAdminsOwnTorrServerIsLeftWithOneWarningThatItsTorrentsStayed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		legacy config.Legacy
		vars   map[string]string
		want   int
	}{
		{"saved in Sources", config.Legacy{TorrServer: true, ExternalTorrServer: true}, nil, 1},
		{"set by TORRSERVER_URL", config.Legacy{}, map[string]string{"TORRSERVER_URL": "http://nas:8090"}, 1},
		{"both", config.Legacy{TorrServer: true, ExternalTorrServer: true}, map[string]string{"TORRSERVER_URL": "http://nas:8090"}, 1},
		{"the one Moviestracker ran", config.Legacy{TorrServer: true}, nil, 0},
		{"a fresh install", config.Legacy{}, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log, out := logged()
			sayTorrServerIsGone(log, tc.legacy, env(tc.vars))
			if got := strings.Count(out.String(), "torrents were not brought over"); got != tc.want {
				t.Errorf("%d warnings that the torrents stayed, want %d:\n%s", got, tc.want, out)
			}
			if tc.want > 0 && !strings.Contains(out.String(), "level=WARN") {
				t.Errorf("not a warning:\n%s", out)
			}
		})
	}
}

func TestTorrServersEnvironmentVariablesAreIgnoredWithAWarningNamingThem(t *testing.T) {
	vars := map[string]string{
		"MT_ENGINE": "torrserver", "TORRSERVER_USER": "me", "TORRSERVER_PASSWORD": "secret",
		"MT_TORRSERVER_BIN": "/opt/torrserver", "MT_TORRSERVER_LISTEN": "127.0.0.1:8090", "MT_TORRSERVER_TLS_LISTEN": "127.0.0.1:8091",
		"SEEDPIPE_URL": "", "TMDB_API_KEY": "key",
	}
	want := []string{"MT_ENGINE", "TORRSERVER_USER", "TORRSERVER_PASSWORD", "MT_TORRSERVER_BIN", "MT_TORRSERVER_LISTEN", "MT_TORRSERVER_TLS_LISTEN"}
	if got := ignoredVariables(env(vars)); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("ignored %q, want %q", got, want)
	}
	log, out := logged()
	sayTorrServerIsGone(log, config.Legacy{}, env(vars))
	if got := strings.Count(out.String(), "level=WARN"); got != 1 {
		t.Errorf("%d warnings, want one:\n%s", got, out)
	}
	for _, name := range want {
		if !strings.Contains(out.String(), name) {
			t.Errorf("the warning does not name %s:\n%s", name, out)
		}
	}
	if strings.Contains(out.String(), "secret") || strings.Contains(out.String(), "TMDB_API_KEY") {
		t.Errorf("the warning shows a value or a variable still in use:\n%s", out)
	}

	log, out = logged()
	sayTorrServerIsGone(log, config.Legacy{}, env(map[string]string{"TMDB_API_KEY": "key"}))
	if out.Len() != 0 {
		t.Errorf("without TorrServer variables it warned:\n%s", out)
	}
}

// leftoverTorrServer is a TorrServer an earlier Moviestracker ran and left
// running: password is its login, or "" when it asks for none.
type leftoverTorrServer struct {
	*httptest.Server
	shutdowns atomic.Int32
}

func newLeftoverTorrServer(t *testing.T, password string) *leftoverTorrServer {
	t.Helper()
	ts := &leftoverTorrServer{}
	var down atomic.Bool
	ts.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, _ := r.BasicAuth()
		if down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if password != "" && (user != leftoverUser || pass != password) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/settings":
			_, _ = w.Write([]byte(`{"CacheSize":67108864}`))
		case "/shutdown":
			ts.shutdowns.Add(1)
			down.Store(true)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	return ts
}

// engineDir is the data directory's engine folder as TorrServer left it.
func engineDir(t *testing.T, password string, database bool) string {
	t.Helper()
	dir := t.TempDir()
	accounts, _ := json.Marshal(map[string]string{leftoverUser: password})
	if err := os.WriteFile(filepath.Join(dir, "accs.db"), accounts, 0o600); err != nil {
		t.Fatal(err)
	}
	if database {
		if err := os.WriteFile(filepath.Join(dir, "config.db"), []byte("bolt"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestATorrServerAnEarlierRunLeftRunningIsShutDownBeforeTheImport(t *testing.T) {
	password := strings.Repeat("p", 40)
	for _, tc := range []struct {
		name         string
		serverLogin  string // "" asks for no login
		database     bool
		listening    bool
		wantStopped  bool
		wantShutdown int32
	}{
		{"its own TorrServer", password, true, true, true, 1},
		{"a TorrServer that asks for no login", "", true, true, false, 0},
		{"a TorrServer with another login", strings.Repeat("q", 40), true, true, false, 0},
		{"nothing listening", password, true, false, false, 0},
		{"no TorrServer database to import", password, false, true, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts := newLeftoverTorrServer(t, tc.serverLogin)
			base := ts.URL
			if !tc.listening {
				ts.Close()
			}
			stopped := stopLeftoverTorrServer(t.Context(), engineDir(t, password, tc.database), base, 2*time.Second)
			if stopped != tc.wantStopped {
				t.Errorf("stopped = %t, want %t", stopped, tc.wantStopped)
			}
			if got := ts.shutdowns.Load(); got != tc.wantShutdown {
				t.Errorf("%d shutdowns, want %d", got, tc.wantShutdown)
			}
		})
	}
}

func TestAShortTorrServerPasswordIsNotTakenForMoviestrackersOwn(t *testing.T) {
	ts := newLeftoverTorrServer(t, "short")
	if stopLeftoverTorrServer(t.Context(), engineDir(t, "short", true), ts.URL, time.Second) || ts.shutdowns.Load() != 0 {
		t.Error("a TorrServer with a short password, not one Moviestracker made, was shut down")
	}
}

// standIn runs a program that waits with args, as if it were the program
// they were for, until the test ends.
func standIn(t *testing.T, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], append([]string{"-test.run=^$", "--"}, args...)...) // #nosec G204 G702 -- this test program
	cmd.Env = append(os.Environ(), standInEnv+"=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
}

// An earlier run's TorrServer may have found its usual port taken and used
// another: it is looked for where it really listens, and only the one that
// kept this data folder's torrents.
func TestALeftoverTorrServerIsLookedForOnThePortItUsed(t *testing.T) {
	engine := filepath.Join(t.TempDir(), "engine")
	other := filepath.Join(t.TempDir(), "engine")
	standIn(t, "--ip", "127.0.0.1", "--port", "23517", "--path", engine, "--httpauth")
	standIn(t, "--ip", "127.0.0.1", "--port", "23518", "--path", other, "--httpauth")
	var got []string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if got = leftoverTorrServerURLs(engine); len(got) > 1 {
			break
		}
	}
	want := []string{"http://127.0.0.1:18090", "http://127.0.0.1:23517"}
	if !slices.Equal(got, want) {
		t.Errorf("looked at %q, want %q", got, want)
	}
}
