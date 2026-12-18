package seedpipe

import (
	"fmt"
	"strconv"
	"strings"
)

// Version is a stable seedpipe release, MAJOR.MINOR.PATCH.
type Version struct {
	Major, Minor, Patch int
}

// ParseVersion reads a stable version such as "1.2.0" or "v1.2.0". It refuses
// anything else, pre-releases ("1.2.0-rc.1") and builds ("dev") included.
func ParseVersion(s string) (Version, bool) {
	parts := strings.Split(strings.TrimPrefix(s, "v"), ".")
	if len(parts) != 3 {
		return Version{}, false
	}
	var n [3]int
	for i, p := range parts {
		if p == "" || strings.Trim(p, "0123456789") != "" {
			return Version{}, false
		}
		v, err := strconv.Atoi(p)
		if err != nil {
			return Version{}, false
		}
		n[i] = v
	}
	return Version{Major: n[0], Minor: n[1], Patch: n[2]}, true
}

// Less reports whether v is an older release than w.
func (v Version) Less(w Version) bool {
	if v.Major != w.Major {
		return v.Major < w.Major
	}
	if v.Minor != w.Minor {
		return v.Minor < w.Minor
	}
	return v.Patch < w.Patch
}

// String is the version as seedpipe's releases name it, without the "v".
func (v Version) String() string {
	return fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
}

// CompatibleWith reports whether Moviestracker can run v in place of base: the
// same major version, and no older than base.
func (v Version) CompatibleWith(base Version) bool {
	return v.Major == base.Major && !v.Less(base)
}
