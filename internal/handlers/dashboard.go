package handlers

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/gstinstall"
	"github.com/lieranderl/moviestracker-app/internal/i18n"
	"github.com/lieranderl/moviestracker-app/internal/live"
	"github.com/lieranderl/moviestracker-app/internal/sources"
	"github.com/lieranderl/moviestracker-app/internal/stats"
	playback "github.com/lieranderl/moviestracker-app/internal/streams"
	"github.com/lieranderl/moviestracker-app/internal/torrents"
	"github.com/lieranderl/moviestracker-app/internal/views"

	"github.com/a-h/templ"
	"github.com/starfederation/datastar-go/datastar"
)

// slowRefresh is how often the system topic re-reads the engine's cache size.
const slowRefresh = time.Minute

// systemState is this machine plus the engine's cache size.
type systemState struct {
	System stats.System
	// EngineElsewhere: the engine runs on another machine, so this one
	// cannot measure it.
	EngineElsewhere bool
	DataDir         string
	CacheSize       int64 // the engine's RAM cache, bytes
	// The last few minutes, oldest first: CPU and memory in %, network in B/s.
	CPUHist, MemHist, NetDownHist, NetUpHist []float64
}

// systemFetch samples the machine every call; the engine's cache size is
// refreshed at most every slowRefresh.
func (s *Server) systemFetch() func(context.Context) (any, error) {
	var (
		mu        sync.Mutex
		readAt    time.Time
		cacheSize int64
		cpuH      = stats.NewHistory(sparkSamples)
		memH      = stats.NewHistory(sparkSamples)
		netDownH  = stats.NewHistory(sparkSamples)
		netUpH    = stats.NewHistory(sparkSamples)
	)
	return func(ctx context.Context) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		if time.Since(readAt) > slowRefresh {
			// Read in the background: the machine's figures never wait on a
			// slow or unreachable engine. seedpipe keeps its cache in memory,
			// and topicSeedpipe its figures.
			readAt = time.Now()
			eng := s.torrentEngine()
			go func() {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				defer cancel()
				if size, err := eng.CacheSize(ctx); err == nil {
					mu.Lock()
					defer mu.Unlock()
					cacheSize = size
				}
			}()
		}
		_, local := engineLocalPort(s.engineURL())
		sys := s.sampler.Sample(ctx, stats.Watch{Disks: []string{s.store.Dir()}})
		if sys.CPU.Cores > 0 {
			cpuH.Add(sys.CPU.Percent)
		}
		if sys.Memory.Total > 0 {
			memH.Add(float64(sys.Memory.Used) * 100 / float64(sys.Memory.Total))
		}
		if sys.Net.Measured {
			netDownH.Add(sys.Net.Down)
			netUpH.Add(sys.Net.Up)
		}
		return systemState{
			// seedpipe measures itself, wherever it runs.
			System: sys, EngineElsewhere: !local, DataDir: s.store.Dir(), CacheSize: cacheSize,
			CPUHist: cpuH.Values(), MemHist: memH.Values(), NetDownHist: netDownH.Values(), NetUpHist: netUpH.Values(),
		}, nil
	}
}

func (s *Server) handleDashboardPage(w http.ResponseWriter, r *http.Request) {
	user := s.pageUser(w, r)
	if user == nil {
		return
	}
	templ.Handler(views.DashboardPage(user)).ServeHTTP(w, r)
}

// dashRefresh redraws the dashboard even when no topic changed: people,
// problems and finished streams change between polls.
const dashRefresh = 5 * time.Second

