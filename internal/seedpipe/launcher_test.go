package seedpipe_test

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
	"github.com/lieranderl/moviestracker-app/internal/torrents"
)

// fakeEnv makes the test binary a stand-in seedpipe: `serve --listen
// IP:PORT` answering /healthz, /api/v1/status and /api/v1/shutdown behind
// SEEDPIPE_TOKEN, and exiting on POST /crash. It writes its command line to
// args in its working directory. It reports the name of its folder as its
// version when that is one (else 0.2.0), and exits soon after it answers
// when a crash file sits beside it. Run as `--check`, it is the HLS worker,
// failing when a badworker file sits beside it, and taking as long as a
// slowworker file beside it says.
const fakeEnv = "SEEDPIPE_TEST_FAKE"

func TestMain(m *testing.M) {
	if os.Getenv(fakeEnv) == "1" {
		runFake()
		return
	}
	// A stand-in started without fakeEnv would run these tests again, and
	// each run would start more of them.
	if strings.HasPrefix(filepath.Base(os.Args[0]), "seedpipe") && !strings.Contains(filepath.Base(os.Args[0]), ".test") {
		os.Exit(97)
	}
	os.Exit(m.Run())
}

func runFake() {
	beside := func(name string) bool {
		_, err := os.Stat(filepath.Join(filepath.Dir(os.Args[0]), name)) // #nosec G703 -- a marker beside the stand-in itself
		return err == nil
	}
	if len(os.Args) > 1 && os.Args[1] == "--check" {
		if beside(badWorkerMark) {
			os.Exit(1)
		}
		// A worker slow to check says so in its working directory first.
		if slow, err := os.ReadFile(filepath.Join(filepath.Dir(os.Args[0]), slowWorkerMark)); err == nil { // #nosec G304 G703 -- a marker beside the stand-in itself
			if d, err := time.ParseDuration(strings.TrimSpace(string(slow))); err == nil {
				_ = os.WriteFile("checking", nil, 0o600)
				time.Sleep(d)
			}
		}
		return
	}
	version := "0.2.0"
	if v, ok := seedpipe.ParseVersion(filepath.Base(filepath.Dir(os.Args[0]))); ok {
		version = v.String()
	}
	_ = os.WriteFile("args", []byte(strings.Join(os.Args[1:], "\n")), 0o600) // #nosec G703 -- the stand-in's own working directory
	listen := ""
	for i, a := range os.Args {
		if strings.HasPrefix(a, "--web-hls") {
			switch os.Getenv("GST_TEST") {
			case "broken":
				os.Exit(2) // a seedpipe whose own check of the worker fails
			case "scanning":
				time.Sleep(time.Minute) // one whose own check of the worker outlasts any start
				os.Exit(2)
			}
		}
		if a == "--listen" && i+1 < len(os.Args) {
			listen = os.Args[i+1]
		}
	}
	token := os.Getenv("SEEDPIPE_TOKEN")
	if d, err := time.ParseDuration(os.Getenv("SEEDPIPE_TEST_DELAY")); err == nil {
		time.Sleep(d) // a seedpipe slow to start
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		os.Exit(2)
	}
	if beside(crashMark) {
		time.AfterFunc(150*time.Millisecond, func() { os.Exit(3) })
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
		_, _ = w.Write([]byte(`{"version":"` + version + `","cache":{"configured_bytes":67108864}}`)) // #nosec G705 -- a test stand-in; the version is its own folder name
	}))
	mux.HandleFunc("POST /api/v1/shutdown", authed(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		go func() { time.Sleep(20 * time.Millisecond); os.Exit(0) }()
	}))
	mux.HandleFunc("POST /crash", func(http.ResponseWriter, *http.Request) { os.Exit(3) })
	_ = http.Serve(ln, mux) // #nosec G114 -- a test stand-in
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port
}

func newLauncher(t *testing.T, dir string, port int, onReady func(url, token string)) *seedpipe.Launcher {
	t.Helper()
	l := seedpipe.NewLauncher(seedpipe.LaunchConfig{
		Binary: os.Args[0], Dir: dir, Port: port, Env: []string{fakeEnv + "=1"},
		ReadyTimeout: 10 * time.Second, MinBackoff: 20 * time.Millisecond, MaxBackoff: 200 * time.Millisecond,
		OnReady: onReady,
	})
	t.Cleanup(func() { _ = l.Stop() })
	return l
}

