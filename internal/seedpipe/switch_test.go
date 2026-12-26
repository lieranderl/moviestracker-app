package seedpipe_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
)

// Markers that make the stand-in beside them misbehave.
const (
	crashMark      = "crash"      // seedpipe exits soon after it answers
	badWorkerMark  = "badworker"  // the HLS worker fails its check
	slowWorkerMark = "slowworker" // the HLS worker's check takes as long as the file says
)

// versioned puts the stand-in seedpipe and HLS worker into root/version,
// with the given markers beside them. The stand-in reports the name of its
// folder as its version.
func versioned(t *testing.T, root, version string, marks ...string) seedpipe.Program {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, version)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := seedpipe.Program{
		Binary:  filepath.Join(dir, exe("seedpipe")),
		Worker:  filepath.Join(dir, exe("seedpipe-hls-worker")),
		Version: version,
	}
	for _, path := range []string{p.Binary, p.Worker} {
		linkOrCopy(t, self, path)
	}
	for _, m := range marks {
		if err := os.WriteFile(filepath.Join(dir, m), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

// linkOrCopy links to to from, or copies it. Windows refuses to remove a
// link to a program still running, as this test binary is, so it copies.
func linkOrCopy(t *testing.T, from, to string) {
	t.Helper()
	if runtime.GOOS != "windows" && os.Link(from, to) == nil {
		return
	}
	src, err := os.Open(from) // #nosec G304 -- this test binary
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = src.Close() }()
	dst, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700) // #nosec G302 G304 -- a program in the test's temporary directory
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		t.Fatal(err)
	}
	if err := dst.Close(); err != nil {
		t.Fatal(err)
	}
}

// slowCheck makes the HLS worker of p take d over its check.
func slowCheck(t *testing.T, p seedpipe.Program, d time.Duration) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(filepath.Dir(p.Worker), slowWorkerMark), []byte(d.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

// startProgram starts a launcher of p in dir, its config changed by adjust.
func startProgram(t *testing.T, dir string, p seedpipe.Program, adjust ...func(*seedpipe.LaunchConfig)) *seedpipe.Launcher {
	t.Helper()
	cfg := seedpipe.LaunchConfig{
		Binary: p.Binary, HLSWorker: p.Worker, Version: p.Version,
		Dir: dir, Port: freePort(t), Env: []string{fakeEnv + "=1"},
		ReadyTimeout: 10 * time.Second, MinBackoff: 20 * time.Millisecond, MaxBackoff: 200 * time.Millisecond,
	}
	for _, a := range adjust {
		a(&cfg)
	}
	l := seedpipe.NewLauncher(cfg)
	t.Cleanup(func() { _ = l.Stop() })
	if err := l.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	return l
}

// runs reports whether l runs p, answering as p's version.
func runs(t *testing.T, l *seedpipe.Launcher, p seedpipe.Program) {
	t.Helper()
	if got := l.Program(); got.Binary != p.Binary || got.Worker != p.Worker || got.Version != p.Version {
		t.Errorf("program = %+v, want %+v", got, p)
	}
	if st := l.Status(); st.State != seedpipe.Running || st.Version != p.Version {
		t.Errorf("status = %+v, want %s running", st, p.Version)
	}
}

func TestSwitchingSeedpipeRunsTheNewVersionWithItsWorker(t *testing.T) {
	root := t.TempDir()
	old, next := versioned(t, root, "1.0.0"), versioned(t, root, "1.1.0")
	l := startProgram(t, t.TempDir(), old)
	if err := l.Switch(t.Context(), next, 300*time.Millisecond, nil, nil); err != nil {
		t.Fatalf("switch: %v", err)
	}
	runs(t, l, next)
}

func TestASeedpipeThatCrashesAfterTheSwitchIsRolledBack(t *testing.T) {
	root := t.TempDir()
	old, next := versioned(t, root, "1.0.0"), versioned(t, root, "1.1.0", crashMark)
	l := startProgram(t, t.TempDir(), old)
	err := l.Switch(t.Context(), next, time.Second, nil, nil)
	if !errors.Is(err, seedpipe.ErrRolledBack) {
		t.Fatalf("switch to a crashing seedpipe: %v, want it rolled back", err)
	}
	runs(t, l, old)
	if st := l.Status(); st.Restarts != 0 {
		t.Errorf("the previous seedpipe runs with %d restarts", st.Restarts)
	}
}

// previousGone reports whether the copy of the state in dir is gone.
func previousGone(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, "state.previous")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the copy of the state is left after the switch: %v", err)
	}
}

