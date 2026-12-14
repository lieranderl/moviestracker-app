package handlers_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/config"
	"github.com/lieranderl/moviestracker-app/internal/store"
)

func TestWhatAccountsKeepOfAFileFollowsItToAnotherEngine(t *testing.T) {
	const hash = "f7fc7856a1fedeeb2aaccbf675a794569738d3fe"
	var dir string
	l := newLocal(t, func(s *config.Store) {
		dir = s.Dir()
		progress, err := store.OpenProgressFile(filepath.Join(dir, "progress.json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := progress.SaveProgress(t.Context(), "admin", store.Progress{Hash: hash, Index: 2, File: "My Show/E1.mkv", Position: time.Minute}); err != nil {
			t.Fatal(err)
		}
		mappings, err := store.OpenEpisodeMappingFile(filepath.Join(dir, "episode-mappings.json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := mappings.SaveEpisodeMapping(t.Context(), "admin", store.EpisodeMapping{Hash: hash, Index: 2, File: "My Show/E1.mkv", TMDBID: 1399, Season: 1, First: 1, Last: 1}); err != nil {
			t.Fatal(err)
		}
	})
	if err := l.server.RenumberFiles(hash, func(_ int, file string) (int, string, bool) { return 4, "E1.mkv", file == "My Show/E1.mkv" }); err != nil {
		t.Fatal(err)
	}
	progress, err := store.OpenProgressFile(filepath.Join(dir, "progress.json"))
	if err != nil {
		t.Fatal(err)
	}
	if p, ok, err := progress.Progress(t.Context(), "admin", hash, 4); err != nil || !ok || p.Position != time.Minute {
		t.Errorf("progress of file 4 = %+v, %v, %v", p, ok, err)
	}
	mappings, err := store.OpenEpisodeMappingFile(filepath.Join(dir, "episode-mappings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if m, ok, err := mappings.EpisodeMapping(t.Context(), "admin", hash, 4); err != nil || !ok || m.File != "E1.mkv" {
		t.Errorf("episodes of file 4 = %+v, %v, %v", m, ok, err)
	}
}
