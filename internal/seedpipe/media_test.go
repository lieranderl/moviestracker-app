package seedpipe_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
	"github.com/lieranderl/moviestracker-app/internal/torrents"
)

// playingStatus is a torrent whose second file plays: a second reader of it
// was sent little, and a prebuffer warms it up.
const playingStatus = `{"state":"active","peers":{"connected":14,"known":230,"seeders":6},
	"transfer":{"download_bytes_per_sec":4194304,"upload_bytes_per_sec":1024,"downloaded_bytes":1114112,"uploaded_bytes":4096},
	"streams":[
		{"id":1,"file_index":1,"bytes_served":10,"health":"unknown","needed_bytes_per_sec":null,"buffer_seconds":null,"prebuffer":false},
		{"id":2,"file_index":1,"bytes_served":90000,"health":"marginal","needed_bytes_per_sec":3000000,"buffer_seconds":12.5,"prebuffer":false},
		{"id":3,"file_index":1,"bytes_served":900000,"health":"ok","needed_bytes_per_sec":3000000,"buffer_seconds":90,"prebuffer":true}]}`

func TestATorrentsLiveStatsSayHowItsFilePlays(t *testing.T) {
	f := newFake(t)
	f.status[bunnyHash] = playingStatus
	got, err := seedpipe.NewEngine(f.start().URL, token).Torrent(t.Context(), bunnyHash)
	if err != nil {
		t.Fatal(err)
	}
	if got.ActivePeers != 14 || got.TotalPeers != 230 || got.Seeders != 6 || got.DownloadRate != 4194304 || got.UploadRate != 1024 {
		t.Errorf("peers and rates = %+v", got)
	}
	want := torrents.Stream{File: 2, Health: torrents.HealthMarginal, Buffered: 12500 * time.Millisecond, BufferKnown: true, NeededRate: 3000000, Sent: 90000}
	if s, ok := got.StreamOf(2); !ok || s != want {
		t.Errorf("the playing file's stream = %+v, %v; want %+v", s, ok, want)
	}
	if s, ok := got.StreamOf(1); ok {
		t.Errorf("a file nobody plays has a stream: %+v", s)
	}
}

const filmInfo = `{"file_index":1,"path":["Film.mkv"],"size_bytes":9000000000,"content_type":"video/x-matroska","header_resident":true,
	"container":"matroska","duration_ms":7200000,"duration_source":"header","tracks":[
	{"kind":"video","codec":"V_MPEGH/ISO/HEVC","language":"und","name":null,"width":3840,"height":2160,"hdr_transfer":"PQ"},
	{"kind":"audio","codec":"A_EAC3","language":"eng","name":"Atmos","width":null,"height":null,"hdr_transfer":null}]}`

func TestAFilesMediaInfoIsReadOnceItsHeaderIsThere(t *testing.T) {
	f := newFake(t)
	f.info = map[string]string{bunnyHash + "/1": `{"file_index":1,"size_bytes":9000000000,"header_resident":false,"container":null,"duration_ms":null,"tracks":null}`}
	eng := seedpipe.NewEngine(f.start().URL, token)
	if got, err := eng.MediaInfo(t.Context(), bunnyHash, 2); err != nil || got.Ready || got.Container != "" || got.Duration != 0 {
		t.Fatalf("before its header is read = %+v, %v", got, err)
	}
	f.info[bunnyHash+"/1"] = filmInfo
	for range 2 { // kept: the header leaves seedpipe's memory as it plays
		got, err := eng.MediaInfo(t.Context(), bunnyHash, 2)
		if err != nil || !got.Ready || got.Container != "matroska" || got.Duration != 2*time.Hour || got.Bitrate() != 1e7 || len(got.Tracks) != 2 {
			t.Fatalf("media info = %+v, %v", got, err)
		}
		if v := got.Tracks[0]; v.Kind != "video" || v.Codec != "V_MPEGH/ISO/HEVC" || v.Width != 3840 || v.Height != 2160 || v.HDR != "PQ" {
			t.Errorf("video = %+v", v)
		}
		if a := got.Tracks[1]; a.Kind != "audio" || a.Language != "eng" || a.Name != "Atmos" {
			t.Errorf("audio = %+v", a)
		}
	}
	if n := f.count("/api/v1/torrents/" + bunnyHash + "/files/1/info"); n != 2 {
		t.Errorf("asked %d times, want 2: once without the header, once with", n)
	}
}

func TestStatsAndMediaABrowserReadMapAsTheEnginesOwn(t *testing.T) {
	var listed []seedpipe.Listed
	if err := json.Unmarshal([]byte(`[{"info_hash":"`+bunnyHash+`","file_count":2,"status":`+playingStatus+`}]`), &listed); err != nil {
		t.Fatal(err)
	}
	got := seedpipe.FromBrowser(listed)[0]
	if s, ok := got.StreamOf(2); !ok || s.Health != torrents.HealthMarginal || got.TotalPeers != 230 {
		t.Errorf("relayed torrent = %+v", got)
	}
	info, err := seedpipe.MediaInfoFromBrowser(json.RawMessage(filmInfo))
	if err != nil || !info.Ready || info.Tracks[0].HDR != "PQ" {
		t.Errorf("relayed media info = %+v, %v", info, err)
	}
	if info, err := seedpipe.MediaInfoFromBrowser(nil); err != nil || info.Ready {
		t.Errorf("no media info yet = %+v, %v", info, err)
	}
	tracks, err := seedpipe.TracksFromBrowser(json.RawMessage(`{"state":"ready","tracks":[{"id":"2","kind":"audio","codec":"A_AC3","language":"eng","name":null,"default":true,"forced":false,"enabled":true,"supported":true}]}`))
	if err != nil || tracks.State != torrents.TracksReady || len(tracks.Tracks) != 1 || tracks.Tracks[0].ID != 2 || !tracks.Tracks[0].Default {
		t.Errorf("relayed tracks = %+v, %v", tracks, err)
	}
}
