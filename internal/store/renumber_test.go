package store_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/store"
)

const renumbered = "f7fc7856a1fedeeb2aaccbf675a794569738d3fe"

// asInSeedpipe places the files of a torrent the way seedpipe lists them:
// TorrServer had them as "My Show/E1.mkv" 1 and "My Show/E2.mkv" 2.
func asInSeedpipe(_ int, file string) (int, string, bool) {
	switch file {
	case "My Show/E1.mkv", "E1.mkv":
		return 2, "E1.mkv", true
	case "My Show/E2.mkv", "E2.mkv":
		return 1, "E2.mkv", true
	}
	return 0, "", false
}

func TestProgressFollowsItsFileWhenAnotherEngineNumbersFilesDifferently(t *testing.T) {
	path := filepath.Join(t.TempDir(), "progress.json")
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	open := func() *store.ProgressFile {
		f, err := store.OpenProgressFile(path, store.WithClock(func() time.Time { return now }))
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	f := open()
	save := func(uid, hash string, index int, file string, at time.Duration) {
		t.Helper()
		now = now.Add(time.Minute)
		if err := f.SaveProgress(t.Context(), uid, store.Progress{Hash: hash, Index: index, File: file, Position: at, Duration: time.Hour}); err != nil {
			t.Fatal(err)
		}
	}
	other := "06db4776e72d5d94f22b30d46f5850ca038e8746"
	save("ann", renumbered, 1, "My Show/E1.mkv", 10*time.Minute)
	saved := now
	save("ann", renumbered, 2, "My Show/E2.mkv", 20*time.Minute)
	save("bob", renumbered, 1, "My Show/E1.mkv", 30*time.Minute)
	save("bob", renumbered, 9, "My Show/gone.mkv", 5*time.Minute)
	save("bob", other, 1, "My Show/E1.mkv", 40*time.Minute)
	now = now.Add(time.Hour)

	// Twice: an import that was cut short runs again.
	for range 2 {
		if err := f.Renumber(renumbered, asInSeedpipe); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []*store.ProgressFile{f, open()} { // and as kept on disk
		for _, want := range []struct {
			uid, hash string
			index     int
			file      string
			at        time.Duration
		}{
			{"ann", renumbered, 2, "E1.mkv", 10 * time.Minute},
			{"ann", renumbered, 1, "E2.mkv", 20 * time.Minute},
			{"bob", renumbered, 2, "E1.mkv", 30 * time.Minute},
			{"bob", renumbered, 9, "My Show/gone.mkv", 5 * time.Minute},
			{"bob", other, 1, "My Show/E1.mkv", 40 * time.Minute},
		} {
			p, ok, err := f.Progress(t.Context(), want.uid, want.hash, want.index)
			if err != nil || !ok || p.File != want.file || p.Position != want.at || p.Index != want.index {
				t.Errorf("%s file %d = %+v, %v, %v; want %s at %v", want.uid, want.index, p, ok, err, want.file, want.at)
			}
		}
		if _, ok, _ := f.Progress(t.Context(), "bob", renumbered, 1); ok {
			t.Error("the old number still has progress")
		}
		// Continue watching keeps its order: nothing was watched just now.
		if p, _, _ := f.Progress(t.Context(), "ann", renumbered, 2); !p.UpdatedAt.Equal(saved) {
			t.Errorf("watched at %v, want %v", p.UpdatedAt, saved)
		}
	}
}

func TestTheLatestProgressWinsWhenBothEnginesPlayedTheFile(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	for _, firstInSeedpipe := range []bool{true, false} {
		f, err := store.OpenProgressFile(filepath.Join(t.TempDir(), "progress.json"), store.WithClock(func() time.Time { return now }))
		if err != nil {
			t.Fatal(err)
		}
		old := store.Progress{Hash: renumbered, Index: 1, File: "My Show/E1.mkv", Position: time.Minute}
		latest := store.Progress{Hash: renumbered, Index: 2, File: "E1.mkv", Position: 2 * time.Minute}
		if firstInSeedpipe {
			old, latest = latest, old
		}
		for _, p := range []store.Progress{old, latest} {
			now = now.Add(time.Minute)
			if err := f.SaveProgress(t.Context(), "ann", p); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.Renumber(renumbered, asInSeedpipe); err != nil {
			t.Fatal(err)
		}
		if p, _, _ := f.Progress(t.Context(), "ann", renumbered, 2); p.Position != latest.Position {
			t.Errorf("seedpipe first %v: position %v, want the latest, %v", firstInSeedpipe, p.Position, latest.Position)
		}
	}
}

func TestConfirmedEpisodesFollowTheirFileWhenNumbersChange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "episode-mappings.json")
	f, err := store.OpenEpisodeMappingFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for i, file := range []string{"My Show/E1.mkv", "My Show/E2.mkv"} {
		if err := f.SaveEpisodeMapping(t.Context(), "ann", store.EpisodeMapping{Hash: renumbered, Index: i + 1, File: file, TMDBID: 1399, Season: 1, First: i + 1, Last: i + 1}); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := f.Renumber(renumbered, asInSeedpipe); err != nil {
			t.Fatal(err)
		}
	}
	reopened, err := store.OpenEpisodeMappingFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []*store.EpisodeMappingFile{f, reopened} {
		for index, want := range map[int]store.EpisodeMapping{
			1: {Hash: renumbered, Index: 1, File: "E2.mkv", TMDBID: 1399, Season: 1, First: 2, Last: 2},
			2: {Hash: renumbered, Index: 2, File: "E1.mkv", TMDBID: 1399, Season: 1, First: 1, Last: 1},
		} {
			if m, ok, err := f.EpisodeMapping(t.Context(), "ann", renumbered, index); err != nil || !ok || m != want {
				t.Errorf("file %d = %+v, %v, %v; want %+v", index, m, ok, err, want)
			}
		}
	}
}

func TestAnEpisodeConfirmedAgainInTheOtherEngineWins(t *testing.T) {
	// Several accounts, as the order records are looked through in varies.
	f, err := store.OpenEpisodeMappingFile(filepath.Join(t.TempDir(), "episode-mappings.json"))
	if err != nil {
		t.Fatal(err)
	}
	accounts := []string{"a", "b", "c", "d", "e", "f", "g", "h"}
	for _, uid := range accounts {
		for _, m := range []store.EpisodeMapping{
			{Hash: renumbered, Index: 2, File: "E1.mkv", TMDBID: 1399, Season: 1, First: 1, Last: 1},
			{Hash: renumbered, Index: 1, File: "My Show/E1.mkv", TMDBID: 1399, Season: 1, First: 5, Last: 5},
		} {
			if err := f.SaveEpisodeMapping(t.Context(), uid, m); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := f.Renumber(renumbered, asInSeedpipe); err != nil {
		t.Fatal(err)
	}
	for _, uid := range accounts {
		if m, _, _ := f.EpisodeMapping(t.Context(), uid, renumbered, 2); m.First != 5 {
			t.Errorf("%s: episode %d, want the one confirmed since, 5", uid, m.First)
		}
	}
}
