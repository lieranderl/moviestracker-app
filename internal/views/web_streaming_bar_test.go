package views_test

import (
	"context"
	"html"
	"regexp"
	"strings"
	"testing"

	"github.com/a-h/templ"

	"github.com/lieranderl/moviestracker-app/internal/store"
	"github.com/lieranderl/moviestracker-app/internal/views"
)

var twoServers = []store.TorrentServer{
	{ID: "a", Name: "Home", URL: "http://localhost:7373", Engine: store.EngineSeedpipe},
	{ID: "b", Name: "TV box", URL: "https://tv.example:7374", Engine: store.EngineSeedpipe},
}

// tagOf is the opening tag of the element with id in out.
func tagOf(t *testing.T, out, id string) string {
	t.Helper()
	tag := regexp.MustCompile(`<[a-z]+[^>]*\sid="` + id + `"[^>]*>`).FindString(out)
	if tag == "" {
		t.Fatalf("page has no #%s", id)
	}
	return tag
}

// Once a server answers, the page opens on its torrents: a one-line bar
// names the server and its connection, and the servers and their connection
// details fold behind it. Once the last server is removed nothing is picked:
// the bar goes, whatever the server answered before, and the explanation shows.
func TestAConnectedStreamingPageOpensOnItsTorrents(t *testing.T) {
	out := html.UnescapeString(render(t, views.WebTorrentServerPage(testUser, twoServers)))

	bar := tagOf(t, out, "ts-bar")
	if !strings.Contains(bar, `data-show="$tsSelected && ($tsStatus.ok || $tsStatus.checking)"`) {
		t.Errorf("the bar does not show just while a picked server is checked or connected: %s", bar)
	}
	barBody := out[strings.Index(out, `id="ts-bar"`):]
	barBody, _, _ = strings.Cut(barBody, `id="ts-manage"`)
	for _, want := range []string{
		`data-show="$tsSelected === 'http://localhost:7373'"`, "Home",
		`data-show="$tsSelected === 'https://tv.example:7374'"`, "TV box",
		"Checking…", "Connected",
		`data-show="$tsStatus.ok && $tsStatus.outdated"`, "This seedpipe is out of date.", `href="https://github.com/lieranderl/seedpipe/releases/latest"`,
		`aria-controls="ts-manage"`, `data-attr:aria-expanded="($_tsManageOpen || $tsAddOpen) ? 'true' : 'false'"`,
		// Closing the servers closes the add form too, which also unfolds them.
		`const open = $_tsManageOpen || $tsAddOpen; $_tsManageOpen = !open; if (open) { $tsAddOpen = false }`,
	} {
		if !strings.Contains(barBody, want) {
			t.Errorf("the bar lacks %q", want)
		}
	}

	manage := tagOf(t, out, "ts-manage")
	if !strings.Contains(manage, `data-show="!$tsSelected || !($tsStatus.ok || $tsStatus.checking) || $_tsManageOpen || $tsAddOpen"`) {
		t.Errorf("the servers do not fold away just while one is connected: %s", manage)
	}
	order := []string{`id="ts-bar"`, `id="ts-manage"`, `id="ts-servers"`, `id="ts-status"`, `id="ts-torrents-box"`}
	at := -1
	for _, id := range order {
		i := strings.Index(out, id)
		if i < at {
			t.Errorf("page has %s out of order %q", id, order)
		}
		at = i
	}
	if !strings.Contains(out, "tsStatus: {checking: true,") {
		t.Error("with servers the page does not start by checking, so it opens on the server list")
	}
}

// Adding a server patches the bar, which matches its spans by their order. The
// span with the picked address comes first: after the names it would become
// the new server's name and write the address over it.
func TestTheBarNamesAServerAsSoonAsItIsAdded(t *testing.T) {
	for _, servers := range [][]store.TorrentServer{nil, twoServers[:1], twoServers} {
		out := html.UnescapeString(render(t, views.WebTorrentServerBar(servers)))
		_, spans, _ := strings.Cut(out, `<span class="font-semibold`)
		first := regexp.MustCompile(`<span[^>]*>`).FindString(spans)
		if !strings.Contains(first, `data-text="$tsSelected"`) {
			t.Errorf("with %d servers the bar does not start with the address: %s", len(servers), first)
		}
	}
}

