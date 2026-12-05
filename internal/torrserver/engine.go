package torrserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/torrents"
)

// Engine is TorrServer as Moviestracker's torrent engine. It follows the
// Manager, so a TorrServer address changed in Sources applies at once.
type Engine struct {
	m *Manager
}

var _ torrents.Engine = (*Engine)(nil)

// NewEngine returns the engine of the TorrServer m holds.
func NewEngine(m *Manager) *Engine { return &Engine{m: m} }

// ClientOf returns the TorrServer client behind e, for what only TorrServer
// does (GStreamer, its settings, HTTPS); false when e is another engine.
func ClientOf(e torrents.Engine) (*Client, bool) {
	if te, ok := e.(*Engine); ok {
		return te.m.Client(), true
	}
	return nil, false
}

// Name names TorrServer for people.
const Name = "TorrServer"

// Info reports TorrServer's version and whether its GStreamer converts to HLS;
// Detail is its EchoInfo.
func (e *Engine) Info(ctx context.Context) (torrents.Info, error) {
	echo, err := e.m.Client().Echo(ctx)
	return InfoOf(echo), engineErr(err)
}

// InfoOf is TorrServer's echo as Moviestracker's engine info.
func InfoOf(echo EchoInfo) torrents.Info {
	return torrents.Info{
		Name:    Name,
		Version: echo.Version,
		HLS:     torrents.Capability{Known: echo.GSTKnown, Available: echo.GSTAvailable},
		Detail:  echo,
	}
}

// EchoOf is TorrServer's own report in info (zero for another engine's or
// none), for TorrServer-only pages and features.
func EchoOf(info torrents.Info) EchoInfo {
	echo, _ := info.Detail.(EchoInfo)
	return echo
}

// List returns TorrServer's list; it wakes no torrent.
func (e *Engine) List(ctx context.Context) ([]torrents.Torrent, error) {
	list, err := e.m.Client().ListTorrents(ctx)
	if err != nil {
		return nil, engineErr(err)
	}
	return ToTorrents(list), nil
}

// Torrent returns a torrent's live stats from the list.
func (e *Engine) Torrent(ctx context.Context, hash string) (torrents.Torrent, error) {
	t, err := e.m.Client().TorrentStats(ctx, hash)
	if err != nil {
		return torrents.Torrent{}, engineErr(err)
	}
	return ToTorrent(*t), nil
}

// Files gets a torrent's files, then drops it again when it was idle.
func (e *Engine) Files(ctx context.Context, hash string) (torrents.Torrent, error) {
	d, err := e.m.Client().FetchTorrentFiles(ctx, hash)
	if err != nil {
		return torrents.Torrent{}, engineErr(err)
	}
	return ToTorrent(Torrent{
		Hash: d.Hash, Title: d.Title, Name: d.Name, Poster: d.Poster, TorrentSize: d.TorrentSize,
		Stat: d.Stat, StatString: d.StatString, TotalPeers: d.TotalPeers, FileStats: d.FileStats,
	}), nil
}

// Add adds a torrent and keeps its TMDB title in TorrServer's data field.
func (e *Engine) Add(ctx context.Context, add torrents.Add) error {
	return engineErr(e.m.Client().addTorrent(ctx, add.Link, add.Title, add.Poster, add.Category, DataOf(add.TMDB)))
}

// Upload adds a .torrent file.
func (e *Engine) Upload(ctx context.Context, filename string, data []byte, title string) error {
	return engineErr(e.m.Client().UploadTorrent(ctx, filename, data, title))
}

// Remove deletes a torrent from TorrServer's database.
func (e *Engine) Remove(ctx context.Context, hash string) error {
	return engineErr(e.m.Client().RemoveTorrent(ctx, hash))
}

// CacheSize is TorrServer's CacheSize setting.
func (e *Engine) CacheSize(ctx context.Context) (int64, error) {
	n, err := e.m.Client().CacheSize(ctx)
	return n, engineErr(err)
}

// streamHeaders are the player's request headers a stream passes on.
var streamHeaders = []string{"Range", "Accept", "Accept-Encoding", "User-Agent"}

