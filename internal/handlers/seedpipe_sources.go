package handlers

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/config"
	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
	"github.com/lieranderl/moviestracker-app/internal/torrents"
	"github.com/lieranderl/moviestracker-app/internal/views"
)

// seedpipeMode is where seedpipe runs: managed when chosen (or, before any
// choice, when a seedpipe program is available), external otherwise.
func (s *Server) seedpipeMode() string {
	if s.env.SeedpipeURL != "" {
		return config.EngineExternal
	}
	switch mode := s.store.State().Seedpipe.Mode; {
	case mode != "":
		return mode
	case s.hasSeedpipe():
		return config.EngineManaged
	default:
		return config.EngineExternal
	}
}

// seedpipeManaged reports whether Moviestracker runs the seedpipe in use.
func (s *Server) seedpipeManaged() bool {
	return s.hasSeedpipe() && s.seedpipeMode() == config.EngineManaged
}

// hasSeedpipe reports whether there is a seedpipe for Moviestracker to run.
func (s *Server) hasSeedpipe() bool { return s.spLauncher != nil && s.spLauncher.Available() }

// seedpipeView describes seedpipe for Sources without its token.
func (s *Server) seedpipeView() views.SeedpipeView {
	eff := s.env.Apply(s.store.State()).Seedpipe
	v := views.SeedpipeView{
		URL:      eff.URL,
		TokenSet: eff.Token != "",
		Engine:   views.EngineView{Name: "seedpipe", Available: s.hasSeedpipe(), Mode: s.seedpipeMode(), Updating: s.updatingSeedpipe()},
	}
	if s.env.SeedpipeURL != "" {
		v.Env = "SEEDPIPE_URL"
	}
	if s.hasSeedpipe() {
		st := s.spLauncher.Status()
		v.Engine.State, v.Engine.Version, v.Engine.Port, v.Engine.Restarts, v.Engine.LastError = string(st.State), st.Version, st.Port, st.Restarts, st.LastError
	}
	return v
}

// handleSaveSeedpipe sets where seedpipe runs: the one Moviestracker runs,
// or one at an address, checked before it is saved.
func (s *Server) handleSaveSeedpipe(w http.ResponseWriter, r *http.Request) {
	var sig struct {
		Mode  string `json:"seedpipeMode"`
		URL   string `json:"seedpipeUrl"`
		Token string `json:"seedpipeToken"`
	}
	if !s.sourceAction(w, r, s.seedpipeView().Env, &sig) {
		return
	}
	status := func(st views.SourceStatus) {
		patchSource(w, r, views.EngineSource(s.sourcesView(), st), map[string]any{"seedpipeToken": ""})
	}
	if s.updatingSeedpipe() {
		status(failed(seedpipeUpdating))
		return
	}
	if sig.Mode == config.EngineManaged {
		status(s.useManagedSeedpipe(r.Context()))
		return
	}
	address := strings.TrimRight(strings.TrimSpace(sig.URL), "/")
	token := strings.TrimSpace(sig.Token)
	// An empty token keeps the saved one for the same seedpipe.
	if saved := s.store.State().Seedpipe; token == "" && address == saved.URL {
		token = saved.Token
	}
	probe := seedpipe.NewEngine(address, token)
	if base, _ := probe.Endpoint(); base == "" {
		status(failed("Enter the seedpipe address as http://host:port, e.g. http://127.0.0.1:7373."))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), sourceCheckTimeout)
	defer cancel()
	info, err := probe.Info(ctx)
	switch {
	case seedpipe.HostNotAllowed(err):
		status(failed("To use seedpipe under this address, start it with --token and enter that token here."))
		return
	case seedpipe.LocalControlOnly(err) || (seedpipe.IsProblem(err) && !errors.Is(err, torrents.ErrUnauthorized)):
		// Management from another device needs --lan-control: without it,
		// seedpipe refuses everything but streams, whatever the token.
		status(failed("seedpipe at %s does not let this machine manage it. Start it with --lan-control and a --token, or run it on this machine.", address))
		return
	case errors.Is(err, torrents.ErrUnauthorized) && token == "":
		status(failed("seedpipe at %s asks for a token: enter the one it was started with (--token or SEEDPIPE_TOKEN).", address))
		return
	case errors.Is(err, torrents.ErrUnauthorized):
		status(failed("seedpipe at %s refused the token.", address))
		return
	case err != nil:
		status(failed("No seedpipe answered at %s. Check that it is running and the address is right.", address))
		return
	}
	if err := s.saveSources(func(st *config.State) {
		st.Seedpipe = config.Seedpipe{Mode: config.EngineExternal, URL: address, Token: token}
	}); err != nil {
		slog.Error("save seedpipe failed", "error", err)
		status(failed(saveFailed))
		return
	}
	if err := s.spEngine.SetEndpoint(address, token); err != nil {
		status(failed("%v", err))
		return
	}
	s.stopSeedpipe()
	status(succeeded("Connected to seedpipe %s.", info.Version))
}

// useManagedSeedpipe starts the managed seedpipe (if needed), points the
// app at it and saves the choice.
func (s *Server) useManagedSeedpipe(ctx context.Context) views.SourceStatus {
	if !s.hasSeedpipe() {
		return failed("The seedpipe program was not found. Run `make seedpipe`, put a seedpipe program next to moviestracker, or set MT_SEEDPIPE_BIN.")
	}
	if state := s.spLauncher.Status().State; state != seedpipe.Running && state != seedpipe.Restarting {
		ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		if err := s.spLauncher.Start(ctx); err != nil {
			slog.Warn("managed seedpipe did not start", "error", err)
			return failed("seedpipe did not start: %v", err)
		}
	}
	if err := s.spEngine.SetEndpoint(s.spLauncher.Endpoint()); err != nil {
		return failed("%v", err)
	}
	if err := s.saveSources(func(st *config.State) {
		st.Seedpipe.Mode = config.EngineManaged
	}); err != nil {
		slog.Error("save seedpipe mode failed", "error", err)
		return failed(saveFailed)
	}
	return succeeded("Moviestracker is running seedpipe %s.", s.spLauncher.Status().Version)
}

// stopSeedpipe stops the managed seedpipe, as when an external one is chosen.
func (s *Server) stopSeedpipe() {
	if s.spLauncher != nil {
		_ = s.spLauncher.Stop()
	}
}

// handleRestartSeedpipe restarts the managed seedpipe.
func (s *Server) handleRestartSeedpipe(w http.ResponseWriter, r *http.Request) {
	if s.adminAPI(w, r) == nil {
		return
	}
	if !s.seedpipeManaged() {
		http.Error(w, "No managed seedpipe to restart.", http.StatusNotFound)
		return
	}
	if s.updatingSeedpipe() {
		patchSource(w, r, views.EngineSource(s.sourcesView(), failed(seedpipeUpdating)), nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	st := succeeded("seedpipe restarted.")
	if err := s.spLauncher.Restart(ctx); err != nil {
		slog.Warn("seedpipe restart failed", "error", err)
		st = failed("seedpipe did not restart: %v", err)
	} else {
		_ = s.spEngine.SetEndpoint(s.spLauncher.Endpoint())
	}
	patchSource(w, r, views.EngineSource(s.sourcesView(), st), nil)
}
