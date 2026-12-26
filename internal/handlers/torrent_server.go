package handlers

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/i18n"
	playback "github.com/lieranderl/moviestracker-app/internal/streams"
	"github.com/lieranderl/moviestracker-app/internal/torrents"
	"github.com/lieranderl/moviestracker-app/internal/views"

	"github.com/a-h/templ"
	"github.com/starfederation/datastar-go/datastar"
	"golang.org/x/sync/errgroup"
)

// handleTorrentServerPage serves the Streaming page.
func (s *Server) handleTorrentServerPage(w http.ResponseWriter, r *http.Request) {
	user := s.userFromRequest(r)
	if user == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	engine := s.torrentEngine()
	info, _ := engine.Info(ctx)
	list, listErr := engine.List(ctx)
	s.matchTitles(list)

	page := r.Context()
	if play, ok := s.progress.PlayRequest(r); ok {
		// The file is gone when the engine answered without its torrent, or
		// listed the torrent's files without it; a torrent listed without
		// file metadata may still have it, unless it failed.
		gone := listErr == nil && info.Online()
		for _, t := range list {
			if !strings.EqualFold(t.Hash, play.Hash) || t.State == torrents.StateFailed {
				continue
			}
			gone = gone && len(t.Files) > 0
			for _, f := range t.Files {
				if f.Number == play.Index {
					links := s.streamLinks()
					play.Clean = links.Direct(t.Hash, f)
					play.Title = cmp.Or(play.Title, t.DisplayName())
					play.File = f.Path
					gone = false
				}
			}
		}
		play.Missing = gone
		page = views.WithPlayRequest(page, play)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := views.TorrentServer(user, s.engineLabel(), s.linkOrigin(r), s.streamLinks(), info, list, s.gstSetup(user, s.gstStatus(), info)).Render(page, w); err != nil {
		slog.Error("failed to render the Streaming page", "error", err)
	}
}

// handleTorrentServerTorrents streams or snapshots the active torrents list.
func (s *Server) handleTorrentServerTorrents(w http.ResponseWriter, r *http.Request) {
	user := s.userFromRequest(r)
	if user == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	stream := r.URL.Query().Get("stream") == "true"
	if stream {
		if !s.acquireSSE() {
			w.Header().Set("Retry-After", "2")
			http.Error(w, "Too Many Requests", http.StatusTooManyRequests)
			return
		}
		defer s.releaseSSE()
	}

	sse := datastar.NewSSE(w, r)
	if !stream {
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		defer cancel()
		engine := s.torrentEngine()
		list, _ := engine.List(ctx)
		info, _ := engine.Info(ctx)
		if _, err := s.patchTorrLiveIfChanged(r.Context(), sse, "", list, info); err != nil {
			logSSEError(r, "patch torrent server list snapshot", err)
		}
		return
	}

	// A stream starts from the shared snapshots, so reconnects (a hidden tab,
	// a flaky network) never reach the engine: the shared pollers keep the
	// list and the engine current for every open page.
	streamCtx, streamCancel := s.streamContext(r)
	defer streamCancel()
	sub := s.live.Subscribe(topicEngine, topicTorrents)
	defer sub.Close()
	var last string
	for {
		select {
		case <-streamCtx.Done():
			return
		case <-sub.C:
		}
		if sub.Snapshot(topicEngine).Version == 0 || sub.Snapshot(topicTorrents).Version == 0 {
			continue // not both known yet: rendering now would flash "offline"
		}
		tList := liveValue[torrentsState](sub, topicTorrents).List
		info := liveValue[torrents.Info](sub, topicEngine)
		var err error
		if last, err = s.patchTorrLiveIfChanged(streamCtx, sse, last, tList, info); err != nil {
			logSSEError(r, "patch torrent server list stream", err)
			return
		}
	}
}

// torrLiveFragment renders every server-owned region of the Streaming page.
func (s *Server) torrLiveFragment(list []torrents.Torrent, info torrents.Info) templ.Component {
	s.matchTitles(list)
	return views.TorrentServerLiveFragment(list, info, s.engineLabel(), s.streamLinks())
}

// patchTorrLive patches every server-owned region plus the $gst capability
// signal that shows/hides GStreamer-only controls.
func (s *Server) patchTorrLive(sse *datastar.ServerSentEventGenerator, list []torrents.Torrent, info torrents.Info) error {
	if err := sse.PatchElementTempl(s.torrLiveFragment(list, info)); err != nil {
		return err
	}
	return patchGSTSignal(sse, info)
}

func patchGSTSignal(sse *datastar.ServerSentEventGenerator, info torrents.Info) error {
	return sse.MarshalAndPatchSignals(map[string]any{"gst": info.HLS.Available, "gstKnown": info.HLS.Known, "torrConnected": info.Online()})
}

// patchTorrLiveIfChanged renders the live fragment and patches it only when it
// differs from the previously sent HTML. It returns the HTML now on the client.
func (s *Server) patchTorrLiveIfChanged(ctx context.Context, sse *datastar.ServerSentEventGenerator, last string, list []torrents.Torrent, info torrents.Info) (string, error) {
	var buf strings.Builder
	if err := s.torrLiveFragment(list, info).Render(ctx, &buf); err != nil {
		return last, err
	}
	html := buf.String()
	if html == last {
		return last, nil
	}
	if err := sse.PatchElements(html); err != nil {
		return last, err
	}
	if err := patchGSTSignal(sse, info); err != nil {
		return last, err
	}
	return html, nil
}

// Limits of one Add Torrents form.
const (
	maxAddFiles     = 20
	maxTorrentBytes = 4 << 20 // a .torrent of a large season pack is a few MB
	maxAddBytes     = maxAddFiles*maxTorrentBytes + 1<<20
)

// torrentHash is an info-hash on its own: 40 hex or 32 base32 characters.
var torrentHash = regexp.MustCompile(`^(?i:[0-9a-f]{40}|[a-z2-7]{32})$`)

// torrentLink reports whether the engine may be given link: a magnet, an
// http(s) link to a .torrent or an info-hash. Anything else (file://, a path
// on this machine) is refused.
func torrentLink(link string) bool {
	if torrentHash.MatchString(link) {
		return true
	}
	u, err := url.Parse(link)
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "magnet":
		return strings.HasPrefix(strings.ToLower(link), "magnet:?")
	case "http", "https":
		return u.Host != ""
	}
	return false
}

