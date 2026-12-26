package web_test

import (
	"context"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/lieranderl/moviestracker-app/internal/store"
	"github.com/lieranderl/moviestracker-app/internal/web"
)

// readOnlyStore is a user store that takes no change, as Firestore when its
// writes fail.
type readOnlyStore struct{ *store.Memory }

var errReadOnly = errors.New("firestore: unavailable")

func (readOnlyStore) SetTitleState(context.Context, string, store.TitleState) error {
	return errReadOnly
}
func (readOnlyStore) SaveReview(context.Context, string, store.Review) error { return errReadOnly }
func (readOnlyStore) Follow(context.Context, string, store.FollowedSeries, bool) error {
	return errReadOnly
}
func (readOnlyStore) AddFavorite(context.Context, string, store.Favorite) error { return errReadOnly }
func (readOnlyStore) RemoveFavorite(context.Context, string, string, int) error { return errReadOnly }
func (readOnlyStore) MuteAlerts(context.Context, string, store.MutedTitle, bool) error {
	return errReadOnly
}
func (readOnlyStore) SetAlertFeed(context.Context, string, string, bool) error { return errReadOnly }
func (readOnlyStore) AddToList(context.Context, string, string, store.ListTitle) error {
	return errReadOnly
}
func (readOnlyStore) RemoveFromList(context.Context, string, string, string, int) error {
	return errReadOnly
}
func (readOnlyStore) MarkEpisodes(context.Context, string, int, int, []int, bool) error {
	return errReadOnly
}
func (readOnlyStore) SetFeedback(context.Context, string, store.Feedback, store.TitleRef, bool) error {
	return errReadOnly
}
func (readOnlyStore) ResetFeedback(context.Context, string) error            { return errReadOnly }
func (readOnlyStore) RemoveCustomList(context.Context, string, string) error { return errReadOnly }
func (readOnlyStore) ShareList(context.Context, string, string, bool) (store.CustomList, error) {
	return store.CustomList{}, errReadOnly
}
func (readOnlyStore) RemoveTorrentServer(context.Context, string, string) error { return errReadOnly }

// wantUnsaved fails unless res tells the user why their change was not
// saved: in the page's toast, and with a status whose body Datastar reads.
func wantUnsaved(t *testing.T, what string, res *httptest.ResponseRecorder, why string) {
	t.Helper()
	body := html.UnescapeString(res.Body.String())
	if res.Code != http.StatusOK || !strings.Contains(body, `"_quickToast":"`+why+`"`) || !strings.Contains(body, `"_quickError":true`) {
		t.Errorf("%s = %d, want the toast to say %q:\n%s", what, res.Code, why, body)
	}
}

const (
	tmdbSilent = "TMDB is not responding right now. Please try again."
	notSaved   = "The change could not be saved. Please try again."
)

