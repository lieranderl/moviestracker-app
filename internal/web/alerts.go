package web

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/starfederation/datastar-go/datastar"

	"github.com/lieranderl/moviestracker-app/internal/handlers"
	"github.com/lieranderl/moviestracker-app/internal/i18n"
	"github.com/lieranderl/moviestracker-app/internal/releases"
	"github.com/lieranderl/moviestracker-app/internal/store"
	"github.com/lieranderl/moviestracker-app/internal/tmdb"
	"github.com/lieranderl/moviestracker-app/internal/views"
)

// alertPages is how deep into each release feed updates look for releases
// the user has not been through: deep enough to catch up after an absence.
// Releases deeper than that, or gone from the feeds, bring no alert.
const alertPages = 20

// alertSearch bounds a look for new alerts, apart from reading the kept
// ones: a slow feed delays those only so long, and slow lookups of series by
// the last one begun, which TMDB's cache finishes. A feed too slow to be
// read alertPages deep in it is read on in the next looks.
const alertSearch = 4 * time.Second

// alertFeeds are the feeds a followed movie brings an update from.
var alertFeeds = []releases.Feed{releases.Latest, releases.HDR10, releases.DolbyVision}

// feedLook is what one look through a feed came to: the alerts found, and
// the checkpoints to keep once those are kept: the newest release looked
// through (none when zero), the followed movies among those of its time
// and, of a look cut short, where it goes on.
type feedLook struct {
	found []store.Update
	read  time.Time
	known []int
	begun store.BegunLook
	err   error
}

// foundAlerts are the followed movies among the feeds' releases found
// since the user's checkpoints, and the checkpoints to keep once those are
// kept. A changed library looks through the feeds again, for releases of
// movies it newly follows. The feeds and the followed series are looked
// through side by side, so a slow one keeps none of the others waiting: with
// an error they are what the others found, and it found until then.
func (a *app) foundAlerts(ctx context.Context, uid string) ([]store.Update, store.AlertCheckpoints, error) {
	stamp, err := a.cfg.Store.LibraryStamp(ctx, uid)
	if err != nil {
		return nil, store.AlertCheckpoints{}, err
	}
	library, err := a.library.Summary(ctx, uid)
	if err != nil {
		return nil, store.AlertCheckpoints{}, err
	}
	since, err := a.cfg.Store.AlertCheckpoints(ctx, uid)
	if err != nil {
		return nil, store.AlertCheckpoints{}, err
	}
	if since.Library != stamp {
		since.Feeds, since.Known, since.Begun = nil, nil, nil
	}
	muted, err := a.cfg.Store.MutedAlerts(ctx, uid)
	if err != nil {
		return nil, store.AlertCheckpoints{}, err
	}
	choices, err := a.cfg.Store.AlertFeeds(ctx, uid)
	if err != nil {
		return nil, store.AlertCheckpoints{}, err
	}
	alerting := library.Followed
	if len(muted) > 0 { // muted movies are looked for but bring no alerts; the summary's map stays as kept
		alerting = maps.Clone(alerting)
		for _, m := range muted {
			if alerting[m.TMDBID] {
				alerting[m.TMDBID] = false
			}
		}
	}
	looks := make([]feedLook, len(alertFeeds))
	var episodes feedLook
	var looking sync.WaitGroup
	for i, feed := range alertFeeds {
		name := string(feed)
		looking.Go(func() {
			last := feedLook{read: since.Feeds[name], known: since.Known[name], begun: since.Begun[name]}
			looks[i] = a.lookThrough(ctx, feed, last, alerting, choices[name])
		})
	}
	looking.Go(func() {
		last := since.Feeds[store.EpisodesFeed]
		episodes.found, episodes.read, episodes.err = a.airedEpisodes(ctx, uid, last, choices[store.EpisodesFeed])
		if episodes.err != nil {
			episodes.read = last
		}
	})
	looking.Wait()

	checkpoints := store.AlertCheckpoints{Library: stamp, Feeds: map[string]time.Time{}, Known: map[string][]int{}, Begun: map[string]store.BegunLook{}}
	var found []store.Update
	var failed error
	keep := func(name string, look feedLook) {
		found = append(found, look.found...)
		failed = errors.Join(failed, look.err)
		if !look.read.IsZero() {
			checkpoints.Feeds[name] = look.read
		}
		if len(look.known) > 0 {
			checkpoints.Known[name] = look.known
		}
		if look.begun.Pages > 0 {
			checkpoints.Begun[name] = look.begun
		}
	}
	for i, feed := range alertFeeds {
		keep(string(feed), looks[i])
	}
	keep(store.EpisodesFeed, episodes)
	if len(checkpoints.Feeds) == 0 && len(checkpoints.Begun) == 0 {
		checkpoints.Library = "" // nothing read: nothing to keep
	}
	return found, checkpoints, failed
}

