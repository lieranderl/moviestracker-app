package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	playback "github.com/lieranderl/moviestracker-app/internal/streams"
	"github.com/lieranderl/moviestracker-app/internal/torrents"
)

// hlsStreamPrefix is where the app serves a conversion's signed media: the
// engine's /hls/… paths behind the stream proxy.
const hlsStreamPrefix = "/api/torrents/stream"

// hlsSessions is the engine in use when it converts files as sessions the
// player drives (seedpipe).
func (s *Server) hlsSessions() (torrents.HLSSessions, bool) {
	engine, ok := s.torrentEngine().(torrents.HLSSessions)
	return engine, ok
}

// hlsAnswer is what the player reads of a session: the engine's status,
// with the media paths on the app's own address.
type hlsAnswer struct {
	ID         string `json:"id,omitempty"`
	State      string `json:"state,omitempty"`
	Stream     string `json:"stream,omitempty"`
	Subtitles  string `json:"subtitles,omitempty"`
	StartMs    int64  `json:"start_ms"`
	DurationMs int64  `json:"duration_ms"`
	Audio      int    `json:"audio,omitempty"`
	Error      string `json:"error,omitempty"`
	Problem    string `json:"problem,omitempty"`
}

func answerOf(session torrents.HLSSession) hlsAnswer {
	media := func(path string) string {
		if path == "" {
			return ""
		}
		return hlsStreamPrefix + path
	}
	return hlsAnswer{
		ID: session.ID, State: session.State, Stream: media(session.Stream), Subtitles: media(session.Subtitles),
		StartMs: session.StartMs, DurationMs: session.DurationMs, Audio: session.Audio, Error: session.Error,
	}
}

func writeHLS(w http.ResponseWriter, status int, answer hlsAnswer) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(answer)
}

// writeHLSProblem answers with the problem the player names to the viewer:
// busy, unconvertible, unavailable, expired or failed.
func writeHLSProblem(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, torrents.ErrHLSBusy):
		writeHLS(w, http.StatusTooManyRequests, hlsAnswer{Problem: "busy"})
	case errors.Is(err, torrents.ErrNotConvertible):
		writeHLS(w, http.StatusNotFound, hlsAnswer{Problem: "unconvertible"})
	case errors.Is(err, torrents.ErrHLSUnavailable):
		writeHLS(w, http.StatusConflict, hlsAnswer{Problem: "unavailable"})
	case errors.Is(err, torrents.ErrNotFound):
		writeHLS(w, http.StatusNotFound, hlsAnswer{Problem: "expired"})
	default:
		slog.Warn("HLS conversion failed", "error", logError(err))
		writeHLS(w, http.StatusBadGateway, hlsAnswer{Problem: "failed"})
	}
}

// hlsRoute checks the viewer and the engine for a conversion route.
func (s *Server) hlsRoute(w http.ResponseWriter, r *http.Request) (torrents.HLSSessions, context.Context, context.CancelFunc, bool) {
	if s.userFromRequest(r) == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return nil, nil, nil, false
	}
	engine, ok := s.hlsSessions()
	if !ok {
		writeHLSProblem(w, torrents.ErrHLSUnavailable)
		return nil, nil, nil, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	return engine, ctx, cancel, true
}

// handleStartHLS starts converting a file for the player, at start_ms with
// the audio track it names (0 for the file's default).
func (s *Server) handleStartHLS(w http.ResponseWriter, r *http.Request) {
	engine, ctx, cancel, ok := s.hlsRoute(w, r)
	if !ok {
		return
	}
	defer cancel()
	hash := strings.ToLower(r.URL.Query().Get("hash"))
	index, err := strconv.Atoi(r.URL.Query().Get("index"))
	var body struct {
		StartMs int64 `json:"start_ms"`
		Audio   int   `json:"audio"`
	}
	if !isHexHash(hash) || err != nil || index < 1 || json.NewDecoder(io.LimitReader(r.Body, 1024)).Decode(&body) != nil || body.StartMs < 0 || body.Audio < 0 {
		writeHLS(w, http.StatusBadRequest, hlsAnswer{Problem: "failed"})
		return
	}
	session, err := engine.StartHLS(ctx, hash, index, body.StartMs, body.Audio)
	if err != nil {
		writeHLSProblem(w, err)
		return
	}
	play := s.playRequest(r, s.userFromRequest(r).Name)
	play.Kind, play.Hash, play.File, play.Audio = playback.HLS, hash, index, body.Audio
	s.hlsPlays.start(session.ID, play, time.Duration(body.StartMs)*time.Millisecond)
	writeHLS(w, http.StatusAccepted, answerOf(session))
}

