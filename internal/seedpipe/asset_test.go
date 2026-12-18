package seedpipe_test

import (
	"testing"

	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
)

func TestEachPlatformGetsItsOwnHLSArchive(t *testing.T) {
	for _, tc := range []struct{ goos, goarch, want string }{
		{"darwin", "arm64", "seedpipe-1.2.0-macos-universal-hls.tar.gz"},
		{"darwin", "amd64", "seedpipe-1.2.0-macos-universal-hls.tar.gz"},
		{"linux", "amd64", "seedpipe-1.2.0-linux-x86_64-hls.tar.gz"},
		{"linux", "arm64", "seedpipe-1.2.0-linux-aarch64-hls.tar.gz"},
		{"windows", "amd64", "seedpipe-1.2.0-windows-x86_64-hls.zip"},
		{"windows", "arm64", "seedpipe-1.2.0-windows-arm64-hls.zip"},
	} {
		got, ok := seedpipe.AssetName("1.2.0", tc.goos, tc.goarch)
		if !ok || got != tc.want {
			t.Errorf("AssetName(1.2.0, %s, %s) = %q, %v; want %q", tc.goos, tc.goarch, got, ok, tc.want)
		}
	}
	for _, p := range [][2]string{{"linux", "386"}, {"windows", "386"}, {"freebsd", "amd64"}, {"linux", "riscv64"}} {
		if got, ok := seedpipe.AssetName("1.2.0", p[0], p[1]); ok {
			t.Errorf("AssetName(1.2.0, %s, %s) = %q; want no seedpipe build", p[0], p[1], got)
		}
	}
}

func TestTheLockListsTheArchiveOfEverySupportedPlatform(t *testing.T) {
	lock := seedpipe.Bundled()
	for _, p := range [][2]string{{"darwin", "arm64"}, {"linux", "amd64"}, {"linux", "arm64"}, {"windows", "amd64"}, {"windows", "arm64"}} {
		name, ok := seedpipe.AssetName(lock.Version, p[0], p[1])
		if !ok {
			t.Errorf("no seedpipe archive for %s/%s", p[0], p[1])
			continue
		}
		if _, pinned := lock.Archives[name]; !pinned {
			t.Errorf("seedpipe.lock pins no SHA-256 for %s (%s/%s)", name, p[0], p[1])
		}
	}
}
