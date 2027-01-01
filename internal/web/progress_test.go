package web_test

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/store"
	"github.com/lieranderl/moviestracker-app/internal/web"
)

const duneProgress = `{"engine":"seedpipe","hash":"aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111","index":2,"position":2530.4,"duration":9360.2,` +
	`"torrent":{"info_hash":"aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111","title":"Dune","poster_url":"https://image.tmdb.org/t/p/w300/d.jpg",` +
	`"category":"movie","description_url":"https://www.themoviedb.org/movie/438631","file_count":2,` +
	`"files":[{"index":0,"path":["Sample.mkv"]},{"index":1,"path":["Dune.2021.2160p.mkv"]}]}}`

func TestThePlayerSavesWhereAUserStoppedWatching(t *testing.T) {
	h, session, users := torrentServers(t)
	res := postPlayer(t, h, "/api/progress", duneProgress, session)
	if res.Code != http.StatusNoContent {
		t.Fatalf("saving progress = %d %s, want 204", res.Code, res.Body)
	}
	got, ok, err := users.Progress(context.Background(), "1098765", "aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111", 2)
	if err != nil || !ok {
		t.Fatalf("progress = %v, %v; want kept", ok, err)
	}
	if got.Position != 2530*time.Second || got.Duration != 9360*time.Second || got.File != "Dune.2021.2160p.mkv" ||
		got.Title != "Dune" || got.Poster != "https://image.tmdb.org/t/p/w300/d.jpg" || got.Kind != "movie" || got.TMDBID != 438631 {
		t.Errorf("progress = %+v, want Dune's file at 42:10 of 2:36:00, linked to TMDB movie 438631", got)
	}
}

func TestProgressIsSavedOnlyForSignedInUsersAndPlausibleTimes(t *testing.T) {
	h, session, _ := torrentServers(t)
	if res := postPlayer(t, h, "/api/progress", duneProgress, nil); res.Code != http.StatusUnauthorized {
		t.Errorf("signed out = %d, want 401", res.Code)
	}
	for name, body := range map[string]string{
		"past the end": `{"engine":"seedpipe","hash":"aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111","index":2,"position":9999,"duration":60,"torrent":{"info_hash":"aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111"}}`,
		"no duration":  `{"engine":"seedpipe","hash":"aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111","index":2,"position":10,"duration":0,"torrent":{"info_hash":"aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111"}}`,
		"another hash": `{"engine":"seedpipe","hash":"aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111","index":2,"position":10,"duration":60,"torrent":{"info_hash":"bbbb1111aaaa1111aaaa1111aaaa1111aaaa1111"}}`,
		"not a hash":   `{"engine":"seedpipe","hash":"dune","index":2,"position":10,"duration":60,"torrent":{"info_hash":"dune"}}`,
	} {
		if res := postPlayer(t, h, "/api/progress", body, session); res.Code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", name, res.Code)
		}
	}
}

func TestTheWebPlayerReportsProgressWithTheRelayedTorrentAndOffersToResume(t *testing.T) {
	h, session, _ := torrentServers(t)
	page := html.UnescapeString(getWith(t, h, "/torrents", session).Body.String())
	for _, want := range []string{"@post('/api/progress'", "$_tsPlayingFile === $activeHash + ':' + $activeFileIndex && (tsViewedSet(", "torrent: $_progressTorrent", "@post('/api/progress/resume'", `id="torr-resume"`} {
		if !strings.Contains(page, want) {
			t.Errorf("player lacks %q", want)
		}
	}
	postPlayer(t, h, "/api/progress", duneProgress, session)
	res := send(t, h, http.MethodGet, "/api/progress/resume?hash=aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111&index=2", session)
	if !strings.Contains(res.Body.String(), "Resume from 42:10") {
		t.Errorf("resume = %d, want an offer to resume from 42:10:\n%s", res.Code, res.Body)
	}
}

func TestTheHomePageListsWhatAUserIsWatching(t *testing.T) {
	h, session, _ := favorites(t)
	if page := getWith(t, h, "/", session).Body.String(); strings.Contains(page, "/torrents?play=") {
		t.Error("a user who never played anything has a file to resume")
	}
	postPlayer(t, h, "/api/progress", duneProgress, session)
	page := html.UnescapeString(getWith(t, h, "/", session).Body.String())
	for _, want := range []string{`id="continue-watching"`, "Up next", `href="/torrents?play=aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111&file=2&as=0a004c5c"`, `value="27"`, "Dune", "1:53:50 left"} {
		if !strings.Contains(page, want) {
			t.Errorf("home page lacks %q", want)
		}
	}
}

