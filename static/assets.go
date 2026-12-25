// Package static embeds the production frontend assets in the Go binary.
package static

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"net/http"
	"sync"
)

// Files contains the compiled CSS, JavaScript and Datastar client.
//
//go:embed *.css *.js
var Files embed.FS

// versions is each file's version: the start of its content's SHA-256.
var versions = sync.OnceValue(func() map[string]string {
	v := map[string]string{}
	entries, _ := fs.ReadDir(Files, ".")
	for _, e := range entries {
		content, err := Files.ReadFile(e.Name())
		if err != nil {
			continue
		}
		sum := sha256.Sum256(content)
		v[e.Name()] = hex.EncodeToString(sum[:])[:16]
	}
	return v
})

// URL is the address of the file called name, with its version: a browser
// that kept an older build's file fetches this one instead.
func URL(name string) string {
	if v, ok := versions()[name]; ok {
		return "/static/" + name + "?v=" + v
	}
	return "/static/" + name
}

// Handler serves the files under /static/. A file asked for by its current
// version (URL) is kept by browsers and proxies for a year, as that address
// never gets other content. Any other request, such as one for the version of
// a build being replaced, is asked again each time, by the content's hash.
func Handler() http.Handler {
	files := http.FileServer(http.FS(Files))
	return http.StripPrefix("/static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if v, ok := versions()[r.URL.Path]; ok {
			w.Header().Set("ETag", `"`+v+`"`) // files answers If-None-Match by it
			w.Header().Set("Cache-Control", "no-cache")
			if r.URL.Query().Get("v") == v {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
		}
		files.ServeHTTP(w, r)
	}))
}
