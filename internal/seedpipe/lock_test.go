package seedpipe_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
)

func TestTheBundledSeedpipeVersionIsReadFromItsLock(t *testing.T) {
	lock := seedpipe.Bundled()
	if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(lock.Version) {
		t.Fatalf("bundled seedpipe version = %q, want MAJOR.MINOR.PATCH", lock.Version)
	}
	if len(lock.Archives) == 0 {
		t.Fatal("the lock pins no archives")
	}
	sha := regexp.MustCompile(`^[0-9a-f]{64}$`)
	for name, sum := range lock.Archives {
		if !strings.Contains(name, "seedpipe-"+lock.Version+"-") {
			t.Errorf("archive %s is not seedpipe %s", name, lock.Version)
		}
		if !sha.MatchString(sum) {
			t.Errorf("archive %s has SHA-256 %q, want 64 hex digits", name, sum)
		}
	}
}
