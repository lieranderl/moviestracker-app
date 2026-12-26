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

// torrentServers is a signed-in session in an app keeping users' data in users.
func torrentServers(t *testing.T) (h http.Handler, session *httptest.ResponseRecorder, users *store.Memory) {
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
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		path, body = path+sep+"datastar="+url.QueryEscape(signals), nil
	}
	req := httptest.NewRequest(method, path, body)
	req.Header.Set("Datastar-Request", "true")
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(sessionCookie(session))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestTheStreamingPageListsTheUsersServers(t *testing.T) {
	h, session, users := torrentServers(t)
	if _, err := users.SaveTorrentServer(context.Background(), "1098765", store.TorrentServer{Name: "Home", URL: "http://localhost:7373", Engine: store.EngineSeedpipe}); err != nil {
		t.Fatal(err)
	}
	page := getWith(t, h, "/torrents", session)
	body := page.Body.String()
	if page.Code != http.StatusOK || !strings.Contains(body, "http://localhost:7373") || !strings.Contains(body, "Home") {
		t.Fatalf("GET /torrents = %d, want Ann's Home server listed", page.Code)
	}
	if !strings.Contains(body, `src="/static/torrent-server.js?v=`) {
		t.Error("the Streaming page does not load the browser's client")
	}
	if !strings.Contains(getWith(t, h, "/", session).Body.String(), `href="/torrents"`) {
		t.Error("the navbar does not link to the Streaming page")
	}
}

func TestAUserCanAddALinkOrTorrentFileFromTheBrowser(t *testing.T) {
	h, session, _ := torrentServers(t)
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

func TestAUserAddsAServer(t *testing.T) {
	h, session, users := torrentServers(t)
	res := sendSignals(t, h, http.MethodPost, "/api/torrservers", `{"tsName":"NAS","tsUrl":" https://nas.example:7374/ "}`, session)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "https://nas.example:7374") {
		t.Fatalf("adding NAS = %d, want the list patched with it:\n%s", res.Code, res.Body)
	}
	list, _ := users.TorrentServers(context.Background(), "1098765")
	if len(list) != 1 || list[0].Name != "NAS" || list[0].URL != "https://nas.example:7374" {
		t.Errorf("Ann's servers = %+v, want NAS at https://nas.example:7374", list)
	}
}

func TestAServerAddressMustBeAWebAddress(t *testing.T) {
	h, session, users := torrentServers(t)
	res := sendSignals(t, h, http.MethodPost, "/api/torrservers", `{"tsName":"x","tsUrl":"nas:7373"}`, session)
	if !strings.Contains(res.Body.String(), "tsFormError") {
		t.Errorf("adding nas:7373 = %q, want an error for the form", res.Body.String())
	}
	if list, _ := users.TorrentServers(context.Background(), "1098765"); len(list) != 0 {
		t.Errorf("servers = %+v, want none", list)
	}
}

func TestAUserRemovesAServer(t *testing.T) {
	h, session, users := torrentServers(t)
	home, _ := users.SaveTorrentServer(context.Background(), "1098765", store.TorrentServer{Name: "Home", URL: "http://localhost:7373", Engine: store.EngineSeedpipe})
	res := sendSignals(t, h, http.MethodDelete, "/api/torrservers/"+home.ID, `{}`, session)
	if res.Code != http.StatusOK || strings.Contains(res.Body.String(), `value="http://localhost:7373"`) {
		t.Errorf("removing Home = %d, want the list patched without it", res.Code)
	}
	if list, _ := users.TorrentServers(context.Background(), "1098765"); len(list) != 0 {
		t.Errorf("servers after removing = %+v, want none", list)
	}
}

