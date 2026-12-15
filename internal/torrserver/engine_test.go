package torrserver_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/torrents"
	"github.com/lieranderl/moviestracker-app/internal/torrserver"
)

// TorrServer's /torrents list, as its API or the browser sends it, reads as
// Moviestracker's own torrents.
func TestTorrServerTorrentsReadAsMoviestrackersOwn(t *testing.T) {
	var sent []torrserver.Torrent
	if err := json.Unmarshal([]byte(`[
		{"hash":"aaaa","title":"Dune (2021)","category":"movie","data":"{\"tmdb\":{\"id\":438631,\"type\":\"movie\"}}",
		 "torrent_size":1000,"stat":3,"stat_string":"Torrent working","preloaded_bytes":52428800,"download_speed":2048,
		 "connected_seeders":4,"active_peers":6,"total_peers":40,"timestamp":1700000000,
		 "file_stats":[{"id":1,"path":"Dune/Dune.mkv","length":900}]},
		{"hash":"bbbb","name":"Severance.S01","stat":5,"stat_string":"Torrent in db"},
		{"hash":"cccc","stat":1}
	]`), &sent); err != nil {
		t.Fatal(err)
	}
	list := torrserver.ToTorrents(sent)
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
	if list[1].State != torrents.StateIdle || list[1].StatusLabel() != "Idle · saved" || list[1].DisplayName() != "Severance.S01" {
		t.Errorf("a torrent in TorrServer's database is %v %q %q", list[1].State, list[1].StatusLabel(), list[1].DisplayName())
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

func TestOnlyTorrServersInfoCarriesItsEcho(t *testing.T) {
	echo := torrserver.EchoInfo{Version: "MatriX.148", GSTKnown: true}
	if got := torrserver.EchoOf(torrents.Info{Name: "TorrServer", Version: echo.Version, Detail: echo}); got != echo {
		t.Errorf("echo of TorrServer's info = %+v, want %+v", got, echo)
	}
	if torrserver.EchoOf(torrents.Info{Name: "seedpipe"}) != (torrserver.EchoInfo{}) {
		t.Errorf("another engine's info carries a TorrServer echo")
	}
}
