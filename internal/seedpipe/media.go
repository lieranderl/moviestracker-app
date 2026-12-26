package seedpipe

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/torrents"
)

// torrentStatus is seedpipe's GET /api/v1/torrents/{ih}/status, as far as
// Moviestracker reads it. A stored torrent has no peers or transfer.
type torrentStatus struct {
	Peers *struct {
		Connected int `json:"connected"`
		Known     int `json:"known"`
		Seeders   int `json:"seeders"`
	} `json:"peers"`
	Transfer *struct {
		DownloadRate int64 `json:"download_bytes_per_sec"`
		UploadRate   int64 `json:"upload_bytes_per_sec"`
		Downloaded   int64 `json:"downloaded_bytes"`
		Uploaded     int64 `json:"uploaded_bytes"`
	} `json:"transfer"`
	Streams []struct {
		FileIndex     int      `json:"file_index"`
		BytesServed   int64    `json:"bytes_served"`
		Health        string   `json:"health"`
		NeededRate    *int64   `json:"needed_bytes_per_sec"`
		BufferSeconds *float64 `json:"buffer_seconds"`
		Prebuffer     bool     `json:"prebuffer"`
	} `json:"streams"`
}

var healths = map[string]torrents.Health{
	"ok": torrents.HealthOK, "marginal": torrents.HealthMarginal, "too_slow": torrents.HealthTooSlow,
}

// addTo completes t, mapped from its summary, with its live stats. Older
// seedpipes leave some of them out: the summary's then stand.
func (st *torrentStatus) addTo(t *torrents.Torrent) {
	if p := st.Peers; p != nil {
		t.ActivePeers = p.Connected
		t.TotalPeers = max(p.Known, p.Connected, t.TotalPeers)
		t.Seeders = max(p.Seeders, t.Seeders)
	}
	if tr := st.Transfer; tr != nil {
		t.DownloadRate, t.UploadRate = float64(tr.DownloadRate), float64(tr.UploadRate)
		t.Downloaded, t.Uploaded = tr.Downloaded, tr.Uploaded
	}
	for _, s := range st.Streams {
		if s.Prebuffer {
			continue // warming the file up, not playing it
		}
		out := torrents.Stream{File: s.FileIndex + 1, Health: healths[s.Health], Sent: s.BytesServed}
		if s.NeededRate != nil {
			out.NeededRate = float64(*s.NeededRate)
		}
		if s.BufferSeconds != nil {
			out.Buffered, out.BufferKnown = time.Duration(*s.BufferSeconds*float64(time.Second)), true
		}
		t.Streams = append(t.Streams, out)
	}
}

// mediaInfo is seedpipe's MediaInfo.
type mediaInfo struct {
	SizeBytes      int64  `json:"size_bytes"`
	HeaderResident bool   `json:"header_resident"`
	Container      string `json:"container"`
	DurationMS     int64  `json:"duration_ms"`
	Tracks         []struct {
		Kind        string `json:"kind"`
		Codec       string `json:"codec"`
		Language    string `json:"language"`
		Name        string `json:"name"`
		Width       int    `json:"width"`
		Height      int    `json:"height"`
		HDRTransfer string `json:"hdr_transfer"`
	} `json:"tracks"`
}

func (m mediaInfo) toMediaInfo() torrents.MediaInfo {
	out := torrents.MediaInfo{
		Ready: m.HeaderResident, Container: m.Container, Size: m.SizeBytes,
		Duration: time.Duration(m.DurationMS) * time.Millisecond,
	}
	for _, t := range m.Tracks {
		out.Tracks = append(out.Tracks, torrents.MediaTrack{
			Kind: t.Kind, Codec: t.Codec, Language: t.Language, Name: t.Name,
			Width: t.Width, Height: t.Height, HDR: t.HDRTransfer,
		})
	}
	return out
}

// MediaInfo is what file n (1-based) of a torrent is, from the header
// seedpipe holds in memory. Once read it is kept: a file never changes, and
// its header leaves seedpipe's memory as the film plays on.
func (e *Engine) MediaInfo(ctx context.Context, hash string, n int) (torrents.MediaInfo, error) {
	key := hash + "/" + strconv.Itoa(n)
	e.mu.Lock()
	info, ok := e.media[key]
	e.mu.Unlock()
	if ok {
		return info, nil
	}
	c, err := e.client()
	if err != nil {
		return torrents.MediaInfo{}, err
	}
	path, err := filePath(hash, n)
	if err != nil {
		return torrents.MediaInfo{}, err
	}
	var raw mediaInfo
	if _, err := c.get(ctx, path+"/info", &raw); err != nil {
		return torrents.MediaInfo{}, err
	}
	info = raw.toMediaInfo()
	if info.Ready && e.c.Load() == c {
		e.mu.Lock()
		if len(e.media) >= maxMediaKept {
			clear(e.media)
		}
		e.media[key] = info
		e.mu.Unlock()
	}
	return info, nil
}

// maxMediaKept bounds the files whose info the engine keeps.
const maxMediaKept = 500

var _ torrents.MediaInspector = (*Engine)(nil)

// MediaInfoFromBrowser maps the MediaInfo a browser read from seedpipe for
// the web app, as the engine maps its own; no info yet is not Ready.
func MediaInfoFromBrowser(raw json.RawMessage) (torrents.MediaInfo, error) {
	var m mediaInfo
	if len(raw) == 0 {
		return torrents.MediaInfo{}, nil
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return torrents.MediaInfo{}, err
	}
	return m.toMediaInfo(), nil
}

// TracksFromBrowser maps the MediaTracks a browser read from seedpipe.
func TracksFromBrowser(raw json.RawMessage) (torrents.MediaTracks, error) {
	var m mediaTracks
	if len(raw) == 0 {
		return torrents.MediaTracks{}, nil
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return torrents.MediaTracks{}, err
	}
	return m.toMediaTracks(), nil
}
