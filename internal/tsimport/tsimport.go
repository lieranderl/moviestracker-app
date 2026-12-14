// Package tsimport brings the torrents of the TorrServer that Moviestracker
// ran into the seedpipe it runs now. It reads TorrServer's own database, so
// it needs no TorrServer program and no peers, and never changes that file:
// it stays as a backup. Each torrent is brought over once, so one deleted
// afterwards does not come back.
package tsimport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/store"
	"github.com/lieranderl/moviestracker-app/internal/torrents"
)

// Library is the engine the torrents go to.
type Library interface {
	// UploadFor adds a .torrent file with what is known of it; its error is
	// torrents.ErrRefused when the engine can never take the torrent.
	UploadFor(ctx context.Context, filename string, data []byte, about torrents.Add) error
	// Add adds a torrent by magnet.
	Add(ctx context.Context, add torrents.Add) error
	// Torrent returns a torrent with its files.
	Torrent(ctx context.Context, hash string) (torrents.Torrent, error)
}

// Renumber moves what accounts keep about a torrent's files (where they
// stopped, confirmed episodes) to the numbers and paths locate gives.
type Renumber func(hash string, locate store.Locate) error

// Importer brings torrents over when the engine is ready.
type Importer struct {
	db, record string
	pause      time.Duration
	tries      int
	spacing    time.Duration
	library    atomic.Pointer[Library]
	wake       chan struct{}
}

// Option changes how an Importer works.
type Option func(*Importer)

// WithRetries makes it try up to n times, pause apart, while TorrServer
// still has its database open or the engine does not answer.
func WithRetries(n int, pause time.Duration) Option {
	return func(i *Importer) { i.tries, i.pause = n, pause }
}

// WithSpacing puts d between the latest torrents, for the engine to keep them
// in order.
func WithSpacing(d time.Duration) Option {
	return func(i *Importer) { i.spacing = d }
}

// latest is how many torrents the home page shows as added last.
const latest = 10

// New returns the importer of the TorrServer database at db, which keeps the
// torrents it brought over in the file record.
func New(db, record string, opts ...Option) *Importer {
	i := &Importer{db: db, record: record, tries: 30, pause: 2 * time.Second, spacing: 1100 * time.Millisecond, wake: make(chan struct{}, 1)}
	for _, opt := range opts {
		opt(i)
	}
	return i
}

// Ready says library answers now and takes the torrents, from here on in
// place of an earlier one (a restarted engine). It does not wait for them.
func (i *Importer) Ready(library Library) {
	i.library.Store(&library)
	select {
	case i.wake <- struct{}{}:
	default:
	}
}

// Run brings torrents over each time the engine is ready, until ctx ends.
func (i *Importer) Run(ctx context.Context, renumber Renumber) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-i.wake:
		}
		i.bringOver(ctx, renumber)
	}
}

// bringOver tries until every torrent that can be brought over is, and what
// is kept about each one's files has its number.
func (i *Importer) bringOver(ctx context.Context, renumber Renumber) {
	total := 0
	checked := map[string]bool{}
	var err error
	for try := range i.tries {
		if try > 0 && !wait(ctx, i.pause) {
			return
		}
		var n int
		n, err = i.once(ctx, renumber, checked)
		total += n
		if err == nil || ctx.Err() != nil || errors.Is(err, errUnreadable) {
			break
		}
	}
	if total > 0 {
		slog.Info("torrents brought over from TorrServer", "torrents", total)
	}
	if err != nil && ctx.Err() == nil {
		slog.Warn("not all torrents could be brought over from TorrServer; trying again at the next start", "error", logValue(err.Error()))
	}
}

// logValue is text from TorrServer's database or seedpipe as logs show it:
// line breaks encoded, so it cannot start a log line of its own.
func logValue(v string) string {
	return strings.ReplaceAll(strings.ReplaceAll(v, "\r", "%0D"), "\n", "%0A")
}

