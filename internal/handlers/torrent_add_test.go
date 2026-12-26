package handlers_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/config"
	"github.com/lieranderl/moviestracker-app/internal/handlers"
)

// torrentFile is the start of a real .torrent: a bencoded dictionary.
const torrentFile = "d8:announce35:udp://tracker.example:1337/announce4:infod6:lengthi1e4:name1:a12:piece lengthi16384e6:pieces20:aaaaaaaaaaaaaaaaaaaaee"

// addForm posts the Add Torrents form as the browser sends it.
func addForm(t *testing.T, l *local, cookie *http.Cookie, links, title string, files map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("addLinks", links)
	_ = mw.WriteField("addTitle", title)
	for name, content := range files {
		fw, _ := mw.CreateFormFile("addFiles", name)
		_, _ = io.WriteString(fw, content)
	}
	_ = mw.Close()
	req := httptest.NewRequest(http.MethodPost, "/api/torrents/import", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Datastar-Request", "true")
	return l.do(t, req, cookie)
}

func TestTorrentsCanBeAddedFromLinksAndTorrentFilesAtOnce(t *testing.T) {
	engine := handlers.NewSeedpipeDouble(t)
	l := newLocal(t, withAdmin(t), withSeedpipeAt(t, engine.URL))
	links := strings.Join([]string{
		"magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&dn=One",
		"https://tracker.example/download/two.torrent",
		"  http://tracker.example/three.torrent  ",
		"0123456789ABCDEF0123456789ABCDEF01234567",
	}, "\n")
	rr := addForm(t, l, l.admin(t), links, "", map[string]string{"four.torrent": torrentFile, "five.torrent": torrentFile})

	var added []string
	for _, add := range engine.Adds() {
		added = append(added, add["link"])
	}
	// They go to seedpipe a few at a time, in no fixed order.
	if len(added) != 4 || !slices.Contains(added, "http://tracker.example/three.torrent") {
		t.Errorf("links added = %q, want the 4 links, trimmed", added)
	}
	if uploads := engine.Uploads(); len(uploads) != 2 {
		t.Errorf("uploads = %v, want both .torrent files", uploads)
	}
	if !strings.Contains(rr.Body.String(), "Added to seedpipe: 6 torrents.") {
		t.Errorf("response does not report 6 added:\n%s", rr.Body)
	}
}

func TestATitleNamesTheTorrentWhenOnlyOneIsAdded(t *testing.T) {
	engine := handlers.NewSeedpipeDouble(t)
	l := newLocal(t, withAdmin(t), withSeedpipeAt(t, engine.URL))
	addForm(t, l, l.admin(t), "", "Inception (2010)", map[string]string{"inception.torrent": torrentFile})
	if uploads := engine.Uploads(); len(uploads) != 1 || uploads[0].Filename != "inception.torrent" || uploads[0].Fields["title"] != "Inception (2010)" {
		t.Errorf("uploads = %+v, want inception.torrent with the custom title", uploads)
	}
	addForm(t, l, l.admin(t), "magnet:?xt=urn:btih:aa\nmagnet:?xt=urn:btih:bb", "Ignored", nil)
	adds := engine.Adds()
	if len(adds) != 2 {
		t.Fatalf("adds = %v, want the two magnets", adds)
	}
	for _, add := range adds {
		if add["title"] != "" {
			t.Errorf("with two torrents the title was used: %v", adds)
		}
	}
}

func TestLinksAndFilesTheEngineMustNotOpenAreRefused(t *testing.T) {
	engine := handlers.NewSeedpipeDouble(t)
	l := newLocal(t, func(st *config.Store) {
		addAccount(t, st, "admin", config.RoleAdmin)
		addAccount(t, st, "anna", config.RoleViewer)
	}, withSeedpipeAt(t, engine.URL))
	links := "file:///etc/passwd\nftp://example.com/x.torrent\njavascript:alert(1)\nnot a link"
	rr := addForm(t, l, l.signIn(t, l.accounts.Lookup("anna")), links, "", map[string]string{"notes.txt": "hello, not a torrent"})

	if adds, uploads := engine.Adds(), engine.Uploads(); len(adds) != 0 || len(uploads) != 0 {
		t.Fatalf("forwarded to the engine: links %v, uploads %v", adds, uploads)
	}
	body := rr.Body.String()
	for _, want := range []string{"file:///etc/passwd", "notes.txt", "Nothing was added"} {
		if !strings.Contains(body, want) {
			t.Errorf("response does not mention %q:\n%s", want, body)
		}
	}
}

// seedpipe takes a hash on its own in hex only, and a base32 one in a magnet
// in upper case only; it knows no torrs:// links.
func TestOnlyLinksSeedpipeTakesAreOfferedAndSent(t *testing.T) {
	engine := handlers.NewSeedpipeDouble(t)
	l := newLocal(t, withAdmin(t), withSeedpipeAt(t, engine.URL))
	body := addForm(t, l, l.admin(t), "torrs://CBTorrentPayload\n3i42h3s6nnfq2msvx7xzkyayscx5qbyj\nmagnet:?xt=urn:btih:4i42h3s6nnfq2msvx7xzkyayscx5qbyj&dn=My+film", "", nil).Body.String()

	sent := map[string]bool{}
	for _, add := range engine.Adds() {
		sent[add["link"]] = true
	}
	if len(sent) != 2 || !sent["magnet:?xt=urn:btih:3I42H3S6NNFQ2MSVX7XZKYAYSCX5QBYJ"] || !sent["magnet:?xt=urn:btih:4I42H3S6NNFQ2MSVX7XZKYAYSCX5QBYJ&dn=My+film"] {
		t.Errorf("seedpipe was sent %v, want both base32 hashes in upper case in a magnet and no torrs:// link", sent)
	}
	if want := "Not torrent links or .torrent files: torrs://CBTorrentPayload. Use magnet or http(s) links, info-hashes or .torrent files."; !strings.Contains(body, want) {
		t.Errorf("the answer lacks %q:\n%s", want, body)
	}
	if page := l.do(t, httptest.NewRequest(http.MethodGet, "/torrents", nil), l.admin(t)).Body.String(); strings.Contains(page, "torrs:") {
		t.Error("the form still offers torrs:// links")
	}
}

// slowSeedpipe is the network to a seedpipe whose magnets no peer has sent
// the info of yet. Like seedpipe it takes a magnet at once and holds the
// answer for wait_seconds (20 when not given), then says it keeps looking.
// It fetches two .torrent links at a time and gives up on each 20 seconds after
// it was asked, its turn included: a site named dead never answers.
type slowSeedpipe struct {
	silent bool // it answers nothing at all, as a computer that sleeps

	mu      sync.Mutex
	taken   []string
	lost    map[string]bool // magnets it no longer knows
	fetches chan struct{}
}

func (s *slowSeedpipe) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	if s.silent {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	rec := httptest.NewRecorder()
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case r.URL.Path == "/api/v1/status":
		_, _ = rec.WriteString(`{"version":"1.6.0"}`)
	case r.URL.Path == "/api/v1/adds":
		jobs := []map[string]string{}
		for _, hash := range s.taken {
			if s.lost[hash] {
				continue
			}
			jobs = append(jobs, map[string]string{"info_hash": hash, "state": "resolving"})
		}
		_ = json.NewEncoder(rec).Encode(jobs)
	case r.Method == http.MethodPost:
		var add struct{ Link string }
		_ = json.NewDecoder(r.Body).Decode(&add)
		wait := 20 * time.Second
		hash, magnet := strings.CutPrefix(add.Link, "magnet:?xt=urn:btih:")
		if magnet {
			if seconds, err := strconv.Atoi(r.URL.Query().Get("wait_seconds")); err == nil {
				wait = time.Duration(seconds) * time.Second
			}
			s.taken = append(s.taken, hash)
		}
		if s.fetches == nil {
			s.fetches = make(chan struct{}, 2)
		}
		s.mu.Unlock()
		over := time.After(wait)
		fetched := false
		if !magnet {
			select {
			case s.fetches <- struct{}{}:
				if !strings.Contains(add.Link, "//dead") {
					time.Sleep(time.Second)
					fetched = true
				}
				defer func() { <-s.fetches }()
			case <-over:
				over = time.After(0)
			}
		}
		var err error
		if !fetched {
			select {
			case <-r.Context().Done():
				err = r.Context().Err()
			case <-over:
			}
		}
		s.mu.Lock()
		if err != nil {
			return nil, err
		}
		if fetched {
			_, _ = rec.WriteString(`{}`)
			break
		}
		if !magnet {
			rec.WriteHeader(http.StatusBadGateway)
			break
		}
		rec.Header().Set("Location", "/api/v1/adds/"+hash)
		rec.WriteHeader(http.StatusServiceUnavailable)
	default:
		_, _ = rec.WriteString(`[]`)
	}
	return rec.Result(), nil
}

