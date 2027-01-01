package seedpipe_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
	"github.com/lieranderl/moviestracker-app/internal/torrents"
)

const token = "s3cret"

// fake is a seedpipe that answers with responses captured from seedpipe
// 0.2.0 and records what Moviestracker asks of it.
type fake struct {
	t        *testing.T
	pages    []string // /api/v1/torrents, one body per page
	adds     string
	torrent  map[string]string // /api/v1/torrents/{ih}
	status   map[string]string // /api/v1/torrents/{ih}/status
	files    map[string]string // /api/v1/torrents/{ih}/files
	info     map[string]string // /api/v1/torrents/{ih}/files/{file}/info, by "{ih}/{file}"
	addReply int
	busy     bool // a 503 for a busy engine: no add job, no Location
	hls      bool // status says desktop HLS is on
	mu       sync.Mutex
	requests []*http.Request
	bodies   []string
}

func (f *fake) last() (*http.Request, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests[len(f.requests)-1], f.bodies[len(f.bodies)-1]
}

func (f *fake) count(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if r.URL.Path == path {
			n++
		}
	}
	return n
}

func (f *fake) start() *httptest.Server {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.requests = append(f.requests, r)
		f.bodies = append(f.bodies, string(body))
		f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"type":"urn:seedpipe:problem:authentication-required","status":401}`))
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/api/v1/torrents/")
		ih, rest, _ := strings.Cut(path, "/")
		switch {
		case r.URL.Path == "/api/v1/status":
			_, _ = fmt.Fprintf(w, `{"build":{"commit":"ec7b6fca55c4"},"cache":{"budget_bytes":67108864,"configured_bytes":67108864},"network":{"bt_port":61425},"profile":"desktop","torrents":1,"uptime_ms":275801,"version":"0.2.0","hls":%t}`, f.hls)
		case r.URL.Path == "/api/v1/adds":
			_, _ = w.Write([]byte(f.adds))
		case r.URL.Path == "/api/v1/torrents" && r.Method == http.MethodGet:
			page := 0
			if c := r.URL.Query().Get("cursor"); c != "" {
				page = int(c[0] - '0')
			}
			if page+1 < len(f.pages) {
				w.Header().Set("X-Next-Cursor", string(rune('0'+page+1)))
			}
			_, _ = w.Write([]byte(f.pages[page]))
		case r.URL.Path == "/api/v1/torrents" && r.Method == http.MethodPost:
			if f.addReply == http.StatusServiceUnavailable && !f.busy {
				w.Header().Set("Location", "/api/v1/adds/aaaa")
				w.Header().Set("Retry-After", "5")
			}
			w.WriteHeader(f.addReply)
		case r.Method == http.MethodDelete && rest == "":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPut && strings.HasSuffix(rest, "/resume"):
			w.WriteHeader(http.StatusNoContent)
		case rest == "" && f.torrent[ih] != "":
			_, _ = w.Write([]byte(f.torrent[ih]))
		case rest == "status" && f.status[ih] != "":
			_, _ = w.Write([]byte(f.status[ih]))
		case rest == "files" && f.files[ih] != "":
			_, _ = w.Write([]byte(f.files[ih]))
		case strings.HasSuffix(rest, "/info") && f.info[ih+"/"+strings.TrimSuffix(strings.TrimPrefix(rest, "files/"), "/info")] != "":
			_, _ = w.Write([]byte(f.info[ih+"/"+strings.TrimSuffix(strings.TrimPrefix(rest, "files/"), "/info")]))
		default:
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"type":"urn:seedpipe:problem:torrent-not-found","status":404}`))
		}
	}))
	f.t.Cleanup(ts.Close)
	return ts
}

