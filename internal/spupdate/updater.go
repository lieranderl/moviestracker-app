// Package spupdate installs newer seedpipe releases in the app's data
// folder, apart from Moviestracker's own releases: it asks GitHub for the
// newest release this Moviestracker can run, downloads it when an
// administrator asks, checks it against the release's SHA256SUMS and switches
// to it, back to the previous one when the new one fails.
package spupdate

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
)

// Repo is where seedpipe is released.
const Repo = "lieranderl/seedpipe"

// Phase is where an update is.
type Phase string

// Phases of an update.
const (
	Idle        Phase = ""
	Downloading Phase = "downloading"
	Starting    Phase = "starting" // the new seedpipe is on trial
	Done        Phase = "done"
	Failed      Phase = "failed"
)

// The reasons an update fails, for pages to translate; the log has the
// details.
const (
	ErrTextNoRelease   = "No seedpipe release that works with this Moviestracker was found."
	ErrTextCheck       = "GitHub did not answer. Check the internet connection and try again."
	ErrTextDownload    = "The download failed. Check the internet connection and try again."
	ErrTextChecksum    = "The download does not match the checksum of its release, so it was not installed."
	ErrTextArchive     = "The download could not be unpacked. Check that the disk is not full and try again."
	ErrTextRolledBack  = "The new seedpipe did not work here, so the previous one runs again."
	ErrTextFirst       = "seedpipe was installed but did not work here, so it was removed."
	ErrTextStart       = "The new seedpipe could not be started. The previous one stays."
	ErrTextRestartApp  = "The update was cut short. Restart Moviestracker to put the previous seedpipe back."
	ErrTextInterrupted = "The update was interrupted."
)

// ErrTexts are all of them.
var ErrTexts = []string{ErrTextNoRelease, ErrTextCheck, ErrTextDownload, ErrTextChecksum, ErrTextArchive, ErrTextRolledBack, ErrTextFirst, ErrTextStart, ErrTextRestartApp, ErrTextInterrupted}

// failure is an update error with the text pages show for it.
type failure struct {
	text  string
	cause error
}

func (f failure) Error() string { return f.text + " (" + f.cause.Error() + ")" }
func (f failure) Unwrap() error { return f.cause }

// Status is what a page shows about seedpipe's releases.
type Status struct {
	Phase             Phase
	Downloaded, Total int64  // bytes of the download
	Error             string // why the last update failed, one of ErrTexts
	Installed         string // the seedpipe to run, "" when none or unknown
	Missing           bool   // there is no seedpipe to run
	Target            string // the version being installed, or the last one tried
	Newest            string // a newer release to install, "" when none is known
	Notes             string // its page on GitHub
	Bad               bool   // Newest was tried here and did not work
}

// Running reports an update in progress.
func (s Status) Running() bool { return s.Phase == Downloading || s.Phase == Starting }

// Config is what an Updater works on.
type Config struct {
	DataDir  string
	Launcher *seedpipe.Launcher
	// Managed reports whether Moviestracker runs its own seedpipe. When it
	// does not, a first seedpipe is only put in place, not started.
	Managed func() bool
	// Enabled is the administrator's setting for looking at GitHub once a
	// day; nil always looks.
	Enabled func() bool
	// Library counts the torrents of the running seedpipe: a new version
	// that lost them all is rolled back. nil does not check.
	Library func(ctx context.Context) (int, error)
}

// Updater finds and installs seedpipe releases. It is safe for concurrent
// use.
type Updater struct {
	cfg        Config
	api, site  string
	client     *http.Client
	token      string // signs in to GitHub's API; none in the app
	now        func() time.Time
	health     time.Duration
	retryEvery time.Duration
	stall      time.Duration
	ctx        context.Context
	cancel     context.CancelFunc
	downloaded atomic.Int64

	mu      sync.Mutex
	phase   Phase
	errText string
	target  string
	total   int64
	newest  *release
	etag    string
	last    time.Time
	running chan struct{} // closed when the last update started has ended
}

// Option configures an Updater.
type Option func(*Updater)

// WithGitHub replaces the addresses of GitHub's API and site, for tests.
func WithGitHub(api, site string) Option {
	return func(u *Updater) { u.api, u.site = strings.TrimRight(api, "/"), strings.TrimRight(site, "/") }
}

// WithToken signs in to GitHub's API, for the weekly check: GitHub limits
// requests without a sign-in by address, and CI runners share theirs. Only
// the list of releases is asked with it, never a download.
func WithToken(token string) Option { return func(u *Updater) { u.token = token } }

// WithClock replaces the wall clock, for tests.
func WithClock(now func() time.Time) Option { return func(u *Updater) { u.now = now } }

// WithTrial sets how long a new seedpipe must keep running to be kept.
func WithTrial(d time.Duration) Option { return func(u *Updater) { u.health = d } }

// WithRetry sets the wait between download attempts, and after how long a
// silent download is tried again.
func WithRetry(every, stall time.Duration) Option {
	return func(u *Updater) { u.retryEvery, u.stall = every, stall }
}

