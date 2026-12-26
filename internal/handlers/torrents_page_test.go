package handlers_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/lieranderl/moviestracker-app/internal/auth"
	"github.com/lieranderl/moviestracker-app/internal/config"
	"github.com/lieranderl/moviestracker-app/internal/handlers"
)

func sessionCookie(sessionID string) *http.Cookie {
	return &http.Cookie{
		Name:     auth.SessionCookieName,
		Value:    sessionID,
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	}
}

// movieOnSeedpipe is "Movie 1", one file, with hash1 as its hash.
func movieOnSeedpipe(hash string) handlers.SeedpipeTorrent {
	return handlers.SeedpipeTorrent{Hash: hash, Title: "Movie 1", Size: 1000,
		Files: []handlers.SeedpipeFile{{Path: "vid.mp4", Bytes: 1000}}}
}

func TestTheTorrentsPageNeedsSigningIn(t *testing.T) {
	srv, _ := setupTestServerWithSeedpipe(t, handlers.NewSeedpipeDouble(t).URL)

	req := httptest.NewRequest(http.MethodGet, "/torrents", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)

	if rr.Code != http.StatusSeeOther {
		t.Fatalf("expected redirect 303, got %d", rr.Code)
	}
	if loc := rr.Header().Get("Location"); loc != "/login" {
		t.Fatalf("expected redirect to /login, got %q", loc)
	}
}

func TestTheTorrentsPageListsTheEnginesTorrents(t *testing.T) {
	sp := handlers.NewSeedpipeDouble(t, handlers.SeedpipeTorrent{Hash: strings.Repeat("1", 40), Title: "Test Movie", Size: 1048576})
	srv, sessions := setupTestServerWithSeedpipe(t, sp.URL)
	sessionID, err := sessions.CreateSession(&auth.User{Username: "test", Name: "Test User", Role: "admin"})
	if err != nil {
		t.Fatalf("failed to create session: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/torrents", nil)
	req.AddCookie(sessionCookie(sessionID))
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", rr.Code)
	}
	body := rr.Body.String()
	if !strings.Contains(body, "seedpipe") {
		t.Errorf("expected the page to name the engine in use, got %s", body)
	}
	if !strings.Contains(body, "Test Movie") {
		t.Errorf("expected page to contain Test Movie, got %s", body)
	}
}

func TestAViewerRemovesNothingAndAnAdministratorRemovesATorrent(t *testing.T) {
	sp := handlers.NewSeedpipeDouble(t, movieOnSeedpipe(duneHash))
	srv, sessions := setupTestServerWithSeedpipe(t, sp.URL)
	viewer, _ := sessions.CreateSession(&auth.User{Username: "anna", Role: config.RoleViewer})
	admin, _ := sessions.CreateSession(&auth.User{Username: "admin", Role: config.RoleAdmin})
	do := func(method, path, session string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.AddCookie(sessionCookie(session))
		rr := httptest.NewRecorder()
		srv.ServeHTTP(rr, req)
		return rr
	}

	for session, want := range map[string]string{viewer: "canRemove: false", admin: "canRemove: true"} {
		if page := do(http.MethodGet, "/torrents", session).Body.String(); !strings.Contains(page, want) {
			t.Errorf("torrents page lacks %q", want)
		}
	}
	if rr := do(http.MethodPost, "/api/torrents/action?op=rem&hash="+duneHash, viewer); rr.Code != http.StatusForbidden {
		t.Errorf("a viewer removing a torrent = %d, want 403", rr.Code)
	}
	if removed := sp.Removed(); len(removed) != 0 {
		t.Fatalf("a viewer's remove reached the engine: %q", removed)
	}
	if rr := do(http.MethodPost, "/api/torrents/action?op=rem&hash="+duneHash, admin); rr.Code != http.StatusOK {
		t.Errorf("an administrator removing a torrent = %d, want 200", rr.Code)
	}
	if removed := sp.Removed(); len(removed) != 1 || removed[0] != duneHash {
		t.Errorf("the engine removed %q, want %s", removed, duneHash)
	}
}