func TestAUserIsToldWhenTheirChangeWasNotSaved(t *testing.T) {
	cfg := withTMDB(t, newGoogle(t).config())
	users := store.NewMemory()
	cfg.Store = readOnlyStore{users}
	h := web.New(cfg)
	session := signIn(t, h)
	l, err := users.CreateCustomList(context.Background(), "1098765", "Weekend")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ method, path, why string }{
		{http.MethodPost, "/api/titles/state?type=movie&id=438631&state=want", notSaved},
		{http.MethodDelete, "/api/titles/state?type=movie&id=438631", notSaved},
		{http.MethodPost, "/api/follow?id=95396", notSaved},
		{http.MethodDelete, "/api/follow?id=95396", notSaved},
		{http.MethodPost, "/api/favorites?type=movie&id=438631", "The favourite could not be saved. Please try again."},
		{http.MethodDelete, "/api/favorites?type=movie&id=438631", "The favourite could not be removed. Please try again."},
		{http.MethodPost, "/api/alerts/mute?id=438631&on=1", notSaved},
		{http.MethodPost, "/api/alerts/feeds?feed=hdr10movies&on=0", notSaved},
		{http.MethodDelete, "/api/lists/" + l.ID + "/titles?type=movie&id=438631", notSaved},
		{http.MethodDelete, "/api/lists/" + l.ID + "/titles?type=movie&id=438631&from=list", notSaved},
		{http.MethodDelete, "/api/lists/" + l.ID, notSaved},
		{http.MethodPost, "/api/lists/" + l.ID + "/share", notSaved},
		{http.MethodPost, "/api/episodes?tv=95396&season=1&episode=1&watched=1", notSaved},
		{http.MethodPost, "/api/episodes/season?tv=95396&season=1&watched=0", notSaved},
		{http.MethodPost, "/api/recommendations/feedback?type=movie&id=438631&feedback=notInterested&on=1", notSaved},
		{http.MethodPost, "/api/recommendations/feedback?type=movie&id=438631&feedback=moreLikeThis&on=1", notSaved},
		{http.MethodPost, "/api/recommendations/feedback/reset", notSaved},
		{http.MethodDelete, "/api/torrservers/abc", "The server could not be removed. Please try again."},
	} {
		wantUnsaved(t, tc.method+" "+tc.path, send(t, h, tc.method, tc.path, session), tc.why)
	}
	wantUnsaved(t, "saving a note", sendSignals(t, h, http.MethodPost, "/api/titles/review?type=movie&id=438631", `{"reviewRating":0,"reviewNote":"Anna recommends it"}`, session), notSaved)
	for _, page := range []string{"/", "/movie/438631", "/tv/95396", "/alerts", "/lists/c/" + l.ID, "/torrents"} {
		if !strings.Contains(getWith(t, h, page, session).Body.String(), `data-text="$_quickToast"`) {
			t.Errorf("%s has no toast to say so", page)
		}
	}
}

func TestAUserIsToldWhenTMDBKeepsAChangeFromBeingSaved(t *testing.T) {
	cfg := tmdbDown(t, newGoogle(t).config())
	users := store.NewMemory()
	cfg.Store = users
	h := web.New(cfg)
	session := signIn(t, h)
	l, err := users.CreateCustomList(context.Background(), "1098765", "Weekend")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"/api/titles/state?type=movie&id=438631&state=want",
		"/api/follow?id=95396",
		"/api/favorites?type=movie&id=438631",
		"/api/lists/" + l.ID + "/titles?type=movie&id=438631",
		"/api/episodes?tv=95396&season=1&episode=1&watched=1",
		"/api/episodes/season?tv=95396&season=1&watched=1",
	} {
		wantUnsaved(t, "POST "+path, send(t, h, http.MethodPost, path, session), tmdbSilent)
	}
	wantUnsaved(t, "saving a note", sendSignals(t, h, http.MethodPost, "/api/titles/review?type=movie&id=438631", `{"reviewRating":0,"reviewNote":"Anna recommends it"}`, session), tmdbSilent)
}

func TestAUserIsToldWhenTheirNoteIsTooLong(t *testing.T) {
	h, session, _ := favorites(t)
	note := `{"reviewRating":0,"reviewNote":"` + strings.Repeat("a", 2001) + `"}`
	wantUnsaved(t, "a note of 2001 characters", sendSignals(t, h, http.MethodPost, "/api/titles/review?type=movie&id=438631", note, session), "A note has at most 2000 characters.")
}