func statusCode(url, token string) int {
	req, _ := http.NewRequest(http.MethodGet, url+"/api/v1/status", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestSeedpipeRunsOnLoopbackBehindAGeneratedToken(t *testing.T) {
	dir := t.TempDir()
	port := freePort(t)
	var readyURL, readyToken string
	l := newLauncher(t, dir, port, func(url, token string) { readyURL, readyToken = url, token })
	if err := l.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	url, token := l.Endpoint()
	if url != "http://127.0.0.1:"+strconv.Itoa(port) || len(token) < 32 {
		t.Fatalf("endpoint %q, token of %d characters", url, len(token))
	}
	if readyURL != url || readyToken != token {
		t.Errorf("OnReady got %q", readyURL)
	}
	if code := statusCode(url, token); code != http.StatusOK {
		t.Errorf("status with the token = %d", code)
	}
	if code := statusCode(url, ""); code != http.StatusUnauthorized {
		t.Errorf("status without a token = %d, want 401", code)
	}
	st := l.Status()
	if st.State != seedpipe.Running || st.Version != "0.2.0" || st.Port != port || st.PID == 0 {
		t.Errorf("status = %+v", st)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args")) // #nosec G304 -- the test's temporary directory
	if strings.Contains(string(args), token) {
		t.Error("the token is on the command line, where any local user can read it")
	}
	for _, want := range []string{"serve", "--listen\n127.0.0.1:" + strconv.Itoa(port), "--state-dir", "--config"} {
		if !strings.Contains(string(args), want) {
			t.Errorf("args %q lack %q", args, want)
		}
	}
	info, err := os.Stat(filepath.Join(dir, "token"))
	// Windows has no Unix modes; the file sits in the user's own data folder.
	if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Errorf("token file: %v, %v", info, err)
	}
}

// Settings → Updates is the one switch for asking GitHub about releases, of
// seedpipe too: the seedpipe Moviestracker runs never asks by itself.
func TestTheManagedSeedpipeDoesNotAskGitHubForReleasesItself(t *testing.T) {
	dir := t.TempDir()
	l := newLauncher(t, dir, freePort(t), nil)
	if err := l.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args")) // #nosec G304 -- the test's temporary directory
	if !slices.Contains(strings.Split(string(args), "\n"), "--no-update-check") {
		t.Errorf("args %q lack --no-update-check", args)
	}
}

func TestSeedpipeKeepsItsTokenAcrossRestartsOfMoviestracker(t *testing.T) {
	dir := t.TempDir()
	first := newLauncher(t, dir, freePort(t), nil)
	if err := first.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, token := first.Endpoint()
	_ = first.Stop()
	second := newLauncher(t, dir, freePort(t), nil)
	if err := second.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, again := second.Endpoint(); again != token {
		t.Error("a new token after a restart: signed links and the web app's saved token would break")
	}
}

func TestStoppingSeedpipeEndsIt(t *testing.T) {
	l := newLauncher(t, t.TempDir(), freePort(t), nil)
	if err := l.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	url, token := l.Endpoint()
	if err := l.Stop(); err != nil {
		t.Fatal(err)
	}
	if code := statusCode(url, token); code != 0 {
		t.Errorf("seedpipe still answers %d after Stop", code)
	}
	if st := l.Status(); st.State != seedpipe.Stopped {
		t.Errorf("state %v", st.State)
	}
}

func TestOnlyOneStartRunsSeedpipeAndStopEndsIt(t *testing.T) {
	l := newLauncher(t, t.TempDir(), freePort(t), nil)
	errs := make(chan error, 2)
	for range 2 {
		go func() { errs <- l.Start(context.Background()) }()
	}
	var started int
	for range 2 {
		if err := <-errs; err == nil {
			started++
		}
	}
	if started != 1 {
		t.Fatalf("%d of two concurrent Starts ran seedpipe, want 1", started)
	}
	url, token := l.Endpoint()
	if err := l.Stop(); err != nil {
		t.Fatal(err)
	}
	if code := statusCode(url, token); code != 0 {
		t.Errorf("a seedpipe still answers %d after Stop", code)
	}
}

func TestStoppingASeedpipeStillStartingEndsIt(t *testing.T) {
	port := freePort(t)
	l := seedpipe.NewLauncher(seedpipe.LaunchConfig{
		Binary: os.Args[0], Dir: t.TempDir(), Port: port, Env: []string{fakeEnv + "=1", "SEEDPIPE_TEST_DELAY=400ms"},
		ReadyTimeout: 10 * time.Second, MinBackoff: 20 * time.Millisecond, MaxBackoff: 200 * time.Millisecond,
	})
	t.Cleanup(func() { _ = l.Stop() })
	errs := make(chan error, 1)
	go func() { errs <- l.Start(context.Background()) }()
	for l.Status().State != seedpipe.Starting {
		time.Sleep(time.Millisecond)
	}
	if err := l.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := <-errs; err == nil {
		t.Error("Start reported success after Stop")
	}
	time.Sleep(600 * time.Millisecond) // past the stand-in's delay
	if code := statusCode(fmt.Sprintf("http://127.0.0.1:%d", port), ""); code != 0 {
		t.Errorf("a seedpipe answers %d after Stop ended its start", code)
	}
	if st := l.Status(); st.State != seedpipe.Stopped {
		t.Errorf("state %v", st.State)
	}
}

func TestACrashedSeedpipeIsRestarted(t *testing.T) {
	ready := make(chan string, 4)
	l := newLauncher(t, t.TempDir(), freePort(t), func(url, _ string) { ready <- url })
	if err := l.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	url := <-ready
	resp, err := http.Post(url+"/crash", "", nil)
	if err == nil {
		_ = resp.Body.Close()
	}
	select {
	case <-ready:
	case <-time.After(10 * time.Second):
		t.Fatal("seedpipe was not restarted")
	}
	if st := l.Status(); st.Restarts != 1 || st.State != seedpipe.Running {
		t.Errorf("status = %+v", st)
	}
}

func TestASeedpipeLeftByAnEarlierRunIsReplaced(t *testing.T) {
	dir := t.TempDir()
	port := freePort(t)
	earlier := newLauncher(t, dir, freePort(t), nil)
	if err := earlier.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, token := earlier.Endpoint()
	_ = earlier.Stop()
	// Moviestracker died without stopping its seedpipe, which still holds the port.
	orphan := exec.Command(os.Args[0], "serve", "--listen", "127.0.0.1:"+strconv.Itoa(port)) // #nosec G204 G702 -- this test binary
	orphan.Dir = dir
	orphan.Env = append(os.Environ(), fakeEnv+"=1", "SEEDPIPE_TOKEN="+token)
	if err := orphan.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = orphan.Process.Kill(); _ = orphan.Wait() })
	for statusCode("http://127.0.0.1:"+strconv.Itoa(port), token) != http.StatusOK {
		time.Sleep(20 * time.Millisecond)
	}
	l := newLauncher(t, dir, port, nil)
	if err := l.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := l.Status(); st.Port != port || st.PID == orphan.Process.Pid {
		t.Errorf("status %+v: our own seedpipe is shut down and its port reused", st)
	}
}

