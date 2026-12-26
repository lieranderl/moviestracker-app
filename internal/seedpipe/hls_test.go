package seedpipe_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
	"github.com/lieranderl/moviestracker-app/internal/torrents"
)

const (
	sessionID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	signature = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	signed    = "/hls/" + sessionID + "/1796500000/" + signature + "/"
	// mkvTracks is seedpipe 0.7.0's answer for a Matroska file.
	mkvTracks = `{"state":"ready","tracks":[
		{"id":"1","kind":"video","codec":"V_MPEG4/ISO/AVC","language":"und","name":null,"default":true,"forced":false,"enabled":true,"supported":true},
		{"id":"2","kind":"audio","codec":"A_AC3","language":"rus","name":"Dub","default":true,"forced":false,"enabled":true,"supported":true},
		{"id":"3","kind":"audio","codec":"A_TRUEHD","language":"eng","name":"Original","default":false,"forced":false,"enabled":true,"supported":false},
		{"id":"4","kind":"subtitle","codec":"S_TEXT/UTF8","language":"eng","name":null,"default":false,"forced":true,"enabled":true,"supported":true}]}`
)

// hlsFake is a seedpipe 0.7.0 with desktop HLS: its control routes take the
// token, its signed /hls paths none.
type hlsFake struct {
	off    bool   // desktop HLS is off
	busy   bool   // both sessions are in use
	status string // GET /api/v1/hls/{sessionID}

	mu       sync.Mutex
	requests []*http.Request
	bodies   []string
	loaded   bool // the torrent of file 3 is loaded, not only stored
}

func (f *hlsFake) isLoaded() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.loaded
}

func (f *hlsFake) last() (*http.Request, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests[len(f.requests)-1], f.bodies[len(f.bodies)-1]
}

func (f *hlsFake) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func problemReply(w http.ResponseWriter, status int, typ string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"type":"` + typ + `","title":"x","status":` + strconv.Itoa(status) + `,"detail":"x"}`))
}

func (f *hlsFake) start(t *testing.T) *seedpipe.Engine {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.requests = append(f.requests, r)
		f.bodies = append(f.bodies, string(body))
		f.mu.Unlock()
		p := r.URL.Path
		if strings.HasPrefix(p, "/hls/") {
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = w.Write([]byte("#EXTM3U\n"))
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+token {
			problemReply(w, http.StatusUnauthorized, "urn:seedpipe:problem:authentication-required")
			return
		}
		hlsRoute := strings.HasSuffix(p, "/hls") || strings.HasPrefix(p, "/api/v1/hls/")
		switch {
		case f.off && hlsRoute:
			problemReply(w, http.StatusNotFound, "urn:seedpipe:problem:hls-unavailable")
		case p == "/api/v1/torrents/"+bunnyHash+"/files/1/tracks":
			_, _ = w.Write([]byte(mkvTracks))
		case p == "/api/v1/torrents/"+bunnyHash+"/files/0/tracks":
			_, _ = w.Write([]byte(`{"state":"unavailable"}`))
		// A torrent seedpipe has only stored, as after a restart: nothing
		// reads its files until something loads it.
		case p == "/api/v1/torrents/"+bunnyHash+"/files/2/tracks" && !f.isLoaded():
			_, _ = w.Write([]byte(`{"state":"pending"}`))
		case p == "/api/v1/torrents/"+bunnyHash+"/files/2/tracks":
			_, _ = w.Write([]byte(mkvTracks))
		case p == "/api/v1/torrents/"+bunnyHash+"/files/2/prebuffer" && r.Method == http.MethodPost:
			f.mu.Lock()
			f.loaded = true
			f.mu.Unlock()
			_, _ = w.Write([]byte(`{"session_id":1,"ready":false}`))
		case p == "/api/v1/torrents/"+bunnyHash+"/files/1/hls" && r.Method == http.MethodPost:
			if f.busy {
				problemReply(w, http.StatusTooManyRequests, "https://seedpipe.dev/problems/hls-busy")
				return
			}
			w.Header().Set("Location", "/api/v1/hls/"+sessionID)
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"id":"` + sessionID + `","status":"/api/v1/hls/` + sessionID + `","stream":"` + signed + `index.m3u8","subtitles":"` + signed + `subs/"}`))
		case strings.HasSuffix(p, "/hls") && r.Method == http.MethodPost:
			problemReply(w, http.StatusNotFound, "https://seedpipe.dev/problems/not-convertible")
		case p == "/api/v1/hls/"+sessionID && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(f.status))
		case p == "/api/v1/hls/"+sessionID && r.Method == http.MethodDelete,
			p == "/api/v1/hls/"+sessionID+"/rate" && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusNoContent)
		case strings.HasPrefix(p, "/api/v1/hls/"):
			problemReply(w, http.StatusNotFound, "urn:seedpipe:problem:hls-session-not-found")
		default:
			problemReply(w, http.StatusNotFound, "urn:seedpipe:problem:torrent-not-found")
		}
	}))
	t.Cleanup(ts.Close)
	return seedpipe.NewEngine(ts.URL, token)
}

