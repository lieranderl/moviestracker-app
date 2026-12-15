package torrserver

import (
	"encoding/json"
	"fmt"
	"time"
)

// EchoInfo holds TorrServer health and capability data.
type EchoInfo struct {
	Version      string `json:"version"`
	GSTAvailable bool   `json:"gst_available"`
	// GSTKnown is whether TorrServer answered the GStreamer check: when
	// false, GSTAvailable is unknown rather than a confirmed "cannot".
	GSTKnown   bool   `json:"gst_known"`
	GSTVersion string `json:"gst_version"`
	Discoverer bool   `json:"discoverer"`
	HDRTonemap bool   `json:"hdr_tonemap"`
}

// Torrent represents a summarized torrent item in the TorrServer database.
type Torrent struct {
	Hash        string  `json:"hash"`
	Title       string  `json:"title"`
	Name        string  `json:"name,omitempty"`
	Data        string  `json:"data,omitempty"`
	Poster      string  `json:"poster,omitempty"`
	Category    string  `json:"category,omitempty"`
	TorrentSize int64   `json:"torrent_size"`
	Stat        int     `json:"stat"`
	StatString  string  `json:"stat_string"`
	LoadedSize  int64   `json:"loaded_size"`
	Preloaded   int64   `json:"preloaded_bytes"`
	Download    float64 `json:"download_speed"`
	Upload      float64 `json:"upload_speed"`
	Connected   int     `json:"connected_seeders"`
	ActivePeers int     `json:"active_peers"`
	TotalPeers  int     `json:"total_peers"`
	// Downloaded and Uploaded are the torrent's data since TorrServer
	// connected it (active torrents only).
	Downloaded int64      `json:"bytes_read_data"`
	Uploaded   int64      `json:"bytes_written_data"`
	FileStats  []FileStat `json:"file_stats,omitempty"`
	// Timestamp is when the torrent was added (Unix seconds).
	Timestamp int64 `json:"timestamp,omitempty"`
}

// TMDB is the TMDB title the torrent was added for ("movie" or "tv" and
// its ID), as the web app records it in the torrent's data; kind is empty
// when the torrent has none.
func (t Torrent) TMDB() (kind string, id int) {
	var data struct {
		TMDB struct {
			ID   int    `json:"id"`
			Type string `json:"type"`
		} `json:"tmdb"`
	}
	if json.Unmarshal([]byte(t.Data), &data) != nil || data.TMDB.ID <= 0 || (data.TMDB.Type != "movie" && data.TMDB.Type != "tv") {
		return "", 0
	}
	return data.TMDB.Type, data.TMDB.ID
}

// statInDB is TorrServer's status of a torrent kept in its database but not
// running.
const statInDB = 5

// FileStat represents individual file details within a torrent.
type FileStat struct {
	ID     int    `json:"id"`
	Path   string `json:"path"`
	Length int64  `json:"length"`
}

// ProbeTrack describes an individual stream track discovered by GStreamer.
type ProbeTrack struct {
	Index    int    `json:"Index"`
	Type     string `json:"Type"` // video, audio, sub
	CapsName string `json:"CapsName"`
	Codec    string `json:"Codec"`
	Title    string `json:"Title"`
	Language string `json:"Language"`
	Width    int    `json:"Width,omitempty"`
	Height   int    `json:"Height,omitempty"`
	FPS      string `json:"FPS,omitempty"`
	Channels int    `json:"Channels,omitempty"`
	Rate     int    `json:"Rate,omitempty"`

	FrameRateNum            int    `json:"FrameRateNum,omitempty"`
	FrameRateDen            int    `json:"FrameRateDen,omitempty"`
	BitDepth                int    `json:"BitDepth,omitempty"`
	Colorimetry             string `json:"Colorimetry,omitempty"`
	VideoTransfer           string `json:"VideoTransfer,omitempty"` // pq, hlg or empty (SDR)
	IsDolbyVision           bool   `json:"IsDolbyVision,omitempty"`
	DolbyVisionProfile      int    `json:"DolbyVisionProfile,omitempty"`
	HasMasteringDisplayInfo bool   `json:"HasMasteringDisplayInfo,omitempty"`
	HasContentLightLevel    bool   `json:"HasContentLightLevel,omitempty"`
}

// ProbeResult contains parsed media metadata from GStreamer gst probe.
type ProbeResult struct {
	Container  string       `json:"Container"`
	DurationNS int64        `json:"DurationNS"`
	FileSize   int64        `json:"FileSize"`
	Tracks     []ProbeTrack `json:"Tracks"`
}

// DurationFormatted formats duration in HH:MM:SS.
func (p ProbeResult) DurationFormatted() string {
	if p.DurationNS <= 0 {
		return "N/A"
	}
	d := time.Duration(p.DurationNS)
	h := d / time.Hour
	d -= h * time.Hour
	m := d / time.Minute
	d -= m * time.Minute
	s := d / time.Second
	if h > 0 {
		return fmt.Sprintf("%02d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%02d:%02d", m, s)
}