func TestContinueWatchingOpensTheWebPlayerOnceTheTorrentServerAnswers(t *testing.T) {
	h, session, _ := torrentServers(t)
	postPlayer(t, h, "/api/progress", duneProgress, session)
	page := html.UnescapeString(getWith(t, h, "/torrents?play=aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111&file=2", session).Body.String())
	for _, want := range []string{`id="torr-autoplay"`, "$tsSelected && $tsStatus.ok", "$activeHash = 'aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111'", "$activeFileIndex = 2", `$streamTitle = "Dune"`} {
		if !strings.Contains(page, want) {
			t.Errorf("player lacks %q", want)
		}
	}
}

func TestAWebTitlePageAsksWhereTheUserStopped(t *testing.T) {
	h, session, _ := favorites(t)
	page := html.UnescapeString(getWith(t, h, "/movie/438631", session).Body.String())
	if !strings.Contains(page, "@get('/api/progress/title?type=movie&id=438631')") {
		t.Error("the movie page does not ask where the user stopped")
	}
	postPlayer(t, h, "/api/progress", duneProgress, session)
	if body := send(t, h, http.MethodGet, "/api/progress/title?type=movie&id=438631", session).Body.String(); !strings.Contains(body, "42:10 of 2:36:00") {
		t.Errorf("title progress = %s, want Continue at 42:10", body)
	}
}

func TestTheWebPlayerSharesTimecodesWithTheUsersServer(t *testing.T) {
	h, session, _ := torrentServers(t)
	page := html.UnescapeString(getWith(t, h, "/torrents", session).Body.String())
	for _, want := range []string{"tsViewedSet($tsSelected, $activeHash, +$activeFileIndex, $_time, $_dur)", "tsTimecode($tsSelected, d.hash, d.index).then(at =>"} {
		if !strings.Contains(page, want) {
			t.Errorf("player lacks %q", want)
		}
	}
	res := postPlayer(t, h, "/api/progress/resume", inSeedpipe(1, `"at":600.4`), session)
	if !strings.Contains(res.Body.String(), "Resume from 10:00") {
		t.Errorf("resume = %s, want the server's 10:00 when Moviestracker has none", res.Body)
	}
}

func TestAUserCanRemoveAContinueWatchingEntryWithoutChangingTheirLibrary(t *testing.T) {
	h, session, users := favorites(t)
	ctx := context.Background()
	if err := users.AddFavorite(ctx, "1098765", store.Favorite{Kind: "movie", TMDBID: 438631, Title: "Dune"}); err != nil {
		t.Fatal(err)
	}
	if err := users.SetTitleState(ctx, "1098765", store.TitleState{Kind: "movie", TMDBID: 438631, Title: "Dune", State: store.Watched}); err != nil {
		t.Fatal(err)
	}
	if err := users.MarkEpisodes(ctx, "1098765", 95396, 1, []int{1}, true); err != nil {
		t.Fatal(err)
	}
	if err := users.SaveReview(ctx, "1098765", store.Review{Kind: "movie", TMDBID: 438631, Rating: 9}); err != nil {
		t.Fatal(err)
	}
	postPlayer(t, h, "/api/progress", duneProgress, session)
	before, err := users.ExportAccount(ctx, "1098765")
	if err != nil {
		t.Fatal(err)
	}
	page := html.UnescapeString(getWith(t, h, "/", session).Body.String())
	if !strings.Contains(page, "Remove Dune from Up next") {
		t.Error("Up next has no labelled remove action")
	}
	res := send(t, h, http.MethodDelete, "/api/progress?hash=aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111&index=2", session)
	if res.Code != http.StatusOK || !strings.Contains(res.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("remove = %d %s, want SSE success", res.Code, res.Body)
	}
	if strings.Contains(res.Body.String(), "carousel-item") {
		t.Error("removing the final entry kept a card")
	}
	if !strings.Contains(res.Body.String(), "Removed from Up next") {
		t.Error("removing progress was not announced")
	}
	if page := getWith(t, h, "/", session).Body.String(); strings.Contains(page, "Remove Dune from Up next") {
		t.Error("removed entry returns on page reload")
	}
	resume := send(t, h, http.MethodGet, "/api/progress/resume?hash=aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111&index=2&at=600", session)
	if resume.Code != http.StatusOK || !strings.Contains(resume.Body.String(), `"_resumeAt":0`) {
		t.Errorf("external timecode restored reset progress: %d %s", resume.Code, resume.Body)
	}
	after, err := users.ExportAccount(ctx, "1098765")
	if err != nil {
		t.Fatal(err)
	}
	before.Progress = nil
	after.Progress = nil
	if !reflect.DeepEqual(before, after) {
		t.Errorf("reset changed non-progress account data: before %+v, after %+v", before, after)
	}
}

