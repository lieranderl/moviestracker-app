package gstinstall_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/gstinstall"
)

// windowsFiles are the parts of GStreamer's Windows packages that matter to
// the tests, by package.
func windowsFiles() map[string][]string {
	libs := []string{
		"bin/gstreamer-1.0-0.dll", "bin/glib-2.0-0.dll", "bin/gsettings.exe", "bin/gst-shell",
		"libexec/gstreamer-1.0/gst-plugin-scanner.exe", "share/glib-2.0/schemas/a.xml",
		"lib/gstreamer-1.0/gstcoreelements.dll", "lib/gstreamer-1.0/gstaudioconvert.dll",
		"lib/gstreamer-1.0/gstaudioresample.dll", "lib/gstreamer-1.0/gstgio.dll", "lib/gstreamer-1.0/gstpango.dll",
	}
	var plugins []string
	for _, p := range []string{
		"audioparsers", "codectimestamper", "hls", "libav", "matroska", "multifile", "soup", "subenc", "subparse",
		"videoparsersbad", "webrtc",
	} {
		plugins = append(plugins, "lib/gstreamer-1.0/gst"+p+".dll")
	}
	return map[string][]string{
		"gstreamer_libs":               libs,
		"gstreamer_plugins":            plugins,
		"gstreamer_plugins_restricted": {"lib/gstreamer-1.0/gstmpegtsmux.dll", "bin/vvdec.dll"},
	}
}

// packageServer offers files as GStreamer's packages, version 1.28.9, and
// the release that names them.
type packageServer struct {
	mu      sync.Mutex
	content map[string][]byte // by file name
	handle  func(w http.ResponseWriter, r *http.Request, content []byte) bool
	release gstinstall.Release
}

func servePackages(t *testing.T, files map[string][]string) *packageServer {
	t.Helper()
	s := &packageServer{content: map[string][]byte{}, release: gstinstall.Release{Version: "1.28.9"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		content, ok := s.content[filepath.Base(r.URL.Path)]
		handle := s.handle
		s.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		if handle != nil && handle(w, r, content) {
			return
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(content))
	}))
	t.Cleanup(srv.Close)
	for _, name := range []string{"gstreamer_libs", "gstreamer_plugins", "gstreamer_plugins_restricted"} {
		var buf bytes.Buffer
		z := zip.NewWriter(&buf)
		for _, f := range files[name] {
			if !strings.HasPrefix(f, "/") {
				f = name + "-1.28.9.data/purelib/" + name + "/" + f
			}
			w, err := z.Create(strings.TrimPrefix(f, "/"))
			if err != nil {
				t.Fatal(err)
			}
			_, _ = w.Write([]byte(name))
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(buf.Bytes())
		file := name + ".whl"
		s.content[file] = buf.Bytes()
		s.release.Packages = append(s.release.Packages, gstinstall.Package{
			Name: name, URL: srv.URL + "/" + file, SHA256: hex.EncodeToString(sum[:]), Size: int64(buf.Len()),
		})
	}
	return s
}

func (s *packageServer) size() (n int64) {
	for _, p := range s.release.Packages {
		n += p.Size
	}
	return n
}

// installed lists the files under root, with slashes.
func installed(t *testing.T, root string) map[string]bool {
	t.Helper()
	found := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, path)
		found[filepath.ToSlash(rel)] = true
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// finish starts the install and waits until it is over.
func finish(t *testing.T, inst *gstinstall.Installer) gstinstall.Status {
	t.Helper()
	if !inst.Start() {
		t.Fatal("Start() = false, want the install to begin")
	}
	waitFor(t, "the install to end", func() bool { return !inst.Status().Running() })
	return inst.Status()
}

