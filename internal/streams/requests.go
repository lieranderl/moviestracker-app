package streams

import (
	"strconv"
	"strings"
)

// RangeStart is the first byte of a "bytes=N-…" Range header (0 without one).
func RangeStart(header string) int64 {
	spec, ok := strings.CutPrefix(header, "bytes=")
	if !ok {
		return 0
	}
	first, _, _ := strings.Cut(spec, "-")
	n, _ := strconv.ParseInt(strings.TrimSpace(first), 10, 64)
	return max(n, 0)
}
