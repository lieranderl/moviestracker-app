package views

import (
	"context"

	"github.com/a-h/templ"
)

// Release is a newer Moviestracker, or a newer seedpipe for it to run, as
// pages show it.
type Release struct {
	Version  string // "v1.2.3"
	Seedpipe bool
}

type releaseKey struct{}

// WithRelease returns ctx carrying rel, so the navbar of a page rendered
// with it tells administrators about rel.
func WithRelease(ctx context.Context, rel Release) context.Context {
	return context.WithValue(ctx, releaseKey{}, rel)
}

// newRelease is the release ctx carries, if any.
func newRelease(ctx context.Context) (Release, bool) {
	rel, ok := ctx.Value(releaseKey{}).(Release)
	return rel, ok
}

// text says that rel is out.
func (rel Release) text(ctx context.Context) string {
	if rel.Seedpipe {
		return trf(ctx, "seedpipe %s is available", rel.Version)
	}
	return trf(ctx, "Moviestracker %s is available", rel.Version)
}

// href is where an administrator gets rel.
func (rel Release) href() templ.SafeURL {
	if rel.Seedpipe {
		return "/settings/sources#seedpipe-update"
	}
	return "/settings/updates"
}
