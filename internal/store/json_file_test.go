package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/store"
)

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func fileContent(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path) // #nosec G304 -- the test's temporary directory
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A power cut can leave a file empty, zeroed or cut short: the library then
// starts empty and works, and what was in the file is kept beside it.
func TestADamagedLibraryFileIsPutAsideAndTheLibraryStartsEmpty(t *testing.T) {
	ctx := context.Background()
	dune := store.Progress{Hash: strings.Repeat("a", 40), Index: 1, Title: "Dune", Position: time.Minute, Duration: time.Hour}
	for name, damage := range map[string]string{
		"empty":     "",
		"zeroed":    strings.Repeat("\x00", 64),
		"cut short": `{"anna":{"aaaa-1":{"Title":"Du`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "progress.json")
			writeFile(t, path, damage, 0o600)
			f, err := store.OpenProgressFile(path)
			if err != nil {
				t.Fatalf("the library does not open: %v", err)
			}
			if got, err := f.RecentProgress(ctx, "anna", 10); err != nil || len(got) != 0 {
				t.Errorf("progress = %+v, %v; want none", got, err)
			}
			if err := f.SaveProgress(ctx, "anna", dune); err != nil {
				t.Fatal(err)
			}
			if got := fileContent(t, path+".damaged"); got != damage {
				t.Errorf("the damaged file holds %q now, want it as it was: %q", got, damage)
			}
			if info, err := os.Stat(path + ".damaged"); err != nil {
				t.Error(err)
			} else if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
				t.Errorf("the damaged file's permissions are %v, want them kept (0600)", info.Mode())
			}
			again, err := store.OpenProgressFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := again.RecentProgress(ctx, "anna", 10); err != nil || len(got) != 1 {
				t.Errorf("progress saved since = %+v, %v; want Dune", got, err)
			}
		})
	}
}

func TestASecondDamagedFileDoesNotReplaceTheFirst(t *testing.T) {
	path := filepath.Join(t.TempDir(), "progress.json")
	for _, damage := range []string{"first", "second", "third"} {
		writeFile(t, path, damage, 0o600)
		if _, err := store.OpenProgressFile(path); err != nil {
			t.Fatal(err)
		}
	}
	for name, want := range map[string]string{".damaged": "first", ".damaged-2": "second", ".damaged-3": "third"} {
		if got := fileContent(t, path+name); got != want {
			t.Errorf("progress.json%s holds %q, want %q", name, got, want)
		}
	}
}

// Only a file that is not JSON is put aside: a file that cannot be read, or
// holds something this version does not understand, is not damaged.
func TestALibraryFileThatIsNotDamagedIsNeverPutAside(t *testing.T) {
	t.Run("another shape", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "progress.json")
		writeFile(t, path, `["a newer version's file"]`, 0o600)
		if _, err := store.OpenProgressFile(path); err == nil {
			t.Error("a file of another shape opened as an empty library")
		}
		if got := fileContent(t, path); got != `["a newer version's file"]` {
			t.Errorf("the file was changed to %q", got)
		}
	})
	t.Run("unreadable", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "progress.json")
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := store.OpenProgressFile(path); err == nil {
			t.Error("a file that cannot be read opened as an empty library")
		}
		if _, err := os.Stat(path); err != nil {
			t.Errorf("it was moved: %v", err)
		}
	})
}

// A deletion that could not be saved is not half done: trying again deletes
// what is still in the file.
func TestAnAccountsLibraryThatCouldNotBeDeletedCanBeDeletedAgain(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := store.OpenListFile(filepath.Join(dir, "lists.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"anna", "bob"} {
		if _, err := f.CreateCustomList(ctx, name, "Private Friday"); err != nil {
			t.Fatal(err)
		}
	}
	away := dir + "-away" // a disk that is gone for a moment
	if err := os.Rename(dir, away); err != nil {
		t.Fatal(err)
	}
	if err := f.DeleteAccountLists(ctx, "anna"); err == nil {
		t.Fatal("deleted without its file being written")
	}
	if err := os.Rename(away, dir); err != nil {
		t.Fatal(err)
	}
	if err := f.DeleteAccountLists(ctx, "anna"); err != nil {
		t.Fatal(err)
	}
	again, err := store.OpenListFile(filepath.Join(dir, "lists.json"))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]int{"anna": 0, "bob": 1} {
		if lists, err := again.CustomLists(ctx, name); err != nil || len(lists) != want {
			t.Errorf("%s has %d lists after a restart (%v), want %d", name, len(lists), err, want)
		}
	}
}