// StreamRequest asks TorrServer's /stream for a file it holds, with play:
// only a hash is given, so it never adds a torrent.
func (e *Engine) StreamRequest(ctx context.Context, hash string, file int, player *http.Request) (*http.Request, error) {
	addr, user, password := e.m.Endpoint()
	query := url.Values{"link": {hash}, "index": {strconv.Itoa(file)}}.Encode() + "&play"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, addr+"/stream?"+query, nil) // #nosec G704 -- the configured engine
	if err != nil {
		return nil, err
	}
	if player != nil {
		req.Method = player.Method
		CopyHeaders(req.Header, player.Header, streamHeaders...)
	}
	if user != "" {
		req.SetBasicAuth(user, password)
	}
	return req, nil
}

// CopyHeaders copies the named headers from src to dst.
func CopyHeaders(dst, src http.Header, names ...string) {
	for _, h := range names {
		if v := src.Get(h); v != "" {
			dst.Set(h, v)
		}
	}
}

// SaveResume sets TorrServer's viewed timecode of the file.
func (e *Engine) SaveResume(ctx context.Context, hash string, file int, at time.Duration) error {
	return engineErr(e.m.Client().SetViewed(ctx, hash, file, at.Seconds()))
}

// Resume is TorrServer's viewed timecode of the file.
func (e *Engine) Resume(ctx context.Context, hash string, file int) (time.Duration, error) {
	at, err := e.m.Client().Timecode(ctx, hash, file)
	return at, engineErr(err)
}

// engineErr maps TorrServer's errors to Moviestracker's.
func engineErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrUnauthorized):
		return fmt.Errorf("%w: %w", torrents.ErrUnauthorized, err)
	case errors.Is(err, ErrTorrentNotFound):
		return fmt.Errorf("%w: %w", torrents.ErrNotFound, err)
	}
	return err
}

// ToTorrents maps TorrServer's torrents to Moviestracker's.
func ToTorrents(list []Torrent) []torrents.Torrent {
	if list == nil {
		return nil
	}
	out := make([]torrents.Torrent, len(list))
	for i, t := range list {
		out[i] = ToTorrent(t)
	}
	return out
}

// ToTorrent maps a TorrServer torrent (as its API or the browser sends it)
// to Moviestracker's.
func ToTorrent(t Torrent) torrents.Torrent {
	kind, id := t.TMDB()
	out := torrents.Torrent{
		Hash: t.Hash, Title: t.Title, Name: t.Name, Poster: t.Poster, Category: t.Category,
		TMDB: torrents.TitleRef{Kind: kind, ID: id}, Size: t.TorrentSize, State: stateOf(t.Stat),
		Loaded: t.LoadedSize, Buffered: t.Preloaded, DownloadRate: t.Download, UploadRate: t.Upload,
		Seeders: t.Connected, ActivePeers: t.ActivePeers, TotalPeers: t.TotalPeers,
		Downloaded: t.Downloaded, Uploaded: t.Uploaded, Files: ToFiles(t.FileStats),
	}
	if t.Timestamp > 0 {
		out.Added = time.Unix(t.Timestamp, 0)
	}
	return out
}

// ToFiles maps TorrServer's files (numbered from 1, as Moviestracker's are).
func ToFiles(files []FileStat) []torrents.File {
	if files == nil {
		return nil
	}
	out := make([]torrents.File, len(files))
	for i, f := range files {
		out[i] = torrents.File{Number: f.ID, Path: f.Path, Size: f.Length}
	}
	return out
}

// stateOf maps TorrServer's stat codes.
func stateOf(stat int) torrents.State {
	switch stat {
	case 0:
		return torrents.StateAdded
	case 1:
		return torrents.StateResolving
	case 2:
		return torrents.StatePreloading
	case 3:
		return torrents.StateActive
	case 4:
		return torrents.StateClosed
	case statInDB:
		return torrents.StateIdle
	}
	return torrents.StateUnknown
}

// DataOf is the TorrServer data field that records ref; empty for none.
func DataOf(ref torrents.TitleRef) string {
	if !ref.Valid() {
		return ""
	}
	b, _ := json.Marshal(map[string]any{"tmdb": map[string]any{"id": ref.ID, "type": ref.Kind}})
	return string(b)
}
