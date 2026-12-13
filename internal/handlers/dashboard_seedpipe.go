package handlers

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/i18n"
	"github.com/lieranderl/moviestracker-app/internal/live"
	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
	playback "github.com/lieranderl/moviestracker-app/internal/streams"
	"github.com/lieranderl/moviestracker-app/internal/torrents"
	"github.com/lieranderl/moviestracker-app/internal/views"
)

// seedpipeState is what seedpipe last measured of itself; the zero value
// when another engine is in use or it does not say.
type seedpipeState struct {
	Known   bool
	Metrics seedpipe.Metrics
	// PortError is why it has no peer port; empty when it has one or opened
	// none on purpose (behind a proxy).
	PortError string
	// CPU is its use of one core since the last poll, in %; CPUKnown from
	// the second poll on.
	CPU      float64
	CPUKnown bool
}

// seedpipeMetricsTimeout bounds a poll of seedpipe's figures.
const seedpipeMetricsTimeout = 5 * time.Second

// seedpipeFetch reads seedpipe's figures while it is the engine.
func (s *Server) seedpipeFetch() func(context.Context) (any, error) {
	var (
		mu   sync.Mutex
		from string // the seedpipe last read
		cpu  time.Duration
		at   time.Time
	)
	return func(ctx context.Context) (any, error) {
		if s.usingTorrServer() {
			return seedpipeState{}, nil
		}
		ctx, cancel := context.WithTimeout(ctx, seedpipeMetricsTimeout)
		defer cancel()
		address, _ := s.spEngine.Endpoint()
		m, err := s.spEngine.Metrics(ctx)
		if err != nil {
			return nil, err
		}
		var portError string
		if m.PeerPort == 0 {
			if status, err := s.spEngine.Status(ctx); err == nil {
				portError = status.Network.BTPortError
			}
		}
		mu.Lock()
		defer mu.Unlock()
		now, st := time.Now(), seedpipeState{Known: true, Metrics: m, PortError: portError}
		// Its CPU time starts again with a new process.
		if !at.IsZero() && from == address && m.CPUTime >= cpu && m.CPUTime > 0 {
			st.CPU, st.CPUKnown = float64(m.CPUTime-cpu)*100/float64(now.Sub(at)), true
		}
		from, cpu, at = address, m.CPUTime, now
		return st, nil
	}
}

// seedpipeApp adds seedpipe, its conversions and its figures to the app card.
func (s *Server) seedpipeApp(ctx context.Context, v *views.DashApp, sys systemState, info torrents.Info, snap live.Snapshot, plays []playback.Session, sp seedpipeState) {
	row := views.DashProc{Name: seedpipe.Name, Known: snap.Version > 0, Online: snap.Err == nil && info.Version != ""}
	switch {
	case !row.Known:
		row.Detail = i18n.T(ctx, "checking…")
	case !row.Online:
		row.Detail = i18n.T(ctx, "not answering")
	default:
		row.Detail = info.Version + " · " + s.engineOwner(ctx)
		if sp.Known {
			row.Detail += " · " + i18n.Tf(ctx, "up %s", humanDuration(ctx, sp.Metrics.Uptime))
		}
	}
	if sp.Metrics.Memory > 0 {
		row.Memory = size(sp.Metrics.Memory)
	}
	if sp.CPUKnown {
		row.CPU = fmt.Sprintf("%.0f%%", sp.CPU)
	}
	switch {
	case sys.EngineElsewhere:
		row.Note = i18n.T(ctx, "runs on another machine: its memory and CPU there")
	case sp.Metrics.Memory > 0:
		v.Memory = size(sys.System.Self.RSS + sp.Metrics.Memory)
		v.CPU = fmt.Sprintf("%.0f%%", sys.System.Self.CPU+sp.CPU)
	}

	gst := views.DashProc{Name: "GStreamer", Nested: true, Known: row.Online, Online: info.HLS.Available}
	switch {
	case !gst.Known:
	case gst.Online:
		gst.Detail = i18n.T(ctx, "idle")
		streams := 0
		for _, p := range plays {
			if p.Kind == playback.HLS {
				streams++
			}
		}
		if streams > 0 {
			gst.Detail = i18n.N(ctx, streams, "%d HLS stream", "%d HLS streams")
			gst.Note = i18n.T(ctx, "each conversion runs as its own program: its CPU and memory are not counted here")
		}
	default:
		gst.Detail = i18n.T(ctx, "MKV conversion is off")
		gst.Note = i18n.T(ctx, "MKV files play in VLC, on TVs and in other players, not in the browser")
	}
	v.Procs = append(v.Procs, row, gst)
	if sp.Known {
		v.Engine = seedpipeFacts(ctx, sp.Metrics)
	}
}

