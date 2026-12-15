package tsimport_test

import (
	"bytes"
	"context"
	"crypto/sha1" // #nosec G505 -- BitTorrent v1 names torrents by SHA-1
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.etcd.io/bbolt"

	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
	"github.com/lieranderl/moviestracker-app/internal/store"
	"github.com/lieranderl/moviestracker-app/internal/tsimport"
)

// kept is a torrent in TorrServer's database, in the JSON that TorrServer
// MatriX.148 wrote there.
type kept struct {
	InfoBytes   []byte
	InfoHash    string
	DisplayName string
	Trackers    [][]string
	ChunkSize   int
	Storage     any
	Title       string `json:"title,omitempty"`
	Category    string `json:"category,omitempty"`
	Poster      string `json:"poster,omitempty"`
	Data        string `json:"data,omitempty"`
	Timestamp   int64  `json:"timestamp,omitempty"`
	Size        int64  `json:"size,omitempty"`
}

func torrent(name string, added int64) kept {
	info := fmt.Appendf(nil, "d6:lengthi5e4:name%d:%s12:piece lengthi65536e6:pieces20:aaaaaaaaaaaaaaaaaaaae", len(name), name)
	sum := sha1.Sum(info) // #nosec G401 -- BitTorrent v1 names torrents by SHA-1
	return kept{
		InfoBytes: info, InfoHash: hex.EncodeToString(sum[:]), DisplayName: name, Title: name, Timestamp: added,
		Trackers: [][]string{{"http://tracker.example/announce"}, {"", "udp://other.example:80"}, {}},
	}
}

// torrServer writes TorrServer's database with list into a data folder.
func torrServer(t *testing.T, list ...kept) (dir string) {
	t.Helper()
	dir = t.TempDir()
	add(t, dir, list...)
	return dir
}

func dbPath(dir string) string { return filepath.Join(dir, "config.db") }