func TestAPortTakenBySomethingElseIsLeftAlone(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() { _ = http.Serve(ln, http.NotFoundHandler()) }() // #nosec G114 -- a test stand-in
	taken := ln.Addr().(*net.TCPAddr).Port
	l := newLauncher(t, t.TempDir(), taken, nil)
	if err := l.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := l.Status(); st.Port == taken {
		t.Error("started on a port another program holds")
	}
}

func TestAMissingSeedpipeProgramIsReported(t *testing.T) {
	l := seedpipe.NewLauncher(seedpipe.LaunchConfig{Binary: filepath.Join(t.TempDir(), "seedpipe"), Dir: t.TempDir()})
	err := l.Start(context.Background())
	if err == nil || !strings.Contains(err.Error(), "seedpipe program not found") {
		t.Errorf("err = %v", err)
	}
	if st := l.Status(); st.State != seedpipe.Stopped || st.LastError == "" {
		t.Errorf("status = %+v", st)
	}
}

func TestTheSeedpipeProgramIsFoundWhereMoviestrackerKeepsIt(t *testing.T) {
	data := t.TempDir()
	name := "seedpipe"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	bin := filepath.Join(data, "seedpipe", "bin", name)
	if err := os.MkdirAll(filepath.Dir(bin), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o700); err != nil { // #nosec G306 -- a program
		t.Fatal(err)
	}
	none := func(string) string { return "" }
	if got := seedpipe.FindBinary(none, filepath.Join(t.TempDir(), "moviestracker"), data); got != bin {
		t.Errorf("found %q, want %q", got, bin)
	}
	custom := func(k string) string {
		if k == "MT_SEEDPIPE_BIN" {
			return filepath.Join(data, "typo")
		}
		return ""
	}
	if got := seedpipe.FindBinary(custom, "", data); got != "" {
		t.Errorf("a mistyped MT_SEEDPIPE_BIN found %q", got)
	}
}

