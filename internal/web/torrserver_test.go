package web_test

import (
	"context"
	"errors"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/lieranderl/moviestracker-app/internal/store"
	"github.com/lieranderl/moviestracker-app/internal/web"
)

// torrServers is a signed-in session in an app keeping users' data in users.
func torrServers(t *testing.T) (h http.Handler, session *httptest.ResponseRecorder, users *store.Memory) {
	t.Helper()
	g := newGoogle(t)
	cfg := g.config()
	users = store.NewMemory()
	cfg.Store = users
	h = web.New(cfg)
	return h, signIn(t, h), users
}

// sendSignals is a Datastar request carrying signals as Datastar sends
// them: in the ?datastar= query for GET and DELETE, else as the JSON body.
func sendSignals(t *testing.T, h http.Handler, method, path, signals string, session *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	var body io.Reader = strings.NewReader(signals)
	if method == http.MethodGet || method == http.MethodDelete {
		path, body = path+"?datastar="+url.QueryEscape(signals), nil
	}
	req := httptest.NewRequest(method, path, body)
	req.Header.Set("Datastar-Request", "true")
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(sessionCookie(session))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestTheTorrServerPageListsTheUsersServers(t *testing.T) {
	h, session, users := torrServers(t)
	if _, err := users.SaveTorrServer(context.Background(), "1098765", store.TorrServer{Name: "Home", URL: "http://localhost:8090"}); err != nil {
		t.Fatal(err)
	}
	page := getWith(t, h, "/torrents", session)
	body := page.Body.String()
	if page.Code != http.StatusOK || !strings.Contains(body, "http://localhost:8090") || !strings.Contains(body, "Home") {
		t.Fatalf("GET /torrents = %d, want Ann's Home TorrServer listed", page.Code)
	}
	if !strings.Contains(body, `src="/static/torrserver.js?v=`) {
		t.Error("the TorrServer page does not load the browser's TorrServer client")
	}
	if !strings.Contains(getWith(t, h, "/", session).Body.String(), `href="/torrents"`) {
		t.Error("the navbar does not link to the TorrServer page")
	}
}

func TestAUserCanAddALinkOrTorrentFileFromTheBrowser(t *testing.T) {
	h, session, _ := torrServers(t)
	page := getWith(t, h, "/torrents", session)
	if page.Code != http.StatusOK {
		t.Fatalf("GET /torrents = %d, want 200", page.Code)
	}
	for _, want := range []string{
		`id="torr-add-form"`, `name="addLinks"`, `name="addFiles"`, `multiple`, `name="addTitle"`,
		`data-on:submit="tsAddTorrent(`, `data-on:ts-added=`, `tsResetAdd(el, $tsSelected)`,
		`tsList($_list, $tsSelected, true)`,
		"One per line", "Up to 20", "Custom title", "Add to torrent server", `id="torr-alert-container"`,
	} {
		if !strings.Contains(page.Body.String(), want) {
			t.Errorf("the browser add form lacks %q", want)
		}
	}
}

func TestAUserAddsATorrServer(t *testing.T) {
	h, session, users := torrServers(t)
	res := sendSignals(t, h, http.MethodPost, "/api/torrservers", `{"tsName":"NAS","tsUrl":" https://nas.example:8091/ "}`, session)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "https://nas.example:8091") {
		t.Fatalf("adding NAS = %d, want the list patched with it:\n%s", res.Code, res.Body)
	}
	list, _ := users.TorrServers(context.Background(), "1098765")
	if len(list) != 1 || list[0].Name != "NAS" || list[0].URL != "https://nas.example:8091" {
		t.Errorf("Ann's TorrServers = %+v, want NAS at https://nas.example:8091", list)
	}
}

func TestATorrServerAddressMustBeAWebAddress(t *testing.T) {
	h, session, users := torrServers(t)
	res := sendSignals(t, h, http.MethodPost, "/api/torrservers", `{"tsName":"x","tsUrl":"nas:8090"}`, session)
	if !strings.Contains(res.Body.String(), "tsFormError") {
		t.Errorf("adding nas:8090 = %q, want an error for the form", res.Body.String())
	}
	if list, _ := users.TorrServers(context.Background(), "1098765"); len(list) != 0 {
		t.Errorf("TorrServers = %+v, want none", list)
	}
}

