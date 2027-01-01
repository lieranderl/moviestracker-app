package seedpipe

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/torrents"
)

// Engine is seedpipe behind Moviestracker's engine model. Its endpoint can
// change while it is in use (Settings → Sources, a restarted managed
// seedpipe).
type Engine struct {
	c atomic.Pointer[client]

	settings sync.Mutex // held while settings are read, changed and saved

	mu    sync.Mutex
	files map[string][]torrents.File    // per hash; a torrent's files never change
	media map[string]torrents.MediaInfo // per hash/file, once read
	cache struct {
		size int64
		at   time.Time
	}
}

var _ torrents.Engine = (*Engine)(nil)

// NewEngine returns the engine for the seedpipe at base, using token. An
// address it cannot use leaves it without one, so every call fails until
// SetEndpoint gives it one.
func NewEngine(base, token string) *Engine {
	e := &Engine{files: map[string][]torrents.File{}, media: map[string]torrents.MediaInfo{}}
	_ = e.SetEndpoint(base, token)
	return e
}

// SetEndpoint points the engine at another seedpipe.
func (e *Engine) SetEndpoint(base, token string) error {
	c, err := newClient(base, token)
	if err != nil {
		return err
	}
	e.c.Store(c)
	e.mu.Lock()
	e.files = map[string][]torrents.File{}
	e.media = map[string]torrents.MediaInfo{}
	e.cache.at = time.Time{}
	e.mu.Unlock()
	return nil
}

// Endpoint is the seedpipe in use and its token.
func (e *Engine) Endpoint() (base, token string) {
	if c := e.c.Load(); c != nil {
		return c.base, c.token
	}
	return "", ""
}

func (e *Engine) client() (*client, error) {
	if c := e.c.Load(); c != nil {
		return c, nil
	}
	return nil, fmt.Errorf("no seedpipe address")
}

// Status is seedpipe's /api/v1/status, as far as Moviestracker reads it.
type Status struct {
	Version string `json:"version"`
	Build   struct {
		Commit string `json:"commit"`
		Date   string `json:"date"`
	} `json:"build"`
	Cache struct {
		ConfiguredBytes int64 `json:"configured_bytes"`
		BudgetBytes     int64 `json:"budget_bytes"`
	} `json:"cache"`
	Network struct {
		BTPort int `json:"bt_port"`
		// BTPortError is why the peer port could not be opened; empty when it
		// is open or closed on purpose.
		BTPortError string `json:"bt_port_error"`
	} `json:"network"`
	Profile  string `json:"profile"`
	Torrents int    `json:"torrents"`
	UptimeMS int64  `json:"uptime_ms"`
	// HLS says desktop HLS is on: serve --web-hls with a worker that
	// passed its check.
	HLS bool `json:"hls"`
}

// Status reads seedpipe's status.
func (e *Engine) Status(ctx context.Context) (Status, error) {
	c, err := e.client()
	if err != nil {
		return Status{}, err
	}
	var st Status
	_, err = c.get(ctx, "/api/v1/status", &st)
	return st, err
}

// Info is seedpipe's version and whether its desktop HLS is on.
func (e *Engine) Info(ctx context.Context) (torrents.Info, error) {
	st, err := e.Status(ctx)
	if err != nil {
		return torrents.Info{Name: Name}, err
	}
	e.rememberCache(st.Cache.ConfiguredBytes)
	return torrents.Info{Name: Name, Version: st.Version, HLS: torrents.Capability{Known: true, Available: st.HLS}, Detail: st}, nil
}

// CacheSize is seedpipe's configured cache, read at most once a minute.
func (e *Engine) CacheSize(ctx context.Context) (int64, error) {
	e.mu.Lock()
	size, at := e.cache.size, e.cache.at
	e.mu.Unlock()
	if !at.IsZero() && time.Since(at) < time.Minute {
		return size, nil
	}
	st, err := e.Status(ctx)
	if err != nil {
		return 0, err
	}
	e.rememberCache(st.Cache.ConfiguredBytes)
	return st.Cache.ConfiguredBytes, nil
}

