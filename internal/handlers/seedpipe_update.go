package handlers

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/starfederation/datastar-go/datastar"

	"github.com/lieranderl/moviestracker-app/internal/spupdate"
	"github.com/lieranderl/moviestracker-app/internal/views"
)

// topicSeedpipeUpdate is the install of a seedpipe release, while a page
// shows it.
const topicSeedpipeUpdate = "seedpipe-update"

// seedpipeUpdating is what a change to seedpipe is refused with during an
// update, which it could upset or be lost in.
const seedpipeUpdating = "seedpipe is being updated. Try again in a minute."

// canUpdateSeedpipe reports whether Moviestracker can install seedpipe
// releases: it runs seedpipe, or has none to run and could.
func (s *Server) canUpdateSeedpipe() bool {
	return s.spUpdates != nil && s.env.SeedpipeURL == "" && s.spUpdates.Can() &&
		(s.seedpipeManaged() || !s.hasSeedpipe())
}

// updatingSeedpipe reports whether an update of seedpipe is under way.
func (s *Server) updatingSeedpipe() bool {
	return s.spUpdates != nil && s.spUpdates.Status().Running()
}

func (s *Server) seedpipeUpdateStatus() spupdate.Status {
	if s.spUpdates == nil {
		return spupdate.Status{}
	}
	return s.spUpdates.Status()
}

// newSeedpipe is the seedpipe release to tell administrators about, if any.
func (s *Server) newSeedpipe() (string, bool) {
	if s.spUpdates == nil || s.store.State().Updates.Off || !s.canUpdateSeedpipe() {
		return "", false
	}
	st := s.spUpdates.Status()
	return st.Newest, st.Newest != "" && !st.Bad && !st.Missing && !st.Running()
}

// seedpipeUpdateView is the seedpipe release card.
func (s *Server) seedpipeUpdateView() views.SeedpipeUpdate {
	if !s.canUpdateSeedpipe() {
		return views.SeedpipeUpdate{}
	}
	st := s.spUpdates.Status()
	v := views.SeedpipeUpdate{
		Can: true, Phase: string(st.Phase), Error: st.Error, Installed: st.Installed, Missing: st.Missing,
		Target: st.Target, Newest: st.Newest, Notes: st.Notes, Bad: st.Bad, Playing: len(s.plays.Active()),
	}
	if st.Phase == spupdate.Downloading && st.Total > 0 {
		v.Percent = int(min(st.Downloaded*100/st.Total, 100))
		v.Progress = size(st.Downloaded) + " / " + size(st.Total)
	}
	return v
}

// seedpipeUpdateAction checks that an administrator asks and that seedpipe
// can be updated here.
func (s *Server) seedpipeUpdateAction(w http.ResponseWriter, r *http.Request) bool {
	if s.adminAPI(w, r) == nil {
		return false
	}
	if !s.canUpdateSeedpipe() {
		http.Error(w, "Moviestracker cannot update seedpipe here.", http.StatusNotFound)
		return false
	}
	return true
}

func (s *Server) patchSeedpipeUpdate(w http.ResponseWriter, r *http.Request) {
	if err := datastar.NewSSE(w, r).PatchElementTempl(views.SeedpipeUpdateCard(s.seedpipeUpdateView())); err != nil {
		logSSEError(r, "patch the seedpipe update", err)
	}
}

// handleSeedpipeUpdate starts installing the newest seedpipe.
func (s *Server) handleSeedpipeUpdate(w http.ResponseWriter, r *http.Request) {
	if !s.seedpipeUpdateAction(w, r) {
		return
	}
	s.spUpdates.Start()
	s.patchSeedpipeUpdate(w, r)
}

// handleSeedpipeUpdateDismiss closes the message of a finished update.
func (s *Server) handleSeedpipeUpdateDismiss(w http.ResponseWriter, r *http.Request) {
	if !s.seedpipeUpdateAction(w, r) {
		return
	}
	s.spUpdates.Dismiss()
	s.patchSeedpipeUpdate(w, r)
}

// handleSeedpipeUpdateCheck asks GitHub for a newer seedpipe now.
func (s *Server) handleSeedpipeUpdateCheck(w http.ResponseWriter, r *http.Request) {
	if !s.seedpipeUpdateAction(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	v := s.seedpipeUpdateView()
	if err := s.spUpdates.Refresh(ctx); err != nil {
		slog.Warn("could not check for a new seedpipe release", "error", err)
		v.Phase, v.Error = string(spupdate.Failed), spupdate.ErrTextCheck
	} else {
		v = s.seedpipeUpdateView()
	}
	if err := datastar.NewSSE(w, r).PatchElementTempl(views.SeedpipeUpdateCard(v)); err != nil {
		logSSEError(r, "patch the seedpipe update", err)
	}
}

// handleSeedpipeUpdateStream keeps the card, and the state of seedpipe above
// it, current while the page is open.
func (s *Server) handleSeedpipeUpdateStream(w http.ResponseWriter, r *http.Request) {
	if s.adminAPI(w, r) == nil {
		return
	}
	if !s.acquireSSE() {
		w.Header().Set("Retry-After", "2")
		http.Error(w, "Too Many Requests", http.StatusTooManyRequests)
		return
	}
	defer s.releaseSSE()
	sse := datastar.NewSSE(w, r)
	ctx, cancel := s.streamContext(r)
	defer cancel()
	sub := s.live.Subscribe(topicSeedpipeUpdate)
	defer sub.Close()
	missing := !s.hasSeedpipe()
	last := liveValue[spupdate.Status](sub, topicSeedpipeUpdate)
	var card, engine string
	for {
		select {
		case <-ctx.Done():
			return
		case <-sub.C:
		}
		// A state of before is not patched over the answer to a click.
		if st := liveValue[spupdate.Status](sub, topicSeedpipeUpdate); st != last || card == "" {
			last = st
			if err := patchIfChanged(ctx, sse, views.SeedpipeUpdateCard(s.seedpipeUpdateView()), &card); err != nil {
				logSSEError(r, "patch the seedpipe update", err)
				return
			}
		}
		if missing && s.hasSeedpipe() && !s.updatingSeedpipe() {
			// The form offers the managed seedpipe from now on.
			missing = false
			if err := sse.PatchElementTempl(views.EngineSource(s.sourcesView(), views.SourceStatus{})); err != nil {
				logSSEError(r, "patch the engine source", err)
				return
			}
			_ = sse.MarshalAndPatchSignals(map[string]any{"seedpipeMode": s.seedpipeMode()})
		}
		if s.seedpipeManaged() && s.env.SeedpipeURL == "" {
			if err := patchIfChanged(ctx, sse, views.EngineStatus(s.seedpipeView().Engine), &engine); err != nil {
				logSSEError(r, "patch the engine status", err)
				return
			}
		}
	}
}
