package handlers

import (
	"context"
	"net/http"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/auth"
	"github.com/lieranderl/moviestracker-app/internal/gstinstall"
	"github.com/lieranderl/moviestracker-app/internal/live"
	"github.com/lieranderl/moviestracker-app/internal/torrents"
	"github.com/lieranderl/moviestracker-app/internal/views"

	"github.com/starfederation/datastar-go/datastar"
)

// topicGStreamer is the GStreamer download, while a page shows it.
const topicGStreamer = "gstreamer"

// gstCan reports whether Moviestracker can download GStreamer: for the
// seedpipe it runs itself.
func (s *Server) gstCan() bool {
	return s.gst != nil && s.seedpipeManaged()
}

// gstWorking reports whether the engine described by info converts with
// GStreamer, and the GStreamer's version ("" when unknown). seedpipe
// converts once its HLS worker's check passed; it does not name the
// GStreamer, so the one Moviestracker downloaded is assumed.
func (s *Server) gstWorking(info torrents.Info, st gstinstall.Status) (bool, string) {
	if !info.HLS.Available {
		return false, ""
	}
	return true, st.Installed
}

// gstSetup is the GStreamer card for user, with info telling whether the
// engine's GStreamer works.
func (s *Server) gstSetup(user *auth.User, st gstinstall.Status, info torrents.Info) views.GStreamerSetup {
	working, version := s.gstWorking(info, st)
	v := views.GStreamerSetup{
		Can: s.gstCan(), Follow: s.gst != nil, Admin: user != nil && user.IsAdmin(),
		Phase: string(st.Phase), Error: st.Error, Installed: st.Installed, Pinned: st.Pinned,
		Size: size(st.Total), From: st.From, Disk: size(st.Disk), Working: working, Version: version,
		Unchecked: !info.Online() && st.Installed != "",
	}
	if st.Phase == gstinstall.Downloading && st.Total > 0 {
		v.Percent = int(st.Downloaded * 100 / st.Total)
		v.Progress = size(st.Downloaded) + " / " + size(st.Total)
	}
	return v
}

// gstKnown reports whether sub has both topics the card is made of: before
// that it would say for a moment that the engine does not answer, or that
// nothing is installed.
func gstKnown(sub *live.Subscription) bool {
	return sub.Snapshot(topicEngine).Version > 0 && sub.Snapshot(topicGStreamer).Version > 0
}

// gstStatus is the installer's status, or none without an installer.
func (s *Server) gstStatus() gstinstall.Status {
	if s.gst == nil {
		return gstinstall.Status{}
	}
	return s.gst.Status()
}

// gstNow builds the card from a fresh engine check, for a page render.
func (s *Server) gstNow(ctx context.Context, user *auth.User) views.GStreamerSetup {
	if !s.gstCan() {
		return views.GStreamerSetup{Follow: s.gst != nil}
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	info, _ := s.torrentEngine().Info(ctx)
	return s.gstSetup(user, s.gstStatus(), info)
}

// handleGStreamerInstall starts the GStreamer download.
func (s *Server) handleGStreamerInstall(w http.ResponseWriter, r *http.Request) {
	user := s.adminAPI(w, r)
	if user == nil {
		return
	}
	if !s.gstCan() {
		http.Error(w, "Moviestracker cannot install GStreamer here.", http.StatusNotFound)
		return
	}
	s.gst.Start()
	v := s.gstNow(r.Context(), user)
	if err := datastar.NewSSE(w, r).PatchElementTempl(views.GStreamerCard(v, r.URL.Query().Get("compact") == "1")); err != nil {
		logSSEError(r, "patch gstreamer", err)
	}
}

// handleGStreamerDismiss closes the "GStreamer is ready" message, for
// everyone: a finished install is forgotten, a running one goes on.
func (s *Server) handleGStreamerDismiss(w http.ResponseWriter, r *http.Request) {
	user := s.apiUser(w, r)
	if user == nil {
		return
	}
	if !s.gstCan() {
		http.Error(w, "Moviestracker cannot install GStreamer here.", http.StatusNotFound)
		return
	}
	s.gst.Dismiss()
	v := s.gstNow(r.Context(), user)
	if err := datastar.NewSSE(w, r).PatchElementTempl(views.GStreamerCard(v, r.URL.Query().Get("compact") == "1")); err != nil {
		logSSEError(r, "patch gstreamer", err)
	}
}

// handleGStreamerStream keeps the GStreamer card current while the page is
// open.
func (s *Server) handleGStreamerStream(w http.ResponseWriter, r *http.Request) {
	user := s.apiUser(w, r)
	if user == nil {
		return
	}
	if !s.acquireSSE() {
		w.Header().Set("Retry-After", "2")
		http.Error(w, "Too Many Requests", http.StatusTooManyRequests)
		return
	}
	defer s.releaseSSE()
	compact := r.URL.Query().Get("compact") == "1"
	sse := datastar.NewSSE(w, r)
	ctx, cancel := s.streamContext(r)
	defer cancel()
	sub := s.live.Subscribe(topicGStreamer, topicEngine)
	defer sub.Close()
	var last string
	for {
		select {
		case <-ctx.Done():
			return
		case <-sub.C:
		}
		if !gstKnown(sub) {
			continue
		}
		st := liveValue[gstinstall.Status](sub, topicGStreamer)
		info := liveValue[torrents.Info](sub, topicEngine)
		if err := patchIfChanged(ctx, sse, views.GStreamerCard(s.gstSetup(user, st, info), compact), &last); err != nil {
			logSSEError(r, "patch gstreamer", err)
			return
		}
	}
}