func TestASwitchThatEndsLeavesNoCopyOfTheState(t *testing.T) {
	root := t.TempDir()
	old, next, broken := versioned(t, root, "1.0.0"), versioned(t, root, "1.1.0"), versioned(t, root, "1.2.0", crashMark)
	dir := t.TempDir()
	l := startProgram(t, dir, old)
	if err := os.MkdirAll(filepath.Join(dir, "state"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := l.Switch(t.Context(), next, 100*time.Millisecond, nil, nil); err != nil {
		t.Fatalf("switch: %v", err)
	}
	previousGone(t, dir)
	if err := l.Switch(t.Context(), broken, time.Second, nil, nil); !errors.Is(err, seedpipe.ErrRolledBack) {
		t.Fatalf("switch to a crashing seedpipe: %v, want it rolled back", err)
	}
	previousGone(t, dir)
}

func TestAFailedVerifyRollsBackAndRestoresTheState(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	old, next := versioned(t, root, "1.0.0"), versioned(t, root, "1.1.0")
	l := startProgram(t, dir, old)
	state := filepath.Join(dir, "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "torrents.db"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	refused := errors.New("the new seedpipe lost the library")
	verify := func(context.Context) error {
		// The new version migrates the state before it is found wanting.
		if err := os.WriteFile(filepath.Join(state, "torrents.db"), []byte("migrated"), 0o600); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(state, "new.db"), nil, 0o600); err != nil {
			return err
		}
		return refused
	}
	err := l.Switch(t.Context(), next, 100*time.Millisecond, verify, nil)
	if !errors.Is(err, seedpipe.ErrRolledBack) || !errors.Is(err, refused) {
		t.Fatalf("switch = %v, want it rolled back because of the verify", err)
	}
	runs(t, l, old)
	if db, err := os.ReadFile(filepath.Join(state, "torrents.db")); err != nil || string(db) != "old" { // #nosec G304 -- the test's temporary directory
		t.Errorf("state after the rollback = %q, %v, want the state from before the switch", db, err)
	}
	if _, err := os.Stat(filepath.Join(state, "new.db")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a file the new version wrote survived the rollback: %v", err)
	}
}

func TestABrokenWorkerStopsTheSwitchBeforeAnythingStops(t *testing.T) {
	root := t.TempDir()
	old, next := versioned(t, root, "1.0.0"), versioned(t, root, "1.1.0", badWorkerMark)
	l := startProgram(t, t.TempDir(), old)
	pid := l.Status().PID
	err := l.Switch(t.Context(), next, 300*time.Millisecond, nil, nil)
	if err == nil || errors.Is(err, seedpipe.ErrRolledBack) {
		t.Fatalf("switch to a broken worker = %v, want it refused before a rollback was needed", err)
	}
	runs(t, l, old)
	if st := l.Status(); st.PID != pid {
		t.Errorf("seedpipe was restarted (pid %d, was %d)", st.PID, pid)
	}
}

func TestARestartWaitsForASwitch(t *testing.T) {
	root := t.TempDir()
	old, next := versioned(t, root, "1.0.0"), versioned(t, root, "1.1.0")
	l := startProgram(t, t.TempDir(), old)
	switched := make(chan error, 1)
	go func() { switched <- l.Switch(context.Background(), next, 500*time.Millisecond, nil, nil) }()
	for deadline := time.Now().Add(10 * time.Second); l.Program().Version != next.Version; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the switch did not begin")
		}
	}
	if err := l.Restart(t.Context()); err != nil {
		t.Fatalf("restart: %v", err)
	}
	// A restart in the middle of the switch would have rolled it back.
	if err := receive(t, switched); err != nil {
		t.Fatalf("switch: %v", err)
	}
	runs(t, l, next)
}

// receive waits for the result of a Switch.
func receive(t *testing.T, switched <-chan error) error {
	t.Helper()
	select {
	case err := <-switched:
		return err
	case <-time.After(30 * time.Second):
		t.Fatal("the switch did not end")
		return nil
	}
}

