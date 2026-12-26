package web_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// twoTorrents is seedpipe's torrent list, as the browser posts it.
const twoTorrents = `{"engine":"seedpipe","torrents":[
	{"info_hash":"aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111","title":"Dune (2021)","poster_url":"https://image.tmdb.org/t/p/w500/d.jpg","size_bytes":8589934592,"download_bytes_per_sec":1048576,"peers":12,"connected_seeders":12,"known_peers":40,
	 "file_count":1,"files":[{"index":0,"path":["Dune","Dune.2021.mkv"],"bytes":8589000000}]},
	{"info_hash":"bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222","name":"Severance.S01","size_bytes":21474836480,"file_count":9,"asleep":true}
]}`

func postTorrents(t *testing.T, h http.Handler, body string, session *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/ts/torrents", strings.NewReader(body))
	req.Header.Set("Datastar-Request", "true")
	req.Header.Set("Content-Type", "application/json")
	if session != nil {
		req.AddCookie(sessionCookie(session))
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestTheBrowsersTorrentListIsShownAsCards(t *testing.T) {
	h, session, _ := torrentServers(t)
	res := postTorrents(t, h, twoTorrents, session)
	body := res.Body.String()
	if res.Code != http.StatusOK || !strings.Contains(body, `id="torr-list-container"`) {
		t.Fatalf("POST /api/ts/torrents = %d, want #ts-torrents patched:\n%s", res.Code, body)
	}
	for _, want := range []string{"Dune (2021)", "Severance.S01", "8.00 GB", "20.00 GB", "1.00 MB/s", "12 / 40", "aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111"} {
		if !strings.Contains(body, want) {
			t.Errorf("the torrent cards lack %q", want)
		}
	}
}

func TestAnEmptyServerSaysSo(t *testing.T) {
	h, session, _ := torrentServers(t)
	if body := postTorrents(t, h, `{"engine":"seedpipe","torrents":[]}`, session).Body.String(); !strings.Contains(body, "No torrents") {
		t.Errorf("an empty list = %q, want a no-torrents note", body)
	}
}

func TestTorrentListsNeedASignedInUserAndAreBounded(t *testing.T) {
	h, session, _ := torrentServers(t)
	if res := postTorrents(t, h, twoTorrents, nil); res.Code != http.StatusUnauthorized {
		t.Errorf("signed out = %d, want 401", res.Code)
	}
	huge := `{"engine":"seedpipe","torrents":[{"title":"` + strings.Repeat("x", 3<<20) + `"}]}`
	if res := postTorrents(t, h, huge, session); res.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("a 3 MB list = %d, want 413", res.Code)
	}
}

func TestTooManyTorrentsOrFilesAreRefused(t *testing.T) {
	h, session, _ := torrentServers(t)
	many := `{"engine":"seedpipe","torrents":[` + strings.TrimSuffix(strings.Repeat(`{},`, 501), ",") + `]}`
	if res := postTorrents(t, h, many, session); res.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("501 torrents = %d, want 413", res.Code)
	}
	files := `{"engine":"seedpipe","torrents":[{"files":[` + strings.TrimSuffix(strings.Repeat(`{},`, 5001), ",") + `]}]}`
	if res := postTorrents(t, h, files, session); res.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("a torrent of 5001 files = %d, want 413", res.Code)
	}
}

// A page open since Moviestracker still streamed from TorrServers posts
// theirs: it is refused rather than read as seedpipe's.
func TestATorrServersListIsRefused(t *testing.T) {
	h, session, _ := torrentServers(t)
	for _, body := range []string{`{"torrents":[]}`, `{"engine":"","torrents":[]}`, `{"engine":"torrserver","torrents":[]}`} {
		if res := postTorrents(t, h, body, session); res.Code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", body, res.Code)
		}
	}
}
