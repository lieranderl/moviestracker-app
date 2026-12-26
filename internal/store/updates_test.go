package store_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/store"
)

var duneInDV = store.Update{Feed: "dvmovies", TMDBID: 438631, Title: "Dune", Poster: "/d.jpg", FoundAt: now.Add(-2 * time.Hour)}

func TestAUserIsToldOnceAboutANewRelease(t *testing.T) {
	eachStore(t, func(t *testing.T, s store.Store, uid string, clock *time.Time) {
		ctx := context.Background()
		arrival := store.Update{Feed: "hdr10movies", TMDBID: 329865, Title: "Arrival", FoundAt: now.Add(-time.Hour)}
		if err := s.AddUpdates(ctx, uid, []store.Update{duneInDV, arrival}); err != nil {
			t.Fatal(err)
		}
		got, _, err := s.Updates(ctx, uid, "")
		if err != nil || len(got) != 2 || got[0].Title != "Arrival" || got[1].Title != "Dune" || got[0].Seen {
			t.Fatalf("Updates() = %+v, %v; want Arrival then Dune, unseen", got, err)
		}
		if err := s.MarkUpdatesSeen(ctx, uid, []string{got[0].ID(), got[1].ID()}); err != nil {
			t.Fatal(err)
		}
		// The backend finds Dune again: the user was already told.
		again := duneInDV
		again.FoundAt = now
		if err := s.AddUpdates(ctx, uid, []store.Update{again}); err != nil {
			t.Fatal(err)
		}
		got, _, _ = s.Updates(ctx, uid, "")
		for _, u := range got {
			if !u.Seen {
				t.Errorf("%s in %s is unseen again after the backend found it again", u.Title, u.Feed)
			}
		}
		if len(got) != 2 {
			t.Errorf("Updates() = %d, want the same 2", len(got))
		}
	})
}

func TestAnUpdateNeedsAKnownFeedAndMovie(t *testing.T) {
	eachStore(t, func(t *testing.T, s store.Store, uid string, _ *time.Time) {
		for _, u := range []store.Update{{Feed: "rumours", TMDBID: 1}, {Feed: "dvmovies", TMDBID: 0}} {
			if err := s.AddUpdates(context.Background(), uid, []store.Update{u}); err == nil {
				t.Errorf("AddUpdates(%+v) kept it", u)
			}
		}
	})
}

// manyUpdates are n updates of one feed, found a minute apart, the first
// found last; the last three are found at the same moment.
func manyUpdates(n int) []store.Update {
	out := make([]store.Update, n)
	for i := range out {
		at := now.Add(-time.Duration(i) * time.Minute)
		if i >= n-3 {
			at = now.Add(-time.Duration(n-3) * time.Minute)
		}
		out[i] = store.Update{Feed: "latesttorrentsmovies", TMDBID: i + 1, Title: fmt.Sprint("Movie ", i+1), FoundAt: at}
	}
	return out
}

// Updates come a page at a time, newest first: every update once, even
// those found at the same moment.
func TestUpdatesComeAPageAtATimeNewestFirst(t *testing.T) {
	eachStore(t, func(t *testing.T, s store.Store, uid string, _ *time.Time) {
		ctx := context.Background()
		if err := s.AddUpdates(ctx, uid, manyUpdates(130)); err != nil {
			t.Fatal(err)
		}
		first, next, err := s.Updates(ctx, uid, "")
		if err != nil || len(first) != 100 || next == "" || first[0].TMDBID != 1 || first[99].TMDBID != 100 {
			t.Fatalf("first page = %d updates (%v…), next %q, %v", len(first), first[:min(1, len(first))], next, err)
		}
		rest, last, err := s.Updates(ctx, uid, next)
		if err != nil || len(rest) != 30 || last != "" {
			t.Fatalf("second page = %d updates, next %q, %v; want the other 30 and no more", len(rest), last, err)
		}
		seen := map[int]bool{}
		for _, u := range append(first, rest...) {
			if seen[u.TMDBID] {
				t.Errorf("movie %d listed twice", u.TMDBID)
			}
			seen[u.TMDBID] = true
		}
		if len(seen) != 130 {
			t.Errorf("listed %d of 130 updates", len(seen))
		}
		if _, _, err := s.Updates(ctx, uid, "not a cursor"); err == nil {
			t.Error("a malformed cursor was accepted")
		}
	})
}

