package static_test

import (
	"net/http"
	"net/http/httptest"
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
