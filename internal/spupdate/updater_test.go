package spupdate_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/childproc"
	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
	"github.com/lieranderl/moviestracker-app/internal/spupdate"
)

// fakeEnv makes this test binary stand in for seedpipe and its HLS worker.
const fakeEnv = "SPUPDATE_TEST_FAKE"

func TestMain(m *testing.M) {
	if os.Getenv(fakeEnv) == "1" {
		runFake()
		return
	}
	// A stand-in without fakeEnv must not run these tests again.
	if name := filepath.Base(os.Args[0]); strings.HasPrefix(name, "seedpipe") {
		os.Exit(97)
	}
	os.Exit(m.Run())
}

// runFake answers as the version its folder is named after. A patch version
// of 99 exits soon after it answers.
func runFake() {
	if len(os.Args) > 1 && os.Args[1] == "--check" {
		return
	}
	version := filepath.Base(filepath.Dir(os.Args[0]))
	listen := ""
	for i, a := range os.Args {
		if a == "--listen" && i+1 < len(os.Args) {
			listen = os.Args[i+1]
		}
	}
	ln, err := net.Listen("tcp", listen) // #nosec G102 -- the launcher's loopback address
	if err != nil {
		os.Exit(2)
	}
	if strings.HasSuffix(version, ".99") {
		time.AfterFunc(100*time.Millisecond, func() { os.Exit(3) })
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/status", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"version":%q}`, version) // #nosec G705 -- JSON from a stand-in, read by no browser
	})
	mux.HandleFunc("POST /api/v1/shutdown", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		go func() { time.Sleep(20 * time.Millisecond); os.Exit(0) }()
	})
	_ = http.Serve(ln, mux) // #nosec G114 -- a test stand-in
}

// github stands in for GitHub with the releases given.
type github struct {
	*httptest.Server
	mu       sync.Mutex
	files    map[string][]byte // path -> content
	signedIn map[string]string // path -> the Authorization it was last asked with
	releases []map[string]any
	asked    atomic.Int32
	fail     atomic.Int32 // how many downloads of an archive fail first
}

func newGitHub(t *testing.T) *github {
	t.Helper()
	g := &github{files: map[string][]byte{}, signedIn: map[string]string{}}
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.signedIn[r.URL.Path] = r.Header.Get("Authorization")
		g.mu.Unlock()
		if r.URL.Path == "/repos/lieranderl/seedpipe/releases" {
			g.asked.Add(1)
			g.mu.Lock()
			defer g.mu.Unlock()
			_ = json.NewEncoder(w).Encode(g.releases)
			return
		}
		if !strings.HasSuffix(r.URL.Path, "SHA256SUMS") && g.fail.Add(-1) >= 0 {
			http.Error(w, "try later", http.StatusBadGateway)
			return
		}
		g.mu.Lock()
		data, ok := g.files[r.URL.Path]
		g.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data) // #nosec G705 -- a test server
	}))
	t.Cleanup(g.Close)
	return g
}

// archive packs the stand-in as a seedpipe release does, with a file that
// must not be installed.
func archive(t *testing.T, version, asset string) []byte {
	t.Helper()
	self, err := os.ReadFile(os.Args[0]) // #nosec G703 -- this test program
	if err != nil {
		t.Fatal(err)
	}
	top := strings.TrimSuffix(strings.TrimSuffix(asset, ".tar.gz"), ".zip")
	entries := map[string][]byte{
		top + "/" + exe("seedpipe"):            self,
		top + "/" + exe("seedpipe-hls-worker"): self,
		top + "/LICENSE":                       []byte("license " + version),
		top + "/../../../escaped":              []byte("no"),
		top + "/README.md":                     []byte("not needed"),
	}
	var buf bytes.Buffer
	if strings.HasSuffix(asset, ".zip") {
		z := zip.NewWriter(&buf)
		for name, data := range entries {
			w, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
			if err != nil {
				t.Fatal(err)
			}
			_, _ = w.Write(data)
		}
		_ = z.Close()
		return buf.Bytes()
	}
	gz, _ := gzip.NewWriterLevel(&buf, gzip.NoCompression)
	w := tar.NewWriter(gz)
	for name, data := range entries {
		if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(data)
	}
	_ = w.Close()
	_ = gz.Close()
	return buf.Bytes()
}

