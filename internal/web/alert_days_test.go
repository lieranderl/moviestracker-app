package web_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/releases"
	"github.com/lieranderl/moviestracker-app/internal/store"
	"github.com/lieranderl/moviestracker-app/internal/tmdb"
	"github.com/lieranderl/moviestracker-app/internal/web"
)

// The backend dates a release by its day only, at midnight UTC, and looks
// for more four times a day (moviestracker-backend, internal/catalog).
var (
	today    = now.Truncate(24 * time.Hour)
	tomorrow = today.AddDate(0, 0, 1)
)

// dated are releases of one day: these movies, then others up to n.
func dated(day time.Time, n int, movies ...int) []releases.Release {
	var out []releases.Release
	for _, id := range movies {
		out = append(out, releases.Release{ID: id, Title: fmt.Sprint("Movie ", id), FoundAt: day})
	}
	for i := len(out); i < n; i++ {
		out = append(out, releases.Release{ID: 100000*day.Day() + i, Title: fmt.Sprint("Other ", i), FoundAt: day})
	}
	return out
}

// days is a signed-in user of an app whose clock and backend a test moves
// on: runs set what the backend holds in feed.
type days struct {
	h       http.Handler
	google  *google
	session *httptest.ResponseRecorder
	users   *store.Memory
	clock   time.Time
	feeds   *swappedFeeds
	read    *pageCountingFeeds
}

func newDays(t *testing.T, movies ...int) *days {
	t.Helper()
	d := &days{google: newGoogle(t), clock: today.Add(9 * time.Hour), feeds: &swappedFeeds{src: releases.NewMemory(nil)}}
	d.read = &pageCountingFeeds{Source: d.feeds}
	cfg := withTMDB(t, d.google.config())
	clock := func() time.Time { return d.clock }
	d.users = store.NewMemory(store.WithClock(clock))
	cfg.Store, cfg.Releases, cfg.Now = d.users, d.read, clock
	d.h = web.New(cfg)
	d.session = signIn(t, d.h)
	d.wants(t, "1098765", movies...)
	return d
}

func (d *days) wants(t *testing.T, uid string, movies ...int) {
	t.Helper()
	for _, id := range movies {
		if err := d.users.AddFavorite(context.Background(), uid, store.Favorite{Kind: "movie", TMDBID: id, Title: fmt.Sprint("Movie ", id)}); err != nil {
			t.Fatal(err)
		}
	}
}

// run is the backend's: feed holds these releases from now on.
func (d *days) run(feed releases.Feed, held ...[]releases.Release) {
	var all []releases.Release
	for _, rs := range held {
		all = append(all, rs...)
	}
	d.feeds.set(releases.NewMemory(map[releases.Feed][]releases.Release{feed: all}))
}

// alerted are the movies of 2001 to 2009 the user has alerts for.
func (d *days) alerted(t *testing.T) string {
	t.Helper()
	kept, _, err := d.users.Updates(context.Background(), "1098765", "")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for id := 2001; id <= 2009; id++ {
		for _, u := range kept {
			if u.TMDBID == id {
				out = append(out, fmt.Sprint(id))
			}
		}
	}
	return strings.Join(out, " ")
}

// Whichever run of the day finds a followed movie, the next visit brings its
// alert, once, however many releases the day has.
func TestAFollowedMovieFoundLaterInTheDayBringsItsAlert(t *testing.T) {
	for name, others := range map[string]int{"a quiet day": 3, "a day of more than one page": 65} {
		t.Run(name, func(t *testing.T) {
			d := newDays(t, 2001, 2003, 2005, 2007)
			before := dated(today.AddDate(0, 0, -1), 30)
			morning := dated(today, others, 2001)
			d.run(releases.Latest, morning, before)
			visit := func(at time.Time, want, when string) {
				t.Helper()
				d.clock = at
				if got := bellCount(t, d.h, d.session); got != want {
					t.Errorf("%s the bell shows %q, want %q", when, got, want)
				}
				getWith(t, d.h, "/alerts", d.session)
				if got := bellCount(t, d.h, d.session); got != "" {
					t.Errorf("%s the bell shows %q once the alerts were opened", when, got)
				}
			}
			visit(today.Add(9*time.Hour), "1", "in the morning")
			afternoon := append(morning, dated(today, 1, 2003)...)
			d.run(releases.Latest, afternoon, before)
			visit(today.Add(14*time.Hour), "1", "after the 13:00 run")
			evening := append(afternoon, dated(today, 1, 2005)...)
			d.run(releases.Latest, evening, before)
			visit(today.Add(21*time.Hour), "1", "after the 20:00 run")
			visit(today.Add(22*time.Hour), "", "with nothing new")
			d.run(releases.Latest, dated(tomorrow, others, 2007), evening, before)
			visit(tomorrow.Add(9*time.Hour), "1", "the next day")
			visit(tomorrow.Add(33*time.Hour), "", "the day after")
			if got := d.alerted(t); got != "2001 2003 2005 2007" {
				t.Errorf("alerts kept: %s, want 2001 2003 2005 2007", got)
			}
		})
	}
}

