package web_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/releases"
	"github.com/lieranderl/moviestracker-app/internal/store"
	"github.com/lieranderl/moviestracker-app/internal/tmdb"
	"github.com/lieranderl/moviestracker-app/internal/web"
)

// timedStore is a user store that, as Firestore, answers no request whose
// time is up.
type timedStore struct{ *store.Memory }

func (s timedStore) Updates(ctx context.Context, uid, after string) ([]store.Update, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	return s.Memory.Updates(ctx, uid, after)
}

func (s timedStore) UnseenUpdates(ctx context.Context, uid string) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return s.Memory.UnseenUpdates(ctx, uid)
}

func (s timedStore) AddUpdates(ctx context.Context, uid string, updates []store.Update) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.Memory.AddUpdates(ctx, uid, updates)
}

func (s timedStore) MarkUpdatesSeen(ctx context.Context, uid string, ids []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.Memory.MarkUpdatesSeen(ctx, uid, ids)
}

func (s timedStore) MutedAlerts(ctx context.Context, uid string) ([]store.MutedTitle, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.Memory.MutedAlerts(ctx, uid)
}

func (s timedStore) AlertFeeds(ctx context.Context, uid string) (map[string]store.AlertFeed, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.Memory.AlertFeeds(ctx, uid)
}

func (s timedStore) SaveAlertCheckpoints(ctx context.Context, uid string, c store.AlertCheckpoints) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.Memory.SaveAlertCheckpoints(ctx, uid, c)
}

// slowFeeds take delay for each page.
type slowFeeds struct {
	releases.Source
	delay time.Duration
}

func (s slowFeeds) Page(ctx context.Context, feed releases.Feed, page int) (tmdb.Page, error) {
	select {
	case <-time.After(s.delay):
		return s.Source.Page(ctx, feed, page)
	case <-ctx.Done():
		return tmdb.Page{}, ctx.Err()
	}
}

// slowPages is slowFeeds for the pages from one on; those before answer at
// once.
type slowPages struct {
	releases.Source
	from  int
	delay time.Duration
}

func (s slowPages) Page(ctx context.Context, feed releases.Feed, page int) (tmdb.Page, error) {
	if page < s.from {
		return s.Source.Page(ctx, feed, page)
	}
	return slowFeeds{s.Source, s.delay}.Page(ctx, feed, page)
}

// slowSeries takes delay for each series, whoever still waits for it, as
// TMDB's cache does.
type slowSeries struct {
	tmdb.DetailsProvider
	delay time.Duration
}

func (s slowSeries) TV(_ context.Context, id int) (*tmdb.TVDetails, error) {
	time.Sleep(s.delay)
	return &tmdb.TVDetails{MediaItem: tmdb.MediaItem{ID: id, Title: fmt.Sprint("Series ", id)}}, nil
}

// slowFeed is slowFeeds for one feed only; the others answer at once.
type slowFeed struct {
	releases.Source
	feed  releases.Feed
	delay time.Duration
}

func (s slowFeed) Page(ctx context.Context, feed releases.Feed, page int) (tmdb.Page, error) {
	if feed != s.feed {
		return s.Source.Page(ctx, feed, page)
	}
	return slowFeeds{s.Source, s.delay}.Page(ctx, feed, page)
}

// airedSeries are series whose latest episode aired today.
type airedSeries struct{ tmdb.DetailsProvider }

func (airedSeries) TV(_ context.Context, id int) (*tmdb.TVDetails, error) {
	return &tmdb.TVDetails{MediaItem: tmdb.MediaItem{ID: id, Title: "Severance"}, LastEpisode: tmdb.Airing{Season: 1, Number: 9, AirDate: now}}, nil
}

// slowAlerts is a signed-in session of a user with one unread alert, in an
// app whose clock never moves: only its deadlines do, in a synctest bubble.
func slowAlerts(t *testing.T, change func(*web.Config)) (http.Handler, *httptest.ResponseRecorder, *store.Memory) {
	t.Helper()
	cfg := newGoogle(t).config()
	users := store.NewMemory(store.WithClock(func() time.Time { return now }))
	cfg.Store = timedStore{users}
	change(&cfg)
	h := web.New(cfg)
	session := signIn(t, h)
	manyAlerts(t, users, 1)
	return h, session, users
}

// deepFeeds hold 400 releases each: 20 pages, 1000 to 1399 in each.
func deepFeeds() releases.Source {
	feeds := map[releases.Feed][]releases.Release{}
	for _, feed := range []releases.Feed{releases.Latest, releases.HDR10, releases.DolbyVision} {
		for i := range 400 {
			feeds[feed] = append(feeds[feed], releases.Release{ID: 1000 + i, Title: fmt.Sprint("Release ", i), FoundAt: now.Add(-time.Duration(i+1) * time.Minute)})
		}
	}
	return releases.NewMemory(feeds)
}