func exe(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// release publishes version. change may alter what is published.
func (g *github) release(t *testing.T, version string, change ...func(r map[string]any, files map[string][]byte)) {
	t.Helper()
	asset, ok := seedpipe.AssetName(version, runtime.GOOS, runtime.GOARCH)
	if !ok {
		t.Skip("seedpipe has no build for this platform")
	}
	data := archive(t, version, asset)
	sum := sha256.Sum256(data)
	files := map[string][]byte{asset: data, "SHA256SUMS": []byte(hex.EncodeToString(sum[:]) + "  " + asset + "\n")}
	r := map[string]any{"tag_name": "v" + version, "assets": []map[string]any{
		{"name": asset, "size": len(data)}, {"name": "SHA256SUMS", "size": 80},
	}}
	for _, c := range change {
		c(r, files)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.releases = append(g.releases, r)
	for name, data := range files {
		g.files["/lieranderl/seedpipe/releases/download/v"+version+"/"+name] = data
	}
}

// next is a version Moviestracker takes as an update: patch after the
// minor version following the bundled one's.
func next(t *testing.T, minor, patch int) string {
	t.Helper()
	v, ok := seedpipe.ParseVersion(seedpipe.Bundled().Version)
	if !ok {
		t.Fatal("the lock names no version")
	}
	return seedpipe.Version{Major: v.Major, Minor: v.Minor + minor, Patch: patch}.String()
}

type fixture struct {
	*spupdate.Updater
	launcher *seedpipe.Launcher
	dir      string
	managed  bool
	enabled  bool
	library  func(context.Context) (int, error)
	answers  string // the version seedpipe says it is, "" for the bundled one
	options  []spupdate.Option
}

// setup is an updater for a running seedpipe of the bundled version, or for
// none when bare.
func setup(t *testing.T, g *github, bare bool, change ...func(*fixture)) *fixture {
	t.Helper()
	port, err := childproc.AnyPort()
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{dir: t.TempDir(), managed: true, enabled: true}
	for _, c := range change {
		c(f)
	}
	cfg := seedpipe.LaunchConfig{
		Dir: filepath.Join(f.dir, "seedpipe"), Port: port, Env: []string{fakeEnv + "=1"},
		MinBackoff: 10 * time.Millisecond, MaxBackoff: 50 * time.Millisecond,
	}
	if !bare {
		cfg.Version = seedpipe.Bundled().Version
		at := filepath.Join(t.TempDir(), cmp.Or(f.answers, cfg.Version))
		if err := os.MkdirAll(at, 0o700); err != nil {
			t.Fatal(err)
		}
		cfg.Binary, cfg.HLSWorker = filepath.Join(at, exe("seedpipe")), filepath.Join(at, exe("seedpipe-hls-worker"))
		self, err := os.ReadFile(os.Args[0]) // #nosec G703 -- this test program
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{cfg.Binary, cfg.HLSWorker} {
			if err := os.WriteFile(p, self, 0o700); err != nil { // #nosec G306 G703 -- a program, in the test's folder
				t.Fatal(err)
			}
		}
	}
	f.launcher = seedpipe.NewLauncher(cfg)
	if !bare {
		if err := f.launcher.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	f.Updater = spupdate.New(spupdate.Config{
		DataDir: f.dir, Launcher: f.launcher, Library: f.library,
		Managed: func() bool { return f.managed }, Enabled: func() bool { return f.enabled },
	}, append([]spupdate.Option{spupdate.WithGitHub(g.URL, g.URL), spupdate.WithTrial(400 * time.Millisecond), spupdate.WithRetry(time.Millisecond, 5*time.Second)}, f.options...)...)
	t.Cleanup(func() {
		f.Cancel()
		_ = f.launcher.Stop()
		f.Close()
	})
	return f
}

// ends starts an update and waits for its outcome.
func (f *fixture) ends(t *testing.T) spupdate.Status {
	t.Helper()
	if !f.Start() {
		t.Fatal("the update did not start")
	}
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if st := f.Status(); !st.Running() {
			return st
		}
	}
	t.Fatalf("the update did not end: %+v", f.Status())
	return spupdate.Status{}
}

// runs checks that seedpipe runs as version.
func (f *fixture) runs(t *testing.T, version string) {
	t.Helper()
	if st := f.launcher.Status(); st.State != seedpipe.Running || st.Version != version {
		t.Errorf("seedpipe is %s as %q (%s), want it running as %s", st.State, st.Version, st.LastError, version)
	}
}

// chosen is the version the next start of Moviestracker would run.
func (f *fixture) chosen() string {
	return seedpipe.Choose(func(string) string { return "" }, filepath.Join(f.dir, "moviestracker"), f.dir).Version
}

func TestANewerReleaseIsFoundAndInstalled(t *testing.T) {
	g := newGitHub(t)
	v := next(t, 1, 0)
	g.release(t, v)
	f := setup(t, g, false)
	f.RefreshIfDue(t.Context())
	if st := f.Status(); st.Newest != v || !strings.HasSuffix(st.Notes, "/releases/tag/v"+v) || st.Installed != seedpipe.Bundled().Version {
		t.Fatalf("status = %+v, want %s offered", st, v)
	}
	if st := f.ends(t); st.Phase != spupdate.Done || st.Newest != "" || st.Installed != v {
		t.Fatalf("status = %+v, want %s installed", st, v)
	}
	f.runs(t, v)
	if got := f.chosen(); got != v {
		t.Errorf("the next start runs %q, want %s", got, v)
	}
	bin := filepath.Join(f.dir, "seedpipe", "bin")
	if _, err := os.Stat(filepath.Join(bin, v, "LICENSE")); err != nil {
		t.Errorf("the license is not kept with the program: %v", err)
	}
	for _, p := range []string{filepath.Join(bin, v, "README.md"), filepath.Join(bin, ".download"), filepath.Join(bin, "pending"), filepath.Join(f.dir, "escaped"), filepath.Join(f.dir, "seedpipe", "escaped"), filepath.Join(bin, "escaped")} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s is left behind", p)
		}
	}
	f.Dismiss()
	if st := f.Status(); st.Phase != spupdate.Idle {
		t.Errorf("phase after closing the message = %q", st.Phase)
	}
}

