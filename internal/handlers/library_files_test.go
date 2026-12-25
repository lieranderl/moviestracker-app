package handlers_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

// libraryKept are the library files of dir that keep something of username's.
func libraryKept(t *testing.T, dir, username string) []string {
	t.Helper()
	var kept []string
	for _, name := range libraryFiles {
		raw, err := os.ReadFile(filepath.Join(dir, name)) // #nosec G304 -- the test's temporary directory
		if err != nil {
			t.Fatal(err)
		}
		var users map[string]json.RawMessage
		if err := json.Unmarshal(raw, &users); err != nil {
			t.Fatal(err)
		}
		if v := string(users[username]); v != "" && v != "null" {
			kept = append(kept, name)
		}
	}
	return kept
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
