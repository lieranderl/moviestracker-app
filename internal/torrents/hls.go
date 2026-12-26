package torrents

import (
	"context"
	"errors"
	"net/http"
)

// ErrHLSBusy is the engine running as many HLS sessions as it can: close
// one or wait for one to end.
var ErrHLSBusy = errors.New("the torrent engine is converting as many files as it can")

// ErrNotConvertible is a torrent the engine does not hold, or a file it
// cannot convert to HLS.
var ErrNotConvertible = errors.New("the torrent engine cannot convert this file")

// ErrHLSUnavailable is an engine whose HLS conversion is off.
var ErrHLSUnavailable = errors.New("the torrent engine's HLS conversion is off")

// HLSSessions is an engine that converts a file to HLS as a session a
// player drives: it starts one at a position with an audio track, polls it
// until ready, plays its signed media paths and closes it when done (a seek
// outside what was converted starts a new one). Sessions the player stops
// polling end by themselves. File numbers are Moviestracker's, 1-based. An
// unknown or ended session is ErrNotFound.
type HLSSessions interface {
	// MediaTracks lists a file's tracks, whose ids StartHLS takes as audio.
	MediaTracks(ctx context.Context, hash string, file int) (MediaTracks, error)
	// StartHLS starts converting a file from startMs with the audio track
	// numbered audio (0 for the engine's default). The session it returns
	// is starting; ErrHLSBusy, ErrNotConvertible or ErrHLSUnavailable when
	// the engine refuses.
	StartHLS(ctx context.Context, hash string, file int, startMs int64, audio int) (HLSSession, error)
	// HLSStatus follows a session, with its media paths signed anew.
	HLSStatus(ctx context.Context, id string) (HLSSession, error)
	// CloseHLS ends a session and removes its files.
	CloseHLS(ctx context.Context, id string) error
	// SetHLSRate tells a session the player's rate, 50 to 200 percent, so
	// the conversion keeps pace.
	SetHLSRate(ctx context.Context, id string, percent int) error
	// HLSRequest builds the request for one of a session's signed media
	// paths: its Stream, a segment the manifest names next to it, or
	// Subtitles followed by "{track}.vtt". Range and the other player
	// headers are copied from player when given. Any other path is an
	// error.
	HLSRequest(ctx context.Context, path string, player *http.Request) (*http.Request, error)
}

// Media track states.
const (
	TracksPending     = "pending"     // the engine is still reading the file's header: ask again
	TracksUnavailable = "unavailable" // the file has no tracks the engine can read
	TracksReady       = "ready"
)

// MediaTracks are a file's tracks; State is TracksPending, TracksUnavailable
// or TracksReady.
type MediaTracks struct {
	State  string
	Tracks []MediaTrack
}

// MediaTrack is a track of a file. ID is the number StartHLS takes as audio
// and subtitle paths end with.
type MediaTrack struct {
	ID int
	// Kind is "video", "audio" or "subtitle".
	Kind     string
	Codec    string
	Language string
	Name     string
	Default  bool
	Forced   bool
	Enabled  bool
	// Supported says whether HLS conversion plays the track.
	Supported bool
	// Width, Height and HDR ("PQ", "HLG", or empty for none) describe a
	// video track in MediaInfo.
	Width, Height int
	HDR           string
}

// HLS session states and errors.
const (
	HLSStarting = "starting"
	HLSReady    = "ready"
	HLSFailed   = "failed"

	HLSErrorConversion  = "conversion"  // the conversion failed
	HLSErrorUnsupported = "unsupported" // the file's codecs cannot be converted
	HLSErrorSeek        = "seek"        // the start could not be reached
)

// HLSSession is an HLS session as last reported. Stream (the manifest) and
// Subtitles (a prefix to append "{track}.vtt" to) are signed paths on the
// engine. Media time 0 is StartMs of the file; DurationMs is the whole
// file's. Audio is the track converted (0 when unknown).
type HLSSession struct {
	ID string
	// State is HLSStarting, HLSReady or HLSFailed.
	State     string
	Stream    string
	Subtitles string
	// Error is why a failed session failed: HLSErrorConversion,
	// HLSErrorUnsupported or HLSErrorSeek.
	Error      string
	StartMs    int64
	DurationMs int64
	Audio      int
}
