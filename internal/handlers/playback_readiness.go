package handlers

import (
	"context"
	"net/http"
	"time"

	"github.com/starfederation/datastar-go/datastar"
)

// handlePlaybackReadiness refreshes connection capabilities without touching media.
func (s *Server) handlePlaybackReadiness(w http.ResponseWriter, r *http.Request) {
	if s.apiUser(w, r) == nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	before, _ := s.spEngine.Endpoint()
	info, _ := s.torrentEngine().Info(ctx)
	w.Header().Set("Cache-Control", "no-store")
	if now, _ := s.spEngine.Endpoint(); now != before { // another seedpipe was saved meanwhile
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := patchGSTSignal(datastar.NewSSE(w, r, func(_ *datastar.ServerSentEventGenerator) { w.Header().Set("Cache-Control", "no-store") }), info); err != nil {
		logSSEError(r, "patch playback readiness", err)
	}
}