// onSlowSeedpipe runs test on a clock of its own, against a server whose
// seedpipe is a slowSeedpipe.
func onSlowSeedpipe(t *testing.T, test func(t *testing.T, l *local, engine *slowSeedpipe)) {
	t.Helper()
	engine, network := &slowSeedpipe{}, http.DefaultTransport
	http.DefaultTransport = engine
	t.Cleanup(func() { http.DefaultTransport = network })
	synctest.Test(t, func(t *testing.T) {
		test(t, newLocal(t, withAdmin(t), withSeedpipeAt(t, "http://seedpipe.test")), engine)
	})
}

func TestAReleaseWhosePeersAreSlowIsAddedWithinSeconds(t *testing.T) {
	onSlowSeedpipe(t, func(t *testing.T, l *local, _ *slowSeedpipe) {
		start := time.Now()
		body := l.action(t, "/api/torrents/add?type=movie&id=27205", `{"torrMagnet":"magnet:?xt=urn:btih:`+duneHash+`"}`, l.admin(t)).Body.String()
		if !strings.Contains(body, "Added to seedpipe") || !strings.Contains(body, `id="torr-activity"`) || strings.Contains(body, "did not accept") {
			t.Errorf("a release seedpipe is still looking for is not shown as added:\n%s", body)
		}
		if took := time.Since(start); took > 5*time.Second {
			t.Errorf("the answer took %v", took)
		}
	})
}