// handleDashboardStream keeps every dashboard card current from the shared
// topics; a card is patched only when its HTML changes.
func (s *Server) handleDashboardStream(w http.ResponseWriter, r *http.Request) {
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
	sse := datastar.NewSSE(w, r)
	ctx, cancel := s.streamContext(r)
	defer cancel()
	sub := s.live.Subscribe(topicEngine, topicTorrents, topicPlays, topicSystem, topicSources, topicGStreamer, topicSeedpipe)
	defer sub.Close()
	tick := time.NewTicker(dashRefresh)
	defer tick.Stop()

	last := map[string]*string{}
	patch := func(id string, c templ.Component) error {
		if last[id] == nil {
			last[id] = new(string)
		}
		return patchIfChanged(ctx, sse, c, last[id])
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-sub.C:
		case <-tick.C:
		}
		now := time.Now()
		echo := sub.Snapshot(topicEngine)
		tState := liveValue[torrentsState](sub, topicTorrents)
		system := liveValue[systemState](sub, topicSystem)
		plays := liveValue[[]playback.Session](sub, topicPlays)
		people := s.dashPeople(ctx, now)
		played := s.dashPlayed(ctx, now, tState.List)
		sp := liveValue[seedpipeState](sub, topicSeedpipe)
		problems, notes := s.dashProblems(ctx, sp)
		gst := gstKnown(sub) // before the card is made: an answer may come between
		for _, card := range []struct {
			id string
			c  templ.Component
		}{
			{"pulse", views.DashPulseStrip(dashPulse(ctx, plays, people, tState, system))},
			{"streams", views.DashStreamsCard(s.dashStreams(ctx, plays, tState.List, system))},
			{"played", views.DashPlayedCard(played)},
			{"swarm", views.DashSwarmCard(s.dashSwarm(ctx, tState, plays, system.CacheSize, sp))},
			{"app", views.DashAppCard(s.dashApp(ctx, system, echo, plays, sp))},
			{"system", views.DashSystemCard(dashMachine(ctx, system))},
			{"people", views.DashPeopleCard(people)},
			{"sources", views.DashSourcesCard(dashSources(ctx, liveValue[map[string]sources.ServiceHealth](sub, topicSources)))},
			{"problems", views.DashProblemsCard(problems, notes)},
			{"gstreamer", views.GStreamerCard(s.gstSetup(user, liveValue[gstinstall.Status](sub, topicGStreamer), liveValue[torrents.Info](sub, topicEngine)), true)},
		} {
			if card.id == "gstreamer" && !gst {
				continue
			}
			if err := patch(card.id, card.c); err != nil {
				logSSEError(r, "patch dashboard "+card.id, err)
				return
			}
		}
	}
}

// dashPulse is the headline strip.
func dashPulse(ctx context.Context, plays []playback.Session, people []views.DashPerson, t torrentsState, sys systemState) views.DashPulse {
	shared := 0
	for _, p := range plays {
		if p.Viewer == sharedViewer {
			shared++
		}
	}
	devices := 0
	for _, p := range people {
		devices += len(p.Devices)
	}
	totals := stats.TotalsOf(t.List)
	v := views.DashPulse{
		Playing: fmt.Sprint(len(plays)), Online: fmt.Sprint(len(people)),
		OnlineNote: i18n.N(ctx, devices, "%d device", "%d devices"),
		Down:       speed(totals.Download), Up: speed(totals.Upload),
		DownNote:  i18n.N(ctx, totals.Active, "%d active torrent", "%d active torrents"),
		UpNote:    i18n.N(ctx, totals.Peers, "%d peer", "%d peers"),
		DownSpark: t.Down, UpSpark: t.Up,
	}
	var where []string
	if inApp := len(plays) - shared; inApp > 0 {
		where = append(where, i18n.Tf(ctx, "%d in the app", inApp))
	}
	if shared > 0 {
		where = append(where, i18n.N(ctx, shared, "%d shared link", "%d shared links"))
	}
	v.PlayingNote = strings.Join(where, " · ")
	if len(plays) == 0 {
		v.PlayingNote = i18n.T(ctx, "nothing right now")
	}
	return v
}

// countOf says "1 device", "3 devices".
// viewerName is who plays, as the page shows them: shared links are named
// in its language, people by their account.
func viewerName(ctx context.Context, viewer string) string {
	if viewer == sharedViewer {
		return i18n.T(ctx, sharedViewer)
	}
	return viewer
}