// New returns an updater, and removes what an update cut short left.
func New(cfg Config, opts ...Option) *Updater {
	ctx, cancel := context.WithCancel(context.Background())
	u := &Updater{
		cfg: cfg, api: "https://api.github.com", site: "https://github.com",
		client: newClient(), now: time.Now, health: 20 * time.Second,
		retryEvery: 3 * time.Second, stall: time.Minute, ctx: ctx, cancel: cancel,
	}
	for _, opt := range opts {
		opt(u)
	}
	if err := os.RemoveAll(u.scratch()); err != nil {
		slog.Warn("cannot remove an unfinished seedpipe download", "error", err)
	}
	return u
}

func (u *Updater) binDir() string  { return filepath.Join(u.cfg.DataDir, "seedpipe", "bin") }
func (u *Updater) scratch() string { return filepath.Join(u.binDir(), ".download") }

// Can reports whether this updater can replace the seedpipe Moviestracker
// runs: not one MT_SEEDPIPE_BIN names, nor where seedpipe has no build.
func (u *Updater) Can() bool {
	_, built := seedpipe.AssetName("0.0.0", runtime.GOOS, runtime.GOARCH)
	return built && !u.cfg.Launcher.Program().Override
}

// Cancel ends an update under way without waiting for it. Nothing starts
// afterwards.
func (u *Updater) Cancel() { u.cancel() }

// Close cancels an update and waits until it has cleaned up. Stop the
// launcher between Cancel and Close, so a rollback starts nothing.
func (u *Updater) Close() {
	u.cancel()
	u.mu.Lock()
	running := u.running
	u.mu.Unlock()
	if running == nil {
		return
	}
	select {
	case <-running:
	case <-time.After(15 * time.Second):
	}
}

// installed is the version in use, when known: what the running seedpipe says
// it is, since one put beside Moviestracker by hand is not always the version
// Moviestracker ships with.
func (u *Updater) installed() string {
	if st := u.cfg.Launcher.Status(); st.State == seedpipe.Running && st.Version != "" {
		return st.Version
	}
	return u.cfg.Launcher.Program().Version
}

// Status reports the update and what there is to install.
func (u *Updater) Status() Status {
	installed, missing := u.installed(), !u.cfg.Launcher.Available()
	u.mu.Lock()
	defer u.mu.Unlock()
	st := Status{Phase: u.phase, Error: u.errText, Installed: installed, Missing: missing, Target: u.target}
	if u.phase == Downloading {
		st.Downloaded, st.Total = u.downloaded.Load(), u.total
	}
	if u.newest != nil && (missing || u.newer(u.newest.version, installed)) {
		st.Newest, st.Notes = u.newest.version.String(), u.newest.notes
		bad, err := seedpipe.BadVersions(u.cfg.DataDir)
		st.Bad = err == nil && bad[st.Newest] != ""
	}
	return st
}

// newer reports whether v comes after installed, and after the program's own
// version, which the next start would prefer to v; an unknown version is
// taken as older.
func (u *Updater) newer(v seedpipe.Version, installed string) bool {
	for _, have := range []string{installed, u.cfg.Launcher.Program().Version} {
		if have, ok := seedpipe.ParseVersion(have); ok && !have.Less(v) {
			return false
		}
	}
	return true
}

// Start begins installing the newest release unless an update runs; it
// reports whether it started. It asks GitHub first when no release is known.
func (u *Updater) Start() bool {
	if !u.Can() {
		return false
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if (Status{Phase: u.phase}).Running() || u.ctx.Err() != nil {
		return false
	}
	u.phase, u.errText, u.total, u.target = Downloading, "", 0, ""
	u.downloaded.Store(0)
	u.running = make(chan struct{})
	go func(ended chan struct{}) {
		defer close(ended)
		err := u.update(u.ctx)
		u.mu.Lock()
		defer u.mu.Unlock()
		if err == nil {
			u.phase = Done
			return
		}
		slog.Error("seedpipe was not updated", "version", u.target, "error", err)
		u.phase, u.errText = Failed, ErrTextStart
		if f, ok := errors.AsType[failure](err); ok {
			u.errText = f.text
		}
	}(u.running)
	return true
}

// Dismiss forgets a finished update; a running or failed one stays.
func (u *Updater) Dismiss() {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.phase == Done {
		u.phase = Idle
	}
}

func (u *Updater) setPhase(p Phase) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.phase = p
}

// update downloads the newest release and switches to it.
func (u *Updater) update(ctx context.Context) error {
	if v := seedpipe.Pending(u.cfg.DataDir); v != "" {
		return failure{ErrTextRestartApp, errors.New("seedpipe " + v + " is still pending")}
	}
	first := !u.cfg.Launcher.Available()
	known := func() *release {
		u.mu.Lock()
		defer u.mu.Unlock()
		if u.newest == nil || (!first && !u.newer(u.newest.version, u.installed())) {
			return nil
		}
		return u.newest
	}
	rel := known()
	if rel == nil {
		if err := u.Refresh(ctx); err != nil {
			return failure{ErrTextCheck, err}
		}
		if rel = known(); rel == nil {
			return failure{ErrTextNoRelease, errors.New("no newer release")}
		}
	}
	version := rel.version.String()
	u.mu.Lock()
	u.target = version
	u.mu.Unlock()
	defer func() { _ = os.RemoveAll(u.scratch()) }()
	files, err := u.fetch(ctx, rel)
	if err != nil {
		if ctx.Err() != nil {
			return failure{ErrTextInterrupted, err}
		}
		return err
	}
	return u.install(ctx, version, files, first)
}

