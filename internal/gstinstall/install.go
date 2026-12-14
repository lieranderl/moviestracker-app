// Package gstinstall downloads GStreamer for the torrent server of the macOS
// and Windows apps in the background and reports its progress, so a web page
// can show it. On macOS it runs the app's install-gstreamer.sh; on Windows it
// unpacks GStreamer's own packages.
package gstinstall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Phase is where an install is.
type Phase string

// Phases of an install.
const (
	Idle        Phase = ""
	Downloading Phase = "downloading"
	Installing  Phase = "installing" // unpacking the download
	Starting    Phase = "starting"   // the torrent server restarts to load it
	Done        Phase = "done"
	Failed      Phase = "failed"
)

// Status is what a page shows about GStreamer.
type Status struct {
	Phase             Phase
	Downloaded, Total int64  // bytes of the download
	Error             string // why the last install failed
	Installed         string // the downloaded GStreamer's version, "" when none
	Pinned            string // the version this Moviestracker installs
	From              string // the site it comes from
	Disk              int64  // the bytes it takes once installed, roughly
}

// UpdateAvailable reports an earlier download older than the pinned version.
func (s Status) UpdateAvailable() bool {
	return s.Installed != "" && s.Pinned != "" && s.Installed != s.Pinned
}

// Running reports an install in progress.
func (s Status) Running() bool {
	return s.Phase == Downloading || s.Phase == Installing || s.Phase == Starting
}

// source is where an install comes from: it puts a GStreamer into a folder
// named after its version.
type source interface {
	// pinned is the version it installs and the size of its download.
	pinned() (version string, size int64)
	// from is the site it comes from, and roughly the space it takes.
	from() (site string, disk int64)
	// begin is called before each install.
	begin()
	install(ctx context.Context) error
	// progress is where a running install is, and the bytes downloaded of
	// total.
	progress(total int64) (Phase, int64)
	// tidy removes what an update left, once the torrent server runs with
	// the new version.
	tidy()
}

// Installer installs GStreamer into a folder. It is safe for concurrent use.
type Installer struct {
	src  source
	root string
	use  func(ctx context.Context, dir string) error

	check        func(ctx context.Context) bool // the torrent server runs with GStreamer
	checkEvery   time.Duration
	checkTimeout time.Duration

	ctx    context.Context
	cancel context.CancelFunc

	pinnedOnce sync.Once
	pinned     string
	size       int64

	mu     sync.Mutex
	phase  Phase
	errMsg string
	// running is closed when the last install started has ended.
	running chan struct{}
}

// New makes an installer for the macOS app's script, which installs into
// root/<version>. use, when not nil, is called with the new folder once an
// install is done: it points the torrent server at it.
func New(scriptPath, root string, use func(ctx context.Context, dir string) error, opts ...Option) *Installer {
	return newInstaller(&script{path: scriptPath, root: root}, root, use, opts)
}

// NewFromPackages makes an installer that unpacks the packages of rel, a
// GStreamer for Windows, into root/<version>; use is as for New. It holds
// only what seedpipe's HLS worker uses, so it is not for TorrServer.
func NewFromPackages(rel Release, root string, use func(ctx context.Context, dir string) error, opts ...Option) *Installer {
	return newInstaller(newPackages(rel, root), root, use, opts)
}

func newInstaller(src source, root string, use func(ctx context.Context, dir string) error, opts []Option) *Installer {
	ctx, cancel := context.WithCancel(context.Background())
	i := &Installer{src: src, root: root, use: use, ctx: ctx, cancel: cancel}
	for _, opt := range opts {
		opt(i)
	}
	return i
}

// ForTorrServer reports whether TorrServer can use this GStreamer too.
func (i *Installer) ForTorrServer() bool {
	_, ok := i.src.(*script)
	return ok
}

// Option configures an Installer.
type Option func(*Installer)

// WithCheck makes an install ready only once check reports that the torrent server
// runs with the new GStreamer, asked every interval for up to timeout.
func WithCheck(check func(ctx context.Context) bool, every, timeout time.Duration) Option {
	return func(i *Installer) { i.check, i.checkEvery, i.checkTimeout = check, every, timeout }
}

// WithRetry sets how long an installer from packages waits between attempts,
// and after how long a silent download is tried again.
func WithRetry(every, stall time.Duration) Option {
	return func(i *Installer) {
		if p, ok := i.src.(*packages); ok {
			p.retryEvery, p.stall = every, stall
		}
	}
}