func add(t *testing.T, dir string, list ...kept) {
	t.Helper()
	db, err := bbolt.Open(dbPath(dir), 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.Update(func(tx *bbolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists([]byte("Torrents"))
		for _, k := range list {
			raw, _ := json.Marshal(k)
			if err == nil {
				err = b.Put([]byte(k.InfoHash), raw)
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// fakeSeedpipe answers as seedpipe does and keeps what it was given.
type fakeSeedpipe struct {
	*httptest.Server
	mu      sync.Mutex
	added   []map[string]string // each add's fields, in order
	reply   func(fields map[string]string) (status int, problem string)
	files   string // each torrent's files
	missing string // a torrent it does not hold
	name    string // each torrent's name
}

func newSeedpipe(t *testing.T) *fakeSeedpipe {
	f := &fakeSeedpipe{
		reply: func(map[string]string) (int, string) { return http.StatusCreated, "" },
		files: `[{"index":0,"path":["film.mkv"],"bytes":5}]`,
	}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/torrents":
			fields := map[string]string{}
			if file, _, err := r.FormFile("torrent"); err == nil {
				data, _ := io.ReadAll(file)
				fields["torrent"] = string(data)
				for k, v := range r.MultipartForm.Value {
					fields[k] = v[0]
				}
			} else {
				_ = json.NewDecoder(r.Body).Decode(&fields)
			}
			f.mu.Lock()
			status, problem := f.reply(fields)
			f.added = append(f.added, fields)
			f.mu.Unlock()
			w.WriteHeader(status)
			if problem != "" {
				_, _ = io.WriteString(w, `{"type":"urn:seedpipe:problem:`+problem+`"}`)
			}
		case strings.HasSuffix(r.URL.Path, "/files"):
			_, _ = io.WriteString(w, f.files)
		case strings.HasSuffix(r.URL.Path, "/status"):
			_, _ = io.WriteString(w, `{}`)
		case f.missing != "" && strings.HasSuffix(r.URL.Path, f.missing):
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"type":"urn:seedpipe:problem:torrent-not-found"}`)
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"info_hash": filepath.Base(r.URL.Path), "name": f.name, "file_count": strings.Count(f.files, `"index"`)})
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeSeedpipe) titles() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []string{}
	for _, a := range f.added {
		out = append(out, a["title"])
	}
	return out
}

const spacing = 10 * time.Millisecond

// importInto runs a start of the app: the import with f ready, until until
// is true and it has gone quiet.
func importInto(t *testing.T, dir string, f *fakeSeedpipe, renumber tsimport.Renumber, until func(log string) bool) string {
	t.Helper()
	log := &safeBuffer{}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(log, nil)))
	defer slog.SetDefault(old)
	if renumber == nil {
		renumber = func(string, store.Locate) error { return nil }
	}
	i := tsimport.New(dbPath(dir), filepath.Join(dir, "imported.json"), tsimport.WithRetries(5, 20*time.Millisecond), tsimport.WithSpacing(spacing))
	ctx, stop := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() { defer close(ended); i.Run(ctx, renumber) }()
	i.Ready(seedpipe.NewEngine(f.URL, ""))
	deadline := time.Now().Add(10 * time.Second)
	for !until(log.String()) {
		if time.Now().After(deadline) {
			t.Errorf("still waiting; the log says %s", log.String())
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	stop()
	<-ended
	return log.String()
}

type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func broughtOver(n int) func(string) bool {
	return func(log string) bool { return strings.Contains(log, fmt.Sprintf("torrents=%d", n)) }
}

// quiet waits long enough for an import that should add nothing.
func quiet() func(string) bool {
	end := time.Now().Add(300 * time.Millisecond)
	return func(string) bool { return time.Now().After(end) }
}

func TestTorrentsKeptByTorrServerComeOverOldestFirstWithTheirDetails(t *testing.T) {
	film := torrent("Film", 200)
	film.Poster, film.Category = "https://image.tmdb.org/t/p/w300/x.jpg", "movie"
	film.Data = `{"tmdb":{"id":438631,"type":"movie"}}`
	older := torrent("Older", 100)
	older.Poster = "/no-address.jpg"
	dir := torrServer(t, film, older)
	before, err := os.ReadFile(dbPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	f := newSeedpipe(t)
	importInto(t, dir, f, nil, broughtOver(2))

	head := "d8:announce31:http://tracker.example/announce13:announce-listll31:http://tracker.example/announceel22:udp://other.example:80ee4:info"
	want := []map[string]string{
		{"torrent": head + string(older.InfoBytes) + "e", "title": "Older"},
		{
			"torrent": head + string(film.InfoBytes) + "e", "title": "Film", "category": "movie",
			"poster_url": "https://image.tmdb.org/t/p/w300/x.jpg", "description_url": "https://www.themoviedb.org/movie/438631",
		},
	}
	if !reflect.DeepEqual(f.added, want) {
		t.Errorf("seedpipe got\n%v\nwant\n%v", f.added, want)
	}
	if after, err := os.ReadFile(dbPath(dir)); err != nil || !bytes.Equal(before, after) {
		t.Errorf("TorrServer's database changed (%v): it is the backup", err)
	}
}

func TestATorrentComesOverOnlyOnce(t *testing.T) {
	dir := torrServer(t, torrent("Film", 100))
	importInto(t, dir, newSeedpipe(t), nil, broughtOver(1))

	// The film was deleted in seedpipe since; another was added in TorrServer.
	f := newSeedpipe(t)
	importInto(t, dir, f, nil, quiet())
	if got := f.titles(); len(got) != 0 {
		t.Errorf("the next start added %v again", got)
	}
	add(t, dir, torrent("New", 200))
	importInto(t, dir, f, nil, broughtOver(1))
	if got := f.titles(); !slices.Equal(got, []string{"New"}) {
		t.Errorf("a later start added %v, want only the new one", got)
	}
}

func TestWithoutATorrServerNothingHappens(t *testing.T) {
	dir := t.TempDir()
	if log := importInto(t, dir, newSeedpipe(t), nil, quiet()); log != "" {
		t.Errorf("it says %s", log)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("it made %v", left)
	}
}

func TestTheImportWaitsForTorrServerToStop(t *testing.T) {
	dir := torrServer(t, torrent("Film", 100))
	running, err := bbolt.Open(dbPath(dir), 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(1200*time.Millisecond, func() { _ = running.Close() })
	f := newSeedpipe(t)
	if log := importInto(t, dir, f, nil, broughtOver(1)); strings.Contains(log, "WARN") {
		t.Errorf("it complains while TorrServer stops: %s", log)
	}
}

func TestABusySeedpipeIsAskedAgainAndOneTorrentDoesNotStopTheRest(t *testing.T) {
	dir := torrServer(t, torrent("Busy", 100), torrent("Damaged", 200), torrent("Film", 300))
	f := newSeedpipe(t)
	asked := 0
	f.reply = func(fields map[string]string) (int, string) {
		switch fields["title"] {
		case "Busy":
			if asked++; asked == 1 {
				return http.StatusServiceUnavailable, "torrent-unavailable"
			}
		case "Damaged":
			return http.StatusBadRequest, "invalid-torrent"
		}
		return http.StatusCreated, ""
	}
	log := importInto(t, dir, f, nil, broughtOver(2))
	if got := f.titles(); !slices.Equal(got, []string{"Busy", "Damaged", "Film", "Busy"}) {
		t.Errorf("seedpipe was asked for %v", got)
	}
	if n := strings.Count(log, "WARN"); n != 1 || !strings.Contains(log, torrent("Damaged", 0).InfoHash) {
		t.Errorf("want one warning, about the damaged torrent: %s", log)
	}
}

func TestAnUnreachableSeedpipeIsTriedAgainAtTheNextStart(t *testing.T) {
	dir := torrServer(t, torrent("Film", 100))
	gone := newSeedpipe(t)
	gone.Close()
	importInto(t, dir, gone, nil, func(log string) bool { return strings.Contains(log, "trying again at the next start") })
	importInto(t, dir, newSeedpipe(t), nil, broughtOver(1))
}

func TestATorrentWithoutItsInfoComesOverAsAMagnet(t *testing.T) {
	film := torrent("Film", 100)
	film.InfoBytes = nil
	dir := torrServer(t, film)
	f := newSeedpipe(t)
	importInto(t, dir, f, nil, broughtOver(1))
	want := "magnet:?xt=urn:btih:" + film.InfoHash + "&tr=http%3A%2F%2Ftracker.example%2Fannounce&tr=udp%3A%2F%2Fother.example%3A80"
	if got := f.added[0]["link"]; got != want {
		t.Errorf("link %q, want %q", got, want)
	}
}

func TestADamagedDatabaseIsReportedNotFatal(t *testing.T) {
	dir := torrServer(t, torrent("Film", 100), torrent("Other", 200))
	whole, err := os.ReadFile(dbPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	garbled := bytes.Clone(whole)
	for i := 2 * os.Getpagesize(); i < len(garbled); i++ {
		garbled[i] = 0xff
	}
	for name, data := range map[string][]byte{"cut short": whole[:2*os.Getpagesize()+100], "garbled": garbled, "empty": nil, "not a database": []byte("hello")} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(dbPath(dir), data, 0o600); err != nil {
				t.Fatal(err)
			}
			f := newSeedpipe(t)
			importInto(t, dir, f, nil, func(log string) bool { return strings.Contains(log, "WARN") })
			if got := f.titles(); len(got) != 0 {
				t.Errorf("added %v", got)
			}
		})
	}
}

// As TorrServer and seedpipe listed the same torrent, side by side.
func TestSavedPositionsFollowTheirFiles(t *testing.T) {
	show := torrent("My Show", 100)
	dir := torrServer(t, show)
	f := newSeedpipe(t)
	f.name = "My Show"
	f.files = `[{"index":0,"path":["Season 1","Show.E10.mkv"]},{"index":1,"path":["Season 1","Show.E2.mkv"]},{"index":2,"path":["Extras","a.txt"]},{"index":3,"path":["Season 1","Show.E1.mkv"]}]`
	got := map[string]string{}
	importInto(t, dir, f, func(hash string, locate store.Locate) error {
		for _, file := range []string{"My Show/Extras/a.txt", "My Show/Season 1/Show.E1.mkv", "My Show/Season 1/Show.E2.mkv", "My Show/Season 1/Show.E10.mkv", "Season 1/Show.E2.mkv", "My Show/gone.mkv"} {
			n, path, ok := locate(9, file)
			got[file] = fmt.Sprint(n, " ", path, " ", ok)
		}
		if hash != show.InfoHash {
			t.Errorf("hash %s", hash)
		}
		return nil
	}, broughtOver(1))
	want := map[string]string{
		"My Show/Extras/a.txt":          "3 Extras/a.txt true",
		"My Show/Season 1/Show.E1.mkv":  "4 Season 1/Show.E1.mkv true",
		"My Show/Season 1/Show.E2.mkv":  "2 Season 1/Show.E2.mkv true",
		"My Show/Season 1/Show.E10.mkv": "1 Season 1/Show.E10.mkv true",
		"Season 1/Show.E2.mkv":          "2 Season 1/Show.E2.mkv true",
		"My Show/gone.mkv":              "0  false",
	}
	if !maps.Equal(got, want) {
		t.Errorf("files are at %v, want %v", got, want)
	}
}

func TestPositionsSavedBackInTorrServerFollowTheirFilesTheNextTime(t *testing.T) {
	gone, film := torrent("Gone", 100), torrent("Film", 200)
	dir := torrServer(t, gone, film)
	importInto(t, dir, newSeedpipe(t), nil, broughtOver(2))

	// The user went back to TorrServer, watched, and chose seedpipe again,
	// where one of the two has been deleted.
	f := newSeedpipe(t)
	f.missing = gone.InfoHash
	var mu sync.Mutex
	var moved []string
	log := importInto(t, dir, f, func(hash string, locate store.Locate) error {
		mu.Lock()
		defer mu.Unlock()
		if n, _, ok := locate(1, "Film/film.mkv"); n == 1 && ok {
			moved = append(moved, hash)
		}
		return nil
	}, quiet())
	if !slices.Equal(moved, []string{film.InfoHash}) {
		t.Errorf("renumbered %v, want the film's once", moved)
	}
	if got := f.titles(); len(got) != 0 || log != "" {
		t.Errorf("added %v again; the log says %s", got, log)
	}
}

func TestPositionsAreFoundWhenATorrentsNameHoldsASlash(t *testing.T) {
	dir := torrServer(t, torrent("AC/DC - Live", 100))
	f := newSeedpipe(t)
	f.name = "AC/DC - Live"
	f.files = `[{"index":0,"path":["CD1","02.mkv"]},{"index":1,"path":["CD1","01.mkv"]}]`
	importInto(t, dir, f, func(_ string, locate store.Locate) error {
		if n, path, ok := locate(1, "AC/DC - Live/CD1/01.mkv"); n != 2 || path != "CD1/01.mkv" || !ok {
			t.Errorf("the file is at %d %s %v", n, path, ok)
		}
		return nil
	}, broughtOver(1))
}

func TestTorrentsThatNeedPeersComeLast(t *testing.T) {
	bare := torrent("Old magnet", 100)
	bare.InfoBytes = nil
	dir := torrServer(t, bare, torrent("B", 200), torrent("C", 300))
	f := newSeedpipe(t)
	importInto(t, dir, f, nil, broughtOver(3))
	if got := f.titles(); !slices.Equal(got, []string{"B", "C", "Old magnet"}) {
		t.Errorf("added in the order %v", got)
	}
}

// seedpipe keeps when a torrent was added in whole seconds, and the home page
// shows the latest ten.
func TestTheLatestTorrentsStayInOrder(t *testing.T) {
	var list []kept
	for i := range 14 {
		list = append(list, torrent(fmt.Sprintf("Film %02d", i), int64(i+1)))
	}
	dir := torrServer(t, list...)
	f := newSeedpipe(t)
	var at []time.Time
	f.reply = func(map[string]string) (int, string) { at = append(at, time.Now()); return http.StatusCreated, "" }
	importInto(t, dir, f, nil, broughtOver(14))
	for i := 5; i < len(at); i++ {
		if gap := at[i].Sub(at[i-1]); gap < spacing {
			t.Errorf("torrent %d was added %v after the one before, want at least %v", i+1, gap, spacing)
		}
	}
}

func TestWhatSeedpipeAnswersStaysOnOneLogLine(t *testing.T) {
	dir := torrServer(t, torrent("Film", 100))
	f := newSeedpipe(t)
	f.reply = func(map[string]string) (int, string) {
		return http.StatusInternalServerError, `busy","detail":"broken\r\nlevel=ERROR msg=forged`
	}
	log := importInto(t, dir, f, nil, func(log string) bool { return strings.Contains(log, "not all torrents") })
	if !strings.Contains(log, "broken%0D%0Alevel=ERROR") {
		t.Errorf("the line break is not encoded; the log says %s", log)
	}
}

// A folder named like its torrent, with the same file in both: TorrServer's
// path of one file is seedpipe's path of the other.
func TestTwoFilesAreNotTakenForOneWhenAFolderIsNamedLikeTheTorrent(t *testing.T) {
	type at struct {
		number int
		file   string
	}
	for name, test := range map[string]struct {
		files       string
		first, next map[at]string // when it comes over, and at a later start
	}{
		"numbered differently": {
			files: `[{"index":0,"path":["Show","e.mkv"]},{"index":1,"path":["e.mkv"]},{"index":2,"path":["a.txt"]}]`,
			first: map[at]string{{1, "Show/Show/e.mkv"}: "1 Show/e.mkv true", {3, "Show/e.mkv"}: "2 e.mkv true"},
			next:  map[at]string{{1, "Show/e.mkv"}: "1 Show/e.mkv true", {2, "e.mkv"}: "2 e.mkv true", {3, "Show/e.mkv"}: "2 e.mkv true"},
		},
		"numbered alike": {
			files: `[{"index":0,"path":["e.mkv"]},{"index":1,"path":["Show","e.mkv"]}]`,
			first: map[at]string{{1, "Show/Show/e.mkv"}: "2 Show/e.mkv true", {2, "Show/e.mkv"}: "1 e.mkv true"},
			next:  map[at]string{{2, "Show/e.mkv"}: "2 Show/e.mkv true", {1, "e.mkv"}: "1 e.mkv true"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := torrServer(t, torrent("Show", 100))
			for _, want := range []map[at]string{test.first, test.next} {
				f := newSeedpipe(t)
				f.name, f.files = "Show", test.files
				var asked atomic.Bool
				importInto(t, dir, f, func(_ string, locate store.Locate) error {
					defer asked.Store(true)
					for r, place := range want {
						n, path, ok := locate(r.number, r.file)
						if got := fmt.Sprint(n, " ", path, " ", ok); got != place {
							t.Errorf("%d %s is at %s, want %s", r.number, r.file, got, place)
						}
					}
					return nil
				}, func(string) bool { return asked.Load() && recorded(dir) })
			}
		})
	}
}

// recorded says the import noted what came over.
func recorded(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "imported.json"))
	return err == nil
}

// Enough torrents for a tree of pages, some larger than a page.
func TestEveryTorrentOfALargeDatabaseComesOver(t *testing.T) {
	var list []kept
	for i := range 300 {
		k := torrent(fmt.Sprintf("Film %03d", i), int64(i+1))
		if i%50 == 0 {
			k.Data = strings.Repeat("x", 3*os.Getpagesize())
		}
		list = append(list, k)
	}
	f := newSeedpipe(t)
	importInto(t, torrServer(t, list...), f, nil, broughtOver(300))
	got := f.titles()
	if len(got) != 300 {
		t.Fatalf("%d torrents came over", len(got))
	}
	for i, title := range got {
		if title != list[i].Title {
			t.Fatalf("torrent %d is %q, want %q", i, title, list[i].Title)
		}
	}
}

// Every place a page says where something is, pointing nowhere in turn.
func TestADatabaseDamagedAnywhereIsNotFatal(t *testing.T) {
	var list []kept
	for i := range 6 { // two to a page
		k := torrent(fmt.Sprintf("Film %d", i), int64(i+1))
		k.Data = strings.Repeat("x", os.Getpagesize()/3)
		list = append(list, k)
	}
	dir := torrServer(t, list...)
	whole, err := os.ReadFile(dbPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	size := os.Getpagesize()
	for page := 2 * size; page < len(whole); page += size {
		for _, at := range []int{0, 8, 12, 20, 24, 28} {
			for _, word := range []string{"\xff\xff\xff\xff", "\xff\xff\x00\x00", "\x02\x00\x00\x00"} {
				data := bytes.Clone(whole)
				copy(data[page+at:], word)
				if err := os.WriteFile(dbPath(dir), data, 0o600); err != nil { // #nosec G703 -- a file in the test's own folder
					t.Fatal(err)
				}
				_ = os.Remove(filepath.Join(dir, "imported.json"))
				// It ends with a warning or with what could still be read;
				// what matters is that it ends.
				end := time.Now().Add(80 * time.Millisecond)
				importInto(t, dir, newSeedpipe(t), nil, func(log string) bool {
					return strings.Contains(log, "TorrServer") || time.Now().After(end)
				})
			}
		}
	}
}
