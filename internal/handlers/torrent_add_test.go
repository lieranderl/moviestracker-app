package handlers_test

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
