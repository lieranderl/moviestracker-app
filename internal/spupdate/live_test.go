package spupdate_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/childproc"
	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
	"github.com/lieranderl/moviestracker-app/internal/spupdate"
)

// TestTheNewestRealSeedpipeInstalls downloads the newest seedpipe release
// this Moviestracker would offer into SPUPDATE_LIVE_DIR and runs it, in place
// of the seedpipe at SPUPDATE_LIVE_FROM when that is set (its version in
// SPUPDATE_LIVE_VERSION). The weekly seedpipe workflow then checks it with
// the engine's contract test; its path goes to SPUPDATE_LIVE_DIR/binary.
// SPUPDATE_LIVE_TOKEN, when set, signs in to GitHub's API.
func TestTheNewestRealSeedpipeInstalls(t *testing.T) {
	dir := os.Getenv("SPUPDATE_LIVE_DIR")
	if dir == "" {
		t.Skip("set SPUPDATE_LIVE_DIR to install the newest seedpipe from GitHub into it")
	}
	// Not left in the environment: the programs started below inherit it.
	token := os.Getenv("SPUPDATE_LIVE_TOKEN")
	if err := os.Unsetenv("SPUPDATE_LIVE_TOKEN"); err != nil {
		t.Fatal(err)
	}
	port, err := childproc.AnyPort()
	if err != nil {
		t.Fatal(err)
	}
	cfg := seedpipe.LaunchConfig{Dir: filepath.Join(dir, "seedpipe"), Port: port}
	if from := os.Getenv("SPUPDATE_LIVE_FROM"); from != "" {
		cfg.Binary, cfg.HLSWorker, cfg.Version = from, seedpipe.FindWorker(from), os.Getenv("SPUPDATE_LIVE_VERSION")
	}
	l := seedpipe.NewLauncher(cfg)
	t.Cleanup(func() { _ = l.Stop() })
	if cfg.Binary != "" {
		if err := l.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	u := spupdate.New(spupdate.Config{
		DataDir: dir, Launcher: l, Managed: func() bool { return true },
		Library: func(ctx context.Context) (int, error) {
			list, err := seedpipe.NewEngine(l.Endpoint()).List(ctx)
			return len(list), err
		},
	}, spupdate.WithTrial(5*time.Second), spupdate.WithToken(token))
	t.Cleanup(u.Close)
	if err := u.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	offered := u.Status().Newest
	if offered == "" {
		t.Fatalf("GitHub has no seedpipe release that works with this Moviestracker: %+v", u.Status())
	}
	u.Start()
	for u.Status().Running() {
		if t.Context().Err() != nil {
			t.Fatal(t.Context().Err())
		}
		time.Sleep(50 * time.Millisecond)
	}
	if st := u.Status(); st.Phase != spupdate.Done || l.Status().Version != offered {
		t.Fatalf("update = %+v, seedpipe = %+v, want %s running", st, l.Status(), offered)
	}
	program := l.Program()
	out, err := exec.CommandContext(t.Context(), program.Binary, "--version").CombinedOutput() // #nosec G204 -- the seedpipe just installed
	t.Logf("%s: %s (%v)", offered, out, err)
	if err := os.WriteFile(filepath.Join(dir, "binary"), []byte(program.Binary), 0o600); err != nil { // #nosec G703 -- a folder the person running this names
		t.Fatal(err)
	}
}