func TestAFilesTracksReadAsMoviestrackersOwn(t *testing.T) {
	eng := (&hlsFake{}).start(t)
	got, err := eng.MediaTracks(context.Background(), bunnyHash, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != torrents.TracksReady || len(got.Tracks) != 4 {
		t.Fatalf("tracks = %+v", got)
	}
	if got.Tracks[1] != (torrents.MediaTrack{ID: 2, Kind: "audio", Codec: "A_AC3", Language: "rus", Name: "Dub", Default: true, Enabled: true, Supported: true}) {
		t.Errorf("audio = %+v", got.Tracks[1])
	}
	if got.Tracks[0].Name != "" || got.Tracks[2].Supported || !got.Tracks[3].Forced {
		t.Errorf("tracks = %+v", got.Tracks)
	}
	none, err := eng.MediaTracks(context.Background(), bunnyHash, 1)
	if err != nil || none.State != torrents.TracksUnavailable || len(none.Tracks) != 0 {
		t.Errorf("a file that is not Matroska = %+v, %v", none, err)
	}
	if _, err := eng.MediaTracks(context.Background(), bunnyHash, 0); err == nil {
		t.Error("file 0 was asked for: files are numbered from 1")
	}
}

func TestTheTracksOfATorrentSeedpipeHasOnlyStoredAreReadOnceItIsLoaded(t *testing.T) {
	eng := (&hlsFake{}).start(t)
	first, err := eng.MediaTracks(context.Background(), bunnyHash, 3)
	if err != nil || first.State != torrents.TracksPending {
		t.Fatalf("first answer = %+v, %v, want pending", first, err)
	}
	second, err := eng.MediaTracks(context.Background(), bunnyHash, 3)
	if err != nil || second.State != torrents.TracksReady || len(second.Tracks) != 4 {
		t.Errorf("asked again = %+v, %v, want the file's tracks", second, err)
	}
}

func TestAnHLSSessionStartsAtAPositionWithAnAudioTrack(t *testing.T) {
	f := &hlsFake{}
	eng := f.start(t)
	got, err := eng.StartHLS(context.Background(), bunnyHash, 2, 90000, 3)
	if err != nil {
		t.Fatal(err)
	}
	r, body := f.last()
	if r.Method != http.MethodPost || r.URL.Path != "/api/v1/torrents/"+bunnyHash+"/files/1/hls" || body != `{"audio":"3","start_ms":90000}` {
		t.Errorf("%s %s %s", r.Method, r.URL.Path, body)
	}
	want := torrents.HLSSession{ID: sessionID, State: torrents.HLSStarting, Stream: signed + "index.m3u8", Subtitles: signed + "subs/"}
	if got != want {
		t.Errorf("session = %+v, want %+v", got, want)
	}
	if _, err := eng.StartHLS(context.Background(), bunnyHash, 2, 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, body := f.last(); body != `{}` {
		t.Errorf("a start from 0 with the default audio sent %s, want {}", body)
	}
}

func TestSeedpipeRefusingAnHLSSessionSaysWhy(t *testing.T) {
	busy := &hlsFake{busy: true}
	if _, err := busy.start(t).StartHLS(context.Background(), bunnyHash, 2, 0, 0); !errors.Is(err, torrents.ErrHLSBusy) {
		t.Errorf("both sessions in use: err = %v, want ErrHLSBusy", err)
	}
	eng := (&hlsFake{}).start(t)
	_, err := eng.StartHLS(context.Background(), bunnyHash, 1, 0, 0)
	if !errors.Is(err, torrents.ErrNotConvertible) || errors.Is(err, torrents.ErrNotFound) {
		t.Errorf("a file that is not Matroska: err = %v, want ErrNotConvertible only", err)
	}
	off := (&hlsFake{off: true}).start(t)
	_, err = off.StartHLS(context.Background(), bunnyHash, 2, 0, 0)
	if !errors.Is(err, torrents.ErrHLSUnavailable) || errors.Is(err, torrents.ErrNotFound) {
		t.Errorf("HLS off: err = %v, want ErrHLSUnavailable only", err)
	}
	if _, err := eng.StartHLS(context.Background(), bunnyHash, 0, 0, 0); err == nil {
		t.Error("file 0 was asked for: files are numbered from 1")
	}
}

func TestAnHLSSessionIsFollowedUntilReady(t *testing.T) {
	f := &hlsFake{status: `{"state":"starting"}`}
	eng := f.start(t)
	got, err := eng.HLSStatus(context.Background(), sessionID)
	if err != nil || got != (torrents.HLSSession{ID: sessionID, State: torrents.HLSStarting}) {
		t.Errorf("starting = %+v, %v", got, err)
	}
	if r, _ := f.last(); r.Method != http.MethodGet || r.URL.Path != "/api/v1/hls/"+sessionID {
		t.Errorf("%s %s", r.Method, r.URL.Path)
	}
	f.status = `{"state":"ready","stream":"` + signed + `index.m3u8","subtitles":"` + signed + `subs/","start_ms":88000,"duration_ms":5400000,"audio":"3"}`
	got, err = eng.HLSStatus(context.Background(), sessionID)
	want := torrents.HLSSession{ID: sessionID, State: torrents.HLSReady, Stream: signed + "index.m3u8", Subtitles: signed + "subs/", StartMs: 88000, DurationMs: 5400000, Audio: 3}
	if err != nil || got != want {
		t.Errorf("ready = %+v, %v; want %+v", got, err, want)
	}
	f.status = `{"state":"ready","stream":"` + signed + `index.m3u8","subtitles":"` + signed + `subs/","start_ms":0,"duration_ms":5400000,"audio":null}`
	if got, err := eng.HLSStatus(context.Background(), sessionID); err != nil || got.Audio != 0 {
		t.Errorf("ready without an audio track = %+v, %v", got, err)
	}
	f.status = `{"state":"failed","error":"unsupported"}`
	got, err = eng.HLSStatus(context.Background(), sessionID)
	if err != nil || got != (torrents.HLSSession{ID: sessionID, State: torrents.HLSFailed, Error: torrents.HLSErrorUnsupported}) {
		t.Errorf("failed = %+v, %v", got, err)
	}
}

func TestAnEndedHLSSessionIsNotFound(t *testing.T) {
	f := &hlsFake{}
	eng := f.start(t)
	other := strings.Repeat("a", 64)
	if _, err := eng.HLSStatus(context.Background(), other); !errors.Is(err, torrents.ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
	asked := f.count()
	for _, bad := range []string{"", "../status", strings.Repeat("A", 64), sessionID + "/rate"} {
		if _, err := eng.HLSStatus(context.Background(), bad); !errors.Is(err, torrents.ErrNotFound) {
			t.Errorf("session id %q: err = %v, want ErrNotFound", bad, err)
		}
	}
	if f.count() != asked {
		t.Error("a malformed session id reached seedpipe")
	}
}

func TestAnHLSSessionIsClosedAndFollowsThePlayersRate(t *testing.T) {
	f := &hlsFake{}
	eng := f.start(t)
	if err := eng.SetHLSRate(context.Background(), sessionID, 150); err != nil {
		t.Fatal(err)
	}
	if r, body := f.last(); r.Method != http.MethodPost || r.URL.Path != "/api/v1/hls/"+sessionID+"/rate" || body != `{"percent":150}` {
		t.Errorf("%s %s %s", r.Method, r.URL.Path, body)
	}
	for _, bad := range []int{49, 201} {
		if err := eng.SetHLSRate(context.Background(), sessionID, bad); err == nil {
			t.Errorf("a rate of %d%% was sent: seedpipe takes 50 to 200", bad)
		}
	}
	if err := eng.CloseHLS(context.Background(), sessionID); err != nil {
		t.Fatal(err)
	}
	if r, _ := f.last(); r.Method != http.MethodDelete || r.URL.Path != "/api/v1/hls/"+sessionID {
		t.Errorf("%s %s", r.Method, r.URL.Path)
	}
	if err := eng.CloseHLS(context.Background(), "x"); err == nil {
		t.Error("a malformed session id was closed")
	}
}

func TestAnHLSSessionsSignedMediaIsReadFromSeedpipe(t *testing.T) {
	f := &hlsFake{}
	eng := f.start(t)
	base, _ := eng.Endpoint()
	player := httptest.NewRequest(http.MethodGet, "/x", nil)
	player.Header.Set("Range", "bytes=0-99")
	player.Header.Set("User-Agent", "hls.js")
	player.Header.Set("Cookie", "session=private")
	for _, file := range []string{"index.m3u8", "segment00000.ts", "segment0000012345.ts", "subs/4.vtt"} {
		req, err := eng.HLSRequest(context.Background(), signed+file, player)
		if err != nil {
			t.Errorf("%s: %v", file, err)
			continue
		}
		if req.URL.String() != base+signed+file || req.Method != http.MethodGet {
			t.Errorf("%s: %s %s", file, req.Method, req.URL)
		}
		if req.Header.Get("Range") != "bytes=0-99" || req.Header.Get("User-Agent") != "hls.js" || req.Header.Get("Cookie") != "" {
			t.Errorf("%s: headers %v", file, req.Header)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s: %d", file, resp.StatusCode)
		}
	}
	for _, bad := range []string{
		"/api/v1/status",
		"/stream/" + bunnyHash + "/1",
		signed + "../../../api/v1/status",
		signed + "index.m3u8?x=1",
		signed + "segment0.ts",
		signed + "subs/0.vtt",
		signed + "subs/x.vtt",
		signed + "other.m3u8",
		"/hls/" + sessionID + "/x/" + signature + "/index.m3u8",
		"/hls/" + sessionID + "/1796500000/" + strings.ToUpper(signature) + "/index.m3u8",
		"//evil.example" + signed + "index.m3u8",
	} {
		if _, err := eng.HLSRequest(context.Background(), bad, player); err == nil {
			t.Errorf("%q was taken as a signed HLS path", bad)
		}
	}
}