// torrentAdd is one link or file of the Add Torrents form.
type torrentAdd struct {
	name string
	web  bool // a link to a .torrent file, which the engine downloads first
	add  func(ctx context.Context) error
}

// addAll adds them a few at a time and returns the names of those that were
// not added, in order. Each has its own time, so a slow one leaves the others
// theirs; once the engine answers nothing at all, the rest are not tried.
func addAll(ctx context.Context, adds []torrentAdd) []string {
	errs := make([]error, len(adds))
	var answered atomic.Int64
	var silent atomic.Bool
	// seedpipe downloads two .torrent files at a time, and one that waits for
	// its turn loses that time.
	var web, others errgroup.Group
	web.SetLimit(2)
	others.SetLimit(8)
	run := func(i int) error {
		if silent.Load() {
			errs[i] = errors.New("the engine does not answer")
			return nil
		}
		before := answered.Load()
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		errs[i] = adds[i].add(ctx)
		if errs[i] == nil || ctx.Err() == nil {
			answered.Add(1)
		} else if answered.Load() == before {
			silent.Store(true)
		}
		return nil
	}
	// Each group blocks while it is full: the links must not hold up the rest.
	others.Go(func() error {
		for i := range adds {
			if adds[i].web {
				web.Go(func() error { return run(i) })
			}
		}
		return web.Wait()
	})
	for i := range adds {
		if !adds[i].web {
			others.Go(func() error { return run(i) })
		}
	}
	_ = others.Wait()
	var failed []string
	for i, err := range errs {
		if err != nil {
			slog.Warn("the engine did not add a torrent", "name", logValue(adds[i].name), "error", logError(err))
			failed = append(failed, adds[i].name)
		}
	}
	return failed
}

