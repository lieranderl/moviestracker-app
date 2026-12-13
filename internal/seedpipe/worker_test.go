package seedpipe_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
)

// The worker's own check does not ask for every plugin it converts with, so
// this runs the real one, MT_TEST_HLS_WORKER, on an MKV (H.264, AC3, text
// subtitles) with the GStreamer the app downloaded into MT_TEST_GSTREAMER.
// The Windows end-to-end test sets both; elsewhere it is skipped.
func TestTheRealHLSWorkerConvertsAndSeeksWithTheDownloadedGStreamer(t *testing.T) {
	worker, gst := os.Getenv("MT_TEST_HLS_WORKER"), os.Getenv("MT_TEST_GSTREAMER")
	if worker == "" || gst == "" {
		t.Skip("set MT_TEST_HLS_WORKER and MT_TEST_GSTREAMER to run the real worker")
	}
	env := seedpipe.GStreamerEnv(gst, os.Getenv)
	if env == nil {
		t.Fatalf("no GStreamer in %s", gst)
	}
	film, err := os.ReadFile(filepath.Join("testdata", "film.mkv"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "film.mkv", time.Time{}, bytes.NewReader(film))
	}))
	t.Cleanup(srv.Close)

	// The first run also waits for GStreamer to scan its plugins.
	limits := map[string]time.Duration{"0": 3 * time.Minute, "8000": 20 * time.Second}
	for _, start := range []string{"0", "8000"} {
		attempts := 6
		t.Run("from "+start+" ms", func(t *testing.T) {
			for {
				out, ok := convert(t, worker, env, srv.URL+"/film.mkv", start, limits[start])
				// What hlssink2 says without a plugin it writes through.
				if strings.Contains(out, "GObject-CRITICAL") {
					t.Fatalf("GStreamer lacks a plugin the worker uses:\n%s", out)
				}
				if ok {
					return
				}
				// A seek sometimes fails in GStreamer's splitmuxsink,
				// whatever plugins there are: not what this test is about.
				if attempts--; attempts > 0 && start != "0" {
					continue
				}
				t.Fatalf("no film came out; the worker said:\n%s", out)
			}
		})
	}
}

// convert runs the worker on film until it has written two segments, which
// show that it goes on, or for up to limit, and returns what it said. It
// converts at the film's pace.
func convert(t *testing.T, worker string, env []string, film, start string, limit time.Duration) (string, bool) {
	t.Helper()
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cmd := exec.CommandContext(ctx, worker, film, start) // #nosec G204 G702 -- the program under test
	cmd.Dir, cmd.Env = dir, append(os.Environ(), env...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	segments := func() int {
		playlist, _ := os.ReadFile(filepath.Join(dir, "index.m3u8")) // #nosec G304 -- the test's temporary directory
		return strings.Count(string(playlist), "#EXTINF")
	}
	deadline := time.After(limit)
	for running := true; running && segments() < 2; {
		select {
		case <-exited:
			running = false
		case <-deadline:
			running = false
		case <-time.After(100 * time.Millisecond):
		}
	}
	cancel()
	<-exited
	return out.String(), segments() >= 2
}
