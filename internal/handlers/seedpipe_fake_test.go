package handlers

// Test doubles of seedpipe, the torrent engine, used by this package's tests
// and, through the exported names, by package handlers_test.

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/lieranderl/moviestracker-app/internal/config"
)

const seedpipeTestToken = "sp-token"

// SeedpipeTestToken is the token every seedpipe double asks for.
const SeedpipeTestToken = seedpipeTestToken

// fakeSeedpipe records the torrents added to it and lists none.
func fakeSeedpipe(t *testing.T) (*httptest.Server, *[]map[string]string) {
	t.Helper()
	var mu sync.Mutex
	var adds []map[string]string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+seedpipeTestToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/api/v1/status":
			_, _ = w.Write([]byte(`{"version":"0.2.0","cache":{"configured_bytes":67108864}}`))
		case r.URL.Path == "/api/v1/torrents" && r.Method == http.MethodPost:
			var body map[string]string
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &body)
			mu.Lock()
			adds = append(adds, body)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
		case r.URL.Path == "/api/v1/torrents", r.URL.Path == "/api/v1/adds":
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	return ts, &adds
}

// UseSeedpipeAt saves the seedpipe at url, an external one, as the engine
// in use, as Settings → Sources does. A server opened on store afterwards
// streams from it.
func UseSeedpipeAt(tb testing.TB, store *config.Store, url string) {
	tb.Helper()
	if err := store.Update(func(st *config.State) error {
		st.Seedpipe = config.Seedpipe{Mode: config.EngineExternal, URL: url, Token: seedpipeTestToken}
		return nil
	}); err != nil {
		tb.Fatalf("save seedpipe: %v", err)
	}
}

// WithSeedpipeAt makes the seedpipe at url the engine of the server cfg
// opens.
func WithSeedpipeAt(tb testing.TB, cfg *Config, url string) {
	tb.Helper()
	UseSeedpipeAt(tb, cfg.Store, url)
}

// newSeedpipeServer is a server whose saved engine is the seedpipe at url.
func newSeedpipeServer(t *testing.T, details *fakeTMDBDetails, url string, set ...func(*Config)) *Server {
	t.Helper()
	cfg := validTestConfig(t)
	cfg.Details = details
	cfg.Torrents = &fakeJacRed{}
	WithSeedpipeAt(t, &cfg, url)
	for _, f := range set {
		f(&cfg)
	}
	return newTestServerWithConfig(t, cfg)
}

// SeedpipeTorrent is a torrent a SeedpipeDouble holds, in seedpipe's terms:
// Category is "movie", "series", "music", "other" or "", and Files are
// numbered from 0. No files is a magnet still resolving; a Failed one is a
// magnet it gave up on, which it holds no torrent of and lists only among
// its adds.
type SeedpipeTorrent struct {
	Hash, Title, Name string
	Category, Poster  string
	DescriptionURL    string
	Size              int64
	Asleep            bool
	AddedAt           int64
	Peers, Seeders    int
	Download, Upload  int64 // bytes a second
	Resident, Pieces  int64 // pieces in the cache, of all
	Downloaded, Sent  int64 // transfer totals
	Files             []SeedpipeFile
	Failed            bool
}

// SeedpipeFile is one of a torrent's files.
type SeedpipeFile struct {
	Path     string // "/"-separated
	Bytes    int64
	ResumeMS int64
	Finished bool
}

// SeedpipeUpload is a .torrent file uploaded to a SeedpipeDouble.
type SeedpipeUpload struct {
	Filename string
	Fields   map[string]string
}

// SeedpipeDouble is a seedpipe that holds the torrents a test gives it,
// streams "video bytes" for any file, and records what it is asked.
type SeedpipeDouble struct {
	*httptest.Server

	mu       sync.Mutex
	torrents []SeedpipeTorrent
	seen     []string // method and request URI
	adds     []map[string]string
	uploads  []SeedpipeUpload
	removed  []string
	hls      bool
	down     bool
	failing  bool
	listAdds bool
	stream   http.HandlerFunc
	metrics  string
}

// NewSeedpipeDouble starts a seedpipe holding torrents.
func NewSeedpipeDouble(t testing.TB, torrents ...SeedpipeTorrent) *SeedpipeDouble {
	t.Helper()
	d := &SeedpipeDouble{torrents: torrents}
	d.Server = httptest.NewServer(http.HandlerFunc(d.serve))
	t.Cleanup(d.Close)
	return d
}

// SetHLS turns seedpipe's desktop HLS on or off.
func (d *SeedpipeDouble) SetHLS(on bool) { d.set(func() { d.hls = on }) }

// SetDown makes its status answer 503: seedpipe is not ready.
func (d *SeedpipeDouble) SetDown(down bool) { d.set(func() { d.down = down }) }

