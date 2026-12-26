package handlers

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/i18n"
	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
	"github.com/lieranderl/moviestracker-app/internal/torrents"
	"github.com/lieranderl/moviestracker-app/internal/views"
)

const (
	seedpipeRestartCost = "Saving a change restarts seedpipe, which takes about a second."
	seedpipeLimitsCost  = "Upload and download settings apply at once. Other changes restart seedpipe, which takes about a second."
	seedpipeFixed       = "Fixed by an option seedpipe was started with (a flag, an environment variable or its config file)."
	seedpipeAsleep      = "seedpipe is not answering, so its settings cannot be shown. Check Settings → Sources."
	seedpipeRefuses     = "seedpipe does not let Moviestracker manage it. Start it with --lan-control and a --token, or enter its token in Settings → Sources."
	seedpipeNoStore     = "This seedpipe runs without a state folder, so it cannot save settings."
	seedpipeBadStore    = "seedpipe could not open its state folder, so it cannot save settings. Its log says why."
	seedpipeTooOld      = "This seedpipe has no settings to change here. Update it to a newer version."
)

// seedpipeSections are seedpipe's engine settings, by topic. Its own update
// check is left out: Moviestracker updates seedpipe in Settings → Sources,
// and what is saved for the check is kept.
var seedpipeSections = []settingsSection{
	{
		ID: "engine", Title: "Torrent engine", Icon: "cpu",
		Intro: "How seedpipe finds peers and downloads.",
		Fields: []settingField{
			{Key: "peers", Label: "Connections per torrent", Kind: kindInt, Min: 1, Max: 500, Help: "How many peers seedpipe aims for. More can find pieces faster but cost memory and bandwidth."},
			{Key: "download_limit_kib", Label: "Download limit", Kind: kindInt, Min: 16, Max: 4 << 20, OrZero: true, Unit: "KB/s", Help: "0 means no limit."},
			{Key: "upload_limit_kib", Label: "Upload limit", Kind: kindInt, Min: 16, Max: 4 << 20, OrZero: true, Unit: "KB/s", Help: "0 means no limit."},
			{Key: "no_upload", Label: "Disable uploading", Kind: kindBool, Help: "Send nothing to other peers. Torrents with few seeders may start slower and buffer more, and your ratio on private trackers drops."},
		},
	},
	{
		ID: "streaming", Title: "Streaming", Icon: "monitor-play",
		Intro: "How much seedpipe keeps in memory for the player.",
		Fields: []settingField{
			{Key: "cache_mib", Label: "RAM cache", Kind: kindInt, Min: 16, Max: 4096, Unit: "MB", Help: "Memory for the pieces around what is playing. seedpipe keeps no pieces on disk."},
			{Key: "cache_burst_mib", Label: "Cache size at full download speed", Kind: kindInt, Min: 16, Max: 4096, OrZero: true, Unit: "MB", Help: "The cache grows up to this while a stream downloads at full speed, and shrinks back about 10 seconds later. 0, or a size no larger than the RAM cache, keeps it at its normal size."},
			{Key: "stall_timeout_secs", Label: "Give up on a stalled stream after", Kind: kindInt, Min: 11, Max: 600, Unit: "s", Help: "How long a stream waits for data before it fails."},
		},
	},
	{
		ID: "network", Title: "Network", Icon: "network",
		Intro: "How peers reach seedpipe. These are for BitTorrent traffic, not for its web API.",
		Fields: []settingField{
			{Key: "bt_port", Label: "Peer port", Kind: kindInt, Min: 0, Max: 65535, Help: "0 picks a random port. Forward it on your router for more peers."},
			{Key: "dht", Label: "DHT", Kind: kindBool, Help: "Find peers without trackers."},
			{Key: "public_trackers", Label: "Public trackers", Kind: kindBool, Help: "Also ask a built-in list of public trackers for peers, except for private torrents. Works only with DHT on."},
			{Key: "upnp", Label: "Open the peer port with UPnP", Kind: kindBool},
			{Key: "natpmp", Label: "Open the peer port with NAT-PMP or PCP", Kind: kindBool},
		},
	},
}

func seedpipeSectionByID(id string) (settingsSection, bool) {
	for _, s := range seedpipeSections {
		if s.ID == id {
			return s, true
		}
	}
	return settingsSection{}, false
}

// seedpipeUnavailable is why seedpipe's settings cannot be shown or saved, or
// "" when they can.
func seedpipeUnavailable(set seedpipe.Settings, err error) string {
	switch {
	case errors.Is(err, torrents.ErrUnauthorized):
		return seedpipeRefuses
	case errors.Is(err, torrents.ErrNotFound):
		return seedpipeTooOld
	case err != nil:
		return seedpipeAsleep
	case set.PersistenceError != "":
		return seedpipeBadStore
	case !set.Persisted:
		return seedpipeNoStore
	}
	return ""
}

