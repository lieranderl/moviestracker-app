package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	playback "github.com/lieranderl/moviestracker-app/internal/streams"
	"github.com/lieranderl/moviestracker-app/internal/torrents"
)

const dashMetrics = `seedpipe_engine_uptime_seconds 7500
seedpipe_inbound_connections_total{transport="tcp",result="accepted"} 3
seedpipe_inbound_connections_total{transport="utp",result="accepted"} 4
seedpipe_stream_served_bytes_total 5242880
seedpipe_stream_first_byte_seconds_sum 3
seedpipe_stream_first_byte_seconds_count 4
seedpipe_stall_warnings_total 2
seedpipe_stream_failures_total 1
seedpipe_downloaded_bytes_total 1073741824
seedpipe_uploaded_bytes_total 104857600
seedpipe_pieces_verified_total 900
seedpipe_hash_failures_total 5
seedpipe_cache_capacity_bytes 268435456
seedpipe_cache_charged_bytes 67108864
seedpipe_bt_port 51820
seedpipe_config_dht_enabled 1
seedpipe_dht_running 1
seedpipe_dht_nodes 312
process_resident_memory_bytes 43260117
process_cpu_seconds_total 12.5
`

const dashTorrents = `[{"info_hash":"` + hlsTestHash + `","name":"Dune","title":"Dune","size_bytes":1000000,"file_count":1,
	"peers":12,"connected_seeders":1,"pieces_total":10,"pieces_resident":5,"download_bytes_per_sec":5242880,"upload_bytes_per_sec":1024}]`

// dashRecorder ends a dashboard stream once done holds for what arrived.
type dashRecorder struct {
	*httptest.ResponseRecorder
	done   func(string) bool
	cancel context.CancelFunc
}

func (w *dashRecorder) Flush() {
	w.ResponseRecorder.Flush()
	if w.done(w.Body.String()) {
		w.cancel()
	}
}

// seedpipeDashboard streams the dashboard until every text of want arrived,
// and returns the latest patch of each card.
func seedpipeDashboard(t *testing.T, server *Server, want ...string) map[string]string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/dashboard?stream=true", nil)
	req.AddCookie(signedIn(t, server))
	latest := func(body string) map[string]string {
		cards := map[string]string{}
		for event := range strings.SplitSeq(body, "\n\n") {
			if _, rest, ok := strings.Cut(event, `id="dash-`); ok {
				id, _, _ := strings.Cut(rest, `"`)
				cards[id] = event
			}
		}
		return cards
	}
	missing := func(body string) string {
		var all strings.Builder
		for _, card := range latest(body) {
			all.WriteString(card)
		}
		for _, text := range want {
			if !strings.Contains(all.String(), text) {
				return text
			}
		}
		return ""
	}
	rec := &dashRecorder{httptest.NewRecorder(), func(body string) bool { return missing(body) == "" }, cancel}
	server.ServeHTTP(rec, req)
	body := rec.Body.String()
	if text := missing(body); text != "" {
		t.Fatalf("the dashboard never showed %q:\n%s", text, body)
	}
	return latest(body)
}

func quickPolls(c *Config) {
	c.LivePolling = LivePolling{Engine: 40 * time.Millisecond, Torrents: 40 * time.Millisecond, Player: 40 * time.Millisecond}
}

func wantTexts(t *testing.T, name, card string, want ...string) {
	t.Helper()
	for _, text := range want {
		if !strings.Contains(card, text) {
			t.Errorf("the %s card lacks %q:\n%s", name, text, card)
		}
	}
}

