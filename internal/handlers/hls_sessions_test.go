package handlers

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	playback "github.com/lieranderl/moviestracker-app/internal/streams"
)

const (
	hlsTestHash = "911f37b11fdc42b79a0c77aef2f9289e9d73ecd9"
	hlsTestID   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	hlsTestSig  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// hlsSeedpipe is a seedpipe 0.7 with desktop HLS: it records the control
// calls it gets and serves one session's signed media.
type hlsSeedpipe struct {
	mu    sync.Mutex
	calls []string
	busy  bool
	// manifest replaces the one-segment playlist of a conversion.
	manifest   string
	manifestAs string // the encodings the manifest was last asked for in
}

func (f *hlsSeedpipe) playlist() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.manifest != "" {
		return f.manifest
	}
	return "#EXTM3U\n#EXTINF:2,\nsegment00000.ts\n"
}

func (f *hlsSeedpipe) record(call string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
}

func (f *hlsSeedpipe) called() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func fakeHLSSeedpipe(t *testing.T) (*httptest.Server, *hlsSeedpipe) {
	t.Helper()
	f := &hlsSeedpipe{}
	signed := "/hls/" + hlsTestID + "/1900000000/" + hlsTestSig + "/"
	problem := func(w http.ResponseWriter, status int, slug string) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"type":"urn:seedpipe:problem:` + slug + `"}`))
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, signed) {
			switch strings.TrimPrefix(r.URL.Path, signed) {
			case "index.m3u8":
				f.manifestAs = r.Header.Get("Accept-Encoding")
				w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
				_, _ = w.Write([]byte(f.playlist()))
			case "segment00000.ts", "segment00003.ts":
				f.record("segment " + r.Header.Get("Range"))
				w.Header().Set("Content-Type", "video/mp2t")
				_, _ = w.Write([]byte("segment"))
			case "subs/3.vtt":
				w.WriteHeader(http.StatusNoContent)
			default:
				http.NotFound(w, r)
			}
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+seedpipeTestToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		body, _ := io.ReadAll(r.Body)
		switch {
		case r.URL.Path == "/api/v1/status":
			_, _ = w.Write([]byte(`{"version":"0.7.0","hls":true,"cache":{"configured_bytes":67108864}}`))
		case r.URL.Path == "/api/v1/torrents", r.URL.Path == "/api/v1/adds":
			_, _ = w.Write([]byte(`[]`))
		case r.URL.Path == "/api/v1/torrents/"+hlsTestHash:
			_, _ = w.Write([]byte(`{"info_hash":"` + hlsTestHash + `","name":"Movie","file_count":2,"loaded":true}`))
		case r.URL.Path == "/api/v1/torrents/"+hlsTestHash+"/files":
			_, _ = w.Write([]byte(`[{"index":0,"path":["Movie","Movie.mkv"],"bytes":1000},{"index":1,"path":["Movie","Extra.mp4"],"bytes":10}]`))
		case r.URL.Path == "/api/v1/torrents/"+hlsTestHash+"/files/1/tracks":
			f.record("tracks of the MP4")
			problem(w, http.StatusNotFound, "not-convertible")
		case r.URL.Path == "/api/v1/torrents/"+hlsTestHash+"/files/0/tracks":
			_, _ = w.Write([]byte(`{"state":"ready","tracks":[
				{"id":"1","kind":"video","codec":"V_MPEGH/ISO/HEVC","language":"und","name":null,"default":true,"forced":false,"enabled":true,"supported":true},
				{"id":"2","kind":"audio","codec":"A_AC3","language":"rus","name":"Dub","default":true,"forced":false,"enabled":true,"supported":true},
				{"id":"4","kind":"audio","codec":"A_TRUEHD","language":"eng","name":"Atmos","default":false,"forced":false,"enabled":true,"supported":false},
				{"id":"5","kind":"audio","codec":"A_AAC","language":"eng","name":"Original","default":false,"forced":false,"enabled":true,"supported":true},
				{"id":"3","kind":"subtitle","codec":"S_TEXT/UTF8","language":"eng","name":"Full","default":false,"forced":false,"enabled":true,"supported":true},
				{"id":"6","kind":"subtitle","codec":"S_HDMV/PGS","language":"eng","name":"Image","default":false,"forced":false,"enabled":true,"supported":false}]}`))
		case r.URL.Path == "/api/v1/torrents/"+hlsTestHash+"/files/1/hls" && r.Method == http.MethodPost:
			f.record("start " + string(body))
			if f.busy {
				problem(w, http.StatusTooManyRequests, "hls-busy")
				return
			}
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"id":"` + hlsTestID + `","status":"/api/v1/hls/` + hlsTestID + `","stream":"` + signed + `index.m3u8","subtitles":"` + signed + `subs/"}`))
		case r.URL.Path == "/api/v1/torrents/"+hlsTestHash+"/files/2/hls" && r.Method == http.MethodPost:
			problem(w, http.StatusNotFound, "not-convertible")
		case r.URL.Path == "/api/v1/hls/"+hlsTestID && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"state":"ready","stream":"` + signed + `index.m3u8","subtitles":"` + signed + `subs/","start_ms":89000,"duration_ms":7200000,"audio":"5"}`))
		case r.URL.Path == "/api/v1/hls/"+hlsTestID && r.Method == http.MethodDelete:
			f.record("close")
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/api/v1/hls/"+hlsTestID+"/rate":
			f.record("rate " + string(body))
			w.WriteHeader(http.StatusNoContent)
		case strings.HasPrefix(r.URL.Path, "/api/v1/hls/"):
			problem(w, http.StatusNotFound, "hls-session-not-found")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	return ts, f
}

// hlsCall sends a signed-in request to the app, as the player's fetch does.
func hlsCall(t *testing.T, server *Server, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.AddCookie(signedIn(t, server))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	return rec
}

func TestTheAppPlayerStartsASeedpipeConversionWhereAskedWithTheChosenAudio(t *testing.T) {
	sp, f := fakeHLSSeedpipe(t)
	server := newSeedpipeServer(t, &fakeTMDBDetails{}, sp.URL)

	rec := hlsCall(t, server, http.MethodPost, "/api/torrents/hls?hash="+strings.ToUpper(hlsTestHash)+"&index=2", `{"start_ms":90000,"audio":5}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("start = %d %s", rec.Code, rec.Body)
	}
	var started struct{ ID string }
	if err := json.Unmarshal(rec.Body.Bytes(), &started); err != nil || started.ID != hlsTestID {
		t.Fatalf("start answer = %s", rec.Body)
	}
	if calls := f.called(); len(calls) != 1 || calls[0] != `start {"audio":"5","start_ms":90000}` {
		t.Errorf("seedpipe calls = %q", calls)
	}
}

