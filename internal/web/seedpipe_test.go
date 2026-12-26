package web_test

import (
	"context"
	"html"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/store"
)

// seedpipeList is what the browser posts after reading a seedpipe: its own
// torrents, each with the files it read, and a magnet still resolving.
const seedpipeList = `{"engine":"seedpipe","torrents":[
	{"info_hash":"dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c","name":"Big Buck Bunny","title":"Big Buck Bunny (2008)","size_bytes":276445467,
	 "category":"movie","description_url":"https://www.themoviedb.org/movie/10378","asleep":false,"peers":7,"connected_seeders":5,
	 "pieces_resident":1055,"pieces_total":1055,"download_bytes_per_sec":1048576,"file_count":2,
	 "files":[{"index":0,"path":["Big Buck Bunny.en.srt"],"bytes":140},{"index":1,"path":["Big Buck Bunny.mp4"],"bytes":276134947}]},
	{"info_hash":"cccccccccccccccccccccccccccccccccccccccc","file_count":0}
]}`

func TestASeedpipesTorrentListIsShownAsCards(t *testing.T) {
	h, session, _ := torrentServers(t)
	res := postTorrents(t, h, seedpipeList, session)
	body := html.UnescapeString(res.Body.String())
	if res.Code != http.StatusOK || !strings.Contains(body, `id="torr-list-container"`) {
		t.Fatalf("POST /api/ts/torrents = %d:\n%s", res.Code, body)
	}
	for _, want := range []string{"Big Buck Bunny (2008)", "Big Buck Bunny.mp4", "263.64 MB", "1.00 MB/s", `data-index="2"`, "cccccccccccccccccccccccccccccccccccccccc"} {
		if !strings.Contains(body, want) {
			t.Errorf("the seedpipe cards lack %q", want)
		}
	}
	if !strings.Contains(body, "Remove from seedpipe") {
		t.Error("the seedpipe cards do not name seedpipe")
	}
	if strings.Contains(body, `data-action="drop"`) {
		t.Error("the seedpipe cards offer to drop a cache, which seedpipe does itself")
	}
}

