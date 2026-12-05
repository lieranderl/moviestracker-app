package views

import "context"

// engineKindKey carries the kind of torrent engine in use ("torrserver" or
// "seedpipe") to the pages.
type engineKindKey struct{}

// WithEngineKind tells the pages rendered with ctx which engine is in use.
func WithEngineKind(ctx context.Context, kind string) context.Context {
	return context.WithValue(ctx, engineKindKey{}, kind)
}

// WithEngineKindOf tells the pages rendered with ctx to ask kind which engine
// is in use each time they render, so a long-lived stream follows a switch.
func WithEngineKindOf(ctx context.Context, kind func() string) context.Context {
	return context.WithValue(ctx, engineKindKey{}, kind)
}

// torrServerInUse reports whether TorrServer is the engine in use; pages
// rendered without one (tests, the web app) assume TorrServer.
func torrServerInUse(ctx context.Context) bool {
	var kind string
	switch v := ctx.Value(engineKindKey{}).(type) {
	case string:
		kind = v
	case func() string:
		kind = v()
	}
	return kind == "" || kind == "torrserver"
}

// engineName names the engine in use for people.
func engineName(ctx context.Context) string {
	if torrServerInUse(ctx) {
		return "TorrServer"
	}
	return "seedpipe"
}

// aboutEngine is a text about the engine in use: torrServer, translated,
// while TorrServer runs; otherwise other, a format for the engine's name.
func aboutEngine(ctx context.Context, torrServer, other string) string {
	if torrServerInUse(ctx) {
		return tr(ctx, torrServer)
	}
	return trf(ctx, other, engineName(ctx))
}
