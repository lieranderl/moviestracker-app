// Package torrents is Moviestracker's own model of the torrent engine it
// streams through: the torrents it holds, their files and live stats, and the
// Engine contract every engine adapter implements. It knows no engine: each
// adapter (internal/seedpipe) maps its engine's API into these types, so the
// pages, the live views and the dashboard never see an engine's own JSON.
package torrents

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// ErrUnauthorized is the engine refusing the login (or asking for one).
var ErrUnauthorized = errors.New("the torrent engine refused the login")

// ErrNotFound is a torrent the engine does not hold.
var ErrNotFound = errors.New("torrent not found")

// ErrRefused is a torrent the engine cannot take, now or later.
var ErrRefused = errors.New("the torrent engine cannot take this torrent")

// Engine is a torrent engine as Moviestracker uses it. Listing and stats
// must never wake a torrent the engine keeps idle: the live pollers call
// them every few seconds. File numbers are Moviestracker's own, 1-based;
// an adapter converts them to its engine's.
type Engine interface {
	// Info says whether the engine answers, its name and version and what
	// it can do.
	Info(ctx context.Context) (Info, error)
	// List returns every torrent the engine holds, with the files it knows.
	List(ctx context.Context) ([]Torrent, error)
	// Torrent returns one torrent's live stats; ErrNotFound when the engine
	// does not hold it.
	Torrent(ctx context.Context, hash string) (Torrent, error)
	// Files loads a torrent's files, asking peers for its metadata when
	// needed, and leaves it idle again.
	Files(ctx context.Context, hash string) (Torrent, error)
	// Add adds a torrent by magnet, http(s) .torrent link or info hash.
	Add(ctx context.Context, add Add) error
	// Upload adds a .torrent file; title names it when not empty.
	Upload(ctx context.Context, filename string, data []byte, title string) error
	// Remove deletes a torrent from the engine.
	Remove(ctx context.Context, hash string) error
	// CacheSize is the engine's read-ahead cache in bytes (0 when unknown),
	// which Torrent.BufferPercent measures against.
	CacheSize(ctx context.Context) (int64, error)
	// StreamRequest builds the request for a file's bytes on the engine,
	// with the engine's credentials; Range and the other player headers are
	// copied from player when given.
	StreamRequest(ctx context.Context, hash string, file int, player *http.Request) (*http.Request, error)
	// SaveResume records where a file of the given length (0 when unknown)
	// was left, for the engine's other players; engines that keep no
	// positions ignore it.
	SaveResume(ctx context.Context, hash string, file int, at, length time.Duration) error
	// Resume is where the engine says a file was left; 0 when it keeps none.
	Resume(ctx context.Context, hash string, file int) (time.Duration, error)
}

// Add is a torrent to add, with what Moviestracker knows about it.
type Add struct {
	Link   string
	Title  string
	Poster string
	// Category is "movie" or "tv" for a TMDB title, else empty.
	Category string
	// TMDB is the title it was added for, when known.
	TMDB TitleRef
}

// Info is the engine's health and capabilities.
type Info struct {
	// Name names the engine for people ("seedpipe").
	Name    string
	Version string
	// HLS is whether the engine converts files to HLS for browsers.
	HLS Capability
	// Detail is the engine's own report, for its own pages only.
	Detail any
}

// Online says the engine answered.
func (i Info) Online() bool { return i.Version != "" }

// Capability is something an engine may be able to do: Known is false until
// the engine said whether it can.
type Capability struct {
	Known, Available bool
}

// TitleRef is the TMDB title a torrent was added for: Kind "movie" or "tv"
// and its id; zero when none.
type TitleRef struct {
	Kind string
	ID   int
}

// Valid says the reference names a title.
func (r TitleRef) Valid() bool { return r.ID > 0 && (r.Kind == "movie" || r.Kind == "tv") }

// State is where a torrent is in the engine's life cycle.
type State int

const (
	// StateUnknown is a state the engine did not say.
	StateUnknown State = iota
	// StateAdded is a torrent just added.
	StateAdded
	// StateResolving is a torrent asking peers for its info.
	StateResolving
	// StatePreloading is a torrent filling its read-ahead before playing.
	StatePreloading
	// StateActive is a torrent connected and moving data.
	StateActive
	// StateClosed is a torrent the engine closed.
	StateClosed
	// StateIdle is a torrent kept by the engine but not connected.
	StateIdle
	// StateFailed is a magnet the engine gave up on: no peer sent its info,
	// so it holds no torrent, only that it failed.
	StateFailed
)