// Unread alerts stay on the bell and on their page however long looking for
// new ones takes, and the look gets to its end over the next pages opened.
func TestSlowReleaseFeedsNeverHideTheAlertsAlreadyFound(t *testing.T) {
	h, session, users := slowAlerts(t, func(cfg *web.Config) { cfg.Releases = slowFeeds{deepFeeds(), 150 * time.Millisecond} })
	if err := users.AddFavorite(context.Background(), "1098765", store.Favorite{Kind: "movie", TMDBID: 1390, Title: "Deep"}); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		if got := bellCount(t, h, session); got == "" {
			t.Error("the bell lost its unread alert while the feeds were read")
		}
		var last string
		for range 3 {
			last = bellCount(t, h, session)
		}
		if last != "4" {
			t.Errorf("after four pages the bell shows %q, want 4: the followed movie found deep in each of the three feeds too", last)
		}
		start := time.Now()
		if bellCount(t, h, session); time.Since(start) > time.Second {
			t.Errorf("with every feed read, the bell still takes %v", time.Since(start))
		}
	})
}

// follow keeps movies among the signed-in user's favourites, and follows one
// series.
func follow(t *testing.T, users *store.Memory, movies ...int) {
	t.Helper()
	for _, id := range movies {
		if err := users.AddFavorite(context.Background(), "1098765", store.Favorite{Kind: "movie", TMDBID: id, Title: fmt.Sprint("Movie ", id)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := users.Follow(context.Background(), "1098765", store.FollowedSeries{TMDBID: 95396, Title: "Severance"}, true); err != nil {
		t.Fatal(err)
	}
}

// Feeds too slow to be read in the time of one page view are read over the
// next ones, each going on where the last stopped, and the episode that
// aired never waits for them.
func TestALookThroughSlowFeedsGoesOnWithTheNextPage(t *testing.T) {
	feeds := &pageCountingFeeds{Source: slowFeeds{deepFeeds(), 250 * time.Millisecond}} // 5 s for one feed's 20 pages
	h, session, users := slowAlerts(t, func(cfg *web.Config) {
		cfg.Releases = feeds
		cfg.Sources.Details = airedSeries{}
	})
	follow(t, users, 1390)
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		if got := bellCount(t, h, session); got != "2" {
			t.Errorf("the first page's bell shows %q, want 2: the unread alert and the episode that aired", got)
		}
		if took := time.Since(start); took > 5*time.Second {
			t.Errorf("the bell waited %v for the feeds", took)
		}
		bellCount(t, h, session)
		if got := bellCount(t, h, session); got != "5" {
			t.Errorf("the third page's bell shows %q, want 5: the followed movie found deep in each of the three feeds too", got)
		}
		// Each feed's newest page, its 20 pages, and those cut short.
		if feeds.pages > 3*(1+20+2) {
			t.Errorf("reading three feeds of 20 pages took %d reads: pages were read again", feeds.pages)
		}
		start = time.Now()
		if bellCount(t, h, session); time.Since(start) > time.Second {
			t.Errorf("with every feed read, the bell still takes %v", time.Since(start))
		}
	})
}

// A page of a feed slower than a whole look is still got past: the read one
// look gave up on is there for a later one.
func TestALookGetsPastAPageSlowerThanItself(t *testing.T) {
	h, session, users := slowAlerts(t, func(cfg *web.Config) {
		cfg.Releases = slowPages{Source: deepFeeds(), from: 2, delay: 5 * time.Second}
		cfg.Sources.Details = airedSeries{}
	})
	follow(t, users, 1050) // on the third page
	synctest.Test(t, func(t *testing.T) {
		var last string
		for range 8 {
			last = bellCount(t, h, session)
			time.Sleep(10 * time.Second) // the user reads the page
		}
		if last != "5" { // the one kept, one from each feed and the episode
			t.Errorf("after eight pages opened the bell shows %q, want 5: the movie on the feeds' third page brings its alerts", last)
		}
	})
}

// A look cut short on one server and gone on with on another, which read the
// feed before more releases came, skips none those pushed to a later page.
func TestALookGoneOnWithOnAnotherServerSkipsNoRelease(t *testing.T) {
	var feed []releases.Release
	for i := range 60 { // three pages
		feed = append(feed, releases.Release{ID: 1000 + i, Title: fmt.Sprint("Release ", i), FoundAt: now.Add(-time.Duration(i+1) * time.Minute)})
	}
	feeds := func(list []releases.Release) releases.Source {
		return releases.NewMemory(map[releases.Feed][]releases.Release{releases.Latest: list})
	}
	first := &swappedFeeds{src: feeds(feed)}
	var cfg web.Config
	h, session, users := slowAlerts(t, func(c *web.Config) {
		c.Releases = first
		cfg = *c
	})
	if err := users.AddFavorite(context.Background(), "1098765", store.Favorite{Kind: "movie", TMDBID: 9, Title: "Elsewhere"}); err != nil {
		t.Fatal(err)
	}
	if got := bellCount(t, h, session); got != "1" { // reads every page
		t.Fatalf("the bell shows %q, want the 1 unread alert", got)
	}

	// Five more releases push the second page's last to the third.
	var more []releases.Release
	for i := range 5 {
		more = append(more, releases.Release{ID: 2000 + i, Title: fmt.Sprint("New ", i), FoundAt: now})
	}
	first.set(feeds(append(more, feed...)))
	cfg.Releases = slowPages{Source: first, from: 3, delay: time.Minute}
	second := web.New(cfg)
	if err := users.AddFavorite(context.Background(), "1098765", store.Favorite{Kind: "movie", TMDBID: 1039, Title: "Pushed"}); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		if got := bellCount(t, second, session); got != "1" {
			t.Errorf("the look cut short before the third page shows %q, want the 1 unread alert", got)
		}
		if got := bellCount(t, h, session); got != "2" {
			t.Errorf("gone on with on the other server, the bell shows %q, want 2: the followed movie now on the third page", got)
		}
		time.Sleep(time.Minute) // the read still running ends in the bubble
	})
}