// TestTheEngineSpeaksTheRealSeedpipeAPI runs the real seedpipe (set
// SEEDPIPE_BIN, e.g. /opt/homebrew/bin/seedpipe or after `make seedpipe`)
// through the launcher and checks the engine against it.
func TestTheEngineSpeaksTheRealSeedpipeAPI(t *testing.T) {
	binary := os.Getenv("SEEDPIPE_BIN")
	if binary == "" {
		t.Skip("set SEEDPIPE_BIN to the pinned seedpipe (make seedpipe) to run the contract test")
	}
	l := seedpipe.NewLauncher(seedpipe.LaunchConfig{Binary: binary, Dir: t.TempDir(), Port: freePort(t), ReadyTimeout: 30 * time.Second})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := l.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Stop() })
	eng := seedpipe.NewEngine(l.Endpoint())
	info, err := eng.Info(ctx)
	if err != nil || info.Version == "" {
		t.Fatalf("info = %+v, %v", info, err)
	}
	if size, err := eng.CacheSize(ctx); err != nil || size <= 0 {
		t.Errorf("cache = %d, %v", size, err)
	}
	if list, err := eng.List(ctx); err != nil || len(list) != 0 {
		t.Errorf("a fresh seedpipe lists %d torrents, %v", len(list), err)
	}
	const bunnyMagnet = "magnet:?xt=urn:btih:" + bunnyHash + "&dn=Big+Buck+Bunny"
	if err := eng.Add(ctx, torrents.Add{Link: bunnyMagnet, Title: "Big Buck Bunny", Category: "movie", TMDB: torrents.TitleRef{Kind: "movie", ID: 10378}}); err != nil {
		t.Fatalf("add: %v", err)
	}
	list, err := eng.List(ctx)
	if err != nil || len(list) != 1 || list[0].Hash != bunnyHash {
		t.Fatalf("after the add: %+v, %v", list, err)
	}
	if list[0].State != torrents.StateResolving && list[0].TMDB != (torrents.TitleRef{Kind: "movie", ID: 10378}) {
		t.Errorf("the added torrent lost its TMDB title: %+v", list[0])
	}
	url, _ := l.Endpoint()
	if code := statusCode(url, "wrong"); code != http.StatusUnauthorized {
		t.Errorf("a wrong token got %d, want 401", code)
	}
	pid := l.Status().PID
	set, err := eng.SaveSettings(ctx, map[string]any{"cache_mib": int64(128), "dht": false, "download_limit_kib": int64(2048)})
	if err != nil || !set.Persisted || !set.RestartSupported || !set.RestartRequired {
		t.Fatalf("save settings: %+v, %v", set, err)
	}
	// A magnet still looking for its files is not kept over a restart.
	before, err := eng.List(ctx)
	if err != nil || len(before) != 1 {
		t.Fatalf("before the restart: %+v, %v", before, err)
	}
	if err := eng.Restart(ctx); err != nil {
		t.Fatalf("restart: %v", err)
	}
	set, err = eng.Settings(ctx)
	if err != nil || set.RestartRequired || set.Values["cache_mib"] != int64(128) || set.Values["dht"] != false || set.Values["download_limit_kib"] != int64(2048) {
		t.Errorf("settings after the restart: %+v, %v", set, err)
	}
	if size, err := eng.CacheSize(ctx); err != nil || size != 128<<20 {
		t.Errorf("cache after the restart = %d, %v", size, err)
	}
	if list, err := eng.List(ctx); err != nil || (before[0].State != torrents.StateResolving && len(list) != 1) {
		t.Errorf("after the restart seedpipe lists %d torrents, %v", len(list), err)
	}
	if m, err := eng.Metrics(ctx); err != nil || m.Uptime <= 0 || m.CacheLimit != 128<<20 || m.PeerPort != set.PeerPort || m.PeerPort == 0 || m.DHTEnabled {
		t.Errorf("metrics after the restart: %+v, %v", m, err)
	} else if runtime.GOOS != "windows" && (m.Memory <= 0 || m.CPUTime <= 0) {
		t.Errorf("seedpipe's own memory and CPU time are missing: %+v", m)
	}
	if st := l.Status(); st.State != seedpipe.Running || st.PID != pid || st.Restarts != 0 {
		t.Errorf("the launcher took the restart for a crash: %+v", st)
	}
	if err := l.Stop(); err != nil {
		t.Fatal(err)
	}
	if code := statusCode(url, ""); code != 0 {
		t.Errorf("seedpipe still answers after Stop (%d)", code)
	}
}

// fakeWorker writes a stand-in seedpipe-hls-worker that records its
// arguments and one variable of its environment in log and exits with code.
func fakeWorker(t *testing.T, code string) (worker, log string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in worker is a shell script")
	}
	dir := t.TempDir()
	worker, log = filepath.Join(dir, "seedpipe-hls-worker"), filepath.Join(dir, "log")
	script := "#!/bin/sh\necho \"$@ $GST_TEST\" >> '" + log + "'\nexit " + code + "\n"
	if err := os.WriteFile(worker, []byte(script), 0o700); err != nil { // #nosec G306 -- a program
		t.Fatal(err)
	}
	return worker, log
}

