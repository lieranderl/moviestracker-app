package seedpipe

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"

	"github.com/lieranderl/moviestracker-app/internal/torrents"
)

// mediaTracks is seedpipe's MediaTracks.
type mediaTracks struct {
	State  string `json:"state"`
	Tracks []struct {
		ID        string  `json:"id"`
		Kind      string  `json:"kind"`
		Codec     string  `json:"codec"`
		Language  string  `json:"language"`
		Name      *string `json:"name"`
		Default   bool    `json:"default"`
		Forced    bool    `json:"forced"`
		Enabled   bool    `json:"enabled"`
		Supported bool    `json:"supported"`
	} `json:"tracks"`
}

// filePath is seedpipe's route of file n (1-based) of a torrent.
func filePath(hash string, n int) (string, error) {
	if n < 1 {
		return "", fmt.Errorf("file %d: files are numbered from 1", n)
	}
	return "/api/v1/torrents/" + url.PathEscape(hash) + "/files/" + strconv.Itoa(n-1), nil
}

// MediaTracks lists the tracks of file n (1-based), read from its Matroska
// header. While seedpipe has not read it they are pending, and seedpipe is
// told to: it reads nothing of a torrent it has only stored, as after a
// restart, until something loads it.
func (e *Engine) MediaTracks(ctx context.Context, hash string, n int) (torrents.MediaTracks, error) {
	c, err := e.client()
	if err != nil {
		return torrents.MediaTracks{}, err
	}
	path, err := filePath(hash, n)
	if err != nil {
		return torrents.MediaTracks{}, err
	}
	var raw mediaTracks
	if _, err := c.get(ctx, path+"/tracks", &raw); err != nil {
		return torrents.MediaTracks{}, err
	}
	if raw.State == torrents.TracksPending {
		// A failure changes nothing: the tracks stay pending.
		_, _ = c.sendJSON(ctx, http.MethodPost, path+"/prebuffer", map[string]int{"seconds": 1})
	}
	return raw.toMediaTracks(), nil
}

func (raw mediaTracks) toMediaTracks() torrents.MediaTracks {
	out := torrents.MediaTracks{State: raw.State}
	for _, t := range raw.Tracks {
		id, err := strconv.Atoi(t.ID)
		if err != nil {
			continue
		}
		track := torrents.MediaTrack{
			ID: id, Kind: t.Kind, Codec: t.Codec, Language: t.Language,
			Default: t.Default, Forced: t.Forced, Enabled: t.Enabled, Supported: t.Supported,
		}
		if t.Name != nil {
			track.Name = *t.Name
		}
		out.Tracks = append(out.Tracks, track)
	}
	return out
}

// hlsStarted is seedpipe's HlsStarted.
type hlsStarted struct {
	ID        string `json:"id"`
	Stream    string `json:"stream"`
	Subtitles string `json:"subtitles"`
}

// StartHLS starts converting file n (1-based) from startMs with audio track
// audio (0: seedpipe's default). seedpipe refuses with hls-busy,
// not-convertible or hls-unavailable, which are the engine model's errors.
func (e *Engine) StartHLS(ctx context.Context, hash string, n int, startMs int64, audio int) (torrents.HLSSession, error) {
	c, err := e.client()
	if err != nil {
		return torrents.HLSSession{}, err
	}
	path, err := filePath(hash, n)
	if err != nil {
		return torrents.HLSSession{}, err
	}
	body := map[string]any{}
	if startMs > 0 {
		body["start_ms"] = startMs
	}
	if audio > 0 {
		body["audio"] = strconv.Itoa(audio)
	}
	var started hlsStarted
	if _, err := c.exchange(ctx, http.MethodPost, path+"/hls", body, &started); err != nil {
		return torrents.HLSSession{}, err
	}
	return torrents.HLSSession{ID: started.ID, State: torrents.HLSStarting, Stream: started.Stream, Subtitles: started.Subtitles}, nil
}

var _ torrents.HLSSessions = (*Engine)(nil)

