package handlers

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/store"
)

const duneHash = "aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111"

// progressServer is a local app whose engine lists Dune, added from its
// title page; another player left Dune's sample at 10:00 there.
func progressServer(t *testing.T) *Server {
	s, _ := progressServerViewed(t)
	return s
}

// progressServerViewed is progressServer and its engine, a seedpipe that
// keeps where each file was left.
func progressServerViewed(t *testing.T) (*Server, *SeedpipeDouble) {
	t.Helper()
	sp := NewSeedpipeDouble(t, SeedpipeTorrent{Hash: duneHash, Title: "Dune", Poster: "https://image.tmdb.org/t/p/w300/d.jpg",
		Files: []SeedpipeFile{{Path: "Sample.mkv", ResumeMS: 600000}, {Path: "Dune.2021.2160p.mkv"}, {Path: "Trailer.mp4"}}})
	cfg := validTestConfig(t)
	WithSeedpipeAt(t, &cfg, sp.URL)
	s := newTestServerWithConfig(t, cfg)
	s.rememberTitle(duneHash, "movie", 438631)
	return s, sp
}

// engineResume is where the engine keeps file n (from 1) of Dune left.
func engineResume(t *testing.T, sp *SeedpipeDouble, n int) time.Duration {
	t.Helper()
	ms, ok := sp.Resume(duneHash, n-1)
	if !ok {
		t.Fatalf("the engine has no file %d", n)
	}
	return time.Duration(ms) * time.Millisecond
}

func postProgress(t *testing.T, s *Server, body string, signedInUser bool) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/progress", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if signedInUser {
		req.AddCookie(signedIn(t, s))
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func TestTheLocalPlayerSavesWhereAnAccountStoppedWatching(t *testing.T) {
	s := progressServer(t)
	res := postProgress(t, s, `{"hash":"`+duneHash+`","index":2,"position":2530.4,"duration":9360.2}`, true)
	if res.Code != http.StatusNoContent {
		t.Fatalf("saving progress = %d %s, want 204", res.Code, res.Body)
	}
	kept, err := store.OpenProgressFile(filepath.Join(s.store.Dir(), "progress.json"))
	if err != nil {
		t.Fatal(err)
	}
	got, ok, err := kept.Progress(context.Background(), testUsername, duneHash, 2)
	if err != nil || !ok {
		t.Fatalf("progress = %v, %v; want kept in the data directory", ok, err)
	}
	if got.Position != 2530*time.Second || got.File != "Dune.2021.2160p.mkv" || got.Title != "Dune" || got.Kind != "movie" || got.TMDBID != 438631 {
		t.Errorf("progress = %+v, want Dune's file at 42:10, linked to TMDB movie 438631", got)
	}
	if res := postProgress(t, s, `{"hash":"`+duneHash+`","index":2,"position":10,"duration":60}`, false); res.Code != http.StatusUnauthorized {
		t.Errorf("signed out = %d, want 401", res.Code)
	}
}

func getResume(t *testing.T, s *Server, index int) string {
	t.Helper()
	res := get(t, s, "/api/progress/resume?hash="+duneHash+"&index="+strconv.Itoa(index), true)
	if res.Code != http.StatusOK {
		t.Fatalf("resume = %d %s", res.Code, res.Body)
	}
	return res.Body.String()
}

func TestTheLocalPlayerOffersToResumeWhereTheAccountStopped(t *testing.T) {
	s := progressServer(t)
	postProgress(t, s, `{"hash":"`+duneHash+`","index":2,"position":2530.4,"duration":9360.2}`, true)
	body := getResume(t, s, 2)
	// The offer's state is patched with every answer, so reopening a file
	// after dismissing its offer shows it again.
	for _, want := range []string{`id="torr-resume"`, "Resume from 42:10", `window.playerSeek($_video, 2530)`, `"_resume":"` + duneHash + `-2"`, `"_resumeAt":2530`} {
		if !strings.Contains(body, want) {
			t.Errorf("resume patch lacks %q:\n%s", want, body)
		}
	}
	if body := getResume(t, s, 3); strings.Contains(body, "Resume from") {
		t.Error("a file never played offers to resume")
	}
	postProgress(t, s, `{"hash":"`+duneHash+`","index":2,"position":9300,"duration":9360.2}`, true)
	if body := getResume(t, s, 2); strings.Contains(body, "Resume from") {
		t.Error("a finished file offers to resume")
	}
}

func TestTheLocalPlayerReportsProgressAndAsksWhereToResume(t *testing.T) {
	page := html.UnescapeString(get(t, progressServer(t), "/torrents", true).Body.String())
	// Saving waits while the resume offer is unanswered, so playing the
	// start of a file never overwrites where the account stopped.
	// While the next file's tracks are read the last one is still in the
	// player: its place must not be saved as the next one's.
	for _, want := range []string{"@post('/api/progress'", "$_localPlayingFile === $activeHash.toLowerCase() + ':' + $activeFileIndex && @post(", "!($_resume && $_time < $_resumeAt)", "/api/progress/resume?hash=", `id="torr-resume"`} {
		if !strings.Contains(page, want) {
			t.Errorf("player lacks %q", want)
		}
	}
}