func startWithWorker(t *testing.T, worker string) []string {
	t.Helper()
	dir := t.TempDir()
	l := seedpipe.NewLauncher(seedpipe.LaunchConfig{
		Binary: os.Args[0], Dir: dir, Port: freePort(t), Env: []string{fakeEnv + "=1", "GST_TEST=env"},
		HLSWorker:    worker,
		ReadyTimeout: 10 * time.Second, MinBackoff: 20 * time.Millisecond, MaxBackoff: 200 * time.Millisecond,
	})
	t.Cleanup(func() { _ = l.Stop() })
	if err := l.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args")) // #nosec G304 -- the test's temporary directory
	return strings.Split(string(args), "\n")
}

func TestSeedpipeConvertsToHLSWhenItsWorkerPassesItsCheck(t *testing.T) {
	worker, log := fakeWorker(t, "0")
	args := startWithWorker(t, worker)
	if !slices.Contains(args, "--web-hls="+worker) {
		t.Errorf("args %q lack --web-hls=%s", args, worker)
	}
	checked, _ := os.ReadFile(log) // #nosec G304 -- the test's temporary directory
	if strings.TrimSpace(string(checked)) != "--check env" {
		t.Errorf("the worker ran as %q, want its check with seedpipe's environment", checked)
	}
}

func TestSeedpipeRunsWithoutHLSWhenItsWorkerFailsItsCheck(t *testing.T) {
	worker, _ := fakeWorker(t, "1")
	for _, a := range startWithWorker(t, worker) {
		if strings.HasPrefix(a, "--web-hls") {
			t.Errorf("seedpipe was given %s: it refuses to start when the check fails", a)
		}
	}
}

func TestSeedpipeRunsWithoutHLSWithoutAWorker(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("matches the other launcher tests")
	}
	for _, a := range startWithWorker(t, "") {
		if strings.HasPrefix(a, "--web-hls") {
			t.Errorf("seedpipe was given %s without a worker", a)
		}
	}
}

// slowWorker is a worker whose check takes until release is called, then
// exits with code: a GStreamer scanning its plugins.
func slowWorker(t *testing.T, code string) (worker string, release func()) {
	t.Helper()
	worker, _ = fakeWorker(t, code)
	gate := filepath.Join(filepath.Dir(worker), "scanned")
	script := "#!/bin/sh\nwhile [ ! -e '" + gate + "' ]; do sleep 0.02; done\nexit " + code + "\n"
	if err := os.WriteFile(worker, []byte(script), 0o700); err != nil { // #nosec G306 -- a program
		t.Fatal(err)
	}
	return worker, func() {
		if err := os.WriteFile(gate, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// startWithSlowWorker starts a seedpipe that waits only a moment for its
// worker's check, and returns its launcher and the flags it last ran with.
func startWithSlowWorker(t *testing.T, worker string, env ...string) (*seedpipe.Launcher, func() string) {
	t.Helper()
	dir := t.TempDir()
	l := seedpipe.NewLauncher(seedpipe.LaunchConfig{
		Binary: os.Args[0], Dir: dir, Port: freePort(t), Env: append(env, fakeEnv+"=1"),
		HLSWorker: worker, WorkerWait: 50 * time.Millisecond,
		ReadyTimeout: 10 * time.Second, MinBackoff: 20 * time.Millisecond, MaxBackoff: 200 * time.Millisecond,
	})
	t.Cleanup(func() { _ = l.Stop() })
	if err := l.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	return l, func() string {
		args, _ := os.ReadFile(filepath.Join(dir, "args")) // #nosec G304 -- the test's temporary directory
		return string(args)
	}
}

// GStreamer's first scan of its plugins can take minutes: seedpipe answers
// without HLS meanwhile, and converts once the worker is ready.
func TestSeedpipeGetsHLSOnceASlowWorkerCheckPasses(t *testing.T) {
	worker, release := slowWorker(t, "0")
	l, args := startWithSlowWorker(t, worker)
	if strings.Contains(args(), "--web-hls") {
		t.Fatal("seedpipe was given a worker still being checked")
	}
	release()
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(args(), "--web-hls="+worker) || l.Status().State != seedpipe.Running; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the check passed, yet seedpipe is %+v with %q", l.Status(), args())
		}
	}
	if st := l.Status(); st.Restarts != 0 || st.LastError != "" {
		t.Errorf("turning HLS on counts as a crash: %+v", st)
	}
}

func TestSeedpipeRunsOnWhenASlowWorkerCheckFails(t *testing.T) {
	worker, release := slowWorker(t, "1")
	l, args := startWithSlowWorker(t, worker)
	pid := l.Status().PID
	release()
	time.Sleep(300 * time.Millisecond)
	if st := l.Status(); st.State != seedpipe.Running || st.PID != pid || strings.Contains(args(), "--web-hls") {
		t.Errorf("a failed check disturbed seedpipe: %+v (pid was %d)", st, pid)
	}
}

func TestSeedpipeRunsOnWithoutHLSWhenItRefusesTheWorker(t *testing.T) {
	worker, release := slowWorker(t, "0")
	l, args := startWithSlowWorker(t, worker, "GST_TEST=broken")
	pid := l.Status().PID
	release()
	for deadline := time.Now().Add(10 * time.Second); l.Status().State != seedpipe.Running || l.Status().PID == pid; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("seedpipe did not come back: %+v", l.Status())
		}
	}
	if strings.Contains(args(), "--web-hls") {
		t.Error("seedpipe came back with the worker it refused")
	}
	if got := l.Status().LastError; !strings.Contains(got, "did not start with its HLS worker") {
		t.Errorf("last error = %q, want it to name the HLS worker", got)
	}
}

