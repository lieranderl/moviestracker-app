package web_test

import (
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAUserCanChooseATorrentsFilesForDirectOrHLSPlayback(t *testing.T) {
	h, session, _ := torrentServers(t)
	page := getWith(t, h, "/torrents", session)
	for _, want := range []string{`id="torr-player-modal"`, `/static/player.js`, `tsPlayerLoad`, `$_tsPlayerProblem = evt.detail.problem`, `$_queueHash !== $activeHash`, `$audioTrack &lt; 0`} {
		if !strings.Contains(page.Body.String(), want) {
			t.Errorf("player page lacks %q", want)
		}
	}
	res := postTorrents(t, h, twoTorrents, session)
	for _, want := range []string{"Dune.2021.mkv", `data-action="play"`, `data-action="files"`, `data-kind="hls"`, `data-index="1"`, `collapse collapse-arrow`} {
		if !strings.Contains(res.Body.String(), want) {
			t.Errorf("torrent cards lack %q", want)
		}
	}
	if res.Code != http.StatusOK {
		t.Fatalf("cards status %d", res.Code)
	}
}

func postPlayer(t *testing.T, h http.Handler, endpoint, body string, session *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if session != nil {
		req.AddCookie(sessionCookie(session))
	}
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	return res
}

func TestBrowserRelayedPlayerDataRendersTracksAndStatsWithoutReachingTheServer(t *testing.T) {
	h, session, _ := torrentServers(t)
	body := `{"engine":"seedpipe","hash":"aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111","index":1,"kind":"hls","nonce":1,"torrent":{"info_hash":"aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111","file_count":2,"files":[{"index":0,"path":["Show","Season 1","01.mp4"]},{"index":1,"path":["Show","Season 1","02.mp4"]}],
		"status":{"peers":{"connected":12,"known":40,"seeders":7},"transfer":{"download_bytes_per_sec":3145728,"upload_bytes_per_sec":0},"streams":[{"file_index":0,"bytes_served":9,"health":"ok","needed_bytes_per_sec":1048576,"buffer_seconds":42.5}]}},
		"tracks":{"state":"ready","tracks":[{"id":"1","kind":"video","codec":"V_MPEGH/ISO/HEVC","enabled":true,"supported":true},{"id":"2","kind":"audio","codec":"A_EAC3","language":"eng","enabled":true,"supported":true},{"id":"3","kind":"audio","codec":"A_AC3","language":"rus","enabled":true,"supported":true},{"id":"4","kind":"audio","codec":"A_TRUEHD","language":"jpn","enabled":true,"supported":false},{"id":"5","kind":"subtitle","codec":"S_TEXT/UTF8","language":"eng","enabled":true,"supported":true}]},
		"media":{"size_bytes":1073741824,"header_resident":true,"container":"matroska","duration_ms":3600000,"tracks":[{"kind":"video","codec":"V_MPEGH/ISO/HEVC","width":3840,"height":1606,"hdr_transfer":"PQ"}]}}`
	res := postPlayer(t, h, "/api/ts/player", body, session)
	if res.Code != 200 {
		t.Fatalf("relay = %d %s", res.Code, res.Body)
	}
	for _, want := range []string{`id="torr-audio-picker"`, `id="torr-subtitle-menu"`, `id="torr-player-stats"`, "Peers 12/40", "Seeds 7", "3.00 MB/s", "Needs 1.00 MB/s", "Buffer 42 s", "Smooth", "2160p · HEVC · HDR (PQ)", "3840×1606", "1:00:00", `data-track="3"`, `"title":"S01E02 · 02.mp4"`, ">S01E02</span>"} {
		if !strings.Contains(html.UnescapeString(res.Body.String()), want) {
			t.Errorf("relay lacks %q", want)
		}
	}
	if strings.Contains(res.Body.String(), `data-track="4"`) {
		t.Error("the picker offers a track the server cannot convert")
	}
}

func TestPlayerRelaysRequireSignInAndRefuseInvalidOrOversizedMedia(t *testing.T) {
	h, session, _ := torrentServers(t)
	good := `{"engine":"seedpipe","hash":"aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111","index":1,"kind":"direct","torrent":{"info_hash":"aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111"}}`
	for _, endpoint := range []string{"/api/ts/player", "/api/ts/player-stats", "/api/ts/files"} {
		if res := postPlayer(t, h, endpoint, good, nil); res.Code != 401 {
			t.Errorf("%s signed out = %d", endpoint, res.Code)
		}
		if res := postPlayer(t, h, endpoint, strings.Replace(good, `"index":1`, `"index":-1`, 1), session); res.Code != 400 {
			t.Errorf("%s invalid index = %d", endpoint, res.Code)
		}
		if res := postPlayer(t, h, endpoint, strings.Replace(good, `"torrent":{`, `"media":{"tracks":[`+strings.TrimSuffix(strings.Repeat(`{},`, 257), ",")+`]},"torrent":{`, 1), session); res.Code != 413 {
			t.Errorf("%s 257 tracks = %d", endpoint, res.Code)
		}
	}
}

func TestCloudPlayerAndTorrentCardsUseTheExistingAppControls(t *testing.T) {
	h, session, _ := torrentServers(t)
	page := getWith(t, h, "/torrents", session).Body.String()
	for _, want := range []string{`aria-label="Play or pause"`, `aria-label="Seek"`, `aria-label="Volume"`, `aria-label="Fullscreen"`, `aria-label="Picture in picture"`, `aria-label="Search torrents"`} {
		if !strings.Contains(page, want) {
			t.Errorf("shared UI lacks %s", want)
		}
	}
	cards := postTorrents(t, h, twoTorrents, session).Body.String()
	for _, want := range []string{`id="torr-card-`, `stats stats-horizontal`, `collapse collapse-arrow`, `data-action="copy"`, `id="torr-list-container"`} {
		if !strings.Contains(cards, want) {
			t.Errorf("shared cards lack %s", want)
		}
	}
}

func TestALateRelayForAnEarlierFileCannotShowItsControlsForTheCurrentOne(t *testing.T) {
	h, session, _ := torrentServers(t)
	body := `{"engine":"seedpipe","hash":"aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111","index":2,"kind":"hls","nonce":7,"torrent":{"info_hash":"aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111","file_count":2,"files":[{"index":0,"path":["A.mkv"]},{"index":1,"path":["B.mkv"]}]},"tracks":{"state":"ready","tracks":[{"id":"1","kind":"video","codec":"V_MPEGH/ISO/HEVC","enabled":true,"supported":true},{"id":"2","kind":"audio","codec":"A_EAC3","language":"eng","enabled":true,"supported":true},{"id":"3","kind":"audio","codec":"A_AC3","language":"rus","enabled":true,"supported":true},{"id":"4","kind":"audio","codec":"A_TRUEHD","language":"jpn","enabled":true,"supported":false},{"id":"5","kind":"subtitle","codec":"S_TEXT/UTF8","language":"eng","enabled":true,"supported":true}]}}`
	res := postPlayer(t, h, "/api/ts/player", body, session).Body.String()
	for _, slot := range []string{"ts-player-audio", "ts-player-subtitles", "ts-player-playlist", "ts-player-media-info"} {
		at := strings.Index(res, `id="`+slot+`"`)
		if at < 0 {
			t.Errorf("relay lacks the guarded %s", slot)
			continue
		}
		tag := res[at : at+strings.Index(res[at:], ">")]
		for _, want := range []string{`data-hash="aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111"`, `data-index="2"`, `data-nonce="7"`, `$playNonce === +el.dataset.nonce`} {
			if !strings.Contains(tag, want) {
				t.Errorf("%s is not guarded by %s: %s", slot, want, tag)
			}
		}
	}
	page := getWith(t, h, "/torrents", session).Body.String()
	for _, slot := range []string{"ts-player-audio", "ts-player-subtitles", "ts-player-playlist", "ts-player-media-info"} {
		if !strings.Contains(page, `id="`+slot+`"`) {
			t.Errorf("player lacks the %s slot", slot)
		}
	}
}

// The web app shares the file menu; its links are the user's server's, signed on demand.
func TestTheWebFileMenuOpensTheUsersServersLinksInPlayers(t *testing.T) {
	h, session, _ := torrentServers(t)
	page := html.UnescapeString(getWith(t, h, "/torrents", session).Body.String())
	for _, want := range []string{`<dialog id="torr-file-menu"`, `window.openInPlayer('vlc', $_file.clean, $linkOrigin)`, `tsFileLink($tsSelected, f.hash, f.index)`, "vlc-protocol"} {
		if !strings.Contains(page, want) {
			t.Errorf("web Streaming page lacks %q", want)
		}
	}
	cards := postTorrents(t, h, twoTorrents, session).Body.String()
	if !strings.Contains(cards, `data-action="more"`) {
		t.Error("web file rows lack the file menu button")
	}
}