// Close stops an install in progress and waits a few seconds for it to
// clean up.
func (i *Installer) Close() {
	i.cancel()
	i.mu.Lock()
	running := i.running
	i.mu.Unlock()
	if running == nil {
		return
	}
	select {
	case <-running:
	case <-time.After(5 * time.Second):
	}
}

// InstalledIn returns the GStreamer folder under root, newest version first.
func InstalledIn(root string) (string, bool) {
	for _, name := range versionsIn(root) {
		dir := filepath.Join(root, name)
		for _, library := range []string{filepath.Join("lib", "libgstreamer-1.0.0.dylib"), windowsLibrary} {
			if _, err := os.Stat(filepath.Join(dir, library)); err == nil {
				return dir, true
			}
		}
	}
	return "", false
}

// ErrNoEngine is what use returns when the torrent server was changed during
// the install to one that takes no GStreamer. Nothing failed, and there is
// nothing to announce: the download waits for a torrent server that uses it.
var ErrNoEngine = errors.New("no torrent server to restart with GStreamer")

// versionsIn lists the version folders in root, newest first.
func versionsIn(root string) []string {
	entries, _ := os.ReadDir(root)
	var names []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			names = append(names, e.Name())
		}
	}
	slices.SortFunc(names, func(a, b string) int { return slices.Compare(versionOf(b), versionOf(a)) })
	return names
}

// IsWindows reports whether dir, an installed GStreamer, is one for Windows.
func IsWindows(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, windowsLibrary))
	return err == nil
}

// versionOf splits "1.28.10" into its numbers, which sort as versions do.
func versionOf(name string) []int {
	var v []int
	for part := range strings.SplitSeq(name, ".") {
		n, _ := strconv.Atoi(part)
		v = append(v, n)
	}
	return v
}

// Status reports the install and what is installed.
func (i *Installer) Status() Status {
	i.pinnedOnce.Do(func() { i.pinned, i.size = i.src.pinned() })
	i.mu.Lock()
	defer i.mu.Unlock()
	st := Status{Phase: i.phase, Error: i.errMsg, Pinned: i.pinned, Total: i.size}
	st.From, st.Disk = i.src.from()
	if dir, ok := InstalledIn(i.root); ok {
		st.Installed = filepath.Base(dir)
	}
	if st.Phase == Downloading {
		st.Phase, st.Downloaded = i.src.progress(st.Total)
	}
	return st
}

// Start begins an install unless one runs; it reports whether it started.
func (i *Installer) Start() bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	if (Status{Phase: i.phase}).Running() || i.ctx.Err() != nil {
		return false
	}
	i.src.begin()
	i.phase, i.errMsg = Downloading, ""
	i.running = make(chan struct{})
	go func(ended chan struct{}) {
		defer close(ended)
		i.run()
	}(i.running)
	return true
}

// Dismiss forgets a finished install, so its "ready" message is closed; a
// running or failed one is left as it is.
func (i *Installer) Dismiss() {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.phase == Done {
		i.phase = Idle
	}
}

func (i *Installer) run() {
	err := i.src.install(i.ctx)
	if err == nil {
		dir, ok := InstalledIn(i.root)
		switch {
		case !ok:
			err = errors.New("the install finished without GStreamer")
		default:
			i.setPhase(Starting)
			if i.use != nil {
				err = i.use(i.ctx, dir)
			}
			if err == nil {
				err = i.waitForEngine()
			}
			if err == nil || errors.Is(err, ErrNoEngine) {
				i.src.tidy()
			}
		}
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	switch {
	case errors.Is(err, ErrNoEngine):
		i.phase = Idle
	case err != nil:
		i.phase, i.errMsg = Failed, err.Error()
	default:
		i.phase = Done
	}
}

func (i *Installer) setPhase(p Phase) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.phase = p
}

// waitForEngine waits until the torrent server runs with GStreamer.
func (i *Installer) waitForEngine() error {
	if i.check == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(i.ctx, i.checkTimeout)
	defer cancel()
	tick := time.NewTicker(i.checkEvery)
	defer tick.Stop()
	for {
		if i.check(ctx) {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.New("the torrent server did not start with GStreamer; see Show Logs in the Moviestracker menu")
		case <-tick.C:
		}
	}
}
