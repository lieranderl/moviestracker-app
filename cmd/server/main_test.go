package main

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/config"
	"github.com/lieranderl/moviestracker-app/internal/gstinstall"
	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
)

func TestEnvBool(t *testing.T) {
	t.Run("missing value uses secure default", func(t *testing.T) {
		if !envBool("DATASTAR_TEST_MISSING_BOOL", true) {
			t.Fatal("missing value did not use true default")
		}
	})

	t.Run("explicit false", func(t *testing.T) {
		t.Setenv("DATASTAR_TEST_BOOL", "false")
		if envBool("DATASTAR_TEST_BOOL", true) {
			t.Fatal("explicit false parsed as true")
		}
	})

	t.Run("invalid value uses secure default", func(t *testing.T) {
		t.Setenv("DATASTAR_TEST_BOOL", "definitely-not-a-bool")
		if !envBool("DATASTAR_TEST_BOOL", true) {
			t.Fatal("invalid value did not fail closed to true")
		}
	})
}

func TestEnvList(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  []string
	}{
		{name: "empty"},
		{name: "whitespace", value: "   "},
		{name: "two values", value: "10.0.0.0/8, 192.0.2.0/24", want: []string{"10.0.0.0/8", "192.0.2.0/24"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("DATASTAR_TEST_LIST", tt.value)
			if got := envList("DATASTAR_TEST_LIST"); !slices.Equal(got, tt.want) {
				t.Fatalf("envList() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestTheServerNoticesWhenTheAppThatStartedItIsGone(t *testing.T) {
	select {
	case <-parentGone(os.Getppid(), 10*time.Millisecond):
		t.Fatal("parent reported gone while it is alive")
	case <-time.After(100 * time.Millisecond):
	}
	select {
	case <-parentGone(os.Getppid()+1_000_000, 10*time.Millisecond):
	case <-time.After(time.Second):
		t.Fatal("a launcher that is no longer the parent was not noticed")
	}
}

// The Windows tray app holds the server's standard input open: when the app
// quits, or is killed, the input closes and the server stops.
func TestTheServerNoticesWhenTheAppClosesItsInput(t *testing.T) {
	r, w := io.Pipe()
	closed := inputClosed(r)
	if _, err := w.Write([]byte("anything\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-closed:
		t.Fatal("reported closed while the app holds the input open")
	case <-time.After(100 * time.Millisecond):
	}
	_ = w.Close()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("the closed input was not noticed")
	}
}

// The container's health check runs `moviestracker --health`: the image has
// no curl.
func TestTheHealthCheckAsksTheRunningServer(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer up.Close()
	_, port, _ := net.SplitHostPort(up.Listener.Addr().String())
	for _, listen := range []string{":" + port, "0.0.0.0:" + port, "127.0.0.1:" + port} {
		if err := checkHealth(listen); err != nil {
			t.Errorf("checkHealth(%q) with the server up: %v", listen, err)
		}
	}

	up.Close()
	if err := checkHealth(":" + port); err == nil {
		t.Error("checkHealth reports healthy with nothing listening")
	}
	sick := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "starting", http.StatusServiceUnavailable)
	}))
	defer sick.Close()
	_, port, _ = net.SplitHostPort(sick.Listener.Addr().String())
	if err := checkHealth(":" + port); err == nil {
		t.Error("checkHealth reports healthy for a failing /healthz")
	}
}

// Links for TVs replace "localhost" with this machine's network address. In a
// container that is the container's own address, so the image turns the
// guess off and MT_LAN_ADDRESS can name the host's address instead.
func TestTheAddressForOtherDevicesCanBeSetOrTurnedOff(t *testing.T) {
	if lanAddressFrom("") != nil {
		t.Error("an empty MT_LAN_ADDRESS should keep the automatic address")
	}
	if got := lanAddressFrom("off")(); got != "" {
		t.Errorf("MT_LAN_ADDRESS=off gives %q, want no address", got)
	}
	if got := lanAddressFrom(" 192.168.1.20 ")(); got != "192.168.1.20" {
		t.Errorf("MT_LAN_ADDRESS=192.168.1.20 gives %q", got)
	}
}

// A NAS folder mounted at /data that the container's user cannot write to
// is the usual first-run mistake: the error names the user and the fix.
func TestADataDirectoryItCannotWriteIsExplained(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs Unix permissions and a user they apply to")
	}
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) // #nosec G302 -- lets the test clean up
	err := checkWritable(dir)
	if err == nil {
		t.Fatal("checkWritable accepts a read-only directory")
	}
	for _, want := range []string{dir, "uid " + strconv.Itoa(os.Getuid()), "chown"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error %q does not mention %q", err, want)
		}
	}
	if err := checkWritable(t.TempDir()); err != nil {
		t.Errorf("checkWritable refuses a writable directory: %v", err)
	}
}

