package seedpipe

import (
	_ "embed"
	"strings"
)

// Lock is a seedpipe release: its version and the SHA-256 of each archive,
// as the release's SHA256SUMS publishes them.
type Lock struct {
	Version  string
	Archives map[string]string // archive name -> SHA-256 (hex)
}

//go:embed seedpipe.lock
var bundledLock string

// Bundled is the seedpipe release Moviestracker is tested with and ships, as
// seedpipe.lock pins it.
func Bundled() Lock {
	lock := Lock{Archives: map[string]string{}}
	for line := range strings.Lines(bundledLock) {
		f := strings.Fields(line)
		switch {
		case len(f) != 2 || strings.HasPrefix(f[0], "#"):
		case f[0] == "version":
			lock.Version = f[1]
		default:
			lock.Archives[f[0]] = f[1]
		}
	}
	return lock
}