func TestTheAppPlayerFollowsAConversionThroughTheAppsOwnAddress(t *testing.T) {
	sp, _ := fakeHLSSeedpipe(t)
	server := newSeedpipeServer(t, &fakeTMDBDetails{}, sp.URL)

	rec := hlsCall(t, server, http.MethodGet, "/api/torrents/hls/"+hlsTestID, "")
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status = %d %q %s", rec.Code, rec.Header().Get("Cache-Control"), rec.Body)
	}
	var status map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	signed := "/api/torrents/stream/hls/" + hlsTestID + "/1900000000/" + hlsTestSig + "/"
	want := map[string]any{"state": "ready", "stream": signed + "index.m3u8", "subtitles": signed + "subs/", "start_ms": 89000.0, "duration_ms": 7200000.0, "audio": 5.0}
	for k, v := range want {
		if status[k] != v {
			t.Errorf("%s = %v, want %v", k, status[k], v)
		}
	}
	if strings.Contains(rec.Body.String(), sp.URL) {
		t.Errorf("the status names seedpipe's address: %s", rec.Body)
	}
}

func TestTheAppPlayerPlaysAConversionsSignedMediaThroughTheApp(t *testing.T) {
	sp, f := fakeHLSSeedpipe(t)
	server := newSeedpipeServer(t, &fakeTMDBDetails{}, sp.URL)
	signed := "/api/torrents/stream/hls/" + hlsTestID + "/1900000000/" + hlsTestSig + "/"

	manifest := hlsCall(t, server, http.MethodGet, signed+"index.m3u8", "")
	if manifest.Code != http.StatusOK || manifest.Body.String() != "#EXTM3U\n#EXTINF:2,\nsegment00000.ts\n" {
		t.Fatalf("manifest = %d %q", manifest.Code, manifest.Body)
	}
	if csp := manifest.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") {
		t.Errorf("manifest CSP = %q", csp)
	}
	req := httptest.NewRequest(http.MethodGet, signed+"segment00000.ts", nil)
	req.Header.Set("Range", "bytes=0-")
	req.AddCookie(signedIn(t, server))
	segment := httptest.NewRecorder()
	server.ServeHTTP(segment, req)
	if segment.Code != http.StatusOK || segment.Body.String() != "segment" {
		t.Fatalf("segment = %d %q", segment.Code, segment.Body)
	}
	if calls := f.called(); len(calls) != 1 || calls[0] != "segment bytes=0-" {
		t.Errorf("seedpipe calls = %q", calls)
	}
	if subs := hlsCall(t, server, http.MethodGet, signed+"subs/3.vtt", ""); subs.Code != http.StatusNoContent {
		t.Errorf("subtitles not written yet = %d", subs.Code)
	}
}