// The stars show a pick the moment it is made, and an earlier "Saved" stays
// beside them: after a save that failed they go back to what is kept, so that
// the same star can be picked again and a later note does not carry a rating
// that was never saved. The note being typed is not kept anywhere else, so
// it stays as it is.
func TestAFailedReviewShowsTheRatingThatIsKept(t *testing.T) {
	const path = "/api/titles/review?type=movie&id=438631"
	for _, tc := range []struct {
		what, signals, why string
		cfg                func(*testing.T, web.Config) web.Config
		failing            bool
	}{
		{"picking 6 while TMDB is down", `{"reviewRating":6,"reviewNote":"typed"}`, tmdbSilent, tmdbDown, false},
		{"picking 6 while the store takes no change", `{"reviewRating":6,"reviewNote":"typed"}`, notSaved, withTMDB, true},
		{"clearing the rating while the store takes no change", `{"reviewRating":0,"reviewNote":"typed"}`, notSaved, withTMDB, true},
		{"a note that is too long", `{"reviewRating":8,"reviewNote":"` + strings.Repeat("a", 2001) + `"}`, "A note has at most 2000 characters.", withTMDB, false},
	} {
		users := store.NewMemory()
		if err := users.SaveReview(context.Background(), "1098765", store.Review{Kind: "movie", TMDBID: 438631, Title: "Dune", Rating: 8, Note: "kept"}); err != nil {
			t.Fatal(err)
		}
		cfg := tc.cfg(t, newGoogle(t).config())
		cfg.Store = users
		if tc.failing {
			cfg.Store = readOnlyStore{users}
		}
		h := web.New(cfg)
		res := sendSignals(t, h, http.MethodPost, path, tc.signals, signIn(t, h))
		wantUnsaved(t, tc.what, res, tc.why)
		body := html.UnescapeString(res.Body.String())
		// Only new stars show the kept one: a morph leaves the pick, as it
		// does a box in Add to list.
		if !strings.Contains(body, "data: mode replace\ndata: elements <div id=\"title-review\"") || !strings.Contains(body, `aria-label="8 of 10" checked`) || !strings.Contains(body, "8/10") {
			t.Errorf("%s does not show the 8 that is kept:\n%s", tc.what, body)
		}
		if strings.Contains(body, "Saved") {
			t.Errorf("%s still says Saved:\n%s", tc.what, body)
		}
		if !strings.Contains(body, `{"reviewRating":8}`) {
			t.Errorf("%s leaves a rating that was not saved for the next save to send:\n%s", tc.what, body)
		}
	}
}

// When what is kept cannot be read back either, the page does not know
// which star to show: it offers to send the same change again, which loads
// nothing over the note being typed.
func TestAFailedReviewOffersARetryWhenItCannotBeReadBack(t *testing.T) {
	cfg := withTMDB(t, newGoogle(t).config())
	cfg.Store = unansweringReviews{readOnlyStore{store.NewMemory()}}
	h := web.New(cfg)
	res := sendSignals(t, h, http.MethodPost, "/api/titles/review?type=movie&id=438631", `{"reviewRating":6,"reviewNote":"typed"}`, signIn(t, h))
	wantUnsaved(t, "picking 6 while the store does not answer", res, notSaved)
	body := html.UnescapeString(res.Body.String())
	if !strings.Contains(body, `<div id="title-review" role="alert"`) || !strings.Contains(body, "Retry") || !strings.Contains(body, "@post('/api/titles/review?type=movie&id=438631'") {
		t.Errorf("a change that failed is not offered again:\n%s", body)
	}
	if strings.Contains(body, "Saved") || strings.Contains(body, "reviewRating\":") || strings.Contains(body, "reviewNote\":") {
		t.Errorf("the page says Saved, or loses the rating or note to send again:\n%s", body)
	}
}

// unansweringReviews takes no change and cannot read reviews either.
type unansweringReviews struct{ readOnlyStore }

func (unansweringReviews) Review(context.Context, string, string, int) (store.Review, error) {
	return store.Review{}, errReadOnly
}

