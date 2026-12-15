// scripts/update-pins.sh moves the GStreamer pins to newer upstream
// releases; these tests run it against a fake upstream.

//go:build unix

package packaging_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// upstream is what GStreamer's download server and PyPI offer.
type upstream struct {
	gstVersions  []string // folders under data/pkg/osx
	gstPkg       string   // the runtime installer's content, for every version
	gstPublished time.Time

	wheels []wheelRelease // GStreamer's packages on PyPI
}

// wheelRelease is a version of GStreamer's packages on PyPI.
type wheelRelease struct {
	version   string
	published time.Time
	macOnly   []string // packages without a Windows file yet
	yanked    bool
}

// gstPackages are the packages windows.lock names, in its order.
var gstPackages = []string{"gstreamer_libs", "gstreamer_plugins", "gstreamer_plugins_libs", "gstreamer_plugins_restricted", "gstreamer_ext_runtime"}

// pypi is what PyPI answers for the package name.
func (u upstream) pypi(name string) map[string]any {
	releases := map[string]any{}
	for _, r := range u.wheels {
		var files []map[string]any
		for _, cpu := range []string{"win32", "win_amd64", "macosx_10_13_universal2"} {
			if strings.HasPrefix(cpu, "win") && slices.Contains(r.macOnly, name) {
				continue
			}
			file := name + "-" + r.version + "-cp39-abi3-" + cpu + ".whl"
			files = append(files, map[string]any{
				"filename": file, "size": len(file), "yanked": r.yanked,
				"url":                  "https://files.pythonhosted.org/packages/" + file,
				"digests":              map[string]string{"sha256": sha(file)},
				"upload_time_iso_8601": r.published.Format("2006-01-02T15:04:05.000000Z"),
			})
		}
		releases[r.version] = files
	}
	return map[string]any{"releases": releases}
}

// current is upstream as install-gstreamer.sh and windows.lock pin it.
func current(t *testing.T) upstream {
	t.Helper()
	p := pinned(t)
	return upstream{
		gstVersions:  []string{"1.26.9", "1.28.7", p.gstVersion},
		gstPublished: time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC),
		wheels:       []wheelRelease{{version: p.gstWindows, published: time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)}},
	}
}

// serve starts the fake upstream.
func (u upstream) serve(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /pypi/{name}/json", func(w http.ResponseWriter, r *http.Request) {
		if !slices.Contains(gstPackages, r.PathValue("name")) {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(u.pypi(r.PathValue("name")))
	})
	mux.HandleFunc("GET /data/pkg/osx/{$}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `<html><body><a href="?C=N;O=D">Name</a> <a href="/data/pkg/">Parent</a> <a href="iphone/">iphone/</a>`)
		for _, v := range u.gstVersions {
			_, _ = fmt.Fprintf(w, `<a href="%s/">%s/</a>`, v, v)
		}
		_, _ = fmt.Fprint(w, `</body></html>`)
	})
	mux.HandleFunc("/data/pkg/osx/{version}/{file}", func(w http.ResponseWriter, r *http.Request) {
		v := r.PathValue("version")
		pkg := "gstreamer-1.0-" + v + "-universal.pkg"
		switch r.PathValue("file") {
		case pkg:
			w.Header().Set("Last-Modified", u.gstPublished.Format(http.TimeFormat))
			w.Header().Set("Content-Length", fmt.Sprint(len(u.gstPkg)))
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte(u.gstPkg))
			}
		case pkg + ".sha256sum":
			_, _ = fmt.Fprintf(w, "%s  %s\n", sha(u.gstPkg), pkg) // #nosec G705 -- a fake server for the test, answering text/plain
		default:
			http.NotFound(w, r)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func sha(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// pinnedRepo copies the files update-pins.sh changes into a new folder
// laid out like the repository.
func pinnedRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, f := range []string{"macos/install-gstreamer.sh", "internal/gstinstall/windows.lock"} {
		data, err := os.ReadFile(filepath.Join("..", f)) // #nosec G304 -- the repository's own files
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(root, filepath.Dir(f)), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, f), data, 0o600); err != nil { // #nosec G703 -- the test's own temporary folder
			t.Fatal(err)
		}
	}
	return root
}

// updatePins runs update-pins.sh on root against srv, on the day now.
func updatePins(t *testing.T, root string, srv *httptest.Server, now time.Time) (string, error) {
	t.Helper()
	cmd := exec.Command(filepath.Join("..", "scripts", "update-pins.sh")) // #nosec G204 -- the script under test
	cmd.Env = append(os.Environ(),
		"PINS_ROOT="+root,
		"PINS_GSTREAMER="+srv.URL+"/data/pkg/osx",
		"PINS_PYPI="+srv.URL+"/pypi",
		"PINS_NOW="+fmt.Sprint(now.Unix()),
	)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path) // #nosec G304 -- the test's own files
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// unchanged fails t unless the pinned files in root are the repository's.
func unchanged(t *testing.T, root string) {
	t.Helper()
	for _, f := range []string{"macos/install-gstreamer.sh", "internal/gstinstall/windows.lock"} {
		if read(t, filepath.Join(root, f)) != read(t, filepath.Join("..", f)) {
			t.Errorf("%s changed", f)
		}
	}
}

