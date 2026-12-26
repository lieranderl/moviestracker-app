package torrents_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/lieranderl/moviestracker-app/internal/torrents"
)

// A torrent the engine keeps but is not running is idle, said plainly; only
// one preloading or working (or moving data) is active.
func TestATorrentSaysPlainlyWhetherItIsIdleOrActive(t *testing.T) {
	for _, c := range []struct {
		t      torrents.Torrent
		label  string
		active bool
	}{
		{torrents.Torrent{State: torrents.StateIdle}, "Idle · saved", false},
		{torrents.Torrent{State: torrents.StateActive}, "Working", true},
		{torrents.Torrent{State: torrents.StatePreloading}, "Preload", true},
		{torrents.Torrent{State: torrents.StateClosed, DownloadRate: 1024}, "Closed", true},
		{torrents.Torrent{State: torrents.StateClosed}, "Closed", false},
		{torrents.Torrent{State: torrents.StateResolving}, "Getting Info", false},
		{torrents.Torrent{State: torrents.StateAdded}, "Added", false},
		{torrents.Torrent{State: torrents.StateFailed}, "Failed", false},
		{torrents.Torrent{}, "Dropped", false},
	} {
		if got := c.t.StatusLabel(); got != c.label {
			t.Errorf("state %d label = %q, want %q", c.t.State, got, c.label)
		}
		if got := c.t.Active(); got != c.active {
			t.Errorf("state %d (down %v) active = %t, want %t", c.t.State, c.t.DownloadRate, got, c.active)
		}
	}
}

func TestSizesAndVideoFilesAreToldForPeople(t *testing.T) {
	if torrents.FormatBytes(0) != "0 B" {
		t.Errorf("expected 0 B, got %s", torrents.FormatBytes(0))
	}
	if !strings.Contains(torrents.FormatBytes(1048576), "1.00 MB") {
		t.Errorf("expected 1.00 MB, got %s", torrents.FormatBytes(1048576))
	}
	if !torrents.IsVideoFile("test.mkv") || !torrents.IsVideoFile("movie.mp4") {
		t.Errorf("expected video files to be recognized")
	}
	// Every video seedpipe streams, 3D films and TV recordings included.
	for _, name := range []string{"Film.MK3D", "recording.trp", "recording.tp", "disc.m2t", "disc.mts", "old.mpg", "clip.ogv", "phone.3gp"} {
		if !torrents.IsVideoFile(name) {
			t.Errorf("%s is not taken for a video", name)
		}
	}
	for name, want := range map[string]bool{"Film.mkv": true, "Film.MK3D": true, "Film.mp4": false, "Film.webm": false, "mkv": false} {
		if got := torrents.IsMatroska(name); got != want {
			t.Errorf("IsMatroska(%q) = %t, want %t", name, got, want)
		}
	}
	if torrents.IsVideoFile("image.jpg") || torrents.IsVideoFile("sub.srt") {
		t.Errorf("expected non-video files to not be recognized")
	}

	torr := torrents.Torrent{
		Hash:         "abc123hash",
		Title:        "Dune Part Two",
		Seeders:      15,
		TotalPeers:   50,
		DownloadRate: 5242880,
		UploadRate:   131072,
		Files: []torrents.File{
			{Number: 1, Path: "sample.mkv", Size: 100},
			{Number: 2, Path: "movie.mkv", Size: 5000},
			{Number: 3, Path: "sub.srt", Size: 10},
		},
	}
	if torr.FormattedPeers() != "15 / 50" {
		t.Errorf("expected '15 / 50', got %q", torr.FormattedPeers())
	}
	if torr.FormattedDownloadSpeed() != "5.00 MB/s" {
		t.Errorf("expected '5.00 MB/s', got %q", torr.FormattedDownloadSpeed())
	}
	if torr.FormattedUploadSpeed() != "128.00 KB/s" {
		t.Errorf("expected '128.00 KB/s', got %q", torr.FormattedUploadSpeed())
	}
	if !strings.HasPrefix(torr.MagnetLink(), "magnet:?xt=urn:btih:abc123hash") {
		t.Errorf("expected valid magnet link, got %q", torr.MagnetLink())
	}
	if v := torr.VideoFiles(); len(v) != 2 {
		t.Errorf("expected 2 video files, got %d", len(v))
	}

	var empty torrents.Torrent
	if empty.FormattedPeers() != "0" {
		t.Errorf("expected '0', got %q", empty.FormattedPeers())
	}
	if empty.FormattedDownloadSpeed() != "0 B/s" {
		t.Errorf("expected '0 B/s', got %q", empty.FormattedDownloadSpeed())
	}
	if empty.FormattedUploadSpeed() != "0 B/s" {
		t.Errorf("expected '0 B/s', got %q", empty.FormattedUploadSpeed())
	}
	if empty.MagnetLink() != "" {
		t.Errorf("expected empty magnet link, got %q", empty.MagnetLink())
	}
}