func TestTheLocalHomePageListsWhatAnAccountIsWatching(t *testing.T) {
	s := progressServer(t)
	postProgress(t, s, `{"hash":"`+duneHash+`","index":2,"position":2530.4,"duration":9360.2}`, true)
	page := html.UnescapeString(get(t, s, homePath, true).Body.String())
	for _, want := range []string{`id="continue-watching"`, `href="/torrents?play=` + duneHash + `&file=2&as=0a004c5c"`, `value="27"`, "1:53:50 left"} {
		if !strings.Contains(page, want) {
			t.Errorf("home page lacks %q", want)
		}
	}
}

func TestContinueWatchingOpensTheLocalPlayerOnTheFile(t *testing.T) {
	s := progressServer(t)
	postProgress(t, s, `{"hash":"`+duneHash+`","index":2,"position":2530.4,"duration":9360.2}`, true)
	page := html.UnescapeString(get(t, s, "/torrents?play="+duneHash+"&file=2", true).Body.String())
	for _, want := range []string{`id="torr-autoplay"`, "$activeHash = '" + duneHash + "'", "$activeFileIndex = 2", `$streamTitle = "Dune"`, `$streamCleanUrl = "/s/`} {
		if !strings.Contains(page, want) {
			t.Errorf("player lacks %q", want)
		}
	}
	// An MKV can be converted to HLS, so the player offers it when the
	// browser cannot play the file itself.
	if !strings.Contains(page, "$_mkv = true") {
		t.Error("continuing an MKV does not offer HLS")
	}
	if page := html.UnescapeString(get(t, s, "/torrents?play="+duneHash+"&file=3", true).Body.String()); !strings.Contains(page, "$_mkv = false") {
		t.Error("continuing a file that is no MKV offers HLS")
	}
	if page := get(t, s, "/torrents?play=dune&file=2", true).Body.String(); strings.Contains(page, `id="torr-autoplay"`) {
		t.Error("a link without a torrent hash opens the player")
	}
}

func TestATitlePageOffersToContinueWhereTheAccountStopped(t *testing.T) {
	s := progressServer(t)
	postProgress(t, s, `{"hash":"`+duneHash+`","index":2,"position":2530.4,"duration":9360.2}`, true)
	body := html.UnescapeString(get(t, s, "/api/progress/title?type=movie&id=438631", true).Body.String())
	for _, want := range []string{`id="progress-button"`, `href="/torrents?play=` + duneHash + `&file=2&as=0a004c5c"`, "Continue · 42:10 of 2:36:00"} {
		if !strings.Contains(body, want) {
			t.Errorf("title progress lacks %q:\n%s", want, body)
		}
	}
	if body := get(t, s, "/api/progress/title?type=movie&id=1", true).Body.String(); strings.Contains(body, "Continue") {
		t.Error("a title never played offers to continue")
	}
}

func TestTheLocalPlayerTellsTheEngineWhereTheFileWasLeft(t *testing.T) {
	s, sp := progressServerViewed(t)
	postProgress(t, s, `{"hash":"`+duneHash+`","index":2,"position":2530.4,"duration":9360.2}`, true)
	if got := engineResume(t, sp, 2); got != 2530*time.Second {
		t.Errorf("the engine's position = %v, want 42m10s for its other players", got)
	}
}

func TestAFilmFinishedInTheLocalPlayerIsFinishedForTheEnginesOtherPlayers(t *testing.T) {
	s, sp := progressServerViewed(t)
	postProgress(t, s, `{"hash":"`+duneHash+`","index":2,"position":9340,"duration":9360.2}`, true)
	if got := engineResume(t, sp, 2); got != 0 {
		t.Errorf("the engine resumes the finished film at %v, want it finished", got)
	}
}

func TestTheLocalPlayerResumesWhereAnotherPlayerOfTheEngineStopped(t *testing.T) {
	if body := getResume(t, progressServer(t), 1); !strings.Contains(body, "Resume from 10:00") {
		t.Errorf("resume = %s, want the engine's 10:00", body)
	}
}

func TestTheLocalAppRemovesContinueWatchingWithoutRestoringExternalTimecodes(t *testing.T) {
	s, sp := progressServerViewed(t)
	postProgress(t, s, `{"hash":"`+duneHash+`","index":2,"position":2530,"duration":9360}`, true)
	req := httptest.NewRequest(http.MethodDelete, "/api/progress?hash="+duneHash+"&index=2", nil)
	req.Header.Set("Datastar-Request", "true")
	req.AddCookie(signedIn(t, s))
	res := httptest.NewRecorder()
	s.ServeHTTP(res, req)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "Removed from Up next.") {
		t.Fatalf("local reset = %d %s", res.Code, res.Body)
	}
	if body := getResume(t, s, 2); strings.Contains(body, "Resume from") {
		t.Errorf("the engine restored reset progress: %s", body)
	}
	if at := engineResume(t, sp, 2); at != 2530*time.Second {
		t.Errorf("reset changed the engine's position: %v", at)
	}
	if page := get(t, s, "/", true).Body.String(); strings.Contains(page, "/torrents?play=") {
		t.Error("the removed entry returns on the local home page")
	}
}