// lookThrough looks through feed for the followed movies not looked through
// by the last look, or goes on with it. One cut short leaves the checkpoint
// where it was, and says where to go on. alerting says of each followed
// movie whether it alerts; muted ones do not.
func (a *app) lookThrough(ctx context.Context, feed releases.Feed, last feedLook, alerting map[int]bool, choice store.AlertFeed) feedLook {
	look := last
	if len(alerting) == 0 { // nothing to look for; the feed is read once there is
		return look
	}
	// The newest page usually holds all that is new, and the home rows
	// keep it. A deeper look reads the feed from the first page again:
	// pages kept each for itself may be of different ages, and a fresh first
	// page before an older second would skip the releases between them. Going
	// on with a look later skips none: releases found since only push the
	// others to later pages, and are not among those the look knows.
	var scan feedScan
	fresh := last.begun.Pages == 0
	if fresh {
		scan, look.err = a.scanFeed(ctx, a.feeds.Page, feed, last, alerting, choice.On, 1)
	}
	if look.err == nil && !scan.done {
		// Going on, it takes no page kept for others: this server may have
		// read that before another one read the pages the look has been
		// through. Those read for the look itself are later than these, also
		// one it gave up on, which is kept for it once it comes.
		page := a.feeds.deep().pagesOf(last.begun.ID)
		scan, look.err = a.scanFeed(ctx, page, feed, last, alerting, choice.On, alertPages)
		look.begun = scan.BegunLook
		if look.begun.ID == "" {
			look.begun.ID = rand.Text()
		}
		a.localizeAlerts(ctx, scan.found)
	}
	if !choice.Off { // a feed turned off is still read, so it alerts only for later releases once on
		look.found = scan.found
	}
	if look.err != nil {
		return look
	}
	look.begun = store.BegunLook{}
	switch {
	case scan.Newest.IsZero(): // nothing new
	case scan.Newest.Equal(last.read): // more of the same day
		look.known = slices.Compact(slices.Sorted(slices.Values(slices.Concat(last.known, scan.Known))))
	default:
		look.read, look.known = scan.Newest, scan.Known
	}
	return look
}

// localizeAlerts gives alerts found past a feed's newest page, which have the
// backend's Russian posters, those of the reader's language.
func (a *app) localizeAlerts(ctx context.Context, found []store.Update) {
	var p tmdb.Page
	for _, u := range found {
		p.Items = append(p.Items, tmdb.MediaItem{ID: u.TMDBID, PosterPath: u.Poster})
	}
	p, _ = a.feeds.localizePosters(ctx, p)
	for i, it := range p.Items {
		found[i].Poster = it.PosterPath
	}
}

// episodeCheckEvery is how often a user's followed series are looked up on
// TMDB for episodes that aired.
const episodeCheckEvery = time.Hour