// seedpipeSectionView shows a section with seedpipe's values: what it uses
// from its next start on.
func (s *Server) seedpipeSectionView(ctx context.Context, sec settingsSection) views.SettingsSection {
	set, err := s.spEngine.Settings(ctx)
	if err != nil {
		slog.Warn("reading seedpipe's settings failed", "error", logError(err))
	}
	v := sectionView(sec, "/api/settings/seedpipe/"+sec.ID)
	if v.Unavailable = seedpipeUnavailable(set, err); v.Unavailable != "" {
		if set.PersistenceError != "" {
			slog.Warn("seedpipe cannot save settings", "error", logValue(set.PersistenceError))
		}
		return v
	}
	v.Cost = seedpipeRestartCost
	if sec.ID == "engine" {
		v.Cost = seedpipeLimitsCost
	}
	// An HLS session plays through short requests, so the sessions count too.
	v.Playing = max(int(s.playing.Load()), len(s.plays.Active()))
	fields := v.Fields[:0]
	for _, f := range v.Fields {
		value, ok := set.Values[f.Key]
		if !ok {
			continue // this seedpipe is too old to have it
		}
		if set.Locked(f.Key) {
			f.ReadOnly = seedpipeFixed
		}
		v.Values[f.Key] = value
		fields = append(fields, f)
	}
	v.Fields = fields
	if set.RestartRequired {
		v.Notices = append(v.Notices, i18n.T(ctx, "Some saved settings wait for seedpipe to restart. Save to restart it now."))
	}
	if sec.ID == "network" && set.PeerPortError != "" {
		if set.PeerPort > 0 {
			v.Notices = append(v.Notices, i18n.Tf(ctx, "seedpipe could not open this peer port and uses %d instead: %s", set.PeerPort, set.PeerPortError))
		} else {
			v.Notices = append(v.Notices, i18n.Tf(ctx, "seedpipe could not open any peer port, so peers cannot connect to it: %s", set.PeerPortError))
		}
	}
	return v
}

// handleSaveSeedpipeSettings saves one section of seedpipe's settings and
// restarts seedpipe's engine when it needs that to use them.
func (s *Server) handleSaveSeedpipeSettings(w http.ResponseWriter, r *http.Request) {
	if s.adminAPI(w, r) == nil {
		return
	}
	sec, ok := seedpipeSectionByID(r.PathValue("section"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	posted, err := readSection(r, sec.ID)
	if err != nil {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	// Leaving the page must not stop between saving and restarting.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Second)
	defer cancel()
	patchSource(w, r, views.SettingsForm(s.saveSeedpipeSection(ctx, sec, posted)), nil)
}

// saveSeedpipeSection saves the posted values of a section and returns the
// section after it, with what happened.
func (s *Server) saveSeedpipeSection(ctx context.Context, sec settingsSection, posted map[string]any) (views.SettingsSection, views.SourceStatus) {
	st, restarted := s.applySeedpipeSettings(ctx, sec, posted)
	// A restart may have used up ctx's time; the form still shows after it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	v := s.seedpipeSectionView(ctx, sec)
	if restarted {
		v.Playing = 0 // what played has just been stopped
	}
	return v, st
}

// seedpipeLive are the settings seedpipe uses as soon as they are saved; the
// others wait for a restart. It asks for none when its peer port becomes
// random, yet keeps the old port until it gets one.
var seedpipeLive = []string{"download_limit_kib", "upload_limit_kib", "no_upload"}

// applySeedpipeSettings saves what changed and restarts seedpipe's engine
// when the changes need it.
func (s *Server) applySeedpipeSettings(ctx context.Context, sec settingsSection, posted map[string]any) (st views.SourceStatus, restarted bool) {
	if s.updatingSeedpipe() {
		return failed(seedpipeUpdating), false
	}
	set, err := s.spEngine.Settings(ctx)
	if why := seedpipeUnavailable(set, err); why != "" {
		return failed(why), false
	}
	restart := false
	changes := map[string]any{}
	for _, f := range sec.Fields {
		value, present := posted[f.Key]
		current, has := set.Values[f.Key]
		if !present || !has || set.Locked(f.Key) {
			continue
		}
		wanted, err := f.parse(value)
		if err != nil {
			return fieldProblem(ctx, f, err), false
		}
		if wanted != current {
			changes[f.Key] = wanted
			restart = restart || !slices.Contains(seedpipeLive, f.Key)
		}
	}
	if len(changes) > 0 {
		if set, err = s.spEngine.SaveSettings(ctx, changes); err != nil {
			slog.Warn("saving seedpipe's settings failed", "section", sec.ID, "error", logError(err))
			return failed("seedpipe did not accept the settings: %v", err), false
		}
	}
	restart = restart || set.RestartRequired
	switch {
	case restart && !set.RestartSupported:
		return succeeded("Saved. Restart seedpipe yourself to apply it."), false
	case restart:
		if err := s.spEngine.Restart(ctx); err != nil {
			slog.Warn("restarting seedpipe with new settings failed", "error", logError(err))
			return failed("Saved, but seedpipe did not restart: %v", err), false
		}
		return succeeded("Saved. seedpipe restarted."), true
	case len(changes) > 0:
		return succeeded("Saved. seedpipe uses it now."), false
	}
	return succeeded("Nothing changed."), false
}
