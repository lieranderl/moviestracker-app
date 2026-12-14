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
// it: what only TorrServer does (GStreamer, its settings, HTTPS, the gateway),
// its address and process, and the web app's reading of the TorrServer JSON
// the browser posts. Dropping TorrServer means deleting or rewriting exactly
// these; everything else talks to an engine through internal/torrents.
var torrServerOnly = []string{
	"cmd/server/main.go",                    // managed TorrServer process, GStreamer install
	"internal/handlers/browser_settings.go", // TorrServer settings in the web app
	"internal/handlers/config.go",           // the TorrServer Manager
	"internal/handlers/dashboard.go",        // TorrServer, GStreamer and HTTPS rows
	"internal/handlers/gstreamer.go",        // GStreamer
	"internal/handlers/handlers.go",         // builds the TorrServer engine
	"internal/handlers/https.go",            // TorrServer's certificate
	"internal/handlers/live.go",             // GStreamer probe on the player topic
	"internal/handlers/settings.go",         // TorrServer settings pages
	"internal/handlers/sources.go",          // TorrServer address and login
	"internal/handlers/torrserver.go",       // drop, probe, tracks, GStreamer HLS
	"internal/views/https.templ",            // TorrServer's certificate
	"internal/views/media_info.go",          // GStreamer probe
	"internal/views/settings.templ",         // GStreamer runtime
	"internal/views/torrserver.templ",       // GStreamer status, probe, HLS output
	"internal/views/torrserver_guide.templ", // TorrServer guide
	"internal/views/web_torrserver.templ",   // TorrServer certificate in the web app
	"internal/web/player.go",                // TorrServer JSON posted by the browser
	"internal/web/settings.go",              // TorrServer settings in the web app
	"internal/web/torrents.go",              // TorrServer JSON posted by the browser
	"internal/web/engines.go",               // TorrServer JSON posted by the browser, beside seedpipe's (wiring)
}

const (
	seedpipeImport = `"github.com/lieranderl/moviestracker-app/internal/seedpipe"`
	engineImport   = `"github.com/lieranderl/moviestracker-app/internal/engine"`
)

// seedpipeOnly are the files outside internal/seedpipe that may import it:
// building the seedpipe engine and running its program. Everything else
// reaches seedpipe through internal/torrents.
var seedpipeOnly = []string{
	"internal/handlers/dashboard_seedpipe.go", // seedpipe's figures on the dashboard
	"internal/handlers/seedpipe_sources.go",   // seedpipe address, token and process
	"internal/handlers/settings_seedpipe.go",  // seedpipe settings pages
}

// wiring are the only files that may know both engines: they build each and
// hand the one in use to everything else.
var wiring = []string{
	"cmd/server/main.go",
	"internal/handlers/config.go",
	"internal/handlers/handlers.go",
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

// seedpipe stands on its own, so dropping TorrServer later deletes
// internal/torrserver and internal/engine without touching seedpipe; and
// shared code reaches seedpipe only through internal/torrents.
func TestSeedpipeStandsApartFromTorrServer(t *testing.T) {
	files := sourceFiles(t)
	for p, src := range files {
		if !strings.HasPrefix(p, "internal/seedpipe/") {
			continue
		}
		for _, imp := range []string{torrServerImport, engineImport} {
			if strings.Contains(src, imp) {
				t.Errorf("%s imports %s: seedpipe must not depend on TorrServer", p, imp)
			}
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