// landingFeeds have a run of the backend land just before page 2 is read.
type landingFeeds struct {
	releases.Source
	land func()
	once sync.Once
}

func (l *landingFeeds) Page(ctx context.Context, feed releases.Feed, page int) (tmdb.Page, error) {
	if page == 2 {
		l.once.Do(l.land)
	}
	return l.Source.Page(ctx, feed, page)
}

// A run that lands while the feeds are looked through, whole or half
// written, brings its alerts by a later visit.
func TestARunThatLandsDuringALookLosesNoAlert(t *testing.T) {
	yesterday := today.AddDate(0, 0, -1)
	before := dated(yesterday, 45)
	for name, c := range map[string]struct {
		landed, written [][]releases.Release // before the look's second page, and once it ended
		want            string
	}{
		"more than a page of one day": {
			landed:  [][]releases.Release{dated(today, 29, 2001), dated(today, 1, 2002), before},
			written: [][]releases.Release{dated(today, 29, 2001), dated(today, 1, 2002), before},
			want:    "2001 2002",
		},
		"the day before written last": {
			landed:  [][]releases.Release{dated(today, 24, 2001), dated(today, 1, 2002), before},
			written: [][]releases.Release{dated(today, 24, 2001), dated(today, 1, 2002), dated(yesterday, 1, 2003), before},
			want:    "2001 2002 2003",
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDays(t, 2001, 2002, 2003)
			d.run(releases.Latest, before)
			d.read.Source = &landingFeeds{Source: d.feeds, land: func() { d.run(releases.Latest, c.landed...) }}
			bellCount(t, d.h, d.session)
			d.run(releases.Latest, c.written...)
			for range 3 {
				d.clock = d.clock.Add(40 * time.Minute) // past what is kept of the feeds
				bellCount(t, d.h, d.session)
			}
			if got := d.alerted(t); got != c.want {
				t.Errorf("alerts kept: %q, want %q", got, c.want)
			}
		})
	}
}

// A release looked through while its movie was muted brings no alert once
// the movie is unmuted, also on the same day; one found after that does.
func TestAReleaseFoundWhileItsMovieWasMutedBringsNoAlertLater(t *testing.T) {
	for name, movies := range map[string][]int{"among others": {2001, 2002}, "the only one followed": {2001}} {
		t.Run(name, func(t *testing.T) {
			d := newDays(t, movies...)
			d.run(releases.HDR10, dated(today, 3))
			bellCount(t, d.h, d.session)
			send(t, d.h, http.MethodPost, "/api/alerts/mute?id=2001&on=1", d.session)
			d.run(releases.HDR10, dated(today, 3, 2001))
			d.clock = today.Add(14 * time.Hour)
			bellCount(t, d.h, d.session)
			send(t, d.h, http.MethodPost, "/api/alerts/mute?id=2001&on=0", d.session)
			d.clock = today.Add(15 * time.Hour)
			if got := bellCount(t, d.h, d.session); got != "" {
				t.Errorf("unmuting brought an alert for a release found while muted (bell %q)", got)
			}
			d.run(releases.HDR10, dated(tomorrow, 1, 2001), dated(today, 3))
			d.clock = tomorrow.Add(14 * time.Hour)
			if got := bellCount(t, d.h, d.session); got != "1" {
				t.Errorf("a release found once unmuted shows the bell %q, want 1", got)
			}
		})
	}
}

// Trackers east of UTC date the evening's releases tomorrow: ones found
// while a feed was off bring no alert once it is on, though dated later.
func TestAReleaseFoundWhileItsFeedWasOffBringsNoAlertLater(t *testing.T) {
	d := newDays(t, 2001, 2002)
	send(t, d.h, http.MethodPost, "/api/alerts/feeds?feed=hdr10movies&on=0", d.session)
	d.run(releases.HDR10, dated(tomorrow, 3, 2001), dated(today, 3))
	d.clock = today.Add(22*time.Hour + 10*time.Minute)
	bellCount(t, d.h, d.session)
	send(t, d.h, http.MethodPost, "/api/alerts/feeds?feed=hdr10movies&on=1", d.session)
	d.clock = today.Add(23 * time.Hour)
	if got := bellCount(t, d.h, d.session); got != "" {
		t.Errorf("turning the feed on brought an alert for a release found while it was off (bell %q)", got)
	}
	d.run(releases.HDR10, dated(tomorrow, 3, 2001, 2002), dated(today, 3))
	d.clock = tomorrow.Add(9 * time.Hour)
	if got := bellCount(t, d.h, d.session); got != "1" || d.alerted(t) != "2002" {
		t.Errorf("after the next run the bell shows %q with alerts for %q, want 1 for 2002", got, d.alerted(t))
	}
}