// SetFailing makes it refuse to add, remove or read torrents.
func (d *SeedpipeDouble) SetFailing(failing bool) { d.set(func() { d.failing = failing }) }

// ListAdds makes the torrents added by link appear in its list.
func (d *SeedpipeDouble) ListAdds() { d.set(func() { d.listAdds = true }) }

// SetStream answers stream requests with h instead of "video bytes".
func (d *SeedpipeDouble) SetStream(h http.HandlerFunc) { d.set(func() { d.stream = h }) }

// SetMetrics serves text, in Prometheus' format, as its /metrics.
func (d *SeedpipeDouble) SetMetrics(text string) { d.set(func() { d.metrics = text }) }

// Hold replaces the torrents it holds.
func (d *SeedpipeDouble) Hold(torrents ...SeedpipeTorrent) { d.set(func() { d.torrents = torrents }) }

func (d *SeedpipeDouble) set(f func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	f()
}

// Asked is every request (method and URI) whose URI starts with prefix.
func (d *SeedpipeDouble) Asked(method, prefix string) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	for _, call := range d.seen {
		m, uri, _ := strings.Cut(call, " ")
		if (method == "" || m == method) && strings.HasPrefix(uri, prefix) {
			out = append(out, uri)
		}
	}
	return out
}

// Adds are the bodies of the links added to it.
func (d *SeedpipeDouble) Adds() []map[string]string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.adds)
}

// Uploads are the .torrent files uploaded to it.
func (d *SeedpipeDouble) Uploads() []SeedpipeUpload {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.uploads)
}

// Removed are the hashes of the torrents removed from it.
func (d *SeedpipeDouble) Removed() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.removed)
}

// Resume is where it keeps file (numbered from 0) of hash left, in ms.
func (d *SeedpipeDouble) Resume(hash string, file int) (int64, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, t := range d.torrents {
		if t.Hash == hash && file >= 0 && file < len(t.Files) {
			return t.Files[file].ResumeMS, true
		}
	}
	return 0, false
}

type seedpipeSummary struct {
	InfoHash         string `json:"info_hash"`
	Name             string `json:"name,omitempty"`
	Title            string `json:"title,omitempty"`
	SizeBytes        int64  `json:"size_bytes"`
	ConnectedSeeders int    `json:"connected_seeders"`
	Category         string `json:"category,omitempty"`
	PosterURL        string `json:"poster_url,omitempty"`
	DescriptionURL   string `json:"description_url,omitempty"`
	Asleep           bool   `json:"asleep"`
	FileCount        int    `json:"file_count"`
	Peers            int    `json:"peers"`
	PiecesResident   int64  `json:"pieces_resident"`
	PiecesTotal      int64  `json:"pieces_total"`
	AddedAt          int64  `json:"added_at,omitempty"`
	DownloadRate     int64  `json:"download_bytes_per_sec"`
	UploadRate       int64  `json:"upload_bytes_per_sec"`
}

func (t SeedpipeTorrent) summary() seedpipeSummary {
	return seedpipeSummary{
		InfoHash: t.Hash, Name: t.Name, Title: t.Title, SizeBytes: t.Size, ConnectedSeeders: t.Seeders,
		Category: t.Category, PosterURL: t.Poster, DescriptionURL: t.DescriptionURL, Asleep: t.Asleep,
		FileCount: len(t.Files), Peers: t.Peers, PiecesResident: t.Resident, PiecesTotal: t.Pieces,
		AddedAt: t.AddedAt, DownloadRate: t.Download, UploadRate: t.Upload,
	}
}