func TestStoppingSeedpipeEndsASlowWorkerCheck(t *testing.T) {
	worker, _ := slowWorker(t, "0")
	l, _ := startWithSlowWorker(t, worker)
	began := time.Now()
	if err := l.Stop(); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("Stop took %s: it waited for the check", took)
	}
	if st := l.Status(); st.State != seedpipe.Stopped {
		t.Errorf("state = %s, want stopped", st.State)
	}
}

// loseGStreamer runs a seedpipe with HLS, then changes its GStreamer and
// crashes it: from then on seedpipe refuses its worker (gstreamer returns
// "broken") or does not answer with it ("scanning"), and the worker's next
// check does not end. gstreamer is asked at each start of either program, and
// a start may take ready. restore gives the GStreamer back and lets the check
// end; args are the flags seedpipe last ran with, "" while it has not run
// since the crash.
func loseGStreamer(t *testing.T, gstreamer func() string, ready time.Duration) (l *seedpipe.Launcher, worker string, args func() string, restore func()) {
	t.Helper()
	worker, release := slowWorker(t, "0")
	release()
	var broken atomic.Bool
	dir := t.TempDir()
	l = seedpipe.NewLauncher(seedpipe.LaunchConfig{
		Binary: os.Args[0], Dir: dir, Port: freePort(t), Env: []string{fakeEnv + "=1"},
		StartEnv: func() []string {
			if broken.Load() {
				return []string{"GST_TEST=" + gstreamer()}
			}
			return nil
		},
		HLSWorker:    worker,
		ReadyTimeout: ready, MinBackoff: 20 * time.Millisecond, MaxBackoff: 200 * time.Millisecond,
	})
	t.Cleanup(func() { _ = l.Stop() })
	if err := l.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	args = func() string {
		b, _ := os.ReadFile(filepath.Join(dir, "args")) // #nosec G304 -- the test's temporary directory
		return string(b)
	}
	if !strings.Contains(args(), "--web-hls="+worker) {
		t.Fatalf("seedpipe started without HLS: %q", args())
	}
	if err := os.Remove(filepath.Join(filepath.Dir(worker), "scanned")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "args")); err != nil {
		t.Fatal(err)
	}
	broken.Store(true)
	url, _ := l.Endpoint()
	if resp, err := http.Post(url+"/crash", "", nil); err == nil {
		_ = resp.Body.Close()
	}
	return l, worker, args, func() { broken.Store(false); release() }
}

// comesBack waits until seedpipe runs again after the crash of loseGStreamer.
func comesBack(t *testing.T, l *seedpipe.Launcher, args func() string) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); args() == "" || l.Status().State != seedpipe.Running; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("seedpipe did not come back: %+v with %q", l.Status(), args())
		}
	}
}

// GStreamer can break, go away or be replaced while Moviestracker runs:
// seedpipe then comes back without HLS, without waiting for the worker's
// check, and gets HLS back once the check passes.
func TestSeedpipeComesBackWithoutHLSWhenItsWorkerKeepsItFromStartingAfterACrash(t *testing.T) {
	for name, c := range map[string]struct {
		gstreamer string
		ready     time.Duration
	}{
		"seedpipe refuses the worker":      {"broken", 10 * time.Second},
		"seedpipe does not answer in time": {"scanning", 5 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			l, worker, args, restore := loseGStreamer(t, func() string { return c.gstreamer }, c.ready)
			comesBack(t, l, args)
			if strings.Contains(args(), "--web-hls") {
				t.Errorf("seedpipe came back with the worker that kept it from starting: %q", args())
			}
			restore()
			for deadline := time.Now().Add(30 * time.Second); !strings.Contains(args(), "--web-hls="+worker) || l.Status().State != seedpipe.Running; time.Sleep(10 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatalf("the worker passes its check again, yet seedpipe is %+v with %q", l.Status(), args())
				}
			}
		})
	}
}

