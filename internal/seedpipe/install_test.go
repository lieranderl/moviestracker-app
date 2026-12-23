package seedpipe_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
)

// empty is a launcher without a seedpipe, its data in a new folder.
func empty(t *testing.T, change ...func(*seedpipe.LaunchConfig)) *seedpipe.Launcher {
	t.Helper()
	cfg := seedpipe.LaunchConfig{Dir: t.TempDir(), Port: freePort(t), Env: []string{fakeEnv + "=1"}, MinBackoff: 10 * time.Millisecond, MaxBackoff: 50 * time.Millisecond}
	for _, c := range change {
		c(&cfg)
	}
	l := seedpipe.NewLauncher(cfg)
	t.Cleanup(func() { _ = l.Stop() })
	return l
}

func TestAFirstSeedpipeIsInstalledWhereThereWasNone(t *testing.T) {
	l := empty(t)
	if l.Available() {
		t.Fatal("a launcher without a program has a seedpipe to run")
	}
	next := versioned(t, t.TempDir(), "1.1.0")
	if err := l.Switch(t.Context(), next, 100*time.Millisecond, nil, nil); err != nil {
		t.Fatalf("switch: %v", err)
	}
	runs(t, l, next)
	if !l.Available() {
		t.Error("the seedpipe installed is not there to run")
	}
}

func TestAFirstSeedpipeThatFailsLeavesNone(t *testing.T) {
	l := empty(t)
	err := l.Switch(t.Context(), versioned(t, t.TempDir(), "1.1.0", crashMark), time.Second, nil, nil)
	if !errors.Is(err, seedpipe.ErrRolledBack) {
		t.Fatalf("switch to a crashing seedpipe: %v, want it rolled back", err)
	}
	if l.Available() || l.Status().State != seedpipe.Stopped {
		t.Errorf("after the failed install: program %+v, %+v; want none", l.Program(), l.Status())
	}
}

// Without GStreamer no worker passes its check, which must not keep seedpipe
// from being updated.
func TestASwitchGoesOnWhenNeitherWorkerPassesItsCheck(t *testing.T) {
	root := t.TempDir()
	old, next := versioned(t, root, "1.0.0", badWorkerMark), versioned(t, root, "1.1.0", badWorkerMark)
	l := startProgram(t, t.TempDir(), old)
	if err := l.Switch(t.Context(), next, 100*time.Millisecond, nil, nil); err != nil {
		t.Fatalf("switch without GStreamer: %v", err)
	}
	runs(t, l, next)
}

func TestASeedpipeOnTrialIsSettledOnlyOnceKept(t *testing.T) {
	var settled atomic.Int32
	l := empty(t, func(c *seedpipe.LaunchConfig) {
		c.OnSettled = func(string, string) { settled.Add(1) }
	})
	root := t.TempDir()
	verify := func(context.Context) error {
		if n := settled.Load(); n != 0 {
			t.Errorf("settled %d times while on trial", n)
		}
		return nil
	}
	if err := l.Switch(t.Context(), versioned(t, root, "1.1.0"), 50*time.Millisecond, verify, nil); err != nil {
		t.Fatal(err)
	}
	if n := settled.Load(); n != 1 {
		t.Errorf("settled %d times after the switch, want once", n)
	}
	if err := l.Restart(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := settled.Load(); n != 2 {
		t.Errorf("settled %d times after a restart, want twice", n)
	}
}

func TestAStoppedLauncherTakesAProgramWithoutRunningIt(t *testing.T) {
	l := empty(t)
	p := versioned(t, t.TempDir(), "1.1.0")
	if err := l.Use(p); err != nil {
		t.Fatal(err)
	}
	if !l.Available() || l.Status().State != seedpipe.Stopped {
		t.Fatalf("program %+v, %+v; want it there and stopped", l.Program(), l.Status())
	}
	if err := l.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	runs(t, l, p)
	if err := l.Use(p); err == nil {
		t.Error("the program of a running seedpipe was replaced")
	}
}