func TestServersNeedASignedInUser(t *testing.T) {
	h, _, _ := torrentServers(t)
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

func TestRemovingThePickedServerPicksAnotherAndForgetsItsToken(t *testing.T) {
	h, session, users := torrentServers(t)
	ctx := context.Background()
	home, _ := users.SaveTorrentServer(ctx, "1098765", store.TorrentServer{Name: "Home", URL: "http://localhost:7373", Engine: store.EngineSeedpipe})
	if _, err := users.SaveTorrentServer(ctx, "1098765", store.TorrentServer{Name: "NAS", URL: "https://nas.example:7374", Engine: store.EngineSeedpipe}); err != nil {
		t.Fatal(err)
	}
	res := sendSignals(t, h, http.MethodDelete, "/api/torrservers/"+home.ID, `{"tsSelected":"http://localhost:7373"}`, session).Body.String()
	if !strings.Contains(res, `"tsForget":"http://localhost:7373"`) {
		t.Errorf("removing Home does not tell the browser to forget its token:\n%s", res)
	}
	if !strings.Contains(res, `"tsSelected":"https://nas.example:7374"`) {
		t.Errorf("removing the picked Home does not pick NAS:\n%s", res)
	}
}

// Tokens and the pick are kept by address: they go only with the last server
// there that can be streamed from.
func TestRemovingADuplicateServerKeepsTheTokenAndThePickOfTheOther(t *testing.T) {
	const address = "http://localhost:7373"
	for name, tc := range map[string]struct {
		removed, left string // engines
		kept          bool
	}{
		"added twice":                         {store.EngineSeedpipe, store.EngineSeedpipe, true},
		"an old TorrServer entry goes":        {"", store.EngineSeedpipe, true},
		"only the old TorrServer entry stays": {store.EngineSeedpipe, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			h, session, users := torrentServers(t)
			ctx := context.Background()
			var ids []string
			for _, engine := range []string{store.EngineSeedpipe, tc.left, tc.removed} {
				url := address
				if len(ids) == 0 {
					url = "https://nas.example:7374" // listed first, so a new pick would be this one
				}
				s, err := users.SaveTorrentServer(ctx, "1098765", store.TorrentServer{Name: "Home", URL: url, Engine: engine})
				if err != nil {
					t.Fatal(err)
				}
				ids = append(ids, s.ID)
			}
			res := sendSignals(t, h, http.MethodDelete, "/api/torrservers/"+ids[2], `{"tsSelected":"`+address+`"}`, session).Body.String()
			forgets, repicks := strings.Contains(res, "tsForget"), strings.Contains(res, `"tsSelected":`)
			if forgets == tc.kept || repicks == tc.kept {
				t.Errorf("the token is forgotten: %v, the pick moves: %v, want both %v:\n%s", forgets, repicks, !tc.kept, res)
			}
		})
	}
}

func TestRemovingAServerThatIsNotPickedKeepsThePick(t *testing.T) {
	h, session, users := torrentServers(t)
	ctx := context.Background()
	home, _ := users.SaveTorrentServer(ctx, "1098765", store.TorrentServer{Name: "Home", URL: "http://localhost:7373", Engine: store.EngineSeedpipe})
	res := sendSignals(t, h, http.MethodDelete, "/api/torrservers/"+home.ID, `{"tsSelected":"https://other.example"}`, session).Body.String()
	if strings.Contains(res, `"tsSelected"`) {
		t.Errorf("removing Home changed the pick, which was another server:\n%s", res)
	}
}

func TestBrowserBatchesReportPartialProgressWithTheAppAlert(t *testing.T) {
	h, session, _ := torrentServers(t)
	res := postPlayer(t, h, "/api/ts/add-result", `{"added":2,"refused":["invalid.txt"],"failed":["failed.torrent"]}`, session)
	for _, want := range []string{`id="torr-alert-container"`, `id="torr-add-result"`, "Added to seedpipe: 2 torrents.", "invalid.txt", "seedpipe could not add: failed.torrent."} {
		if !strings.Contains(res.Body.String(), want) {
			t.Errorf("batch result lacks %q: %s", want, res.Body)
		}
	}
}