// handleHLSStatus follows a conversion; polling it also keeps it alive.
func (s *Server) handleHLSStatus(w http.ResponseWriter, r *http.Request) {
	engine, ctx, cancel, ok := s.hlsRoute(w, r)
	if !ok {
		return
	}
	defer cancel()
	session, err := engine.HLSStatus(ctx, r.PathValue("id"))
	if err != nil {
		writeHLSProblem(w, err)
		return
	}
	if session.State == torrents.HLSReady {
		s.hlsPlays.ready(session.ID, time.Duration(session.StartMs)*time.Millisecond)
	}
	writeHLS(w, http.StatusOK, answerOf(session))
}

// handleCloseHLS ends a conversion the player is done with; one already
// ended is closed too.
func (s *Server) handleCloseHLS(w http.ResponseWriter, r *http.Request) {
	engine, ctx, cancel, ok := s.hlsRoute(w, r)
	if !ok {
		return
	}
	defer cancel()
	if err := engine.CloseHLS(ctx, r.PathValue("id")); err != nil && !errors.Is(err, torrents.ErrNotFound) {
		writeHLSProblem(w, err)
		return
	}
	s.hlsPlays.end(r.PathValue("id"))
	w.WriteHeader(http.StatusNoContent)
}

// handleHLSRate keeps a conversion at the pace of the player's rate.
func (s *Server) handleHLSRate(w http.ResponseWriter, r *http.Request) {
	engine, ctx, cancel, ok := s.hlsRoute(w, r)
	if !ok {
		return
	}
	defer cancel()
	var body struct {
		Percent int `json:"percent"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 256)).Decode(&body) != nil || body.Percent < 50 || body.Percent > 200 {
		writeHLS(w, http.StatusBadRequest, hlsAnswer{Problem: "failed"})
		return
	}
	if err := engine.SetHLSRate(ctx, r.PathValue("id"), body.Percent); err != nil {
		writeHLSProblem(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// proxyHLSMedia plays a conversion's signed media (path is the engine's
// /hls/… path) through the app, as the engine serves it: segment names in
// the manifest are relative, so nothing is rewritten. The manifest is read as
// it passes, for where in the film each segment is.
func (s *Server) proxyHLSMedia(w http.ResponseWriter, r *http.Request, path string) {
	engine, ok := s.hlsSessions()
	if !ok {
		http.NotFound(w, r)
		return
	}
	req, err := engine.HLSRequest(r.Context(), path, r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	id, file := hlsMediaFile(path)
	play, known := s.hlsPlays.request(id, file)
	if !known {
		s.proxyRequest(w, r, req, strings.TrimPrefix(path, "/"), nil, nil)
		return
	}
	if strings.HasSuffix(file, ".m3u8") {
		// The manifest is read here: let the transport ask for gzip and undo
		// it, instead of passing on a format only the browser knows.
		req.Header.Del("Accept-Encoding")
	}
	s.proxyRequest(w, r, req, strings.TrimPrefix(path, "/"), play, s.hlsPlays.reader(id))
}

// sessionTracks lists the audio and subtitle tracks a session engine can
// convert, asking again while it is still reading the file's header (the
// engine itself holds an answer while it waits for the header to arrive).
func sessionTracks(ctx context.Context, engine torrents.HLSSessions, hash string, index int) (audio, subs []torrents.MediaTrack, err error) {
	var tracks torrents.MediaTracks
	for {
		tracks, err = engine.MediaTracks(ctx, hash, index)
		if err != nil || tracks.State != torrents.TracksPending {
			break
		}
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	if err != nil {
		return nil, nil, err
	}
	for _, trk := range tracks.Tracks {
		if !trk.Enabled || !trk.Supported {
			continue
		}
		switch trk.Kind {
		case "audio":
			audio = append(audio, trk)
		case "subtitle":
			subs = append(subs, trk)
		}
	}
	return audio, subs, nil
}
