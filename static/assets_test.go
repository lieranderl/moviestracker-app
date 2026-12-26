package static_test

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/lieranderl/moviestracker-app/static"
)

func fetch(t *testing.T, path, ifNoneMatch string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	rec := httptest.NewRecorder()
	static.Handler().ServeHTTP(rec, req)
	return rec
}

// The address pages use names the file's content, so what a browser kept for
// it is never out of date.
func TestABrowserKeepsAFileOfThisBuildWithoutAskingAgain(t *testing.T) {
	res := fetch(t, static.URL("app.css"), "")
	if got := res.Header().Get("Cache-Control"); res.Code != http.StatusOK || got != "public, max-age=31536000, immutable" {
		t.Errorf("GET %s = %d with Cache-Control %q, want 200 kept for a year", static.URL("app.css"), res.Code, got)
	}
	if !strings.Contains(res.Header().Get("Content-Type"), "text/css") || res.Body.Len() == 0 {
		t.Errorf("the stylesheet came as %q with %d bytes", res.Header().Get("Content-Type"), res.Body.Len())
	}
}

// While a new build is rolled out, an instance of one build is asked for a
// file by the other's address: its answer must not be kept for it.
func TestAFileAskedForByAnotherAddressIsCheckedEachTime(t *testing.T) {
	_, version, _ := strings.Cut(static.URL("app.css"), "?v=")
	for _, path := range []string{"/static/app.css", "/static/app.css?v=", "/static/app.css?v=0123456789abcdef"} {
		res := fetch(t, path, "")
		tag := res.Header().Get("ETag")
		if res.Code != http.StatusOK || res.Header().Get("Cache-Control") != "no-cache" || tag != `"`+version+`"` {
			t.Fatalf("GET %s = %d with Cache-Control %q and ETag %q, want 200, no-cache and the content's version", path, res.Code, res.Header().Get("Cache-Control"), tag)
		}
		if again := fetch(t, path, tag); again.Code != http.StatusNotModified || again.Body.Len() != 0 {
			t.Errorf("GET %s with the kept file's ETag = %d with %d bytes, want 304 and none", path, again.Code, again.Body.Len())
		}
		if changed := fetch(t, path, `"of-another-build"`); changed.Code != http.StatusOK || changed.Body.Len() == 0 {
			t.Errorf("GET %s with another build's ETag = %d, want 200 with the file", path, changed.Code)
		}
	}
}

func TestAFileThereIsNotIsNeverKept(t *testing.T) {
	res := fetch(t, "/static/gone.js?v=0123456789abcdef", "")
	if res.Code != http.StatusNotFound || res.Header().Get("Cache-Control") != "" || res.Header().Get("ETag") != "" {
		t.Errorf("GET a missing file = %d with Cache-Control %q and ETag %q, want 404 with neither", res.Code, res.Header().Get("Cache-Control"), res.Header().Get("ETag"))
	}
}

// fetchWith is fetch with the request headers given as name, value pairs.
func fetchWith(t *testing.T, path string, headers ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for pair := range slices.Chunk(headers, 2) {
		req.Header.Add(pair[0], pair[1])
	}
	rec := httptest.NewRecorder()
	static.Handler().ServeHTTP(rec, req)
	return rec
}

// A first visit downloads the stylesheet and scripts compressed when the
// browser reads gzip, and gets the very same files.
func TestABrowserThatReadsGzipDownloadsLess(t *testing.T) {
	for _, name := range []string{"app.css", "player.js", "datastar.js", "torrent-server.js", "theme.js"} {
		plain := fetch(t, static.URL(name), "")
		packed := fetchWith(t, static.URL(name), "Accept-Encoding", "gzip, deflate, br, zstd")
		if packed.Code != http.StatusOK || packed.Header().Get("Content-Encoding") != "gzip" {
			t.Errorf("GET %s by a browser that reads gzip = %d with Content-Encoding %q, want 200 with gzip", name, packed.Code, packed.Header().Get("Content-Encoding"))
			continue
		}
		size := packed.Body.Len()
		gz, err := gzip.NewReader(packed.Body)
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(gz)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(content, plain.Body.Bytes()) || size >= len(content) {
			t.Errorf("%s: %d bytes compressed hold %d, want the file's %d in fewer", name, size, len(content), plain.Body.Len())
		}
		if plain.Header().Get("Content-Encoding") != "" {
			t.Errorf("%s comes compressed to a browser that did not say it reads gzip", name)
		}
		for _, h := range []string{"Content-Type", "Cache-Control"} {
			if packed.Header().Get(h) != plain.Header().Get(h) || plain.Header().Get(h) == "" {
				t.Errorf("%s: %s is %q compressed and %q plain, want the same", name, h, packed.Header().Get(h), plain.Header().Get(h))
			}
		}
		// Caches on the way keep the two apart.
		if packed.Header().Get("Vary") != "Accept-Encoding" || plain.Header().Get("Vary") != "Accept-Encoding" {
			t.Errorf("%s: Vary is %q compressed and %q plain, want Accept-Encoding on both", name, packed.Header().Get("Vary"), plain.Header().Get("Vary"))
		}
		if tag := packed.Header().Get("ETag"); tag == "" || tag == plain.Header().Get("ETag") {
			t.Errorf("%s: the ETag is %q compressed and plain, want one for each", name, tag)
		}
	}
}