// The torrents page moved from /torrserver; old links keep their query.
func TestTheOldTorrentServerAddressLeadsToTheTorrentsPage(t *testing.T) {
	h, _, _ := torrentServers(t)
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
	h, session, users := torrentServers(t)
	ctx := context.Background()
	pipe, _ := users.SaveTorrentServer(ctx, "1098765", store.TorrentServer{Name: "Pipe", URL: "http://localhost:7373", Engine: store.EngineSeedpipe})
	res := editServer(t, h, pipe.ID, `{"tsName":"NAS","tsUrl":" https://nas.example:7373/ ","tsEditUrl":"http://localhost:7373","tsSelected":"http://localhost:7373"}`, session)
	list, _ := users.TorrentServers(ctx, "1098765")
	if len(list) != 1 || list[0].ID != pipe.ID || list[0].Name != "NAS" || list[0].URL != "https://nas.example:7373" || list[0].Engine != store.EngineSeedpipe {
		t.Fatalf("servers = %+v, want the same seedpipe as NAS at https://nas.example:7373", list)
	}
	// The token is kept at the new address before anything checks it there.
	if kept, picked := strings.Index(res, `"_tsSaved":"https://nas.example:7373"`), strings.Index(res, `"tsSelected"`); kept < 0 || kept > picked {
		t.Errorf("the token does not move before the pick:\n%s", res)
	}
	for _, want := range []string{
		`id="ts-servers"`, `id="ts-bar"`, // the bar names the picked server
		`"tsForget":"http://localhost:7373"`, `"tsSelected":"https://nas.example:7373"`,
		`"tsAddOpen":false`, `"_tsEditID":""`, `"_tsToken":""`,
	} {
		if !strings.Contains(res, want) {
			t.Errorf("the edit lacks %q:\n%s", want, res)
		}
	}
}

// Only the browser knows the token, so an edit that keeps the address must
// not forget it, and checks the server again with it.
func TestEditingThePickedServersTokenChecksItAgain(t *testing.T) {
	h, session, users := torrentServers(t)
	home, _ := users.SaveTorrentServer(context.Background(), "1098765", store.TorrentServer{Name: "Home", URL: "http://localhost:7373", Engine: store.EngineSeedpipe})
	res := editServer(t, h, home.ID, `{"tsName":"Home","tsUrl":"http://localhost:7373","tsEditUrl":"http://localhost:7373","tsSelected":"http://localhost:7373"}`, session)
	if strings.Contains(res, "tsForget") {
		t.Errorf("an edit that keeps the address forgets the token:\n%s", res)
	}
	if !strings.Contains(res, `"_tsRecheck":`) {
		t.Errorf("the picked server is not checked again:\n%s", res)
	}
}

func TestEditingAServerThatIsNotPickedKeepsThePick(t *testing.T) {
	h, session, users := torrentServers(t)
	home, _ := users.SaveTorrentServer(context.Background(), "1098765", store.TorrentServer{Name: "Home", URL: "http://localhost:7373", Engine: store.EngineSeedpipe})
	res := editServer(t, h, home.ID, `{"tsName":"Home","tsUrl":"http://localhost:9090","tsEditUrl":"http://localhost:7373","tsSelected":"https://other.example"}`, session)
	if strings.Contains(res, `"tsSelected"`) || strings.Contains(res, "_tsRecheck") {
		t.Errorf("editing Home touches the pick, which is another server:\n%s", res)
	}
}

// Tokens are kept by address: one another server still uses stays.
func TestMovingAServerKeepsATokenAnotherServerUses(t *testing.T) {
	h, session, users := torrentServers(t)
	ctx := context.Background()
	home, _ := users.SaveTorrentServer(ctx, "1098765", store.TorrentServer{Name: "Home", URL: "http://localhost:7373", Engine: store.EngineSeedpipe})
	if _, err := users.SaveTorrentServer(ctx, "1098765", store.TorrentServer{Name: "Same", URL: "http://localhost:7373", Engine: store.EngineSeedpipe}); err != nil {
		t.Fatal(err)
	}
	res := editServer(t, h, home.ID, `{"tsName":"Home","tsUrl":"http://localhost:9090","tsEditUrl":"http://localhost:7373"}`, session)
	if strings.Contains(res, "tsForget") {
		t.Errorf("moving Home forgets the token Same still uses:\n%s", res)
	}
}

func TestAnEditNeedsAWebAddress(t *testing.T) {
	h, session, users := torrentServers(t)
	home, _ := users.SaveTorrentServer(context.Background(), "1098765", store.TorrentServer{Name: "Home", URL: "http://localhost:7373", Engine: store.EngineSeedpipe})
	res := editServer(t, h, home.ID, `{"tsName":"x","tsUrl":"nas:7373"}`, session)
	if !strings.Contains(res, `"tsFormError":"Enter the server's web address`) {
		t.Errorf("a bad address is not explained:\n%s", res)
	}
	if list, _ := users.TorrentServers(context.Background(), "1098765"); len(list) != 1 || list[0] != home {
		t.Errorf("servers = %+v, want Home unchanged", list)
	}
}