func TestWindowsGStreamerIsInstalledFromItsPackages(t *testing.T) {
	s := servePackages(t, windowsFiles())
	root := filepath.Join(t.TempDir(), "gstreamer")
	var used atomic.Value
	inst := gstinstall.NewFromPackages(s.release, root, func(_ context.Context, dir string) error {
		used.Store(dir)
		return nil
	})
	defer inst.Close()

	if st := inst.Status(); st.Pinned != "1.28.9" || st.Total != s.size() || st.Installed != "" || st.Running() {
		t.Fatalf("before the install = %+v, want version 1.28.9 of %d bytes", st, s.size())
	}
	if st := finish(t, inst); st.Phase != gstinstall.Done || st.Installed != "1.28.9" {
		t.Fatalf("after the install = %+v", st)
	}
	if used.Load() != filepath.Join(root, "1.28.9") {
		t.Errorf("the torrent server was pointed at %v", used.Load())
	}

	got := installed(t, root)
	for _, want := range []string{
		"bin/gstreamer-1.0-0.dll", "bin/glib-2.0-0.dll", "bin/vvdec.dll",
		"libexec/gstreamer-1.0/gst-plugin-scanner.exe",
		"lib/gstreamer-1.0/gstcoreelements.dll", "lib/gstreamer-1.0/gstmatroska.dll", "lib/gstreamer-1.0/gstmpegtsmux.dll",
		// hlssink2 writes its segments with gio's giostreamsink, which the
		// worker's check does not ask for.
		"lib/gstreamer-1.0/gstgio.dll",
	} {
		if !got["1.28.9/"+want] {
			t.Errorf("%s was not installed", want)
		}
		delete(got, "1.28.9/"+want)
	}
	for f := range got {
		if !strings.HasPrefix(f, "1.28.9/lib/gstreamer-1.0/gst") || strings.Contains(f, "pango") || strings.Contains(f, "webrtc") {
			t.Errorf("%s was installed or left behind, though nothing needs it", f)
		}
	}
}

func TestThePackagesProgressCountsAllOfThem(t *testing.T) {
	s := servePackages(t, windowsFiles())
	gate := make(chan struct{})
	half := s.release.Packages[1].Size / 2
	s.handle = func(w http.ResponseWriter, r *http.Request, content []byte) bool {
		if !strings.HasSuffix(r.URL.Path, "/gstreamer_plugins.whl") {
			return false
		}
		w.Header().Set("Content-Length", itoa(len(content)))
		_, _ = w.Write(content[:half])
		w.(http.Flusher).Flush()
		<-gate
		_, _ = w.Write(content[half:])
		return true
	}
	inst := gstinstall.NewFromPackages(s.release, filepath.Join(t.TempDir(), "gstreamer"), nil)
	defer inst.Close()
	inst.Start()
	want := s.release.Packages[0].Size + half
	waitFor(t, "the second package's first half", func() bool {
		st := inst.Status()
		return st.Phase == gstinstall.Downloading && st.Downloaded == want
	})
	if inst.Start() {
		t.Error("a second Start() while installing started another")
	}
	close(gate)
	waitFor(t, "the install to finish", func() bool { return inst.Status().Phase == gstinstall.Done })
}

