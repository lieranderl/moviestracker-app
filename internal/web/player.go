package web

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"

	"github.com/a-h/templ"
	"github.com/lieranderl/moviestracker-app/internal/torrents"
	"github.com/lieranderl/moviestracker-app/internal/views"
	"github.com/starfederation/datastar-go/datastar"
)

var playerHash = regexp.MustCompile(`^[a-fA-F0-9]{40}$`)

// playerData is what the browser relays: the torrent, and the file's tracks
// and media info, as the user's torrent server (Engine) sends them, and as
// Moviestracker shows them (torrent, tracks, media).
type playerData struct {
	Engine  string          `json:"engine"`
	Hash    string          `json:"hash"`
	Index   int             `json:"index"`
	Kind    string          `json:"kind"`
	Nonce   int             `json:"nonce"`
	Torrent json.RawMessage `json:"torrent"`
	Tracks  json.RawMessage `json:"tracks"`
	Media   json.RawMessage `json:"media"`

	torrent *torrents.Torrent
	tracks  []torrents.MediaTrack
	media   torrents.MediaInfo
}

func (a *app) readPlayer(w http.ResponseWriter, r *http.Request) (playerData, bool) {
	if _, ok := a.currentUser(r); !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return playerData{}, false
	}
	var data playerData
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxTorrentList)).Decode(&data)
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		http.Error(w, "Request Entity Too Large", http.StatusRequestEntityTooLarge)
		return data, false
	}
	if err != nil || !playerHash.MatchString(data.Hash) || data.Index < 1 || (data.Kind != "direct" && data.Kind != "hls") {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return data, false
	}
	t, err := relayedTorrent(data.Engine, data.Torrent)
	if err == nil {
		data.tracks, data.media, err = relayedMedia(data.Tracks, data.Media)
	}
	switch {
	case errors.Is(err, errTooLarge):
		http.Error(w, "Request Entity Too Large", http.StatusRequestEntityTooLarge)
		return data, false
	case err != nil || t.Hash != data.Hash:
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return data, false
	}
	data.torrent = &t
	w.Header().Set("Cache-Control", "no-store")
	return data, true
}

// The player relays media data, never an address or login. Rendering makes
// no network request to the visitor's torrent server.
func (a *app) handlePlayer(w http.ResponseWriter, r *http.Request) {
	data, ok := a.readPlayer(w, r)
	if !ok {
		return
	}
	sse := datastar.NewSSE(w, r)
	var audio, subs []torrents.MediaTrack
	for _, track := range data.tracks {
		if !track.Enabled || !track.Supported {
			continue
		}
		switch track.Kind {
		case "audio":
			audio = append(audio, track)
		case "subtitle":
			subs = append(subs, track)
		}
	}
	if err := sse.PatchElementTempl(views.WebPlayerControls(data.Hash, data.Index, data.Nonce, data.torrent.VideoFiles()), datastar.WithModeReplace()); err != nil {
		slog.Warn("patching player failed", "error", err)
		return
	}
	slot := func(id string, content templ.Component) templ.Component {
		return views.WebPlayerSlot(id, data.Hash, data.Index, data.Nonce, content)
	}
	for _, component := range []templ.Component{
		slot("ts-player-audio", views.TorrAudioPicker(audio, 0)),
		slot("ts-player-subtitles", views.TorrSubtitleMenu(subs)),
		slot("ts-player-playlist", views.TorrPlaylist(data.torrent.VideoFiles(), true)),
		slot("ts-player-media-info", views.TorrMediaInfo(data.media)),
	} {
		if err := sse.PatchElementTempl(component, datastar.WithModeReplace()); err != nil {
			slog.Warn("patching player controls failed", "error", err)
			return
		}
	}
	if err := sse.PatchElementTempl(views.TorrPlayerStats(data.torrent, data.Index, data.media)); err != nil {
		slog.Warn("patching player stats failed", "error", err)
	}
}

func (a *app) handlePlayerStats(w http.ResponseWriter, r *http.Request) {
	data, ok := a.readPlayer(w, r)
	if !ok {
		return
	}
	sse := datastar.NewSSE(w, r)
	if err := sse.PatchElementTempl(views.TorrMediaInfo(data.media)); err != nil {
		slog.Warn("patching media info failed", "error", err)
		return
	}
	if err := sse.PatchElementTempl(views.TorrPlayerStats(data.torrent, data.Index, data.media)); err != nil {
		slog.Warn("patching player stats failed", "error", err)
	}
}

func (a *app) handlePlayerFiles(w http.ResponseWriter, r *http.Request) {
	data, ok := a.readPlayer(w, r)
	if !ok {
		return
	}
	if err := datastar.NewSSE(w, r).PatchElementTempl(views.WebTorrent(data.torrent, a.titles.pagesOf([]torrents.Torrent{*data.torrent}))); err != nil {
		slog.Warn("patching torrent files failed", "error", err)
	}
}