// A box in Add to list is ticked by the click alone, which changes nothing
// a morph compares: only a new menu shows it as the list is kept.
func TestAddToListShowsTheListsAsKeptAfterAFailedChange(t *testing.T) {
	const newMenu = "data: mode replace\ndata: elements <ul id=\"list-picker\""
	setUp := func(cfg web.Config, s store.Store, users *store.Memory) (http.Handler, *httptest.ResponseRecorder, string) {
		t.Helper()
		cfg.Store = s
		h := web.New(cfg)
		l, err := users.CreateCustomList(context.Background(), "1098765", "Weekend")
		if err != nil {
			t.Fatal(err)
		}
		return h, signIn(t, h), l.ID
	}
	check := func(what string, res *httptest.ResponseRecorder, id, ticked string) {
		t.Helper()
		if body := res.Body.String(); !strings.Contains(body, newMenu) || !strings.Contains(body, `data-list="`+id+`" aria-checked="`+ticked+`"`) {
			t.Errorf("%s: want a new menu with the box ticked = %s:\n%s", what, ticked, body)
		}
	}

	users := store.NewMemory()
	h, session, id := setUp(tmdbDown(t, newGoogle(t).config()), users, users)
	check("adding while TMDB is down", send(t, h, http.MethodPost, "/api/lists/"+id+"/titles?type=movie&id=438631", session), id, "false")

	users = store.NewMemory()
	h, session, id = setUp(withTMDB(t, newGoogle(t).config()), readOnlyStore{users}, users)
	check("adding while the store takes no change", send(t, h, http.MethodPost, "/api/lists/"+id+"/titles?type=movie&id=438631", session), id, "false")
	if err := users.AddToList(context.Background(), "1098765", id, store.ListTitle{Kind: "movie", TMDBID: 438631, Title: "Dune"}); err != nil {
		t.Fatal(err)
	}
	check("taking out while the store takes no change", send(t, h, http.MethodDelete, "/api/lists/"+id+"/titles?type=movie&id=438631", session), id, "true")

	users = store.NewMemory()
	h, session, id = setUp(withTMDB(t, newGoogle(t).config()), users, users)
	for n := range 500 {
		if err := users.AddToList(context.Background(), "1098765", id, store.ListTitle{Kind: "movie", TMDBID: n + 1, Title: "Film"}); err != nil {
			t.Fatal(err)
		}
	}
	full := send(t, h, http.MethodPost, "/api/lists/"+id+"/titles?type=movie&id=438631", session)
	check("adding to a full list", full, id, "false")
	if !strings.Contains(full.Body.String(), "This list has 500 titles already.") {
		t.Errorf("adding to a full list does not say why it failed:\n%s", full.Body)
	}
}

// The control a user changed is replaced to show what is kept, and the
// keyboard's focus goes with the old one: the new one takes it back, unless
// the user has moved on.
func TestAFailedChangeKeepsTheKeyboardWhereItWas(t *testing.T) {
	const takesFocus = ` data-init="document.activeElement === document.body && el.focus()"`
	const review, uid = "/api/titles/review?type=movie&id=438631", "1098765"
	cfg := withTMDB(t, newGoogle(t).config())
	users := store.NewMemory()
	cfg.Store = readOnlyStore{users}
	h := web.New(cfg)
	cfg.Store = users
	saving := web.New(cfg)
	session := signIn(t, h)
	var ids []string
	for _, name := range []string{"Weekend", "Kids", "Gone"} {
		l, err := users.CreateCustomList(context.Background(), uid, name)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, l.ID)
	}
	weekend, kids, gone := ids[0], ids[1], ids[2]
	if err := users.RemoveCustomList(context.Background(), uid, gone); err != nil {
		t.Fatal(err)
	}
	// focused is the one control of res that takes the focus.
	focused := func(what string, res *httptest.ResponseRecorder) string {
		t.Helper()
		body := html.UnescapeString(res.Body.String())
		var found []string
		for _, input := range regexp.MustCompile(`<input[^>]*>`).FindAllString(body, -1) {
			if strings.Contains(input, takesFocus) {
				found = append(found, input)
			}
		}
		if len(found) != 1 || strings.Count(body, "el.focus()") != 1 {
			t.Errorf("%s: %d controls take the focus, want one:\n%s", what, len(found), body)
			return ""
		}
		return found[0]
	}
	titles := func(list string) string { return "/api/lists/" + list + "/titles?type=movie&id=438631" }

	for _, id := range []string{weekend, kids} {
		if box := focused("ticking a list", send(t, h, http.MethodPost, titles(id), session)); !strings.Contains(box, `data-list="`+id+`"`) {
			t.Errorf("ticking list %s moves the focus to %s", id, box)
		}
	}
	first := regexp.MustCompile(`data-list="[^"]*"`).FindString(send(t, h, http.MethodGet, "/api/lists/title?type=movie&id=438631", session).Body.String())
	if box := focused("ticking a list that is gone", send(t, saving, http.MethodPost, titles(gone), session)); first == "" || !strings.Contains(box, first) {
		t.Errorf("ticking a list that is gone moves the focus to %s, want the first list, %s", box, first)
	}

	if star := focused("picking 6 with no rating kept", sendSignals(t, h, http.MethodPost, review, `{"reviewRating":6,"reviewNote":""}`, session)); !strings.Contains(star, `aria-label="1 of 10"`) {
		t.Errorf("picking a star with none kept moves the focus to %s", star)
	}
	if err := users.SaveReview(context.Background(), uid, store.Review{Kind: "movie", TMDBID: 438631, Title: "Dune", Rating: 8}); err != nil {
		t.Fatal(err)
	}
	if star := focused("picking 6 with 8 kept", sendSignals(t, h, http.MethodPost, review, `{"reviewRating":6,"reviewNote":""}`, session)); !strings.Contains(star, `aria-label="8 of 10" checked`) {
		t.Errorf("picking a star with 8 kept moves the focus to %s", star)
	}

	// Nothing else moves the focus: not loading the controls, not a change
	// that was saved, not a new list that was not made.
	for what, res := range map[string]*httptest.ResponseRecorder{
		"loading the lists":  send(t, h, http.MethodGet, "/api/lists/title?type=movie&id=438631", session),
		"loading the rating": send(t, h, http.MethodGet, review, session),
		"a saved tick":       send(t, saving, http.MethodPost, titles(weekend), session),
		"a saved rating":     sendSignals(t, saving, http.MethodPost, review, `{"reviewRating":6,"reviewNote":""}`, session),
		"a list not made":    sendSignals(t, web.New(tmdbDown(t, cfg)), http.MethodPost, "/api/lists?type=movie&id=438631", `{"listName":"New"}`, session),
	} {
		if body := res.Body.String(); res.Code != http.StatusOK || strings.Contains(body, "focus()") {
			t.Errorf("%s = %d and moves the focus:\n%s", what, res.Code, body)
		}
	}
}