func TestTheConversionProxyReachesNothingButASessionsSignedMedia(t *testing.T) {
	sp, _ := fakeHLSSeedpipe(t)
	server := newSeedpipeServer(t, &fakeTMDBDetails{}, sp.URL)
	signed := "/api/torrents/stream/hls/" + hlsTestID + "/1900000000/" + hlsTestSig + "/"
	for _, path := range []string{
		signed + "timing.json",
		signed + "../../../api/v1/status",
		"/api/torrents/stream/hls/api/v1/status",
		"/api/torrents/stream/hls/" + hlsTestID + "/index.m3u8",
	} {
		if rec := hlsCall(t, server, http.MethodGet, path, ""); rec.Code == http.StatusOK {
			t.Errorf("%s = 200 %q", path, rec.Body)
		}
	}
	anonymous := httptest.NewRecorder()
	server.ServeHTTP(anonymous, httptest.NewRequest(http.MethodGet, signed+"index.m3u8", nil))
	if anonymous.Code == http.StatusOK {
		t.Error("a signed-out visitor read the manifest")
	}
}

func TestTheAppPlayerClosesAConversionAndKeepsItsPaceAtTheViewersRate(t *testing.T) {
	sp, f := fakeHLSSeedpipe(t)
	server := newSeedpipeServer(t, &fakeTMDBDetails{}, sp.URL)

	if rec := hlsCall(t, server, http.MethodPost, "/api/torrents/hls/"+hlsTestID+"/rate", `{"percent":150}`); rec.Code != http.StatusNoContent {
		t.Errorf("rate = %d %s", rec.Code, rec.Body)
	}
	if rec := hlsCall(t, server, http.MethodDelete, "/api/torrents/hls/"+hlsTestID, ""); rec.Code != http.StatusNoContent {
		t.Errorf("close = %d %s", rec.Code, rec.Body)
	}
	if calls := f.called(); len(calls) != 2 || calls[0] != `rate {"percent":150}` || calls[1] != "close" {
		t.Errorf("seedpipe calls = %q", calls)
	}
}