const (
	bunny = `{"info_hash":"dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c","name":"Big Buck Bunny","size_bytes":1000000,"connected_seeders":3,
		"category":"movie","title":"Big Buck Bunny (2008)","poster_url":"https://example.org/p.jpg","description_url":"https://www.themoviedb.org/movie/10378",
		"asleep":false,"loaded":true,"persisted":true,"peers":12,"pieces_resident":250,"pieces_total":1000,"streams":1,"added_at":1796478981,
		"download_bytes_per_sec":2048,"upload_bytes_per_sec":512,"file_count":2,"health":"good","magnet_uri":"magnet:?xt=urn:btih:dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c"}`
	severance = `{"info_hash":"bbbb","name":"Severance.S01","display_title":"Severance S01","size_bytes":5000,"connected_seeders":0,"category":"series","title":"",
		"description_url":"https://www.themoviedb.org/tv/95396","asleep":true,"loaded":false,"persisted":true,"peers":0,
		"pieces_resident":0,"pieces_total":10,"streams":0,"added_at":1700000000,"download_bytes_per_sec":0,"upload_bytes_per_sec":0,"file_count":1}`
	bunnyFiles = `[{"index":0,"path":["Big Buck Bunny.en.srt"],"bytes":140,"stream":"/stream/dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c/0/Big%20Buck%20Bunny.en.srt","watched":false},
		{"index":1,"path":["Big Buck Bunny.mp4"],"bytes":276134947,"stream":"/stream/dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c/1/Big%20Buck%20Bunny.mp4",
		 "resume_position_ms":61000,"resume_in_progress":true,"watched":false}]`
	severanceFiles = `[{"index":0,"path":["Severance.S01","Severance.S01E01.mkv"],"bytes":5000,"stream":"/stream/bbbb/0/Severance.S01E01.mkv","watched":false}]`
	bunnyStatus    = `{"info_hash":"dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c","state":"active","piece_size_bytes":262144,"peers":{"connected":12},
		"transfer":{"download_bytes_per_sec":2048,"downloaded_bytes":1114112,"upload_bytes_per_sec":512,"uploaded_bytes":4096}}`
)

const bunnyHash = "dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c"

func newFake(t *testing.T) *fake {
	return &fake{
		t:        t,
		pages:    []string{`[` + bunny + `]`, `[` + severance + `]`},
		adds:     `[{"info_hash":"cccc","state":"resolving","elapsed_ms":3000,"peers_found":4,"peers_connected":1},{"info_hash":"dddd","state":"failed","error":"metadata-timeout"}]`,
		torrent:  map[string]string{bunnyHash: bunny},
		status:   map[string]string{bunnyHash: bunnyStatus},
		files:    map[string]string{bunnyHash: bunnyFiles, "bbbb": severanceFiles},
		addReply: http.StatusCreated,
	}
}

func engineFor(t *testing.T, f *fake) *seedpipe.Engine {
	t.Helper()
	return seedpipe.NewEngine(f.start().URL, token)
}

