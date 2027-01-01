package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/store"
	"github.com/lieranderl/moviestracker-app/internal/torrents"
	"github.com/lieranderl/moviestracker-app/internal/views"
	"github.com/starfederation/datastar-go/datastar"
)

// resumeAfter is how far into a file the player offers to resume it.
const resumeAfter = time.Minute

// progressTimeout bounds each read or write of a user's progress.
const progressTimeout = 5 * time.Second

var infoHash = regexp.MustCompile(`^[a-fA-F0-9]{40}$`)

// Progress serves where users stopped watching, for both apps: the player
// reports it, and pages offer to resume.
type Progress struct {
	store store.ProgressStore
	user  func(*http.Request) (uid string, ok bool)
	// torrent finds a torrent in the engine in use; nil when the browser
	// relays it with each report (the web app).
	torrent func(ctx context.Context, hash string) (torrents.Torrent, bool)
	// relayed reads a torrent the browser relays as its engine lists it;
	// nil refuses relayed torrents.
	relayed func(engine string, raw json.RawMessage) (torrents.Torrent, error)
	// timecodes is the engine in use, which may keep a position per file
	// for its other players; nil when the browser talks to it (the web app).
	timecodes func() Timecodes
	// watched marks movies watched once finished; nil marks nothing.
	watched *TitleStates
	// episodes marks series' episodes watched once finished; nil marks none.
	episodes *Episodes
}

// MarkFinishedMoviesIn marks a movie watched in ts when the player reports
// it finished. Series are left alone: one episode is not the series.
func (p *Progress) MarkFinishedMoviesIn(ts *TitleStates) { p.watched = ts }

// MarkFinishedEpisodesIn marks a series' episode watched in e when the
// player reports its file finished and the file's name gives the episode
// exactly (torrents.ExactEpisodes); uncertain ones are left to the user.
func (p *Progress) MarkFinishedEpisodesIn(e *Episodes) { p.episodes = e }

// Timecodes keeps where files were left in a torrent engine, for its other
// players (torrents.Engine is one).
type Timecodes interface {
	SaveResume(ctx context.Context, hash string, file int, at, length time.Duration) error
	Resume(ctx context.Context, hash string, file int) (time.Duration, error)
}

// MirrorTo keeps the engine in use told where users stop, and resumes
// files only it saw played from its timecode.
func (p *Progress) MirrorTo(timecodes func() Timecodes) { p.timecodes = timecodes }

// ReadRelayedWith reads the torrent each report carries, as the engine the
// browser read it from (engine) lists it, with read: the web app's.
func (p *Progress) ReadRelayedWith(read func(engine string, raw json.RawMessage) (torrents.Torrent, error)) {
	p.relayed = read
}

// NewProgress keeps progress in s for the users user names. torrent, when
// set, looks up the torrent a report names; when nil, reports carry it.
func NewProgress(s store.ProgressStore, user func(*http.Request) (string, bool), torrent func(context.Context, string) (torrents.Torrent, bool)) *Progress {
	return &Progress{store: s, user: user, torrent: torrent}
}

// continueLimit is how many unfinished files the home page lists.
const continueLimit = 12

// titleWindow is how many unfinished files a title page looks through.
const titleWindow = 50

// recent is what the signed-in user has not finished, newest first, for
// the home page.
func (p *Progress) recent(r *http.Request) []store.Progress { return p.recentOf(r, continueLimit) }

// recentOf is up to limit files the signed-in user has not finished, newest
// first; none for a nil p, a signed-out visitor or a store that does not
// answer.
func (p *Progress) recentOf(r *http.Request, limit int) []store.Progress {
	if p == nil {
		return nil
	}
	uid, ok := p.user(r)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), progressTimeout)
	defer cancel()
	watching, err := p.store.RecentProgress(ctx, uid, limit)
	if err != nil {
		slog.Warn("reading recent progress failed", "error", logError(err))
	}
	return watching
}