func (e *Engine) rememberCache(size int64) {
	e.mu.Lock()
	e.cache.size, e.cache.at = size, time.Now()
	e.mu.Unlock()
}

// summary is a torrent in seedpipe's list.
type summary struct {
	InfoHash         string `json:"info_hash"`
	Name             string `json:"name"`
	Title            string `json:"title"`
	DisplayTitle     string `json:"display_title"` // the title, else one made from the name
	SizeBytes        int64  `json:"size_bytes"`
	ConnectedSeeders int    `json:"connected_seeders"`
	Category         string `json:"category"`
	PosterURL        string `json:"poster_url"`
	DescriptionURL   string `json:"description_url"`
	Asleep           bool   `json:"asleep"`
	FileCount        int    `json:"file_count"`
	Peers            int    `json:"peers"`
	KnownPeers       int    `json:"known_peers"`
	PiecesResident   int64  `json:"pieces_resident"`
	PiecesTotal      int64  `json:"pieces_total"`
	AddedAt          int64  `json:"added_at"`
	DownloadRate     int64  `json:"download_bytes_per_sec"`
	UploadRate       int64  `json:"upload_bytes_per_sec"`
}

// file is one of a torrent's files in seedpipe.
type file struct {
	Index            int      `json:"index"`
	Path             []string `json:"path"`
	Bytes            int64    `json:"bytes"`
	ResumePositionMS int64    `json:"resume_position_ms"`
	ResumeFinished   bool     `json:"resume_finished"`
}

// addJob is a magnet seedpipe is still resolving, or gave up on in the last
// ten minutes.
type addJob struct {
	InfoHash string `json:"info_hash"`
	State    string `json:"state"`
}

// addStates are an addJob's states as the engine model's.
var addStates = map[string]torrents.State{"resolving": torrents.StateResolving, "failed": torrents.StateFailed}