// stopsWithin calls l.Stop and fails unless it returns within d.
func stopsWithin(t *testing.T, l *seedpipe.Launcher, d time.Duration) {
	t.Helper()
	stopped := make(chan error, 1)
	go func() { stopped <- l.Stop() }()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("stop: %v", err)
		}
	case <-time.After(d):
		t.Fatalf("stop did not return within %s", d)
	}
}

// stoppedForGood reports whether nothing of l runs, or answers at url.
func stoppedForGood(t *testing.T, l *seedpipe.Launcher, url, token string) {
	t.Helper()
	// Long enough for a switch that went on after Stop to start seedpipe.
	time.Sleep(500 * time.Millisecond)
	if st := l.Status(); st.State != seedpipe.Stopped || st.PID != 0 {
		t.Errorf("status after stop = %+v, want stopped", st)
	}
	if code := statusCode(url, token); code != 0 {
		t.Errorf("a seedpipe still answers at %s after stop (%d)", url, code)
	}
}

func TestAStopDuringTheWorkerCheckOfASwitchLeavesSeedpipeStopped(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	old, next := versioned(t, root, "1.0.0"), versioned(t, root, "1.1.0")
	slowCheck(t, next, 2*time.Second)
	l := startProgram(t, dir, old)
	url, token := l.Endpoint()
	switched := make(chan error, 1)
	go func() { switched <- l.Switch(context.Background(), next, 100*time.Millisecond, nil, nil) }()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "checking")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the switch did not check the new worker")
		}
	}
	stopsWithin(t, l, 10*time.Second)
	if err := receive(t, switched); err == nil {
		t.Error("the switch succeeded although seedpipe was stopped")
	}
	stoppedForGood(t, l, url, token)
}

func TestAStopDuringTheHealthWindowOfASwitchEndsItAtOnce(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	old, next := versioned(t, root, "1.0.0"), versioned(t, root, "1.1.0")
	l := startProgram(t, dir, old)
	switched := make(chan error, 1)
	go func() { switched <- l.Switch(context.Background(), next, time.Minute, nil, nil) }()
	for deadline := time.Now().Add(10 * time.Second); l.Program().Version != next.Version || l.Status().State != seedpipe.Running; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the new seedpipe did not start")
		}
	}
	url, token := l.Endpoint()
	stopsWithin(t, l, 10*time.Second)
	if err := receive(t, switched); err == nil {
		t.Error("the switch succeeded although seedpipe was stopped")
	}
	stoppedForGood(t, l, url, token)
	if got := l.Program(); got.Version != old.Version {
		t.Errorf("the next start runs %+v, want the previous version %s", got, old.Version)
	}
}

// Stop may come just as seedpipe answers: the process is gone then, and the
// status must not go on naming it.
func TestAStopAsSeedpipeAnswersLeavesNoProcessInTheStatus(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	var l *seedpipe.Launcher
	stopped := make(chan error, 1)
	l = seedpipe.NewLauncher(seedpipe.LaunchConfig{
		Binary: versioned(t, root, "1.0.0").Binary, Dir: dir, Port: freePort(t), Env: []string{fakeEnv + "=1"}, ReadyTimeout: 10 * time.Second,
		OnReady: func(string, string) {
			go func() { stopped <- l.Stop() }()
			time.Sleep(200 * time.Millisecond) // Stop is under way before Start goes on
		},
	})
	if err := l.Start(t.Context()); err == nil {
		t.Error("Start succeeded although seedpipe was stopped")
	}
	if err := receive(t, stopped); err != nil {
		t.Errorf("stop: %v", err)
	}
	if st := l.Status(); st.State != seedpipe.Stopped || st.PID != 0 {
		t.Errorf("status after stop = %+v, want stopped without a process", st)
	}
}

func TestASwitchStartsTheNewSeedpipeWithTheWorkerItChecked(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	old, next := versioned(t, root, "1.0.0"), versioned(t, root, "1.1.0")
	slowCheck(t, next, 300*time.Millisecond)
	l := startProgram(t, dir, old, func(c *seedpipe.LaunchConfig) { c.WorkerWait = 50 * time.Millisecond })
	switched := make(chan error, 1)
	go func() { switched <- l.Switch(context.Background(), next, time.Second, nil, nil) }()
	// Every process the new version runs as, while the switch goes on.
	pids := map[int]bool{}
	for {
		select {
		case err := <-switched:
			if err != nil {
				t.Fatalf("switch: %v", err)
			}
			runs(t, l, next)
			if len(pids) != 1 {
				t.Errorf("the new seedpipe ran as %d processes during the switch, want 1", len(pids))
			}
			args, err := os.ReadFile(filepath.Join(dir, "args")) // #nosec G304 -- the test's temporary directory
			if err != nil || !strings.Contains(string(args), "--web-hls="+next.Worker) {
				t.Errorf("the new seedpipe runs with %q, want its HLS worker", args)
			}
			return
		case <-time.After(time.Millisecond):
		}
		if st := l.Status(); l.Program().Version == next.Version && st.State == seedpipe.Running && st.PID != 0 {
			pids[st.PID] = true
		}
	}
}