// However slow one feed is, the others and the episodes bring their alerts.
func TestAHangingFeedHoldsUpNoOtherAlerts(t *testing.T) {
	h, session, users := slowAlerts(t, func(cfg *web.Config) {
		cfg.Releases = slowFeed{deepFeeds(), releases.Latest, time.Minute}
		cfg.Sources.Details = airedSeries{}
	})
	follow(t, users, 1390)
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		if got := bellCount(t, h, session); got != "4" {
			t.Errorf("while one feed hangs the bell shows %q, want 4: the unread alert, the movie in the two other feeds and the episode", got)
		}
		if took := time.Since(start); took > 5*time.Second {
			t.Errorf("the bell waited %v for the feed", took)
		}
		time.Sleep(time.Minute) // the read still running ends in the bubble
	})
}

// A look goes on also for someone who opens the next page before the bell
// has answered.
func TestALookGoesOnForSomeoneWhoDoesNotWaitForTheBell(t *testing.T) {
	h, session, users := slowAlerts(t, func(cfg *web.Config) { cfg.Releases = slowFeeds{deepFeeds(), 250 * time.Millisecond} })
	follow(t, users, 1390)
	synctest.Test(t, func(t *testing.T) {
		for range 4 {
			ctx, leave := context.WithTimeout(context.Background(), 2*time.Second)
			req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/alerts/count", nil)
			for _, c := range session.Result().Cookies() {
				req.AddCookie(c)
			}
			h.ServeHTTP(httptest.NewRecorder(), req)
			leave()
		}
		start := time.Now()
		if got := bellCount(t, h, session); got != "4" || time.Since(start) > time.Second {
			t.Errorf("after four pages left early the bell shows %q in %v, want 4 at once: the followed movie in each of the three feeds too", got, time.Since(start))
		}
	})
}

// What the feeds newly hold while a look goes on, page by page, is found
// once it ended, also when the backend found all of it at the same moment.
func TestReleasesFoundDuringASlowLookBringTheirAlertsAfterIt(t *testing.T) {
	older, newer := map[releases.Feed][]releases.Release{}, map[releases.Feed][]releases.Release{}
	for _, feed := range []releases.Feed{releases.Latest, releases.HDR10, releases.DolbyVision} {
		for i := range 45 { // over two pages, so the look's next page holds some of them
			newer[feed] = append(newer[feed], releases.Release{ID: 2000 + i, Title: fmt.Sprint("New ", i), FoundAt: now.Add(time.Second)})
		}
		for i := range 400 {
			older[feed] = append(older[feed], releases.Release{ID: 1000 + i, Title: fmt.Sprint("Release ", i), FoundAt: now.Add(-time.Duration(i+1) * time.Minute)})
		}
		newer[feed] = append(newer[feed], older[feed]...)
	}
	const delay = 1500 * time.Millisecond // two pages a look
	feeds := &swappedFeeds{src: slowFeeds{releases.NewMemory(older), delay}}
	clock := now
	h, session, users := slowAlerts(t, func(cfg *web.Config) {
		cfg.Releases = feeds
		cfg.Now = func() time.Time { return clock }
	})
	follow(t, users, 1340, 2005)
	synctest.Test(t, func(t *testing.T) {
		if got := bellCount(t, h, session); got != "1" {
			t.Fatalf("the first page's bell shows %q, want the 1 unread alert: the followed movie is deeper", got)
		}
		feeds.set(slowFeeds{releases.NewMemory(newer), delay})
		clock = clock.Add(40 * time.Minute) // past what is kept of the feeds
		var last string
		for range 13 {
			last = bellCount(t, h, session)
		}
		if last != "7" {
			t.Errorf("once the looks ended the bell shows %q, want 7: in each feed the followed movie deep in it, and the one found meanwhile", last)
		}
	})
}

