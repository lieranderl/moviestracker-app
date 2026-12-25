package views_test

import (
	"html"
	"regexp"
	"strings"
	"testing"

	"github.com/lieranderl/moviestracker-app/internal/store"
	"github.com/lieranderl/moviestracker-app/internal/views"
)

// Each server's pencil opens the add form on it: its name and
// address, never the token this browser keeps.
func TestAServersPencilOpensTheFormOnIt(t *testing.T) {
	servers := []store.TorrentServer{{ID: "a", Name: "Ann's", URL: "http://localhost:7373", Engine: store.EngineSeedpipe}}
	out := html.UnescapeString(render(t, views.WebTorrentServerPage(testUser, servers)))
	pencil := regexp.MustCompile(`<button[^>]*aria-label="Edit Ann's"[^>]*>`).FindString(out)
	for _, want := range []string{
		"$_tsEditID = 'a'", "$tsEditUrl = 'http://localhost:7373'", "$tsUrl = 'http://localhost:7373'", `$tsName = 'Ann\'s'`,
		"tsKept(", "$_tsToken = ''", "$tsFormError = ''", "$tsAddOpen = true",
	} {
		if !strings.Contains(pencil, want) {
			t.Errorf("the pencil lacks %q: %s", want, pencil)
		}
	}
}

// One form adds and edits: an edit is sent to its server, without its
// token.
func TestTheServerFormAlsoEdits(t *testing.T) {
	out := html.UnescapeString(render(t, views.WebTorrentServerPage(testUser, twoServers)))
	form := regexp.MustCompile(`(?s)<form[^>]*data-show="\$tsAddOpen".*?</form>`).FindString(out)
	for _, want := range []string{
		"$_tsEditID ? @put('/api/torrservers/' + $_tsEditID, {filterSignals: {include: /^ts(Name|Url|EditUrl|Selected)$/}, retryMaxCount: 0})",
		"@post('/api/torrservers', ", "Edit server",
		"A token is saved — leave empty to keep it",
	} {
		if !strings.Contains(form, want) {
			t.Errorf("the form lacks %q", want)
		}
	}
	if !strings.Contains(out, "if ($_tsSaved) { tsEditToken($tsEditUrl, $_tsSaved, $_tsToken)") {
		t.Error("the browser does not keep the token of a saved server")
	}
	if !strings.Contains(tagOf(t, out, "ts-status"), "$_tsRecheck") {
		t.Error("a changed token does not check the server again")
	}
}

// The browser keeps the token from the form once the server answers, so
// until then nothing can change the form: not Cancel, another pencil or
// Add server. A lost connection is told, not retried behind the lock.
func TestASaveLocksTheServersUntilItIsAnswered(t *testing.T) {
	out := html.UnescapeString(render(t, views.WebTorrentServerPage(testUser, twoServers)))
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
	out := html.UnescapeString(render(t, views.WebTorrentServerPage(testUser, twoServers)))
	head := regexp.MustCompile(`(?s)<header class="flex[^"]*">.*?</header>`).FindString(out)
	if !strings.Contains(head, "if ($tsEditUrl) { $_tsEditID = ''") {
		t.Errorf("Add server goes on with the edit:\n%s", head)
	}
	if strings.Contains(out, "Remove it and add it again") {
		t.Error("the page still asks to remove a server to change its token")
	}
}

// A seedpipe on another device is reached by a name, for which it wants a
// token: the guide says so first, and the page when it was started without.
func TestAPersonLearnsThatSeedpipeOnAnotherDeviceNeedsAToken(t *testing.T) {
	out := html.UnescapeString(render(t, views.WebTorrentServerPage(testUser, nil)))
	for _, want := range []string{
		`data-show="$tsStatus.problem === "host""`,
		"To use seedpipe under this address, start it with --token, then edit the server to enter that token.",
		"seedpipe on another device needs a token: start it there with --token too, and enter the same token here.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the Streaming page lacks %q", want)
		}
	}
}

// Safari blocks http://localhost from an HTTPS page (WebKit bug 171934), and
// the browser says only that nothing answered.
func TestASafariUserLearnsWhySeedpipeOnThisComputerDoesNotAnswer(t *testing.T) {
	out := html.UnescapeString(render(t, views.WebTorrentServerPage(testUser, nil)))
	guide, status, _ := strings.Cut(out, `id="ts-status"`)
	for where, text := range map[string]string{"the guide": guide, "the connection": status} {
		if !strings.Contains(text, "Safari does not let this site reach http://localhost: use Chrome, Edge or Firefox, or a trusted HTTPS address of seedpipe.") {
			t.Errorf("%s does not say that Safari cannot reach http://localhost", where)
		}
	}
}

// seedpipe's Docker image and Android TV app have no HLS worker, so there
// GStreamer and --web-hls change nothing.
func TestAPersonLearnsWhereSeedpipeCannotConvertMKV(t *testing.T) {
	out := html.UnescapeString(render(t, views.WebTorrentServerPage(testUser, nil)))
	const text = "seedpipe's Docker image and its Android TV app cannot convert MKV files for browsers: that needs seedpipe installed on macOS, Windows or Linux."
	guide, status, _ := strings.Cut(out, `id="ts-status"`)
	if at := strings.Index(guide, text); at < 0 || at > strings.Index(guide, "brew install gstreamer") {
		t.Error("the guide does not say so before it has GStreamer installed")
	}
	if off := regexp.MustCompile(`(?s)<p[^>]*data-show="\$tsStatus.hlsKnown && !\$tsStatus.hls">.*?</p>`).FindString(status); !strings.Contains(off, text) {
		t.Errorf("a connected server without HLS does not say so: %s", off)
	}
}