func TestSeedpipeTorrentsReadAsMoviestrackersOwn(t *testing.T) {
	f := newFake(t)
	list, err := engineFor(t, f).List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 4 {
		t.Fatalf("listed %d torrents, want both pages, the add still resolving and the one that failed", len(list))
	}
	b := list[0]
	if b.Hash != bunnyHash || b.Title != "Big Buck Bunny (2008)" || b.Name != "Big Buck Bunny" || b.Poster != "https://example.org/p.jpg" {
		t.Errorf("bunny = %+v", b)
	}
	if b.State != torrents.StateActive || b.Category != "movie" || b.TMDB != (torrents.TitleRef{Kind: "movie", ID: 10378}) {
		t.Errorf("bunny = state %v, category %q, tmdb %+v", b.State, b.Category, b.TMDB)
	}
	if b.Size != 1000000 || b.Buffered != 250000 || b.Loaded != 250000 || b.DownloadRate != 2048 || b.UploadRate != 512 || b.Seeders != 3 || b.TotalPeers != 12 || b.ActivePeers != 12 {
		t.Errorf("bunny stats = %+v", b)
	}
	if !b.Added.Equal(time.Unix(1796478981, 0)) {
		t.Errorf("bunny added %v", b.Added)
	}
	if len(b.Files) != 2 || b.Files[1] != (torrents.File{Number: 2, Path: "Big Buck Bunny.mp4", Size: 276134947}) {
		t.Errorf("bunny files = %+v", b.Files)
	}
	s := list[1]
	if s.State != torrents.StateIdle || s.Category != "tv" || s.TMDB != (torrents.TitleRef{Kind: "tv", ID: 95396}) {
		t.Errorf("an asleep series = state %v, category %q, tmdb %+v", s.State, s.Category, s.TMDB)
	}
	if s.DisplayName() != "Severance S01" || s.Name != "Severance.S01" || s.Title != "" {
		t.Errorf("a torrent without a title = %q (name %q, title %q), want seedpipe's clean name", s.DisplayName(), s.Name, s.Title)
	}
	if len(s.Files) != 1 || s.Files[0].Path != "Severance.S01/Severance.S01E01.mkv" {
		t.Errorf("severance files = %+v", s.Files)
	}
	if list[2].Hash != "cccc" || !list[2].GettingInfo() {
		t.Errorf("a magnet still resolving = %+v", list[2])
	}
	if f := list[3]; f.Hash != "dddd" || f.StatusLabel() != "Failed" || f.GettingInfo() || f.Active() {
		t.Errorf("a magnet no peer sent the info of = %+v (%s), want it listed as failed", f, f.StatusLabel())
	}
}