func TestProgressRemovalRequiresASignedInUserAndValidFile(t *testing.T) {
	h, session, users := torrentServers(t)
	postPlayer(t, h, "/api/progress", duneProgress, session)
	signedOut := httptest.NewRecorder()
	h.ServeHTTP(signedOut, httptest.NewRequest(http.MethodDelete, "/api/progress?hash=aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111&index=2", nil))
	if signedOut.Code != http.StatusUnauthorized {
		t.Errorf("signed-out reset = %d, want 401", signedOut.Code)
	}
	for _, path := range []string{"/api/progress", "/api/progress?hash=invalid&index=2", "/api/progress?hash=aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111&index=0"} {
		if res := send(t, h, http.MethodDelete, path, session); res.Code != http.StatusBadRequest {
			t.Errorf("reset %s = %d, want 400", path, res.Code)
		}
	}
	got, _, err := users.Progress(context.Background(), "1098765", "aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111", 2)
	if err != nil || got.Position != 2530*time.Second {
		t.Errorf("invalid requests changed progress: %+v, %v", got, err)
	}
}

func TestRemovingOneContinueWatchingEntryKeepsOtherCards(t *testing.T) {
	h, session, users := torrentServers(t)
	postPlayer(t, h, "/api/progress", duneProgress, session)
	other := store.Progress{Hash: "bbbb1111aaaa1111aaaa1111aaaa1111aaaa1111", Index: 1, Title: "Arrival", Position: 5 * time.Minute, Duration: 2 * time.Hour}
	if err := users.SaveProgress(context.Background(), "1098765", other); err != nil {
		t.Fatal(err)
	}
	path := "/api/progress?hash=aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111&index=2"
	for range 2 {
		res := send(t, h, http.MethodDelete, path, session)
		if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "Remove Arrival from Up next") || strings.Contains(res.Body.String(), "Remove Dune from Up next") {
			t.Errorf("reset response lost another card or retained Dune: %d %s", res.Code, res.Body)
		}
		if res.Result().Header.Get("Cache-Control") != "no-store" {
			t.Error("personal progress response can be cached")
		}
	}
}

type unavailableProgressStore struct {
	store.Store
	resetErr, errorRead error
}

func (s *unavailableProgressStore) ResetProgress(ctx context.Context, uid, hash string, index int) error {
	if s.resetErr != nil {
		return s.resetErr
	}
	return s.Store.ResetProgress(ctx, uid, hash, index)
}
func (s *unavailableProgressStore) RecentProgress(ctx context.Context, uid string, limit int) ([]store.Progress, error) {
	if s.errorRead != nil {
		return nil, s.errorRead
	}
	return s.Store.RecentProgress(ctx, uid, limit)
}

func TestProgressRemovalFailuresExplainHowToRetry(t *testing.T) {
	for _, readFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("read=%t", readFails), func(t *testing.T) {
			g := newGoogle(t)
			users := store.NewMemory()
			boundary := &unavailableProgressStore{Store: users}
			if readFails {
				boundary.errorRead = errors.New("database unavailable")
			} else {
				boundary.resetErr = errors.New("database unavailable")
			}
			cfg := withTMDB(t, g.config())
			cfg.Store = boundary
			h := web.New(cfg)
			session := signIn(t, h)
			postPlayer(t, h, "/api/progress", duneProgress, session)
			path := "/api/progress?hash=aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111&index=2"
			res := send(t, h, http.MethodDelete, path, session)
			if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "Up next could not be updated. Please try again.") || strings.Contains(res.Body.String(), "Removed from Up next.") {
				t.Errorf("failure lacks retry feedback: %d %s", res.Code, res.Body)
			}
			boundary.resetErr, boundary.errorRead = nil, nil
			retry := send(t, h, http.MethodDelete, path, session)
			if retry.Code != http.StatusOK || !strings.Contains(retry.Body.String(), "Removed from Up next.") {
				t.Errorf("retry did not recover: %d %s", retry.Code, retry.Body)
			}
		})
	}
}