// PlayRequest is the file a Streaming page's link asks to play
// (?play=<hash>&file=<id>), titled as the user last watched it.
func (p *Progress) PlayRequest(r *http.Request) (views.PlayRequest, bool) {
	hash := r.URL.Query().Get("play")
	index, err := strconv.Atoi(r.URL.Query().Get("file"))
	if !infoHash.MatchString(hash) || err != nil || index < 1 {
		return views.PlayRequest{}, false
	}
	req := views.PlayRequest{Hash: strings.ToLower(hash), Index: index}
	if uid, ok := p.user(r); ok {
		ctx, cancel := context.WithTimeout(r.Context(), progressTimeout)
		defer cancel()
		if kept, found, err := p.linked(ctx, uid, hash, index, r.URL.Query().Get("as")); err == nil && found {
			req.Index = kept.Index
			req.Title, req.Kind, req.TMDBID = kept.Title, kept.Kind, kept.TMDBID
			req.File = kept.File
		}
	}
	return req, true
}

// Register adds the progress routes to mux.
func (p *Progress) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/progress", p.handleSave)
	mux.HandleFunc("DELETE /api/progress", p.handleReset)
	mux.HandleFunc("GET /api/progress/resume", p.handleResume)
	mux.HandleFunc("POST /api/progress/resume", p.handleRelayedResume)
	mux.HandleFunc("GET /api/progress/title", p.handleTitle)
}

// linked is the record a link names: by its file's number, and by its tag
// (store.Progress.FileTag) should the files have moved to other numbers since
// the page with the link was made.
func (p *Progress) linked(ctx context.Context, uid, hash string, index int, tag string) (store.Progress, bool, error) {
	kept, found, err := p.store.Progress(ctx, uid, hash, index)
	if err != nil || tag == "" || (found && kept.FileTag() == tag) {
		return kept, found, err
	}
	watching, err := p.store.RecentProgress(ctx, uid, titleWindow)
	if err != nil {
		return store.Progress{}, false, err
	}
	for _, other := range watching {
		if strings.EqualFold(other.Hash, hash) && other.FileTag() == tag {
			return other, true, nil
		}
	}
	return store.Progress{}, false, nil
}

// handleReset removes one file from Up next. A zero-position
// record suppresses resume fallback to an older timecode of the engine.
func (p *Progress) handleReset(w http.ResponseWriter, r *http.Request) {
	uid, ok := p.user(r)
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	hash := r.URL.Query().Get("hash")
	index, err := strconv.Atoi(r.URL.Query().Get("index"))
	if !infoHash.MatchString(hash) || err != nil || index < 1 {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), progressTimeout)
	defer cancel()
	kept, found, err := p.linked(ctx, uid, hash, index, r.URL.Query().Get("as"))
	if err == nil && found {
		err = p.store.ResetProgress(ctx, uid, hash, kept.Index)
	}
	var watching []store.Progress
	if err == nil {
		watching, err = p.store.RecentProgress(ctx, uid, continueLimit)
	}
	// NewSSE applies its defaults and flushes immediately; override its cache
	// header in an option, before the personal response is committed.
	sse := datastar.NewSSE(w, r, func(_ *datastar.ServerSentEventGenerator) {
		w.Header().Set("Cache-Control", "no-store")
	})
	if err != nil {
		slog.Warn("resetting recent progress failed", "error", logError(err))
		if err := sse.PatchElementTempl(views.ProgressResetNotice(true)); err != nil {
			slog.Warn("patching progress failure failed", "error", err)
		}
		return
	}
	if err := sse.PatchElementTempl(views.ContinueWatching(watching)); err != nil {
		slog.Warn("patching recent progress failed", "error", err)
		return
	}
	if err := sse.PatchElementTempl(views.ProgressResetNotice(false)); err != nil {
		slog.Warn("patching progress reset notice failed", "error", err)
	}
}

// otherPlayers is where the engine's other players left a file: the local
// app asks the engine, the web app's browser sends it (told, in seconds).
func (p *Progress) otherPlayers(ctx context.Context, told float64, hash string, index int) time.Duration {
	if p.timecodes == nil {
		if !(told >= 0 && told <= math.MaxInt32) {
			return 0
		}
		return time.Duration(told) * time.Second
	}
	at, err := p.timecodes().Resume(ctx, hash, index)
	if err != nil {
		slog.Warn("reading the engine's timecode failed", "error", logError(err))
	}
	return at
}

