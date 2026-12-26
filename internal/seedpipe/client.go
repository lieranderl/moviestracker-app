// Package seedpipe is Moviestracker's seedpipe engine: a client of seedpipe's
// HTTP API (docs/openapi.yaml in github.com/lieranderl/seedpipe) and the
// program Moviestracker runs. It knows nothing of TorrServer; shared code
// reaches it through internal/torrents.
package seedpipe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/torrents"
)

// Name names the engine for people.
const Name = "seedpipe"

// client calls one seedpipe at base with token. It is immutable: a new
// endpoint is a new client.
type client struct {
	base  string
	token string
	http  *http.Client
}

// apiTimeout bounds every API call; streams have no timeout.
const apiTimeout = 30 * time.Second

func newClient(base, token string) (*client, error) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("seedpipe address %q: want http(s)://host:port", base)
	}
	return &client{base: base, token: token, http: &http.Client{Timeout: apiTimeout}}, nil
}

// problem is seedpipe's application/problem+json error.
type problem struct {
	Status int    `json:"status"`
	Type   string `json:"type"`
	Detail string `json:"detail"`
}

// slug is the problem's kind: the last part of its type, whether a URN
// (urn:seedpipe:problem:hls-busy) or a URL (…/problems/hls-busy).
func (p *problem) slug() string {
	return p.Type[strings.LastIndexAny(p.Type, ":/")+1:]
}

func (p *problem) Error() string {
	kind := p.slug()
	if p.Detail != "" {
		return fmt.Sprintf("seedpipe: %s (%d): %s", kind, p.Status, p.Detail)
	}
	return fmt.Sprintf("seedpipe: %s (%d)", kind, p.Status)
}

// Is makes seedpipe's 401 and 404 and its HLS refusals the engine model's
// errors. A 404 for a file it cannot convert or with HLS off is not a
// missing torrent or session.
func (p *problem) Is(target error) bool {
	switch target {
	case torrents.ErrUnauthorized:
		return p.Status == http.StatusUnauthorized || p.Status == http.StatusForbidden
	case torrents.ErrNotFound:
		return p.Status == http.StatusNotFound && p.slug() != "not-convertible" && p.slug() != "hls-unavailable"
	case torrents.ErrRefused:
		return p.slug() == "invalid-torrent" || p.slug() == "piece-too-large" || p.Status == http.StatusRequestEntityTooLarge
	case torrents.ErrNotConvertible:
		return p.slug() == "not-convertible"
	case torrents.ErrHLSUnavailable:
		return p.slug() == "hls-unavailable"
	case torrents.ErrHLSBusy:
		return p.slug() == "hls-busy"
	}
	return false
}

func (c *client) request(ctx context.Context, method, path, contentType string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body) // #nosec G704 -- the configured engine
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	return req, nil
}

// do sends a request and decodes a JSON reply into out (unless nil),
// returning the reply's headers. Any status outside 2xx is a *problem; ok
// lists more statuses that are not.
func (c *client) do(req *http.Request, out any, ok ...int) (http.Header, error) {
	resp, err := c.http.Do(req) // #nosec G704 -- the configured engine
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if (resp.StatusCode < 200 || resp.StatusCode > 299) && !contains(ok, resp.StatusCode) {
		p := &problem{Status: resp.StatusCode}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(p)
		p.Status = resp.StatusCode
		return resp.Header, p
	}
	if out != nil {
		if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(out); err != nil {
			return resp.Header, fmt.Errorf("seedpipe %s: %w", req.URL.Path, err)
		}
	}
	return resp.Header, nil
}

func contains(list []int, n int) bool {
	for _, v := range list {
		if v == n {
			return true
		}
	}
	return false
}

func (c *client) get(ctx context.Context, path string, out any) (http.Header, error) {
	req, err := c.request(ctx, http.MethodGet, path, "", nil)
	if err != nil {
		return nil, err
	}
	return c.do(req, out)
}

func (c *client) sendJSON(ctx context.Context, method, path string, in any, ok ...int) (http.Header, error) {
	return c.exchange(ctx, method, path, in, nil, ok...)
}

// exchange sends in as JSON and decodes the reply into out (unless nil).
func (c *client) exchange(ctx context.Context, method, path string, in, out any, ok ...int) (http.Header, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	req, err := c.request(ctx, method, path, "application/json", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	return c.do(req, out, ok...)
}

// IsProblem reports whether err is seedpipe refusing a request, as opposed to
// seedpipe being unreachable.
func IsProblem(err error) bool {
	var p *problem
	return errors.As(err, &p)
}

// LocalControlOnly reports whether err is seedpipe refusing management from
// another device: it was started without --lan-control. It says so before it
// looks at the token.
func LocalControlOnly(err error) bool {
	var p *problem
	return errors.As(err, &p) && p.slug() == "local-control-only"
}

// HostNotAllowed reports whether err is seedpipe refusing the host name it was
// asked under: started without a token, it answers only to an IP address or
// localhost.
func HostNotAllowed(err error) bool {
	var p *problem
	return errors.As(err, &p) && p.slug() == "host-not-allowed"
}