func TestAUserRemovesATorrServer(t *testing.T) {
	h, session, users := torrServers(t)
	home, _ := users.SaveTorrServer(context.Background(), "1098765", store.TorrServer{Name: "Home", URL: "http://localhost:8090"})
	res := sendSignals(t, h, http.MethodDelete, "/api/torrservers/"+home.ID, `{}`, session)
	if res.Code != http.StatusOK || strings.Contains(res.Body.String(), `value="http://localhost:8090"`) {
		t.Errorf("removing Home = %d, want the list patched without it", res.Code)
	}
	if list, _ := users.TorrServers(context.Background(), "1098765"); len(list) != 0 {
		t.Errorf("TorrServers after removing = %+v, want none", list)
	}
}

func TestTorrServersNeedASignedInUser(t *testing.T) {
	h, _, _ := torrServers(t)
	if res := get(t, h, "/torrents"); res.Code != http.StatusSeeOther {
		t.Errorf("GET /torrents signed out = %d, want 303", res.Code)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/torrservers", strings.NewReader(`{"tsUrl":"http://x"}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("POST /api/torrservers signed out = %d, want 401", rec.Code)
	}
}

func TestRemovingThePickedTorrServerPicksAnotherAndForgetsItsLogin(t *testing.T) {
	h, session, users := torrServers(t)
	ctx := context.Background()
	home, _ := users.SaveTorrServer(ctx, "1098765", store.TorrServer{Name: "Home", URL: "http://localhost:8090"})
	if _, err := users.SaveTorrServer(ctx, "1098765", store.TorrServer{Name: "NAS", URL: "https://nas.example:8091"}); err != nil {
		t.Fatal(err)
	}
	res := sendSignals(t, h, http.MethodDelete, "/api/torrservers/"+home.ID, `{"tsSelected":"http://localhost:8090"}`, session).Body.String()
	if !strings.Contains(res, `"tsForget":"http://localhost:8090"`) {
		t.Errorf("removing Home does not tell the browser to forget its login:\n%s", res)
	}
	if !strings.Contains(res, `"tsSelected":"https://nas.example:8091"`) {
		t.Errorf("removing the picked Home does not pick NAS:\n%s", res)
	}
}

func TestRemovingATorrServerThatIsNotPickedKeepsThePick(t *testing.T) {
	h, session, users := torrServers(t)
	ctx := context.Background()
	home, _ := users.SaveTorrServer(ctx, "1098765", store.TorrServer{Name: "Home", URL: "http://localhost:8090"})
	res := sendSignals(t, h, http.MethodDelete, "/api/torrservers/"+home.ID, `{"tsSelected":"https://other.example"}`, session).Body.String()
	if strings.Contains(res, `"tsSelected"`) {
		t.Errorf("removing Home changed the pick, which was another server:\n%s", res)
	}
}

func TestBrowserBatchesReportPartialProgressWithTheAppAlert(t *testing.T) {
	h, session, _ := torrServers(t)
	res := postPlayer(t, h, "/api/ts/add-result", `{"added":2,"refused":["invalid.txt"],"failed":["failed.torrent"]}`, session)
	for _, want := range []string{`id="torr-alert-container"`, `id="torr-add-result"`, "Added to TorrServer: 2 torrents.", "invalid.txt", "TorrServer could not add: failed.torrent."} {
		if !strings.Contains(res.Body.String(), want) {
			t.Errorf("batch result lacks %q: %s", want, res.Body)
		}
	}
}

// The torrents page moved from /torrserver; old links keep their query.
func TestTheOldTorrServerAddressLeadsToTheTorrentsPage(t *testing.T) {
	h, _, _ := torrServers(t)
	res := get(t, h, "/torrserver?play=aaaa&file=2")
	if res.Code != http.StatusMovedPermanently || res.Header().Get("Location") != "/torrents?play=aaaa&file=2" {
		t.Errorf("GET /torrserver = %d to %q, want 301 to /torrents with the query", res.Code, res.Header().Get("Location"))
	}
}

