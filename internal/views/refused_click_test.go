package views_test

import (
	"context"
	"html"
	"regexp"
	"strings"
	"testing"

	"github.com/a-h/templ"
	"github.com/lieranderl/moviestracker-app/internal/views"
)

// Once the session has ended, or while it cannot be checked, every request
// is answered with a 401, which Datastar drops: the page itself says that a
// click did nothing.
func TestAClickThatNeedsASignInIsNotLostWithoutAWord(t *testing.T) {
	for app, cloud := range map[string]bool{"app": false, "web app": true} {
		ctx := views.WithSite(context.Background(), views.Site{Cloud: cloud})
		told := regexp.MustCompile(`(?s)<div popover="manual"[^>]*data-on:datastar-fetch="([^"]*)"`)
		says := html.UnescapeString(match(told, renderRaw(t, views.WithSignedIn(ctx), views.Layout("Dune"))))
		for _, want := range []string{
			`evt.detail.type === 'error' && evt.detail.argsRaw.status === '401'`,
			`$_quickToast = 'That did not work. Reload the page and try again.'`,
			`$_quickError = true`, `$_quickUndo = ''`, `$_quickID = Date.now()`,
			// What the user pressed, not what the page asks for by itself.
			`evt.detail.el.matches('button, input, select, form:not([data-on\\:ts-added]), [data-asks-on-click]')`,
			// A control with a message of its own is left to it. The toast's
			// Undo has none but the toast.
			`[null, el].includes(evt.detail.el.closest('[data-on\\:datastar-fetch]'))`,
		} {
			if !strings.Contains(says, want) {
				t.Errorf("%s: the toast of a signed-in page lacks %s:\n%s", app, want, says)
			}
		}
		if out := renderRaw(t, ctx, views.Layout("Dune")); told.MatchString(out) {
			t.Errorf("%s: a signed-out page, where nothing is refused by surprise, has the toast", app)
		}
	}
}

// renderRaw is c as it is sent in ctx, its attributes still escaped.
func renderRaw(t *testing.T, ctx context.Context, c templ.Component) string {
	t.Helper()
	var sb strings.Builder
	if err := c.Render(ctx, &sb); err != nil {
		t.Fatalf("render failed: %v", err)
	}
	return sb.String()
}

func match(re *regexp.Regexp, s string) string {
	if m := re.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return ""
}

// The clicks these pages take for the buttons and links inside.
func TestSendingAReleaseAndPickingASeasonAreClicksToo(t *testing.T) {
	pages := allPages()
	for _, c := range []struct{ page, inside, event string }{
		{"movie", `id="torrent-results"`, "click"},
		{"tv", `data-season="1"`, "click"},
		{"movie", `data-bind="qual"`, "change"},
	} {
		before, _, ok := strings.Cut(render(t, pages[c.page]), c.inside)
		taker := regexp.MustCompile(`<[^<]*data-on:`+c.event+`=[^<]*`).FindAllString(before, -1)
		if !ok || len(taker) == 0 || !strings.Contains(taker[len(taker)-1], "data-asks-on-click") {
			t.Errorf("%s: a %s of %s that is refused says nothing", c.page, c.event, c.inside)
		}
	}
}

// What a page asks for by itself comes from other elements than the toast
// speaks for, or an ended session would raise it again and again.
func TestNoControlAsksForAnythingByItself(t *testing.T) {
	control := regexp.MustCompile(`<(?:button|input|select|form)\b(?:[^>"]|"[^"]*")*>|<[a-z]+\b(?:[^>"]|"[^"]*")*\bdata-asks-on-click\b(?:[^>"]|"[^"]*")*>`)
	byItself := regexp.MustCompile(`data-(?:init|effect|on-interval|on-intersect|on-signal-patch)[\w.]*="[^"]*@(?:get|post|put|delete)\(`)
	pages := allPages()
	pages["web streaming"] = views.WebTorrentServerPage(testUser, nil)
	for name, page := range pages {
		for _, cloud := range []bool{false, true} {
			out := renderRaw(t, views.WithSignedIn(views.WithSite(context.Background(), views.Site{Cloud: cloud})), page)
			for _, tag := range control.FindAllString(out, -1) {
				if byItself.MatchString(html.UnescapeString(tag)) {
					t.Errorf("%s (web: %t): a control asks for something no one pressed it for: %s", name, cloud, tag)
				}
			}
		}
	}
}
