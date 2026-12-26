package handlers_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/config"
	"github.com/lieranderl/moviestracker-app/internal/store"
)

// libraryFiles are the files in the data directory that keep what each
// account saved.
var libraryFiles = []string{
	"discovery-presets.json", "episode-mappings.json", "episodes.json", "feedback.json", "filters.json",
	"follows.json", "lists.json", "progress.json", "reviews.json", "titles.json",
}

func TestTheAppStartsWithDamagedLibraryFilesAndKeepsThemAside(t *testing.T) {
	dir := t.TempDir()
	const damage = `{"admin":{"cut sho`
	for _, name := range libraryFiles {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(damage), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	l := newLocalIn(t, dir, withAdmin(t))
	if rr := l.do(t, httptest.NewRequest(http.MethodGet, "/dashboard", nil), l.admin(t)); rr.Code != http.StatusOK {
		t.Errorf("GET /dashboard = %d, want 200", rr.Code)
	}
	for _, name := range libraryFiles {
		kept, err := os.ReadFile(filepath.Join(dir, name+".damaged")) // #nosec G304 -- the test's temporary directory
		if err != nil || string(kept) != damage {
			t.Errorf("%s.damaged = %q, %v; want the damaged file", name, kept, err)
		}
	}
}

// opened is the library file name of dir, opened with open.
func opened[T any](t *testing.T, dir, name string, open func(string) (T, error)) T {
	t.Helper()
	f, err := open(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// saveLibrary puts something of username's in every library file of dir.
func saveLibrary(t *testing.T, dir, username string) {
	t.Helper()
	ctx, hash := context.Background(), strings.Repeat("a", 40)
	_, presetErr := opened(t, dir, "discovery-presets.json", func(p string) (*store.DiscoveryPresetFile, error) { return store.OpenDiscoveryPresetFile(p) }).
		CreateDiscoveryPreset(ctx, username, "Private Friday", store.DiscoveryFilters{Kind: "movie", MaxRuntime: 90})
	_, listErr := opened(t, dir, "lists.json", func(p string) (*store.ListFile, error) { return store.OpenListFile(p) }).
		CreateCustomList(ctx, username, "Private Friday")
	for _, err := range []error{
		presetErr, listErr,
		opened(t, dir, "episode-mappings.json", store.OpenEpisodeMappingFile).
			SaveEpisodeMapping(ctx, username, store.EpisodeMapping{Hash: hash, Index: 1, File: "s01e01.mkv", TMDBID: 95396, Season: 1, First: 1, Last: 1}),
		opened(t, dir, "episodes.json", store.OpenEpisodeFile).MarkEpisodes(ctx, username, 95396, 1, []int{1, 2}, true),
		opened(t, dir, "feedback.json", func(p string) (*store.FeedbackFile, error) { return store.OpenFeedbackFile(p) }).
			SetFeedback(ctx, username, store.NotInterested, store.TitleRef{Kind: "movie", TMDBID: 329865, Title: "Arrival"}, true),
		opened(t, dir, "filters.json", store.OpenFilterFile).SaveReleaseFilters(ctx, username, store.ReleaseFilters{HDR: true}),
		opened(t, dir, "follows.json", func(p string) (*store.FollowFile, error) { return store.OpenFollowFile(p) }).
			Follow(ctx, username, store.FollowedSeries{TMDBID: 95396, Title: "Severance"}, true),
		opened(t, dir, "progress.json", func(p string) (*store.ProgressFile, error) { return store.OpenProgressFile(p) }).
			SaveProgress(ctx, username, store.Progress{Hash: hash, Index: 1, Title: "Dune", Position: time.Minute, Duration: time.Hour}),
		opened(t, dir, "reviews.json", func(p string) (*store.ReviewFile, error) { return store.OpenReviewFile(p) }).
			SaveReview(ctx, username, store.Review{Kind: "movie", TMDBID: 438631, Title: "Dune", Rating: 9, Note: "Loud"}),
		opened(t, dir, "titles.json", func(p string) (*store.TitleFile, error) { return store.OpenTitleFile(p) }).
			SetTitleState(ctx, username, store.TitleState{Kind: "tv", TMDBID: 95396, Title: "Severance", State: store.Watched}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := libraryKept(t, dir, username); !slices.Equal(got, libraryFiles) {
		t.Fatalf("%s's library is in %q, want all of %q", username, got, libraryFiles)
	}
}

// jsonFile is the JSON object in the file name of dir, by key.
func jsonFile(t *testing.T, dir, name string) map[string]json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, name)) // #nosec G304 -- the test's temporary directory
	if err != nil {
		t.Fatal(err)
	}
	var kept map[string]json.RawMessage
	if err := json.Unmarshal(raw, &kept); err != nil {
		t.Fatal(err)
	}
	return kept
}

// libraryKept are the library files of dir that keep something of username's.
func libraryKept(t *testing.T, dir, username string) []string {
	t.Helper()
	var kept []string
	for _, name := range libraryFiles {
		if v := string(jsonFile(t, dir, name)[username]); v != "" && v != "null" {
			kept = append(kept, name)
		}
	}
	return kept
}

// putAside are the files of dir with what an earlier account left.
func putAside(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "left-by-*"))
	if err != nil {
		t.Fatal(err)
	}
	for i := range files {
		files[i] = filepath.Base(files[i])
	}
	return files
}

