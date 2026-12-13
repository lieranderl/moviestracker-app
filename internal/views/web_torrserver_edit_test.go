package views_test

import (
	"html"
	"regexp"
	"strings"
	"testing"

	"github.com/lieranderl/moviestracker-app/internal/store"
	"github.com/lieranderl/moviestracker-app/internal/views"
)

// Each server's pencil opens the add form on it: its name, address and
// engine, and the username this browser keeps, never its password or token.
func TestAServersPencilOpensTheFormOnIt(t *testing.T) {
	servers := []store.TorrServer{{ID: "a", Name: "Ann's", URL: "http://localhost:7373", Engine: store.EngineSeedpipe}}
	out := html.UnescapeString(render(t, views.WebTorrServerPage(testUser, servers, nil)))
	pencil := regexp.MustCompile(`<button[^>]*aria-label="Edit Ann's"[^>]*>`).FindString(out)
	for _, want := range []string{
		"$_tsEditID = 'a'", "$tsEditUrl = 'http://localhost:7373'", "$tsUrl = 'http://localhost:7373'", `$tsName = 'Ann\'s'`, "$tsEngine = 'seedpipe'",
		"tsKept(", "$_tsPass = ''", "$_tsToken = ''", "$tsFormError = ''", "$tsAddOpen = true",
	} {
		if !strings.Contains(pencil, want) {
			t.Errorf("the pencil lacks %q: %s", want, pencil)
		}
	}
}

// One form adds and edits: an edit is sent to its server, without login or
// token, and keeps the engine.
func TestTheServerFormAlsoEdits(t *testing.T) {
	out := html.UnescapeString(render(t, views.WebTorrServerPage(testUser, twoServers, nil)))
	form := regexp.MustCompile(`(?s)<form[^>]*data-show="\$tsAddOpen".*?</form>`).FindString(out)
	for _, want := range []string{
		"$_tsEditID ? @put('/api/torrservers/' + $_tsEditID, {filterSignals: {include: /^ts(Name|Url|EditUrl|Selected)$/}, retryMaxCount: 0})",
		"@post('/api/torrservers', ", "Edit server", `<fieldset class="fieldset" data-show="!$_tsEditID">`,
		"$_tsKept && $_tsUser.trim() === $_tsKeptUser ? 'A password is saved — leave empty to keep it", "A token is saved — leave empty to keep it",
	} {
		if !strings.Contains(form, want) {
			t.Errorf("the form lacks %q", want)
		}
	}
	if !strings.Contains(out, "if ($_tsSaved) { tsEditLogin($tsEditUrl, $_tsSaved, $tsEngine, {user: $_tsUser, pass: $_tsPass, token: $_tsToken})") {
		t.Error("the browser does not keep the login of a saved server")
	}
	if !strings.Contains(tagOf(t, out, "ts-status"), "$_tsRecheck") {
		t.Error("a changed login does not check the server again")
	}
}

// The browser keeps the login from the form once the server answers, so
// until then nothing can change the form: not Cancel, another pencil or
// Add server. A lost connection is told, not retried behind the lock.
func TestASaveLocksTheServersUntilItIsAnswered(t *testing.T) {
	out := html.UnescapeString(render(t, views.WebTorrServerPage(testUser, twoServers, nil)))
	if manage := tagOf(t, out, "ts-manage"); !strings.Contains(manage, `data-attr:inert="$_tsSaving"`) {
		t.Errorf("the servers and the form can change during a save: %s", manage)
	}
	form := regexp.MustCompile(`<form[^>]*data-show="\$tsAddOpen"[^>]*>`).FindString(out)
	for _, want := range []string{"data-indicator:_ts-saving", "evt.detail.el === el", "'retries-failed'", "The server could not be saved. Please try again."} {
		if !strings.Contains(form, want) {
			t.Errorf("the form lacks %q: %s", want, form)
		}
	}
	if strings.Count(form, "retryMaxCount: 0") != 2 {
		t.Errorf("a save is retried: %s", form)
	}
	if add := regexp.MustCompile(`<button[^>]*const adding[^>]*>`).FindString(out); !strings.Contains(add, `data-attr:disabled="$_tsSaving"`) {
		t.Errorf("Add server can empty the form during a save: %s", add)
	}
}

// Leaving an edit empties the form, so the next Add server starts afresh.
func TestAddServerAfterAnEditStartsAfresh(t *testing.T) {
	out := html.UnescapeString(render(t, views.WebTorrServerPage(testUser, twoServers, nil)))
	head := regexp.MustCompile(`(?s)<header class="flex[^"]*">.*?</header>`).FindString(out)
	if !strings.Contains(head, "if ($tsEditUrl) { $_tsEditID = ''") {
		t.Errorf("Add server goes on with the edit:\n%s", head)
	}
	if strings.Contains(out, "Remove it and add it again") {
		t.Error("the page still asks to remove a server to change its login")
	}
}
