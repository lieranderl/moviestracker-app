package web

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/starfederation/datastar-go/datastar"

	"github.com/lieranderl/moviestracker-app/internal/handlers"
	"github.com/lieranderl/moviestracker-app/internal/i18n"
	"github.com/lieranderl/moviestracker-app/internal/store"
	"github.com/lieranderl/moviestracker-app/internal/views"
)

// handleTorrentServerPage lists the user's torrent servers; their browser does the
// rest (static/torrent-server.js).
func (a *app) handleTorrentServerPage(w http.ResponseWriter, r *http.Request) {
	user, ok := a.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	servers, err := a.cfg.Store.TorrentServers(ctx, user.ID)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err != nil {
		slog.Warn("reading torrent servers failed", "error", handlers.LogError(err))
		w.WriteHeader(http.StatusServiceUnavailable)
		if err := views.WebTorrentServersFailed(a.catalogUser(r)).Render(r.Context(), w); err != nil {
			slog.Warn("render failed", "page", "streaming", "error", err)
		}
		return
	}
	page := r.Context()
	if play, ok := a.progress.PlayRequest(r); ok {
		page = views.WithPlayRequest(page, play)
	}
	if err := views.WebTorrentServerPage(a.catalogUser(r), servers).Render(page, w); err != nil {
		slog.Warn("render failed", "page", "streaming", "error", err)
	}
}