// keepLog collects what is logged during the test.
func keepLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &logged
}

// withPeople completes setup and adds viewers.
func withPeople(t *testing.T, viewers ...string) func(*config.Store) {
	return func(st *config.Store) {
		addAccount(t, st, "admin", config.RoleAdmin)
		for _, name := range viewers {
			addAccount(t, st, name, config.RoleViewer)
		}
	}
}

func TestDeletingAnAccountDeletesItsLibraryAndNobodyElses(t *testing.T) {
	dir := t.TempDir()
	saveLibrary(t, dir, "anna")
	saveLibrary(t, dir, "bob")
	l := newLocalIn(t, dir, withPeople(t, "anna", "bob"))
	admin := l.admin(t)
	if rr := l.action(t, "/api/settings/users/anna/delete", `{}`, admin); !strings.Contains(rr.Body.String(), "account is deleted") {
		t.Fatalf("delete anna:\n%s", rr.Body)
	}
	if kept := libraryKept(t, dir, "anna"); len(kept) > 0 {
		t.Errorf("anna's account is deleted, but %q still keep what she saved", kept)
	}

	l.action(t, "/api/settings/users", `{"newUsername":"anna","newPassword":"new anna password","newRole":"viewer"}`, admin)
	tabs := l.do(t, httptest.NewRequest(http.MethodGet, "/api/lists/tabs", nil), l.signIn(t, l.accounts.Lookup("anna")))
	if tabs.Code != http.StatusOK || strings.Contains(tabs.Body.String(), "Private Friday") {
		t.Errorf("the new anna's lists = %d:\n%s\nwant none of the deleted anna's", tabs.Code, tabs.Body)
	}
	if kept := libraryKept(t, dir, "bob"); !slices.Equal(kept, libraryFiles) {
		t.Errorf("bob's library is left in %q only, want %q", kept, libraryFiles)
	}
	if aside := putAside(t, dir); len(aside) > 0 {
		t.Errorf("anna's library was to be deleted for good, but %q was made", aside)
	}
}

// The account is the way to try again, so it stays until its library is gone.
func TestADeletionThatFailedCanBeTriedAgain(t *testing.T) {
	dir := t.TempDir()
	saveLibrary(t, dir, "anna")
	l := newLocalIn(t, dir, withPeople(t, "anna"))
	admin := l.admin(t)
	putBack := unreadable(t, dir, "progress.json")
	body := l.action(t, "/api/settings/users/anna/delete", `{}`, admin).Body.String()
	if !strings.Contains(body, "could not be saved") || !strings.Contains(body, `data-user="anna"`) || l.accounts.Lookup("anna") == nil {
		t.Errorf("anna's watch history could not be deleted, want that said and her account still there:\n%s", body)
	}
	putBack()
	if body := l.action(t, "/api/settings/users/anna/delete", `{}`, admin).Body.String(); !strings.Contains(body, "account is deleted") || l.accounts.Lookup("anna") != nil {
		t.Errorf("trying again did not delete anna's account:\n%s", body)
	}
	if kept := libraryKept(t, dir, "anna"); len(kept) > 0 {
		t.Errorf("anna's account is deleted, but %q still keep what she saved", kept)
	}
}

// A page opened before the settings file was lost still shows its accounts:
// Delete there must not reach the libraries they left.
func TestDeletingAnAccountThatDoesNotExistLeavesItsLibraryAlone(t *testing.T) {
	dir := t.TempDir()
	saveLibrary(t, dir, "anna")
	l := newLocalIn(t, dir, withPeople(t))
	if body := l.action(t, "/api/settings/users/anna/delete", `{}`, l.admin(t)).Body.String(); !strings.Contains(body, "No such account.") {
		t.Errorf("deleting an account that does not exist:\n%s\nwant that said", body)
	}
	if kept := libraryKept(t, dir, "anna"); !slices.Equal(kept, libraryFiles) {
		t.Errorf("anna's library is left in %q only, want %q", kept, libraryFiles)
	}
}

