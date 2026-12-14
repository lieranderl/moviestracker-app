package seedpipe_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
)

// metricsText is part of what seedpipe 1.0.1 answers at /metrics.
const metricsText = `# HELP seedpipe_build_info Version.
# TYPE seedpipe_build_info gauge
seedpipe_build_info{version="1.0.1",commit="f8dab431be7c",profile="desktop"} 1
seedpipe_engine_uptime_seconds 3725.5
seedpipe_peers 12
seedpipe_inbound_connections_total{transport="tcp",result="accepted"} 3
seedpipe_inbound_connections_total{transport="tcp",result="rejected"} 50
seedpipe_inbound_connections_total{transport="utp",result="accepted"} 4
seedpipe_stream_served_bytes_total 5242880
seedpipe_stream_first_byte_seconds_bucket{le="0.1"} 1
seedpipe_stream_first_byte_seconds_sum 3
seedpipe_stream_first_byte_seconds_count 4
seedpipe_stall_warnings_total 2
seedpipe_stream_failures_total 1
seedpipe_downloaded_bytes_total 1073741824
seedpipe_uploaded_bytes_total 104857600
seedpipe_pieces_verified_total 900
seedpipe_hash_failures_total 5
seedpipe_cache_capacity_bytes 2.68435456e+08
seedpipe_cache_charged_bytes 67108864
seedpipe_bt_port 51820
seedpipe_config_dht_enabled 1
seedpipe_dht_running 1
seedpipe_dht_nodes 312
seedpipe_store_write_failures_total 6
process_resident_memory_bytes 41943040
process_cpu_seconds_total 12.5
`

func serveMetrics(t *testing.T, status int, text string) *seedpipe.Engine {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/metrics" || r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(text))
	}))
	t.Cleanup(ts.Close)
	return seedpipe.NewEngine(ts.URL, token)
}

func TestMetricsAreWhatSeedpipeMeasuresOfItself(t *testing.T) {
	got, err := serveMetrics(t, http.StatusOK, metricsText).Metrics(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := seedpipe.Metrics{
		Uptime: 3725500 * time.Millisecond, Memory: 40 << 20, CPUTime: 12500 * time.Millisecond,
		CacheUsed: 64 << 20, CacheLimit: 256 << 20,
		Downloaded: 1 << 30, Uploaded: 100 << 20, Served: 5 << 20,
		FirstByte: 750 * time.Millisecond, Stalls: 2, StreamFailures: 1,
		PiecesVerified: 900, PiecesFailed: 5,
		PeerPort: 51820, PeersIn: 7, DHTEnabled: true, DHTRunning: true, DHTNodes: 312,
		StoreFailures: 6,
	}
	if got != want {
		t.Errorf("metrics =\n%+v, want\n%+v", got, want)
	}
}

func TestAFigureSeedpipeCannotMeasureIsLeftOut(t *testing.T) {
	got, err := serveMetrics(t, http.StatusOK, "seedpipe_engine_uptime_seconds 1\nseedpipe_stream_first_byte_seconds_sum 0\nseedpipe_stream_first_byte_seconds_count 0\nprocess_resident_memory_bytes NaN\n").Metrics(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if want := (seedpipe.Metrics{Uptime: time.Second}); got != want {
		t.Errorf("metrics = %+v, want only the uptime", got)
	}
}

func TestAnAnswerThatIsNotMetricsIsAnError(t *testing.T) {
	for name, e := range map[string]*seedpipe.Engine{
		"refused":  serveMetrics(t, http.StatusForbidden, `{"type":"urn:seedpipe:problem:local-control-only"}`),
		"a page":   serveMetrics(t, http.StatusOK, "<html>a proxy's page</html>\n"),
		"no reply": seedpipe.NewEngine("http://127.0.0.1:1", token),
	} {
		if _, err := e.Metrics(t.Context()); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
