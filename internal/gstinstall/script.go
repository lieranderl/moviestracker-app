package gstinstall

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// script installs GStreamer with the macOS app's install-gstreamer.sh, which
// unpacks the official installer package.
type script struct {
	path, root string

	mu   sync.Mutex
	seen bool // the download has appeared: once gone, it is unpacking
}

// pinned asks the script which version it installs and its size.
func (s *script) pinned() (string, int64) {
	out := func(arg string) string {
		b, err := exec.Command(s.path, arg).Output() // #nosec G204 -- Moviestracker's own install script
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(b))
	}
	size, _ := strconv.ParseInt(out("--size"), 10, 64)
	return out("--version"), size
}

func (s *script) from() (string, int64) { return "gstreamer.freedesktop.org", 350 << 20 }

func (s *script) begin() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = false
}

func (s *script) progress(total int64) (Phase, int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	info, err := os.Stat(filepath.Join(s.root, ".download", "gstreamer.pkg"))
	_, unpacking := os.Stat(filepath.Join(s.root, ".download", "x"))
	switch {
	case unpacking == nil:
		return Installing, 0
	case err != nil && !s.seen:
		return Downloading, 0 // not started writing yet
	case err != nil || (total > 0 && info.Size() >= total):
		return Installing, 0 // the script removes the download once unpacked
	}
	s.seen = true
	return Downloading, info.Size()
}

func (s *script) install(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, s.path, s.root) // #nosec G204 -- Moviestracker's own install script
	stopsWithItsChildren(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		if msg := lastLine(stderr.String()); msg != "" {
			return errors.New(strings.TrimPrefix(msg, "install-gstreamer: "))
		}
	}
	return err
}

// tidy has nothing to do: the script removes older versions.
func (s *script) tidy() {}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}