// On a day of several pages of releases the bell reads past the newest page
// once in a while for everybody, not at every page opened.
func TestTheBellReadsABusyDaysReleasesOnceForEverybody(t *testing.T) {
	d := newDays(t, 2001)
	d.run(releases.Latest, dated(today, 95, 2001), dated(today.AddDate(0, 0, -1), 30)) // the day ends on page 5
	d.google.claims["sub"] = "another-account"
	other := signIn(t, d.h)
	d.wants(t, "another-account", 2002)
	pages := func(ask func()) int {
		before := d.read.pages
		ask()
		return d.read.pages - before
	}
	bells := func() {
		for range 5 {
			for _, session := range []*httptest.ResponseRecorder{d.session, other} {
				bellCount(t, d.h, session)
			}
		}
	}
	bells() // both catch up on the feeds
	if got := pages(bells); got != 0 {
		t.Errorf("ten more bells read %d backend pages, want none", got)
	}
	d.clock = d.clock.Add(10 * time.Minute) // past the home rows' cache
	if got := pages(bells); got > 3 {
		t.Errorf("ten bells ten minutes later read %d backend pages, want at most each feed's newest", got)
	}
	d.clock = d.clock.Add(30 * time.Minute)
	// Each feed's newest page, and the busy day's five afresh.
	if got := pages(bells); got > 3+5 {
		t.Errorf("ten bells a while later read %d backend pages, want at most 8", got)
	}
}

// The backend's posters are Russian. An alert keeps its poster, so one found
// past the newest page needs the reader's as much as any other.
func TestAnAlertOfABusyDayHasThePosterInTheReadersLanguage(t *testing.T) {
	const dune = 438631 // the one TMDB, the external boundary, has a poster of here
	for name, others := range map[string]int{"on the newest page": 3, "past the newest page": 45} {
		t.Run(name, func(t *testing.T) {
			d := newDays(t, dune)
			found := dated(today, others)
			found = append(found, releases.Release{ID: dune, Title: "Dune", PosterPath: "/ru.jpg", FoundAt: today})
			d.run(releases.Latest, found, dated(today.AddDate(0, 0, -1), 5))
			bellCount(t, d.h, d.session)
			kept, _, err := d.users.Updates(context.Background(), "1098765", "")
			if err != nil || len(kept) != 1 || kept[0].Poster != "/d.jpg" {
				t.Errorf("alerts kept = %+v, %v, want Dune's with its English poster /d.jpg", kept, err)
			}
		})
	}
}

// Checkpoints kept before they said which releases they had been through
// still hold: what they missed that day alerts, what alerted does not again.
func TestCheckpointsKeptBeforeStillHold(t *testing.T) {
	ctx := context.Background()
	d := newDays(t, 2001, 2002, 2003)
	stamp, err := d.users.LibraryStamp(ctx, "1098765")
	if err != nil {
		t.Fatal(err)
	}
	old := store.Update{Feed: string(releases.Latest), TMDBID: 2001, Title: "Movie 2001", FoundAt: d.clock}
	if err := d.users.AddUpdates(ctx, "1098765", []store.Update{old}); err != nil {
		t.Fatal(err)
	}
	if err := d.users.MarkUpdatesSeen(ctx, "1098765", []string{old.ID()}); err != nil {
		t.Fatal(err)
	}
	if err := d.users.SaveAlertCheckpoints(ctx, "1098765", store.AlertCheckpoints{Library: stamp, Feeds: map[string]time.Time{string(releases.Latest): today}}); err != nil {
		t.Fatal(err)
	}
	d.run(releases.Latest, dated(today, 5, 2001, 2002), dated(today.AddDate(0, 0, -1), 5, 2003))
	if got := bellCount(t, d.h, d.session); got != "1" || d.alerted(t) != "2001 2002" {
		t.Errorf("the bell shows %q with alerts for %q, want 1 new for 2002 beside 2001's", got, d.alerted(t))
	}
}