// With no server there is nothing to check: the page opens as before,
// on the explanation and Add server.
func TestAPageWithoutServersOpensOnAddingOne(t *testing.T) {
	out := html.UnescapeString(render(t, views.WebTorrentServerPage(testUser, nil)))
	if !strings.Contains(out, "tsStatus: {checking: false,") {
		t.Error("a page with no server starts checking one")
	}
}

// The header's two add buttons sit together at its end.
func TestTheStreamingHeaderGroupsItsButtons(t *testing.T) {
	out := html.UnescapeString(render(t, views.WebTorrentServerPage(testUser, twoServers)))
	head := regexp.MustCompile(`(?s)<header class="flex[^"]*">.*?</header>`).FindString(out)
	group := regexp.MustCompile(`(?s)<div class="flex[^"]*">\s*<button[^>]*>.*?Add Torrents.*?Add server.*?</div>`).FindString(head)
	if group == "" {
		t.Errorf("the header's buttons are not grouped:\n%s", head)
	}
}

// A link to the connection details unfolds them, wherever they are folded.
func TestTheConnectionLinkUnfoldsTheServers(t *testing.T) {
	out := html.UnescapeString(render(t, views.WebTorrentServerPage(testUser, twoServers)))
	link := regexp.MustCompile(`<a href="#ts-status"[^>]*>`).FindString(out)
	if !strings.Contains(link, "$_tsManageOpen = true") {
		t.Errorf("the link to the connection details leaves them folded: %s", link)
	}
}

// A server's address is quoted as a JavaScript string wherever an
// expression names it, so an odd address cannot break out of it.
func TestTheBarQuotesServerAddresses(t *testing.T) {
	odd := []store.TorrentServer{{ID: "x", Name: "Odd", URL: "http://nas:7373/a'b", Engine: store.EngineSeedpipe}}
	out := render(t, views.WebTorrentServerPage(testUser, odd))
	if strings.Contains(html.UnescapeString(out), "=== 'http://nas:7373/a'b'") {
		t.Error("the bar puts an address into an expression unquoted")
	}
}

// The bar and the connection card show the connection with the same badges.
func TestTheBarAndTheConnectionCardShareTheirBadges(t *testing.T) {
	out := html.UnescapeString(render(t, views.WebTorrentServerPage(testUser, twoServers)))
	connected := regexp.MustCompile(`<span class="badge badge-success badge-soft gap-1.5"[^>]*>`).FindAllString(out, -1)
	hls := regexp.MustCompile(`<span class="badge badge-info badge-soft gap-1.5[^"]*"[^>]*>`).FindAllString(out, -1)
	if len(connected) != 2 || len(hls) != 2 || connected[0] != connected[1] {
		t.Errorf("the bar and the card draw the connection apart: %q %q", connected, hls)
	}
}

// Removing a server asks first: its bin opens a dialog naming it, and
// only the dialog's Remove deletes it.
func TestRemovingAServerAsksFirst(t *testing.T) {
	out := html.UnescapeString(render(t, views.WebTorrentServerPage(testUser, twoServers)))

	bin := regexp.MustCompile(`<button[^>]*aria-label="Remove Home"[^>]*>`).FindString(out)
	if strings.Contains(bin, "@delete") || !strings.Contains(bin, "$_tsRemoveID = 'a'; $_tsRemoveName = 'Home'; $_tsRemoveOpen = true") {
		t.Errorf("the bin removes the server at once or does not ask: %s", bin)
	}
	dialog := regexp.MustCompile(`(?s)<dialog id="ts-remove-modal".*?</dialog>`).FindString(out)
	for _, want := range []string{"Remove server?", `data-text="$_tsRemoveName"`, "Cancel",
		"@delete('/api/torrservers/' + $_tsRemoveID, {filterSignals: {include: /^tsSelected$/}}); $_tsRemoveOpen = false"} {
		if !strings.Contains(dialog, want) {
			t.Errorf("the removal dialog lacks %q", want)
		}
	}
}

// Removing a server and removing a torrent ask with the same dialog.
func TestBothRemovalsAskWithTheSameDialog(t *testing.T) {
	out := html.UnescapeString(render(t, views.WebTorrentServerPage(testUser, twoServers)))
	shape := func(id string) string {
		d := regexp.MustCompile(`(?s)<dialog id="` + id + `".*?</dialog>`).FindString(out)
		return regexp.MustCompile(`(?s)(id|aria-labelledby|data-effect|data-on:close|data-on:click|data-text)="[^"]*"|>[^<]*<`).ReplaceAllString(d, "")
	}
	if a, b := shape("ts-remove-modal"), shape("torr-confirm-modal"); a == "" || a != b {
		t.Errorf("the two removal dialogs differ:\n%s\n%s", a, b)
	}
}