const swapped = "aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111"

// inSeedpipe is a request about a file of a torrent whose two episodes the
// user watched on a TorrServer, which numbered them the other way round.
func inSeedpipe(index int, more string) string {
	return fmt.Sprintf(`{"engine":"seedpipe","hash":%q,"index":%d,%s,"torrent":{"info_hash":%[1]q,"name":"Show","files":[{"index":0,"path":["E2.mkv"]},{"index":1,"path":["E1.mkv"]}]}}`, swapped, index, more)
}

func watchedInTorrServer(t *testing.T, users store.Store) {
	t.Helper()
	for _, p := range []store.Progress{
		{Hash: swapped, Index: 1, File: "Show/E1.mkv", Title: "Show", Position: 40 * time.Minute, Duration: time.Hour},
		{Hash: swapped, Index: 2, File: "Show/E2.mkv", Title: "Show", Position: 10 * time.Minute, Duration: time.Hour},
	} {
		if err := users.SaveProgress(t.Context(), "1098765", p); err != nil {
			t.Fatal(err)
		}
	}
}

// Another torrent server may number a torrent's files differently: each file
// is resumed where it was left, even when two swapped their numbers.
func TestFilesThatSwappedNumbersKeepWhereTheyWereLeft(t *testing.T) {
	h, session, users := torrentServers(t)
	watchedInTorrServer(t, users)
	page := html.UnescapeString(getWith(t, h, "/torrents?play="+swapped+"&file=1", session).Body.String())
	for _, want := range []string{`tsFindFile($tsSelected, '` + swapped + `', 1, "Show/E1.mkv").then(at => {`, "$activeFileIndex = at"} {
		if !strings.Contains(page, want) {
			t.Errorf("continuing the file lacks %q", want)
		}
	}
	for index, want := range map[int]string{2: "Resume from 40:00", 1: "Resume from 10:00"} {
		if res := postPlayer(t, h, "/api/progress/resume", inSeedpipe(index, `"at":0`), session); !strings.Contains(res.Body.String(), want) {
			t.Errorf("file %d = %d %s, want %q", index, res.Code, res.Body, want)
		}
	}
	left, err := users.RecentProgress(t.Context(), "1098765", 10)
	if err != nil || len(left) != 2 {
		t.Errorf("Up next = %+v (%v), want each file once", left, err)
	}
}

func TestSavingAFileNeverReplacesAnotherOnesProgress(t *testing.T) {
	h, session, users := torrentServers(t)
	watchedInTorrServer(t, users)
	// The player's offer to resume was not answered: nothing has moved yet.
	if res := postPlayer(t, h, "/api/progress", inSeedpipe(2, `"position":2700,"duration":3600`), session); res.Code != http.StatusNoContent {
		t.Fatalf("saving progress = %d %s, want 204", res.Code, res.Body)
	}
	for index, want := range map[int]store.Progress{1: {File: "E2.mkv", Position: 10 * time.Minute}, 2: {File: "E1.mkv", Position: 45 * time.Minute}} {
		got, found, err := users.Progress(t.Context(), "1098765", swapped, index)
		if err != nil || !found || got.File != want.File || got.Position != want.Position {
			t.Errorf("file %d = %+v (%v), want %s at %v", index, got, err, want.File, want.Position)
		}
	}
}

