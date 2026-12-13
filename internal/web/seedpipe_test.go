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
	h, session, _ := torrServers(t)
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
		t.Error("the seedpipe cards offer to drop a cache, which only TorrServer does")
	}
}

func TestASeedpipeListIsBoundedLikeTorrServers(t *testing.T) {
	h, session, _ := torrServers(t)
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
	h, session, _ := torrServers(t)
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
	h, session, users := torrServers(t)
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

func TestAUserAddsASeedpipeAndTheBrowserLearnsItsEngine(t *testing.T) {
	h, session, users := torrServers(t)
	res := sendSignals(t, h, http.MethodPost, "/api/torrservers", `{"tsName":"Seedpipe","tsUrl":"http://localhost:8091","tsEngine":"seedpipe"}`, session)
	if res.Code != http.StatusOK {
		t.Fatalf("adding a seedpipe = %d:\n%s", res.Code, res.Body)
	}
	list, _ := users.TorrServers(context.Background(), "1098765")
	if len(list) != 1 || list[0].Engine != store.EngineSeedpipe {
		t.Fatalf("Ann's servers = %+v, want one seedpipe", list)
	}
	body := html.UnescapeString(res.Body.String())
	for _, want := range []string{`"http://localhost:8091":"seedpipe"`, `"tsEngine":""`, `"_tsToken":""`} {
		if !strings.Contains(body, want) {
			t.Errorf("adding a seedpipe lacks %q:\n%s", want, body)
		}
	}
	page := html.UnescapeString(getWith(t, h, "/torrents", session).Body.String())
	for _, want := range []string{"tsSaveEngines($_tsEngines)", `"http://localhost:8091":"seedpipe"`, "data-bind:ts-engine", "data-bind:_ts-token", "data-bind:_ts-user", "data-bind:_ts-pass", "tsEditLogin(", "/^ts(Name|Url|Engine|EditUrl)$/"} {
		if !strings.Contains(page, want) {
			t.Errorf("the servers page lacks %q", want)
		}
	}
}

func TestTheSourcesSelectorTellsTheBrowserEachServersEngine(t *testing.T) {
	h, session, users := torrServers(t)
	if _, err := users.SaveTorrServer(context.Background(), "1098765", store.TorrServer{Name: "Seedpipe", URL: "http://localhost:8091", Engine: store.EngineSeedpipe}); err != nil {
		t.Fatal(err)
	}
	body := html.UnescapeString(send(t, h, http.MethodGet, "/api/ts/selector", session).Body.String())
	for _, want := range []string{`data-server-engines="{"http://localhost:8091":"seedpipe"}"`, "tsSaveEngines(JSON.parse(el.dataset.serverEngines))"} {
		if !strings.Contains(body, want) {
			t.Errorf("the selector lacks %q:\n%s", want, body)
		}
	}
}

func TestAnAddResultNamesTheEngineItWasAddedTo(t *testing.T) {
	h, session, _ := torrServers(t)
	res := postPlayer(t, h, "/api/ts/add-result", `{"engine":"seedpipe","added":0,"refused":[],"failed":["magnet:?xt=urn:btih:dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c"]}`, session)
	if !strings.Contains(html.UnescapeString(res.Body.String()), "seedpipe could not add") {
		t.Errorf("add result = %d, want seedpipe named:\n%s", res.Code, res.Body)
	}
}

func TestARemovedSeedpipeIsForgottenAsOne(t *testing.T) {
	h, session, users := torrServers(t)
	sp, err := users.SaveTorrServer(context.Background(), "1098765", store.TorrServer{Name: "Seedpipe", URL: "http://localhost:7373", Engine: store.EngineSeedpipe})
	if err != nil {
		t.Fatal(err)
	}
	body := sendSignals(t, h, http.MethodDelete, "/api/torrservers/"+sp.ID, `{}`, session).Body.String()
	if !strings.Contains(body, `{"_tsEngines":{"http://localhost:7373":null}}`) {
		t.Errorf("removing a seedpipe does not drop its engine:\n%s", body)
	}
}

// Public signals go with every Datastar request (signing out, too), so a
// login or token typed into the add form must be private.
func TestALoginOrTokenTypedIntoTheFormIsNeverSentToMoviestracker(t *testing.T) {
	h, session, _ := torrServers(t)
	page := html.UnescapeString(getWith(t, h, "/torrents", session).Body.String())
	for _, public := range []string{"data-bind:ts-user", "data-bind:ts-pass", "data-bind:ts-token", " tsUser:", " tsPass:", " tsToken:"} {
		if strings.Contains(page, public) {
			t.Errorf("the servers page keeps %q in a public signal", public)
		}
	}
}

func TestASeedpipeFilesLinksWaitForSeedpipeToSignOne(t *testing.T) {
	h, session, _ := torrServers(t)
	page := html.UnescapeString(getWith(t, h, "/torrents", session).Body.String())
	for _, want := range []string{"tsFileLink($tsSelected", "$_file.signing = true", `data-attr:disabled="!$_file.clean"`, "$_file.signFailed", "seedpipe could not make a link to this file."} {
		if !strings.Contains(page, want) {
			t.Errorf("the file menu lacks %q", want)
		}
	}
}
