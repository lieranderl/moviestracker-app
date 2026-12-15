package handlers_test

import (
	"crypto/rand"
	"net/http"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/auth"
	"github.com/lieranderl/moviestracker-app/internal/config"
	"github.com/lieranderl/moviestracker-app/internal/handlers"
)

// withSeedpipeAt makes the seedpipe at url the engine in use, saved as
// Settings → Sources saves it.
func withSeedpipeAt(t *testing.T, url string) localOption {
	return func(c *handlers.Config) { handlers.WithSeedpipeAt(t, c, url) }
}

// duneOnSeedpipe is Dune, one file, downloading.
func duneOnSeedpipe() handlers.SeedpipeTorrent {
	return handlers.SeedpipeTorrent{Hash: duneHash, Title: "Dune", Size: 1000,
		Files: []handlers.SeedpipeFile{{Path: "Dune (2021)/Dune.2021.mkv", Bytes: 1000}}}
}

// setupTestServerWithSeedpipe is a server, with an admin account, whose
// engine is the seedpipe at url.
func setupTestServerWithSeedpipe(t *testing.T, url string) (*handlers.Server, *auth.SessionManager) {
	t.Helper()
	sessions := auth.NewSessionManager(1024, rand.Reader)
	t.Cleanup(sessions.Close)
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatalf("config.Open(): %v", err)
	}
	addAccount(t, store, "admin", config.RoleAdmin)
	cfg := handlers.Config{
		Sessions:        sessions,
		Accounts:        auth.NewAccounts(store),
		Store:           store,
		MaxSSEStreams:   10,
		LoginAttempts:   5,
		LoginWindow:     time.Minute,
		LoginClientKeys: 100,
		CatalogTimeout:  2 * time.Second,
	}
	handlers.WithSeedpipeAt(t, &cfg, url)
	srv, err := handlers.NewServer(cfg)
	if err != nil {
		t.Fatalf("NewServer(): %v", err)
	}
	t.Cleanup(srv.Close)
	return srv, sessions
}

func signedIn(t *testing.T, sessions *auth.SessionManager, req *http.Request) *http.Request {
	t.Helper()
	id, err := sessions.CreateSession(&auth.User{Username: "u"})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	req.AddCookie(sessionCookie(id))
	return req
}