// Without the torrent's file list there is no telling whose record a number
// is: nothing is offered or saved.
func TestARelayedTorrentWithoutFilesNeitherOffersNorReplacesProgress(t *testing.T) {
	h, session, users := torrentServers(t)
	watchedInTorrServer(t, users)
	bare := func(more string) string {
		body := inSeedpipe(2, more)
		return body[:strings.Index(body, `,"files"`)] + "}}"
	}
	if res := postPlayer(t, h, "/api/progress/resume", bare(`"at":0`), session); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"_resume":""`) {
		t.Errorf("resume = %d %s, want no offer", res.Code, res.Body)
	}
	if res := postPlayer(t, h, "/api/progress", bare(`"position":2700,"duration":3600`), session); res.Code != http.StatusUnprocessableEntity {
		t.Errorf("save = %d %s, want 422", res.Code, res.Body)
	}
	got, _, err := users.Progress(t.Context(), "1098765", swapped, 2)
	if err != nil || got.File != "Show/E2.mkv" || got.Position != 10*time.Minute {
		t.Errorf("file 2 = %+v (%v), want E2 untouched at 10:00", got, err)
	}
}

type stuckProgressStore struct{ store.Store }

func (stuckProgressStore) RenumberProgress(context.Context, string, string, store.Locate) error {
	return errors.New("database unavailable")
}

// A pending offer holds back saving, so the file before's must not outlive a
// failure for this one.
func TestAFailedMoveClearsTheOfferOfTheFileBefore(t *testing.T) {
	users := store.NewMemory()
	watchedInTorrServer(t, users)
	cfg := withTMDB(t, newGoogle(t).config())
	cfg.Store = stuckProgressStore{users}
	h := web.New(cfg)
	res := postPlayer(t, h, "/api/progress/resume", inSeedpipe(2, `"at":0`), signIn(t, h))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"_resume":""`) {
		t.Errorf("resume = %d %s, want the offer cleared", res.Code, res.Body)
	}
}

// Links made before the files moved still name their file: on a reload, or on
// Up next in another tab.
func TestLinksMadeBeforeFilesMovedStillMeanTheirFile(t *testing.T) {
	h, session, users := torrentServers(t)
	watchedInTorrServer(t, users)
	tag := store.Progress{File: "Show/E1.mkv"}.FileTag()
	if res := postPlayer(t, h, "/api/progress/resume", inSeedpipe(2, `"at":0`), session); res.Code != http.StatusOK {
		t.Fatalf("resume = %d %s", res.Code, res.Body)
	}
	page := html.UnescapeString(getWith(t, h, "/torrents?play="+swapped+"&file=1&as="+tag, session).Body.String())
	if want := `tsFindFile($tsSelected, '` + swapped + `', 2, "E1.mkv")`; !strings.Contains(page, want) {
		t.Errorf("the old link lacks %q", want)
	}
	if res := send(t, h, http.MethodDelete, "/api/progress?hash="+swapped+"&index=1&as="+tag, session); res.Code != http.StatusOK {
		t.Fatalf("remove = %d %s", res.Code, res.Body)
	}
	left, err := users.RecentProgress(t.Context(), "1098765", 10)
	if err != nil || len(left) != 1 || left[0].File != "E2.mkv" {
		t.Errorf("Up next = %+v (%v), want only E2 left", left, err)
	}
}

func TestConfirmedEpisodesFollowTheirFiles(t *testing.T) {
	h, session, users := torrentServers(t)
	mapping := store.EpisodeMapping{Hash: swapped, Index: 1, File: "Show/E1.mkv", TMDBID: 95396, Season: 2, First: 3, Last: 3}
	if err := users.SaveEpisodeMapping(t.Context(), "1098765", mapping); err != nil {
		t.Fatal(err)
	}
	postPlayer(t, h, "/api/progress/resume", inSeedpipe(2, `"at":0`), session)
	got, found, err := users.EpisodeMapping(t.Context(), "1098765", swapped, 2)
	if err != nil || !found || got.File != "E1.mkv" || got.First != 3 {
		t.Errorf("confirmation = %+v, %v (%v), want it with E1 as number 2", got, found, err)
	}
	if _, found, _ := users.EpisodeMapping(t.Context(), "1098765", swapped, 1); found {
		t.Error("the confirmation is still under the old number")
	}
}

func TestResumingARelayedFileNeedsASignedInUserAndItsTorrent(t *testing.T) {
	h, session, _ := torrentServers(t)
	if res := postPlayer(t, h, "/api/progress/resume", inSeedpipe(1, `"at":0`), nil); res.Code != http.StatusUnauthorized {
		t.Errorf("signed out = %d, want 401", res.Code)
	}
	for name, body := range map[string]string{
		"no torrent":   `{"engine":"seedpipe","hash":"` + swapped + `","index":1,"at":0}`,
		"another hash": strings.Replace(inSeedpipe(1, `"at":0`), swapped, "bbbb1111aaaa1111aaaa1111aaaa1111aaaa1111", 1),
		"no file":      inSeedpipe(0, `"at":0`),
	} {
		if res := postPlayer(t, h, "/api/progress/resume", body, session); res.Code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", name, res.Code)
		}
	}
}
