package handlers_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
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
	if len(added) != 4 || added[2] != "http://tracker.example/three.torrent" {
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
	body := addForm(t, l, l.admin(t), "torrs://CBTorrentPayload\n3i42h3s6nnfq2msvx7xzkyayscx5qbyj", "", nil).Body.String()

	if adds := engine.Adds(); len(adds) != 1 || adds[0]["link"] != "magnet:?xt=urn:btih:3I42H3S6NNFQ2MSVX7XZKYAYSCX5QBYJ" {
		t.Errorf("seedpipe was sent %v, want the base32 hash as a magnet and no torrs:// link", adds)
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
// The site of a .torrent link does not answer it either: it gives up on that
// after 20 seconds, whatever wait_seconds says.
type slowSeedpipe struct{ taken []string }

func (s *slowSeedpipe) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	rec := httptest.NewRecorder()
	switch {
	case r.URL.Path == "/api/v1/status":
		_, _ = rec.WriteString(`{"version":"1.6.0"}`)
	case r.URL.Path == "/api/v1/adds":
		jobs := []map[string]string{}
		for _, hash := range s.taken {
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
		select {
		case <-r.Context().Done():
			return nil, r.Context().Err()
		case <-time.After(wait):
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
