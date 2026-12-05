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
	"internal/handlers/progress.go",         // TorrServer JSON posted by the web app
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
}

var generated = regexp.MustCompile(`_templ\.go$`)

// Shared code reaches the torrent engine only through internal/torrents, so
// TorrServer can be dropped without touching it; the files that do use
// TorrServer are listed, each for a TorrServer-only reason.
func TestOnlyTorrServerOnlyFilesImportTorrServer(t *testing.T) {
	root, err := os.OpenRoot(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	repo := root.FS()
	var importing []string
	for _, dir := range []string{"cmd", "internal"} {
		err := fs.WalkDir(repo, dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			source := strings.HasSuffix(p, ".go") || strings.HasSuffix(p, ".templ")
			if !source || strings.HasPrefix(p, "internal/torrserver/") || strings.HasSuffix(p, "_test.go") || generated.MatchString(p) {
				return nil
			}
			src, err := fs.ReadFile(repo, p)
			if err != nil {
				return err
			}
			if strings.Contains(string(src), torrServerImport) {
				importing = append(importing, p)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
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