func TestASlowTorrentDoesNotTakeTheTimeOfTheOthersInTheForm(t *testing.T) {
	onSlowSeedpipe(t, func(t *testing.T, l *local, engine *slowSeedpipe) {
		links := []string{"https://dead.example/show.torrent"}
		for i := range 15 {
			links = append(links, fmt.Sprintf("magnet:?xt=urn:btih:%040d", i))
		}
		body := addForm(t, l, l.admin(t), strings.Join(links, "\n"), "", nil).Body.String()
		if len(engine.taken) != 15 {
			t.Errorf("seedpipe was given %d of 15 magnets", len(engine.taken))
		}
		if want := "Added to seedpipe: 15 torrents. seedpipe could not add: https://dead.example/show.torrent."; !strings.Contains(body, want) {
			t.Errorf("the answer lacks %q:\n%s", want, body)
		}
		if strings.Contains(body, "Offline") || strings.Contains(body, "No torrents added yet") || !strings.Contains(body, fmt.Sprintf("torr-card-%040d", 14)) {
			t.Errorf("the page does not show seedpipe with its new torrents:\n%s", body)
		}
	})
}

// Behind a reverse proxy an answer that takes minutes never arrives.
func TestALongListOfSlowMagnetsIsAnsweredWithinAMinute(t *testing.T) {
	onSlowSeedpipe(t, func(t *testing.T, l *local, engine *slowSeedpipe) {
		var links []string
		for i := range 40 {
			links = append(links, fmt.Sprintf("magnet:?xt=urn:btih:%040d", i))
		}
		start := time.Now()
		body := addForm(t, l, l.admin(t), strings.Join(links, "\n"), "", nil).Body.String()
		if took := time.Since(start); took > 30*time.Second {
			t.Errorf("the answer took %v", took)
		}
		if len(engine.taken) != 40 || !strings.Contains(body, "Added to seedpipe: 40 torrents.") {
			t.Errorf("seedpipe was given %d of 40 magnets:\n%s", len(engine.taken), body)
		}
	})
}

// seedpipe fetches two links at a time, and one that waits for its turn loses
// that time: more at once would fail good links because of dead ones.
func TestDeadLinksDoNotTakeTheGoodOnesWithThem(t *testing.T) {
	onSlowSeedpipe(t, func(t *testing.T, l *local, _ *slowSeedpipe) {
		links := []string{"https://dead.example/1.torrent", "https://dead.example/2.torrent", "https://dead.example/3.torrent"}
		for i := range 6 {
			links = append(links, fmt.Sprintf("https://site.example/%d.torrent", i))
		}
		body := addForm(t, l, l.admin(t), strings.Join(links, "\n"), "", nil).Body.String()
		if want := "Added to seedpipe: 6 torrents. seedpipe could not add: https://dead.example/1.torrent, https://dead.example/2.torrent, https://dead.example/3.torrent."; !strings.Contains(body, want) {
			t.Errorf("the answer lacks %q:\n%s", want, body)
		}
	})
}

func TestTheFormSaysSoonThatSeedpipeDoesNotAnswer(t *testing.T) {
	onSlowSeedpipe(t, func(t *testing.T, l *local, engine *slowSeedpipe) {
		admin := l.admin(t)
		engine.silent = true
		var links []string
		for i := range 20 {
			links = append(links, fmt.Sprintf("magnet:?xt=urn:btih:%040d", i))
		}
		start := time.Now()
		body := addForm(t, l, admin, strings.Join(links, "\n"), "", nil).Body.String()
		if took := time.Since(start); took > 40*time.Second {
			t.Errorf("the answer took %v", took)
		}
		for _, link := range links {
			if !strings.Contains(body, link) {
				t.Fatalf("the answer does not name %s as not added:\n%s", link, body)
			}
		}
	})
}

// seedpipe forgets a failed magnet after ten minutes, and anyone may remove a
// torrent: the card on the title's page must not wait for it for ever.
func TestTheDownloadCardSaysWhenItsTorrentIsGone(t *testing.T) {
	onSlowSeedpipe(t, func(t *testing.T, l *local, engine *slowSeedpipe) {
		admin := l.admin(t)
		engine.taken, engine.lost = []string{duneHash}, map[string]bool{}
		watch := func() string {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/torrents/torrent-stats?hash="+duneHash+"&stream=true", nil)
			return l.do(t, req, admin).Body.String()
		}
		const gone = "This torrent is no longer on your torrent server."
		if body := watch(); strings.Contains(body, gone) {
			t.Errorf("a torrent on its way is said to be gone:\n%s", body)
		}
		engine.mu.Lock()
		engine.lost[duneHash] = true
		engine.mu.Unlock()
		if body := watch(); !strings.Contains(body, gone) {
			t.Errorf("the card waits for a torrent that is gone:\n%s", body)
		}
	})
}