func TestStoppingSeedpipeEndsTheWorkerCheckAfterACrash(t *testing.T) {
	l, _, args, _ := loseGStreamer(t, func() string { return "broken" }, 10*time.Second)
	comesBack(t, l, args)
	began := time.Now()
	if err := l.Stop(); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("Stop took %s: it waited for the check", took)
	}
	if st := l.Status(); st.State != seedpipe.Stopped {
		t.Errorf("state = %s, want stopped", st.State)
	}
}

// A stop is no failure of the worker: it does not have seedpipe started
// without it, nor the worker checked.
func TestStoppingSeedpipeWhileItComesBackAfterACrashStartsNothingMore(t *testing.T) {
	var starts atomic.Int32
	l, _, args, _ := loseGStreamer(t, func() string { starts.Add(1); return "scanning" }, time.Minute)
	for deadline := time.Now().Add(30 * time.Second); args() == ""; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("seedpipe was not started again: %+v", l.Status())
		}
	}
	before := starts.Load()
	if err := l.Stop(); err != nil {
		t.Fatal(err)
	}
	if more := starts.Load() - before; more != 0 {
		t.Errorf("the stop started %d more programs", more)
	}
	if st := l.Status(); st.State != seedpipe.Stopped || st.PID != 0 {
		t.Errorf("status = %+v, want stopped", st)
	}
}

func TestTheHLSWorkerIsFoundBesideSeedpipe(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "seedpipe")
	if got := seedpipe.FindWorker(binary); got != "" {
		t.Errorf("found %q where there is no worker", got)
	}
	name := "seedpipe-hls-worker"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	worker := filepath.Join(dir, name)
	if err := os.WriteFile(worker, []byte("#!/bin/sh\n"), 0o700); err != nil { // #nosec G306 -- a program
		t.Fatal(err)
	}
	if got := seedpipe.FindWorker(binary); got != worker {
		t.Errorf("found %q, want %q", got, worker)
	}
	if got := seedpipe.FindWorker(""); got != "" {
		t.Errorf("no seedpipe, yet a worker %q", got)
	}
}