// A torrent the user's seedpipe did not remove stays in the list, and the
// page's toast says why, as the self-hosted app's Streaming page does.
func TestATorrentThatCouldNotBeRemovedIsToldInTheToast(t *testing.T) {
	out := html.UnescapeString(render(t, views.WebTorrentServerPage(testUser, twoServers)))
	dialog := regexp.MustCompile(`(?s)<dialog id="torr-confirm-modal".*?</dialog>`).FindString(out)
	want := "tsRemoveTorrent($_list, $tsSelected, $confirmHash).then(removed => { if (!removed) { $toastError = true; $toast = 'seedpipe could not remove this torrent. Check that it is running.' } }); $confirmOpen = false"
	if !strings.Contains(dialog, want) {
		t.Errorf("the dialog does not tell about a torrent that stays; want %s in:\n%s", want, dialog)
	}
	if !strings.Contains(out, `data-text="$toast"`) {
		t.Error("the page has no toast to say so")
	}
}

// The page and the navbar link to it are called Streaming.
func TestTheWebStreamingPageNamesNoEngine(t *testing.T) {
	ctx := views.WithSite(context.Background(), views.Site{Cloud: true})
	out := html.UnescapeString(renderIn(t, ctx, views.WebTorrentServerPage(testUser, twoServers)))
	if !strings.Contains(out, "<title>Streaming") {
		t.Errorf("the page is not titled Streaming: %s", regexp.MustCompile(`<title>[^<]*</title>`).FindString(out))
	}
	if !regexp.MustCompile(`(?s)<h1[^>]*>.*?Streaming\s*</h1>`).MatchString(out) {
		t.Error("the page heading is not Streaming")
	}
	for _, link := range regexp.MustCompile(`(?s)<a href="/torrents"[^>]*>.*?</a>`).FindAllString(out, -1) {
		if !strings.Contains(link, "Streaming") || strings.Contains(link, ">TorrServer") {
			t.Errorf("a navbar link to the page is not Streaming: %s", link)
		}
	}
	for _, gone := range []string{"Add TorrServer", "Remove TorrServer?", "Your TorrServers", "Your own TorrServer"} {
		if strings.Contains(out, gone) {
			t.Errorf("the page still says %q", gone)
		}
	}
	for _, want := range []string{"Add server", "Remove server?"} {
		if !strings.Contains(out, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
}

// The navbar calls the page Streaming and its status is a torrent server's.
func TestTheNavbarNamesNoEngine(t *testing.T) {
	for name, ctx := range map[string]context.Context{
		"web app": views.WithSite(context.Background(), views.Site{Cloud: true, TorrentServerCheck: templ.Attributes{}}),
		"app":     views.WithSite(context.Background(), views.Site{TorrentServerCheck: templ.Attributes{}}),
	} {
		out := html.UnescapeString(renderIn(t, ctx, views.Navbar(testUser)))
		for _, want := range []string{"Streaming", "Torrent server is online", "Torrent server does not answer"} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: the navbar lacks %q", name, want)
			}
		}
		for _, engine := range []string{"TorrServer", "seedpipe"} {
			if strings.Contains(out, engine) {
				t.Errorf("%s: the navbar names %s", name, engine)
			}
		}
	}
}

// The navbar checks the picked server every minute. When it finds it started
// or stopped since this page last asked, the page asks again; the answer to
// that changes nothing it follows, so it cannot go round.
func TestTheStreamingPageFollowsAServerThatStartsOrStops(t *testing.T) {
	out := html.UnescapeString(render(t, views.WebTorrentServerPage(testUser, twoServers)))
	want := `data-effect="const nav = $_tsNav; @peek(() => { if (!$tsStatus.checking && (nav === 'online' && !$tsStatus.ok || nav === 'offline' && $tsStatus.ok)) tsCheck($_connectionCheck, $tsSelected) })"`
	if !strings.Contains(out, want) {
		t.Errorf("the page keeps an old answer of its server; want %s", want)
	}
	if status := tagOf(t, out, "ts-status"); !strings.Contains(status, "data-ref:_connection-check") {
		t.Errorf("there is no element to check the server again from: %s", status)
	}
}