// A list made from a title's page is for that title: when the title cannot
// be looked up there is no list either, however often the user tries.
func TestNoListIsMadeWithoutTheTitleItIsFor(t *testing.T) {
	cfg := tmdbDown(t, newGoogle(t).config())
	users := store.NewMemory()
	cfg.Store = users
	h := web.New(cfg)
	session := signIn(t, h)
	for range 2 {
		wantUnsaved(t, "making a list while TMDB is down", sendSignals(t, h, http.MethodPost, "/api/lists?type=movie&id=438631", `{"listName":"Weekend"}`, session), tmdbSilent)
	}
	if lists, _ := users.CustomLists(context.Background(), "1098765"); len(lists) != 0 {
		t.Errorf("trying twice while TMDB is down left %+v", lists)
	}

	users = store.NewMemory()
	cfg = withTMDB(t, newGoogle(t).config())
	cfg.Store = users
	h = web.New(cfg)
	if res := sendSignals(t, h, http.MethodPost, "/api/lists?type=movie&id=1", `{"listName":"Weekend"}`, signIn(t, h)); res.Code != http.StatusNotFound {
		t.Errorf("a list for a movie TMDB does not have = %d, want 404", res.Code)
	}
	if lists, _ := users.CustomLists(context.Background(), "1098765"); len(lists) != 0 {
		t.Errorf("a movie TMDB does not have left %+v", lists)
	}
}

// The store may take the new list and then no more: the title goes in with
// the list, not after it.
func TestAListAndItsTitleAreKeptTogether(t *testing.T) {
	cfg := withTMDB(t, newGoogle(t).config())
	users := store.NewMemory()
	cfg.Store = readOnlyStore{users}
	h := web.New(cfg)
	sendSignals(t, h, http.MethodPost, "/api/lists?type=movie&id=438631", `{"listName":"Weekend"}`, signIn(t, h))
	lists, _ := users.CustomLists(context.Background(), "1098765")
	if len(lists) != 1 || len(lists[0].Titles) != 1 || lists[0].Titles[0].Title != "Dune" {
		t.Errorf("a list was kept without its title: %+v", lists)
	}
}