func (d *SeedpipeDouble) serve(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	d.seen = append(d.seen, r.Method+" "+r.URL.RequestURI())
	stream, failing := d.stream, d.failing
	d.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+seedpipeTestToken {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/stream/"); ok {
		if strings.Count(rest, "/") != 1 {
			http.NotFound(w, r)
			return
		}
		if stream != nil {
			stream(w, r)
			return
		}
		_, _ = w.Write([]byte("video bytes"))
		return
	}
	fail := func() {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"type":"urn:seedpipe:problem:internal"}`))
	}
	switch {
	case r.URL.Path == "/api/v1/status":
		d.mu.Lock()
		down, hls := d.down, d.hls
		d.mu.Unlock()
		if down {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		writeSeedpipeJSON(w, map[string]any{"version": "0.2.0", "hls": hls, "cache": map[string]int64{"configured_bytes": 67108864}})
	case r.URL.Path == "/metrics":
		d.mu.Lock()
		metrics := d.metrics
		d.mu.Unlock()
		if metrics == "" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(metrics))
	case r.URL.Path == "/api/v1/adds":
		d.mu.Lock()
		jobs := []map[string]string{}
		for _, t := range d.torrents {
			if t.Failed {
				jobs = append(jobs, map[string]string{"info_hash": t.Hash, "state": "failed", "error": "metadata timeout"})
			}
		}
		d.mu.Unlock()
		writeSeedpipeJSON(w, jobs)
	case r.URL.Path == "/api/v1/torrents" && r.Method == http.MethodPost:
		if failing {
			fail()
			return
		}
		d.add(w, r)
	case r.URL.Path == "/api/v1/torrents" && r.Method == http.MethodGet:
		d.mu.Lock()
		list := make([]seedpipeSummary, 0, len(d.torrents))
		for _, t := range d.torrents {
			if !t.Failed {
				list = append(list, t.summary())
			}
		}
		d.mu.Unlock()
		writeSeedpipeJSON(w, list)
	case strings.HasPrefix(r.URL.Path, "/api/v1/torrents/"):
		if failing {
			fail()
			return
		}
		d.torrent(w, r, strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/torrents/"), "/"))
	default:
		http.NotFound(w, r)
	}
}

func (d *SeedpipeDouble) add(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		if err := r.ParseMultipartForm(1 << 20); err != nil { // #nosec G120 -- a test double
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		fields := map[string]string{}
		for k, v := range r.MultipartForm.Value {
			fields[k] = v[0]
		}
		d.mu.Lock()
		for _, fhs := range r.MultipartForm.File {
			for _, fh := range fhs {
				d.uploads = append(d.uploads, SeedpipeUpload{Filename: fh.Filename, Fields: fields})
			}
		}
		d.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		return
	}
	var body map[string]string
	raw, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(raw, &body)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.adds = append(d.adds, body)
	if d.listAdds {
		hash := strings.ToLower(strings.TrimPrefix(strings.Split(body["link"], "&")[0], "magnet:?xt=urn:btih:"))
		d.torrents = append(d.torrents, SeedpipeTorrent{Hash: hash, Title: body["title"], Category: body["category"], DescriptionURL: body["description_url"]})
	}
	w.WriteHeader(http.StatusCreated)
}

// torrent answers /api/v1/torrents/{hash}[/…]: path is what follows.
func (d *SeedpipeDouble) torrent(w http.ResponseWriter, r *http.Request, path []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	i := slices.IndexFunc(d.torrents, func(t SeedpipeTorrent) bool { return t.Hash == path[0] })
	if i < 0 {
		http.NotFound(w, r)
		return
	}
	t := &d.torrents[i]
	switch {
	case len(path) == 1 && r.Method == http.MethodDelete:
		d.removed = append(d.removed, t.Hash)
		d.torrents = slices.Delete(d.torrents, i, i+1)
		w.WriteHeader(http.StatusNoContent)
	case t.Failed:
		http.NotFound(w, r)
	case len(path) == 1:
		writeSeedpipeJSON(w, t.summary())
	case len(path) == 2 && path[1] == "status":
		writeSeedpipeJSON(w, map[string]any{"transfer": map[string]int64{"downloaded_bytes": t.Downloaded, "uploaded_bytes": t.Sent,
			"download_bytes_per_sec": t.Download, "upload_bytes_per_sec": t.Upload}})
	case len(path) == 2 && path[1] == "files":
		files := make([]map[string]any, 0, len(t.Files))
		for n, f := range t.Files {
			files = append(files, map[string]any{"index": n, "path": strings.Split(f.Path, "/"), "bytes": f.Bytes,
				"resume_position_ms": f.ResumeMS, "resume_finished": f.Finished})
		}
		writeSeedpipeJSON(w, files)
	case len(path) == 4 && path[1] == "files" && path[3] == "hls" && r.Method == http.MethodPost && !d.hls:
		// It converts nothing; a SeedpipeDouble runs no conversions either way.
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"type":"urn:seedpipe:problem:hls-unavailable"}`))
	case len(path) == 4 && path[1] == "files" && path[3] == "resume" && r.Method == http.MethodPut:
		n, err := strconv.Atoi(path[2])
		if err != nil || n < 0 || n >= len(t.Files) {
			http.NotFound(w, r)
			return
		}
		var body struct {
			PositionMS int64 `json:"position_ms"`
			DurationMS int64 `json:"duration_ms"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		t.Files[n].ResumeMS, t.Files[n].Finished = body.PositionMS, false
		// seedpipe drops the mark of a film in its last 2% or last minute.
		if d := body.DurationMS; d > 0 && (body.PositionMS*100 >= d*98 || d-body.PositionMS <= 60_000) {
			t.Files[n].ResumeMS = 0
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

func writeSeedpipeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
