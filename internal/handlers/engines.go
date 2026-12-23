package handlers

import (
	"github.com/lieranderl/moviestracker-app/internal/torrents"
)

// torrentEngine is the torrent engine: seedpipe.
func (s *Server) torrentEngine() torrents.Engine { return s.spEngine }

// engineName names the engine for people.
func (s *Server) engineName() string { return "seedpipe" }

// engineURL is the address of the engine, for this machine's own views
// (Sources, the dashboard); pages never show it to others.
func (s *Server) engineURL() string {
	url, _ := s.spEngine.Endpoint()
	return url
}
