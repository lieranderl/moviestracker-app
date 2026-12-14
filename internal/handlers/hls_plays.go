package handlers

import (
	"strconv"
	"strings"
	"sync"
	"time"

	playback "github.com/lieranderl/moviestracker-app/internal/streams"
)

// hlsPlays knows who plays each of seedpipe's conversions, and where in the
// film its segments are: their media is asked for by a signed address that
// names only the session. The zero value is ready to use.
type hlsPlays struct {
	mu       sync.Mutex
	sessions map[string]*hlsPlay
}

// hlsPlay is one conversion. Its segments are as long as the film's key
// frames are apart, so begins is added up from the manifests that passed.
type hlsPlay struct {
	play   playback.Request
	from   time.Duration         // where in the film the conversion begins
	begins map[int]time.Duration // each listed segment's begin, from the conversion's
	next   int                   // the segment after the last one listed, which begins at end
	end    time.Duration
	used   time.Time
}

// hlsSegment is the length seedpipe aims for, counted for a segment no
// manifest listed.
const hlsSegment = 2 * time.Second

// listed adds a segment of a manifest.
func (p *hlsPlay) listed(n int, length time.Duration) {
	if len(p.begins) > 0 {
		if n < p.next {
			return // listed before
		}
		p.end += time.Duration(n-p.next) * hlsSegment
	}
	p.begins[n] = p.end
	p.next, p.end = n+1, p.end+length
}

// hlsPlayIdle is how long a conversion nobody closed is remembered:
// seedpipe ends one that is not read long before.
const hlsPlayIdle = time.Hour

func (h *hlsPlays) start(id string, play playback.Request, from time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sessions == nil {
		h.sessions = map[string]*hlsPlay{}
	}
	now := time.Now()
	for old, p := range h.sessions {
		if now.Sub(p.used) > hlsPlayIdle {
			delete(h.sessions, old)
		}
	}
	h.sessions[id] = &hlsPlay{play: play, from: from, begins: map[int]time.Duration{}, used: now}
}

// ready sets where the conversion really begins: the key frame before the
// place asked for.
func (h *hlsPlays) ready(id string, from time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if p := h.sessions[id]; p != nil {
		p.from, p.used = from, time.Now()
	}
}

func (h *hlsPlays) end(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.sessions, id)
}

// request describes a request for file of conversion id, false when it is
// not known.
func (h *hlsPlays) request(id, file string) (*playback.Request, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	p := h.sessions[id]
	if p == nil {
		return nil, false
	}
	p.used = time.Now()
	play := p.play
	if n, ok := segmentNumber(file); ok {
		play.Segment, play.At = n, p.from+p.begins[n]
	}
	return &play, true
}

// reader reads the lines of a manifest of conversion id and returns them
// unchanged.
func (h *hlsPlays) reader(id string) func(string) string {
	var length time.Duration
	return func(line string) string {
		if rest, ok := strings.CutPrefix(line, "#EXTINF:"); ok {
			secs, _, _ := strings.Cut(rest, ",")
			if v, err := strconv.ParseFloat(secs, 64); err == nil && v >= 0 && v < 3600 {
				length = time.Duration(v * float64(time.Second))
			}
			return line
		}
		if n, ok := segmentNumber(line); ok {
			h.mu.Lock()
			defer h.mu.Unlock()
			if p := h.sessions[id]; p != nil {
				p.listed(n, length)
			}
		}
		return line
	}
}

// hlsMediaFile splits a signed media path, /hls/<id>/<expiry>/<signature>/<file>.
func hlsMediaFile(path string) (id, file string) {
	parts := strings.SplitN(strings.TrimPrefix(path, "/hls/"), "/", 4)
	if len(parts) != 4 {
		return "", ""
	}
	return parts[0], parts[3]
}

// segmentNumber reads a segment's name, segment00042.ts.
func segmentNumber(file string) (int, bool) {
	digits, ok := strings.CutPrefix(file, "segment")
	if !ok {
		return 0, false
	}
	if digits, ok = strings.CutSuffix(digits, ".ts"); !ok {
		return 0, false
	}
	n, err := strconv.Atoi(digits)
	return n, err == nil && n >= 0
}
