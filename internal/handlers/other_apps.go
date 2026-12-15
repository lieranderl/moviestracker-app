package handlers

import (
	"log/slog"

	"github.com/lieranderl/moviestracker-app/internal/config"
)

// sayOtherAppsWasRemoved warns once, on the dashboard's problems, an install
// that had Other apps (the door for TorrServe and Lampa on ports 8090 and
// 8091) switched on, or devices let in that it took over: it is gone.
func (s *Server) sayOtherAppsWasRemoved() {
	if !s.store.State().Gateway.Enabled && !s.store.Legacy().Reachable {
		return
	}
	// The save also leaves out TorrServer's settings, devices let in among them.
	if err := s.store.Update(func(st *config.State) error {
		st.Gateway = config.Gateway{}
		return nil
	}); err != nil {
		slog.Error("forget Other apps", "error", err)
	}
	slog.Warn("Other apps was removed: apps such as TorrServe and Lampa no longer reach the torrent server through ports 8090 and 8091; Lampa can use seedpipe's own plugin")
}
