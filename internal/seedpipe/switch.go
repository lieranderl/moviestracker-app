package seedpipe

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"
)

// ErrRolledBack is wrapped by a Switch whose new version failed after the
// previous seedpipe was stopped: the previous one was put back with its
// state and runs again.
var ErrRolledBack = errors.New("seedpipe: the new version failed and the previous one runs again")

var errSwitchStopped = errors.New("seedpipe was stopped during the switch")

// Switch runs to in place of the seedpipe the launcher runs.
//
// The HLS worker of to must pass its check first; when it fails, nothing is
// stopped, unless the worker in use fails it too: then the computer lacks
// GStreamer, and to runs without HLS as the seedpipe before did. Then seedpipe stops, its state is copied to state.previous and to
// starts. It must keep running, as to.Version when that is known, for the
// whole health window, and then pass verify (when not nil). Then commit (when
// not nil) records that to is kept, such as by clearing its pending version,
// while the copy of the state still exists; only then is the copy removed. So
// a stop between the two leaves the copy an interrupted switch needs. When
// any of that fails, the previous seedpipe is put back with the state of before and
// started again, and the error wraps ErrRolledBack and the cause. When the
// state cannot be put back the previous seedpipe is not started, so it does
// not run on a damaged state; when it does not start, the error tells that
// too, and neither wraps ErrRolledBack. When the state cannot be copied, to
// is not tried: the previous seedpipe starts again and the error does not
// wrap ErrRolledBack either, as to did not fail.
//
// With no seedpipe before, there is none to put back: a failed to is dropped,
// the state is as before, and the error wraps ErrRolledBack.
//
// Start and Restart wait for a Switch under way. Stop ends it: the check,
// the health window and verify (through its context) stop, the previous
// version and its state are put back, and nothing is started again. A
// Switch while another is under way is refused.
func (l *Launcher) Switch(ctx context.Context, to Program, health time.Duration, verify func(context.Context) error, commit func() error) error {
	l.mu.Lock()
	if l.endSwitch != nil {
		l.mu.Unlock()
		return errors.New("a seedpipe switch is already under way")
	}
	ctx, end := context.WithCancel(ctx)
	l.endSwitch = end
	stops := l.stops
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		l.endSwitch = nil
		l.mu.Unlock()
		end()
	}()
	stopped := func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.stops != stops
	}

	// The check, which may take minutes, holds up no Stop. Once it passes,
	// to starts with its worker without checking it again.
	flag := ""
	if to.Worker != "" {
		checkCtx, cancel := context.WithTimeout(ctx, workerCheckTimeout)
		out, err := l.runWorkerCheck(checkCtx, to.Worker)
		cancel()
		switch {
		case stopped():
			return errSwitchStopped
		case err == nil:
			flag = "--web-hls=" + to.Worker
		case ctx.Err() == nil && !l.currentWorkerPasses(ctx):
			slog.Info("the HLS worker of the new seedpipe fails its check, as the one in use does; it runs without HLS")
		case out != "":
			return fmt.Errorf("the HLS worker of the new seedpipe fails its check: %s", lastLine(out))
		default:
			return fmt.Errorf("the HLS worker of the new seedpipe fails its check: %w", err)
		}
	}

	l.op.Lock()
	defer l.op.Unlock()
	// A Stop that came during the check has already stopped seedpipe.
	if stopped() {
		return errSwitchStopped
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	from := l.Program()
	if err := l.stop(); err != nil {
		return err
	}
	if err := snapshotState(l.cfg.Dir); err != nil {
		if stopped() {
			return errors.Join(errSwitchStopped, err)
		}
		if from.Binary == "" {
			return err
		}
		if startErr := l.start(context.WithoutCancel(ctx), ""); startErr != nil {
			return errors.Join(err, fmt.Errorf("the previous seedpipe did not start again: %w", startErr))
		}
		return err
	}
	l.mu.Lock()
	l.program, l.trial = to, true
	l.mu.Unlock()

	cause := l.start(ctx, flag)
	if cause == nil {
		cause = l.keepsRunning(ctx, health, to.Version)
	}
	if cause == nil && verify != nil {
		cause = verify(ctx)
	}
	if cause == nil && commit != nil {
		cause = commit()
	}
	l.mu.Lock()
	l.trial = false
	l.mu.Unlock()
	if cause == nil {
		// The copy is gone once to is kept: one left behind tells of a
		// switch that never ended (RecoverInterruptedSwitch).
		if err := os.RemoveAll(filepath.Join(l.cfg.Dir, "state.previous")); err != nil {
			slog.Warn("cannot remove the seedpipe state of before the switch", "error", err)
		}
		if l.cfg.OnSettled != nil {
			l.cfg.OnSettled(l.Endpoint())
		}
		return nil
	}
	return l.rollBack(ctx, from, cause, stopped)
}