// fileChange is one way to change what a library file keeps for a user who
// has something in it already.
type fileChange struct {
	name string
	open func(t *testing.T, path string) (seed, change func(uid string) error)
}

func onFile[F any](name string, open func(string) (F, error), seed, change func(F, string) error) fileChange {
	return fileChange{name, func(t *testing.T, path string) (func(string) error, func(string) error) {
		t.Helper()
		f, err := open(path)
		if err != nil {
			t.Fatal(err)
		}
		return func(uid string) error { return seed(f, uid) }, func(uid string) error { return change(f, uid) }
	}}
}

// fileChanges are the ways to change every library file.
func fileChanges() []fileChange {
	ctx, hash := context.Background(), strings.Repeat("a", 40)

	titles := func(p string) (*store.TitleFile, error) { return store.OpenTitleFile(p) }
	dune := store.TitleState{Kind: "movie", TMDBID: 438631, Title: "Dune", State: store.WantToWatch}
	arrival := store.TitleState{Kind: "movie", TMDBID: 329865, Title: "Arrival", State: store.WantToWatch}
	wantDune := func(f *store.TitleFile, uid string) error { return f.SetTitleState(ctx, uid, dune) }

	follows := func(p string) (*store.FollowFile, error) { return store.OpenFollowFile(p) }
	follow := func(id int, on bool) func(*store.FollowFile, string) error {
		return func(f *store.FollowFile, uid string) error {
			return f.Follow(ctx, uid, store.FollowedSeries{TMDBID: id, Title: "A series"}, on)
		}
	}

	feedback := func(p string) (*store.FeedbackFile, error) { return store.OpenFeedbackFile(p) }
	tell := func(id int, on bool) func(*store.FeedbackFile, string) error {
		return func(f *store.FeedbackFile, uid string) error {
			return f.SetFeedback(ctx, uid, store.NotInterested, store.TitleRef{Kind: "movie", TMDBID: id, Title: "A movie"}, on)
		}
	}

	filter := func(filters store.ReleaseFilters) func(*store.FilterFile, string) error {
		return func(f *store.FilterFile, uid string) error { return f.SaveReleaseFilters(ctx, uid, filters) }
	}

	progress := func(p string) (*store.ProgressFile, error) { return store.OpenProgressFile(p) }
	watch := func(index int) func(*store.ProgressFile, string) error {
		return func(f *store.ProgressFile, uid string) error {
			return f.SaveProgress(ctx, uid, store.Progress{Hash: hash, Index: index, Title: "Dune", Position: time.Minute, Duration: time.Hour})
		}
	}

	lists := func(p string) (*store.ListFile, error) { return store.OpenListFile(p) }
	newList := func(f *store.ListFile, uid string) error {
		_, err := f.CreateCustomList(ctx, uid, "Friday", store.ListTitle{Kind: "movie", TMDBID: 438631, Title: "Dune"})
		return err
	}
	onList := func(change func(f *store.ListFile, uid, id string) error) func(*store.ListFile, string) error {
		return func(f *store.ListFile, uid string) error {
			kept, err := f.CustomLists(ctx, uid)
			if err != nil || len(kept) == 0 {
				return errors.Join(errors.New("the list is gone"), err)
			}
			return change(f, uid, kept[0].ID)
		}
	}

	reviews := func(p string) (*store.ReviewFile, error) { return store.OpenReviewFile(p) }
	review := func(rating int) func(*store.ReviewFile, string) error {
		return func(f *store.ReviewFile, uid string) error {
			return f.SaveReview(ctx, uid, store.Review{Kind: "movie", TMDBID: 438631, Title: "Dune", Rating: rating})
		}
	}

	mark := func(episode int, watched bool) func(*store.EpisodeFile, string) error {
		return func(f *store.EpisodeFile, uid string) error {
			return f.MarkEpisodes(ctx, uid, 95396, 1, []int{episode}, watched)
		}
	}

	presets := func(p string) (*store.DiscoveryPresetFile, error) { return store.OpenDiscoveryPresetFile(p) }
	newPreset := func(f *store.DiscoveryPresetFile, uid string) error {
		_, err := f.CreateDiscoveryPreset(ctx, uid, "Friday", store.DiscoveryFilters{Kind: "movie", MaxRuntime: 90})
		return err
	}
	onPreset := func(change func(f *store.DiscoveryPresetFile, uid, id string) error) func(*store.DiscoveryPresetFile, string) error {
		return func(f *store.DiscoveryPresetFile, uid string) error {
			kept, err := f.DiscoveryPresets(ctx, uid)
			if err != nil || len(kept) == 0 {
				return errors.Join(errors.New("the preset is gone"), err)
			}
			return change(f, uid, kept[0].ID)
		}
	}

	confirm := func(index int) func(*store.EpisodeMappingFile, string) error {
		return func(f *store.EpisodeMappingFile, uid string) error {
			return f.SaveEpisodeMapping(ctx, uid, store.EpisodeMapping{Hash: hash, Index: index, File: "s01e01.mkv", TMDBID: 95396, Season: 1, First: 1, Last: 1})
		}
	}

	return []fileChange{
		onFile("mark a title", titles, wantDune, func(f *store.TitleFile, uid string) error { return f.SetTitleState(ctx, uid, arrival) }),
		onFile("unmark a title", titles, wantDune, func(f *store.TitleFile, uid string) error {
			return f.SetTitleState(ctx, uid, store.TitleState{Kind: "movie", TMDBID: 438631})
		}),
		onFile("mark a title nobody changed", titles, wantDune, func(f *store.TitleFile, uid string) error {
			_, err := f.ChangeTitleState(ctx, uid, arrival, store.TitleState{})
			return err
		}),
		onFile("forget the titles", titles, wantDune, func(f *store.TitleFile, uid string) error { return f.DeleteAccountTitles(ctx, uid) }),
		onFile("follow", follows, follow(95396, true), follow(1399, true)),
		onFile("unfollow", follows, follow(95396, true), follow(95396, false)),
		onFile("forget the follows", follows, follow(95396, true), func(f *store.FollowFile, uid string) error { return f.DeleteAccountFollows(ctx, uid) }),
		onFile("give feedback", feedback, tell(438631, true), tell(329865, true)),
		onFile("take feedback back", feedback, tell(438631, true), tell(438631, false)),
		onFile("reset the feedback", feedback, tell(438631, true), func(f *store.FeedbackFile, uid string) error { return f.ResetFeedback(ctx, uid) }),
		onFile("filter releases", store.OpenFilterFile, filter(store.ReleaseFilters{HDR: true}), filter(store.ReleaseFilters{Sort: "size"})),
		onFile("forget the release filters", store.OpenFilterFile, filter(store.ReleaseFilters{HDR: true}), func(f *store.FilterFile, uid string) error { return f.DeleteAccountFilters(ctx, uid) }),
		onFile("play another file", progress, watch(1), watch(2)),
		onFile("start a file over", progress, watch(1), func(f *store.ProgressFile, uid string) error { return f.ResetProgress(ctx, uid, hash, 1) }),
		onFile("forget the progress", progress, watch(1), func(f *store.ProgressFile, uid string) error { return f.DeleteAccountProgress(ctx, uid) }),
		onFile("make a list", lists, newList, newList),
		onFile("delete a list", lists, newList, onList(func(f *store.ListFile, uid, id string) error { return f.RemoveCustomList(ctx, uid, id) })),
		onFile("add to a list", lists, newList, onList(func(f *store.ListFile, uid, id string) error {
			return f.AddToList(ctx, uid, id, store.ListTitle{Kind: "movie", TMDBID: 329865, Title: "Arrival"})
		})),
		onFile("take out of a list", lists, newList, onList(func(f *store.ListFile, uid, id string) error {
			return f.RemoveFromList(ctx, uid, id, "movie", 438631)
		})),
		onFile("forget the lists", lists, newList, func(f *store.ListFile, uid string) error { return f.DeleteAccountLists(ctx, uid) }),
		onFile("rate again", reviews, review(9), review(3)),
		onFile("take a rating back", reviews, review(9), review(0)),
		onFile("forget the reviews", reviews, review(9), func(f *store.ReviewFile, uid string) error { return f.DeleteAccountReviews(ctx, uid) }),
		onFile("mark an episode", store.OpenEpisodeFile, mark(1, true), mark(2, true)),
		onFile("unmark an episode", store.OpenEpisodeFile, mark(1, true), mark(1, false)),
		onFile("forget the episodes", store.OpenEpisodeFile, mark(1, true), func(f *store.EpisodeFile, uid string) error { return f.DeleteAccountEpisodes(ctx, uid) }),
		onFile("save a preset", presets, newPreset, newPreset),
		onFile("rename a preset", presets, newPreset, onPreset(func(f *store.DiscoveryPresetFile, uid, id string) error {
			return f.RenameDiscoveryPreset(ctx, uid, id, "Saturday")
		})),
		onFile("delete a preset", presets, newPreset, onPreset(func(f *store.DiscoveryPresetFile, uid, id string) error {
			return f.DeleteDiscoveryPreset(ctx, uid, id)
		})),
		onFile("forget the presets", presets, newPreset, func(f *store.DiscoveryPresetFile, uid string) error { return f.DeleteAccountPresets(ctx, uid) }),
		onFile("confirm an episode", store.OpenEpisodeMappingFile, confirm(1), confirm(2)),
		onFile("clear a confirmation", store.OpenEpisodeMappingFile, confirm(1), func(f *store.EpisodeMappingFile, uid string) error {
			return f.ClearEpisodeMapping(ctx, uid, hash, 1)
		}),
		onFile("forget the confirmations", store.OpenEpisodeMappingFile, confirm(1), func(f *store.EpisodeMappingFile, uid string) error { return f.DeleteAccountMappings(ctx, uid) }),
	}
}

