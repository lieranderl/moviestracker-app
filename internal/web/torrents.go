package web

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/starfederation/datastar-go/datastar"

	"github.com/lieranderl/moviestracker-app/internal/torrents"
	"github.com/lieranderl/moviestracker-app/internal/views"
)

// maxTorrentList bounds a posted torrent list: hundreds of torrents with
// their files fit well within it. A list's torrents and each torrent's
// files are bounded too, as tiny ones would fit by the hundred thousand and
// each is rendered.
const (
	maxTorrentList     = 2 << 20
	maxTorrents        = 500
	maxFilesPerTorrent = 5000
	maxMediaTracks     = 256 // of one file
)

// handleTorrents renders the torrents the user's browser read from their
// torrent server (tsList), into #ts-torrents. This server never reaches it.
func (a *app) handleTorrents(w http.ResponseWriter, r *http.Request) {
	list, ok := a.readTorrents(w, r)
	if !ok {
		return
	}
	page, matching := a.titlePages(list)
	sse := datastar.NewSSE(w, r)
	if err := sse.PatchElementTempl(views.WebTorrents(list, page)); err != nil {
		slog.Warn("patching torrents failed", "error", err)
		return
	}
	if err := sse.MarshalAndPatchSignals(map[string]bool{"_tsListMatching": matching}); err != nil {
		slog.Warn("patching torrent matching failed", "error", err)
	}
}

// handleRecentTorrents renders home's row of the torrents last added to the
// torrent server the browser listed.
func (a *app) handleRecentTorrents(w http.ResponseWriter, r *http.Request) {
	list, ok := a.readTorrents(w, r)
	if !ok {
		return
	}
	page, matching := a.titlePages(list)
	sse := datastar.NewSSE(w, r)
	if err := sse.PatchElementTempl(views.RecentTorrents(list, page)); err != nil {
		slog.Warn("patching recent torrents failed", "error", err)
		return
	}
	if err := sse.MarshalAndPatchSignals(map[string]bool{"_tsRecentMatching": matching}); err != nil {
		slog.Warn("patching recent torrent matching failed", "error", err)
	}
}

// readTorrents is the signed-in visitor's torrent list the browser posted,
// within bounds; otherwise it answers the request and returns false. The browser posts the list as
// the user's torrent server sends it.
func (a *app) readTorrents(w http.ResponseWriter, r *http.Request) ([]torrents.Torrent, bool) {
	if _, ok := a.currentUser(r); !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return nil, false
	}
	var list struct {
		Engine   string          `json:"engine"`
		Torrents json.RawMessage `json:"torrents"`
	}
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxTorrentList)).Decode(&list)
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		http.Error(w, "Request Entity Too Large", http.StatusRequestEntityTooLarge)
		return nil, false
	}
	if err != nil {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return nil, false
	}
	if len(list.Torrents) == 0 {
		list.Torrents = json.RawMessage("[]")
	}
	mapped, err := relayedTorrents(list.Engine, list.Torrents)
	switch {
	case errors.Is(err, errTooLarge):
		http.Error(w, "Request Entity Too Large", http.StatusRequestEntityTooLarge)
		return nil, false
	case err != nil:
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return nil, false
	}
	return mapped, true
}
