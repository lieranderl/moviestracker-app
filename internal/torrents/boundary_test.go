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

const torrServerImport = `"github.com/lieranderl/moviestracker-app/internal/torrserver"`

// torrServerOnly are the files outside internal/torrserver that may import
// it: the web app, whose browser talks to the user's TorrServer, and the
// views and handlers it shares (its settings, GStreamer status, the audio
// picker). The self-hosted app streams with seedpipe only; everything else
// talks to an engine through internal/torrents.
var torrServerOnly = []string{
	"internal/handlers/browser_settings.go", // TorrServer settings in the web app
	"internal/handlers/torrserver.go",       // the web app's audio picker (ProbeTrack)
	"internal/views/https.templ",            // TorrServer's certificate
	"internal/views/media_info.go",          // GStreamer probe
	"internal/views/torrserver.templ",       // GStreamer status, probe, HLS output
	"internal/views/torrserver_guide.templ", // TorrServer guide
	"internal/views/web_torrserver.templ",   // TorrServer certificate in the web app
	"internal/web/player.go",                // TorrServer JSON posted by the browser
	"internal/web/settings.go",              // TorrServer settings in the web app
	"internal/web/torrents.go",              // TorrServer JSON posted by the browser
	"internal/web/engines.go",               // TorrServer JSON posted by the browser, beside seedpipe's (wiring)
}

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
}

// wiring are the only files that may know both engines: they build each and
// hand the one in use to everything else.
var wiring = []string{
	"internal/web/engines.go", // maps what the browser read, by the engine it read it from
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

// Shared code reaches the torrent engine only through internal/torrents, so
// TorrServer can be dropped without touching it; the files that do use
// TorrServer are listed, each for a TorrServer-only reason.
func TestOnlyTorrServerOnlyFilesImportTorrServer(t *testing.T) {
	importing := importers(sourceFiles(t), torrServerImport, "internal/torrserver/")
	for _, f := range importing {
		if strings.HasPrefix(f, "internal/torrents/") {
			t.Errorf("%s imports internal/torrserver: the engine model must know no engine", f)
		} else if !slices.Contains(torrServerOnly, f) {
			t.Errorf("%s imports internal/torrserver: use internal/torrents, or list it as TorrServer-only with its reason", f)
		}
	}
	for _, f := range torrServerOnly {
		if !slices.Contains(importing, f) {
			t.Errorf("%s no longer imports internal/torrserver: take it off the TorrServer-only list", f)
		}
	}
}

// seedpipe stands on its own, so dropping TorrServer from the web app later
// deletes internal/torrserver without touching seedpipe; and
// shared code reaches seedpipe only through internal/torrents.
func TestSeedpipeStandsApartFromTorrServer(t *testing.T) {
	files := sourceFiles(t)
	for p, src := range files {
		if !strings.HasPrefix(p, "internal/seedpipe/") {
			continue
		}
		if strings.Contains(src, torrServerImport) {
			t.Errorf("%s imports %s: seedpipe must not depend on TorrServer", p, torrServerImport)
		}
	}
	importing := importers(files, seedpipeImport, "internal/seedpipe/")
	for _, f := range importing {
		if strings.HasPrefix(f, "internal/torrents/") {
			t.Errorf("%s imports internal/seedpipe: the engine model must know no engine", f)
		} else if slices.Contains(torrServerOnly, f) && !slices.Contains(wiring, f) {
			t.Errorf("%s imports internal/seedpipe and internal/torrserver: keep each engine's code apart", f)
		} else if !slices.Contains(seedpipeOnly, f) && !slices.Contains(wiring, f) {
			t.Errorf("%s imports internal/seedpipe: use internal/torrents, or list it as seedpipe-only with its reason", f)
		}
	}
	for _, f := range seedpipeOnly {
		if !slices.Contains(importing, f) {
			t.Errorf("%s no longer imports internal/seedpipe: take it off the seedpipe-only list", f)
		}
	}
}