func TestTheAppPlayerIsToldWhyAConversionCannotRun(t *testing.T) {
	sp, f := fakeHLSSeedpipe(t)
	server := newSeedpipeServer(t, &fakeTMDBDetails{}, sp.URL)
	f.busy = true
	other := strings.Repeat("c", 64)

	for _, c := range []struct {
		method, path, body string
		code               int
		problem            string
	}{
		{http.MethodPost, "/api/torrents/hls?hash=" + hlsTestHash + "&index=2", `{}`, http.StatusTooManyRequests, "busy"},
		{http.MethodPost, "/api/torrents/hls?hash=" + hlsTestHash + "&index=3", `{}`, http.StatusNotFound, "unconvertible"},
		{http.MethodGet, "/api/torrents/hls/" + other, "", http.StatusNotFound, "expired"},
		{http.MethodPost, "/api/torrents/hls?hash=nothex&index=2", `{}`, http.StatusBadRequest, "failed"},
	} {
		rec := hlsCall(t, server, c.method, c.path, c.body)
		var answer struct{ Problem string }
		_ = json.Unmarshal(rec.Body.Bytes(), &answer)
		if rec.Code != c.code || answer.Problem != c.problem {
			t.Errorf("%s %s = %d %q, want %d %q", c.method, c.path, rec.Code, answer.Problem, c.code, c.problem)
		}
	}
}

func TestConversionsAreOnlyForEnginesThatRunThem(t *testing.T) {
	server := newTestServer(t)
	rec := hlsCall(t, server, http.MethodPost, "/api/torrents/hls?hash="+hlsTestHash+"&index=1", `{}`)
	var answer struct{ Problem string }
	_ = json.Unmarshal(rec.Body.Bytes(), &answer)
	if rec.Code != http.StatusConflict || answer.Problem != "unavailable" {
		t.Errorf("start on TorrServer = %d %s", rec.Code, rec.Body)
	}
}

func TestTheSeedpipePlayerOffersTheAudioAndSubtitlesItCanConvert(t *testing.T) {
	sp, _ := fakeHLSSeedpipe(t)
	server := newSeedpipeServer(t, &fakeTMDBDetails{}, sp.URL)

	req := httptest.NewRequest(http.MethodGet, "/api/torrserver/tracks?hash="+hlsTestHash+"&index=1&datastar="+url.QueryEscape(`{"audioLang":"eng"}`), nil)
	req.Header.Set("Datastar-Request", "true")
	req.AddCookie(signedIn(t, server))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("tracks = %d %s", rec.Code, body)
	}
	for _, want := range []string{`data-track="2"`, `data-track="5"`, `data-track="3"`, `"audioTrack":5`, `"_subs":[{"id":3,"lang":"eng","name":"Full"}]`, `"_mkv":true`} {
		if !strings.Contains(body, want) {
			t.Errorf("tracks answer lacks %s:\n%s", want, body)
		}
	}
	for _, unwanted := range []string{`data-track="4"`, `data-track="6"`, `data-track="1"`} {
		if strings.Contains(body, unwanted) {
			t.Errorf("tracks answer offers a track seedpipe cannot convert (%s)", unwanted)
		}
	}
}

// seedpipe converts only MKV files: another file plays Direct however it was
// started (Continue watching, the playlist, Next), with no tracks to ask for.
func TestASeedpipeFileThatIsNotMKVPlaysDirect(t *testing.T) {
	sp, f := fakeHLSSeedpipe(t)
	server := newSeedpipeServer(t, &fakeTMDBDetails{}, sp.URL)

	req := httptest.NewRequest(http.MethodGet, "/api/torrserver/tracks?hash="+hlsTestHash+"&index=2", nil)
	req.Header.Set("Datastar-Request", "true")
	req.AddCookie(signedIn(t, server))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	body := rec.Body.String()
	for _, want := range []string{`"audioTrack":0`, `"_mkv":false`, `"playKind":"direct"`} {
		if !strings.Contains(body, want) {
			t.Errorf("tracks answer lacks %s:\n%s", want, body)
		}
	}
	if slices.Contains(f.called(), "tracks of the MP4") {
		t.Error("asked seedpipe for the tracks of a file it cannot convert")
	}
}

