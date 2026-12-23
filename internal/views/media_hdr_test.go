package views_test

import (
	"html"
	"strings"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/torrents"
	"github.com/lieranderl/moviestracker-app/internal/views"
)

var hdrFilm = torrents.MediaInfo{
	Ready: true, Container: "matroska", Size: 9_000_000_000, Duration: 2 * time.Hour,
	Tracks: []torrents.MediaTrack{
		{Kind: "video", Codec: "V_MPEGH/ISO/HEVC", Width: 3840, Height: 1606, HDR: "PQ"},
		{Kind: "audio", Codec: "A_EAC3", Language: "eng", Name: "Atmos"},
		{Kind: "audio", Codec: "A_AC3", Language: "rus"},
		{Kind: "subtitle", Codec: "S_TEXT/UTF8", Language: "und", Name: "Forced"},
	},
}

func TestMediaInfoListsWhatTheFileHolds(t *testing.T) {
	out := html.UnescapeString(render(t, views.TorrMediaInfo(hdrFilm)))
	for _, want := range []string{
		"Matroska (MKV)", "HEVC · 3840×1606 · HDR (PQ)", "ENG · E-AC3 · Atmos", "RUS · AC3", ">SRT · Forced<", "2:00:00", "8.38 GB", "10.0 Mbps",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("media info lacks %q:\n%s", want, out)
		}
	}
}

func TestMediaInfoSaysWhenTheFileIsStillBeingRead(t *testing.T) {
	out := render(t, views.TorrMediaInfo(torrents.MediaInfo{Container: "matroska"}))
	if !strings.Contains(out, "Reading the file") || strings.Contains(out, "<table") {
		t.Errorf("a file whose header is not read yet should say so:\n%s", out)
	}
}

func TestMediaInfoLeavesOutWhatIsNotKnown(t *testing.T) {
	out := render(t, views.TorrMediaInfo(torrents.MediaInfo{Ready: true, Container: "mp4"}))
	for _, gone := range []string{"Audio", "Duration", "Average bitrate", "Size"} {
		if strings.Contains(out, ">"+gone+"<") {
			t.Errorf("media info shows %s without a value:\n%s", gone, out)
		}
	}
}

// Wide films have fewer lines than their format's name.
func TestTheStatsRowSumsUpThePicture(t *testing.T) {
	for want, track := range map[string]torrents.MediaTrack{
		"2160p · HEVC · HDR (PQ)": hdrFilm.Tracks[0],
		"1080p · H.264":           {Kind: "video", Codec: "V_MPEG4/ISO/AVC", Width: 1920, Height: 800},
		"576p · V_REAL/RV40":      {Kind: "video", Codec: "V_REAL/RV40", Width: 720, Height: 576},
	} {
		out := html.UnescapeString(render(t, views.TorrPlayerStats(&torrents.Torrent{}, 1, torrents.MediaInfo{Tracks: []torrents.MediaTrack{track}})))
		if !strings.Contains(out, want) {
			t.Errorf("stats row lacks %q:\n%s", want, out)
		}
	}
}

func TestTheStatsRowShowsHowThePlayingFileDownloads(t *testing.T) {
	torrent := &torrents.Torrent{ActivePeers: 12, TotalPeers: 40, Seeders: 7, DownloadRate: 3 << 20, UploadRate: 1 << 19, Streams: []torrents.Stream{
		{File: 1, Health: torrents.HealthTooSlow, NeededRate: 4 << 20, Buffered: 3 * time.Second, BufferKnown: true, Sent: 5},
		{File: 2, Health: torrents.HealthOK},
	}}
	out := render(t, views.TorrPlayerStats(torrent, 1, torrents.MediaInfo{}))
	for _, want := range []string{"Peers 12/40", "Seeds 7", "3.00 MB/s", "512.00 KB/s", "Needs 4.00 MB/s", "Buffer 3 s", "Too slow", "badge-error"} {
		if !strings.Contains(out, want) {
			t.Errorf("stats row lacks %q:\n%s", want, out)
		}
	}
	// Another file, or an engine that does not tell, claims nothing.
	quiet := render(t, views.TorrPlayerStats(torrent, 3, torrents.MediaInfo{}))
	for _, gone := range []string{"Buffer", "Needs", "Too slow", "Smooth"} {
		if strings.Contains(quiet, gone) {
			t.Errorf("a file nothing is known of shows %q:\n%s", gone, quiet)
		}
	}
}

// A player that has read the file to its end has nothing ahead of it: that
// is no empty buffer, unlike in a file that downloads too slowly.
func TestAnEmptyBufferIsShownOnlyWhenPlaybackMaySuffer(t *testing.T) {
	stats := func(health torrents.Health) string {
		return render(t, views.TorrPlayerStats(&torrents.Torrent{Streams: []torrents.Stream{{File: 1, Health: health, BufferKnown: true}}}, 1, torrents.MediaInfo{}))
	}
	if out := stats(torrents.HealthOK); strings.Contains(out, "Buffer") {
		t.Errorf("a file read to its end shows an empty buffer:\n%s", out)
	}
	if out := stats(torrents.HealthTooSlow); !strings.Contains(out, "Buffer 0 s") {
		t.Errorf("a file too slow to play hides its empty buffer:\n%s", out)
	}
}