// handleTorrentServerAdd adds the torrents of the Add Torrents form: links (one
// per line) and .torrent files. The title names the torrent when only one is
// added.
func (s *Server) handleTorrentServerAdd(w http.ResponseWriter, r *http.Request) {
	if s.apiUser(w, r) == nil {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxAddBytes)
	// Up to 8 MB in memory; the rest of the (bounded) body waits in temp files.
	if err := r.ParseMultipartForm(8 << 20); err != nil && !errors.Is(err, http.ErrNotMultipart) { // #nosec G120 -- the body is capped by MaxBytesReader above
		http.Error(w, "The torrents are too large to add at once.", http.StatusRequestEntityTooLarge)
		return
	}
	if r.MultipartForm != nil {
		defer func() { _ = r.MultipartForm.RemoveAll() }()
	}
	var links, refused []string
	for _, line := range strings.FieldsFunc(r.FormValue("addLinks"), func(c rune) bool { return c == '\n' || c == '\r' }) {
		line = strings.Trim(strings.TrimSpace(line), `"'`)
		switch {
		case line == "":
		case torrentLink(line):
			links = append(links, line)
		default:
			refused = append(refused, line)
		}
	}
	type upload struct {
		name string
		data []byte
	}
	var files []upload
	if r.MultipartForm != nil {
		for i, fh := range r.MultipartForm.File["addFiles"] {
			if i >= maxAddFiles {
				refused = append(refused, fh.Filename+" (more than "+strconv.Itoa(maxAddFiles)+" files)")
				continue
			}
			data, err := readTorrentFile(fh)
			if err != nil {
				refused = append(refused, fh.Filename)
				continue
			}
			files = append(files, upload{fh.Filename, data})
		}
	}

	title := ""
	if len(links)+len(files) == 1 {
		title = strings.TrimSpace(r.FormValue("addTitle"))
	}
	engine := s.torrentEngine()
	var adds []torrentAdd
	for _, link := range links {
		adds = append(adds, torrentAdd{link, strings.HasPrefix(strings.ToLower(link), "http"), func(ctx context.Context) error {
			return engine.Add(ctx, torrents.Add{Link: link, Title: title})
		}})
	}
	for _, f := range files {
		adds = append(adds, torrentAdd{f.name, false, func(ctx context.Context) error {
			return engine.Upload(ctx, f.name, f.data, title)
		}})
	}
	failed := addAll(r.Context(), adds)
	added := len(adds) - len(failed)

	if r.Header.Get("Datastar-Request") != "true" {
		http.Redirect(w, r, "/torrents", http.StatusSeeOther)
		return
	}
	msg, kind := TorrentAddResult(r.Context(), s.engineName(), added, refused, failed)
	sse := datastar.NewSSE(w, r)
	if added > 0 {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		list, _ := engine.List(ctx)
		info, _ := engine.Info(ctx)
		_ = s.patchTorrLive(sse, list, info)
	}
	inline := msg
	if kind == "success" {
		inline = ""
	}
	_ = sse.PatchElementTempl(views.TorrentServerAlertFragment(inline, kind, "torr-add-result"))
	_ = sse.PatchElementTempl(views.TorrentServerAlertFragment(msg, kind))
	if added > 0 && len(refused)+len(failed) == 0 {
		// A fresh form clears the chosen files too.
		_ = sse.PatchElementTempl(views.TorrAddForm())
		_ = sse.MarshalAndPatchSignals(map[string]any{"addModalOpen": false})
	}
}

// readTorrentFile reads an uploaded .torrent, refusing what is not one: a
// torrent file is a bencoded dictionary, so it starts with "d".
func readTorrentFile(fh *multipart.FileHeader) ([]byte, error) {
	if fh.Size > maxTorrentBytes {
		return nil, errors.New("too large")
	}
	f, err := fh.Open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxTorrentBytes+1))
	if err != nil || len(data) == 0 || len(data) > maxTorrentBytes || data[0] != 'd' {
		return nil, errors.New("not a torrent file")
	}
	return data, nil
}

