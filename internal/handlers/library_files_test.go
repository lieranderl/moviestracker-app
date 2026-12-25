package handlers_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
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