func TestADownloadedGStreamerIsGivenToTheHLSWorker(t *testing.T) {
	if got := seedpipe.GStreamerEnv("", os.Getenv); got != nil {
		t.Errorf("no GStreamer folder, yet %q", got)
	}
	dir := t.TempDir()
	if got := seedpipe.GStreamerEnv(dir, os.Getenv); got != nil {
		t.Errorf("a folder without GStreamer gave %q", got)
	}
	lib := filepath.Join(dir, "lib")
	if err := os.MkdirAll(filepath.Join(lib, "gstreamer-1.0"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lib, "libgstreamer-1.0.0.dylib"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"DYLD_FALLBACK_LIBRARY_PATH=" + lib,
		"GST_PLUGIN_SYSTEM_PATH_1_0=" + filepath.Join(lib, "gstreamer-1.0"),
	}
	if got := seedpipe.GStreamerEnv(dir, os.Getenv); !slices.Equal(got, want) {
		t.Errorf("without a plugin scanner: %q, want %q", got, want)
	}
	scanner := filepath.Join(dir, "libexec", "gstreamer-1.0", "gst-plugin-scanner")
	if err := os.MkdirAll(filepath.Dir(scanner), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(scanner, nil, 0o700); err != nil { // #nosec G306 -- a program
		t.Fatal(err)
	}
	if got := seedpipe.GStreamerEnv(dir, os.Getenv); !slices.Equal(got, append(want, "GST_PLUGIN_SCANNER_1_0="+scanner)) {
		t.Errorf("with a plugin scanner: %q", got)
	}
}

func TestAGStreamerDownloadedOnWindowsIsTheOnlyOneTheHLSWorkerSees(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "gstreamer-1.0-0.dll"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	getenv := func(name string) string { return map[string]string{"PATH": "/usr/bin"}[name] }
	want := []string{
		"PATH=" + bin + string(filepath.ListSeparator) + "/usr/bin",
		"GST_PLUGIN_SYSTEM_PATH_1_0=" + filepath.Join(dir, "lib", "gstreamer-1.0"),
		"GST_PLUGIN_SCANNER_1_0=" + filepath.Join(dir, "libexec", "gstreamer-1.0", "gst-plugin-scanner.exe"),
		// Another GStreamer on the computer has its own plugins and list of them.
		"GST_PLUGIN_PATH_1_0=", "GST_PLUGIN_PATH=",
		"GST_REGISTRY_1_0=" + filepath.Join(dir, "registry.bin"),
	}
	if got := seedpipe.GStreamerEnv(dir, getenv); !slices.Equal(got, want) {
		t.Errorf("environment = %q, want %q", got, want)
	}
}

// A GStreamer that arrives while Moviestracker runs (downloaded for
// the user, say) is given to the worker the next time seedpipe starts.
func TestTheHLSWorkerSeesAGStreamerInstalledSinceMoviestrackerStarted(t *testing.T) {
	worker, log := fakeWorker(t, "0")
	gst := "none"
	l := seedpipe.NewLauncher(seedpipe.LaunchConfig{
		Binary: os.Args[0], Dir: t.TempDir(), Port: freePort(t), Env: []string{fakeEnv + "=1"},
		StartEnv:     func() []string { return []string{"GST_TEST=" + gst} },
		HLSWorker:    worker,
		ReadyTimeout: 10 * time.Second, MinBackoff: 20 * time.Millisecond, MaxBackoff: 200 * time.Millisecond,
	})
	t.Cleanup(func() { _ = l.Stop() })
	if err := l.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := l.Stop(); err != nil {
		t.Fatal(err)
	}
	gst = "downloaded"
	if err := l.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	checked, _ := os.ReadFile(log) // #nosec G304 -- the test's temporary directory
	if got := strings.Fields(string(checked)); !slices.Equal(got, []string{"--check", "none", "--check", "downloaded"}) {
		t.Errorf("the worker's checks saw %q, want the GStreamer of each start", got)
	}
}

// The official GStreamer MSVC installer names its folder in
// GSTREAMER_1_0_ROOT_MSVC_<CPU>; the worker finds its DLLs on PATH.
func TestTheHLSWorkerFindsTheGStreamerInstalledOnWindows(t *testing.T) {
	root := t.TempDir()
	vars := map[string]string{"PATH": "/usr/bin"}
	getenv := func(name string) string { return vars[name] }
	if env := seedpipe.SystemGStreamerEnv(getenv); env != nil {
		t.Errorf("without GStreamer installed, the environment is %q, want none", env)
	}
	for _, name := range []string{"GSTREAMER_1_0_ROOT_MSVC_X86_64", "GSTREAMER_1_0_ROOT_MSVC_ARM64"} {
		vars[name] = root + string(filepath.Separator)
	}
	if env := seedpipe.SystemGStreamerEnv(getenv); env != nil {
		t.Errorf("a GStreamer folder without its DLL gave %q, want none", env)
	}
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "gstreamer-1.0-0.dll"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	want := []string{"PATH=" + bin + string(filepath.ListSeparator) + "/usr/bin"}
	if env := seedpipe.SystemGStreamerEnv(getenv); !slices.Equal(env, want) {
		t.Errorf("environment = %q, want GStreamer's bin first on PATH: %q", env, want)
	}
	// Some guides set the variable to the bin folder itself.
	vars["GSTREAMER_1_0_ROOT_MSVC_X86_64"], vars["GSTREAMER_1_0_ROOT_MSVC_ARM64"] = bin, bin
	if env := seedpipe.SystemGStreamerEnv(getenv); !slices.Equal(env, want) {
		t.Errorf("with the variable naming bin, environment = %q, want %q", env, want)
	}
}

// A GStreamer just downloaded is slow to load once (macOS checks each new
// library): preparing the worker waits for that, past the start's check.
func TestPreparingTheHLSWorkerWaitsForItsFirstCheck(t *testing.T) {
	worker, log := fakeWorker(t, "0")
	l := seedpipe.NewLauncher(seedpipe.LaunchConfig{Binary: os.Args[0], Dir: t.TempDir(), HLSWorker: worker, Env: []string{"GST_TEST=env"}})
	if err := l.PrepareWorker(t.Context(), time.Minute); err != nil {
		t.Fatalf("preparing a worker whose check passes: %v", err)
	}
	if checked, _ := os.ReadFile(log); strings.TrimSpace(string(checked)) != "--check env" { // #nosec G304 -- the test's temporary directory
		t.Errorf("the worker ran as %q, want its check with seedpipe's environment", checked)
	}

	failing, _ := fakeWorker(t, "1")
	l = seedpipe.NewLauncher(seedpipe.LaunchConfig{Binary: os.Args[0], Dir: t.TempDir(), HLSWorker: failing})
	if err := l.PrepareWorker(t.Context(), time.Minute); err == nil {
		t.Error("preparing a worker whose check fails succeeded")
	}
	l = seedpipe.NewLauncher(seedpipe.LaunchConfig{Binary: os.Args[0], Dir: t.TempDir()})
	if err := l.PrepareWorker(t.Context(), time.Minute); err == nil {
		t.Error("preparing without a worker succeeded")
	}
}