func (s *Server) dashStreams(ctx context.Context, plays []playback.Session, list []torrents.Torrent, sys systemState) []views.DashStream {
	byHash := map[string]torrents.Torrent{}
	for _, t := range list {
		byHash[strings.ToLower(t.Hash)] = t
	}
	out := make([]views.DashStream, 0, len(plays))
	for _, p := range plays {
		t := byHash[p.Hash]
		row := views.DashStream{
			Title:    t.DisplayName(),
			Poster:   t.Poster,
			Viewer:   viewerName(ctx, p.Viewer),
			Client:   p.Client,
			Since:    humanDuration(ctx, time.Since(p.Started)),
			Sent:     size(p.Bytes),
			Delivery: speed(p.Rate),
			Download: speed(t.DownloadRate),
			Peers:    t.FormattedPeers(),
			Buffer:   t.BufferPercent(sys.CacheSize),
		}
		if row.Title == "" {
			row.Title = p.Hash[:min(len(p.Hash), 12)] + "…"
		}
		var size int64
		if f, ok := t.File(p.File); ok {
			row.File, size = torrents.StreamFileName(p.Hash, f), f.Size
		}
		if p.Kind == playback.HLS {
			row.Kind = "HLS"
			row.Position = i18n.T(ctx, "starting")
			if p.Segment >= 0 {
				row.Position = formatDuration(p.At) // its segments differ in length
			}
		} else {
			row.Kind = i18n.T(ctx, "Direct")
			row.Position = fmt.Sprintf("%.0f%%", p.Progress(size))
		}
		// The player takes data faster than the torrent brings it, and little
		// is buffered ahead: playback is about to wait for the network. Until
		// the cache's size is read, how much is buffered is not known.
		if sys.CacheSize > 0 && p.Rate > 0 && t.DownloadRate < p.Rate && row.Buffer < 30 && (size == 0 || t.Loaded < size) {
			row.Warn = i18n.T(ctx, "Downloading slower than it plays: it may pause to buffer.")
		}
		out = append(out, row)
	}
	return out
}

// dashPlayed lists today's finished streams, newest first.
func (s *Server) dashPlayed(ctx context.Context, now time.Time, list []torrents.Torrent) []views.DashPlayed {
	byHash := map[string]torrents.Torrent{}
	for _, t := range list {
		byHash[strings.ToLower(t.Hash)] = t
	}
	y, m, d := now.Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, now.Location())
	var rows []views.DashPlayed
	for _, p := range s.plays.Finished() {
		if p.Ended.Before(today) {
			continue
		}
		t := byHash[p.Hash]
		title := t.DisplayName()
		if title == "" {
			title = p.Hash[:min(len(p.Hash), 12)] + "…"
		}
		kind := i18n.T(ctx, "Direct")
		if p.Kind == playback.HLS {
			kind = "HLS"
		}
		rows = append(rows, views.DashPlayed{
			When: p.Started.Format("15:04"), Duration: humanDuration(ctx, p.Ended.Sub(p.Started)),
			Title: title, Viewer: viewerName(ctx, p.Viewer), Device: p.Client, Kind: kind, Sent: size(p.Bytes),
		})
	}
	return rows
}

func (s *Server) dashSwarm(ctx context.Context, t torrentsState, plays []playback.Session, cacheSize int64, sp seedpipeState) views.DashSwarm {
	totals := stats.TotalsOf(t.List)
	v := views.DashSwarm{
		Torrents: totals.Torrents, Active: totals.Active, Peers: totals.Peers, Seeders: totals.Seeders,
		Down: speed(totals.Download), Up: speed(totals.Upload), Loaded: size(totals.Loaded),
		Downloaded: size(totals.Downloaded), Uploaded: size(totals.Uploaded),
		DownSpark: t.Down, UpSpark: t.Up,
	}
	seedpipeTotals(ctx, &v, sp)
	active := slices.DeleteFunc(slices.Clone(t.List), func(tr torrents.Torrent) bool { return !stats.Connected(tr) })
	slices.SortStableFunc(active, func(a, b torrents.Torrent) int { return cmp.Compare(b.DownloadRate, a.DownloadRate) })
	for _, tr := range active {
		row := views.DashTorrent{
			Title: tr.DisplayName(), Status: i18n.T(ctx, tr.StatusLabel()), StatusClass: tr.StatusBadgeClass(),
			Size: size(tr.Size), Down: speed(tr.DownloadRate), Up: speed(tr.UploadRate),
			Buffer: tr.BufferPercent(cacheSize),
		}
		// seedpipe lists connected peers only, and no totals.
		row.Peers = i18n.N(ctx, tr.ActivePeers, "%d peer", "%d peers") + " · " + i18n.N(ctx, tr.Seeders, "%d seeder", "%d seeders")
		row.Downloaded, row.Uploaded = "", ""
		for _, p := range plays {
			if p.Hash != strings.ToLower(tr.Hash) {
				continue
			}
			file := i18n.Tf(ctx, "File %d", p.File)
			if f, ok := tr.File(p.File); ok {
				file = torrents.StreamFileName(p.Hash, f)
			}
			row.Playing = append(row.Playing, views.DashTorrentPlay{File: file, Viewer: viewerName(ctx, p.Viewer)})
		}
		v.Rows = append(v.Rows, row)
	}
	return v
}