// seedpipe gives up on a magnet no peer sends the info of: the page says so,
// with nothing to play or load, until it is removed.
func TestAMagnetNoPeerAnswersIsShownAsFailedUntilItIsRemoved(t *testing.T) {
	sp := handlers.NewSeedpipeDouble(t, handlers.SeedpipeTorrent{Hash: duneHash, Failed: true})
	l := newLocal(t, withAdmin(t), withSeedpipeAt(t, sp.URL))
	page := l.do(t, httptest.NewRequest(http.MethodGet, "/torrents", nil), l.admin(t)).Body.String()
	_, card, _ := strings.Cut(page, `id="torr-card-`+duneHash+`"`)
	card, _, _ = strings.Cut(card, "</article>")
	for _, want := range []string{">Failed<", "No peer sent its info", `data-action="remove"`} {
		if !strings.Contains(card, want) {
			t.Errorf("the card of a failed magnet lacks %q:\n%s", want, card)
		}
	}
	for _, not := range []string{`data-action="files"`, `data-action="play"`, "not loaded"} {
		if strings.Contains(card, not) {
			t.Errorf("the card of a failed magnet has %q", not)
		}
	}
	body := l.action(t, "/api/torrents/action?op=rem&hash="+duneHash, "{}", l.admin(t)).Body.String()
	if removed := sp.Removed(); len(removed) != 1 || strings.Contains(body, "torr-card-") || !strings.Contains(body, "No torrents added yet") {
		t.Errorf("removing a failed magnet: seedpipe removed %q and the page shows\n%s", removed, body)
	}
}

func TestATorrentsFilesAreLoadedOnRequest(t *testing.T) {
	sp := handlers.NewSeedpipeDouble(t, movieOnSeedpipe(duneHash))
	srv, sessions := setupTestServerWithSeedpipe(t, sp.URL)
	sessionID, _ := sessions.CreateSession(&auth.User{Username: "test", Role: config.RoleAdmin})

	req := httptest.NewRequest(http.MethodGet, "/api/torrents/files?hash="+duneHash, nil)
	req.AddCookie(sessionCookie(sessionID))
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "Loaded 1 file(s) for Movie 1") {
		t.Fatalf("expected files OK with loaded-files alert, got code %d, body %s", rr.Code, rr.Body.String())
	}
}

func TestFailedTorrentActionsAreReportedToTheUser(t *testing.T) {
	sp := handlers.NewSeedpipeDouble(t, movieOnSeedpipe(duneHash))
	sp.SetFailing(true)
	srv, sessions := setupTestServerWithSeedpipe(t, sp.URL)
	sessionID, _ := sessions.CreateSession(&auth.User{Username: "user-1", Role: config.RoleAdmin})

	for target, want := range map[string]string{
		"/api/torrents/action?op=rem&hash=" + duneHash: "could not remove",
		"/api/torrents/files?hash=" + duneHash:         "could not load the files",
	} {
		req := httptest.NewRequest(http.MethodPost, target, nil)
		req.Header.Set("Datastar-Request", "true")
		req.AddCookie(sessionCookie(sessionID))
		rr := httptest.NewRecorder()
		srv.ServeHTTP(rr, req)

		body := rr.Body.String()
		if rr.Code != http.StatusOK || !strings.Contains(body, "alert-error") || !strings.Contains(body, want) {
			t.Errorf("POST %s = %d, want an error alert containing %q, got:\n%s", target, rr.Code, want, body)
		}
	}
}

func TestFetchingFilesOfATorrentStillGettingInfoKeepsItAndSaysWhy(t *testing.T) {
	// A magnet still resolving: seedpipe lists it without files.
	sp := handlers.NewSeedpipeDouble(t, handlers.SeedpipeTorrent{Hash: duneHash, Title: "Extraction 2"})
	srv, sessions := setupTestServerWithSeedpipe(t, sp.URL)
	sessionID, _ := sessions.CreateSession(&auth.User{Username: "anna", Role: config.RoleViewer})

	req := httptest.NewRequest(http.MethodPost, "/api/torrents/files?hash="+duneHash, nil)
	req.Header.Set("Datastar-Request", "true")
	req.AddCookie(sessionCookie(sessionID))
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)

	if removed := sp.Removed(); len(removed) != 0 {
		t.Errorf("fetching files removed %q: a torrent still getting info would be gone", removed)
	}
	if body := rr.Body.String(); !strings.Contains(body, "still getting") || strings.Contains(body, "Loaded 0") {
		t.Errorf("the answer does not say the torrent is still getting its info:\n%s", body)
	}
}

