package handlers

import (
	"net/http"

	"github.com/lieranderl/moviestracker-app/internal/config"
	"github.com/lieranderl/moviestracker-app/internal/torrents"
	"github.com/lieranderl/moviestracker-app/internal/views"
)

// torrentEngine is the torrent engine: seedpipe.
func (s *Server) torrentEngine() torrents.Engine { return s.spEngine }

// engineName names the engine for people.
func (s *Server) engineName() string { return "seedpipe" }

// withEngine tells the pages that seedpipe is the engine, so they offer only
// what it does.
func (s *Server) withEngine(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(views.WithEngineKind(r.Context(), config.EngineSeedpipe)))
	})
}

// engineURL is the address of the engine, for this machine's own views
// (Sources, the dashboard); pages never show it to others.
func (s *Server) engineURL() string {
	url, _ := s.spEngine.Endpoint()
	return url
}
