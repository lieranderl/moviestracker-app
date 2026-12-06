package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/a-h/templ"
	"github.com/lieranderl/moviestracker-app/internal/i18n"
	"github.com/lieranderl/moviestracker-app/internal/torrents"
	"github.com/lieranderl/moviestracker-app/internal/torrserver"
	"github.com/lieranderl/moviestracker-app/internal/views"
	"github.com/starfederation/datastar-go/datastar"
)

var playerHash = regexp.MustCompile(`^[a-fA-F0-9]{40}$`)

// playerData is what the browser relays: the torrent as the user's torrent
// server sends it (Torrent, from Engine), and as Moviestracker shows it
// (torrent).
type playerData struct {
	Engine    string                  `json:"engine"`
	Hash      string                  `json:"hash"`
	Index     int                     `json:"index"`
	Kind      string                  `json:"kind"`
	Nonce     int                     `json:"nonce"`
	Torrent   json.RawMessage         `json:"torrent"`
	Probe     *torrserver.ProbeResult `json:"probe"`
	Audio     int                     `json:"audio"`
	Master    string                  `json:"master"`
	CacheSize int64                   `json:"cacheSize"`
	torrent   *torrents.Torrent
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
	if err != nil || !playerHash.MatchString(data.Hash) || data.Index < 1 || data.Audio < 0 || (data.Kind != "direct" && data.Kind != "hls") {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return data, false
	}
	if len(data.Master) > 65536 || (data.Probe != nil && len(data.Probe.Tracks) > 256) {
		http.Error(w, "Request Entity Too Large", http.StatusRequestEntityTooLarge)
		return data, false
	}
	t, err := relayedTorrent(data.Engine, data.Torrent)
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
// no network request to the visitor's TorrServer.
func (a *app) handlePlayer(w http.ResponseWriter, r *http.Request) {
	data, ok := a.readPlayer(w, r)
	if !ok {
		return
	}
	r = r.WithContext(views.WithEngineKind(r.Context(), data.Engine))
	sse := datastar.NewSSE(w, r)
	var audio, subs []torrserver.ProbeTrack
	if data.Probe != nil {
		for _, track := range data.Probe.Tracks {
			switch track.Type {
			case "audio":
				audio = append(audio, track)
			case "sub", "subtitle":
				subs = append(subs, track)
			}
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
		slot("ts-player-media-info", playerMediaInfo(data)),
	} {
		if err := sse.PatchElementTempl(component, datastar.WithModeReplace()); err != nil {
			slog.Warn("patching player controls failed", "error", err)
			return
		}
	}
	if err := sse.PatchElementTempl(views.TorrPlayerStats(data.torrent, data.CacheSize)); err != nil {
		slog.Warn("patching player stats failed", "error", err)
	}
}

func (a *app) handlePlayerStats(w http.ResponseWriter, r *http.Request) {
	data, ok := a.readPlayer(w, r)
	if !ok {
		return
	}
	r = r.WithContext(views.WithEngineKind(r.Context(), data.Engine))
	sse := datastar.NewSSE(w, r)
	if err := sse.PatchElementTempl(playerMediaInfo(data)); err != nil {
		slog.Warn("patching media info failed", "error", err)
		return
	}
	if err := sse.PatchElementTempl(views.TorrPlayerStats(data.torrent, data.CacheSize)); err != nil {
		slog.Warn("patching player stats failed", "error", err)
	}
}

func (a *app) handlePlayerFiles(w http.ResponseWriter, r *http.Request) {
	data, ok := a.readPlayer(w, r)
	if !ok {
		return
	}
	r = r.WithContext(views.WithEngineKind(r.Context(), data.Engine))
	if err := datastar.NewSSE(w, r).PatchElementTempl(views.WebTorrent(data.torrent, a.titles.pagesOf([]torrents.Torrent{*data.torrent}))); err != nil {
		slog.Warn("patching torrent files failed", "error", err)
	}
}

// handleBrowserProbe renders the shared analysis from a browser-only request.
func (a *app) handleBrowserProbe(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.currentUser(r); !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	var data struct {
		Hash  string                  `json:"hash"`
		Index int                     `json:"index"`
		Probe *torrserver.ProbeResult `json:"probe"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxTorrentList)).Decode(&data); err != nil || !playerHash.MatchString(data.Hash) || data.Index < 1 {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	if data.Probe != nil && len(data.Probe.Tracks) > 256 {
		http.Error(w, "Request Entity Too Large", http.StatusRequestEntityTooLarge)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	component := views.TorrServerProbeFragment(data.Probe)
	if data.Probe == nil {
		component = views.TorrServerProbeError(i18n.T(r.Context(), "The torrent server could not load playback information. Check the connection or login, then retry."))
	}
	if err := datastar.NewSSE(w, r).PatchElementTempl(component); err != nil {
		slog.Warn("patching media analysis failed", "error", err)
	}
}

// handleBrowserPlaylist reuses the local app's exporter. The relayed address
// is used only to format links; this handler makes no TorrServer requests.
func (a *app) handleBrowserPlaylist(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.currentUser(r); !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	var data struct {
		URL     string              `json:"url"`
		Kind    string              `json:"kind"`
		Torrent *torrserver.Torrent `json:"torrent"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxTorrentList)).Decode(&data); err != nil {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	base, err := url.Parse(data.URL)
	validURL := err == nil && base.Host != "" && (base.Scheme == "http" || base.Scheme == "https") && base.User == nil && base.RawQuery == "" && base.Fragment == "" && len(data.URL) <= 300
	validTorrent := data.Torrent != nil && playerHash.MatchString(data.Torrent.Hash)
	if !validURL || !validTorrent || (data.Kind != "direct" && data.Kind != "hls") {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	if len(data.Torrent.FileStats) > maxFilesPerTorrent {
		http.Error(w, "Request Entity Too Large", http.StatusRequestEntityTooLarge)
		return
	}
	origin := strings.TrimRight(base.String(), "/") + "/"
	torrent := torrserver.ToTorrent(*data.Torrent)
	playlist := torrents.GenerateM3UPlaylist(torrent.DisplayName(), torrent.Files, func(f torrents.File) string {
		if data.Kind == "hls" {
			return fmt.Sprintf("%sgst/%s/master.m3u8?index=%d", origin, torrent.Hash, f.Number)
		}
		return fmt.Sprintf("%sstream?link=%s&index=%d&play", origin, torrent.Hash, f.Number)
	})
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, playlist)
}

func playerMediaInfo(data playerData) templ.Component {
	var output *torrserver.HLSOutput
	if data.Master != "" {
		parsed := torrserver.ParseMasterPlaylist(data.Master)
		output = &parsed
	}
	return views.TorrMediaInfo(data.Probe, data.Audio, output)
}