// TorrentAddResult tells what an Add Torrents form did, in one sentence or two.
func TorrentAddResult(ctx context.Context, engine string, added int, refused, failed []string) (string, string) {
	var parts []string
	switch {
	case added > 0:
		parts = append(parts, i18n.Tf(ctx, "Added to %s: %s.", engine, i18n.N(ctx, added, "%d torrent", "%d torrents")))
	default:
		parts = append(parts, i18n.T(ctx, "Nothing was added."))
	}
	if len(refused) > 0 {
		parts = append(parts, i18n.Tf(ctx, "Not torrent links or .torrent files: %s. Use magnet or http(s) links, info-hashes or .torrent files.", strings.Join(refused, ", ")))
	}
	if len(failed) > 0 {
		parts = append(parts, i18n.Tf(ctx, "%s could not add: %s.", engine, strings.Join(failed, ", ")))
	}
	switch {
	case added > 0 && len(refused)+len(failed) == 0:
		return strings.Join(parts, " "), "success"
	case added > 0:
		return strings.Join(parts, " "), "warning"
	}
	if len(refused)+len(failed) == 0 {
		parts = append(parts, i18n.T(ctx, "Enter at least one magnet link or torrent URL, or choose a .torrent file."))
	}
	return strings.Join(parts, " "), "error"
}