// dashPeople groups the devices in use now by person.
func (s *Server) dashPeople(ctx context.Context, now time.Time) []views.DashPerson {
	var out []views.DashPerson
	for _, d := range s.presence.online(now) {
		name := d.User
		if u := s.accounts.Lookup(d.User); u != nil && u.Name != "" && u.Name != d.User {
			name = u.Name + " (" + d.User + ")"
		}
		if len(out) == 0 || out[len(out)-1].Name != name {
			out = append(out, views.DashPerson{Name: name})
		}
		seen := i18n.T(ctx, "live page open")
		if !d.Live {
			seen = ago(ctx, now.Sub(d.LastSeen))
		}
		p := &out[len(out)-1]
		p.Devices = append(p.Devices, views.DashDevice{Name: localDevice(ctx, d.Name), IP: d.IP, Seen: seen, Live: d.Live})
	}
	return out
}

// problemRows is how many recent problems the card lists.
const problemRows = 6

// dashProblems lists recent warnings and errors, and what needs attention
// now: seedpipe's state.
func (s *Server) dashProblems(ctx context.Context, sp seedpipeState) ([]views.DashProblem, []string) {
	var rows []views.DashProblem
	if s.events != nil {
		for _, e := range s.events.Recent() {
			if len(rows) == problemRows {
				break
			}
			rows = append(rows, views.DashProblem{Time: e.Time.Format("15:04"), Message: e.Message, Detail: e.Detail, Error: e.Level >= slog.LevelError})
		}
	}
	return rows, s.seedpipeNotes(ctx, sp)
}

// engineLocalPort is the port of an engine address on this machine.
func engineLocalPort(address string) (int, bool) {
	u, err := url.Parse(address)
	if err != nil {
		return 0, false
	}
	host := strings.ToLower(u.Hostname())
	ip, ipErr := netip.ParseAddr(host)
	if host != "localhost" && (ipErr != nil || !ip.IsLoopback()) {
		return 0, false
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		port = 80
		if u.Scheme == "https" {
			port = 443
		}
	}
	return port, true
}

// dashMachine is the machine card: CPU, memory, network and disks of the
// whole computer.
func dashMachine(ctx context.Context, sys systemState) views.DashSystem {
	v := views.DashSystem{NetDownSpark: sys.NetDownHist, NetUpSpark: sys.NetUpHist, CPUSpark: sys.CPUHist, MemSpark: sys.MemHist}
	if c := sys.System.CPU; c.Cores > 0 {
		v.CPUPct = int(c.Percent + 0.5)
		v.CPU = fmt.Sprintf("%d%% · %s", v.CPUPct, i18n.N(ctx, c.Cores, "%d core", "%d cores"))
		if c.Load1 > 0 {
			v.Load = fmt.Sprintf("%.2f · %.2f · %.2f", c.Load1, c.Load5, c.Load15)
		}
	}
	if m := sys.System.Memory; m.Total > 0 {
		v.MemUsed, v.MemTotal, v.MemPct = size(m.Used), size(m.Total), int(m.Used*100/m.Total)
	}
	if n := sys.System.Net; n.Measured {
		v.NetDown, v.NetUp = speed(n.Down), speed(n.Up)
	}
	if disk, ok := sys.System.Disks[sys.DataDir]; ok && disk.Total > 0 {
		v.Disks = append(v.Disks, views.DashDisk{
			Label: i18n.T(ctx, "Disk with the data folder"), Free: size(disk.Free), Total: size(disk.Total),
			UsedPct: int(100 - disk.Free*100/disk.Total),
		})
	}
	return v
}