func TestASeedpipeAnsweringAsAnotherVersionIsRolledBack(t *testing.T) {
	root := t.TempDir()
	old, next := versioned(t, root, "1.0.0"), versioned(t, root, "1.1.0")
	next.Version = "1.2.0" // a folder holding another version than it is named for
	l := startProgram(t, t.TempDir(), old)
	err := l.Switch(t.Context(), next, 300*time.Millisecond, nil, nil)
	if !errors.Is(err, seedpipe.ErrRolledBack) {
		t.Fatalf("switch to a mislabelled seedpipe = %v, want it rolled back", err)
	}
	runs(t, l, old)
}

func TestAStateThatCannotBePutBackLeavesSeedpipeStopped(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	old, next := versioned(t, root, "1.0.0"), versioned(t, root, "1.1.0")
	l := startProgram(t, dir, old)
	if err := os.MkdirAll(filepath.Join(dir, "state"), 0o700); err != nil {
		t.Fatal(err)
	}
	refused := errors.New("the new seedpipe lost the library")
	verify := func(context.Context) error {
		// The copy of the state is damaged meanwhile.
		previous := filepath.Join(dir, "state.previous")
		if err := os.RemoveAll(previous); err != nil {
			return err
		}
		if err := os.WriteFile(previous, nil, 0o600); err != nil {
			return err
		}
		return refused
	}
	err := l.Switch(t.Context(), next, 100*time.Millisecond, verify, nil)
	if err == nil || errors.Is(err, seedpipe.ErrRolledBack) || !errors.Is(err, refused) {
		t.Fatalf("switch = %v, want it failed without a rollback", err)
	}
	if st := l.Status(); st.State != seedpipe.Stopped {
		t.Errorf("status = %+v, want no seedpipe running on a damaged state", st)
	}
	if got := l.Program(); got.Version != old.Version {
		t.Errorf("the next start runs %+v, want the previous version %s", got, old.Version)
	}
}

// The caller commits the switch (clears its pending version) while the copy
// of the state of before still exists, so a stop between the two never
// leaves the new state without the copy that an interrupted switch needs.
func TestTheSwitchIsCommittedWhileTheCopyOfTheStateStillExists(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	old, next := versioned(t, root, "1.0.0"), versioned(t, root, "1.1.0")
	l := startProgram(t, dir, old)
	if err := os.MkdirAll(filepath.Join(dir, "state"), 0o700); err != nil {
		t.Fatal(err)
	}
	committed := false
	commit := func() error {
		if _, err := os.Stat(filepath.Join(dir, "state.previous")); err != nil {
			t.Errorf("committed without the copy of the state: %v", err)
		}
		committed = true
		return nil
	}
	if err := l.Switch(t.Context(), next, 100*time.Millisecond, nil, commit); err != nil {
		t.Fatalf("switch: %v", err)
	}
	if !committed {
		t.Error("the switch was never committed")
	}
	if _, err := os.Stat(filepath.Join(dir, "state.previous")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the copy of the state outlives the commit: %v", err)
	}
	runs(t, l, next)
}

func TestASwitchThatCannotBeCommittedIsRolledBack(t *testing.T) {
	root := t.TempDir()
	old, next := versioned(t, root, "1.0.0"), versioned(t, root, "1.1.0")
	l := startProgram(t, t.TempDir(), old)
	refused := errors.New("cannot clear the pending version")
	err := l.Switch(t.Context(), next, 100*time.Millisecond, nil, func() error { return refused })
	if !errors.Is(err, seedpipe.ErrRolledBack) || !errors.Is(err, refused) {
		t.Fatalf("switch = %v, want a rollback for %v", err, refused)
	}
	runs(t, l, old)
}