func TestASeedpipeTorrentsFilesAreFetchedOnce(t *testing.T) {
	f := newFake(t)
	eng := engineFor(t, f)
	for range 3 {
		if _, err := eng.List(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.count("/api/v1/torrents/" + bunnyHash + "/files"); n != 1 {
		t.Errorf("files fetched %d times, want once: a torrent's files never change", n)
	}
}

func TestOneSeedpipeTorrentCarriesItsTransferTotals(t *testing.T) {
	got, err := engineFor(t, newFake(t)).Torrent(context.Background(), bunnyHash)
	if err != nil {
		t.Fatal(err)
	}
	if got.Downloaded != 1114112 || got.Uploaded != 4096 || got.State != torrents.StateActive || len(got.Files) != 2 {
		t.Errorf("torrent = %+v", got)
	}
}

func TestATorrentSeedpipeDoesNotHoldIsNotFound(t *testing.T) {
	eng := engineFor(t, newFake(t))
	if _, err := eng.Torrent(context.Background(), "eeee"); !errors.Is(err, torrents.ErrNotFound) {
		t.Errorf("torrent: err = %v, want torrents.ErrNotFound", err)
	}
	if _, err := eng.Files(context.Background(), "eeee"); !errors.Is(err, torrents.ErrNotFound) {
		t.Errorf("files: err = %v, want torrents.ErrNotFound", err)
	}
}

func TestASeedpipeRefusingTheTokenIsUnauthorized(t *testing.T) {
	eng := seedpipe.NewEngine(newFake(t).start().URL, "wrong")
	if _, err := eng.List(context.Background()); !errors.Is(err, torrents.ErrUnauthorized) {
		t.Errorf("err = %v, want torrents.ErrUnauthorized", err)
	}
}

func TestEngineInfoSaysWhetherSeedpipeConvertsToHLSPerViewer(t *testing.T) {
	for _, on := range []bool{false, true} {
		f := newFake(t)
		f.hls = on
		eng := engineFor(t, f)
		info, err := eng.Info(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if info.Name != "seedpipe" || info.Version != "0.2.0" || !info.Online() {
			t.Errorf("info = %+v", info)
		}
		if info.HLS != (torrents.Capability{Known: true, Available: on}) {
			t.Errorf("status hls %t: HLS = %+v", on, info.HLS)
		}
		if size, err := eng.CacheSize(context.Background()); err != nil || size != 67108864 {
			t.Errorf("cache = %d, %v", size, err)
		}
	}
}

func TestATitleAddedToSeedpipeCarriesItsTMDBTitle(t *testing.T) {
	f := newFake(t)
	err := engineFor(t, f).Add(context.Background(), torrents.Add{
		Link: "magnet:?xt=urn:btih:aaaa", Title: "Severance", Poster: "https://image.tmdb.org/p.jpg",
		Category: "tv", TMDB: torrents.TitleRef{Kind: "tv", ID: 95396},
	})
	if err != nil {
		t.Fatal(err)
	}
	r, body := f.last()
	var got map[string]string
	if err := json.Unmarshal([]byte(body), &got); err != nil || r.Method != http.MethodPost || r.URL.Path != "/api/v1/torrents" {
		t.Fatalf("%s %s %q: %v", r.Method, r.URL.Path, body, err)
	}
	want := map[string]string{
		"link": "magnet:?xt=urn:btih:aaaa", "title": "Severance", "poster_url": "https://image.tmdb.org/p.jpg",
		"category": "series", "description_url": "https://www.themoviedb.org/tv/95396",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
}

func TestAMagnetSeedpipeIsStillResolvingIsAdded(t *testing.T) {
	f := newFake(t)
	f.addReply = http.StatusServiceUnavailable
	if err := engineFor(t, f).Add(context.Background(), torrents.Add{Link: "magnet:?xt=urn:btih:aaaa"}); err != nil {
		t.Errorf("err = %v: seedpipe keeps resolving the magnet, which the list shows", err)
	}
}

func TestABusySeedpipeRefusingAnAddIsAnError(t *testing.T) {
	f := newFake(t)
	f.addReply, f.busy = http.StatusServiceUnavailable, true
	if err := engineFor(t, f).Add(context.Background(), torrents.Add{Link: "https://tracker.example/a.torrent"}); err == nil {
		t.Error("seedpipe added nothing and keeps no add job, yet no error")
	}
}

func TestAMagnetSeedpipeCannotResolveIsAnError(t *testing.T) {
	f := newFake(t)
	f.addReply = http.StatusGatewayTimeout
	if err := engineFor(t, f).Add(context.Background(), torrents.Add{Link: "magnet:?xt=urn:btih:aaaa"}); err == nil {
		t.Error("a metadata timeout added nothing, yet no error")
	}
}

func TestATorrentFileUploadsToSeedpipe(t *testing.T) {
	f := newFake(t)
	if err := engineFor(t, f).Upload(context.Background(), "dune.torrent", []byte("d8:announce..."), "Dune"); err != nil {
		t.Fatal(err)
	}
	r, body := f.last()
	if r.Method != http.MethodPost || !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		t.Fatalf("%s %s", r.Method, r.Header.Get("Content-Type"))
	}
	if !strings.Contains(body, `name="torrent"; filename="dune.torrent"`) || !strings.Contains(body, "d8:announce...") || !strings.Contains(body, `name="title"`) {
		t.Errorf("body = %q", body)
	}
}

func TestRemovingATorrentDeletesItFromSeedpipe(t *testing.T) {
	f := newFake(t)
	if err := engineFor(t, f).Remove(context.Background(), bunnyHash); err != nil {
		t.Fatal(err)
	}
	if r, _ := f.last(); r.Method != http.MethodDelete || r.URL.Path != "/api/v1/torrents/"+bunnyHash {
		t.Errorf("%s %s", r.Method, r.URL.Path)
	}
}

func TestAFileStreamsFromSeedpipeWithTheToken(t *testing.T) {
	var got *http.Request
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.WriteHeader(http.StatusPartialContent)
	}))
	defer ts.Close()
	player := httptest.NewRequest(http.MethodGet, "/x", nil)
	player.Header.Set("Range", "bytes=10-")
	req, err := seedpipe.NewEngine(ts.URL, token).StreamRequest(context.Background(), bunnyHash, 2, player)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if got.URL.Path != "/stream/"+bunnyHash+"/1" {
		t.Errorf("streamed %s, want seedpipe's 0-based file 1", got.URL.Path)
	}
	if got.Header.Get("Authorization") != "Bearer "+token || got.Header.Get("Range") != "bytes=10-" {
		t.Errorf("auth %q, range %q", got.Header.Get("Authorization"), got.Header.Get("Range"))
	}
}