// Versions before this one left a deleted account's library behind.
func TestANewAccountDoesNotGetTheLibraryLeftByAnEarlierOne(t *testing.T) {
	dir := t.TempDir()
	saveLibrary(t, dir, "anna")
	saveLibrary(t, dir, "bob")
	l := newLocalIn(t, dir, withPeople(t, "bob"))
	l.action(t, "/api/settings/users", `{"newUsername":" Anna ","newPassword":"new anna password","newRole":"viewer"}`, l.admin(t))
	anna := l.accounts.Lookup("anna")
	if anna == nil {
		t.Fatal("anna was not added")
	}
	if kept := libraryKept(t, dir, "anna"); len(kept) > 0 {
		t.Errorf("the new anna gets the old one's %q", kept)
	}
	if tabs := l.do(t, httptest.NewRequest(http.MethodGet, "/api/lists/tabs", nil), l.signIn(t, anna)); strings.Contains(tabs.Body.String(), "Private Friday") {
		t.Errorf("the new anna sees the old one's lists:\n%s", tabs.Body)
	}
	if kept := libraryKept(t, dir, "bob"); !slices.Equal(kept, libraryFiles) {
		t.Errorf("bob's library is left in %q only, want %q", kept, libraryFiles)
	}
}

func TestANewPasswordOrRoleKeepsTheLibrary(t *testing.T) {
	dir := t.TempDir()
	saveLibrary(t, dir, "anna")
	l := newLocalIn(t, dir, withPeople(t, "anna"))
	admin := l.admin(t)
	l.action(t, "/api/settings/users/anna/password", `{"resetPassword":"a brand new password"}`, admin)
	l.action(t, "/api/settings/users/anna/role/admin", `{}`, admin)
	if _, err := l.accounts.Authenticate("anna", "a brand new password"); err != nil || !l.accounts.Lookup("anna").IsAdmin() {
		t.Fatalf("the password or the role did not change: %v", err)
	}
	// Refused: anna exists already.
	l.action(t, "/api/settings/users", `{"newUsername":"anna","newPassword":"other password","newRole":"viewer"}`, admin)
	if kept := libraryKept(t, dir, "anna"); !slices.Equal(kept, libraryFiles) {
		t.Errorf("anna's library is left in %q only, want %q", kept, libraryFiles)
	}
}

// Without its settings file the app knows no accounts, and the library files
// still have what each saved: adding someone again must not cost them that.
// The new account starts empty, and the administrator is told where it is.
func TestALibraryLeftUnderANewUsernameIsPutAside(t *testing.T) {
	const add = `{"newUsername":" Anna ","newPassword":"new anna password","newRole":"viewer"}`
	dir := t.TempDir()
	saveLibrary(t, dir, "anna")
	saveLibrary(t, dir, "bob")
	left := map[string]string{}
	for _, name := range libraryFiles {
		left[name] = string(jsonFile(t, dir, name)["anna"])
	}
	logged := keepLog(t)
	l := newLocalIn(t, dir, withPeople(t))

	const file = "left-by-anna-1.json"
	if body := l.action(t, "/api/settings/users", add, l.admin(t)).Body.String(); !strings.Contains(body, "can sign in now") || !strings.Contains(body, "kept in "+file) {
		t.Errorf("adding anna does not say that her library is kept in %s:\n%s", file, body)
	}
	if !strings.Contains(logged.String(), filepath.Join(dir, file)) {
		t.Errorf("the log does not say where anna's library is:\n%s", logged)
	}
	if aside := putAside(t, dir); !slices.Equal(aside, []string{file}) {
		t.Fatalf("put aside: %q, want %s", aside, file)
	}
	kept := jsonFile(t, dir, file)
	for name, want := range left {
		if got := string(kept[name]); got != want {
			t.Errorf("%s has %q of %s, want all of it: %s", file, got, name, want)
		}
	}
	if len(kept) != len(left) {
		t.Errorf("%s has %d parts, want anna's %d only", file, len(kept), len(left))
	}
	if info, err := os.Stat(filepath.Join(dir, file)); err != nil {
		t.Error(err)
	} else if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("%s can be read by others: %v", file, info.Mode())
	}
	if kept := libraryKept(t, dir, "anna"); len(kept) > 0 {
		t.Errorf("the new anna starts with %q", kept)
	}

	// It happens again: the first file stays as it is.
	saveLibrary(t, dir, "anna")
	if err := os.Remove(filepath.Join(dir, "moviestracker.json")); err != nil {
		t.Fatal(err)
	}
	again := newLocalIn(t, dir, withPeople(t))
	req := httptest.NewRequest(http.MethodPost, "/api/settings/users", strings.NewReader(add))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Language", "ru")
	if body := again.do(t, req, again.admin(t)).Body.String(); !strings.Contains(body, "в файле left-by-anna-2.json в папке данных") {
		t.Errorf("adding anna in Russian does not name left-by-anna-2.json:\n%s", body)
	}
	if first := jsonFile(t, dir, file); string(first["lists.json"]) != left["lists.json"] {
		t.Errorf("the first file was changed: its lists are %s now, want %s", first["lists.json"], left["lists.json"])
	}
}