// airedEpisodes are the latest episodes of the user's followed series that
// aired since they followed each, since the last check (last) and since the
// feed was last turned back on, and when this check was made. A recent
// check, or the feed turned off, looks nothing up.
func (a *app) airedEpisodes(ctx context.Context, uid string, last time.Time, choice store.AlertFeed) ([]store.Update, time.Time, error) {
	now := a.now()
	if !last.IsZero() && now.Sub(last) < episodeCheckEvery {
		return nil, last, nil
	}
	follows, err := a.cfg.Store.FollowedSeries(ctx, uid)
	if err != nil || len(follows) == 0 || a.cfg.Sources.Details == nil {
		return nil, time.Time{}, err
	}
	if choice.Off {
		return nil, now, nil
	}
	day := func(t time.Time) time.Time { return t.UTC().Truncate(24 * time.Hour) }
	var found []store.Update
	failed := false
	for _, s := range follows {
		if ctx.Err() != nil { // TMDB's cache keeps those looked up, for the next check
			failed = true
			break
		}
		tv, err := a.cfg.Sources.Details.TV(ctx, s.TMDBID)
		if err != nil {
			slog.Warn("looking up a followed series failed", "tv", s.TMDBID, "error", handlers.LogError(err))
			failed = true
			continue
		}
		ep := tv.LastEpisode
		aired := day(ep.AirDate)
		if ep.AirDate.IsZero() || aired.After(now) || aired.Before(day(s.At)) || aired.Before(day(choice.On)) || (!last.IsZero() && aired.Before(day(last))) {
			continue
		}
		found = append(found, store.Update{
			Feed: store.EpisodesFeed, TMDBID: s.TMDBID, Episode: fmt.Sprintf("S%02dE%02d", ep.Season, ep.Number),
			Title: cmp.Or(tv.Title, s.Title), Poster: cmp.Or(tv.PosterPath, s.Poster), FoundAt: now,
		})
	}
	if failed {
		// The check stays where it was, so a series TMDB did not answer for
		// is looked at again; episodes found now are kept once either way.
		return found, last, nil
	}
	return found, now, nil
}

// feedScan is what a look through a feed found: the followed movies, how
// far it got, and whether it reached what was looked through before or the
// feed's end.
type feedScan struct {
	store.BegunLook
	found []store.Update
	done  bool
}

// scanFeed looks through feed, read by page, after the pages the last look
// has been through and up to its first pages pages, for the followed movies
// that look does not know; none dated by quiet (when the feed was turned
// back on) alerts. Releases as old as the checkpoint are looked through
// again, as a later run of the backend dates its finds the same day.
func (a *app) scanFeed(ctx context.Context, page func(context.Context, releases.Feed, int) (tmdb.Page, error), feed releases.Feed, last feedLook, alerting map[int]bool, quiet time.Time, pages int) (feedScan, error) {
	scan := feedScan{BegunLook: last.begun}
	for n := last.begun.Pages + 1; n <= pages; n++ {
		p, err := page(ctx, feed, n)
		if err != nil {
			return scan, err
		}
		for _, it := range p.Items {
			if it.FoundAt.Before(last.read) {
				scan.done = true // looked through already
				return scan, nil
			}
			// The first release is the newest; a later page's newer one
			// landed since, before others not seen.
			if scan.Newest.IsZero() {
				scan.Newest = it.FoundAt
			}
			alerts, followed := alerting[it.ID]
			if !followed {
				continue
			}
			if it.FoundAt.Equal(scan.Newest) {
				scan.Known = append(scan.Known, it.ID)
			}
			known := it.FoundAt.Equal(last.read) && slices.Contains(last.known, it.ID)
			if alerts && !known && it.FoundAt.After(quiet) {
				scan.found = append(scan.found, store.Update{Feed: string(feed), TMDBID: it.ID, Title: it.Title, Poster: it.PosterPath, FoundAt: a.now()})
			}
		}
		scan.Pages = n
		if n >= p.TotalPages {
			scan.done = true
			return scan, nil
		}
	}
	return scan, nil
}

// keepFoundAlerts keeps the alerts the feeds newly hold for the user. The
// navbar asks on every page, so alerts already among the newest are not
// written again. It says whether it kept any.
func (a *app) keepFoundAlerts(ctx context.Context, uid string, newest []store.Update) bool {
	search, stop := context.WithTimeout(ctx, alertSearch)
	defer stop()
	found, checkpoints, err := a.foundAlerts(search, uid)
	if err != nil {
		// The checkpoints of what was not read stay, so it is read next time.
		slog.Warn("finding release alerts failed", "error", handlers.LogError(err))
	}
	known := map[string]bool{}
	for _, u := range newest {
		known[u.ID()] = true
	}
	found = slices.DeleteFunc(found, func(u store.Update) bool { return known[u.ID()] })
	// Kept also for a user who went on to the next page meanwhile: that one's
	// look goes on from here.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
	defer cancel()
	if len(found) > 0 {
		if err := a.cfg.Store.AddUpdates(ctx, uid, found); err != nil {
			slog.Warn("keeping release alerts failed", "error", handlers.LogError(err))
			return false
		}
	}
	// The checkpoints move only once the alerts before them are kept.
	if checkpoints.Feeds != nil {
		if err := a.cfg.Store.SaveAlertCheckpoints(ctx, uid, checkpoints); err != nil {
			slog.Warn("keeping alert checkpoints failed", "error", handlers.LogError(err))
		}
	}
	return len(found) > 0
}