// sessionID is a seedpipe HLS session id: 32 random bytes in hex.
var sessionID = regexp.MustCompile(`^[0-9a-f]{64}$`)

// sessionPath is seedpipe's route of session id; an id that cannot be one
// is a session it does not hold.
func sessionPath(id string) (string, error) {
	if !sessionID.MatchString(id) {
		return "", fmt.Errorf("HLS session %q: %w", id, torrents.ErrNotFound)
	}
	return "/api/v1/hls/" + id, nil
}

// hlsStatus is seedpipe's HlsStatus.
type hlsStatus struct {
	State      string  `json:"state"`
	Stream     string  `json:"stream"`
	Subtitles  string  `json:"subtitles"`
	StartMS    int64   `json:"start_ms"`
	DurationMS int64   `json:"duration_ms"`
	Audio      *string `json:"audio"`
	Error      string  `json:"error"`
}

// HLSStatus follows session id; its paths are signed anew at each call.
func (e *Engine) HLSStatus(ctx context.Context, id string) (torrents.HLSSession, error) {
	c, err := e.client()
	if err != nil {
		return torrents.HLSSession{}, err
	}
	path, err := sessionPath(id)
	if err != nil {
		return torrents.HLSSession{}, err
	}
	var st hlsStatus
	if _, err := c.get(ctx, path, &st); err != nil {
		return torrents.HLSSession{}, err
	}
	out := torrents.HLSSession{
		ID: id, State: st.State, Stream: st.Stream, Subtitles: st.Subtitles,
		Error: st.Error, StartMs: st.StartMS, DurationMs: st.DurationMS,
	}
	if st.Audio != nil {
		out.Audio, _ = strconv.Atoi(*st.Audio)
	}
	return out, nil
}

// CloseHLS ends session id and has seedpipe remove its files.
func (e *Engine) CloseHLS(ctx context.Context, id string) error {
	c, err := e.client()
	if err != nil {
		return err
	}
	path, err := sessionPath(id)
	if err != nil {
		return err
	}
	req, err := c.request(ctx, http.MethodDelete, path, "", nil)
	if err != nil {
		return err
	}
	_, err = c.do(req, nil)
	return err
}

// SetHLSRate tells session id the player's rate, 50 to 200 percent; seedpipe
// paces the conversion to it.
func (e *Engine) SetHLSRate(ctx context.Context, id string, percent int) error {
	c, err := e.client()
	if err != nil {
		return err
	}
	path, err := sessionPath(id)
	if err != nil {
		return err
	}
	if percent < 50 || percent > 200 {
		return fmt.Errorf("HLS rate %d%%: want 50 to 200", percent)
	}
	_, err = c.sendJSON(ctx, http.MethodPost, path+"/rate", map[string]int{"percent": percent})
	return err
}

// signedMedia is a signed path of a seedpipe HLS session: its manifest, a
// segment the manifest names or a text subtitle track.
var signedMedia = regexp.MustCompile(`^/hls/[0-9a-f]{64}/[0-9]+/[0-9a-f]{64}/(index\.m3u8|segment[0-9]{5,10}\.ts|subs/[1-9][0-9]*\.vtt)$`)

// HLSRequest asks seedpipe for a session's signed media path, with the
// player's Range and other headers. The signature in the path is its
// credential; any other path is refused.
func (e *Engine) HLSRequest(ctx context.Context, path string, player *http.Request) (*http.Request, error) {
	c, err := e.client()
	if err != nil {
		return nil, err
	}
	if !signedMedia.MatchString(path) {
		return nil, fmt.Errorf("%q is not a signed HLS path", path)
	}
	req, err := c.request(ctx, http.MethodGet, path, "", nil)
	if err != nil {
		return nil, err
	}
	if player != nil {
		req.Method = player.Method
		for _, h := range streamHeaders {
			if v := player.Header.Get(h); v != "" {
				req.Header.Set(h, v)
			}
		}
	}
	return req, nil
}