func TestAMagnetTheVisitorsSeedpipeGaveUpOnIsShownAsFailed(t *testing.T) {
	h, session, _ := torrentServers(t)
	list := `{"engine":"seedpipe","torrents":[{"info_hash":"dddddddddddddddddddddddddddddddddddddddd","file_count":0,"state":"failed"}]}`
	body := html.UnescapeString(postTorrents(t, h, list, session).Body.String())
	for _, want := range []string{">Failed<", "No peer sent its info", `data-action="remove"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the card of a failed magnet lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "Getting Info") || strings.Contains(body, `data-action="files"`) {
		t.Errorf("a failed magnet still seems on its way:\n%s", body)
	}
}

func TestASeedpipeListIsBounded(t *testing.T) {
	h, session, _ := torrentServers(t)
	files := strings.Repeat(`{"index":0,"path":["a"],"bytes":1},`, 5001)
	huge := `{"engine":"seedpipe","torrents":[{"info_hash":"dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c","file_count":5001,"files":[` + strings.TrimSuffix(files, ",") + `]}]}`
	if res := postTorrents(t, h, huge, session); res.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("5001 files = %d, want 413", res.Code)
	}
	if res := postTorrents(t, h, `{"engine":"qbittorrent","torrents":[]}`, session); res.Code != http.StatusBadRequest {
		t.Errorf("an unknown engine = %d, want 400", res.Code)
	}
}

func TestASeedpipeTorrentPlaysInTheSharedPlayer(t *testing.T) {
	h, session, _ := torrentServers(t)
	body := `{"engine":"seedpipe","hash":"dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c","index":2,"kind":"direct","nonce":1,
		"torrent":{"info_hash":"dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c","name":"Big Buck Bunny","peers":7,"file_count":2,
		"files":[{"index":0,"path":["Big Buck Bunny.en.srt"],"bytes":140},{"index":1,"path":["Big Buck Bunny.mp4"],"bytes":276134947}]}}`
	res := postPlayer(t, h, "/api/ts/player", body, session)
	if res.Code != http.StatusOK {
		t.Fatalf("relay = %d %s", res.Code, res.Body)
	}
	for _, want := range []string{`id="torr-player-stats"`, "Big Buck Bunny.mp4"} {
		if !strings.Contains(html.UnescapeString(res.Body.String()), want) {
			t.Errorf("relay lacks %q", want)
		}
	}
	other := strings.Replace(body, `"info_hash":"dd82`, `"info_hash":"ee82`, 1)
	if res := postPlayer(t, h, "/api/ts/player", other, session); res.Code != http.StatusBadRequest {
		t.Errorf("a torrent other than the hash = %d, want 400", res.Code)
	}
}

func TestThePlayerSavesWhereAUserStoppedASeedpipeFile(t *testing.T) {
	h, session, users := torrentServers(t)
	body := `{"engine":"seedpipe","hash":"dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c","index":2,"position":61,"duration":596,
		"torrent":{"info_hash":"dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c","name":"Big Buck Bunny","title":"Big Buck Bunny (2008)",
		"category":"movie","description_url":"https://www.themoviedb.org/movie/10378","file_count":2,
		"files":[{"index":0,"path":["Big Buck Bunny.en.srt"],"bytes":140},{"index":1,"path":["Big Buck Bunny.mp4"],"bytes":276134947}]}}`
	if res := postPlayer(t, h, "/api/progress", body, session); res.Code != http.StatusNoContent {
		t.Fatalf("saving progress = %d %s, want 204", res.Code, res.Body)
	}
	got, ok, err := users.Progress(context.Background(), "1098765", "dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c", 2)
	if err != nil || !ok {
		t.Fatalf("progress = %v, %v; want kept", ok, err)
	}
	if got.Position != 61*time.Second || got.File != "Big Buck Bunny.mp4" || got.Title != "Big Buck Bunny (2008)" || got.Kind != "movie" || got.TMDBID != 10378 {
		t.Errorf("progress = %+v, want Big Buck Bunny.mp4 at 1:01, linked to TMDB movie 10378", got)
	}
}

func TestAnAddedServerIsASeedpipe(t *testing.T) {
	h, session, users := torrentServers(t)
	res := sendSignals(t, h, http.MethodPost, "/api/torrservers", `{"tsName":"Seedpipe","tsUrl":"http://localhost:8091"}`, session)
	if res.Code != http.StatusOK {
		t.Fatalf("adding a seedpipe = %d:\n%s", res.Code, res.Body)
	}
	list, _ := users.TorrentServers(context.Background(), "1098765")
	if len(list) != 1 || list[0].Engine != store.EngineSeedpipe {
		t.Fatalf("Ann's servers = %+v, want one seedpipe", list)
	}
	body := html.UnescapeString(res.Body.String())
	for _, want := range []string{`"_tsSaved":"http://localhost:8091"`, `"_tsToken":""`} {
		if !strings.Contains(body, want) {
			t.Errorf("adding a seedpipe lacks %q:\n%s", want, body)
		}
	}
	page := html.UnescapeString(getWith(t, h, "/torrents", session).Body.String())
	for _, want := range []string{"data-bind:_ts-token", "tsEditToken(", "/^ts(Name|Url|EditUrl)$/"} {
		if !strings.Contains(page, want) {
			t.Errorf("the servers page lacks %q", want)
		}
	}
}

// legacyServers are Ann's servers: a TorrServer saved before seedpipe was
// the only engine, then a seedpipe.
func legacyServers(t *testing.T, users *store.Memory) (old, pipe store.TorrentServer) {
	t.Helper()
	old, err := users.SaveTorrentServer(context.Background(), "1098765", store.TorrentServer{Name: "Old box", URL: "http://localhost:8090"})
	if err != nil {
		t.Fatal(err)
	}
	pipe, err = users.SaveTorrentServer(context.Background(), "1098765", store.TorrentServer{Name: "Pipe", URL: "http://localhost:7373", Engine: store.EngineSeedpipe})
	if err != nil {
		t.Fatal(err)
	}
	return old, pipe
}

func TestASavedTorrentServerIsKeptButOnlyToBeRemoved(t *testing.T) {
	h, session, users := torrentServers(t)
	old, pipe := legacyServers(t, users)
	page := html.UnescapeString(getWith(t, h, "/torrents", session).Body.String())
	for _, want := range []string{"Old box", "Not supported", "Moviestracker no longer works with TorrServer", `aria-label="Remove Old box"`, `|| "http://localhost:7373"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the servers page lacks %q", want)
		}
	}
	for _, gone := range []string{`value="http://localhost:8090"`, `aria-label="Edit Old box"`, "$tsSelected === 'http://localhost:8090'"} {
		if strings.Contains(page, gone) {
			t.Errorf("the servers page still offers the TorrServer: %q", gone)
		}
	}
	selector := html.UnescapeString(send(t, h, http.MethodGet, "/api/ts/selector", session).Body.String())
	if !strings.Contains(selector, "http://localhost:7373") || strings.Contains(selector, "http://localhost:8090") {
		t.Errorf("Sources should offer the seedpipe only:\n%s", selector)
	}
	editServer(t, h, old.ID, `{"tsName":"Mine","tsUrl":"http://localhost:7373"}`, session)
	if list, _ := users.TorrentServers(context.Background(), "1098765"); len(list) != 2 || list[0] != old || list[1] != pipe {
		t.Errorf("servers = %+v, want both unchanged", list)
	}
}