// A page can end among updates found at the same moment: the next one goes on
// with the rest of them.
func TestAPageOfUpdatesCanEndAmongThoseOfOneMoment(t *testing.T) {
	eachStore(t, func(t *testing.T, s store.Store, uid string, _ *time.Time) {
		ctx := context.Background()
		updates := manyUpdates(130)
		for i := range updates {
			updates[i].FoundAt = now
		}
		if err := s.AddUpdates(ctx, uid, updates); err != nil {
			t.Fatal(err)
		}
		first, next, err := s.Updates(ctx, uid, "")
		if err != nil || len(first) != 100 || next == "" {
			t.Fatalf("first page = %d updates, next %q, %v; want 100 and more", len(first), next, err)
		}
		rest, last, err := s.Updates(ctx, uid, next)
		if err != nil || len(rest) != 30 || last != "" {
			t.Fatalf("second page = %d updates, next %q, %v; want the other 30 and no more", len(rest), last, err)
		}
		seen := map[int]bool{}
		for _, u := range append(first, rest...) {
			seen[u.TMDBID] = true
		}
		if len(seen) != 130 {
			t.Errorf("listed %d of 130 updates", len(seen))
		}
	})
}

// Only the updates the user was shown become seen; the count of unseen
// ones covers every update, not just the newest page.
func TestOnlyTheUpdatesShownBecomeSeen(t *testing.T) {
	eachStore(t, func(t *testing.T, s store.Store, uid string, _ *time.Time) {
		ctx := context.Background()
		if err := s.AddUpdates(ctx, uid, manyUpdates(130)); err != nil {
			t.Fatal(err)
		}
		if n, err := s.UnseenUpdates(ctx, uid); err != nil || n != 130 {
			t.Fatalf("UnseenUpdates() = %d, %v; want 130", n, err)
		}
		page, _, _ := s.Updates(ctx, uid, "")
		ids := make([]string, len(page))
		for i, u := range page {
			ids[i] = u.ID()
		}
		if err := s.MarkUpdatesSeen(ctx, uid, ids); err != nil {
			t.Fatal(err)
		}
		if n, _ := s.UnseenUpdates(ctx, uid); n != 30 {
			t.Errorf("after the newest 100 were shown, %d unseen; want the older 30", n)
		}
		if err := s.MarkUpdatesSeen(ctx, uid, []string{"dvmovies-999999", "rumours-1"}); err != nil {
			t.Errorf("marking updates the user does not have: %v", err)
		}
		if n, _ := s.UnseenUpdates(ctx, uid); n != 30 {
			t.Errorf("marking unknown updates changed the count to %d", n)
		}
	})
}

// Mark all read covers the updates found up to when the user asked; one
// found later stays unseen. Other users' updates are untouched.
func TestMarkAllReadLeavesLaterUpdatesUnseen(t *testing.T) {
	eachStore(t, func(t *testing.T, s store.Store, uid string, _ *time.Time) {
		ctx := context.Background()
		other := uid + "-other"
		if err := s.AddUpdates(ctx, uid, manyUpdates(130)); err != nil {
			t.Fatal(err)
		}
		if err := s.AddUpdates(ctx, other, []store.Update{duneInDV}); err != nil {
			t.Fatal(err)
		}
		later := store.Update{Feed: "hdr10movies", TMDBID: 329865, Title: "Arrival", FoundAt: now.Add(time.Second)}
		if err := s.AddUpdates(ctx, uid, []store.Update{later}); err != nil {
			t.Fatal(err)
		}
		if err := s.MarkAllUpdatesSeen(ctx, uid, now); err != nil {
			t.Fatal(err)
		}
		if n, _ := s.UnseenUpdates(ctx, uid); n != 1 {
			t.Errorf("after Mark all read, %d unseen; want only the later Arrival", n)
		}
		if n, _ := s.UnseenUpdates(ctx, other); n != 1 {
			t.Errorf("another user's update was marked seen")
		}
	})
}

