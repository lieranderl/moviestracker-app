package web_test

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func TestAUserMakesAListAndOpensItFromMyLists(t *testing.T) {
	h, session, users := favorites(t)
	res := sendSignals(t, h, http.MethodPost, "/api/lists", `{"listName":"Sci-fi nights"}`, session)
	lists, _ := users.CustomLists(context.Background(), "1098765")
	if res.Code != http.StatusOK || len(lists) != 1 || lists[0].Name != "Sci-fi nights" {
		t.Fatalf("making a list = %d, kept %+v", res.Code, lists)
	}
	href := "/lists/c/" + lists[0].ID
	if !strings.Contains(res.Body.String(), `"redirectUrl":"`+href+`"`) {
		t.Errorf("making a list did not open it:\n%s", res.Body)
	}
	page := html.UnescapeString(getWith(t, h, href, session).Body.String())
	for _, want := range []string{"Sci-fi nights", "This list is empty", "@get('/api/lists/tabs?active=" + lists[0].ID + "')"} {
		if !strings.Contains(page, want) {
			t.Errorf("the new list's page lacks %q", want)
		}
	}
	tabs := html.UnescapeString(send(t, h, http.MethodGet, "/api/lists/tabs?active="+lists[0].ID, session).Body.String())
	if !strings.Contains(tabs, `href="`+href+`" role="tab" aria-selected="true"`) || !strings.Contains(tabs, "Sci-fi nights") {
		t.Errorf("My lists' tabs do not show the list as open:\n%s", tabs)
	}
	// DaisyUI styles a tab only as a direct child of .tabs: the whole tab
	// bar is patched, the fixed tabs with the user's own.
	if !strings.Contains(tabs, `<nav id="list-tabs" role="tablist"`) || !strings.Contains(tabs, `href="/lists/want" role="tab"`) || strings.Contains(tabs, `class="contents"`) {
		t.Errorf("the user's lists are not tabs of the tab bar itself:\n%s", tabs)
	}
	if page := html.UnescapeString(getWith(t, h, "/lists/want", session).Body.String()); !strings.Contains(page, "@get('/api/lists/tabs?active=want')") {
		t.Error("Want to watch does not ask for the user's own lists as tabs")
	}
}

func TestAUserAddsAMovieToTheirListFromItsPage(t *testing.T) {
	h, session, users := favorites(t)
	ctx := context.Background()
	l, err := users.CreateCustomList(ctx, "1098765", "Sci-fi nights")
	if err != nil {
		t.Fatal(err)
	}
	if page := html.UnescapeString(getWith(t, h, "/movie/438631", session).Body.String()); !strings.Contains(page, "@get('/api/lists/title?type=movie&id=438631')") {
		t.Error("the movie page does not ask which lists Dune is in")
	}
	picker := html.UnescapeString(send(t, h, http.MethodGet, "/api/lists/title?type=movie&id=438631", session).Body.String())
	if !strings.Contains(picker, "Sci-fi nights") || !strings.Contains(picker, `data-list="`+l.ID+`" aria-checked="false"`) {
		t.Errorf("the picker does not offer the list, unticked:\n%s", picker)
	}
	itemURL := "/api/lists/" + l.ID + "/titles?type=movie&id=438631"
	picker = html.UnescapeString(send(t, h, http.MethodPost, itemURL, session).Body.String())
	if !strings.Contains(picker, `data-list="`+l.ID+`" aria-checked="true"`) {
		t.Errorf("after adding Dune the picker is:\n%s", picker)
	}
	kept, _, _ := users.CustomList(ctx, "1098765", l.ID)
	if len(kept.Titles) != 1 || kept.Titles[0].Title != "Dune" || kept.Titles[0].Poster != "/d.jpg" {
		t.Fatalf("the list keeps %+v, want Dune as TMDB names it", kept.Titles)
	}
	page := html.UnescapeString(getWith(t, h, "/lists/c/"+l.ID, session).Body.String())
	if !strings.Contains(page, `href="/movie/438631"`) || !strings.Contains(page, "@delete('"+itemURL+"&from=list')") {
		t.Errorf("the list page does not show Dune with a way to take it out")
	}
	res := html.UnescapeString(send(t, h, http.MethodDelete, itemURL+"&from=list", session).Body.String())
	if !strings.Contains(res, `id="custom-list"`) || !strings.Contains(res, ">0</span>") || !strings.Contains(res, "This list is empty") {
		t.Errorf("taking Dune out on the list page did not show the list empty, counting 0:\n%s", res)
	}
	if kept, _, _ := users.CustomList(ctx, "1098765", l.ID); len(kept.Titles) != 0 {
		t.Errorf("the list still keeps %+v", kept.Titles)
	}
}