// seedpipeFacts are the figures of "Inside seedpipe".
func seedpipeFacts(ctx context.Context, m seedpipe.Metrics) []views.DashFact {
	port, dht, first := i18n.T(ctx, "closed"), i18n.T(ctx, "off"), "—"
	if m.PeerPort > 0 {
		port = fmt.Sprint(m.PeerPort)
	}
	switch {
	case m.DHTRunning:
		dht = i18n.N(ctx, int(m.DHTNodes), "%d node", "%d nodes")
	case m.DHTEnabled: // it starts with the first torrent that may use it
		dht = i18n.T(ctx, "on, not used yet")
	}
	switch {
	case m.FirstByte >= 100*time.Millisecond:
		first = i18n.Tf(ctx, "%.1f s", m.FirstByte.Seconds())
	case m.FirstByte > 0:
		first = i18n.T(ctx, "under 0.1 s")
	}
	return []views.DashFact{
		{Label: i18n.T(ctx, "RAM cache"), Value: i18n.Tf(ctx, "%s of %s", size(m.CacheUsed), size(m.CacheLimit))},
		{Label: i18n.T(ctx, "Peer port"), Value: port},
		{Label: i18n.T(ctx, "Peers that connected to it"), Value: fmt.Sprint(m.PeersIn)},
		{Label: i18n.T(ctx, "DHT"), Value: dht},
		{Label: i18n.T(ctx, "Sent to players"), Value: size(m.Served)},
		{Label: i18n.T(ctx, "Average wait for a stream to start"), Value: first},
		{Label: i18n.T(ctx, "Long waits for data"), Value: fmt.Sprintf("%d · %s", m.Stalls, i18n.N(ctx, int(m.StreamFailures), "%d stream given up", "%d streams given up"))},
		{Label: i18n.T(ctx, "Pieces checked"), Value: fmt.Sprintf("%d · %s", m.PiecesVerified+m.PiecesFailed, i18n.N(ctx, int(m.PiecesFailed), "%d bad", "%d bad"))},
	}
}

// seedpipeTotals puts seedpipe's own totals on the torrents card: its list
// has none for each torrent.
func seedpipeTotals(ctx context.Context, v *views.DashSwarm, sp seedpipeState) {
	v.Since = i18n.T(ctx, "Since seedpipe started")
	v.Downloaded, v.Uploaded = "", ""
	if sp.Known {
		v.Downloaded, v.Uploaded = size(sp.Metrics.Downloaded), size(sp.Metrics.Uploaded)
	}
}

// seedpipeNotes are what needs attention in seedpipe, for the dashboard.
func (s *Server) seedpipeNotes(ctx context.Context, sp seedpipeState) []string {
	var notes []string
	if s.seedpipeManaged() {
		switch st := s.spLauncher.Status(); {
		case st.State != seedpipe.Running && st.LastError != "":
			return []string{i18n.Tf(ctx, "seedpipe is not running: %s", st.LastError)}
		case st.Restarts > 0:
			notes = append(notes, i18n.N(ctx, st.Restarts, "seedpipe restarted %d time since Moviestracker started.", "seedpipe restarted %d times since Moviestracker started."))
		}
	}
	if !sp.Known {
		return notes
	}
	if sp.PortError != "" {
		notes = append(notes, i18n.Tf(ctx, "seedpipe could not open any peer port, so peers cannot connect to it: %s", sp.PortError))
	}
	if n := int(sp.Metrics.StoreFailures); n > 0 {
		notes = append(notes, i18n.N(ctx, n, "seedpipe could not save to its state folder %d time since it started.", "seedpipe could not save to its state folder %d times since it started."))
	}
	return notes
}