func TestTheSetupCodeIsEightUnambiguousCharactersFromEntropy(t *testing.T) {
	seen := map[string]bool{}
	for range 20 {
		code, err := newSetupCode(rand.Reader)
		if err != nil {
			t.Fatalf("newSetupCode(): %v", err)
		}
		if !regexp.MustCompile(`^[23456789ABCDEFGHJKMNPQRSTUVWXYZ]{4}-[23456789ABCDEFGHJKMNPQRSTUVWXYZ]{4}$`).MatchString(code) {
			t.Fatalf("setup code %q is not XXXX-XXXX without 0/O, 1/I/L", code)
		}
		seen[code] = true
	}
	if len(seen) < 20 {
		t.Errorf("20 setup codes had only %d distinct values", len(seen))
	}
	if _, err := newSetupCode(strings.NewReader("short")); err == nil {
		t.Error("a failing entropy source still gave a setup code")
	}
}

func TestADownloadedGStreamerRestartsTheSeedpipeMoviestrackerRuns(t *testing.T) {
	managed, ready := true, false
	var used []string
	e := gstEngine{
		managed: func() bool { return managed },
		start:   func(context.Context, string) error { used = append(used, "seedpipe"); return nil },
		ready:   func(context.Context) bool { return ready },
	}
	if err := e.use(t.Context(), "/gst"); err != nil || !slices.Equal(used, []string{"seedpipe"}) {
		t.Errorf("the download restarted %v (%v), want seedpipe", used, err)
	}
	if e.running(t.Context()) {
		t.Error("seedpipe's HLS worker has not passed its check, but the download is ready")
	}
	ready = true
	if !e.running(t.Context()) {
		t.Error("seedpipe converts with GStreamer, but the download waits on")
	}
	managed, used = false, nil
	if err := e.use(t.Context(), "/gst"); !errors.Is(err, gstinstall.ErrNoEngine) || len(used) != 0 {
		t.Errorf("with the admin's own seedpipe, use = %v and restarted %v, want nothing to do", err, used)
	}
}

// A seedpipe update is rolled back when the torrents are gone after it. A
// restart forgets magnets that failed or whose info has not come, so they
// are no torrents to lose.
func TestASeedpipeUpdateCountsOnlyTorrentsARestartKeeps(t *testing.T) {
	sp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/torrents":
			_, _ = w.Write([]byte(`[{"info_hash":"aa","file_count":1,"asleep":true}]`))
		case "/api/v1/torrents/aa/files":
			_, _ = w.Write([]byte(`[{"index":0,"path":["film.mkv"],"bytes":5}]`))
		case "/api/v1/adds":
			_, _ = w.Write([]byte(`[{"info_hash":"bb","state":"resolving"},{"info_hash":"cc","state":"failed"}]`))
		}
	}))
	t.Cleanup(sp.Close)
	if n, err := torrentsKept(t.Context(), seedpipe.NewEngine(sp.URL, "")); err != nil || n != 1 {
		t.Errorf("counted %d torrents (%v), want 1", n, err)
	}
}

func TestAnExternalSeedpipeChosenDuringTheRestartIsLeftInUse(t *testing.T) {
	managed := true
	var used []string
	e := gstEngine{
		managed: func() bool { return managed },
		start: func(context.Context, string) error {
			used = append(used, "seedpipe")
			managed = false // meanwhile, in Sources
			return errors.New("seedpipe was stopped")
		},
		stop: func() { used = append(used, "seedpipe stopped") },
	}
	if err := e.use(t.Context(), "/gst"); !errors.Is(err, gstinstall.ErrNoEngine) || !slices.Equal(used, []string{"seedpipe", "seedpipe stopped"}) {
		t.Errorf("use = %v after %v, want the restart undone and nothing left to do", err, used)
	}
}

// openStore is a settings file holding st.
func openStore(t *testing.T, change func(*config.State)) *config.Store {
	t.Helper()
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(st *config.State) error { change(st); return nil }); err != nil {
		t.Fatal(err)
	}
	return store
}