func TestADroppedPackageDownloadGoesOnWhereItStopped(t *testing.T) {
	s := servePackages(t, windowsFiles())
	var ranges []string
	s.handle = func(w http.ResponseWriter, r *http.Request, content []byte) bool {
		if !strings.HasSuffix(r.URL.Path, "/gstreamer_libs.whl") {
			return false
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		ranges = append(ranges, r.Header.Get("Range"))
		if len(ranges) > 1 {
			return false
		}
		w.Header().Set("Content-Length", itoa(len(content)))
		_, _ = w.Write(content[:100])
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler) // the connection drops
	}
	inst := gstinstall.NewFromPackages(s.release, filepath.Join(t.TempDir(), "gstreamer"), nil, gstinstall.WithRetry(time.Millisecond, time.Minute))
	defer inst.Close()
	if st := finish(t, inst); st.Phase != gstinstall.Done {
		t.Fatalf("after a dropped connection = %+v", st)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(ranges) != 2 || ranges[1] != "bytes=100-" {
		t.Errorf("asked for %q, want the rest after the first 100 bytes", ranges)
	}
}

func TestAPackageDownloadThatStallsIsTriedAgain(t *testing.T) {
	s := servePackages(t, windowsFiles())
	var asked atomic.Int32
	s.handle = func(w http.ResponseWriter, r *http.Request, content []byte) bool {
		if asked.Add(1) > 1 {
			return false
		}
		w.Header().Set("Content-Length", itoa(len(content)))
		_, _ = w.Write(content[:100])
		w.(http.Flusher).Flush()
		<-r.Context().Done() // says nothing more, until the client gives up
		return true
	}
	inst := gstinstall.NewFromPackages(s.release, filepath.Join(t.TempDir(), "gstreamer"), nil, gstinstall.WithRetry(time.Millisecond, 100*time.Millisecond))
	defer inst.Close()
	if st := finish(t, inst); st.Phase != gstinstall.Done {
		t.Fatalf("after a stalled connection = %+v", st)
	}
}

// keepsTheOldOne installs over an earlier GStreamer and expects the failure
// to leave it, and nothing else.
func keepsTheOldOne(t *testing.T, s *packageServer, wantErr string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "gstreamer")
	old := filepath.Join(root, "1.28.7", "bin", "gstreamer-1.0-0.dll")
	if err := os.MkdirAll(filepath.Dir(old), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	inst := gstinstall.NewFromPackages(s.release, root, func(context.Context, string) error {
		return errors.New("a failed install was used")
	}, gstinstall.WithRetry(time.Millisecond, time.Minute))
	defer inst.Close()
	st := finish(t, inst)
	if st.Phase != gstinstall.Failed || !strings.Contains(st.Error, wantErr) {
		t.Errorf("status = %+v, want a failure saying %q", st, wantErr)
	}
	if st.Installed != "1.28.7" || !st.UpdateAvailable() {
		t.Errorf("status = %+v, want 1.28.7 kept and the update still offered", st)
	}
	if got := installed(t, root); len(got) != 1 {
		t.Errorf("the failed install left %v", got)
	}
}

func TestAPackageWithTheWrongChecksumInstallsNothing(t *testing.T) {
	s := servePackages(t, windowsFiles())
	s.release.Packages[1].SHA256 = strings.Repeat("0", 64)
	keepsTheOldOne(t, s, "checksum")
}

func TestAPackageLargerThanPinnedIsNotDownloadedToItsEnd(t *testing.T) {
	s := servePackages(t, windowsFiles())
	s.release.Packages[0].Size -= 10
	keepsTheOldOne(t, s, "larger")
}

func TestAPackageThatIsGoneSaysSo(t *testing.T) {
	s := servePackages(t, windowsFiles())
	s.release.Packages[2].URL += ".gone"
	keepsTheOldOne(t, s, "404")
}

func TestPackagesWithoutAPluginTheWorkerNeedsInstallNothing(t *testing.T) {
	files := windowsFiles()
	files["gstreamer_plugins_restricted"] = nil
	keepsTheOldOne(t, servePackages(t, files), "gstmpegtsmux.dll")
}

func TestPackagesCannotWriteOutsideTheirFolder(t *testing.T) {
	files := windowsFiles()
	files["gstreamer_libs"] = append(files["gstreamer_libs"],
		"bin/../../../../evil.dll", "/../evil.dll", "/gstreamer_libs-1.28.9.data/purelib/gstreamer_libs/bin/..\\..\\evil.dll",
		"/gstreamer_libs-1.28.9.data/purelib/gstreamer_libs/bin/C:evil.dll")
	s := servePackages(t, files)
	dir := t.TempDir()
	inst := gstinstall.NewFromPackages(s.release, filepath.Join(dir, "gstreamer"), nil)
	defer inst.Close()
	finish(t, inst)
	for f := range installed(t, dir) {
		if strings.Contains(f, "evil") {
			t.Errorf("a package wrote %s", f)
		}
	}
}

func TestANewerGStreamerReplacesTheOlderOneOnceItIsInUse(t *testing.T) {
	s := servePackages(t, windowsFiles())
	s.release.Version = "1.28.10" // sorts before 1.28.9 as text
	root := filepath.Join(t.TempDir(), "gstreamer")
	old := filepath.Join(root, "1.28.9", "bin", "gstreamer-1.0-0.dll")
	if err := os.MkdirAll(filepath.Dir(old), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	inst := gstinstall.NewFromPackages(s.release, root, func(context.Context, string) error {
		// The running torrent server holds the old files until it restarts.
		if _, err := os.Stat(old); err != nil {
			t.Error("the old GStreamer was gone before the torrent server restarted")
		}
		if dir, _ := gstinstall.InstalledIn(root); filepath.Base(dir) != "1.28.10" {
			t.Errorf("the torrent server would restart with %s, want the newest", dir)
		}
		return nil
	})
	defer inst.Close()
	if st := finish(t, inst); st.Phase != gstinstall.Done || st.Installed != "1.28.10" || st.UpdateAvailable() {
		t.Fatalf("after the update = %+v", st)
	}
	if _, err := os.Stat(filepath.Join(root, "1.28.9")); !os.IsNotExist(err) {
		t.Errorf("the older GStreamer is still there: %v", err)
	}
}

// Someone goes back to an older Moviestracker, which pins an older GStreamer.
func TestAnOlderPinnedGStreamerReplacesANewerOneBeforeItIsUsed(t *testing.T) {
	s := servePackages(t, windowsFiles())
	root := filepath.Join(t.TempDir(), "gstreamer")
	newer := filepath.Join(root, "1.28.10", "bin", "gstreamer-1.0-0.dll")
	if err := os.MkdirAll(filepath.Dir(newer), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newer, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	inst := gstinstall.NewFromPackages(s.release, root, func(_ context.Context, used string) error {
		// seedpipe restarts with the folder InstalledIn names.
		if dir, _ := gstinstall.InstalledIn(root); dir != used || filepath.Base(dir) != "1.28.9" {
			t.Errorf("the torrent server restarts with %s and %s, want 1.28.9", used, dir)
		}
		return nil
	})
	defer inst.Close()
	if st := finish(t, inst); st.Phase != gstinstall.Done || st.Installed != "1.28.9" {
		t.Fatalf("after going back = %+v", st)
	}
	if entries, _ := os.ReadDir(root); len(entries) != 1 {
		t.Errorf("going back left %v", entries)
	}
}

func TestWhatAnInterruptedInstallLeftIsTidiedAtTheNextStart(t *testing.T) {
	root := filepath.Join(t.TempDir(), "gstreamer")
	for _, f := range []string{".download/gstreamer_libs.zip", ".download/old/1.28.9/bin/gstreamer-1.0-0.dll"} {
		f = filepath.Join(root, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(f), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Moviestracker ended between moving the old GStreamer away and the new
	// one in: the old one comes back.
	inst := gstinstall.NewFromPackages(gstinstall.Release{Version: "1.28.9"}, root, nil)
	defer inst.Close()
	if got := installed(t, root); len(got) != 1 || !got["1.28.9/bin/gstreamer-1.0-0.dll"] {
		t.Errorf("after the next start: %v, want the old GStreamer back and nothing else", got)
	}
}

func TestReinstallingTheSameGStreamerReplacesItsFiles(t *testing.T) {
	s := servePackages(t, windowsFiles())
	root := filepath.Join(t.TempDir(), "gstreamer")
	stray := filepath.Join(root, "1.28.9", "bin", "stray.dll")
	if err := os.MkdirAll(filepath.Dir(stray), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stray, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	inst := gstinstall.NewFromPackages(s.release, root, nil)
	defer inst.Close()
	if st := finish(t, inst); st.Phase != gstinstall.Done {
		t.Fatalf("reinstall = %+v", st)
	}
	got := installed(t, root)
	if got["1.28.9/bin/stray.dll"] || !got["1.28.9/bin/gstreamer-1.0-0.dll"] {
		t.Errorf("after the reinstall: %v", got)
	}
}

func TestClosingStopsAPackageDownload(t *testing.T) {
	s := servePackages(t, windowsFiles())
	stopped := make(chan struct{})
	s.handle = func(w http.ResponseWriter, r *http.Request, content []byte) bool {
		w.Header().Set("Content-Length", itoa(len(content)))
		_, _ = w.Write(content[:100])
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(stopped)
		return true
	}
	root := filepath.Join(t.TempDir(), "gstreamer")
	inst := gstinstall.NewFromPackages(s.release, root, nil)
	inst.Start()
	waitFor(t, "the download to begin", func() bool { return inst.Status().Downloaded == 100 })
	inst.Close()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("the download goes on after Close")
	}
	// Close waits for the cleanup: Moviestracker quits right after it.
	if got := installed(t, root); len(got) != 0 || inst.Status().Running() {
		t.Errorf("Close left %v", got)
	}
}

func TestThePinnedWindowsReleaseIsGStreamersOwnPackages(t *testing.T) {
	rel := gstinstall.WindowsRelease()
	if rel.Version == "" || len(rel.Packages) != 5 {
		t.Fatalf("pinned release = %+v, want a version and five packages", rel)
	}
	for _, p := range rel.Packages {
		file := p.Name + "-" + rel.Version + "-cp39-abi3-win_amd64.whl"
		if !strings.HasPrefix(p.URL, "https://files.pythonhosted.org/packages/") || !strings.HasSuffix(p.URL, "/"+file) {
			t.Errorf("%s comes from %s, want PyPI's %s", p.Name, p.URL, file)
		}
		if len(p.SHA256) != 64 || p.Size <= 0 {
			t.Errorf("%s is pinned with checksum %q and size %d", p.Name, p.SHA256, p.Size)
		}
		if strings.Contains(p.Name, "gpl") {
			t.Errorf("%s holds GPL plugins: seedpipe's worker needs none", p.Name)
		}
	}
}

func TestAnInstallThatNoTorrentServerNeedsAnyMoreEndsQuietly(t *testing.T) {
	s := servePackages(t, windowsFiles())
	inst := gstinstall.NewFromPackages(s.release, filepath.Join(t.TempDir(), "gstreamer"),
		func(context.Context, string) error { return gstinstall.ErrNoEngine })
	defer inst.Close()
	if st := finish(t, inst); st.Phase != gstinstall.Idle || st.Error != "" || st.Installed != "1.28.9" {
		t.Errorf("after switching to an engine without GStreamer = %+v", st)
	}
}
