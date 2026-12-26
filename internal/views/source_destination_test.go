package views_test

import (
	"context"
	"html"
	"regexp"
	"strings"
	"testing"

	"github.com/lieranderl/moviestracker-app/internal/store"
	"github.com/lieranderl/moviestracker-app/internal/views"
)

// On the web app a release's send button names the server it goes to,
// following the selector; the full name is in its tooltip.
func TestTheSendButtonNamesTheSelectedServer(t *testing.T) {
	ctx := views.WithSite(context.Background(), views.Site{Cloud: true})
	out := html.UnescapeString(renderIn(t, ctx, views.TorrentResults(releases(), "seeders", "", false)))
	send := regexp.MustCompile(`(?s)<button[^>]*data-action="send".*?</button>`).FindString(out)
	for _, want := range []string{`data-attr:title=`, `data-attr:aria-label=`, `'Add to %s'.replace('%s', $_tsSelectedName)`, `data-text=`, "truncate"} {
		if !strings.Contains(send, want) {
			t.Errorf("send button lacks %q:\n%s", want, send)
		}
	}
	selector := html.UnescapeString(renderIn(t, ctx, views.WebSourceSelector([]store.TorrentServer{{Name: "Living room", URL: "http://tv:7373", Engine: store.EngineSeedpipe}, {Name: "Home", URL: "http://nas:7373", Engine: store.EngineSeedpipe}})))
	if !strings.Contains(selector, `data-server-names="{"http://nas:7373":"Home","http://tv:7373":"Living room"}"`) || !strings.Contains(selector, "$_tsSelectedName = JSON.parse(el.dataset.serverNames)[$tsSelected] || ''") {
		t.Errorf("selector does not keep the selected server's name:\n%s", selector)
	}
}

// The local app has one engine: its button keeps the plain label.
func TestTheLocalSendButtonSaysTorrentServer(t *testing.T) {
	out := render(t, views.TorrentResults(releases(), "seeders", "", false))
	if strings.Contains(out, "_tsSelectedName") || !strings.Contains(out, `aria-label="Send to torrent server"`) {
		t.Error("the local app's send button should say torrent server, with an accessible name")
	}
}