// A look that takes several pages opened knows at its end also what its
// first part saw: here a movie muted then, and unmuted since.
func TestALookInPartsRemembersWhatItsFirstPartSaw(t *testing.T) {
	feeds := releases.NewMemory(map[releases.Feed][]releases.Release{releases.Latest: append(dated(today, 95, 2001), dated(today, 1, 2002)...)})
	h, session, users := slowAlerts(t, func(cfg *web.Config) { cfg.Releases = slowFeeds{feeds, time.Second} })
	follow(t, users, 2001, 2002)
	send(t, h, http.MethodPost, "/api/alerts/mute?id=2001&on=1", session)
	synctest.Test(t, func(t *testing.T) {
		if got := bellCount(t, h, session); got != "1" {
			t.Fatalf("the first page's bell shows %q, want the 1 unread alert: the followed movie is deeper", got)
		}
		if got := bellCount(t, h, session); got != "2" {
			t.Fatalf("the second page's bell shows %q, want 2 with the followed movie", got)
		}
		send(t, h, http.MethodPost, "/api/alerts/mute?id=2001&on=0", session)
		for range 3 {
			if got := bellCount(t, h, session); got != "2" {
				t.Errorf("unmuting brought an alert for a release found while muted (bell %q)", got)
			}
		}
	})
}

func TestTheAlertsPageOpensWhileTheFeedsAreSlow(t *testing.T) {
	h, session, users := slowAlerts(t, func(cfg *web.Config) { cfg.Releases = slowFeeds{deepFeeds(), 150 * time.Millisecond} })
	if err := users.AddFavorite(context.Background(), "1098765", store.Favorite{Kind: "movie", TMDBID: 5, Title: "Elsewhere"}); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		page := getWith(t, h, "/alerts", session)
		if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `href="/movie/1#sources"`) {
			t.Errorf("GET /alerts = %d, want 200 with the alert already found", page.Code)
		}
		if got, err := users.UnseenUpdates(context.Background(), "1098765"); err != nil || got != 0 {
			t.Errorf("after opening them %d alerts are unread (%v), want none", got, err)
		}
	})
}

func TestManyFollowedSeriesNeverHideTheAlertsAlreadyFound(t *testing.T) {
	h, session, users := slowAlerts(t, func(cfg *web.Config) { cfg.Sources.Details = slowSeries{delay: 250 * time.Millisecond} })
	for i := range 30 {
		if err := users.Follow(context.Background(), "1098765", store.FollowedSeries{TMDBID: 100 + i, Title: fmt.Sprint("Series ", i)}, true); err != nil {
			t.Fatal(err)
		}
	}
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		if got := bellCount(t, h, session); got != "1" {
			t.Errorf("the bell shows %q while 30 series are looked up, want the 1 unread alert", got)
		}
		if took := time.Since(start); took > 5*time.Second {
			t.Errorf("the bell waited %v for the series", took)
		}
	})
}

// A backend that hangs holds the bell only as long as the look for new
// alerts may take; the page it answers with at last is kept for the next.
func TestAHangingReleaseFeedDelaysTheBellOnlySoLong(t *testing.T) {
	feeds := releases.NewMemory(map[releases.Feed][]releases.Release{releases.Latest: {{ID: 438631, Title: "Dune", FoundAt: now}}})
	h, session, users := slowAlerts(t, func(cfg *web.Config) { cfg.Releases = slowFeeds{feeds, time.Minute} })
	if err := users.AddFavorite(context.Background(), "1098765", store.Favorite{Kind: "movie", TMDBID: 438631, Title: "Dune"}); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		if got := bellCount(t, h, session); got != "1" {
			t.Errorf("the bell shows %q while a feed hangs, want the 1 unread alert", got)
		}
		if took := time.Since(start); took > 5*time.Second {
			t.Errorf("the bell waited %v for the feed", took)
		}
		time.Sleep(time.Minute)
		if got := bellCount(t, h, session); got != "2" {
			t.Errorf("once the feed answered the bell shows %q, want 2 with Dune", got)
		}
		time.Sleep(time.Minute) // the reads still running end in the bubble
	})
}
