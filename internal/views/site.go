package views

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/a-h/templ"

	"github.com/lieranderl/moviestracker-app/static"
)

// Site is which app a page belongs to: the local app (the zero value) or
// the cloud web app, whose visitors sign in with Google and use their own
// torrent server from the browser.
type Site struct {
	Cloud bool
	// BaseURL is where visitors reach the web app (https://…, no trailing
	// slash), for its pages' canonical addresses; empty has none.
	BaseURL string
	// SignIn is where the web app's navbar leads to sign in, and from there
	// back to the page it is on.
	SignIn string
	// TorrentServerCheck are the Datastar attributes, from the site's adapter,
	// by which the navbar's torrent server status learns whether it answers:
	// they set $_tsNav to "online", "offline" or "none". Nil shows none.
	TorrentServerCheck templ.Attributer
	// RecentTorrents are the Datastar attributes, from the site's adapter,
	// that list the torrents last added to the torrent server into home's first row
	// (RecentTorrentsSlot). Nil leaves the row out.
	RecentTorrents templ.Attributer
}

type siteKey struct{}

// WithSite marks ctx's pages as site's.
func WithSite(ctx context.Context, site Site) context.Context {
	return context.WithValue(ctx, siteKey{}, site)
}

func siteOf(ctx context.Context) Site {
	site, _ := ctx.Value(siteKey{}).(Site)
	return site
}

// IsCloud reports whether the request is for the hosted web app.
func IsCloud(ctx context.Context) bool { return siteOf(ctx).Cloud }

// pageScripts are a page's module scripts. Every web app page loads
// torrent-server.js: its navbar checks the visitor's torrent server from the browser.
func pageScripts(ctx context.Context, scripts []string) []string {
	if !siteOf(ctx).Cloud || slices.Contains(scripts, torrentServerScript) {
		return scripts
	}
	return append([]string{torrentServerScript}, scripts...)
}

const torrentServerScript = "/static/torrent-server.js"

// asset is path (/static/…) with its file's version, so a new build's
// stylesheet and scripts are never taken from a browser's cache.
func asset(path string) string {
	if name, ok := strings.CutPrefix(path, "/static/"); ok {
		return static.URL(name)
	}
	return path
}

func titleScripts(ctx context.Context) []string {
	if siteOf(ctx).Cloud {
		return []string{"/static/torrent-server.js"}
	}
	return nil
}

// cloudLinks are the web app's signed-in destinations.
var cloudLinks = []navLink{
	{Href: "/", Label: "Home", Icon: "house"},
	{Href: "/search", Label: "Search", Icon: "search"},
	{Href: "/favorites", Label: "My lists", Icon: "library"},
	{Href: "/torrents", Label: "Streaming", Icon: "server"},
}

// navLinks are the navbar's destinations on ctx's site.
func navLinks(ctx context.Context) []navLink {
	if siteOf(ctx).Cloud {
		return cloudLinks
	}
	return appLinks
}

// homeHref is where the brand leads a signed-in user; signInHref is where
// signed-out visitors sign in, and signInFromHereHref the same, to come back
// to this page where the site can.
func homeHref(ctx context.Context) string {
	if siteOf(ctx).Cloud {
		return "/"
	}
	return "/movies"
}

func signInHref(ctx context.Context) string {
	if siteOf(ctx).Cloud {
		return "/"
	}
	return "/login"
}

func signInFromHereHref(ctx context.Context) string {
	return cmp.Or(siteOf(ctx).SignIn, signInHref(ctx))
}