// Someone who only ever had a TorrServer is told first why it stopped, above
// the long guide to seedpipe.
func TestAUserWithOnlyATorrServerIsToldBeforeTheGuide(t *testing.T) {
	h, session, users := torrentServers(t)
	if _, err := users.SaveTorrentServer(context.Background(), "1098765", store.TorrentServer{Name: "Old box", URL: "http://localhost:8090"}); err != nil {
		t.Fatal(err)
	}
	page := getWith(t, h, "/torrents", session).Body.String()
	note, guide := strings.Index(page, "Moviestracker no longer works with TorrServer"), strings.Index(page, "What is seedpipe?")
	if note < 0 || guide < 0 || note > guide {
		t.Errorf("the notice is at %d and the guide at %d, want the notice first", note, guide)
	}
}

func TestRemovingTheLastSeedpipeDoesNotPickATorrServer(t *testing.T) {
	h, session, users := torrentServers(t)
	_, pipe := legacyServers(t, users)
	res := sendSignals(t, h, http.MethodDelete, "/api/torrservers/"+pipe.ID, `{"tsSelected":"http://localhost:7373"}`, session).Body.String()
	if !strings.Contains(res, `"tsSelected":""`) {
		t.Errorf("removing the last seedpipe should leave no server picked:\n%s", res)
	}
}

func TestAnAddResultNamesSeedpipe(t *testing.T) {
	h, session, _ := torrentServers(t)
	res := postPlayer(t, h, "/api/ts/add-result", `{"added":0,"refused":[],"failed":["magnet:?xt=urn:btih:dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c"]}`, session)
	if !strings.Contains(html.UnescapeString(res.Body.String()), "seedpipe could not add") {
		t.Errorf("add result = %d, want seedpipe named:\n%s", res.Code, res.Body)
	}
}

// Public signals go with every Datastar request (signing out, too), so a
// token typed into the add form must be private.
func TestATokenTypedIntoTheFormIsNeverSentToMoviestracker(t *testing.T) {
	h, session, _ := torrentServers(t)
	page := html.UnescapeString(getWith(t, h, "/torrents", session).Body.String())
	for _, public := range []string{"data-bind:ts-token", " tsToken:"} {
		if strings.Contains(page, public) {
			t.Errorf("the servers page keeps %q in a public signal", public)
		}
	}
}

func TestASeedpipeFilesLinksWaitForSeedpipeToSignOne(t *testing.T) {
	h, session, _ := torrentServers(t)
	page := html.UnescapeString(getWith(t, h, "/torrents", session).Body.String())
	for _, want := range []string{"tsFileLink($tsSelected", "$_file.signing = true", `data-attr:disabled="!$_file.clean"`, "$_file.signFailed", "seedpipe could not make a link to this file."} {
		if !strings.Contains(page, want) {
			t.Errorf("the file menu lacks %q", want)
		}
	}
}