// newestAlerts are the newest page of the user's release alerts, with any
// the feeds newly hold for them kept first, and the older page's cursor.
// An error says the kept alerts could not be read. ctx is the request's:
// each step has its own time, so a slow look for new alerts leaves the
// kept ones theirs.
func (a *app) newestAlerts(ctx context.Context, uid string) ([]store.Update, string, error) {
	page, next, err := a.updates(ctx, uid, "")
	if err != nil || !a.keepFoundAlerts(ctx, uid, page) {
		return page, next, err
	}
	return a.updates(ctx, uid, "")
}

// updates is a page of the user's kept updates, read in the store's time.
func (a *app) updates(ctx context.Context, uid, after string) ([]store.Update, string, error) {
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	return a.cfg.Store.Updates(ctx, uid, after)
}

// handleAlertsCount patches the navbar's bell with the unseen updates.
func (a *app) handleAlertsCount(w http.ResponseWriter, r *http.Request) {
	user, ok := a.currentUser(r)
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if _, _, err := a.newestAlerts(r.Context(), user.ID); err != nil {
		slog.Warn("reading release alerts failed", "error", handlers.LogError(err))
	}
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	unseen, err := a.cfg.Store.UnseenUpdates(ctx, user.ID)
	if err != nil {
		slog.Warn("counting release alerts failed", "error", handlers.LogError(err))
	}
	w.Header().Set("Cache-Control", "no-store")
	if err := datastar.NewSSE(w, r).PatchElementTempl(views.AlertsBell(unseen)); err != nil {
		slog.Warn("patching the updates bell failed", "error", err)
	}
}

