// Package static embeds the production frontend assets in the Go binary.
package static

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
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

// compressed is each file as gzip, made once, when a browser first downloads
// one: the stylesheet and scripts are about a quarter of their size in it.
var compressed = sync.OnceValue(func() map[string][]byte {
	c := map[string][]byte{}
	for name := range versions() {
		content, err := Files.ReadFile(name)
		if err != nil {
			continue
		}
		var buf bytes.Buffer
		gz, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression) // fails only for a level there is not
		if _, err := gz.Write(content); err != nil {
			continue
		}
		if err := gz.Close(); err != nil {
			continue
		}
		c[name] = buf.Bytes()
	}
	return c
})

// acceptsGzip says whether r's Accept-Encoding takes gzip: by its name, or
// else by "*", and not with a weight of 0, which refuses it.
func acceptsGzip(r *http.Request) bool {
	accepts := false
	for entry := range strings.SplitSeq(strings.Join(r.Header.Values("Accept-Encoding"), ","), ",") {
		coding, param, _ := strings.Cut(entry, ";")
		coding = strings.ToLower(strings.TrimSpace(coding))
		if coding != "gzip" && coding != "*" {
			continue
		}
		allowed := true
		if name, weight, ok := strings.Cut(param, "="); ok && strings.EqualFold(strings.TrimSpace(name), "q") {
			q, err := strconv.ParseFloat(strings.TrimSpace(weight), 64)
			allowed = err == nil && q > 0
		}
		if coding == "gzip" {
			return allowed
		}
		accepts = allowed
	}
	return accepts
}

// Handler serves the files under /static/, compressed for browsers that read
// gzip. A file asked for by its current version (URL) is kept by browsers and
// proxies for a year, as that address never gets other content. Any other
// request, such as one for the version of a build being replaced, is asked
// again each time, by the content's hash.
func Handler() http.Handler {
	files := http.FileServer(http.FS(Files))
	return http.StripPrefix("/static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := r.URL.Path
		v, ok := versions()[name]
		if !ok {
			files.ServeHTTP(w, r)
			return
		}
		h := w.Header()
		h.Add("Vary", "Accept-Encoding")
		h.Set("Cache-Control", "no-cache")
		if r.URL.Query().Get("v") == v {
			h.Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		// If-None-Match, If-Range and Range are answered by the ETag, so each
		// form of the file has its own.
		if acceptsGzip(r) {
			if gz, ok := compressed()[name]; ok {
				h.Set("ETag", `"`+v+`-gz"`)
				h.Set("Content-Encoding", "gzip")
				http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(gz))
				return
			}
		}
		h.Set("ETag", `"`+v+`"`)
		files.ServeHTTP(w, r)
	}))
}