func TestATorrentIsNamedByItsTitleElseItsNameElseItsHash(t *testing.T) {
	const hash = "fc6ff111339de219fec8631c1aa1df472739ffb2"
	if got := (torrents.Torrent{Hash: hash, Title: "Custom Title", Name: "Lanterns.S01"}).DisplayName(); got != "Custom Title" {
		t.Errorf("expected 'Custom Title', got %q", got)
	}
	clean := torrents.Torrent{Hash: hash, CleanName: "Lanterns S01", Name: "Lanterns.S01.1080p"}
	if got := clean.DisplayName(); got != "Lanterns S01" {
		t.Errorf("a torrent with a clean name is shown as %q", got)
	}
	if !strings.Contains(clean.MagnetLink(), "dn=Lanterns.S01.1080p") {
		t.Errorf("the magnet link lost the release's name: %q", clean.MagnetLink())
	}
	named := torrents.Torrent{Hash: hash, Name: "Lanterns.S01"}
	if named.DisplayName() != "Lanterns.S01" {
		t.Errorf("expected 'Lanterns.S01', got %q", named.DisplayName())
	}
	if !strings.Contains(named.MagnetLink(), "dn=Lanterns.S01") {
		t.Errorf("expected magnet link to contain dn=Lanterns.S01, got %q", named.MagnetLink())
	}
	if got := (torrents.Torrent{Hash: hash}).DisplayName(); got != hash {
		t.Errorf("expected hash as fallback, got %q", got)
	}
}

func TestStreamLinksEndWithTheFileName(t *testing.T) {
	if got := torrents.StreamFileName("abc", torrents.File{Number: 2, Path: "Season 1/ep 1.mkv"}); got != "ep 1.mkv" {
		t.Errorf("StreamFileName() = %q, want %q", got, "ep 1.mkv")
	}
	if got := torrents.StreamFileName("abc", torrents.File{Number: 1}); got != "abc" {
		t.Errorf("StreamFileName(no path) = %q, want the hash", got)
	}
}

func TestPlaylistsListEveryVideoFileThroughTheGivenLinks(t *testing.T) {
	files := []torrents.File{{Number: 1, Path: "sample.mkv"}, {Number: 2, Path: "movie.mkv"}, {Number: 3, Path: "sub.srt"}}
	playlist := torrents.GenerateM3UPlaylist("Movie", files, func(f torrents.File) string {
		return fmt.Sprintf("http://mt:8095/s/tok%d/%s", f.Number, f.Path)
	})
	want := "#EXTM3U\n#EXTINF:-1,sample.mkv\nhttp://mt:8095/s/tok1/sample.mkv\n#EXTINF:-1,movie.mkv\nhttp://mt:8095/s/tok2/movie.mkv\n"
	if playlist != want {
		t.Fatalf("playlist =\n%s\nwant\n%s", playlist, want)
	}
}