// handleAlertsPage lists a page of the user's updates (?after= names the
// older pages) and marks those shown seen; the others stay unseen.
func (a *app) handleAlertsPage(w http.ResponseWriter, r *http.Request) {
	user, ok := a.currentUser(r)
	if !ok {
		handlers.ToSignIn(w, r, "/")
		return
	}
	v := views.AlertsView{Through: a.now()}
	var err error
	if after := r.URL.Query().Get("after"); after == "" {
		v.Alerts, v.Next, err = a.newestAlerts(r.Context(), user.ID)
	} else {
		v.Alerts, v.Next, err = a.updates(r.Context(), user.ID, after)
	}
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	if errors.Is(err, store.ErrCursor) {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err != nil {
		// Alerts the user could not see stay unseen.
		slog.Warn("reading release alerts failed", "error", handlers.LogError(err))
		v.Failed = true
		w.WriteHeader(http.StatusServiceUnavailable)
	} else {
		var shown []string
		for _, u := range v.Alerts {
			if !u.Seen {
				shown = append(shown, u.ID())
			}
		}
		if err := a.cfg.Store.MarkUpdatesSeen(ctx, user.ID, shown); err != nil {
			slog.Warn("marking release alerts seen failed", "error", handlers.LogError(err))
		}
		if v.Unread, err = a.cfg.Store.UnseenUpdates(ctx, user.ID); err != nil {
			slog.Warn("counting release alerts failed", "error", handlers.LogError(err))
		}
	}
	if v.Muted, err = a.cfg.Store.MutedAlerts(ctx, user.ID); err != nil {
		slog.Warn("reading muted alerts failed", "error", handlers.LogError(err))
		v.MutedFailed = true
		if !v.Failed {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}
	choices, err := a.cfg.Store.AlertFeeds(ctx, user.ID)
	if err != nil {
		slog.Warn("reading alert feeds failed", "error", handlers.LogError(err))
		if !v.Failed && !v.MutedFailed {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		v.MutedFailed = true
	}
	v.FeedsOff = map[string]bool{}
	for feed, c := range choices {
		v.FeedsOff[feed] = c.Off
	}
	if err := views.AlertsPage(a.catalogUser(r), v).Render(r.Context(), w); err != nil {
		slog.Warn("render failed", "page", "alerts", "error", err)
	}
}

// handleMarkAllAlertsSeen marks seen the user's updates found up to
// ?through= (Unix nanoseconds: when their alerts page was read), so ones
// arriving later stay unseen, and patches the bell and the offer.
func (a *app) handleMarkAllAlertsSeen(w http.ResponseWriter, r *http.Request) {
	user, ok := a.currentUser(r)
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	nanos, err := strconv.ParseInt(r.URL.Query().Get("through"), 10, 64)
	if err != nil {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	through := time.Unix(0, nanos)
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	failed := false
	if err := a.cfg.Store.MarkAllUpdatesSeen(ctx, user.ID, through); err != nil {
		slog.Warn("marking all release alerts seen failed", "error", handlers.LogError(err))
		failed = true
	}
	unseen, err := a.cfg.Store.UnseenUpdates(ctx, user.ID)
	if err != nil {
		slog.Warn("counting release alerts failed", "error", handlers.LogError(err))
	}
	sse := datastar.NewSSE(w, r)
	if err := sse.PatchElementTempl(views.AlertsBell(unseen)); err != nil {
		slog.Warn("patching the updates bell failed", "error", err)
	}
	// Unread alerts found later are not this offer's: it goes once the
	// ones it covered are read.
	left := 0
	if failed {
		left = max(unseen, 1)
	}
	if err := sse.PatchElementTempl(views.AlertsMarkAll(left, through, failed)); err != nil {
		slog.Warn("patching the mark-all offer failed", "error", err)
	}
}

// handleMuteAlerts stops (?on=1) or resumes (?on=0) release alerts for a
// movie (?id=), and tells the page which way it went. Alerts already found
// for it stay as they are.
func (a *app) handleMuteAlerts(w http.ResponseWriter, r *http.Request) {
	uid, ok := a.userID(r)
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	id, err := strconv.Atoi(r.URL.Query().Get("id"))
	if err != nil || id <= 0 {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	on := r.URL.Query().Get("on") == "1"
	m := store.MutedTitle{TMDBID: id}
	if on { // named for the list of muted movies; unnamed when TMDB is slow
		if item, err := a.title(r.Context(), "movie", id); err == nil {
			m.Title = item.Title
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	if err := a.cfg.Store.MuteAlerts(ctx, uid, m, on); err != nil {
		slog.Warn("muting release alerts failed", "error", handlers.LogError(err))
		handlers.PatchSaveError(w, r, i18n.T(r.Context(), "The change could not be saved. Please try again."))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if err := datastar.NewSSE(w, r).MarshalAndPatchSignals(map[string]any{"_muted": map[string]bool{strconv.Itoa(id): on}}); err != nil {
		slog.Warn("patching muted alerts failed", "error", err)
	}
}

// handleAlertFeed turns a release feed's alerts on (?on=1) or off (?on=0)
// (?feed=), and tells the page which way it went.
func (a *app) handleAlertFeed(w http.ResponseWriter, r *http.Request) {
	uid, ok := a.userID(r)
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	feed := r.URL.Query().Get("feed")
	if !slices.Contains(alertFeeds, releases.Feed(feed)) && feed != store.EpisodesFeed {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	on := r.URL.Query().Get("on") == "1"
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	if err := a.cfg.Store.SetAlertFeed(ctx, uid, feed, on); err != nil {
		slog.Warn("setting an alert feed failed", "error", handlers.LogError(err))
		sse := handlers.PatchSaveError(w, r, i18n.T(r.Context(), "The change could not be saved. Please try again."))
		patchAlertFeed(sse, feed, a.alertFeedOn(r, uid, feed, !on)) // the switch turned with the click
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	patchAlertFeed(datastar.NewSSE(w, r), feed, on)
}

// alertFeedOn is whether the user's alerts for feed are kept on; before, as
// the switch was, when that cannot be read.
func (a *app) alertFeedOn(r *http.Request, uid, feed string, before bool) bool {
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	kept, err := a.cfg.Store.AlertFeeds(ctx, uid)
	if err != nil {
		slog.Warn("reading alert feeds failed", "error", handlers.LogError(err))
		return before
	}
	return !kept[feed].Off
}

// patchAlertFeed turns the page's switch for feed on or off.
func patchAlertFeed(sse *datastar.ServerSentEventGenerator, feed string, on bool) {
	if err := sse.MarshalAndPatchSignals(map[string]any{"_feedsOn": map[string]bool{feed: on}}); err != nil {
		slog.Warn("patching alert feeds failed", "error", err)
	}
}