// dashApp is the app card: Moviestracker, seedpipe and its GStreamer, what
// they use together, and the engine's cache.
func (s *Server) dashApp(ctx context.Context, sys systemState, echoSnap live.Snapshot, plays []playback.Session, sp seedpipeState) views.DashApp {
	proc := func(p stats.Process) (string, string) {
		return size(p.RSS), fmt.Sprintf("%.0f%%", p.CPU)
	}
	v := views.DashApp{RAMCache: size(sys.CacheSize)}
	if g := sys.System.Go; g.Version != "" {
		v.Go, v.Goroutines, v.Heap = g.Version, fmt.Sprint(g.Goroutines), size(g.HeapInUse)
		v.GC = i18n.Tf(ctx, "%d · last %s", g.GCs, g.LastPause.Round(time.Microsecond))
		sent, skipped := patchesSent.Load(), patchesSkipped.Load()
		v.LiveStreams = fmt.Sprint(s.live.Subscribers())
		v.Patches = fmt.Sprintf("%d · %d", sent, skipped)
	}
	self := views.DashProc{Name: "Moviestracker", Detail: s.version + " · " + i18n.Tf(ctx, "up %s", humanDuration(ctx, time.Since(s.startedAt))), Known: true, Online: true}
	self.Memory, self.CPU = proc(sys.System.Self)
	info, _ := echoSnap.Value.(torrents.Info)
	v.Procs = []views.DashProc{self}
	s.seedpipeApp(ctx, &v, sys, info, echoSnap, plays, sp)
	return v
}

// engineOwner is engineLabel inside a line: only its first letter is lowered.
func (s *Server) engineOwner(ctx context.Context) string {
	label := []rune(i18n.T(ctx, s.engineLabel()))
	return strings.ToLower(string(label[:1])) + string(label[1:])
}

func dashSources(ctx context.Context, health map[string]sources.ServiceHealth) []views.DashService {
	out := make([]views.DashService, 0, 3)
	for _, name := range []string{"TMDB", "JacRed", "IMDb"} {
		h, called := health[name]
		row := views.DashService{Name: name, Known: called, OK: h.OK, Error: h.Error}
		if called {
			row.Latency = h.Latency.Round(time.Millisecond).String()
			row.Ago = ago(ctx, time.Since(h.LastCall))
			row.Calls = i18n.N(ctx, h.Calls, "%d call in the last hour", "%d calls in the last hour")
			switch h.Failures {
			case 0:
				row.Calls += " · " + i18n.T(ctx, "no failures")
			default:
				row.Calls += " · " + i18n.N(ctx, h.Failures, "%d failure", "%d failures")
			}
		}
		out = append(out, row)
	}
	return slices.Clip(out)
}

func speed(bytesPerSecond float64) string {
	if bytesPerSecond <= 0 {
		return "0 B/s"
	}
	return size(int64(bytesPerSecond)) + "/s"
}

// size shows bytes the way people read them, about three significant
// digits: "812 KB", "4.59 MB", "12.3 GB".
func size(n int64) string {
	v, unit := float64(n), "B"
	for _, u := range []string{"KB", "MB", "GB", "TB"} {
		if v < 1024 {
			break
		}
		v, unit = v/1024, u
	}
	switch {
	case unit == "B":
		return fmt.Sprintf("%d B", n)
	case v < 10:
		return fmt.Sprintf("%.2f %s", v, unit)
	case v < 100:
		return fmt.Sprintf("%.1f %s", v, unit)
	}
	return fmt.Sprintf("%.0f %s", v, unit)
}

// humanDuration says how long, the way people do: "under a minute",
// "42 min", "1 h 5 min".
func humanDuration(ctx context.Context, d time.Duration) string {
	switch {
	case d < time.Minute:
		return i18n.T(ctx, "under a minute")
	case d < time.Hour:
		return i18n.Tf(ctx, "%d min", int(d.Minutes()))
	}
	h, m := int(d.Hours()), int(d.Minutes())%60
	if m == 0 {
		return i18n.Tf(ctx, "%d h", h)
	}
	return i18n.Tf(ctx, "%d h %d min", h, m)
}

// ago says how long ago: "just now", "3 min ago", "2 h ago".
func ago(ctx context.Context, d time.Duration) string {
	switch {
	case d < time.Minute:
		return i18n.T(ctx, "just now")
	case d < time.Hour:
		return i18n.Tf(ctx, "%d min ago", int(d.Minutes()))
	}
	return i18n.Tf(ctx, "%d h ago", int(d.Hours()))
}

// localDevice is a device's name (see deviceName) in ctx's language.
func localDevice(ctx context.Context, name string) string {
	if browser, system, ok := strings.Cut(name, " on "); ok {
		return i18n.Tf(ctx, "%s on %s", browser, system)
	}
	return i18n.T(ctx, name)
}

// formatDuration shows a duration as h:mm:ss or m:ss.
func formatDuration(d time.Duration) string {
	d = d.Round(time.Second)
	h, m, sec := int(d.Hours()), int(d.Minutes())%60, int(d.Seconds())%60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, sec)
	}
	return fmt.Sprintf("%d:%02d", m, sec)
}