// An admin saves an external seedpipe while GStreamer loads for the first
// time, which can take minutes.
func TestAnExternalSeedpipeChosenMeanwhileStaysInUse(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in programs are shell scripts")
	}
	dir := t.TempDir()
	program := func(name, script string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil { // #nosec G306 -- a program
			t.Fatal(err)
		}
		return path
	}
	store := openStore(t, func(st *config.State) { st.Seedpipe.Mode = config.EngineManaged })
	eng := seedpipe.NewEngine("", "")
	l := seedpipe.NewLauncher(seedpipe.LaunchConfig{
		Binary: program("seedpipe", "touch '"+dir+"/started'; exit 1"), Dir: dir,
		HLSWorker:  program("worker", "touch '"+dir+"/checking'; while [ ! -e '"+dir+"/go' ]; do sleep 0.05; done"),
		MinBackoff: time.Millisecond, MaxBackoff: time.Millisecond,
	})
	t.Cleanup(func() { _ = l.Stop() })
	e := newGSTEngine(config.Env{}, store, eng, l)

	done := make(chan error, 1)
	go func() { done <- e.use(t.Context(), dir) }()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "checking")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the worker was never checked")
		}
	}
	const external = "http://192.0.2.7:8092"
	if err := store.Update(func(st *config.State) error {
		st.Seedpipe.Mode, st.Seedpipe.URL = config.EngineExternal, external
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := eng.SetEndpoint(external, ""); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, gstinstall.ErrNoEngine) {
		t.Errorf("use = %v, want nothing left to do", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
		t.Error("the managed seedpipe started although an external one was chosen")
	}
	if url, _ := eng.Endpoint(); url != external {
		t.Errorf("%s is in use, want the external seedpipe", url)
	}
}

// A seedpipe version still pending at start was being switched to when
// Moviestracker stopped, so it is not trusted again.
func TestASeedpipeVersionInterruptedMidSwitchIsNotRunAgain(t *testing.T) {
	t.Setenv("MT_SEEDPIPE_BIN", "")
	dataDir := t.TempDir()
	if err := seedpipe.SetPending(dataDir, "1.9.0"); err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(t.TempDir(), "moviestracker")
	if p := seedpipeProgram(os.Getenv, executable, dataDir); p.Binary != "" {
		t.Errorf("chose %q with no seedpipe installed", p.Binary)
	}
	if bad, err := seedpipe.BadVersions(dataDir); err != nil || bad["1.9.0"] != "interrupted" {
		t.Errorf("the interrupted version is marked %q (%v), want %q", bad["1.9.0"], err, "interrupted")
	}
	if got := seedpipe.Pending(dataDir); got != "" {
		t.Errorf("version %q is still pending", got)
	}
}

// Moviestracker stopped during the switch, after the new version may have
// changed the state: the previous version runs on the state of before.
func TestTheStateOfBeforeAnInterruptedSwitchIsPutBack(t *testing.T) {
	t.Setenv("MT_SEEDPIPE_BIN", "")
	dataDir := t.TempDir()
	if err := seedpipe.SetPending(dataDir, "1.9.0"); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(dataDir, "seedpipe")
	for name, content := range map[string]string{"state": "new", "state.previous": "old"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name, "torrents.db"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	seedpipeProgram(os.Getenv, filepath.Join(t.TempDir(), "moviestracker"), dataDir)
	if db, err := os.ReadFile(filepath.Join(dir, "state", "torrents.db")); err != nil || string(db) != "old" { // #nosec G304 -- the test's temporary directory
		t.Errorf("state = %q, %v, want the state of before the switch", db, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "state.previous")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the copy of the state is still there: %v", err)
	}
}

// When the state of before an interrupted switch cannot be put back, no
// seedpipe runs: the previous version must not run on the new version's
// state, or on none.
func TestNoSeedpipeRunsWhileTheStateOfBeforeCannotBePutBack(t *testing.T) {
	t.Setenv("MT_SEEDPIPE_BIN", "")
	dataDir, app := t.TempDir(), t.TempDir()
	for _, name := range []string{"seedpipe", "seedpipe-hls-worker"} {
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		if err := os.WriteFile(filepath.Join(app, name), []byte("#!/bin/sh\n"), 0o700); err != nil { // #nosec G306 -- a program
			t.Fatal(err)
		}
	}
	if err := seedpipe.SetPending(dataDir, "1.9.0"); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(dataDir, "seedpipe")
	if err := os.MkdirAll(filepath.Join(dir, "state"), 0o700); err != nil {
		t.Fatal(err)
	}
	// A copy that cannot be put back: a file, not a folder.
	if err := os.WriteFile(filepath.Join(dir, "state.previous"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if p := seedpipeProgram(os.Getenv, filepath.Join(app, "moviestracker"), dataDir); p.Binary != "" {
		t.Errorf("chose %q although the state of before was not put back", p.Binary)
	}
	if got := seedpipe.Pending(dataDir); got != "1.9.0" {
		t.Errorf("pending = %q, want 1.9.0 kept for the next start", got)
	}
}
