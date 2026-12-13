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

// handleTorrServerPage lists the user's TorrServers; their browser does the
// rest (static/torrserver.js).
func (a *app) handleTorrServerPage(w http.ResponseWriter, r *http.Request) {
	user, ok := a.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	servers, err := a.cfg.Store.TorrServers(ctx, user.ID)
	if err != nil {
		slog.Warn("reading TorrServers failed", "error", handlers.LogError(err))
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	page := r.Context()
	if play, ok := a.progress.PlayRequest(r); ok {
		page = views.WithPlayRequest(page, play)
	}
	if err := views.WebTorrServerPage(a.catalogUser(r), servers, handlers.BrowserSettingsSections()).Render(page, w); err != nil {
		slog.Warn("render failed", "page", "torrserver", "error", err)
	}
}

func (a *app) handleTorrServerSelector(w http.ResponseWriter, r *http.Request) {
	user, ok := a.currentUser(r)
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	servers, err := a.cfg.Store.TorrServers(ctx, user.ID)
	if err != nil {
		slog.Warn("reading TorrServers failed", "error", handlers.LogError(err))
		w.Header().Set("Cache-Control", "no-store")
		if err := datastar.NewSSE(w, r).PatchElementTempl(views.WebSourceSelectorError()); err != nil {
			slog.Warn("patching the TorrServer selector failed", "error", err)
		}
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if err := datastar.NewSSE(w, r).PatchElementTempl(views.WebSourceSelector(servers)); err != nil {
		slog.Warn("patching the TorrServer selector failed", "error", err)
	}
}

// torrServerSignals are the server form's fields; its login or token is
// never sent. Engine is store.EngineSeedpipe or empty (TorrServer), and only
// a new server's counts. EditURL is the address of the server the form was
// opened on, as this page knows it; empty when adding. Selected is the
// picked server's address.
type torrServerSignals struct {
	Name     string `json:"tsName"`
	URL      string `json:"tsUrl"`
	Engine   string `json:"tsEngine"`
	EditURL  string `json:"tsEditUrl"`
	Selected string `json:"tsSelected"`
}

// explainUnsavedServer tells in the server form why it was not saved.
func explainUnsavedServer(ctx context.Context, sse *datastar.ServerSentEventGenerator, err error) {
	msg := i18n.T(ctx, "The server could not be saved. Please try again.")
	if errors.Is(err, store.ErrInvalidTorrServer) {
		msg = i18n.T(ctx, "Enter the server's web address, such as http://localhost:8090 or https://nas.example:8091.")
	} else {
		slog.Warn("saving a TorrServer failed", "error", handlers.LogError(err))
	}
	if err := sse.MarshalAndPatchSignals(map[string]string{"tsFormError": msg}); err != nil {
		slog.Warn("patching the TorrServer form failed", "error", err)
	}
}

// finishServerForm ends the form that saved a server, whose login only the
// browser has. First the browser keeps it for the saved address ($_tsSaved),
// in a patch of its own so that the checks the rest starts use it. Then the
// list follows, the form closes empty, the picked server is checked
// ($_tsRecheck: its login may be all that changed), and the login of the
// address the form edited is forgotten ($tsForget) if no server is there now.
func finishServerForm(sse *datastar.ServerSentEventGenerator, form torrServerSignals, saved store.TorrServer, pick bool, servers []store.TorrServer) {
	if err := sse.MarshalAndPatchSignals(map[string]string{"_tsSaved": saved.URL}); err != nil {
		slog.Warn("patching the saved TorrServer failed", "error", err)
		return
	}
	patchServerList(sse, servers)
	signals := map[string]any{
		"tsAddOpen": false, "_tsEditID": "", "tsEditUrl": "", "_tsKept": false, "_tsKeptUser": "",
		"tsName": "", "tsUrl": "", "_tsUser": "", "_tsPass": "", "_tsToken": "", "tsEngine": "", "tsFormError": "",
	}
	if form.EditURL != "" && !slices.ContainsFunc(servers, func(s store.TorrServer) bool { return s.URL == form.EditURL }) {
		signals["tsForget"] = form.EditURL
		forgetEngine(sse, form.EditURL)
	}
	if pick {
		signals["tsSelected"] = saved.URL
		signals["_tsRecheck"] = time.Now().UnixMilli()
	}
	if err := sse.MarshalAndPatchSignals(signals); err != nil {
		slog.Warn("patching the TorrServer form failed", "error", err)
	}
}

// handleAddTorrServer keeps a TorrServer's address, picks it in the
// browser, and clears the form; an address that is not one is explained.
func (a *app) handleAddTorrServer(w http.ResponseWriter, r *http.Request) {
	user, ok := a.currentUser(r)
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	var form torrServerSignals
	if err := datastar.ReadSignals(r, &form); err != nil {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	sse := datastar.NewSSE(w, r)
	servers, err := a.cfg.Store.TorrServers(ctx, user.ID)
	if err != nil {
		explainUnsavedServer(r.Context(), sse, err)
		return
	}
	saved, err := a.cfg.Store.SaveTorrServer(ctx, user.ID, store.TorrServer{Name: form.Name, URL: form.URL, Engine: form.Engine})
	if err != nil {
		explainUnsavedServer(r.Context(), sse, err)
		return
	}
	finishServerForm(sse, form, saved, true, append(servers, saved))
}

// handleEditTorrServer changes the name and address of one of the user's
// servers; its engine stays.
func (a *app) handleEditTorrServer(w http.ResponseWriter, r *http.Request) {
	user, ok := a.currentUser(r)
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	var form torrServerSignals
	if err := datastar.ReadSignals(r, &form); err != nil {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	sse := datastar.NewSSE(w, r)
	servers, err := a.cfg.Store.TorrServers(ctx, user.ID)
	if err != nil {
		explainUnsavedServer(r.Context(), sse, err)
		return
	}
	i := slices.IndexFunc(servers, func(s store.TorrServer) bool { return s.ID == r.PathValue("id") })
	if i < 0 {
		// Saving would add it back unasked: the form becomes Add server
		// instead, still with the login kept for the server ($tsEditUrl).
		patchServerList(sse, servers)
		if err := sse.MarshalAndPatchSignals(map[string]any{
			"_tsEditID":   "",
			"tsFormError": i18n.T(r.Context(), "This server is no longer in your list. Save to add it again."),
		}); err != nil {
			slog.Warn("patching the TorrServer form failed", "error", err)
		}
		return
	}
	saved, err := a.cfg.Store.SaveTorrServer(ctx, user.ID, store.TorrServer{ID: servers[i].ID, Name: form.Name, URL: form.URL, Engine: servers[i].Engine})
	if err != nil {
		explainUnsavedServer(r.Context(), sse, err)
		return
	}
	servers[i] = saved
	finishServerForm(sse, form, saved, form.Selected != "" && form.Selected == form.EditURL, servers)
}

// forgetEngine takes the server at url out of $_tsEngines: signals merge,
// so null is what removes it.
func forgetEngine(sse *datastar.ServerSentEventGenerator, url string) {
	if err := sse.MarshalAndPatchSignals(map[string]any{"_tsEngines": map[string]any{url: nil}}); err != nil {
		slog.Warn("patching the servers' engines failed", "error", err)
	}
}

// handleRemoveTorrServer forgets one of the user's TorrServers. Once it is
// gone, the browser forgets its login ($tsForget) and, if it was the one
// picked ($tsSelected), picks the first left, if any.
func (a *app) handleRemoveTorrServer(w http.ResponseWriter, r *http.Request) {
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
	servers, err := a.cfg.Store.TorrServers(ctx, user.ID)
	if err == nil {
		err = a.cfg.Store.RemoveTorrServer(ctx, user.ID, id)
	}
	if err != nil {
		slog.Warn("removing a TorrServer failed", "error", handlers.LogError(err))
		http.Error(w, i18n.T(r.Context(), "The server could not be removed. Please try again."), http.StatusServiceUnavailable)
		return
	}
	signals := map[string]string{}
	var left []store.TorrServer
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
	if _, repick := signals["tsSelected"]; repick && len(left) > 0 {
		signals["tsSelected"] = left[0].URL
	}
	sse := datastar.NewSSE(w, r)
	patchServerList(sse, left)
	if gone, ok := signals["tsForget"]; ok {
		forgetEngine(sse, gone)
	}
	if len(signals) > 0 {
		if err := sse.MarshalAndPatchSignals(signals); err != nil {
			slog.Warn("patching the TorrServer pick failed", "error", err)
		}
	}
}

// patchServerList sends the user's servers, the bar that names the picked
// one and, for the browser to keep, which engine each is ($_tsEngines).
func patchServerList(sse *datastar.ServerSentEventGenerator, servers []store.TorrServer) {
	if err := sse.PatchElementTempl(views.WebTorrServers(servers)); err != nil {
		slog.Warn("patching TorrServers failed", "error", err)
		return
	}
	if err := sse.PatchElementTempl(views.WebTorrServerBar(servers)); err != nil {
		slog.Warn("patching the TorrServer bar failed", "error", err)
		return
	}
	if err := sse.MarshalAndPatchSignals(map[string]any{"_tsEngines": views.ServerEngines(servers)}); err != nil {
		slog.Warn("patching the servers' engines failed", "error", err)
	}
}

// Relays batch outcome only; TorrServer requests and login stay in the browser.
func (a *app) handleBrowserAddResult(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.currentUser(r); !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	var data struct {
		Engine  string   `json:"engine"`
		Added   int      `json:"added"`
		Refused []string `json:"refused"`
		Failed  []string `json:"failed"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10)).Decode(&data); err != nil || data.Added < 0 || data.Added > 10000 || len(data.Refused)+len(data.Failed) > 1000 {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	engine := "TorrServer"
	if data.Engine == store.EngineSeedpipe {
		engine = "seedpipe"
	}
	message, kind := handlers.TorrentAddResult(r.Context(), engine, data.Added, data.Refused, data.Failed)
	sse := datastar.NewSSE(w, r)
	inline := message
	if kind == "success" {
		inline = ""
	}
	if err := sse.PatchElementTempl(views.TorrServerAlertFragment(inline, kind, "torr-add-result")); err != nil {
		slog.Warn("patching inline add result failed", "error", err)
		return
	}
	if err := sse.PatchElementTempl(views.TorrServerAlertFragment(message, kind)); err != nil {
		slog.Warn("patching add result failed", "error", err)
	}
}