func TestWithSeedpipeTheDashboardShowsSeedpipesFigures(t *testing.T) {
	f := newSettingsSeedpipe(nil)
	f.metrics, f.torrents = dashMetrics, dashTorrents
	server := f.server(t, quickPolls)

	cards := seedpipeDashboard(t, server, "Inside seedpipe", "up 2 h 5 min", "idle", "Together", "12 peers · 1 seeder<", "0%</span>")

	wantTexts(t, "app", cards["app"],
		"seedpipe", "1.0.1 · your seedpipe", "up 2 h 5 min", "41.3 MB", // its own measure of its memory
		"64.0 MB of 256 MB", // the cache in use, of what it may hold now
		"51820", "7",        // the peer port and who connected to it
		"312 nodes",             // DHT
		"5.00 MB",               // sent to players
		"0.8 s",                 // the average wait for a stream's first byte
		"2 · 1 stream given up", // stalls
		"905 · 5 bad",           // pieces
		"GStreamer", "idle",
	)
	wantTexts(t, "torrents", cards["swarm"], "↓ 1.00 GB", "100 MB uploaded", "12 peers · 1 seeder<", "5.00 MB/s")
	if strings.Contains(cards["swarm"], "↓ 0 B") || strings.Contains(cards["swarm"], "12 of 12") {
		t.Errorf("the torrents card shows totals seedpipe does not list:\n%s", cards["swarm"])
	}
	for id, card := range cards {
		if strings.Contains(card, "TorrServer") {
			t.Errorf("the %s card names TorrentServer:\n%s", id, card)
		}
	}
}

func TestWithSeedpipeTheDashboardPageNamesNoTorrentServer(t *testing.T) {
	server := newSettingsSeedpipe(nil).server(t)
	page := get(t, server, "/dashboard", true).Body.String()
	if at := strings.Index(page, "TorrServer"); at >= 0 {
		t.Errorf("the page names TorrentServer: …%s…", page[max(at-200, 0):min(at+100, len(page))])
	}
	if !strings.Contains(page, `href="https://github.com/lieranderl/seedpipe"`) {
		t.Error("the footer does not credit seedpipe")
	}
}

// The app streams with seedpipe only, so its pages never name TorrServer,
// not even in text hidden until the engine says it cannot convert.
func TestTheAppsTorrentsAndSettingsPagesNameNoTorrentServer(t *testing.T) {
	server := newSettingsSeedpipe(nil).server(t)
	for _, lang := range []string{"en", "ru"} {
		for _, path := range []string{"/torrents", "/settings/sources", "/settings/engine", "/settings/streaming", "/settings/network", "/settings/security"} {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.AddCookie(signedIn(t, server))
			req.Header.Set("Accept-Language", lang)
			rec := httptest.NewRecorder()
			server.ServeHTTP(rec, req)
			page := rec.Body.String()
			if lang == "ru" && !strings.Contains(page, "Настройки") {
				t.Errorf("%s is not in Russian", path)
			}
			if at := strings.Index(page, "TorrServer"); at >= 0 {
				t.Errorf("%s (%s) names TorrentServer: …%s…", path, lang, page[max(at-200, 0):min(at+100, len(page))])
			}
		}
	}
}

func TestTheDashboardShowsWhoWatchesASeedpipeConversion(t *testing.T) {
	f := newSettingsSeedpipe(nil)
	f.metrics, f.torrents = dashMetrics, dashTorrents
	server := f.server(t, quickPolls)
	server.plays.Observe(playback.Request{
		Client: "192.0.2.1", Viewer: "ann", Hash: hlsTestHash, File: 1, Kind: playback.HLS,
		Segment: 40, At: 3723 * time.Second, Bytes: 1 << 20,
	})
	cards := seedpipeDashboard(t, server, "1 HLS stream", "ann", "Dune")
	wantTexts(t, "streams", cards["streams"], "Dune", "HLS", "1:02:03", "ann")
	wantTexts(t, "app", cards["app"], "1 HLS stream", "each conversion runs as its own program")
}

func TestASeedpipeThatConvertsNothingSaysWhereMKVPlays(t *testing.T) {
	f := newSettingsSeedpipe(nil)
	f.metrics, f.noHLS = dashMetrics, true
	cards := seedpipeDashboard(t, f.server(t, quickPolls), "MKV conversion is off")
	wantTexts(t, "app", cards["app"], "MKV files play in VLC")
}