func TestNothingChangesWhenThePinsAreCurrent(t *testing.T) {
	root := pinnedRepo(t)

	out, err := updatePins(t, root, current(t).serve(t), time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("update-pins.sh: %v\n%s", err, out)
	}

	unchanged(t, root)
	if strings.TrimSpace(out) != "" {
		t.Errorf("update-pins.sh reported updates:\n%s", out)
	}
}

func TestAReleaseYoungerThanAWeekWaits(t *testing.T) {
	up := current(t)
	p := pinned(t)
	next, _ := p.gstNext(t)
	young := time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC)
	up.gstVersions = append(up.gstVersions, next)
	up.gstPkg = "GStreamer " + next + " runtime"
	up.gstPublished = young
	p.gstVersion = p.gstWindows
	nextWindows, _ := p.gstNext(t)
	up.wheels = append(up.wheels, wheelRelease{version: nextWindows, published: young})
	root := pinnedRepo(t)

	out, err := updatePins(t, root, up.serve(t), time.Date(2026, 11, 13, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("update-pins.sh: %v\n%s", err, out)
	}

	unchanged(t, root)
	if strings.TrimSpace(out) != "" {
		t.Errorf("update-pins.sh reported updates:\n%s", out)
	}
}

func TestTheNewestStableGStreamerIsPinnedAndDevelopmentVersionsSkipped(t *testing.T) {
	up := current(t)
	from := pinned(t).gstVersion
	next, dev := pinned(t).gstNext(t)
	up.gstVersions = []string{"1.26.9", "1.28.7", next, from, dev}
	up.gstPkg = "GStreamer " + next + " runtime"
	root := pinnedRepo(t)

	out, err := updatePins(t, root, up.serve(t), time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("update-pins.sh: %v\n%s", err, out)
	}

	script := read(t, filepath.Join(root, "macos", "install-gstreamer.sh"))
	for _, want := range []string{
		`gst_version="` + next + `"`,
		`gst_sha256="` + sha(up.gstPkg) + `"`,
		`gst_size=` + fmt.Sprint(len(up.gstPkg)) + "\n",
		`gst_url="https://gstreamer.freedesktop.org/data/pkg/osx/$gst_version/gstreamer-1.0-$gst_version-universal.pkg"`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("install-gstreamer.sh lacks %s", want)
		}
	}
	if !strings.Contains(out, "GStreamer "+from+" → "+next) {
		t.Errorf("the summary does not name the GStreamer update:\n%s", out)
	}
}

func TestTheNewestWindowsGStreamerWithAllItsPackagesIsPinned(t *testing.T) {
	p := pinned(t)
	from := p.gstWindows
	p.gstVersion = from
	next, dev := p.gstNext(t)
	v := strings.Split(from, ".")
	later := v[0] + "." + v[1] + ".9"
	old, young := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)
	up := current(t)
	up.wheels = append(up.wheels,
		wheelRelease{version: next, published: old},
		wheelRelease{version: later + "0", published: old, yanked: true},
		// The Mac's files are uploaded first.
		wheelRelease{version: later + "1", published: old, macOnly: []string{"gstreamer_plugins_libs"}},
		wheelRelease{version: later + "2", published: young},
		wheelRelease{version: dev, published: old},
		wheelRelease{version: v[0] + "." + v[1] + ".99rc1", published: old},
	)
	root := pinnedRepo(t)

	out, err := updatePins(t, root, up.serve(t), time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("update-pins.sh: %v\n%s", err, out)
	}

	want := `# GStreamer for Windows Moviestracker is tested with: the GStreamer project's own
# packages on PyPI (plain zip files), with the SHA-256 PyPI publishes for each.
# scripts/update-pins.sh moves all lines together.
version ` + next + "\n"
	for _, name := range gstPackages {
		file := name + "-" + next + "-cp39-abi3-win_amd64.whl"
		want += fmt.Sprintf("%s %d %s https://files.pythonhosted.org/packages/%s\n", name, len(file), sha(file), file)
	}
	if got := read(t, filepath.Join(root, "internal", "gstinstall", "windows.lock")); got != want {
		t.Errorf("windows.lock =\n%s\nwant\n%s", got, want)
	}
	if !strings.Contains(out, "GStreamer for Windows "+from+" → "+next) {
		t.Errorf("the summary does not name the update:\n%s", out)
	}
}
