package tsimport

import (
	"cmp"
	"crypto/sha1" // #nosec G505 -- BitTorrent v1 names torrents by SHA-1
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.etcd.io/bbolt"
	bberrors "go.etcd.io/bbolt/errors"

	"github.com/lieranderl/moviestracker-app/internal/torrents"
)

// entry is a torrent as TorrServer keeps it: JSON in the bucket "Torrents",
// by info hash.
type entry struct {
	InfoHash  string     `json:"InfoHash"`
	InfoBytes []byte     `json:"InfoBytes"` // the torrent's info dictionary
	Trackers  [][]string `json:"Trackers"`
	Title     string     `json:"title"`
	Category  string     `json:"category"`
	Poster    string     `json:"poster"`
	Data      string     `json:"data"`
	Timestamp int64      `json:"timestamp"`
}

var bucket = []byte("Torrents")

// read runs view on TorrServer's database at path, which it opens read-only
// and only for that long. A damaged file is an error, not a crash: bbolt
// panics on one, or reads past its end.
func read(path string, view func(*bbolt.Bucket) error) (err error) {
	defer debug.SetPanicOnFault(debug.SetPanicOnFault(true))
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("%w TorrServer's torrents: %v", errUnreadable, p)
		}
	}()
	db, err := bbolt.Open(path, 0o600, &bbolt.Options{ReadOnly: true, Timeout: time.Second})
	if errors.Is(err, bberrors.ErrTimeout) {
		return errors.New("TorrServer still has its torrents open")
	}
	if err != nil {
		return fmt.Errorf("%w TorrServer's torrents: %w", errUnreadable, err)
	}
	defer func() { _ = db.Close() }()
	return db.View(func(tx *bbolt.Tx) error {
		if b := tx.Bucket(bucket); b != nil {
			return view(b)
		}
		return nil
	})
}

// listed is the hashes of the torrents in the database, oldest first. Those
// kept without their info come last: the engine waits for peers for each.
func listed(path string) ([]string, error) {
	type summary struct {
		bare  bool
		added int64
	}
	found := map[string]summary{}
	err := read(path, func(b *bbolt.Bucket) error {
		return b.ForEach(func(k, v []byte) error {
			var e entry
			if v != nil && len(k) == 40 && json.Unmarshal(v, &e) == nil {
				found[string(k)] = summary{bare: len(e.InfoBytes) == 0, added: e.Timestamp}
			}
			return nil
		})
	})
	return slices.SortedFunc(maps.Keys(found), func(a, b string) int {
		x, y := found[a], found[b]
		if x.bare != y.bare {
			if y.bare {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(x.added, y.added), strings.Compare(a, b))
	}), err
}

// load reads one torrent. They are read one at a time: each can be large,
// and TorrServer cannot start while the file is open.
func load(path, hash string) (e entry, err error) {
	err = read(path, func(b *bbolt.Bucket) error {
		if err := json.Unmarshal(b.Get([]byte(hash)), &e); err != nil {
			return fmt.Errorf("%w: what TorrServer kept of it is damaged: %w", torrents.ErrRefused, err)
		}
		return nil
	})
	return e, err
}

// torrentFile is the torrent as a .torrent file; false when TorrServer never
// got its info, or what it kept is not this torrent's.
func (e entry) torrentFile() ([]byte, bool) {
	sum := sha1.Sum(e.InfoBytes) // #nosec G401 -- BitTorrent v1 names torrents by SHA-1
	if len(e.InfoBytes) == 0 || !strings.EqualFold(hex.EncodeToString(sum[:]), e.InfoHash) {
		return nil, false
	}
	// Bencoded by hand: a dictionary with its keys in order.
	out := []byte("d")
	text := func(s string) { out = append(append(strconv.AppendInt(out, int64(len(s)), 10), ':'), s...) }
	if tiers := e.tiers(); len(tiers) > 0 {
		text("announce")
		text(tiers[0][0])
		text("announce-list")
		out = append(out, 'l')
		for _, tier := range tiers {
			out = append(out, 'l')
			for _, tracker := range tier {
				text(tracker)
			}
			out = append(out, 'e')
		}
		out = append(out, 'e')
	}
	text("info")
	return append(append(out, e.InfoBytes...), 'e'), true
}

// tiers is the torrent's trackers without empty ones.
func (e entry) tiers() [][]string {
	var out [][]string
	for _, tier := range e.Trackers {
		if tier = slices.DeleteFunc(slices.Clone(tier), func(t string) bool { return strings.TrimSpace(t) == "" }); len(tier) > 0 {
			out = append(out, tier)
		}
	}
	return out
}

// magnet is the torrent's magnet link.
func (e entry) magnet(hash string) string {
	link := "magnet:?xt=urn:btih:" + hash
	for _, tier := range e.tiers() {
		for _, tracker := range tier {
			link += "&tr=" + url.QueryEscape(tracker)
		}
	}
	return link
}

// about is what TorrServer knew of the torrent. Moviestracker kept the TMDB
// title in its data field.
func (e entry) about() torrents.Add {
	add := torrents.Add{Title: e.Title, Category: e.Category}
	if strings.HasPrefix(e.Poster, "https://") || strings.HasPrefix(e.Poster, "http://") {
		add.Poster = e.Poster
	}
	var data struct {
		TMDB struct {
			ID   int    `json:"id"`
			Type string `json:"type"`
		} `json:"tmdb"`
	}
	if json.Unmarshal([]byte(e.Data), &data) == nil {
		if ref := (torrents.TitleRef{Kind: data.TMDB.Type, ID: data.TMDB.ID}); ref.Valid() {
			add.TMDB = ref
		}
	}
	return add
}