func TestSeedpipeKeepsWhereAFileWasLeft(t *testing.T) {
	f := newFake(t)
	eng := engineFor(t, f)
	if err := eng.SaveResume(context.Background(), bunnyHash, 2, 90*time.Second, 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	r, body := f.last()
	if r.Method != http.MethodPut || r.URL.Path != "/api/v1/torrents/"+bunnyHash+"/files/1/resume" || body != `{"duration_ms":7200000,"position_ms":90000}` {
		t.Errorf("%s %s %s", r.Method, r.URL.Path, body)
	}
	at, err := eng.Resume(context.Background(), bunnyHash, 2)
	if err != nil || at != 61*time.Second {
		t.Errorf("resume = %v, %v; want seedpipe's 61s", at, err)
	}
	if at, err := eng.Resume(context.Background(), bunnyHash, 1); err != nil || at != 0 {
		t.Errorf("a file never played resumes at %v, %v", at, err)
	}
}

func TestTheSeedpipeEndpointCanChange(t *testing.T) {
	first, second := newFake(t), newFake(t)
	second.pages = []string{`[` + severance + `]`}
	eng := seedpipe.NewEngine(first.start().URL, token)
	url := second.start().URL
	if err := eng.SetEndpoint(url, token); err != nil {
		t.Fatal(err)
	}
	if got, _ := eng.Endpoint(); got != url {
		t.Errorf("endpoint = %q, want %q", got, url)
	}
	list, err := eng.List(context.Background())
	if err != nil || len(list) != 3 || list[0].Hash != "bbbb" {
		t.Errorf("list after the switch = %+v, %v", list, err)
	}
	if err := eng.SetEndpoint("ftp://x", token); err == nil {
		t.Error("an ftp address was taken")
	}
}

func TestTorrentsABrowserReadFromSeedpipeReadAsMoviestrackersOwn(t *testing.T) {
	raw := `[{` + strings.TrimPrefix(bunny, "{")[:len(bunny)-2] + `,"files":` + bunnyFiles + `},` +
		`{"info_hash":"cccc","file_count":0},{"info_hash":"dddd","file_count":0,"state":"failed"}]`
	var listed []seedpipe.Listed
	if err := json.Unmarshal([]byte(raw), &listed); err != nil {
		t.Fatal(err)
	}
	list := seedpipe.FromBrowser(listed)
	if len(list) != 3 {
		t.Fatalf("got %d torrents", len(list))
	}
	b := list[0]
	if b.Hash != bunnyHash || b.Title != "Big Buck Bunny (2008)" || b.State != torrents.StateActive || b.TMDB != (torrents.TitleRef{Kind: "movie", ID: 10378}) || b.Buffered != 250000 {
		t.Errorf("bunny = %+v", b)
	}
	if len(b.Files) != 2 || b.Files[1] != (torrents.File{Number: 2, Path: "Big Buck Bunny.mp4", Size: 276134947}) {
		t.Errorf("bunny files = %+v", b.Files)
	}
	if list[1].Hash != "cccc" || !list[1].GettingInfo() {
		t.Errorf("a magnet still resolving = %+v", list[1])
	}
	if f := list[2]; f.Hash != "dddd" || f.StatusLabel() != "Failed" || f.GettingInfo() {
		t.Errorf("a magnet no peer sent the info of = %+v (%s), want it failed", f, f.StatusLabel())
	}
}
