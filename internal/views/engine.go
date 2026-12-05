package views

import "context"

// engineKindKey carries the kind of torrent engine in use ("torrserver" or
// "seedpipe") to the pages.
type engineKindKey struct{}

// WithEngineKind tells the pages rendered with ctx which engine is in use.
func WithEngineKind(ctx context.Context, kind string) context.Context {
	return context.WithValue(ctx, engineKindKey{}, kind)
}

// torrServerInUse reports whether TorrServer is the engine in use; pages
// rendered without one (tests, the web app) assume TorrServer.
func torrServerInUse(ctx context.Context) bool {
	kind, _ := ctx.Value(engineKindKey{}).(string)
	return kind == "" || kind == "torrserver"
}
