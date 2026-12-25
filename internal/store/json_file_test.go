package store_test

import (
	"context"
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