// A file whose name the engine could not tell may be an MKV: its tracks
// are asked for, and the engine says whether it converts.
func TestASeedpipeFileWhoseNameIsUnknownIsStillOfferedForConversion(t *testing.T) {
	sp, _ := fakeHLSSeedpipe(t)
	server := newSeedpipeServer(t, &fakeTMDBDetails{}, sp.URL)

	req := httptest.NewRequest(http.MethodGet, "/api/torrserver/tracks?hash="+hlsTestHash+"&index=7", nil)
	req.Header.Set("Datastar-Request", "true")
	req.AddCookie(signedIn(t, server))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	body := rec.Body.String()
	if !strings.Contains(body, `"_mkv":true`) || strings.Contains(body, `"playKind"`) {
		t.Errorf("a file of unknown name should keep its HLS play:\n%s", body)
	}
}

// hlsPlayer starts a conversion of the film and returns its media's address.
func hlsPlayer(t *testing.T, server *Server) string {
	t.Helper()
	if rec := hlsCall(t, server, http.MethodPost, "/api/torrents/hls?hash="+hlsTestHash+"&index=2", `{"start_ms":90000,"audio":5}`); rec.Code != http.StatusAccepted {
		t.Fatalf("start = %d %s", rec.Code, rec.Body)
	}
	if rec := hlsCall(t, server, http.MethodGet, "/api/torrents/hls/"+hlsTestID, ""); rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body)
	}
	return "/api/torrents/stream/hls/" + hlsTestID + "/1900000000/" + hlsTestSig + "/"
}

func TestAConvertedFileCountsAsPlaying(t *testing.T) {
	ts, f := fakeHLSSeedpipe(t)
	server := newSeedpipeServer(t, &fakeTMDBDetails{}, ts.URL)
	media := hlsPlayer(t, server)
	if plays := server.plays.Active(); len(plays) != 0 {
		t.Fatalf("a conversion nobody reads plays: %+v", plays)
	}

	// The conversion begins at 1:29, the key frame before 1:30; segments are
	// as long as the film's key frames are apart.
	f.mu.Lock()
	f.manifest = "#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:0\n#EXTINF:2.5,\nsegment00000.ts\n#EXTINF:4,\nsegment00001.ts\n"
	f.mu.Unlock()
	hlsCall(t, server, http.MethodGet, media+"index.m3u8", "")
	f.mu.Lock()
	f.manifest = "#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:1\n#EXTINF:4,\nsegment00001.ts\n#EXTINF:3.5,\nsegment00002.ts\n#EXTINF:2,\nsegment00003.ts\n"
	f.mu.Unlock()
	hlsCall(t, server, http.MethodGet, media+"index.m3u8", "")
	hlsCall(t, server, http.MethodGet, media+"segment00003.ts", "")

	plays := server.plays.Active()
	if len(plays) != 1 {
		t.Fatalf("plays = %+v, want one", plays)
	}
	p := plays[0]
	if p.Hash != hlsTestHash || p.File != 2 || p.Audio != 5 || p.Kind != playback.HLS || p.Viewer != server.userFromRequest(requestAs(t, server)).Name {
		t.Errorf("play = %+v", p)
	}
	if want := 99 * time.Second; p.At != want { // 89 s + 2.5 + 4 + 3.5
		t.Errorf("it plays at %v, want %v", p.At, want)
	}
	if p.Bytes < int64(len("segment")) {
		t.Errorf("sent = %d bytes, want the segment counted", p.Bytes)
	}
}

// seedpipe leaves out the empty segments a seek begins with, and a manifest
// the player missed leaves a gap.
func TestAConversionsPositionSurvivesSegmentsNeverListed(t *testing.T) {
	var h hlsPlays
	h.start("a", playback.Request{}, time.Minute)
	read := func(lines ...string) {
		line := h.reader("a")
		for _, l := range lines {
			if got := line(l); got != l {
				t.Errorf("line %q became %q", l, got)
			}
		}
	}
	at := func(file string) time.Duration {
		play, ok := h.request("a", file)
		if !ok {
			t.Fatal("the conversion is not known")
		}
		return play.At
	}
	read("#EXTM3U", "#EXT-X-MEDIA-SEQUENCE:1", "#EXTINF:5,", "segment00001.ts", "#EXTINF:3,", "segment00002.ts")
	if got := at("segment00002.ts"); got != 65*time.Second {
		t.Errorf("segment 2 begins at %v, want 1m5s", got)
	}
	read("#EXTINF:2,", "segment00005.ts", "#EXTINF:2,", "segment00006.ts")
	if got := at("segment00006.ts"); got != 74*time.Second { // 68 s, two lost segments of 2 s, then 2 s
		t.Errorf("segment 6 begins at %v, want 1m14s", got)
	}
}