// rollBack puts back the seedpipe from and the state of before a Switch
// that failed with cause, and starts it again unless Stop has come.
func (l *Launcher) rollBack(ctx context.Context, from Program, cause error, stopped func() bool) error {
	_ = l.stop()
	l.mu.Lock()
	l.program = from
	l.mu.Unlock()
	if err := restoreState(l.cfg.Dir); err != nil {
		return errors.Join(cause, err)
	}
	if stopped() {
		return errors.Join(errSwitchStopped, cause)
	}
	if from.Binary == "" {
		return fmt.Errorf("%w: %w", ErrRolledBack, cause)
	}
	// The caller's context may be what ended the switch.
	if err := l.start(context.WithoutCancel(ctx), ""); err != nil {
		return errors.Join(cause, fmt.Errorf("the previous seedpipe did not start again: %w", err))
	}
	return fmt.Errorf("%w: %w", ErrRolledBack, cause)
}

// currentWorkerPasses reports whether the HLS worker in use passes its
// check: false without one.
func (l *Launcher) currentWorkerPasses(ctx context.Context) bool {
	worker := l.Program().Worker
	if worker == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, workerCheckTimeout)
	defer cancel()
	_, err := l.runWorkerCheck(ctx, worker)
	return err == nil
}

// keepsRunning watches seedpipe for window and fails as soon as it stops
// running, has been restarted, or answers as another version than version
// (when that is known).
func (l *Launcher) keepsRunning(ctx context.Context, window time.Duration, version string) error {
	check := func() error {
		st := l.Status()
		switch {
		case st.State != Running || st.Restarts != 0:
			if st.LastError != "" {
				return fmt.Errorf("the new seedpipe did not keep running: %s", st.LastError)
			}
			return fmt.Errorf("the new seedpipe did not keep running: it is %s", st.State)
		case version != "" && st.Version != version:
			return fmt.Errorf("the new seedpipe answers as version %q, not %s", st.Version, version)
		}
		return nil
	}
	end := time.NewTimer(window)
	defer end.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if err := check(); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-end.C:
			return check()
		case <-tick.C:
		}
	}
}

// snapshotState copies the state of the seedpipe in dir to state.previous,
// in place of an older copy. Without a state there is no copy either.
func snapshotState(dir string) error {
	state, previous := filepath.Join(dir, "state"), filepath.Join(dir, "state.previous")
	if err := os.RemoveAll(previous); err != nil {
		return fmt.Errorf("remove the older copy of the seedpipe state: %w", err)
	}
	if _, err := os.Stat(state); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err := copyDir(state, previous); err != nil {
		return fmt.Errorf("copy the seedpipe state: %w", err)
	}
	return nil
}

// RecoverInterruptedSwitch puts back the seedpipe state of before a Switch
// that never ended, Moviestracker having stopped during it, so the previous
// version does not run on a state the new one may have changed. dir is the
// launcher's Dir. Call it before seedpipe starts, and only when the version
// switched to is still pending: a Switch that ended leaves no copy.
func RecoverInterruptedSwitch(dir string) error {
	if _, err := os.Stat(filepath.Join(dir, "state.previous")); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return restoreState(dir)
}

// restoreState puts back the state copied by snapshotState, and then removes
// the copy.
func restoreState(dir string) error {
	state, previous := filepath.Join(dir, "state"), filepath.Join(dir, "state.previous")
	// Checked first, so a damaged copy leaves the state as it is. A copy
	// that is not a folder is damaged: copying from it fails on some
	// systems and copies nothing on others (Windows).
	info, err := os.Stat(previous)
	switch {
	case err == nil && !info.IsDir():
		return fmt.Errorf("the copy of the seedpipe state is damaged: %s is not a folder", previous)
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("read the copy of the seedpipe state: %w", err)
	}
	if err := os.RemoveAll(state); err != nil {
		return fmt.Errorf("remove the seedpipe state of the new version: %w", err)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err := copyDir(previous, state); err != nil {
		return fmt.Errorf("put back the seedpipe state: %w", err)
	}
	if err := os.RemoveAll(previous); err != nil {
		return fmt.Errorf("remove the copy of the seedpipe state: %w", err)
	}
	return nil
}

// copyDir copies the folder from to the new folder to, which appears whole
// or not at all.
func copyDir(from, to string) error {
	partial := to + ".partial"
	if err := os.RemoveAll(partial); err != nil {
		return err
	}
	if err := os.CopyFS(partial, os.DirFS(from)); err != nil {
		_ = os.RemoveAll(partial)
		return err
	}
	if err := os.Chmod(partial, 0o700); err != nil { // #nosec G302 -- a folder: the user must be able to enter it
		_ = os.RemoveAll(partial)
		return err
	}
	if err := os.Rename(partial, to); err != nil {
		_ = os.RemoveAll(partial)
		return err
	}
	return nil
}
