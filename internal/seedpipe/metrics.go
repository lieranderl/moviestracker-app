package seedpipe

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Metrics are what seedpipe measures of itself, from its /metrics. Totals
// count since its engine started (Uptime ago), so a restart to apply settings
// starts them again; only CPUTime counts since the process started. Memory and
// CPUTime are 0 where the system does not tell them.
type Metrics struct {
	Uptime  time.Duration
	Memory  int64 // resident, bytes
	CPUTime time.Duration

	CacheUsed, CacheLimit int64 // the limit grows while the cache bursts

	Downloaded, Uploaded int64         // pieces, from and to peers
	Served               int64         // bytes sent to players
	FirstByte            time.Duration // the average wait of a stream for its first byte; 0 before any
	Stalls               int64         // times a stream waited long for a piece
	StreamFailures       int64         // streams given up after the stall timeout

	PiecesVerified, PiecesFailed int64

	PeerPort               int   // 0 when no port is open to peers
	PeersIn                int64 // peers that connected to that port
	DHTEnabled, DHTRunning bool
	DHTNodes               int64

	StoreFailures int64 // failed writes of torrents and positions to disk
}

// maxMetrics bounds the answer read; seedpipe's is about 30 KB.
const maxMetrics = 1 << 20

// Metrics reads seedpipe's figures.
func (e *Engine) Metrics(ctx context.Context) (Metrics, error) {
	c, err := e.client()
	if err != nil {
		return Metrics{}, err
	}
	req, err := c.request(ctx, http.MethodGet, "/metrics", "", nil)
	if err != nil {
		return Metrics{}, err
	}
	resp, err := c.http.Do(req) // #nosec G704 -- the configured engine
	if err != nil {
		return Metrics{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return Metrics{}, &problem{Status: resp.StatusCode, Type: "metrics"}
	}
	text, err := io.ReadAll(io.LimitReader(resp.Body, maxMetrics))
	if err != nil {
		return Metrics{}, err
	}
	s := parseSeries(string(text))
	if _, ok := s["seedpipe_engine_uptime_seconds"]; !ok {
		return Metrics{}, fmt.Errorf("seedpipe /metrics: no seedpipe figures in the answer")
	}
	return s.metrics(), nil
}

// series are Prometheus samples by name, labels included as written:
// seedpipe's labels have fixed values in a fixed order.
type series map[string]float64

// parseSeries reads the Prometheus text format as seedpipe writes it: one
// sample a line, without timestamps.
func parseSeries(text string) series {
	out := series{}
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		at := strings.LastIndexByte(line, ' ')
		if at < 0 || strings.HasPrefix(line, "#") {
			continue
		}
		if v, err := strconv.ParseFloat(line[at+1:], 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) {
			out[line[:at]] = v
		}
	}
	return out
}

func (s series) count(name string) int64 { return int64(s[name]) }

func (s series) seconds(name string) time.Duration {
	return time.Duration(s[name] * float64(time.Second))
}

func (s series) metrics() Metrics {
	m := Metrics{
		Uptime: s.seconds("seedpipe_engine_uptime_seconds"),
		Memory: s.count("process_resident_memory_bytes"), CPUTime: s.seconds("process_cpu_seconds_total"),
		CacheUsed: s.count("seedpipe_cache_charged_bytes"), CacheLimit: s.count("seedpipe_cache_capacity_bytes"),
		Downloaded: s.count("seedpipe_downloaded_bytes_total"), Uploaded: s.count("seedpipe_uploaded_bytes_total"),
		Served: s.count("seedpipe_stream_served_bytes_total"),
		Stalls: s.count("seedpipe_stall_warnings_total"), StreamFailures: s.count("seedpipe_stream_failures_total"),
		PiecesVerified: s.count("seedpipe_pieces_verified_total"), PiecesFailed: s.count("seedpipe_hash_failures_total"),
		PeerPort: int(s.count("seedpipe_bt_port")),
		PeersIn: s.count(`seedpipe_inbound_connections_total{transport="tcp",result="accepted"}`) +
			s.count(`seedpipe_inbound_connections_total{transport="utp",result="accepted"}`),
		DHTEnabled: s["seedpipe_config_dht_enabled"] > 0, DHTRunning: s["seedpipe_dht_running"] > 0,
		DHTNodes:      s.count("seedpipe_dht_nodes"),
		StoreFailures: s.count("seedpipe_store_write_failures_total"),
	}
	if n := s["seedpipe_stream_first_byte_seconds_count"]; n > 0 {
		m.FirstByte = time.Duration(s["seedpipe_stream_first_byte_seconds_sum"] / n * float64(time.Second))
	}
	return m
}