// handleTitle patches a title page's button to continue the file of it the
// user last left unfinished, or an empty slot.
func (p *Progress) handleTitle(w http.ResponseWriter, r *http.Request) {
	kind := r.URL.Query().Get("type")
	id, err := strconv.Atoi(r.URL.Query().Get("id"))
	if (kind != "movie" && kind != "tv") || err != nil || id <= 0 {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	var last *store.Progress
	for _, kept := range p.recentOf(r, titleWindow) {
		if kept.Kind == kind && kept.TMDBID == id {
			last = &kept
			break
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	if err := datastar.NewSSE(w, r).PatchElementTempl(views.ProgressButton(last)); err != nil {
		slog.Warn("patching the title progress failed", "error", err)
	}
}

// handleResume patches the player's offer to resume a file where the user
// stopped, or clears it when they never played it or finished it.
func (p *Progress) handleResume(w http.ResponseWriter, r *http.Request) {
	uid, ok := p.user(r)
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	hash := r.URL.Query().Get("hash")
	index, err := strconv.Atoi(r.URL.Query().Get("index"))
	if !infoHash.MatchString(hash) || err != nil || index < 1 {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	told, err := strconv.ParseFloat(r.URL.Query().Get("at"), 64)
	if err != nil {
		told = 0
	}
	ctx, cancel := context.WithTimeout(r.Context(), progressTimeout)
	defer cancel()
	p.offerResume(ctx, w, r, uid, hash, index, told)
}

// handleRelayedResume is handleResume for the web app, whose browser relays
// the torrent. The user may have watched it on a server that numbers its
// files differently, so what is kept of them first moves to this one's
// numbers: only then is the record under a number that file's.
func (p *Progress) handleRelayedResume(w http.ResponseWriter, r *http.Request) {
	uid, ok := p.user(r)
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	var data struct {
		Hash    string          `json:"hash"`
		Index   int             `json:"index"`
		At      float64         `json:"at"`
		Engine  string          `json:"engine"`
		Torrent json.RawMessage `json:"torrent"`
	}
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2*maxRequestBodyBytes)).Decode(&data)
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		http.Error(w, "Request Entity Too Large", http.StatusRequestEntityTooLarge)
		return
	}
	torrent := p.relayedTorrent(data.Engine, data.Torrent)
	if err != nil || !infoHash.MatchString(data.Hash) || data.Index < 1 || torrent == nil || torrent.Hash != data.Hash {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), progressTimeout)
	defer cancel()
	// What is kept under the number may be another file's when the files are
	// not known or did not move: nothing is offered then, which also clears
	// the offer of the file before, as that holds back saving.
	_, listed := torrent.File(data.Index)
	if listed {
		if err := p.renumber(ctx, uid, torrent); err != nil {
			slog.Warn("renumbering progress failed", "error", logError(err))
			listed = false
		}
	}
	if !listed {
		patchResume(w, r, data.Hash, data.Index, 0)
		return
	}
	p.offerResume(ctx, w, r, uid, data.Hash, data.Index, data.At)
}

// renumber moves what is kept of the torrent's files to their numbers in it.
func (p *Progress) renumber(ctx context.Context, uid string, t *torrents.Torrent) error {
	err := p.store.RenumberProgress(ctx, uid, t.Hash, t.Locate(false))
	if p.episodes != nil && p.episodes.mappings != nil {
		err = errors.Join(err, p.episodes.mappings.RenumberEpisodeMappings(ctx, uid, t.Hash, t.Locate(false)))
	}
	return err
}

// relayedTorrent is the torrent a browser relays as its engine lists it, nil
// when there is none to read.
func (p *Progress) relayedTorrent(engine string, raw json.RawMessage) *torrents.Torrent {
	if len(raw) == 0 || string(raw) == "null" || p.relayed == nil {
		return nil
	}
	t, err := p.relayed(engine, raw)
	if err != nil {
		return nil
	}
	return &t
}

func (p *Progress) offerResume(ctx context.Context, w http.ResponseWriter, r *http.Request, uid, hash string, index int, told float64) {
	kept, found, err := p.store.Progress(ctx, uid, hash, index)
	if err != nil {
		slog.Warn("reading progress failed", "error", logError(err))
	}
	at := kept.Position
	if !found {
		at = p.otherPlayers(ctx, told, hash, index)
	}
	if kept.Finished() || at < resumeAfter {
		at = 0
	}
	patchResume(w, r, hash, index, at)
}