// The list changed last comes first, so rows trade places after a change:
// each is known by its list, or the browser would leave the ticks and the
// keyboard's focus where they were, on another list.
func TestEachListInThePickerIsKnownByItsRow(t *testing.T) {
	h, session, users := favorites(t)
	var ids []string
	for _, name := range []string{"Weekend", "Kids"} {
		l, err := users.CreateCustomList(context.Background(), "1098765", name)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, l.ID)
	}
	for _, method := range []string{http.MethodPost, http.MethodDelete} {
		body := html.UnescapeString(send(t, h, method, "/api/lists/"+ids[0]+"/titles?type=movie&id=438631", session).Body.String())
		for _, id := range ids {
			_, row, ok := strings.Cut(body, `<li id="list-pick-`+id+`">`)
			if row, _, _ = strings.Cut(row, "</li>"); !ok || !strings.Contains(row, `data-list="`+id+`"`) {
				t.Errorf("%s: the row of list %s is not known by its list:\n%s", method, id, body)
			}
		}
	}
}

// Why a change failed is no longer so once a later one was saved.
func TestASavedChangeClearsWhyTheLastOneFailed(t *testing.T) {
	h, session, users := favorites(t)
	l, err := users.CreateCustomList(context.Background(), "1098765", "Weekend")
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []struct{ method, path, signals string }{
		{http.MethodPost, "/api/lists/" + l.ID + "/titles?type=movie&id=438631", ""},
		{http.MethodDelete, "/api/lists/" + l.ID + "/titles?type=movie&id=438631", ""},
		{http.MethodPost, "/api/lists?type=movie&id=438631", `{"listName":"Kids"}`},
	} {
		if body := sendSignals(t, h, change.method, change.path, change.signals, session).Body.String(); !strings.Contains(body, `<div id="new-list-error"></div>`) {
			t.Errorf("%s %s leaves an earlier reason in the dialog:\n%s", change.method, change.path, body)
		}
	}
}

func TestAUserMakesAListForAMovieFromItsPage(t *testing.T) {
	h, session, users := favorites(t)
	res := sendSignals(t, h, http.MethodPost, "/api/lists?type=movie&id=438631", `{"listName":"To show Anna"}`, session)
	lists, _ := users.CustomLists(context.Background(), "1098765")
	if len(lists) != 1 || len(lists[0].Titles) != 1 || lists[0].Titles[0].Title != "Dune" {
		t.Fatalf("making a list from Dune's page kept %+v", lists)
	}
	body := html.UnescapeString(res.Body.String())
	if !strings.Contains(body, `data-list="`+lists[0].ID+`" aria-checked="true"`) || strings.Contains(body, "redirectUrl") {
		t.Errorf("the picker should show the new list ticked, staying on the page:\n%s", body)
	}
}

func TestAUserCannotSeeOrChangeAnotherUsersList(t *testing.T) {
	h, session, users := favorites(t)
	theirs, err := users.CreateCustomList(context.Background(), "someone-else", "Private")
	if err != nil {
		t.Fatal(err)
	}
	if res := getWith(t, h, "/lists/c/"+theirs.ID, session); res.Code != http.StatusNotFound {
		t.Errorf("another user's list page = %d, want 404", res.Code)
	}
	// Answered as for a list that does not exist, which tells nothing of theirs.
	stamp := regexp.MustCompile(`"_quickID":\d+`) // the time of the answer
	for _, change := range []struct{ method, path string }{
		{http.MethodPost, "/titles?type=movie&id=438631"},
		{http.MethodDelete, "/titles?type=movie&id=438631&from=list"},
		{http.MethodPost, "/share"},
		{http.MethodDelete, ""},
	} {
		answer := func(list string) string {
			res := send(t, h, change.method, "/api/lists/"+list+change.path, session)
			return fmt.Sprint(res.Code, stamp.ReplaceAllString(res.Body.String(), ""))
		}
		if got, want := answer(theirs.ID), answer("no-such-list"); got != want || strings.Contains(got, "Private") {
			t.Errorf("%s %s of another user's list answers\n%s\nwant, as for no list,\n%s", change.method, change.path, got, want)
		}
	}
	if kept, _, _ := users.CustomList(context.Background(), "someone-else", theirs.ID); kept.Name != "Private" || len(kept.Titles) != 0 {
		t.Errorf("their list is now %+v", kept)
	}
}