// handleTorrentServerAction performs an action on a torrent: "rem" removes it.
func (s *Server) handleTorrentServerAction(w http.ResponseWriter, r *http.Request) {
	user := s.userFromRequest(r)
	if user == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	op := r.URL.Query().Get("op")
	hash := r.URL.Query().Get("hash")
	if hash == "" {
		http.Error(w, "Missing torrent hash", http.StatusBadRequest)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	engine := s.torrentEngine()

	var err error
	var failure string
	switch op {
	case "rem":
		if !user.IsAdmin() {
			http.Error(w, "Only an administrator can remove a torrent.", http.StatusForbidden)
			return
		}
		err, failure = engine.Remove(ctx, hash), i18n.Tf(ctx, "%s could not remove this torrent. Check that it is running.", s.engineName())
		if err == nil {
			s.forgetTitle(hash)
		}
	default:
		http.Error(w, "Invalid action operation", http.StatusBadRequest)
		return
	}

	sse := datastar.NewSSE(w, r)
	if err != nil {
		slog.Warn("torrent action failed", "op", logValue(op), "hash", logValue(hash), "error", logError(err))
		patchTorrAlert(r, sse, failure, "error")
		return
	}
	tList, _ := engine.List(ctx)
	info, _ := engine.Info(ctx)
	if err := s.patchTorrLive(sse, tList, info); err != nil {
		logSSEError(r, "patch torrent server list after action", err)
	}
}

// patchTorrAlert shows a dismissible alert on the Streaming page.
func patchTorrAlert(r *http.Request, sse *datastar.ServerSentEventGenerator, message, kind string) {
	if err := sse.PatchElementTempl(views.TorrentServerAlertFragment(message, kind)); err != nil {
		logSSEError(r, "patch torrent server alert", err)
	}
}

// handleTorrentServerFiles inspects/fetches files within a torrent upon user request.
func (s *Server) handleTorrentServerFiles(w http.ResponseWriter, r *http.Request) {
	user := s.userFromRequest(r)
	if user == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	hash := r.URL.Query().Get("hash")
	if hash == "" {
		http.Error(w, "Missing hash parameter", http.StatusBadRequest)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	engine := s.torrentEngine()
	details, err := engine.Files(ctx, hash)
	sse := datastar.NewSSE(w, r)
	if err != nil {
		slog.Warn("failed to get torrent files", "hash", logValue(hash), "error", logError(err))
		patchTorrAlert(r, sse, i18n.Tf(r.Context(), "%s could not load the files of this torrent. Try again once it has metadata.", s.engineName()), "error")
		return
	}

	// Re-render the live fragment so the card shows the fetched files accordion.
	if tList, errList := engine.List(ctx); errList == nil {
		info, _ := engine.Info(ctx)
		_ = s.patchTorrLive(sse, tList, info)
	}
	if len(details.Files) == 0 {
		_ = sse.PatchElementTempl(views.TorrentServerAlertFragment(i18n.Tf(r.Context(), "%s is still getting its info from peers; its files show up once it has it.", details.DisplayName()), "info"))
		return
	}
	msg := i18n.Tf(r.Context(), "Loaded %d file(s) for %s", len(details.Files), details.DisplayName())
	_ = sse.PatchElementTempl(views.TorrentServerAlertFragment(msg, "success"))
}

// handleTorrentServerTracks lists a file's audio and subtitle tracks for the
// player and picks the one matching the viewer's remembered language.
// Patching $audioTrack is what starts playback.
func (s *Server) handleTorrentServerTracks(w http.ResponseWriter, r *http.Request) {
	user := s.userFromRequest(r)
	if user == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	var sig struct {
		AudioLang string `json:"audioLang"`
	}
	_ = datastar.ReadSignals(r, &sig)

	hash := r.URL.Query().Get("hash")
	idx, _ := strconv.Atoi(r.URL.Query().Get("index"))
	if idx <= 0 {
		idx = 1
	}

	// The file's header may take a while to arrive; a conversion cannot start
	// before it either.
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()

	engine, ok := s.hlsSessions()
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.sessionTracks(ctx, w, r, engine, hash, idx, sig.AudioLang)
}

// sessionTracks answers the player's tracks request for an engine that
// converts as sessions: the audio and subtitle tracks it can convert, by
// their engine ids, with the audio in the viewer's language (else the
// file's default) picked. $_subs lists the subtitles for the player.
func (s *Server) sessionTracks(ctx context.Context, w http.ResponseWriter, r *http.Request, engine torrents.HLSSessions, hash string, index int, lang string) {
	// The engine converts only MKV files: others play Direct, whichever
	// way they were started (Continue watching, the playlist, Next).
	mkv := s.isMKV(ctx, hash, index)
	var audio, subs []torrents.MediaTrack
	var err error
	if mkv {
		audio, subs, err = sessionTracks(ctx, engine, strings.ToLower(hash), index)
	}
	if err != nil {
		slog.Warn("tracks failed", "hash", logValue(hash), "index", index, "error", logError(err))
	}
	selected := 0
	for _, t := range audio {
		if t.Default && selected == 0 {
			selected = t.ID
		}
	}
	for _, t := range audio {
		if lang != "" && strings.EqualFold(t.Language, lang) {
			selected = t.ID
			break
		}
	}
	if selected == 0 && len(audio) > 0 {
		selected = audio[0].ID
	}
	type subtitle struct {
		ID   int    `json:"id"`
		Lang string `json:"lang"`
		Name string `json:"name"`
	}
	list := []subtitle{}
	for _, t := range subs {
		list = append(list, subtitle{t.ID, t.Language, t.Name})
	}
	sse := datastar.NewSSE(w, r)
	_ = sse.PatchElementTempl(views.TorrAudioPicker(audio, selected))
	_ = sse.PatchElementTempl(views.TorrSubtitleMenu(subs))
	signals := map[string]any{"audioTrack": selected, "_subs": list, "_mkv": mkv}
	if !mkv {
		signals["playKind"] = "direct"
	}
	_ = sse.MarshalAndPatchSignals(signals)
}

// isMKV reports whether file index of the torrent is a Matroska file. When
// its name cannot be read it may be one: the engine then says if it converts.
func (s *Server) isMKV(ctx context.Context, hash string, index int) bool {
	t, err := s.torrentEngine().Torrent(ctx, strings.ToLower(hash))
	if err != nil {
		return true
	}
	for _, f := range t.Files {
		if f.Number == index {
			return torrents.IsMatroska(f.Path)
		}
	}
	return true
}

// handleTorrentServerPlaylist downloads an M3U playlist of signed links to the
// files on this server, which play directly.
func (s *Server) handleTorrentServerPlaylist(w http.ResponseWriter, r *http.Request) {
	if s.userFromRequest(r) == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	hash := strings.ToLower(r.URL.Query().Get("hash"))
	if !isHexHash(hash) {
		http.Error(w, "Missing hash parameter", http.StatusBadRequest)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	engine := s.torrentEngine()
	torrent, err := engine.Torrent(ctx, hash)
	if err != nil {
		http.Error(w, "Failed to load torrent info", http.StatusBadGateway)
		return
	}
	origin := s.linkOrigin(r)
	playlist := torrents.GenerateM3UPlaylist(torrent.DisplayName(), torrent.Files, func(f torrents.File) string {
		return origin + s.shareLink(hash, f)
	})

	filename := strings.NewReplacer("/", "_", `\`, "_", `"`, "").Replace(torrent.DisplayName())
	w.Header().Set("Content-Type", "application/x-mpegurl; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store") // signed links expire
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.m3u8"`, filename))
	_, _ = w.Write([]byte(playlist)) // #nosec G705 -- a text/x-mpegurl download
}

// handleTorrentServerQueue gives the player a torrent's videos, in order: the
// playlist menu and $_queue, which Next and the end of a file follow. A
// torrent it cannot load has an empty playlist.
func (s *Server) handleTorrentServerQueue(w http.ResponseWriter, r *http.Request) {
	if s.userFromRequest(r) == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	hash := strings.ToLower(r.URL.Query().Get("hash"))
	if !isHexHash(hash) {
		http.Error(w, "Missing hash parameter", http.StatusBadRequest)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var videos []torrents.File
	if torrent, err := s.torrentEngine().Torrent(ctx, hash); err != nil {
		// hash is 40 hex digits by now; logValue still keeps line breaks out.
		slog.Warn("playlist: torrent stats failed", "hash", logValue(hash), "error", logValue(err.Error()))
	} else {
		videos = torrent.VideoFiles()
	}

	sse := datastar.NewSSE(w, r)
	if err := sse.PatchElementTempl(views.TorrPlaylist(videos)); err != nil {
		logSSEError(r, "patch playlist", err)
		return
	}
	if err := sse.MarshalAndPatchSignals(map[string]any{"_queue": views.PlayQueue(s.streamLinks(), hash, videos), "_queueHash": hash}); err != nil {
		logSSEError(r, "patch playlist signals", err)
	}
}

// handleTorrentServerPlayerStats patches the stats row under the player and the
// media info. With stream=true it keeps them current from the shared player topic; stop=1
// answers at once, so the player can end its previous stream.
func (s *Server) handleTorrentServerPlayerStats(w http.ResponseWriter, r *http.Request) {
	user := s.userFromRequest(r)
	if user == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if r.URL.Query().Get("stop") == "1" {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	hash := strings.ToLower(r.URL.Query().Get("hash"))
	file, err := strconv.Atoi(r.URL.Query().Get("index"))
	if hash == "" || err != nil || file < 1 {
		http.Error(w, "Name a file by its torrent's info hash and file index.", http.StatusBadRequest)
		return
	}
	if r.URL.Query().Get("stream") == "true" {
		s.streamPlayerStats(w, r, hash, file)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	state, _ := s.playerState(ctx, hash, file) // without it, the row says so
	sse := datastar.NewSSE(w, r)
	_ = sse.PatchElementTempl(views.TorrPlayerStats(state.Stats, file, state.Media))
	_ = sse.PatchElementTempl(views.TorrMediaInfo(state.Media))
}

// proxiedHeaders are the upstream response headers a media player needs.
// Everything else, cookies above all, stays with the engine.
var proxiedHeaders = []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "Content-Encoding", "Content-Disposition", "Cache-Control", "Last-Modified", "Etag"}

// copyProxiedHeaders forwards proxiedHeaders except skip, and sandboxes the
// response: the engine can be user-configured, so a document it serves must
// not run with the app's origin.
func copyProxiedHeaders(dst, src http.Header, skip ...string) {
	for _, key := range proxiedHeaders {
		if slices.Contains(skip, key) {
			continue
		}
		for _, value := range src.Values(key) {
			dst.Add(key, value)
		}
	}
	dst.Set("Content-Security-Policy", "sandbox; default-src 'none'")
}

// isMediaPath reports whether a proxied engine path serves media: the
// /stream play endpoint or a conversion's signed media under /hls/. The rest
// of the engine's API (settings, torrents, shutdown…) is never reachable here.
func isMediaPath(subpath string) bool {
	return subpath == "stream" || strings.HasPrefix(subpath, "stream/") || strings.HasPrefix(subpath, "hls/")
}

// handleTorrentServerStreamProxy streams media to the signed-in player: the
// /stream play endpoint and a conversion's media under /hls/.
func (s *Server) handleTorrentServerStreamProxy(w http.ResponseWriter, r *http.Request) {
	if s.userFromRequest(r) == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	subpath := strings.TrimPrefix(r.URL.Path, "/api/torrents/stream/")
	if !isMediaPath(subpath) || strings.Contains(subpath, "..") || strings.Contains(subpath, ":") {
		http.NotFound(w, r)
		return
	}
	if strings.HasPrefix(subpath, "hls/") {
		s.proxyHLSMedia(w, r, "/"+subpath)
		return
	}
	play := s.playRequest(r, s.userFromRequest(r).Name)
	// Only a file of a torrent the engine has may play.
	hash := strings.ToLower(r.URL.Query().Get("link"))
	file, err := strconv.Atoi(r.URL.Query().Get("index"))
	if !isHexHash(hash) || err != nil || file < 1 {
		http.Error(w, "Play a file by its torrent's info hash and file index.", http.StatusBadRequest)
		return
	}
	play.Hash, play.File = hash, file
	s.proxyStream(w, r, play.Hash, play.File, &play)
}

// proxyStream streams a file of a torrent the engine holds to the player.
func (s *Server) proxyStream(w http.ResponseWriter, r *http.Request, hash string, file int, play *playback.Request) {
	req, err := s.torrentEngine().StreamRequest(r.Context(), hash, file, r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.proxyRequest(w, r, req, "stream", play, nil)
}

// proxyRequest sends proxyReq (for enginePath) to the engine and
// answers r with what it sends back.
func (s *Server) proxyRequest(w http.ResponseWriter, r *http.Request, proxyReq *http.Request, enginePath string, play *playback.Request, rewrite func(string) string) {
	isM3U8Path := strings.HasSuffix(enginePath, ".m3u8")
	resp, err := http.DefaultClient.Do(proxyReq) // #nosec G704 -- the configured engine
	if err != nil {
		if r.Context().Err() != nil {
			return // the player hung up (closed, seeked); nothing failed
		}
		http.Error(w, "The torrent server did not answer.", http.StatusBadGateway)
		return
	}
	defer func() { _ = resp.Body.Close() }()

	contentType := resp.Header.Get("Content-Type")
	isM3U8 := isM3U8Path || strings.Contains(contentType, "mpegurl") || strings.Contains(contentType, "m3u8")
	if !isM3U8 || rewrite == nil {
		copyProxiedHeaders(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		s.playing.Add(1) // Settings warn before a save interrupts this
		defer s.playing.Add(-1)
		if play == nil || play.Hash == "" || resp.StatusCode >= 300 {
			_, _ = io.Copy(w, resp.Body) // media chunks and segments pass straight through
			return
		}
		// The dashboard shows it while it plays, bytes counted as they pass.
		flow := s.plays.Open(*play)
		_, _ = io.Copy(w, sentCounter{resp.Body, flow})
		flow.Done()
		return
	}

	var reader io.Reader = resp.Body
	if resp.Header.Get("Content-Encoding") == "gzip" {
		if gz, err := gzip.NewReader(resp.Body); err == nil {
			defer func() { _ = gz.Close() }()
			reader = gz
		}
	}
	scanner := bufio.NewScanner(reader)
	var buf bytes.Buffer
	for scanner.Scan() {
		buf.WriteString(rewrite(scanner.Text()) + "\n")
	}
	if err := scanner.Err(); err != nil {
		http.Error(w, "The torrent server sent an unreadable playlist.", http.StatusBadGateway)
		return
	}

	// Content-Length & Content-Encoding are dropped: the body is rewritten.
	copyProxiedHeaders(w.Header(), resp.Header, "Content-Length", "Content-Encoding")
	w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(buf.Bytes())
	if play != nil && play.Hash != "" && resp.StatusCode == http.StatusOK {
		s.plays.Observe(*play)
	}
}

// playRequest starts the description of a proxied player request.
func (s *Server) playRequest(r *http.Request, viewer string) playback.Request {
	return playback.Request{
		Client:  clientIP(r, s.trustedProxies),
		Viewer:  viewer,
		Kind:    playback.Direct,
		Offset:  playback.RangeStart(r.Header.Get("Range")),
		Segment: -1,
	}
}

// sentCounter counts a stream's bytes for the dashboard as the player reads them.
type sentCounter struct {
	r    io.Reader
	flow playback.Flow
}

func (c sentCounter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		c.flow.Sent(int64(n))
	}
	return n, err
}