func TestStreamProxyCannotPlantCookiesOrRunPagesOnTheAppOrigin(t *testing.T) {
	sp := handlers.NewSeedpipeDouble(t, duneOnSeedpipe())
	sp.SetStream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Set-Cookie", auth.SessionCookieName+"=planted; Path=/")
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Range", "bytes 0-3/100")
		w.Header().Set("Accept-Ranges", "bytes")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("mp4!"))
	})
	srv, sessions := setupTestServerWithSeedpipe(t, sp.URL)
	sessionID, _ := sessions.CreateSession(&auth.User{Username: "user-1"})

	req := httptest.NewRequest(http.MethodGet, "/api/torrents/stream/stream/movie.mkv?link="+duneHash+"&index=1&play", nil)
	req.Header.Set("Range", "bytes=0-3")
	req.AddCookie(sessionCookie(sessionID))
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)

	if rr.Code != http.StatusPartialContent || rr.Body.String() != "mp4!" {
		t.Fatalf("proxied range = %d %q, want 206 %q", rr.Code, rr.Body.String(), "mp4!")
	}
	for header, want := range map[string]string{"Content-Type": "video/mp4", "Content-Range": "bytes 0-3/100", "Accept-Ranges": "bytes"} {
		if got := rr.Header().Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}
	if got := rr.Header().Values("Set-Cookie"); len(got) != 0 {
		t.Errorf("Set-Cookie = %q, want none: the engine must not set cookies on the app origin", got)
	}
	if csp := rr.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") {
		t.Errorf("Content-Security-Policy = %q, want a sandbox so proxied documents cannot run as the app", csp)
	}
}

func TestStreamProxyOnlyForwardsMediaPaths(t *testing.T) {
	sp := handlers.NewSeedpipeDouble(t, duneOnSeedpipe())
	srv, sessions := setupTestServerWithSeedpipe(t, sp.URL)
	sessionID, _ := sessions.CreateSession(&auth.User{Username: "user-1"})
	get := func(path string) int {
		req := httptest.NewRequest(http.MethodGet, "/api/torrents/stream/"+path, nil)
		req.AddCookie(sessionCookie(sessionID))
		rr := httptest.NewRecorder()
		srv.ServeHTTP(rr, req)
		return rr.Code
	}

	for _, media := range []string{"stream?link=" + duneHash + "&index=1&play", "stream/movie.mkv?link=" + duneHash + "&index=1"} {
		if code := get(media); code != http.StatusOK {
			t.Errorf("GET %s = %d, want 200", media, code)
		}
	}
	before := len(sp.Asked("", "/"))
	for _, api := range []string{"settings", "torrents", "echo", "shutdown", "streams/x", "gstx/y", "viewed", "api/v1/torrents", "api/v1/settings", "gst/" + duneHash + "/master.m3u8?index=1"} {
		if code := get(api); code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", api, code)
		}
	}
	if after := sp.Asked("", "/"); len(after) != before {
		t.Errorf("non-media paths reached the engine: %q", after[before:])
	}
}

// A link on another site opens the proxy with the visitor's cookie, so it
// must not be able to make the engine add a torrent or fetch an address.
func TestTheStreamProxyOnlyPlaysAFileOfATorrentByItsHash(t *testing.T) {
	sp := handlers.NewSeedpipeDouble(t, duneOnSeedpipe())
	srv, sessions := setupTestServerWithSeedpipe(t, sp.URL)
	sessionID, _ := sessions.CreateSession(&auth.User{Username: "user-1"})
	get := func(path string) int {
		req := httptest.NewRequest(http.MethodGet, "/api/torrents/stream/"+path, nil)
		req.AddCookie(sessionCookie(sessionID))
		rr := httptest.NewRecorder()
		srv.ServeHTTP(rr, req)
		return rr.Code
	}

	for _, hostile := range []string{
		"stream?link=" + url.QueryEscape("magnet:?xt=urn:btih:"+duneHash) + "&index=1&play&save",
		"stream/x.mkv?link=" + url.QueryEscape("http://10.0.0.1/evil.torrent") + "&index=1&play",
		"stream/x.mkv?link=" + duneHash + "&play",
		"stream/x.mkv?link=" + duneHash + "&index=zero&play",
	} {
		if code := get(hostile); code != http.StatusBadRequest {
			t.Errorf("GET %s = %d, want 400", hostile, code)
		}
	}
	if asked := sp.Asked("", "/stream"); len(asked) != 0 {
		t.Fatalf("the engine was asked %q", asked)
	}
	if added := sp.Adds(); len(added) != 0 {
		t.Fatalf("the engine was asked to add %v", added)
	}

	if code := get("stream/x.mkv?link=" + strings.ToUpper(duneHash) + "&index=2&play&save&title=x&poster=y"); code != http.StatusOK {
		t.Fatalf("playing a file = %d, want 200", code)
	}
	if asked, want := sp.Asked("", "/stream"), "/stream/"+duneHash+"/1"; len(asked) != 1 || asked[0] != want {
		t.Errorf("the engine was asked %q, want only %q", asked, want)
	}
}