// keptFor is what the library file at path keeps for uid, as it stands there.
func keptFor(t *testing.T, path, uid string) string {
	t.Helper()
	var users map[string]json.RawMessage
	if err := json.Unmarshal([]byte(fileContent(t, path)), &users); err != nil {
		t.Fatal(err)
	}
	return string(users[uid])
}

// A change the user was told could not be saved is not made at all: the
// library does not show it, nobody's later save brings it into the file, and
// trying again saves it.
func TestAChangeThatCouldNotBeSavedIsNotMade(t *testing.T) {
	for _, c := range fileChanges() {
		t.Run(c.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "data")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "library.json")
			seed, change := c.open(t, path)
			if err := seed("anna"); err != nil {
				t.Fatal(err)
			}
			before := keptFor(t, path, "anna")

			away := dir + "-away" // a disk that is gone for a moment
			if err := os.Rename(dir, away); err != nil {
				t.Fatal(err)
			}
			if err := change("anna"); err == nil {
				t.Error("saved without its file being written")
			}
			if err := os.Rename(away, dir); err != nil {
				t.Fatal(err)
			}

			// What is written now is all the library shows.
			if err := seed("bob"); err != nil {
				t.Fatal(err)
			}
			if got := keptFor(t, path, "anna"); got != before {
				t.Errorf("anna's library is %s after a change that could not be saved, want it as it was: %s", got, before)
			}
			if err := change("anna"); err != nil {
				t.Errorf("trying again: %v", err)
			}
			if got := keptFor(t, path, "anna"); got == before {
				t.Errorf("trying again did not change anna's library: %s", got)
			}
		})
	}
}