// editServer saves the edit form for the server with id.
func editServer(t *testing.T, h http.Handler, id, signals string, session *httptest.ResponseRecorder) string {
	t.Helper()
	res := sendSignals(t, h, http.MethodPut, "/api/torrservers/"+id, signals, session)
	if res.Code != http.StatusOK {
		t.Fatalf("editing a server = %d:\n%s", res.Code, res.Body)
	}
	return html.UnescapeString(res.Body.String())
}

func TestAUserRenamesAServerAndChangesItsAddress(t *testing.T) {
	h, session, users := torrServers(t)
	ctx := context.Background()
	pipe, _ := users.SaveTorrServer(ctx, "1098765", store.TorrServer{Name: "Pipe", URL: "http://localhost:7373", Engine: store.EngineSeedpipe})
	res := editServer(t, h, pipe.ID, `{"tsName":"NAS","tsUrl":" https://nas.example:7373/ ","tsEditUrl":"http://localhost:7373","tsSelected":"http://localhost:7373"}`, session)
	list, _ := users.TorrServers(ctx, "1098765")
	if len(list) != 1 || list[0].ID != pipe.ID || list[0].Name != "NAS" || list[0].URL != "https://nas.example:7373" || list[0].Engine != store.EngineSeedpipe {
		t.Fatalf("servers = %+v, want the same seedpipe as NAS at https://nas.example:7373", list)
	}
	// The login is kept at the new address before anything checks it there.
	if kept, picked := strings.Index(res, `"_tsSaved":"https://nas.example:7373"`), strings.Index(res, `"tsSelected"`); kept < 0 || kept > picked {
		t.Errorf("the login does not move before the pick:\n%s", res)
	}
	for _, want := range []string{
		`id="ts-servers"`, `id="ts-bar"`, // the bar names the picked server
		`"https://nas.example:7373":"seedpipe"`, `"_tsEngines":{"http://localhost:7373":null}`,
		`"tsForget":"http://localhost:7373"`, `"tsSelected":"https://nas.example:7373"`,
		`"tsAddOpen":false`, `"_tsEditID":""`, `"_tsPass":""`, `"_tsToken":""`,
	} {
		if !strings.Contains(res, want) {
			t.Errorf("the edit lacks %q:\n%s", want, res)
		}
	}
}

// Only the browser knows the login, so an edit that keeps the address must
// not forget it, and checks the server again with it.
func TestEditingThePickedServersLoginChecksItAgain(t *testing.T) {
	h, session, users := torrServers(t)
	home, _ := users.SaveTorrServer(context.Background(), "1098765", store.TorrServer{Name: "Home", URL: "http://localhost:8090"})
	res := editServer(t, h, home.ID, `{"tsName":"Home","tsUrl":"http://localhost:8090","tsEditUrl":"http://localhost:8090","tsSelected":"http://localhost:8090"}`, session)
	if strings.Contains(res, "tsForget") {
		t.Errorf("an edit that keeps the address forgets the login:\n%s", res)
	}
	if !strings.Contains(res, `"_tsRecheck":`) {
		t.Errorf("the picked server is not checked again:\n%s", res)
	}
}

func TestEditingAServerThatIsNotPickedKeepsThePick(t *testing.T) {
	h, session, users := torrServers(t)
	home, _ := users.SaveTorrServer(context.Background(), "1098765", store.TorrServer{Name: "Home", URL: "http://localhost:8090"})
	res := editServer(t, h, home.ID, `{"tsName":"Home","tsUrl":"http://localhost:9090","tsEditUrl":"http://localhost:8090","tsSelected":"https://other.example"}`, session)
	if strings.Contains(res, `"tsSelected"`) || strings.Contains(res, "_tsRecheck") {
		t.Errorf("editing Home touches the pick, which is another server:\n%s", res)
	}
}

// Logins are kept by address: one another server still uses stays.
func TestMovingAServerKeepsALoginAnotherServerUses(t *testing.T) {
	h, session, users := torrServers(t)
	ctx := context.Background()
	home, _ := users.SaveTorrServer(ctx, "1098765", store.TorrServer{Name: "Home", URL: "http://localhost:8090"})
	if _, err := users.SaveTorrServer(ctx, "1098765", store.TorrServer{Name: "Same", URL: "http://localhost:8090"}); err != nil {
		t.Fatal(err)
	}
	res := editServer(t, h, home.ID, `{"tsName":"Home","tsUrl":"http://localhost:9090","tsEditUrl":"http://localhost:8090"}`, session)
	if strings.Contains(res, "tsForget") || strings.Contains(res, ":null") {
		t.Errorf("moving Home forgets the login Same still uses:\n%s", res)
	}
}