// When neither the change nor the lists can be read back, the menu stays:
// an empty one would say there are no lists.
func TestAddToListKeepsItsListsWhenTheyCannotBeReadBack(t *testing.T) {
	cfg := tmdbDown(t, newGoogle(t).config())
	users := store.NewMemory()
	cfg.Store = unreadableLists{users}
	h := web.New(cfg)
	session := signIn(t, h)
	res := send(t, h, http.MethodPost, "/api/lists/abc/titles?type=movie&id=438631", session)
	wantUnsaved(t, "adding with the lists unreadable", res, tmdbSilent)
	if strings.Contains(res.Body.String(), "list-picker") {
		t.Errorf("the menu lost its lists:\n%s", res.Body)
	}
}

type unreadableLists struct{ *store.Memory }

func (unreadableLists) CustomLists(context.Context, string) ([]store.CustomList, error) {
	return nil, errReadOnly
}

// A feed's switch goes back to what is kept when turning it failed, which
// another page may have changed meanwhile; when that cannot be read, to what
// it was before the click.
func TestAFeedsSwitchGoesBackWhenItWasNotSaved(t *testing.T) {
	for _, tc := range []struct {
		what            string
		off, unreadable bool   // what is kept, and whether it can be read
		click, goesBack string // ?on=, and what the switch then shows
	}{
		{"turning a feed off that is on", false, false, "0", "true"},
		{"turning a feed on that is off", true, false, "1", "false"},
		{"turning a feed off that is off already", true, false, "0", "false"},
		{"turning a feed on that is on already", false, false, "1", "true"},
		{"turning a feed off with nothing to read", true, true, "0", "true"},
		{"turning a feed on with nothing to read", false, true, "1", "false"},
	} {
		users := store.NewMemory()
		if err := users.SetAlertFeed(context.Background(), "1098765", "hdr10movies", !tc.off); err != nil {
			t.Fatal(err)
		}
		cfg := withTMDB(t, newGoogle(t).config())
		cfg.Store = readOnlyStore{users}
		if tc.unreadable {
			cfg.Store = unreadableFeeds{readOnlyStore{users}}
		}
		h := web.New(cfg)
		body := send(t, h, http.MethodPost, "/api/alerts/feeds?feed=hdr10movies&on="+tc.click, signIn(t, h)).Body.String()
		if !strings.Contains(body, `"_feedsOn":{"hdr10movies":`+tc.goesBack+`}`) {
			t.Errorf("%s: want the switch to show %s:\n%s", tc.what, tc.goesBack, body)
		}
	}
}

type unreadableFeeds struct{ readOnlyStore }

func (unreadableFeeds) AlertFeeds(context.Context, string) (map[string]store.AlertFeed, error) {
	return nil, errReadOnly
}

// Turning a feed on and off are two requests, and the slower one's answer
// would have the last word: a switch takes no click while its own runs. It
// is not disabled for that, which would take the keyboard's focus away.
func TestAFeedsSwitchWaitsForItsOwnAnswer(t *testing.T) {
	h, session, _ := favorites(t)
	page := html.UnescapeString(getWith(t, h, "/alerts", session).Body.String())
	input := regexp.MustCompile(`<input[^>]*data-bind="_feedsOn\.hdr10movies"[^>]*>`).FindString(page)
	for _, want := range []string{
		`data-indicator="_feedBusy.hdr10movies"`,
		`data-on:click="$_feedBusy.hdr10movies && evt.preventDefault()"`,
		`data-attr:aria-disabled="$_feedBusy.hdr10movies ? 'true' : null"`,
	} {
		if !strings.Contains(input, want) {
			t.Errorf("the HDR10 switch lacks %s:\n%s", want, input)
		}
	}
	if strings.Contains(input, "data-attr:disabled") {
		t.Errorf("the HDR10 switch is disabled while it waits:\n%s", input)
	}
}