// Someone may put another seedpipe beside Moviestracker than the one it ships
// with. Pages name the one that runs; the shipped version is not offered,
// since the next start would prefer the one beside Moviestracker again.
func TestTheVersionThatRunsIsShown(t *testing.T) {
	g := newGitHub(t)
	g.release(t, seedpipe.Bundled().Version)
	f := setup(t, g, false, func(f *fixture) { f.answers = "1.0.0" })
	f.RefreshIfDue(t.Context())
	if st := f.Status(); st.Installed != "1.0.0" || st.Newest != "" {
		t.Fatalf("status = %+v, want 1.0.0 in use and nothing offered", st)
	}
	v := next(t, 1, 0)
	g.release(t, v)
	if err := f.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if st := f.ends(t); st.Phase != spupdate.Done || st.Installed != v {
		t.Fatalf("status = %+v, want %s installed", st, v)
	}
	f.runs(t, v)
}

func TestOnlyStableCompatibleReleasesAreOffered(t *testing.T) {
	g := newGitHub(t)
	g.release(t, seedpipe.Bundled().Version)
	g.release(t, next(t, 1, 0))
	g.release(t, next(t, 2, 0), func(r map[string]any, _ map[string][]byte) { r["prerelease"] = true })
	g.release(t, next(t, 3, 0), func(r map[string]any, _ map[string][]byte) { r["draft"] = true })
	g.release(t, next(t, 4, 0), func(r map[string]any, _ map[string][]byte) { r["assets"] = []map[string]any{} })
	g.release(t, "99.0.0")
	f := setup(t, g, false)
	if err := f.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if st := f.Status(); st.Newest != next(t, 1, 0) {
		t.Errorf("offered %q, want %s", st.Newest, next(t, 1, 0))
	}
}

func TestGitHubIsAskedOnceADayAndOnlyWhenAllowed(t *testing.T) {
	g := newGitHub(t)
	f := setup(t, g, false, func(f *fixture) { f.enabled = false })
	f.RefreshIfDue(t.Context())
	if n := g.asked.Load(); n != 0 {
		t.Fatalf("asked %d times although checks are off", n)
	}
	f.enabled = true
	f.RefreshIfDue(t.Context())
	f.RefreshIfDue(t.Context())
	if n := g.asked.Load(); n != 1 {
		t.Errorf("asked %d times in a day, want once", n)
	}
}

// The weekly check signs in, so that it does not share GitHub's limit with
// every other CI runner; the app never does.
func TestOnlyTheListOfReleasesIsAskedWithASignIn(t *testing.T) {
	for name, tt := range map[string]struct {
		options []spupdate.Option
		want    string
	}{
		"the app":          {nil, ""},
		"the weekly check": {[]spupdate.Option{spupdate.WithToken("t0ken")}, "Bearer t0ken"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGitHub(t)
			v := next(t, 1, 0)
			g.release(t, v)
			f := setup(t, g, false, func(f *fixture) { f.options = tt.options })
			f.RefreshIfDue(t.Context())
			if st := f.ends(t); st.Phase != spupdate.Done {
				t.Fatalf("status = %+v, want %s installed", st, v)
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			if len(g.signedIn) < 3 {
				t.Fatalf("GitHub was asked for %v, want the releases, the checksums and an archive", g.signedIn)
			}
			for path, got := range g.signedIn {
				want := ""
				if path == "/repos/lieranderl/seedpipe/releases" {
					want = tt.want
				}
				if got != want {
					t.Errorf("%s was asked with %q, want %q", path, got, want)
				}
			}
		})
	}
}