func TestAFileIsCompressedOnlyWhenTheBrowserAcceptsGzip(t *testing.T) {
	for _, c := range []struct {
		accept string
		packed bool
	}{
		{"gzip", true}, {"GZIP", true}, {"br, gzip;q=0.5", true}, {"gzip ; q=1.0", true}, {"*", true},
		{"", false}, {"identity", false}, {"br, zstd", false}, {"gzip;q=0", false}, {"gzip; Q=0.000, *", false}, {"*;q=0", false}, {"*, gzip;q=0", false}, {"gzip;q=yes", false},
	} {
		if got := fetchWith(t, "/static/app.css", "Accept-Encoding", c.accept).Header().Get("Content-Encoding") == "gzip"; got != c.packed {
			t.Errorf("asked with Accept-Encoding %q the stylesheet is compressed: %t, want %t", c.accept, got, c.packed)
		}
	}
	if fetchWith(t, "/static/app.css", "Accept-Encoding", "br", "Accept-Encoding", "gzip").Header().Get("Content-Encoding") != "gzip" {
		t.Error("gzip accepted on a second Accept-Encoding line is not seen")
	}
}

// A kept compressed file is checked by its own ETag, and a part of it is a
// part of what was downloaded: the two forms of a file never mix.
func TestACompressedFileIsCheckedAndResumedAsItself(t *testing.T) {
	const accept = "Accept-Encoding"
	whole := fetchWith(t, "/static/player.js", accept, "gzip")
	tag, plainTag := whole.Header().Get("ETag"), fetch(t, "/static/player.js", "").Header().Get("ETag")
	kept := fetchWith(t, "/static/player.js", accept, "gzip", "If-None-Match", tag)
	if kept.Code != http.StatusNotModified || kept.Body.Len() != 0 || kept.Header().Get("ETag") != tag || kept.Header().Get("Vary") != accept || kept.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("asked again with its ETag = %d with %d bytes and %v, want 304 with its ETag, Vary and Cache-Control", kept.Code, kept.Body.Len(), kept.Header())
	}
	if other := fetchWith(t, "/static/player.js", accept, "gzip", "If-None-Match", plainTag); other.Code != http.StatusOK {
		t.Errorf("asked with the plain file's ETag = %d, want 200 with the compressed file", other.Code)
	}
	if other := fetch(t, "/static/player.js", tag); other.Code != http.StatusOK || other.Header().Get("Content-Encoding") != "" {
		t.Errorf("a browser that no longer reads gzip gets %d for the compressed file's ETag, want 200 with the plain file", other.Code)
	}

	size := whole.Body.Len()
	part := fetchWith(t, "/static/player.js", accept, "gzip", "Range", "bytes=1000-1999", "If-Range", tag)
	if part.Code != http.StatusPartialContent || part.Header().Get("Content-Encoding") != "gzip" ||
		part.Header().Get("Content-Range") != fmt.Sprintf("bytes 1000-1999/%d", size) || !bytes.Equal(part.Body.Bytes(), whole.Body.Bytes()[1000:2000]) {
		t.Errorf("a part of the compressed file = %d with %v, want 206 with those bytes of it", part.Code, part.Header())
	}
	if mixed := fetchWith(t, "/static/player.js", accept, "gzip", "Range", "bytes=1000-1999", "If-Range", plainTag); mixed.Code != http.StatusOK || mixed.Body.Len() != size {
		t.Errorf("resuming the plain file with the compressed one = %d with %d bytes, want 200 with all %d", mixed.Code, mixed.Body.Len(), size)
	}
	if past := fetchWith(t, "/static/player.js", accept, "gzip", "Range", fmt.Sprintf("bytes=%d-", size)); past.Code != http.StatusRequestedRangeNotSatisfiable || past.Header().Get("Content-Encoding") != "" {
		t.Errorf("a part past the end = %d with Content-Encoding %q, want 416 in plain text", past.Code, past.Header().Get("Content-Encoding"))
	}
}
