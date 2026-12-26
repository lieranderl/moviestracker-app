package spupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"runtime"
	"slices"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
)

// every is how often GitHub is asked by itself.
const every = 24 * time.Hour

// release is a seedpipe release this Moviestracker can run here.
type release struct {
	version seedpipe.Version
	asset   string // its archive for this platform
	size    int64
	notes   string
}

// Run looks for releases until ctx ends: now, and then once a day. A failed
// look is tried again every hour.
func (u *Updater) Run(ctx context.Context) {
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	for {
		u.RefreshIfDue(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// RefreshIfDue asks GitHub unless it answered less than a day ago, the
// administrator turned that off, or there is nothing to update here.
func (u *Updater) RefreshIfDue(ctx context.Context) {
	if (u.cfg.Enabled != nil && !u.cfg.Enabled()) || !u.Can() || !u.cfg.Managed() {
		return
	}
	u.mu.Lock()
	due := u.last.IsZero() || u.now().Sub(u.last) >= every
	u.mu.Unlock()
	if !due {
		return
	}
	if err := u.Refresh(ctx); err != nil {
		slog.Warn("could not check for a new seedpipe release", "error", err)
	}
}

// Refresh asks GitHub for the newest stable release that Moviestracker can
// run in place of the one it is tested with.
func (u *Updater) Refresh(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.api+"/repos/"+Repo+"/releases?per_page=50", nil)
	if err != nil {
		return fmt.Errorf("new request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if u.token != "" {
		req.Header.Set("Authorization", "Bearer "+u.token)
	}
	u.mu.Lock()
	if u.etag != "" {
		req.Header.Set("If-None-Match", u.etag)
	}
	u.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	resp, err := u.client.Do(req.WithContext(ctx))
	if err != nil {
		return fmt.Errorf("ask GitHub for seedpipe's releases: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotModified {
		u.mu.Lock()
		u.last = u.now()
		u.mu.Unlock()
		return nil
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("ask GitHub for seedpipe's releases: %s", resp.Status)
	}
	var list []githubRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&list); err != nil {
		return fmt.Errorf("read seedpipe's releases: %w", err)
	}
	base, ok := seedpipe.ParseVersion(seedpipe.Bundled().Version)
	if !ok {
		return errors.New("seedpipe.lock names no version")
	}
	newest := newestOf(list, base)
	u.mu.Lock()
	defer u.mu.Unlock()
	u.etag, u.last, u.newest = resp.Header.Get("ETag"), u.now(), newest
	return nil
}

// githubRelease is the part of GitHub's release object read here.
type githubRelease struct {
	Tag        string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Assets     []struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
	} `json:"assets"`
}

// newestOf is the newest release in list that can run in place of base on
// this platform, or nil.
func newestOf(list []githubRelease, base seedpipe.Version) *release {
	var newest *release
	for _, r := range list {
		v, ok := seedpipe.ParseVersion(r.Tag)
		if !ok || r.Draft || r.Prerelease || !v.CompatibleWith(base) || (newest != nil && !newest.version.Less(v)) {
			continue
		}
		name, ok := seedpipe.AssetName(v.String(), runtime.GOOS, runtime.GOARCH)
		if !ok {
			continue
		}
		sums := slices.ContainsFunc(r.Assets, func(a struct {
			Name string `json:"name"`
			Size int64  `json:"size"`
		}) bool {
			return a.Name == sumsFile
		})
		for _, a := range r.Assets {
			if a.Name == name && sums {
				newest = &release{version: v, asset: name, size: a.Size, notes: "https://github.com/" + Repo + "/releases/tag/v" + v.String()}
			}
		}
	}
	return newest
}