func TestADownloadThatDoesNotMatchItsChecksumIsNotInstalled(t *testing.T) {
	g := newGitHub(t)
	v := next(t, 1, 0)
	g.release(t, v, func(_ map[string]any, files map[string][]byte) {
		for name, data := range files {
			if name != "SHA256SUMS" {
				files[name] = append(bytes.Clone(data), 'x')
			}
		}
	})
	f := setup(t, g, false)
	pid := f.launcher.Status().PID
	if st := f.ends(t); st.Phase != spupdate.Failed || st.Error != spupdate.ErrTextChecksum {
		t.Fatalf("status = %+v, want the checksum refused", st)
	}
	f.runs(t, seedpipe.Bundled().Version)
	if f.launcher.Status().PID != pid {
		t.Error("seedpipe was restarted for a download that was refused")
	}
	if got := f.chosen(); got == v {
		t.Error("the refused download runs at the next start")
	}
}

func TestADroppedDownloadIsTriedAgain(t *testing.T) {
	g := newGitHub(t)
	v := next(t, 1, 0)
	g.release(t, v)
	g.fail.Store(2)
	f := setup(t, g, false)
	if st := f.ends(t); st.Phase != spupdate.Done {
		t.Fatalf("status = %+v, want it installed after two failures", st)
	}
	f.runs(t, v)
}

func TestAReleaseThatDoesNotWorkIsRolledBackAndNotRunAgain(t *testing.T) {
	g := newGitHub(t)
	v := next(t, 1, 99)
	g.release(t, v)
	f := setup(t, g, false)
	if st := f.ends(t); st.Phase != spupdate.Failed || st.Error != spupdate.ErrTextRolledBack || !st.Bad || st.Newest != v {
		t.Fatalf("status = %+v, want %s rolled back and marked bad", st, v)
	}
	f.runs(t, seedpipe.Bundled().Version)
	if got := f.chosen(); got == v {
		t.Error("the bad version runs at the next start")
	}
	if p := seedpipe.Pending(f.dir); p != "" {
		t.Errorf("%s is still pending", p)
	}
}

func TestAVersionThatLosesTheTorrentsIsRolledBack(t *testing.T) {
	g := newGitHub(t)
	v := next(t, 1, 0)
	g.release(t, v)
	f := setup(t, g, false, func(f *fixture) {
		f.library = func(context.Context) (int, error) {
			if f.launcher.Status().Version == v {
				return 0, nil
			}
			return 12, nil
		}
	})
	if st := f.ends(t); st.Error != spupdate.ErrTextRolledBack {
		t.Fatalf("status = %+v, want it rolled back", st)
	}
	f.runs(t, seedpipe.Bundled().Version)
}

func TestSeedpipeIsInstalledWhereThereIsNone(t *testing.T) {
	g := newGitHub(t)
	v := next(t, 0, 98)
	g.release(t, v)
	f := setup(t, g, true)
	if st := f.Status(); !st.Missing {
		t.Fatalf("status = %+v, want seedpipe missing", st)
	}
	if st := f.ends(t); st.Phase != spupdate.Done || st.Missing || st.Installed != v {
		t.Fatalf("status = %+v, want %s installed", st, v)
	}
	f.runs(t, v)
}

func TestAFirstSeedpipeWaitsWhileAnotherOneIsInUse(t *testing.T) {
	g := newGitHub(t)
	v := next(t, 0, 98)
	g.release(t, v)
	f := setup(t, g, true, func(f *fixture) { f.managed = false })
	if st := f.ends(t); st.Phase != spupdate.Done || st.Missing {
		t.Fatalf("status = %+v, want it in place", st)
	}
	if st := f.launcher.Status(); st.State != seedpipe.Stopped {
		t.Errorf("seedpipe is %s although an external one is in use", st.State)
	}
	if got := f.chosen(); got != v {
		t.Errorf("the next start finds %q, want %s", got, v)
	}
}

func TestStoppingMoviestrackerDuringTheTrialLeavesTheVersionUntried(t *testing.T) {
	g := newGitHub(t)
	v := next(t, 1, 0)
	g.release(t, v)
	f := setup(t, g, false)
	if !f.Start() {
		t.Fatal("the update did not start")
	}
	for deadline := time.Now().Add(30 * time.Second); f.launcher.Status().Version != v; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the trial did not begin: %+v", f.Status())
		}
	}
	f.Cancel()
	_ = f.launcher.Stop()
	f.Close()
	if st := f.launcher.Status(); st.State != seedpipe.Stopped {
		t.Errorf("seedpipe is %s after the stop", st.State)
	}
	if got := f.chosen(); got == v {
		t.Error("the version whose trial was cut short runs at the next start")
	}
	if bad, err := seedpipe.BadVersions(f.dir); err != nil || bad[v] != "" {
		t.Errorf("the version is marked bad (%v, %v) although nothing was wrong with it", bad, err)
	}
	if f.Start() {
		t.Error("an update started after the stop")
	}
}
