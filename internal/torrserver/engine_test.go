package torrserver_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/torrents"
	"github.com/lieranderl/moviestracker-app/internal/torrserver"
)

// fakeTorrServer answers /torrents list with list and records every add.
func fakeTorrServer(t *testing.T, list string, added *map[string]any) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/echo":
			_, _ = w.Write([]byte("MatriX.148"))
		case "/torrents":
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			switch req["action"] {
			case "list":
				_, _ = w.Write([]byte(list))
			case "add":
				if added != nil {
					*added = req
				}
				_, _ = w.Write([]byte(`{}`))
			}
		case "/settings":
			_, _ = w.Write([]byte(`{"CacheSize":104857600}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	return ts
}

func TestTorrServerTorrentsReadAsMoviestrackersOwn(t *testing.T) {
	ts := fakeTorrServer(t, `[
		{"hash":"aaaa","title":"Dune (2021)","category":"movie","data":"{\"tmdb\":{\"id\":438631,\"type\":\"movie\"}}",
		 "torrent_size":1000,"stat":3,"stat_string":"Torrent working","preloaded_bytes":52428800,"download_speed":2048,
		 "connected_seeders":4,"active_peers":6,"total_peers":40,"timestamp":1700000000,
		 "file_stats":[{"id":1,"path":"Dune/Dune.mkv","length":900}]},
		{"hash":"bbbb","name":"Severance.S01","stat":5,"stat_string":"Torrent in db"},
		{"hash":"cccc","stat":1}
	]`, nil)
	eng := torrserver.NewEngine(torrserver.NewManager(ts.URL))

	list, err := eng.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Fatalf("listed %d torrents, want 3", len(list))
	}
	dune := list[0]
	if dune.State != torrents.StateActive || dune.TMDB != (torrents.TitleRef{Kind: "movie", ID: 438631}) || dune.Category != "movie" {
		t.Errorf("Dune = state %v, tmdb %+v, category %q", dune.State, dune.TMDB, dune.Category)
	}
	if dune.Size != 1000 || dune.Buffered != 52428800 || dune.DownloadRate != 2048 || dune.Seeders != 4 || dune.TotalPeers != 40 {
		t.Errorf("Dune stats = %+v", dune)
	}
	if !dune.Added.Equal(time.Unix(1700000000, 0)) {
		t.Errorf("Dune added %v", dune.Added)
	}
	if len(dune.Files) != 1 || dune.Files[0] != (torrents.File{Number: 1, Path: "Dune/Dune.mkv", Size: 900}) {
		t.Errorf("Dune files = %+v", dune.Files)
	}
	if got := dune.BufferPercent(104857600); got != 50 {
		t.Errorf("buffer = %d%%, want 50%%", got)
	}
	if list[1].State != torrents.StateIdle || list[1].StatusLabel() != "Idle · saved" {
		t.Errorf("a torrent in TorrServer's database is %v %q", list[1].State, list[1].StatusLabel())
	}
	if !list[2].GettingInfo() {
		t.Errorf("a torrent getting its info is %v", list[2].State)
	}
}

func TestEveryTorrServerStateHasMoviestrackersState(t *testing.T) {
	for stat, want := range map[int]torrents.State{
		0: torrents.StateAdded, 1: torrents.StateResolving, 2: torrents.StatePreloading,
		3: torrents.StateActive, 4: torrents.StateClosed, 5: torrents.StateIdle, 9: torrents.StateUnknown,
	} {
		if got := torrserver.ToTorrent(torrserver.Torrent{Stat: stat}).State; got != want {
			t.Errorf("stat %d = %v, want %v", stat, got, want)
		}
	}
}

func TestATorrentTorrServerDoesNotHoldIsNotFound(t *testing.T) {
	eng := torrserver.NewEngine(torrserver.NewManager(fakeTorrServer(t, `[]`, nil).URL))
	if _, err := eng.Torrent(context.Background(), "aaaa"); !errors.Is(err, torrents.ErrNotFound) {
		t.Errorf("err = %v, want torrents.ErrNotFound", err)
	}
}

func TestATorrServerRefusingTheLoginIsUnauthorized(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer ts.Close()
	eng := torrserver.NewEngine(torrserver.NewManager(ts.URL))
	if _, err := eng.List(context.Background()); !errors.Is(err, torrents.ErrUnauthorized) {
		t.Errorf("err = %v, want torrents.ErrUnauthorized", err)
	}
}

func TestATitleAddedToTorrServerCarriesItsTMDBTitle(t *testing.T) {
	var added map[string]any
	eng := torrserver.NewEngine(torrserver.NewManager(fakeTorrServer(t, `[]`, &added).URL))
	err := eng.Add(context.Background(), torrents.Add{
		Link: "magnet:?xt=urn:btih:aaaa", Title: "Dune (2021)", Poster: "https://image.tmdb.org/p.jpg",
		Category: "movie", TMDB: torrents.TitleRef{Kind: "movie", ID: 438631},
	})
	if err != nil {
		t.Fatal(err)
	}
	if added["link"] != "magnet:?xt=urn:btih:aaaa" || added["title"] != "Dune (2021)" || added["category"] != "movie" || added["poster"] != "https://image.tmdb.org/p.jpg" {
		t.Errorf("added %v", added)
	}
	if added["data"] != `{"tmdb":{"id":438631,"type":"movie"}}` {
		t.Errorf("data = %v, want the TMDB title", added["data"])
	}
}

func TestEngineInfoSaysWhetherTorrServerConvertsToHLS(t *testing.T) {
	eng := torrserver.NewEngine(torrserver.NewManager(fakeTorrServer(t, `[]`, nil).URL))
	info, err := eng.Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if info.Name != "TorrServer" || info.Version != "MatriX.148" || !info.Online() {
		t.Errorf("info = %+v", info)
	}
	if info.HLS != (torrents.Capability{Known: true, Available: false}) {
		t.Errorf("HLS = %+v, want known and unavailable (no /gst/echo)", info.HLS)
	}
	if _, ok := info.Detail.(torrserver.EchoInfo); !ok {
		t.Errorf("detail = %T, want TorrServer's echo", info.Detail)
	}
}

func TestAFileStreamsFromTorrServerWithTheEngineLogin(t *testing.T) {
	var got *http.Request
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.WriteHeader(http.StatusPartialContent)
	}))
	defer ts.Close()
	m := torrserver.NewManager(ts.URL)
	if err := m.SetEndpoint(ts.URL, "moviestracker", "secret"); err != nil {
		t.Fatal(err)
	}
	player := httptest.NewRequest(http.MethodGet, "/x", nil)
	player.Header.Set("Range", "bytes=10-")
	req, err := torrserver.NewEngine(m).StreamRequest(context.Background(), "aaaa", 2, player)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if got.URL.Path != "/stream" || got.URL.Query().Get("link") != "aaaa" || got.URL.Query().Get("index") != "2" || !got.URL.Query().Has("play") {
		t.Errorf("streamed %s", got.URL)
	}
	if user, pass, _ := got.BasicAuth(); user != "moviestracker" || pass != "secret" || got.Header.Get("Range") != "bytes=10-" {
		t.Errorf("login %q/%q, range %q", user, pass, got.Header.Get("Range"))
	}
}
