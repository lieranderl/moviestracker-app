package torrents_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const seedpipeImport = `"github.com/lieranderl/moviestracker-app/internal/seedpipe"`

// seedpipeOnly are the files outside internal/seedpipe that may import it:
// building the seedpipe engine and running its program. Everything else
// reaches seedpipe through internal/torrents.
var seedpipeOnly = []string{
	"cmd/server/main.go",                      // the seedpipe Moviestracker runs, GStreamer install
	"internal/handlers/config.go",             // the seedpipe engine
	"internal/handlers/handlers.go",           // builds the seedpipe engine
	"internal/handlers/dashboard_seedpipe.go", // seedpipe's figures on the dashboard
	"internal/handlers/seedpipe_sources.go",   // seedpipe address, token and process
	"internal/handlers/settings_seedpipe.go",  // seedpipe settings pages
	"internal/spupdate/updater.go",            // installs seedpipe's releases
	"internal/spupdate/release.go",            // finds them
	"internal/spupdate/download.go",           // downloads them
	"internal/web/engines.go",                 // maps what the web app's browser read from it
}

var generated = regexp.MustCompile(`_templ\.go$`)

// sourceFiles returns each non-test, non-generated Go and templ file under
// cmd and internal with its contents.
func sourceFiles(t *testing.T) map[string]string {
	t.Helper()
	root, err := os.OpenRoot(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	repo := root.FS()
	files := map[string]string{}
	for _, dir := range []string{"cmd", "internal"} {
		err := fs.WalkDir(repo, dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			source := strings.HasSuffix(p, ".go") || strings.HasSuffix(p, ".templ")
			if !source || strings.HasSuffix(p, "_test.go") || generated.MatchString(p) {
				return nil
			}
			src, err := fs.ReadFile(repo, p)
			if err != nil {
				return err
			}
			files[p] = string(src)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return files
}

// importers lists the files outside own that contain imp.
func importers(files map[string]string, imp, own string) []string {
	var out []string
	for p, src := range files {
		if !strings.HasPrefix(p, own) && strings.Contains(src, imp) {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

// Shared code reaches seedpipe only through internal/torrents, the engine
// model, which knows no engine; the files that do use seedpipe are listed,
// each with its reason.
func TestOnlySeedpipeOnlyFilesImportSeedpipe(t *testing.T) {
	importing := importers(sourceFiles(t), seedpipeImport, "internal/seedpipe/")
	for _, f := range importing {
		if strings.HasPrefix(f, "internal/torrents/") {
			t.Errorf("%s imports internal/seedpipe: the engine model must know no engine", f)
		} else if !slices.Contains(seedpipeOnly, f) {
			t.Errorf("%s imports internal/seedpipe: use internal/torrents, or list it as seedpipe-only with its reason", f)
		}
	}
	for _, f := range seedpipeOnly {
		if !slices.Contains(importing, f) {
			t.Errorf("%s no longer imports internal/seedpipe: take it off the seedpipe-only list", f)
		}
	}
}