// Alerts remember how far they looked through each feed, for the library
// they looked for; saving replaces what was kept.
func TestAlertsRememberHowFarTheyLookedThroughTheFeeds(t *testing.T) {
	eachStore(t, func(t *testing.T, s store.Store, uid string, _ *time.Time) {
		ctx := context.Background()
		if c, err := s.AlertCheckpoints(ctx, uid); err != nil || c.Library != "" || len(c.Feeds) != 0 {
			t.Fatalf("a new user's checkpoints = %+v, %v; want none", c, err)
		}
		first := store.AlertCheckpoints{
			Library: "a", Feeds: map[string]time.Time{"dvmovies": now, "hdr10movies": now.Add(-time.Hour)},
			Known: map[string][]int{"dvmovies": {438631}, "hdr10movies": {329865, 438631}},
			Begun: map[string]store.BegunLook{"hdr10movies": {ID: "first", Newest: now, Pages: 3, Known: []int{438631}}},
		}
		if err := s.SaveAlertCheckpoints(ctx, uid, first); err != nil {
			t.Fatal(err)
		}
		next := store.AlertCheckpoints{
			Library: "b", Feeds: map[string]time.Time{"dvmovies": now.Add(time.Minute)},
			Known: map[string][]int{"dvmovies": {329865, 438631}},
			Begun: map[string]store.BegunLook{"latesttorrentsmovies": {ID: "second", Newest: now.Add(-time.Minute), Pages: 15, Known: []int{95396, 603}}},
		}
		if err := s.SaveAlertCheckpoints(ctx, uid, next); err != nil {
			t.Fatal(err)
		}
		got, err := s.AlertCheckpoints(ctx, uid)
		if err != nil {
			t.Fatal(err)
		}
		if got.Library != "b" || len(got.Feeds) != 1 || !got.Feeds["dvmovies"].Equal(now.Add(time.Minute)) {
			t.Errorf("checkpoints = %+v, want library b with dvmovies at %v only", got, now.Add(time.Minute))
		}
		if begun := got.Begun["latesttorrentsmovies"]; len(got.Begun) != 1 || begun.ID != "second" || begun.Pages != 15 || !begun.Newest.Equal(now.Add(-time.Minute)) {
			t.Errorf("looks cut short = %+v, want only the latest feed's, after 15 pages", got.Begun)
		}
		if len(got.Known) != 1 || !slices.Equal(got.Known["dvmovies"], []int{329865, 438631}) || !slices.Equal(got.Begun["latesttorrentsmovies"].Known, []int{95396, 603}) {
			t.Errorf("releases looked through = %+v and, cut short, %+v; want those saved last", got.Known, got.Begun)
		}
		got.Known["dvmovies"][0], got.Begun["latesttorrentsmovies"].Known[0] = 1, 1
		if again, err := s.AlertCheckpoints(ctx, uid); err != nil || again.Known["dvmovies"][0] != 329865 || again.Begun["latesttorrentsmovies"].Known[0] != 95396 {
			t.Errorf("changing the checkpoints read changed the kept ones: %+v (%v)", again, err)
		}
	})
}

// A user mutes a movie's release alerts and later unmutes it; muting one
// leaves the others alone.
func TestAUserMutesAMoviesAlerts(t *testing.T) {
	eachStore(t, func(t *testing.T, s store.Store, uid string, _ *time.Time) {
		ctx := context.Background()
		for _, m := range []store.MutedTitle{{TMDBID: 438631, Title: "Dune"}, {TMDBID: 329865, Title: "Arrival"}} {
			if err := s.MuteAlerts(ctx, uid, m, true); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.MuteAlerts(ctx, uid, store.MutedTitle{TMDBID: 329865}, false); err != nil {
			t.Fatal(err)
		}
		got, err := s.MutedAlerts(ctx, uid)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].TMDBID != 438631 || got[0].Title != "Dune" {
			t.Errorf("muted = %+v, want only Dune", got)
		}
	})
}

// A user turns a release feed's alerts off and on again; the others stay on.
func TestAUserChoosesWhichFeedsAlert(t *testing.T) {
	eachStore(t, func(t *testing.T, s store.Store, uid string, _ *time.Time) {
		ctx := context.Background()
		for _, feed := range []string{"latesttorrentsmovies", "hdr10movies"} {
			if err := s.SetAlertFeed(ctx, uid, feed, false); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.SetAlertFeed(ctx, uid, "hdr10movies", true); err != nil {
			t.Fatal(err)
		}
		feeds, err := s.AlertFeeds(ctx, uid)
		if err != nil {
			t.Fatal(err)
		}
		if !feeds["latesttorrentsmovies"].Off || feeds["hdr10movies"].Off || !feeds["hdr10movies"].On.Equal(now) || feeds["dvmovies"].Off {
			t.Errorf("feeds = %+v, want trackers off and HDR10 on again since now", feeds)
		}
	})
}

// Each aired episode of a followed series is its own alert, kept once.
func TestEachAiredEpisodeIsItsOwnAlert(t *testing.T) {
	eachStore(t, func(t *testing.T, s store.Store, uid string, _ *time.Time) {
		ctx := context.Background()
		e4 := store.Update{Feed: store.EpisodesFeed, TMDBID: 95396, Episode: "S02E04", Title: "Severance", FoundAt: now.Add(-time.Hour)}
		e5 := e4
		e5.Episode, e5.FoundAt = "S02E05", now
		for range 2 {
			if err := s.AddUpdates(ctx, uid, []store.Update{e4, e5}); err != nil {
				t.Fatal(err)
			}
		}
		got, _, err := s.Updates(ctx, uid, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || got[0].Episode != "S02E05" || got[1].Episode != "S02E04" {
			t.Errorf("episode alerts = %+v, want S02E05 then S02E04, once each", got)
		}
	})
}
