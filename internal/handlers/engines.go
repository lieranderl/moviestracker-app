package handlers

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/lieranderl/moviestracker-app/internal/config"
	"github.com/lieranderl/moviestracker-app/internal/torrents"
	"github.com/lieranderl/moviestracker-app/internal/views"
)

// activeEngine is the torrent engine in use and its kind
// (config.EngineTorrServer or config.EngineSeedpipe).
type activeEngine struct {
	kind   string
	engine torrents.Engine
}

// torrentEngine is the torrent engine in use, for everything any engine does.
func (s *Server) torrentEngine() torrents.Engine { return s.active.Load().engine }

// engineKind is the kind of the engine in use.
func (s *Server) engineKind() string { return s.active.Load().kind }

// usingTorrServer reports whether TorrServer is the engine in use: what only
// TorrServer does (GStreamer, its settings, HTTPS, other apps) is offered
// only then.
func (s *Server) usingTorrServer() bool { return s.engineKind() == config.EngineTorrServer }

// useEngine makes kind's engine the one in use. Starting or stopping the
// engine programs is the caller's: this only points every feature at it.
func (s *Server) useEngine(kind string) {
	next := &activeEngine{kind: config.EngineTorrServer, engine: s.tsEngine}
	if kind == config.EngineSeedpipe {
		next = &activeEngine{kind: config.EngineSeedpipe, engine: s.spEngine}
	}
	if prev := s.active.Swap(next); prev == nil || prev.kind == next.kind {
		return
	}
	// What was read from the old engine is no longer true; the live topics
	// read the new one on their next poll.
	s.hlsOutputs.clear()
	if next.kind == config.EngineTorrServer {
		s.openAppsPort()
	} else {
		s.shutAppsPorts()
	}
}

// engineName names the engine in use for people.
func (s *Server) engineName() string {
	if s.engineKind() == config.EngineSeedpipe {
		return "seedpipe"
	}
	return "TorrServer"
}

// torrServerOnly serves h only while TorrServer is the engine: its settings,
// GStreamer, HTTPS and other apps do not exist for another engine.
func (s *Server) torrServerOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.usingTorrServer() {
			http.NotFound(w, r)
			return
		}
		h(w, r)
	}
}

// withEngine tells the pages which engine is in use, so they offer only
// what it does. They ask at each render: a live stream outlasts a switch.
func (s *Server) withEngine(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(views.WithEngineKindOf(r.Context(), s.engineKind)))
	})
}

// engineURL is the address of the engine in use, for this machine's own
// views (Sources, the dashboard); pages never show it to others.
func (s *Server) engineURL() string {
	if !s.usingTorrServer() {
		url, _ := s.spEngine.Endpoint()
		return url
	}
	return s.torrServer.ActiveURL()
}

// fixedAddress is the address the environment fixes for an engine kind, or
// "" when its settings are saved in Sources.
func (s *Server) fixedAddress(kind string) string {
	switch kind {
	case config.EngineTorrServer:
		return s.env.TorrServerURL
	case config.EngineSeedpipe:
		return s.env.SeedpipeURL
	}
	return ""
}

// handleChooseEngine switches to an engine whose address the environment
// fixes (TORRSERVER_URL, SEEDPIPE_URL): its form cannot be saved, yet the
// choice of engine is the admin's unless MT_ENGINE makes it.
func (s *Server) handleChooseEngine(w http.ResponseWriter, r *http.Request) {
	var sig struct {
		Kind string `json:"engineKind"`
	}
	if !s.sourceAction(w, r, s.sourcesView().EngineKindEnv, &sig) {
		return
	}
	address := s.fixedAddress(sig.Kind)
	if address == "" {
		http.Error(w, "Save the engine's settings to use it.", http.StatusConflict)
		return
	}
	eng, name := s.tsEngine, "TorrServer"
	if sig.Kind == config.EngineSeedpipe {
		eng, name = s.spEngine, "seedpipe"
	}
	status := func(st views.SourceStatus) {
		patchSource(w, r, views.EngineSource(s.sourcesView(), st), nil)
	}
	ctx, cancel := context.WithTimeout(r.Context(), sourceCheckTimeout)
	defer cancel()
	info, err := eng.Info(ctx)
	if err != nil || !info.Online() {
		status(failed("No %s answered at %s. Check that it is running and the address is right.", name, address))
		return
	}
	if err := s.saveSources(func(st *config.State) { st.Engine = sig.Kind }); err != nil {
		slog.Error("save engine failed", "error", err)
		status(failed(saveFailed))
		return
	}
	s.stopTorrServer()
	s.stopSeedpipe()
	s.useEngine(sig.Kind)
	status(succeeded("Moviestracker now uses %s %s at %s.", name, info.Version, address))
}