// install puts the unpacked files in place as version and runs them.
func (u *Updater) install(ctx context.Context, version, files string, first bool) error {
	dir := filepath.Join(u.binDir(), version)
	// An administrator who tries a bad version again wants it tried.
	if err := seedpipe.ClearBad(u.cfg.DataDir, version); err != nil {
		return failure{ErrTextArchive, err}
	}
	trial := !first || u.cfg.Managed()
	if trial {
		// Pending before it is complete: were Moviestracker to stop now, the
		// next start must not run it untried.
		if err := seedpipe.SetPending(u.cfg.DataDir, version); err != nil {
			return failure{ErrTextArchive, err}
		}
	}
	drop := func() {
		if err := os.RemoveAll(dir); err != nil {
			slog.Warn("cannot remove a seedpipe that was not kept", "path", dir, "error", err)
			// Without this file it is never run.
			if err := os.Remove(filepath.Join(dir, seedpipe.OKFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return // it stays pending, so it is not run either
			}
		}
		if err := seedpipe.ClearPending(u.cfg.DataDir); err != nil {
			slog.Warn("cannot clear the pending seedpipe version", "version", version, "error", err)
		}
	}
	program, err := place(ctx, files, dir, version)
	if err != nil {
		drop()
		return failure{ErrTextArchive, err}
	}
	if !trial {
		if err := u.cfg.Launcher.Use(program); err != nil {
			drop()
			return failure{ErrTextStart, err}
		}
		return nil
	}
	if ctx.Err() != nil {
		drop()
		return failure{ErrTextInterrupted, ctx.Err()}
	}
	u.setPhase(Starting)
	return u.try(ctx, program, first, drop)
}

// errCommit is a kept seedpipe that could not be recorded as such, which
// says nothing against the version.
var errCommit = errors.New("cannot record the new seedpipe")

// try switches to program and records the outcome.
func (u *Updater) try(ctx context.Context, program seedpipe.Program, first bool, drop func()) error {
	before := 0
	if u.cfg.Library != nil && !first {
		before, _ = u.library(ctx)
	}
	verify := func(ctx context.Context) error {
		if before == 0 {
			return nil
		}
		after, err := u.library(ctx)
		if err == nil && after == 0 {
			err = errors.New("the new seedpipe lost the torrents")
		}
		return err
	}
	commit := func() error {
		if err := seedpipe.ClearPending(u.cfg.DataDir); err != nil {
			return errors.Join(errCommit, err)
		}
		return nil
	}
	previous := u.cfg.Launcher.Program().Version
	err := u.cfg.Launcher.Switch(ctx, program, u.health, verify, commit)
	if err == nil {
		slog.Info("seedpipe was updated", "from", previous, "to", program.Version)
		u.tidy(program.Version, previous)
		return nil
	}
	if _, statErr := os.Stat(filepath.Join(u.cfg.DataDir, "seedpipe", "state.previous")); statErr == nil {
		// The state of before could not be put back: the version stays
		// pending, so the next start of Moviestracker does it.
		return failure{ErrTextRestartApp, err}
	}
	rolledBack := errors.Is(err, seedpipe.ErrRolledBack)
	if rolledBack && ctx.Err() == nil && !errors.Is(err, errCommit) {
		if badErr := seedpipe.MarkBad(u.cfg.DataDir, program.Version, err.Error()); badErr != nil {
			slog.Warn("cannot mark the seedpipe version bad", "version", program.Version, "error", badErr)
		}
	}
	drop()
	switch {
	case ctx.Err() != nil:
		return failure{ErrTextInterrupted, err}
	case rolledBack && first:
		return failure{ErrTextFirst, err}
	case rolledBack:
		return failure{ErrTextRolledBack, err}
	}
	return failure{ErrTextStart, err}
}

func (u *Updater) library(ctx context.Context) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return u.cfg.Library(ctx)
}

// tidy removes the downloads other than the versions given: the one that
// runs and the one before it, to go back to.
func (u *Updater) tidy(keep ...string) {
	entries, _ := os.ReadDir(u.binDir())
	for _, e := range entries {
		v, ok := seedpipe.ParseVersion(e.Name())
		if !ok || !e.IsDir() || v.String() != e.Name() || e.Name() == keep[0] || e.Name() == keep[1] {
			continue
		}
		if err := os.RemoveAll(filepath.Join(u.binDir(), e.Name())); err != nil {
			slog.Warn("cannot remove an old seedpipe", "version", e.Name(), "error", err)
		}
	}
}