// wait waits for d; false when ctx ended first.
func wait(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// errUnreadable is a TorrServer database or record that trying again does
// not help with.
var errUnreadable = errors.New("cannot read")

// failuresInARow is how many torrents may fail one after another before the
// engine is taken to be gone.
const failuresInARow = 3

// once brings over the torrents not brought over yet, oldest first so the
// newest stay on top, and returns how many. Those brought over before only
// have what is kept about their files renumbered again, once each (checked):
// the user may have watched them in TorrServer since. Its error is why some
// are left.
func (i *Importer) once(ctx context.Context, renumber Renumber, checked map[string]bool) (int, error) {
	if _, err := os.Stat(i.db); errors.Is(err, fs.ErrNotExist) {
		return 0, nil // there was no TorrServer here
	}
	done, err := readRecord(i.record)
	if err != nil {
		return 0, fmt.Errorf("%w the record of what was brought over: %w", errUnreadable, err)
	}
	hashes, err := listed(i.db)
	if err != nil {
		return 0, err
	}
	var left error
	count, row := 0, 0
	// failed notes why a torrent is left; true when the engine seems gone.
	failed := func(err error) bool {
		left = err
		row++
		return row == failuresInARow
	}
	for _, hash := range hashes {
		if !done[hash] || checked[hash] {
			continue
		}
		if _, err := i.renumber(ctx, hash, renumber, false); err != nil {
			if failed(err) {
				return count, left
			}
			continue
		}
		row, checked[hash] = 0, true
	}
	hashes = slices.DeleteFunc(hashes, func(hash string) bool { return done[hash] })
	for n, hash := range hashes {
		if n > 0 && n > len(hashes)-latest && !wait(ctx, i.spacing) {
			return count, ctx.Err()
		}
		finished, err := i.bring(ctx, hash, renumber)
		if err != nil && !errors.Is(err, torrents.ErrRefused) {
			if failed(err) {
				return count, left
			}
			continue
		}
		row = 0
		if err != nil {
			slog.Warn("a torrent could not be brought over from TorrServer", "torrent", logValue(hash), "error", logValue(err.Error()))
		} else if finished {
			count++
		}
		if finished || err != nil {
			done[hash], checked[hash] = true, true
			if err := writeRecord(i.record, done); err != nil {
				return count, err
			}
		}
	}
	return count, left
}

// bring brings one torrent over. It is false without an error for one whose
// files the engine still has to ask peers for; the next start looks again.
func (i *Importer) bring(ctx context.Context, hash string, renumber Renumber) (bool, error) {
	saved, err := load(i.db, hash)
	if err != nil {
		return false, err
	}
	library := *i.library.Load()
	if file, ok := saved.torrentFile(); ok {
		err = library.UploadFor(ctx, hash+".torrent", file, saved.about())
	} else {
		add := saved.about()
		add.Link = saved.magnet(hash)
		err = library.Add(ctx, add)
	}
	if err != nil {
		return false, err
	}
	return i.renumber(ctx, hash, renumber, true)
}

// renumber gives what is kept about a torrent's files the engine's numbers;
// false when the engine does not hold the torrent or know its files. first is
// for a torrent that was not brought over before.
func (i *Importer) renumber(ctx context.Context, hash string, renumber Renumber, first bool) (bool, error) {
	t, err := (*i.library.Load()).Torrent(ctx, hash)
	if errors.Is(err, torrents.ErrNotFound) || (err == nil && len(t.Files) == 0) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, renumber(hash, locate(t, first))
}

// locate finds t's files by path: TorrServer numbers a torrent's files in
// order of their paths, which start with the torrent's name; other engines
// number them in the torrent's own order, without that name.
//
// With a folder named like the torrent, a path can be TorrServer's of one
// file and the engine's of another. It is TorrServer's when its number is not
// the engine's, or when the torrent comes over for the first time (first).
func locate(t torrents.Torrent, first bool) store.Locate {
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

// record is the file that keeps which torrents were brought over.
type record struct {
	Torrents []string `json:"torrents"`
}

func readRecord(path string) (map[string]bool, error) {
	done := map[string]bool{}
	data, err := os.ReadFile(filepath.Clean(path))
	if errors.Is(err, fs.ErrNotExist) {
		return done, nil
	}
	if err != nil {
		return nil, err
	}
	var r record
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, err
	}
	for _, hash := range r.Torrents {
		done[hash] = true
	}
	return done, nil
}

func writeRecord(path string, done map[string]bool) error {
	data, err := json.Marshal(record{Torrents: slices.Sorted(maps.Keys(done))})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