// Torrent is a torrent the engine holds, with its live stats.
type Torrent struct {
	Hash  string
	Title string // given by a user or a title's page
	// CleanName is a title the engine made from Name, or empty.
	CleanName string
	Name      string // the release's own name
	Poster    string
	// Category is "movie" or "tv" for a TMDB title, the engine's own
	// category otherwise, or empty.
	Category string
	TMDB     TitleRef
	Size     int64
	State    State
	// Loaded is how much of the torrent the engine has read.
	Loaded int64
	// Buffered is how much the engine holds read ahead of the player.
	Buffered int64
	// DownloadRate and UploadRate are bytes per second.
	DownloadRate float64
	UploadRate   float64
	Seeders      int
	ActivePeers  int
	TotalPeers   int
	// Downloaded and Uploaded are the torrent's data since the engine
	// connected it.
	Downloaded int64
	Uploaded   int64
	// Streams are its files being played, in one torrent's live stats only.
	Streams []Stream
	Files   []File
	// Added is when the torrent was added; zero when unknown.
	Added time.Time
}

// File is a file of a torrent. Number is Moviestracker's, 1-based.
type File struct {
	Number int
	Path   string
	Size   int64
}

// FormattedSize returns formatted human-readable file size.
func (f File) FormattedSize() string { return FormatBytes(f.Size) }

// DisplayName is what a torrent is called on screen: its title, else its
// clean name, else its own name, else its hash.
func (t Torrent) DisplayName() string {
	return cmp.Or(t.Title, t.CleanName, t.Name, t.Hash)
}

// FormattedSize returns a human-readable size for the torrent.
func (t Torrent) FormattedSize() string { return FormatBytes(t.Size) }

// FormattedDownloadSpeed returns formatted download rate (e.g. "0 B/s" or "4.25 MB/s").
func (t Torrent) FormattedDownloadSpeed() string { return formatRate(t.DownloadRate) }

// FormattedUploadSpeed returns formatted upload rate (e.g. "0 B/s" or "250 KB/s").
func (t Torrent) FormattedUploadSpeed() string { return formatRate(t.UploadRate) }

func formatRate(rate float64) string {
	if rate <= 0 {
		return "0 B/s"
	}
	return FormatBytes(int64(rate)) + "/s"
}

// FormattedPeers returns seeders / total peers (e.g. "0", "12 / 48").
func (t Torrent) FormattedPeers() string {
	if t.Seeders > 0 || t.TotalPeers > 0 {
		return fmt.Sprintf("%d / %d", t.Seeders, t.TotalPeers)
	}
	return "0"
}

// BufferPercent is how full the engine's read-ahead cache is, 0–100.
func (t Torrent) BufferPercent(cacheSize int64) int {
	if cacheSize <= 0 || t.Buffered <= 0 {
		return 0
	}
	return int(min(100, t.Buffered*100/cacheSize))
}

// GettingInfo reports whether the engine is still getting the torrent's
// info. An engine keeps a torrent only once it has it, so stopping one
// before then removes it.
func (t Torrent) GettingInfo() bool {
	return t.State == StateAdded || t.State == StateResolving
}

// Active says the torrent is running or moving data.
func (t Torrent) Active() bool {
	return t.State == StatePreloading || t.State == StateActive || t.DownloadRate > 0 || t.UploadRate > 0
}

// StatusLabel is the torrent's state for people, in English (pages
// translate it).
func (t Torrent) StatusLabel() string {
	switch t.State {
	case StateAdded:
		return "Added"
	case StateResolving:
		return "Getting Info"
	case StatePreloading:
		return "Preload"
	case StateActive:
		return "Working"
	case StateClosed:
		return "Closed"
	case StateIdle:
		return "Idle · saved"
	case StateFailed:
		return "Failed"
	default:
		return "Dropped"
	}
}

// StatusBadgeClass returns a DaisyUI badge class for the torrent status.
func (t Torrent) StatusBadgeClass() string {
	switch t.State {
	case StateActive:
		return "badge-success badge-soft text-success"
	case StateResolving, StatePreloading:
		return "badge-warning badge-soft text-warning"
	case StateIdle:
		return "badge-neutral badge-soft text-base-content/70"
	case StateFailed:
		return "badge-error badge-soft text-error"
	default:
		return "badge-ghost text-base-content/60"
	}
}