// patchResume patches the offer to resume the file at at, none at 0.
func patchResume(w http.ResponseWriter, r *http.Request, hash string, index int, at time.Duration) {
	w.Header().Set("Cache-Control", "no-store")
	sse := datastar.NewSSE(w, r)
	// The offer's state goes with every answer: a dismissed offer comes
	// back when its file opens again, and saving waits while it is pending.
	offer := ""
	if at > 0 {
		offer = fmt.Sprintf("%s-%d", strings.ToLower(hash), index)
	}
	if err := sse.MarshalAndPatchSignals(map[string]any{"_resume": offer, "_resumeAt": int(at / time.Second)}); err != nil {
		slog.Warn("patching the resume offer failed", "error", err)
		return
	}
	if err := sse.PatchElementTempl(views.TorrResume(hash, index, at)); err != nil {
		slog.Warn("patching the resume offer failed", "error", err)
	}
}

// handleSave keeps where the user is in a file, as the player reports it.
// The torrent names the file and the TMDB title it was added for.
func (p *Progress) handleSave(w http.ResponseWriter, r *http.Request) {
	uid, ok := p.user(r)
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	var data struct {
		Hash     string          `json:"hash"`
		Index    int             `json:"index"`
		Position float64         `json:"position"`
		Duration float64         `json:"duration"`
		Engine   string          `json:"engine"`
		Torrent  json.RawMessage `json:"torrent"`
	}
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2*maxRequestBodyBytes)).Decode(&data)
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		http.Error(w, "Request Entity Too Large", http.StatusRequestEntityTooLarge)
		return
	}
	validTime := data.Position >= 0 && data.Duration > 0 && data.Position <= data.Duration && data.Duration < math.MaxInt32
	if err != nil || !infoHash.MatchString(data.Hash) || data.Index < 1 || !validTime {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), progressTimeout)
	defer cancel()
	// The web app's browser relays the torrent as its engine lists it.
	torrent := p.relayedTorrent(data.Engine, data.Torrent)
	if p.torrent != nil {
		t, found := p.torrent(ctx, data.Hash)
		torrent = nil
		if found {
			torrent = &t
		}
	}
	if torrent == nil || torrent.Hash != data.Hash {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	rec := store.Progress{
		Hash: data.Hash, Index: data.Index, Title: torrent.DisplayName(), Poster: torrent.Poster,
		Position: time.Duration(data.Position) * time.Second, Duration: time.Duration(data.Duration) * time.Second,
	}
	if torrent.TMDB.Valid() {
		rec.Kind, rec.TMDBID = torrent.TMDB.Kind, torrent.TMDB.ID
	}
	if f, ok := torrent.File(data.Index); ok {
		rec.File = f.Path
	}
	if p.relayed != nil {
		// Never over another file's record, should it not have moved when the
		// player opened; without the file's path there is no telling.
		if rec.File == "" {
			http.Error(w, "The torrent does not list this file.", http.StatusUnprocessableEntity)
			return
		}
		kept, found, err := p.store.Progress(ctx, uid, rec.Hash, rec.Index)
		if err == nil && found && kept.File != rec.File {
			err = p.renumber(ctx, uid, torrent)
		}
		if err != nil {
			slog.Warn("saving progress failed", "error", logError(err))
			http.Error(w, "Service Unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	if err := p.store.SaveProgress(ctx, uid, rec); err != nil {
		slog.Warn("saving progress failed", "error", logError(err))
		http.Error(w, "Service Unavailable", http.StatusServiceUnavailable)
		return
	}
	if p.watched != nil && rec.Finished() && rec.Kind == "movie" {
		p.watched.markWatched(r, uid, rec.TMDBID, rec.Title)
	}
	var episodeErr error
	if p.episodes != nil && rec.Finished() && rec.Kind == "tv" {
		episodeErr = p.episodes.markFinished(ctx, uid, rec)
	}
	if p.timecodes != nil {
		if err := p.timecodes().SaveResume(ctx, data.Hash, data.Index, time.Duration(math.Floor(data.Position))*time.Second, rec.Duration); err != nil {
			slog.Warn("telling the engine the timecode failed", "error", logError(err))
		}
	}
	if episodeErr != nil {
		slog.Warn("marking a finished episode watched failed", "error", logError(episodeErr))
		http.Error(w, "Service Unavailable", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