func requestAs(t *testing.T, server *Server) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(signedIn(t, server))
	return req
}

func TestAClosedConversionIsForgotten(t *testing.T) {
	ts, _ := fakeHLSSeedpipe(t)
	server := newSeedpipeServer(t, &fakeTMDBDetails{}, ts.URL)
	media := hlsPlayer(t, server)
	if rec := hlsCall(t, server, http.MethodDelete, "/api/torrents/hls/"+hlsTestID, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("close = %d", rec.Code)
	}
	hlsCall(t, server, http.MethodGet, media+"segment00000.ts", "")
	if plays := server.plays.Active(); len(plays) != 0 {
		t.Errorf("plays = %+v, want none", plays)
	}
}

// The manifest is read as it passes, so it must not come compressed in a way
// only the browser understands (a proxy in front of seedpipe may do that).
func TestAConversionsManifestIsAskedForInAFormTheAppCanRead(t *testing.T) {
	ts, f := fakeHLSSeedpipe(t)
	server := newSeedpipeServer(t, &fakeTMDBDetails{}, ts.URL)
	req := httptest.NewRequest(http.MethodGet, hlsPlayer(t, server)+"index.m3u8", nil)
	req.AddCookie(signedIn(t, server))
	req.Header.Set("Accept-Encoding", "gzip, deflate, br, zstd")
	server.ServeHTTP(httptest.NewRecorder(), req)
	if f.manifestAs != "gzip" {
		t.Errorf("the manifest was asked for as %q, want gzip only", f.manifestAs)
	}
}

func TestThePlayerPicksTheAudioTrackInTheRememberedLanguage(t *testing.T) {
	sp, _ := fakeHLSSeedpipe(t)
	server := newSeedpipeServer(t, &fakeTMDBDetails{}, sp.URL)
	for _, tc := range []struct {
		name, hash, lang, want string
	}{
		{"preferred language present", hlsTestHash, "eng", `"audioTrack":5`},
		{"no preference falls back to the first track", hlsTestHash, "", `"audioTrack":2`},
		{"unknown language falls back to the first track", hlsTestHash, "deu", `"audioTrack":2`},
		{"unreadable tracks still start playback", strings.Repeat("c", 40), "eng", `"audioTrack":0`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/torrserver/tracks?hash="+tc.hash+"&index=1&datastar="+url.QueryEscape(`{"audioLang":"`+tc.lang+`"}`), nil)
			req.Header.Set("Datastar-Request", "true")
			req.AddCookie(signedIn(t, server))
			rec := httptest.NewRecorder()
			server.ServeHTTP(rec, req)
			if !strings.Contains(rec.Body.String(), tc.want) {
				t.Errorf("want %s in:\n%s", tc.want, rec.Body.String())
			}
		})
	}
}

func TestAnEngineThatConvertsNothingStartsNoConversion(t *testing.T) {
	sp := NewSeedpipeDouble(t, SeedpipeTorrent{Hash: hlsTestHash, Title: "Movie", Files: []SeedpipeFile{{Path: "Movie/Movie.mkv", Bytes: 1000}}})
	server := newSeedpipeServer(t, &fakeTMDBDetails{}, sp.URL)
	rec := hlsCall(t, server, http.MethodPost, "/api/torrents/hls?hash="+hlsTestHash+"&index=1", `{}`)
	var answer struct{ Problem string }
	_ = json.Unmarshal(rec.Body.Bytes(), &answer)
	if rec.Code != http.StatusConflict || answer.Problem != "unavailable" {
		t.Errorf("start with conversion off = %d %s", rec.Code, rec.Body)
	}
}