// List is every torrent seedpipe holds, page by page, then the magnets it is
// still resolving and those it gave up on.
func (e *Engine) List(ctx context.Context) ([]torrents.Torrent, error) {
	c, err := e.client()
	if err != nil {
		return nil, err
	}
	var out []torrents.Torrent
	seen := map[string]bool{}
	cursor := ""
	for range 1000 { // 500 a page: half a million torrents
		q := url.Values{"limit": {"500"}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var page []summary
		header, err := c.get(ctx, "/api/v1/torrents?"+q.Encode(), &page)
		if err != nil {
			return nil, err
		}
		for _, s := range page {
			t := toTorrent(s)
			if s.FileCount > 0 {
				t.Files, _ = e.cachedFiles(ctx, c, s.InfoHash)
			}
			seen[t.Hash] = true
			out = append(out, t)
		}
		if cursor = header.Get("X-Next-Cursor"); cursor == "" || len(page) == 0 {
			break
		}
	}
	var adds []addJob
	if _, err := c.get(ctx, "/api/v1/adds", &adds); err == nil {
		for _, a := range adds {
			if state, ok := addStates[a.State]; ok && !seen[a.InfoHash] {
				out = append(out, torrents.Torrent{Hash: a.InfoHash, State: state})
			}
		}
	}
	return out, nil
}

// Torrent is one torrent with its files and live stats.
func (e *Engine) Torrent(ctx context.Context, hash string) (torrents.Torrent, error) {
	c, err := e.client()
	if err != nil {
		return torrents.Torrent{}, err
	}
	var s summary
	if _, err := c.get(ctx, "/api/v1/torrents/"+url.PathEscape(hash), &s); err != nil {
		return torrents.Torrent{}, err
	}
	t := toTorrent(s)
	var st torrentStatus
	if _, err := c.get(ctx, "/api/v1/torrents/"+url.PathEscape(hash)+"/status", &st); err == nil {
		st.addTo(&t)
	}
	if s.FileCount > 0 {
		t.Files, _ = e.cachedFiles(ctx, c, hash)
	}
	return t, nil
}

// Files is the torrent with its files.
func (e *Engine) Files(ctx context.Context, hash string) (torrents.Torrent, error) {
	return e.Torrent(ctx, hash)
}

func (e *Engine) cachedFiles(ctx context.Context, c *client, hash string) ([]torrents.File, error) {
	e.mu.Lock()
	files, ok := e.files[hash]
	e.mu.Unlock()
	if ok {
		return files, nil
	}
	raw, err := e.rawFiles(ctx, c, hash)
	if err != nil {
		return nil, err
	}
	files = toFiles(raw)
	if len(files) > 0 && e.c.Load() == c {
		e.mu.Lock()
		e.files[hash] = files
		e.mu.Unlock()
	}
	return files, nil
}

func (e *Engine) rawFiles(ctx context.Context, c *client, hash string) ([]file, error) {
	var raw []file
	_, err := c.get(ctx, "/api/v1/torrents/"+url.PathEscape(hash)+"/files", &raw)
	return raw, err
}

// toTorrent maps a summary. seedpipe's "loaded" means awake in memory: an
// asleep torrent still has its metadata, and file_count says whether it does.
// toFiles maps seedpipe's files, numbered from 0, to Moviestracker's,
// numbered from 1.
func toFiles(raw []file) []torrents.File {
	files := make([]torrents.File, 0, len(raw))
	for _, f := range raw {
		files = append(files, torrents.File{Number: f.Index + 1, Path: strings.Join(f.Path, "/"), Size: f.Bytes})
	}
	return files
}

// Listed is a torrent as a browser read it from seedpipe for the web app:
// its summary (GET /api/v1/torrents) and, once read, its files (GET
// /api/v1/torrents/{ih}/files) and live stats (GET …/status, for the torrent
// it plays). A magnet still resolving is just its info_hash, one seedpipe
// gave up on also its state, "failed".
type Listed struct {
	summary
	State  string         `json:"state,omitempty"`
	Files  []file         `json:"files,omitempty"`
	Status *torrentStatus `json:"status,omitempty"`
}

// FromBrowser maps torrents a browser read from seedpipe, as the engine
// maps its own reads.
func FromBrowser(list []Listed) []torrents.Torrent {
	out := make([]torrents.Torrent, 0, len(list))
	for _, l := range list {
		t := toTorrent(l.summary)
		if state, ok := addStates[l.State]; ok {
			t.State = state
		}
		if len(l.Files) > 0 {
			t.Files = toFiles(l.Files)
		}
		if l.Status != nil {
			l.Status.addTo(&t)
		}
		out = append(out, t)
	}
	return out
}

func toTorrent(s summary) torrents.Torrent {
	state := torrents.StateActive
	switch {
	case s.FileCount == 0:
		state = torrents.StateResolving
	case s.Asleep:
		state = torrents.StateIdle
	}
	var resident int64
	if s.PiecesTotal > 0 {
		resident = s.SizeBytes * s.PiecesResident / s.PiecesTotal
	}
	t := torrents.Torrent{
		Hash: s.InfoHash, Title: s.Title, CleanName: s.DisplayTitle, Name: s.Name, Poster: s.PosterURL,
		Category: categoryOf(s.Category), TMDB: TitleOf(s.DescriptionURL),
		Size: s.SizeBytes, State: state, Loaded: resident, Buffered: resident,
		DownloadRate: float64(s.DownloadRate), UploadRate: float64(s.UploadRate),
		Seeders: s.ConnectedSeeders, ActivePeers: s.Peers, TotalPeers: max(s.KnownPeers, s.Peers),
	}
	if s.AddedAt > 0 {
		t.Added = time.Unix(s.AddedAt, 0)
	}
	return t
}

// categoryOf is seedpipe's category in Moviestracker's terms: its "series"
// is TMDB's "tv"; "none" is no category.
func categoryOf(c string) string {
	switch c {
	case "series":
		return "tv"
	case "none":
		return ""
	}
	return c
}

// seedpipeCategory is Moviestracker's category in seedpipe's terms.
func seedpipeCategory(c string) string {
	switch c {
	case "tv":
		return "series"
	case "movie", "music", "other":
		return c
	}
	return ""
}

var tmdbURL = regexp.MustCompile(`^https://www\.themoviedb\.org/(movie|tv)/(\d+)`)

// TitleOf is the TMDB title a seedpipe description URL points at, if any.
func TitleOf(descriptionURL string) torrents.TitleRef {
	m := tmdbURL.FindStringSubmatch(descriptionURL)
	if m == nil {
		return torrents.TitleRef{}
	}
	id, err := strconv.Atoi(m[2])
	if err != nil {
		return torrents.TitleRef{}
	}
	return torrents.TitleRef{Kind: m[1], ID: id}
}

// DescriptionURL is the TMDB page of a title, which seedpipe keeps as a
// torrent's description URL; empty for no title.
func DescriptionURL(ref torrents.TitleRef) string {
	if !ref.Valid() {
		return ""
	}
	return "https://www.themoviedb.org/" + ref.Kind + "/" + strconv.Itoa(ref.ID)
}

// details are seedpipe's fields for what Moviestracker knows of a torrent.
func details(add torrents.Add) map[string]string {
	out := map[string]string{}
	for k, v := range map[string]string{
		"title": add.Title, "poster_url": add.Poster,
		"category": seedpipeCategory(add.Category), "description_url": DescriptionURL(add.TMDB),
	} {
		if v != "" {
			out[k] = v
		}
	}
	return out
}

// Add adds a magnet or a torrent URL with what Moviestracker knows of it, or
// alone when seedpipe refuses those details. A magnet seedpipe is still
// resolving is added: the list shows it resolving.
func (e *Engine) Add(ctx context.Context, add torrents.Add) error {
	err := e.add(ctx, add.Link, details(add))
	if refusesDetails(err) {
		return e.add(ctx, add.Link, map[string]string{})
	}
	return err
}

// refusesDetails says err is about a torrent's title, poster or other
// details, not the torrent.
func refusesDetails(err error) bool {
	var p *problem
	return errors.As(err, &p) && p.slug() == "invalid-torrent-details"
}

// base32Hash is an info-hash in base32, alone or in a magnet. seedpipe takes a
// hash alone in hex only, and a base32 one in a magnet, in upper case.
var base32Hash = regexp.MustCompile(`(?i)^(magnet:\?(?:.*&)?xt=urn:btih:)?([a-z2-7]{32})(&.*)?$`)

// linkFor is link as seedpipe takes it.
func linkFor(link string) string {
	m := base32Hash.FindStringSubmatch(link)
	switch {
	case m == nil:
		return link
	case m[1] != "":
		return m[1] + strings.ToUpper(m[2]) + m[3]
	case m[3] == "":
		return "magnet:?xt=urn:btih:" + strings.ToUpper(m[2])
	}
	return link
}

// addWaitSeconds is how long seedpipe holds an add for a magnet's info before
// it answers that it keeps looking (20 when not told).
const addWaitSeconds = "3"

func (e *Engine) add(ctx context.Context, link string, body map[string]string) error {
	c, err := e.client()
	if err != nil {
		return err
	}
	body["link"] = linkFor(link)
	header, err := c.sendJSON(ctx, http.MethodPost, "/api/v1/torrents?wait_seconds="+addWaitSeconds, body)
	// A 503 pointing at an add job is a magnet seedpipe keeps resolving, which
	// the list shows; without one seedpipe was busy and added nothing.
	var p *problem
	if errors.As(err, &p) && p.Status == http.StatusServiceUnavailable && strings.HasPrefix(header.Get("Location"), "/api/v1/adds/") {
		return nil
	}
	return err
}

// Upload adds a .torrent file.
func (e *Engine) Upload(ctx context.Context, filename string, data []byte, title string) error {
	return e.upload(ctx, filename, data, details(torrents.Add{Title: title}))
}

// UploadFor adds a .torrent file with what Moviestracker knows of it (about's
// link is not used), or alone when seedpipe refuses those details.
func (e *Engine) UploadFor(ctx context.Context, filename string, data []byte, about torrents.Add) error {
	err := e.upload(ctx, filename, data, details(about))
	if refusesDetails(err) {
		return e.upload(ctx, filename, data, nil)
	}
	return err
}

func (e *Engine) upload(ctx context.Context, filename string, data []byte, fields map[string]string) error {
	c, err := e.client()
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	if _, err := w.CreateFormFile("torrent", filename); err != nil {
		return err
	}
	// A part's writer passes its bytes straight to buf, so the file goes
	// there directly (and no io.Writer of unknown kind carries it).
	buf.Write(data)
	for k, v := range fields {
		if err := w.WriteField(k, v); err != nil {
			return err
		}
	}
	if err := w.Close(); err != nil {
		return err
	}
	req, err := c.request(ctx, http.MethodPost, "/api/v1/torrents", w.FormDataContentType(), &buf)
	if err != nil {
		return err
	}
	_, err = c.do(req, nil)
	return err
}

// Remove deletes a torrent from seedpipe.
func (e *Engine) Remove(ctx context.Context, hash string) error {
	c, err := e.client()
	if err != nil {
		return err
	}
	req, err := c.request(ctx, http.MethodDelete, "/api/v1/torrents/"+url.PathEscape(hash), "", nil)
	if err != nil {
		return err
	}
	_, err = c.do(req, nil)
	e.mu.Lock()
	delete(e.files, hash)
	e.mu.Unlock()
	return err
}

// streamHeaders are the player's request headers a stream passes on.
var streamHeaders = []string{"Range", "Accept", "Accept-Encoding", "User-Agent", "If-Range", "If-None-Match"}

// StreamRequest asks seedpipe's /stream for file (1-based) of a torrent.
func (e *Engine) StreamRequest(ctx context.Context, hash string, n int, player *http.Request) (*http.Request, error) {
	c, err := e.client()
	if err != nil {
		return nil, err
	}
	if n < 1 {
		return nil, fmt.Errorf("file %d: files are numbered from 1", n)
	}
	req, err := c.request(ctx, http.MethodGet, "/stream/"+url.PathEscape(hash)+"/"+strconv.Itoa(n-1), "", nil)
	if err != nil {
		return nil, err
	}
	if player != nil {
		req.Method = player.Method
		for _, h := range streamHeaders {
			if v := player.Header.Get(h); v != "" {
				req.Header.Set(h, v)
			}
		}
	}
	return req, nil
}

// SaveResume keeps where file n (1-based) was left, in seedpipe. With the
// file's length (0 when unknown) seedpipe marks one left at its end watched.
func (e *Engine) SaveResume(ctx context.Context, hash string, n int, at, length time.Duration) error {
	c, err := e.client()
	if err != nil {
		return err
	}
	path := "/api/v1/torrents/" + url.PathEscape(hash) + "/files/" + strconv.Itoa(n-1) + "/resume"
	body := map[string]int64{"position_ms": at.Milliseconds()}
	if ms := length.Milliseconds(); ms > 0 {
		body["duration_ms"] = ms
	}
	_, err = c.sendJSON(ctx, http.MethodPut, path, body)
	return err
}

// Resume is where seedpipe says file n (1-based) was left; 0 for a file
// never played or played to the end.
func (e *Engine) Resume(ctx context.Context, hash string, n int) (time.Duration, error) {
	c, err := e.client()
	if err != nil {
		return 0, err
	}
	raw, err := e.rawFiles(ctx, c, hash)
	if err != nil {
		return 0, err
	}
	for _, f := range raw {
		if f.Index == n-1 && !f.ResumeFinished {
			return time.Duration(f.ResumePositionMS) * time.Millisecond, nil
		}
	}
	return 0, nil
}