// failingStore is a store whose servers cannot be saved.
type failingStore struct{ *store.Memory }

func (failingStore) SaveTorrentServer(context.Context, string, store.TorrentServer) (store.TorrentServer, error) {
	return store.TorrentServer{}, errors.New("firestore unavailable")
}

// unreadableServers is a store whose servers cannot be read.
type unreadableServers struct{ *store.Memory }

func (unreadableServers) TorrentServers(context.Context, string) ([]store.TorrentServer, error) {
	return nil, errors.New("firestore unavailable")
}

// Someone whose servers could not be read is not told they have none, and
// this browser goes on with the one it had picked.
func TestStreamingSaysWhenTheServersCannotBeRead(t *testing.T) {
	cfg := newGoogle(t).config()
	cfg.Store = unreadableServers{store.NewMemory()}
	h := web.New(cfg)
	res := getWith(t, h, "/torrents", signIn(t, h))
	page := html.UnescapeString(res.Body.String())
	if res.Code != http.StatusServiceUnavailable {
		t.Errorf("GET /torrents = %d, want 503", res.Code)
	}
	for _, want := range []string{"Streaming</h1>", "Your servers could not be loaded. Please try again.", `<a href="" class="btn`} {
		if !strings.Contains(strings.Join(strings.Fields(page), " "), want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	for _, not := range []string{"No server yet", "Add server", "localStorage.setItem('mt-ts-selected'"} {
		if strings.Contains(page, not) {
			t.Errorf("the page has %q, as if there were no servers", not)
		}
	}
}

// The browser keeps a token only for a server that was saved, so a failed
// edit changes nothing in it and can be retried or cancelled.
func TestAFailedEditLeavesTheBrowsersTokensAlone(t *testing.T) {
	cfg := newGoogle(t).config()
	users := store.NewMemory()
	cfg.Store = failingStore{users}
	h := web.New(cfg)
	session := signIn(t, h)
	home, _ := users.SaveTorrentServer(context.Background(), "1098765", store.TorrentServer{Name: "Home", URL: "http://localhost:7373", Engine: store.EngineSeedpipe})
	res := editServer(t, h, home.ID, `{"tsName":"Home","tsUrl":"http://localhost:9090","tsEditUrl":"http://localhost:7373","tsSelected":"http://localhost:7373"}`, session)
	if !strings.Contains(res, "The server could not be saved. Please try again.") {
		t.Errorf("the failure is not explained:\n%s", res)
	}
	for _, change := range []string{"_tsSaved", "tsForget", "tsSelected", "tsAddOpen"} {
		if strings.Contains(res, change) {
			t.Errorf("a failed edit sends %s:\n%s", change, res)
		}
	}
}

// Another device moved the server meanwhile: this browser's token and pick
// are still at the address its page shows, and follow the edit from there.
func TestAnEditFromAStalePageMovesThisBrowsersTokenAndPick(t *testing.T) {
	h, session, users := torrentServers(t)
	home, _ := users.SaveTorrentServer(context.Background(), "1098765", store.TorrentServer{Name: "Home", URL: "http://moved.example", Engine: store.EngineSeedpipe})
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
	h, session, users := torrentServers(t)
	res := editServer(t, h, "gone", `{"tsName":"Home","tsUrl":"http://localhost:7373"}`, session)
	if !strings.Contains(res, "no longer in your list") || !strings.Contains(res, `"_tsEditID":""`) || strings.Contains(res, "_tsKept") || strings.Contains(res, "tsEditUrl") {
		t.Errorf("the edit does not say the server is gone, or drops the token kept for it:\n%s", res)
	}
	if list, _ := users.TorrentServers(context.Background(), "1098765"); len(list) != 0 {
		t.Errorf("servers = %+v, want none", list)
	}
}

func TestEditingAServerNeedsASignedInUser(t *testing.T) {
	h, _, _ := torrentServers(t)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/torrservers/a", strings.NewReader(`{"tsUrl":"http://x"}`)))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("PUT /api/torrservers/a signed out = %d, want 401", rec.Code)
	}
}