// A page that was open before its list was deleted, in another tab or on
// another device, still offers it: what is done there is refused in words,
// since Datastar drops the body of a 404.
func TestAUserIsToldThatAListIsGone(t *testing.T) {
	h, session, users := favorites(t)
	gone, err := users.CreateCustomList(context.Background(), "1098765", "Weekend")
	if err != nil {
		t.Fatal(err)
	}
	kept, err := users.CreateCustomList(context.Background(), "1098765", "Kids")
	if err != nil {
		t.Fatal(err)
	}
	if err := users.RemoveCustomList(context.Background(), "1098765", gone.ID); err != nil {
		t.Fatal(err)
	}
	const why = "This list is gone."
	list := "/api/lists/" + gone.ID

	add := send(t, h, http.MethodPost, list+"/titles?type=movie&id=438631", session)
	if body := add.Body.String(); add.Code != http.StatusOK || !strings.Contains(body, `<div id="new-list-error" role="alert"`) || !strings.Contains(body, why) {
		t.Errorf("ticking it = %d, want the dialog to say %q:\n%s", add.Code, why, body)
	}
	takeOut := send(t, h, http.MethodDelete, list+"/titles?type=movie&id=438631", session)
	wantUnsaved(t, "unticking it", takeOut, why)
	for what, res := range map[string]*httptest.ResponseRecorder{"ticking": add, "unticking": takeOut} {
		if body := res.Body.String(); !strings.Contains(body, "data: mode replace\ndata: elements <ul id=\"list-picker\"") || !strings.Contains(body, kept.ID) || strings.Contains(body, gone.ID) {
			t.Errorf("%s it should leave the lists that are kept:\n%s", what, body)
		}
	}

	fromPage := send(t, h, http.MethodDelete, list+"/titles?type=movie&id=438631&from=list", session)
	wantUnsaved(t, "taking a title out on its page", fromPage, why)
	if strings.Contains(fromPage.Body.String(), "list-picker") {
		t.Errorf("the list's page was sent a title's menu:\n%s", fromPage.Body)
	}
	wantUnsaved(t, "sharing it", send(t, h, http.MethodPost, list+"/share", session), why)
	wantUnsaved(t, "no longer sharing it", send(t, h, http.MethodDelete, list+"/share", session), why)

	if res := send(t, h, http.MethodDelete, list, session); !strings.Contains(res.Body.String(), `"redirectUrl":"/lists/want"`) {
		t.Errorf("deleting it again = %d, want My lists as after deleting it:\n%s", res.Code, res.Body)
	}
}

func TestAUserDeletesTheirList(t *testing.T) {
	h, session, users := favorites(t)
	l, err := users.CreateCustomList(context.Background(), "1098765", "Old")
	if err != nil {
		t.Fatal(err)
	}
	page := html.UnescapeString(getWith(t, h, "/lists/c/"+l.ID, session).Body.String())
	if !strings.Contains(page, "@delete('/api/lists/"+l.ID+"')") {
		t.Error("the list page has no way to delete it")
	}
	res := send(t, h, http.MethodDelete, "/api/lists/"+l.ID, session)
	if !strings.Contains(res.Body.String(), `"redirectUrl":"/lists/want"`) {
		t.Errorf("deleting the list did not go back to My lists:\n%s", res.Body)
	}
	if _, ok, _ := users.CustomList(context.Background(), "1098765", l.ID); ok {
		t.Error("the list is still kept")
	}
}

func TestAUserSharesAListByALinkAnyoneCanOpenUntilTheyStop(t *testing.T) {
	h, session, users := favorites(t)
	ctx := context.Background()
	l, err := users.CreateCustomList(ctx, "1098765", "For Anna")
	if err != nil {
		t.Fatal(err)
	}
	send(t, h, http.MethodPost, "/api/lists/"+l.ID+"/titles?type=movie&id=438631", session)
	shareURL := "/api/lists/" + l.ID + "/share"
	if page := html.UnescapeString(getWith(t, h, "/lists/c/"+l.ID, session).Body.String()); !strings.Contains(page, "@post('"+shareURL+"')") {
		t.Error("the list page offers no way to share it")
	}
	body := html.UnescapeString(send(t, h, http.MethodPost, shareURL, session).Body.String())
	kept, _, _ := users.CustomList(ctx, "1098765", l.ID)
	link := "/l/" + kept.ShareID
	if kept.ShareID == "" || !strings.Contains(body, link) || !strings.Contains(body, "@delete('"+shareURL+"')") {
		t.Fatalf("sharing answered without the link %q and a way to stop:\n%s", link, body)
	}
	res := getWith(t, h, link, httptest.NewRecorder())
	page := html.UnescapeString(res.Body.String())
	if res.Code != http.StatusOK || !strings.Contains(page, "For Anna") || !strings.Contains(page, `href="/movie/438631"`) {
		t.Errorf("the shared list, signed out = %d:\n%s", res.Code, page)
	}
	if res.Header().Get("X-Robots-Tag") != "noindex" {
		t.Error("search engines may index a shared list")
	}
	if strings.Contains(page, "@delete(") {
		t.Error("the shared list can be changed by whoever opens it")
	}
	send(t, h, http.MethodDelete, shareURL, session)
	if res := getWith(t, h, link, httptest.NewRecorder()); res.Code != http.StatusNotFound {
		t.Errorf("after sharing stopped the link = %d, want 404", res.Code)
	}
}