func (a *app) handleTorrentServerSelector(w http.ResponseWriter, r *http.Request) {
	user, ok := a.currentUser(r)
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	servers, err := a.cfg.Store.TorrentServers(ctx, user.ID)
	if err != nil {
		slog.Warn("reading torrent servers failed", "error", handlers.LogError(err))
		w.Header().Set("Cache-Control", "no-store")
		if err := datastar.NewSSE(w, r).PatchElementTempl(views.WebSourceSelectorError()); err != nil {
			slog.Warn("patching the server selector failed", "error", err)
		}
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if err := datastar.NewSSE(w, r).PatchElementTempl(views.WebSourceSelector(servers)); err != nil {
		slog.Warn("patching the server selector failed", "error", err)
	}
}

// torrentServerSignals are the server form's fields; its token is never sent.
// EditURL is the address of the server the form was
// opened on, as this page knows it; empty when adding. Selected is the
// picked server's address.
type torrentServerSignals struct {
	Name     string `json:"tsName"`
	URL      string `json:"tsUrl"`
	EditURL  string `json:"tsEditUrl"`
	Selected string `json:"tsSelected"`
}

// explainUnsavedServer tells in the server form why it was not saved.
func explainUnsavedServer(ctx context.Context, sse *datastar.ServerSentEventGenerator, err error) {
	msg := i18n.T(ctx, "The server could not be saved. Please try again.")
	if errors.Is(err, store.ErrInvalidTorrentServer) {
		msg = i18n.T(ctx, "Enter the server's web address, such as http://localhost:7373 or https://nas.example:7373.")
	} else {
		slog.Warn("saving a torrent server failed", "error", handlers.LogError(err))
	}
	if err := sse.MarshalAndPatchSignals(map[string]string{"tsFormError": msg}); err != nil {
		slog.Warn("patching the server form failed", "error", err)
	}
}

// finishServerForm ends the form that saved a server, whose token only the
// browser has. First the browser keeps it for the saved address ($_tsSaved),
// in a patch of its own so that the checks the rest starts use it. Then the
// list follows, the form closes empty, the picked server is checked
// ($_tsRecheck: its token may be all that changed), and the token of the
// address the form edited is forgotten ($tsForget) if no server is there now.
func finishServerForm(sse *datastar.ServerSentEventGenerator, form torrentServerSignals, saved store.TorrentServer, pick bool, servers []store.TorrentServer) {
	if err := sse.MarshalAndPatchSignals(map[string]string{"_tsSaved": saved.URL}); err != nil {
		slog.Warn("patching the saved server failed", "error", err)
		return
	}
	patchServerList(sse, servers)
	signals := map[string]any{
		"tsAddOpen": false, "_tsEditID": "", "tsEditUrl": "", "_tsKept": false,
		"tsName": "", "tsUrl": "", "_tsToken": "", "tsFormError": "",
	}
	if form.EditURL != "" && !slices.ContainsFunc(servers, func(s store.TorrentServer) bool { return s.URL == form.EditURL }) {
		signals["tsForget"] = form.EditURL
	}
	if pick {
		signals["tsSelected"] = saved.URL
		signals["_tsRecheck"] = time.Now().UnixMilli()
	}
	if err := sse.MarshalAndPatchSignals(signals); err != nil {
		slog.Warn("patching the server form failed", "error", err)
	}
}

// handleAddTorrentServer keeps a server's address, picks it in the
// browser, and clears the form; an address that is not one is explained.
func (a *app) handleAddTorrentServer(w http.ResponseWriter, r *http.Request) {
	user, ok := a.currentUser(r)
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	var form torrentServerSignals
	if err := datastar.ReadSignals(r, &form); err != nil {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	sse := datastar.NewSSE(w, r)
	servers, err := a.cfg.Store.TorrentServers(ctx, user.ID)
	if err != nil {
		explainUnsavedServer(r.Context(), sse, err)
		return
	}
	saved, err := a.cfg.Store.SaveTorrentServer(ctx, user.ID, store.TorrentServer{Name: form.Name, URL: form.URL, Engine: store.EngineSeedpipe})
	if err != nil {
		explainUnsavedServer(r.Context(), sse, err)
		return
	}
	finishServerForm(sse, form, saved, true, append(servers, saved))
}

// handleEditTorrentServer changes the name and address of one of the user's
// servers. One saved as a TorrServer can only be removed.
func (a *app) handleEditTorrentServer(w http.ResponseWriter, r *http.Request) {
	user, ok := a.currentUser(r)
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	var form torrentServerSignals
	if err := datastar.ReadSignals(r, &form); err != nil {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	sse := datastar.NewSSE(w, r)
	servers, err := a.cfg.Store.TorrentServers(ctx, user.ID)
	if err != nil {
		explainUnsavedServer(r.Context(), sse, err)
		return
	}
	i := slices.IndexFunc(servers, func(s store.TorrentServer) bool { return s.ID == r.PathValue("id") && s.Supported() })
	if i < 0 {
		// Saving would add it back unasked: the form becomes Add server
		// instead, still with the token kept for the server ($tsEditUrl).
		patchServerList(sse, servers)
		if err := sse.MarshalAndPatchSignals(map[string]any{
			"_tsEditID":   "",
			"tsFormError": i18n.T(r.Context(), "This server is no longer in your list. Save to add it again."),
		}); err != nil {
			slog.Warn("patching the server form failed", "error", err)
		}
		return
	}
	saved, err := a.cfg.Store.SaveTorrentServer(ctx, user.ID, store.TorrentServer{ID: servers[i].ID, Name: form.Name, URL: form.URL, Engine: store.EngineSeedpipe})
	if err != nil {
		explainUnsavedServer(r.Context(), sse, err)
		return
	}
	servers[i] = saved
	finishServerForm(sse, form, saved, form.Selected != "" && form.Selected == form.EditURL, servers)
}

// handleRemoveTorrentServer forgets one of the user's servers. Once it is
// gone, the browser forgets its token ($tsForget) and, if it was the one
// picked ($tsSelected), picks the first left to stream from, if any.
func (a *app) handleRemoveTorrentServer(w http.ResponseWriter, r *http.Request) {
	user, ok := a.currentUser(r)
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	var picked struct {
		Selected string `json:"tsSelected"`
	}
	if err := datastar.ReadSignals(r, &picked); err != nil {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	id := r.PathValue("id")
	servers, err := a.cfg.Store.TorrentServers(ctx, user.ID)
	if err == nil {
		err = a.cfg.Store.RemoveTorrentServer(ctx, user.ID, id)
	}
	if err != nil {
		slog.Warn("removing a torrent server failed", "error", handlers.LogError(err))
		http.Error(w, i18n.T(r.Context(), "The server could not be removed. Please try again."), http.StatusServiceUnavailable)
		return
	}
	signals := map[string]string{}
	var left []store.TorrentServer
	for _, s := range servers {
		if s.ID == id {
			signals["tsForget"] = s.URL
			if s.URL == picked.Selected {
				signals["tsSelected"] = ""
			}
		} else {
			left = append(left, s)
		}
	}
	// Another server at the address still uses its token, and the pick.
	if slices.ContainsFunc(left, func(s store.TorrentServer) bool { return s.Supported() && s.URL == signals["tsForget"] }) {
		clear(signals)
	}
	if _, repick := signals["tsSelected"]; repick {
		if i := slices.IndexFunc(left, store.TorrentServer.Supported); i >= 0 {
			signals["tsSelected"] = left[i].URL
		}
	}
	sse := datastar.NewSSE(w, r)
	patchServerList(sse, left)
	if len(signals) > 0 {
		if err := sse.MarshalAndPatchSignals(signals); err != nil {
			slog.Warn("patching the server pick failed", "error", err)
		}
	}
}

// patchServerList sends the user's servers and the bar that names the
// picked one.
func patchServerList(sse *datastar.ServerSentEventGenerator, servers []store.TorrentServer) {
	if err := sse.PatchElementTempl(views.WebTorrentServers(servers)); err != nil {
		slog.Warn("patching torrent servers failed", "error", err)
		return
	}
	if err := sse.PatchElementTempl(views.WebTorrentServerBar(servers)); err != nil {
		slog.Warn("patching the server bar failed", "error", err)
	}
}

// Relays batch outcome only; torrent server requests and tokens stay in the browser.
func (a *app) handleBrowserAddResult(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.currentUser(r); !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	var data struct {
		Added   int      `json:"added"`
		Refused []string `json:"refused"`
		Failed  []string `json:"failed"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10)).Decode(&data); err != nil || data.Added < 0 || data.Added > 10000 || len(data.Refused)+len(data.Failed) > 1000 {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	message, kind := handlers.TorrentAddResult(r.Context(), store.EngineSeedpipe, data.Added, data.Refused, data.Failed)
	sse := datastar.NewSSE(w, r)
	inline := message
	if kind == "success" {
		inline = ""
	}
	if err := sse.PatchElementTempl(views.TorrentServerAlertFragment(inline, kind, "torr-add-result")); err != nil {
		slog.Warn("patching inline add result failed", "error", err)
		return
	}
	if err := sse.PatchElementTempl(views.TorrentServerAlertFragment(message, kind)); err != nil {
		slog.Warn("patching add result failed", "error", err)
	}
}
