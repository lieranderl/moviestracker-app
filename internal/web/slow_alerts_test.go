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