// MagnetLink generates a standard magnet URI with BTIH hash and display name.
func (t Torrent) MagnetLink() string {
	if t.Hash == "" {
		return ""
	}
	if dn := cmp.Or(t.Title, t.Name); dn != "" {
		return fmt.Sprintf("magnet:?xt=urn:btih:%s&dn=%s", t.Hash, url.QueryEscape(dn))
	}
	return fmt.Sprintf("magnet:?xt=urn:btih:%s", t.Hash)
}

// VideoFiles returns only the video files within the torrent.
func (t Torrent) VideoFiles() []File {
	var out []File
	for _, f := range t.Files {
		if IsVideoFile(f.Path) {
			out = append(out, f)
		}
	}
	return out
}

// File returns the torrent's file numbered n.
func (t Torrent) File(n int) (File, bool) {
	for _, f := range t.Files {
		if f.Number == n {
			return f, true
		}
	}
	return File{}, false
}

// Locate finds t's files by the number and path they were saved under, there
// or on another torrent server: TorrServer numbered a torrent's files in order
// of their paths, which start with the torrent's name; other engines number
// them in the torrent's own order, without that name. It gives the file's
// number and path in t, false when t has no such file.
//
// With a folder named like the torrent, a path can be TorrServer's of one
// file and the engine's of another. It is TorrServer's when its number is not
// the engine's, or when the torrent comes over for the first time (first).
func (t Torrent) Locate(first bool) func(number int, file string) (int, string, bool) {
	numbers := make(map[string]int, len(t.Files))
	for _, f := range t.Files {
		numbers[f.Path] = f.Number
	}
	return func(number int, file string) (int, string, bool) {
		own, isOwn := numbers[file]
		if path, ok := strings.CutPrefix(file, t.Name+"/"); ok {
			if n, ok := numbers[path]; ok && (!isOwn || own != number || first) {
				return n, path, true
			}
		}
		if isOwn {
			return own, file, true
		}
		// The engine may spell the name differently.
		for _, path, more := strings.Cut(file, "/"); more; _, path, more = strings.Cut(path, "/") {
			if n, ok := numbers[path]; ok {
				return n, path, true
			}
		}
		return 0, "", false
	}
}

// videoExtensions are the files seedpipe streams as video.
var videoExtensions = map[string]bool{
	".mp4": true, ".m4v": true, ".mkv": true, ".mk3d": true, ".webm": true, ".avi": true, ".divx": true, ".mov": true,
	".ts": true, ".m2ts": true, ".mts": true, ".m2t": true, ".tp": true, ".trp": true,
	".mpg": true, ".mpeg": true, ".m2v": true, ".vob": true, ".wmv": true, ".asf": true, ".flv": true,
	".ogv": true, ".3gp": true, ".3g2": true, ".rm": true, ".rmvb": true,
}

// IsVideoFile returns true if the filename has a known video extension.
func IsVideoFile(filename string) bool {
	return videoExtensions[strings.ToLower(filepath.Ext(filename))]
}

// IsMatroska reports whether the filename is a Matroska video's, the kind of
// file seedpipe converts to HLS: MKV, or MK3D, which is an MKV in 3D.
func IsMatroska(filename string) bool {
	switch strings.ToLower(filepath.Ext(filename)) {
	case ".mkv", ".mk3d":
		return true
	}
	return false
}

// FormatBytes formats byte sizes in human-readable units (B, KB, MB, GB, TB).
func FormatBytes(bytes int64) string {
	if bytes <= 0 {
		return "0 B"
	}
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}
	div, exp := int64(unit), 0
	for n := bytes / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	units := []string{"KB", "MB", "GB", "TB", "PB"}
	return fmt.Sprintf("%.2f %s", float64(bytes)/float64(div), units[exp])
}

// StreamFileName is the name a stream link ends with, which players show:
// the file's base name, or the hash for a nameless file.
func StreamFileName(hash string, f File) string {
	name := path.Base(f.Path)
	if name == "." || name == "/" || name == "" {
		name = hash
	}
	return name
}

// GenerateM3UPlaylist creates an M3U playlist for external players (VLC,
// IINA…) with one entry per video file (every file when there is only one).
// link returns the absolute URL of a file's entry.
func GenerateM3UPlaylist(title string, files []File, link func(File) string) string {
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	for _, f := range files {
		if !IsVideoFile(f.Path) && len(files) > 1 {
			continue
		}
		displayName := f.Path
		if displayName == "" {
			displayName = title
		}
		fmt.Fprintf(&b, "#EXTINF:-1,%s\n%s\n", displayName, link(f))
	}
	return b.String()
}