func TestTheDashboardWarnsAboutSeedpipesOwnTroubles(t *testing.T) {
	f := newSettingsSeedpipe(nil)
	f.metrics = strings.Replace(dashMetrics, "seedpipe_bt_port 51820", "seedpipe_bt_port 0", 1) + "seedpipe_store_write_failures_total 3\n"
	f.portError, f.noPort = "address already in use", true
	cards := seedpipeDashboard(t, f.server(t, quickPolls), "peers cannot connect to it: address already in use", "could not save to its state folder 3 times")
	wantTexts(t, "app", cards["app"], "closed")
}

// Behind a proxy seedpipe opens no peer port on purpose.
func TestASeedpipeWithoutAPeerPortOnPurposeIsNoTrouble(t *testing.T) {
	f := newSettingsSeedpipe(nil)
	f.metrics = strings.Replace(dashMetrics, "seedpipe_bt_port 51820", "seedpipe_bt_port 0", 1)
	server := f.server(t, quickPolls)
	seedpipeDashboard(t, server, "Inside seedpipe")
	// This page opens with the figures already read.
	cards := seedpipeDashboard(t, server, "Inside seedpipe", `id="dash-problems"`)
	wantTexts(t, "app", cards["app"], "closed")
	if strings.Contains(cards["problems"], "peer port") {
		t.Errorf("a port closed on purpose is reported:\n%s", cards["problems"])
	}
}

func TestAFreshSeedpipesFiguresReadWell(t *testing.T) {
	f := newSettingsSeedpipe(nil)
	f.metrics = strings.NewReplacer("seconds_sum 3", "seconds_sum 0.004", "dht_running 1", "dht_running 0", "dht_nodes 312", "dht_nodes 0").Replace(dashMetrics)
	cards := seedpipeDashboard(t, f.server(t, quickPolls), "Inside seedpipe")
	wantTexts(t, "app", cards["app"], "under 0.1 s", "on, not used yet")
}

// Without its figures (an older seedpipe, or one that refuses them) the
// dashboard still says what it knows.
func TestWithoutSeedpipesFiguresTheDashboardShowsTheRest(t *testing.T) {
	f := newSettingsSeedpipe(nil)
	f.torrents = dashTorrents
	cards := seedpipeDashboard(t, f.server(t, quickPolls), "1.0.1 · your seedpipe", "12 peers · 1 seeder<", "RAM cache", "64.0 MB")
	if strings.Contains(cards["app"], "Inside seedpipe") || strings.Contains(cards["swarm"], "0 B uploaded") {
		t.Errorf("figures nobody measured are shown:\n%s\n%s", cards["app"], cards["swarm"])
	}
	wantTexts(t, "app", cards["app"], "64.0 MB")
}

// The cache's size is read after the page opens: until then nobody knows how
// much is buffered.
func TestAStreamIsCalledSlowOnlyOnceItsBufferIsKnown(t *testing.T) {
	server := newSettingsSeedpipe(nil).server(t)
	plays := []playback.Session{{Hash: hlsTestHash, Kind: playback.HLS, Rate: 1 << 20}}
	list := []torrents.Torrent{{Hash: hlsTestHash, Size: 1 << 30, Buffered: 1 << 20, Loaded: 1 << 20}}
	warning := func(cacheSize int64) string {
		return server.dashStreams(t.Context(), plays, list, systemState{CacheSize: cacheSize})[0].Warn
	}
	if got := warning(0); got != "" {
		t.Errorf("with the buffer unknown it warns %q", got)
	}
	if got := warning(64 << 20); !strings.Contains(got, "slower than it plays") {
		t.Errorf("with 1 of 64 MB buffered it warns %q", got)
	}
}