func TestARefusedAccountLeavesTheLibraryUnderItsUsernameAlone(t *testing.T) {
	dir := t.TempDir()
	saveLibrary(t, dir, "anna")
	l := newLocalIn(t, dir, withPeople(t))
	admin := l.admin(t)
	for what, signals := range map[string]string{
		"a short password": `{"newUsername":"anna","newPassword":"x","newRole":"viewer"}`,
		"a long password":  `{"newUsername":"anna","newPassword":"` + strings.Repeat("x", 73) + `","newRole":"viewer"}`,
		"an unknown role":  `{"newUsername":"anna","newPassword":"new anna password","newRole":"owner"}`,
	} {
		l.action(t, "/api/settings/users", signals, admin)
		if l.accounts.Lookup("anna") != nil {
			t.Fatalf("anna was added with %s", what)
		}
		if kept := libraryKept(t, dir, "anna"); !slices.Equal(kept, libraryFiles) {
			t.Fatalf("refusing anna for %s left her library in %q only", what, kept)
		}
		if aside := putAside(t, dir); len(aside) > 0 {
			t.Fatalf("refusing anna for %s made %q", what, aside)
		}
	}
}

// What cannot be put aside is not deleted either.
func TestAnAccountIsNotAddedWhileTheLibraryUnderItsUsernameCannotBePutAside(t *testing.T) {
	const add = `{"newUsername":"anna","newPassword":"new anna password","newRole":"viewer"}`
	dir := t.TempDir()
	saveLibrary(t, dir, "anna")
	l := newLocalIn(t, dir, withPeople(t))
	admin := l.admin(t)
	putBack := unreadable(t, dir, "titles.json")
	if body := l.action(t, "/api/settings/users", add, admin).Body.String(); !strings.Contains(body, "could not be saved") || l.accounts.Lookup("anna") != nil {
		t.Errorf("anna was added though her titles could not be put aside:\n%s", body)
	}
	putBack()
	if kept := libraryKept(t, dir, "anna"); !slices.Equal(kept, libraryFiles) {
		t.Errorf("anna's library is left in %q only, want %q", kept, libraryFiles)
	}
	l.action(t, "/api/settings/users", add, admin)
	if aside := putAside(t, dir); l.accounts.Lookup("anna") == nil || len(aside) != 1 || len(jsonFile(t, dir, aside[0])) != len(libraryFiles) {
		t.Errorf("trying again: anna is %+v, put aside %q; want her added and all of the library in one file", l.accounts.Lookup("anna"), aside)
	}
}

// An add that fails after the library was put aside says where it is: the next
// try finds nothing under the username any more, and could not tell.
func TestAnAddThatFailsSaysWhereTheLibraryWasPut(t *testing.T) {
	const add = `{"newUsername":"anna","newPassword":"new anna password","newRole":"viewer"}`
	dir := t.TempDir()
	saveLibrary(t, dir, "anna")
	l := newLocalIn(t, dir, withPeople(t))
	admin := l.admin(t)
	putBack := unreadable(t, dir, "moviestracker.json")
	body := l.action(t, "/api/settings/users", add, admin).Body.String()
	if !strings.Contains(body, "left-by-anna-1.json") || !strings.Contains(body, "could not be added") || l.accounts.Lookup("anna") != nil {
		t.Errorf("the refused add does not say where anna's library is:\n%s", body)
	}
	putBack()
	if aside := putAside(t, dir); len(aside) != 1 || len(jsonFile(t, dir, aside[0])) != len(libraryFiles) {
		t.Errorf("put aside %q, want all of anna's library in one file", aside)
	}
}

// unreadable puts a directory where the library file name of dir is, so it
// can be neither read nor replaced, and returns how to put the file back.
func unreadable(t *testing.T, dir, name string) (putBack func()) {
	t.Helper()
	path := filepath.Join(dir, name)
	away := filepath.Join(t.TempDir(), name)
	if err := os.Rename(path, away); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(away, path); err != nil {
			t.Fatal(err)
		}
	}
}
