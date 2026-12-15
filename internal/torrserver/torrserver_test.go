package torrserver_test

import (
	"encoding/json"
	"testing"

	"github.com/lieranderl/moviestracker-app/internal/torrserver"
)

func TestAProbeReadsItsTracksAndDuration(t *testing.T) {
	var res torrserver.ProbeResult
	if err := json.Unmarshal([]byte(`{
		"DurationNS": 60000000000,
		"FileSize": 1048576,
		"Container": "Matroska",
		"Tracks": [
			{"Index": 0, "Type": "video", "CapsName": "video/x-h265", "Width": 1920, "Height": 1080},
			{"Index": 0, "Type": "audio", "CapsName": "audio/x-ac3", "Title": "English", "Language": "en"},
			{"Index": 0, "Type": "subtitle", "CapsName": "text/x-raw", "Title": "Full", "Language": "en"}
		]
	}`), &res); err != nil {
		t.Fatal(err)
	}
	if res.Container != "Matroska" || len(res.Tracks) != 3 {
		t.Fatalf("probe = %+v", res)
	}
	if res.DurationFormatted() != "01:00" {
		t.Errorf("expected 01:00 duration, got %q", res.DurationFormatted())
	}
	if (torrserver.ProbeResult{}).DurationFormatted() != "N/A" {
		t.Errorf("an unknown duration is not N/A")
	}
}

func TestMasterPlaylistDescribesHLSOutput(t *testing.T) {
	master := `#EXTM3U
#EXT-X-VERSION:7

#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID="subs",NAME="Forced",LANGUAGE="ru",DEFAULT=NO,AUTOSELECT=YES,FORCED=NO,URI="/gst/h/subs/0.m3u8"
#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID="subs",NAME="Full",LANGUAGE="en",DEFAULT=NO,AUTOSELECT=YES,FORCED=NO,URI="/gst/h/subs/1.m3u8"

#EXT-X-STREAM-INF:BANDWIDTH=38546893,AVERAGE-BANDWIDTH=25697929,RESOLUTION=3840x1606,FRAME-RATE=24,CODECS="hvc1.2.4.H150.B0,mp4a.40.2",VIDEO-RANGE=PQ,SUBTITLES="subs"
/gst/h/video.m3u8?audio=0
`
	got := torrserver.ParseMasterPlaylist(master)
	want := torrserver.HLSOutput{
		VideoCodec: "hvc1.2.4.H150.B0", AudioCodec: "mp4a.40.2",
		Width: 3840, Height: 1606, FrameRate: "24", VideoRange: "PQ",
		Bandwidth: 38546893, AverageBandwidth: 25697929, Subtitles: 2,
	}
	if got != want {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}