// The language form goes back to the page its Referer names, so a shared
// list lets this site's own requests name it, and no other site's.
func TestAVisitorOfASharedListPicksALanguageAndStaysOnIt(t *testing.T) {
	h, session, users := favorites(t)
	ctx := context.Background()
	l, err := users.CreateCustomList(ctx, "1098765", "For Anna")
	if err != nil {
		t.Fatal(err)
	}
	send(t, h, http.MethodPost, "/api/lists/"+l.ID+"/share", session)
	kept, _, _ := users.CustomList(ctx, "1098765", l.ID)
	link := "/l/" + kept.ShareID
	page := get(t, h, link)
	if got := page.Header().Get("Referrer-Policy"); page.Code != http.StatusOK || got != "same-origin" {
		t.Fatalf("GET %s = %d with Referrer-Policy %q, want 200 with same-origin", link, page.Code, got)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/language", strings.NewReader("lang=ru"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", testBaseURL+link)
	back := httptest.NewRecorder()
	h.ServeHTTP(back, req)
	if back.Code != http.StatusSeeOther || back.Header().Get("Location") != link {
		t.Errorf("picking Russian on the list = %d to %q, want 303 back to %s", back.Code, back.Header().Get("Location"), link)
	}
}

// Whoever opens a friend's list and signs in from the navbar comes back to
// it; the brand still leads home.
func TestAVisitorOfASharedListSignsInAndComesBackToIt(t *testing.T) {
	h, session, users := favorites(t)
	ctx := context.Background()
	l, err := users.CreateCustomList(ctx, "1098765", "For Anna")
	if err != nil {
		t.Fatal(err)
	}
	send(t, h, http.MethodPost, "/api/lists/"+l.ID+"/share", session)
	kept, _, _ := users.CustomList(ctx, "1098765", l.ID)
	list := "/l/" + kept.ShareID + "?from=anna&n=1"
	navbar, _, _ := strings.Cut(get(t, h, list).Body.String(), "</header>")
	links := regexp.MustCompile(`<a href="([^"]*)"`).FindAllStringSubmatch(navbar, -1)
	if len(links) != 2 || links[0][1] != "/" {
		t.Fatalf("the signed-out navbar links to %q, want home and the sign-in page", links)
	}
	signInPage := get(t, h, html.UnescapeString(links[1][1]))
	google := regexp.MustCompile(`href="(/auth/google[^"]*)"`).FindStringSubmatch(signInPage.Body.String())
	if signInPage.Code != http.StatusOK || google == nil {
		t.Fatalf("Sign in leads to %q = %d, want the sign-in page", links[1][1], signInPage.Code)
	}
	if _, back := signInAt(t, h, html.UnescapeString(google[1])); back.Code != http.StatusSeeOther || back.Header().Get("Location") != list {
		t.Errorf("signing in from the list = %d to %q, want 303 back to %s", back.Code, back.Header().Get("Location"), list)
	}
}

func TestMyListsTellsAUserWithoutListsTheyCanMakeAndShareThem(t *testing.T) {
	h, session, users := favorites(t)
	if page := html.UnescapeString(getWith(t, h, "/lists/want", session).Body.String()); !strings.Contains(page, `id="lists-hint"`) {
		t.Error("My lists has no place for the hint")
	}
	tabs := html.UnescapeString(send(t, h, http.MethodGet, "/api/lists/tabs?active=want", session).Body.String())
	for _, want := range []string{`id="lists-hint"`, "Make your own lists", "share one by link", "$_newListOpen = true"} {
		if !strings.Contains(tabs, want) {
			t.Errorf("a user without lists is not told %q:\n%s", want, tabs)
		}
	}
	if _, err := users.CreateCustomList(context.Background(), "1098765", "Mine"); err != nil {
		t.Fatal(err)
	}
	tabs = html.UnescapeString(send(t, h, http.MethodGet, "/api/lists/tabs?active=want", session).Body.String())
	if !strings.Contains(tabs, `id="lists-hint"`) || strings.Contains(tabs, "Make your own lists") {
		t.Errorf("a user with a list is still given the hint:\n%s", tabs)
	}
}