func TestAnEditNeedsAWebAddress(t *testing.T) {
	h, session, users := torrServers(t)
	home, _ := users.SaveTorrServer(context.Background(), "1098765", store.TorrServer{Name: "Home", URL: "http://localhost:8090"})
	res := editServer(t, h, home.ID, `{"tsName":"x","tsUrl":"nas:8090"}`, session)
	if !strings.Contains(res, `"tsFormError":"Enter the server's web address`) {
		t.Errorf("a bad address is not explained:\n%s", res)
	}
	if list, _ := users.TorrServers(context.Background(), "1098765"); len(list) != 1 || list[0] != home {
		t.Errorf("servers = %+v, want Home unchanged", list)
	}
}

// failingStore is a store whose servers cannot be saved.
type failingStore struct{ *store.Memory }

func (failingStore) SaveTorrServer(context.Context, string, store.TorrServer) (store.TorrServer, error) {
	return store.TorrServer{}, errors.New("firestore unavailable")
}

// The browser keeps a login only for a server that was saved, so a failed
// edit changes nothing in it and can be retried or cancelled.
func TestAFailedEditLeavesTheBrowsersLoginsAlone(t *testing.T) {
	cfg := newGoogle(t).config()
	users := store.NewMemory()
	cfg.Store = failingStore{users}
	h := web.New(cfg)
	session := signIn(t, h)
	home, _ := users.SaveTorrServer(context.Background(), "1098765", store.TorrServer{Name: "Home", URL: "http://localhost:8090"})
	res := editServer(t, h, home.ID, `{"tsName":"Home","tsUrl":"http://localhost:9090","tsEditUrl":"http://localhost:8090","tsSelected":"http://localhost:8090"}`, session)
	if !strings.Contains(res, "The server could not be saved. Please try again.") {
		t.Errorf("the failure is not explained:\n%s", res)
	}
	for _, change := range []string{"_tsSaved", "tsForget", "tsSelected", "tsAddOpen"} {
		if strings.Contains(res, change) {
			t.Errorf("a failed edit sends %s:\n%s", change, res)
		}
	}
}

// Another device moved the server meanwhile: this browser's login and pick
// are still at the address its page shows, and follow the edit from there.
func TestAnEditFromAStalePageMovesThisBrowsersLoginAndPick(t *testing.T) {
	h, session, users := torrServers(t)
	home, _ := users.SaveTorrServer(context.Background(), "1098765", store.TorrServer{Name: "Home", URL: "http://moved.example"})
	res := editServer(t, h, home.ID, `{"tsName":"Home","tsUrl":"http://new.example","tsEditUrl":"http://stale.example","tsSelected":"http://stale.example"}`, session)
	for _, want := range []string{`"tsForget":"http://stale.example"`, `"tsSelected":"http://new.example"`, "_tsRecheck"} {
		if !strings.Contains(res, want) {
			t.Errorf("the edit lacks %s:\n%s", want, res)
		}
	}
}

// A server removed in another tab is not brought back by saving its edit:
// the form says so and turns into Add server.
func TestEditingARemovedServerDoesNotBringItBack(t *testing.T) {
	h, session, users := torrServers(t)
	res := editServer(t, h, "gone", `{"tsName":"Home","tsUrl":"http://localhost:8090"}`, session)
	if !strings.Contains(res, "no longer in your list") || !strings.Contains(res, `"_tsEditID":""`) || strings.Contains(res, "_tsKept") || strings.Contains(res, "tsEditUrl") {
		t.Errorf("the edit does not say the server is gone, or drops the login kept for it:\n%s", res)
	}
	if list, _ := users.TorrServers(context.Background(), "1098765"); len(list) != 0 {
		t.Errorf("servers = %+v, want none", list)
	}
}

func TestEditingAServerNeedsASignedInUser(t *testing.T) {
	h, _, _ := torrServers(t)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/torrservers/a", strings.NewReader(`{"tsUrl":"http://x"}`)))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("PUT /api/torrservers/a signed out = %d, want 401", rec.Code)
	}
}
