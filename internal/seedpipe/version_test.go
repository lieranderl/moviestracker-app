package seedpipe_test

import (
	"testing"

	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
)

func TestOnlyStableSeedpipeVersionsAreUnderstood(t *testing.T) {
	for in, want := range map[string]seedpipe.Version{
		"1.2.0":   {Major: 1, Minor: 2, Patch: 0},
		"v1.2.0":  {Major: 1, Minor: 2, Patch: 0},
		"10.20.3": {Major: 10, Minor: 20, Patch: 3},
	} {
		got, ok := seedpipe.ParseVersion(in)
		if !ok || got != want {
			t.Errorf("ParseVersion(%q) = %v, %v; want %v, true", in, got, ok, want)
		}
	}
	if got := (seedpipe.Version{Major: 1, Minor: 2, Patch: 0}).String(); got != "1.2.0" {
		t.Errorf("String() = %q, want 1.2.0", got)
	}
	for _, in := range []string{"", "dev", "1.2", "1.2.0.1", "1.2.0-rc.1", "1.2.0+build", "v", "vv1.2.0", "1.x.0", "-1.2.0", "1.-2.0", " 1.2.0", "1..0"} {
		if v, ok := seedpipe.ParseVersion(in); ok {
			t.Errorf("ParseVersion(%q) = %v, true; want refused", in, v)
		}
	}
}

func TestNewerPatchAndMinorVersionsOfTheSameMajorAreCompatible(t *testing.T) {
	base := seedpipe.Version{Major: 1, Minor: 1, Patch: 0}
	for in, want := range map[string]bool{
		"1.1.0": true,
		"1.1.1": true,
		"1.2.0": true,
		"1.9.9": true,
		"1.0.9": false,
		"0.9.0": false,
		"2.0.0": false,
		"2.1.0": false,
	} {
		v, ok := seedpipe.ParseVersion(in)
		if !ok {
			t.Fatalf("ParseVersion(%q) refused", in)
		}
		if got := v.CompatibleWith(base); got != want {
			t.Errorf("%s compatible with %s = %v, want %v", in, base, got, want)
		}
	}
}

func TestNewerSeedpipeVersionsSortAfterOlderOnes(t *testing.T) {
	ordered := []string{"0.9.9", "1.0.0", "1.0.1", "1.1.0", "1.10.0", "2.0.0"}
	for i, x := range ordered {
		for j, y := range ordered {
			a, _ := seedpipe.ParseVersion(x)
			b, _ := seedpipe.ParseVersion(y)
			if got, want := a.Less(b), i < j; got != want {
				t.Errorf("%s < %s = %v, want %v", a, b, got, want)
			}
		}
	}
}
