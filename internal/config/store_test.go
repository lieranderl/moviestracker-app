package config_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/lieranderl/moviestracker-app/internal/config"
)

func TestSettingsSavedByOneRunAreReadByTheNext(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	store, err := config.Open(dir)
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	err = store.Update(func(s *config.State) error {
		s.Sources.TMDBKey = "tmdb-secret"
		s.Seedpipe.URL = "http://192.168.1.50:7373"
		return nil
	})
	if err != nil {
		t.Fatalf("Update(): %v", err)
	}

	reopened, err := config.Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	got := reopened.State()
	if got.Sources.TMDBKey != "tmdb-secret" || got.Seedpipe.URL != "http://192.168.1.50:7373" {
		t.Fatalf("reopened state = %+v, want the saved TMDB key and seedpipe URL", got)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(dir, "moviestracker.json"))
		if err != nil {
			t.Fatalf("stat state file: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("state file mode = %o, want 600: it holds keys and password hashes", perm)
		}
	}
}

func TestAFreshInstallStartsFromDefaults(t *testing.T) {
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	got := store.State()
	if len(got.Users) != 0 {
		t.Errorf("fresh install has users %+v", got.Users)
	}
	if got.Sources.JacRedURL != "https://jacred.su" || got.Sources.TMDBKey != "" {
		t.Errorf("fresh sources = %+v, want public JacRed and no TMDB key", got.Sources)
	}
	if got.Seedpipe != (config.Seedpipe{}) {
		t.Errorf("fresh seedpipe = %+v, want the one Moviestracker runs", got.Seedpipe)
	}
	if store.Legacy() != (config.Legacy{}) {
		t.Errorf("a fresh install has TorrServer settings %+v", store.Legacy())
	}
}

func TestARejectedUpdateChangesNothing(t *testing.T) {
	dir := t.TempDir()
	store, err := config.Open(dir)
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	refused := errors.New("refused")
	err = store.Update(func(s *config.State) error {
		s.Sources.TMDBKey = "half-written"
		return refused
	})
	if !errors.Is(err, refused) {
		t.Fatalf("Update() error = %v, want the callback's error", err)
	}
	if got := store.State().Sources.TMDBKey; got != "" {
		t.Errorf("TMDB key after refused update = %q, want empty", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "moviestracker.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("state file written by a refused update (stat error %v)", err)
	}
}

func TestEnvironmentVariablesOverrideStoredSources(t *testing.T) {
	vars := map[string]string{ // #nosec G101 -- test fixtures, not credentials
		"TMDB_API_KEY": "dev-key",
		"JACRED_URL":   "http://jacred.lan:9117",
	}
	env := config.EnvFrom(func(name string) string { return vars[name] })
	stored := config.State{
		Sources: config.Sources{TMDBKey: "stored-key", JacRedURL: "https://jacred.su", JacRedAPIKey: "stored-jacred", IMDbURL: "https://imdb.example"}, // #nosec G101 -- test fixtures
	}

	got := env.Apply(stored)
	want := config.State{
		Sources: config.Sources{TMDBKey: "dev-key", JacRedURL: "http://jacred.lan:9117", JacRedAPIKey: "stored-jacred", IMDbURL: "https://imdb.example"}, // #nosec G101 -- test fixtures
	}
	if got.Sources != want.Sources {
		t.Errorf("Apply() = %+v\nwant %+v", got.Sources, want.Sources)
	}
	if env.TMDBKey == "" || env.JacRedAPIKey != "" {
		t.Errorf("env = %+v: set variables must show as overrides, unset ones must not", env)
	}
}

func TestTheSharedTMDBKeyIsUsedOnlyWithoutAnOwnKey(t *testing.T) {
	for _, tc := range []struct {
		name, env, stored, want string
		shared                  bool
	}{
		{"nothing set", "", "", "shared-key", true},
		{"a key saved in Sources", "", "own-key", "own-key", false},
		{"TMDB_API_KEY", "dev-key", "own-key", "dev-key", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := config.EnvFrom(func(name string) string {
				if name == "TMDB_API_KEY" {
					return tc.env
				}
				return ""
			})
			env.SharedTMDBKey = "shared-key" // #nosec G101 -- a test fixture
			st := config.State{Sources: config.Sources{TMDBKey: tc.stored}}
			if got := env.Apply(st).Sources.TMDBKey; got != tc.want {
				t.Errorf("TMDB key in use = %q, want %q", got, tc.want)
			}
			if got := env.UsesSharedTMDBKey(st); got != tc.shared {
				t.Errorf("UsesSharedTMDBKey() = %v, want %v", got, tc.shared)
			}
		})
	}
}

// Moviestracker's JacRed project key is used for jacred.su only, and only
// without a key of one's own: it never goes to another JacRed.
func TestTheSharedJacRedKeyIsUsedOnlyForJacredSuWithoutAnOwnKey(t *testing.T) {
	for _, tc := range []struct {
		name, env, url, stored, want string
		shared                       bool
	}{
		{"nothing set", "", "https://jacred.su", "", "project-key", true},
		{"the search API's address", "", "https://api.jacred.su/", "", "project-key", true},
		{"a key saved in Sources", "", "https://jacred.su", "own-key", "own-key", false},
		{"JACRED_APIKEY", "dev-key", "https://jacred.su", "own-key", "dev-key", false},
		{"a private JacRed", "", "http://nas:9117", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := config.EnvFrom(func(name string) string {
				if name == "JACRED_APIKEY" {
					return tc.env
				}
				return ""
			})
			env.SharedJacRedKey = "project-key" // #nosec G101 -- a test fixture
			st := config.State{Sources: config.Sources{JacRedURL: tc.url, JacRedAPIKey: tc.stored}}
			if got := env.Apply(st).Sources.JacRedAPIKey; got != tc.want {
				t.Errorf("JacRed key in use = %q, want %q", got, tc.want)
			}
			if got := env.UsesSharedJacRedKey(st); got != tc.shared {
				t.Errorf("UsesSharedJacRedKey() = %v, want %v", got, tc.shared)
			}
		})
	}
}

// A state read from the store is a snapshot: later updates never change it,
// so pages can read it while a background task saves titles.
func TestAStateReadEarlierIsNotChangedByLaterUpdates(t *testing.T) {
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(st *config.State) error {
		st.Titles = map[string]config.TitleRef{"aaa": {Kind: "movie", ID: 1}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	snapshot := store.State().Titles

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 50 {
			_ = store.Update(func(st *config.State) error {
				st.Titles[fmt.Sprintf("h%d", i)] = config.TitleRef{Kind: "tv", ID: i + 1}
				return nil
			})
		}
	}()
	for reading := true; reading; {
		select {
		case <-done:
			reading = false
		default:
			_ = snapshot["aaa"] // a page rendering, as the updates go on
		}
	}
	if len(snapshot) != 1 {
		t.Errorf("the earlier snapshot has %d titles, want the 1 it was read with", len(snapshot))
	}
	if n := len(store.State().Titles); n != 51 {
		t.Errorf("the store has %d titles, want 51", n)
	}
}

// legacyFile is a state file saved by a Moviestracker that ran TorrServer
// for an admin: engine is what it saved as the engine ("" when none was),
// mode where TorrServer ran.
func legacyFile(t *testing.T, engine, mode string) string {
	t.Helper()
	dir := t.TempDir()
	engineKey := ""
	if engine != "" {
		engineKey = fmt.Sprintf(`"engine": %q,`, engine)
	}
	raw := fmt.Sprintf(`{
  "users": [{"username": "admin", "name": "Admin", "role": "admin", "passwordHash": "$2a$10$abcdefghijklmnopqrstuv", "createdAt": "2026-01-02T03:04:05Z"}],
  "sessions": [],
  "sources": {"tmdbKey": "", "jacredUrl": "https://jacred.su", "jacredApiKey": "", "imdbUrl": "https://imdb.example", "imdbOff": false},
  "torrserver": {"mode": %q, "url": "http://127.0.0.1:8090", "startup": {"maxSize": 67108864, "reachable": true}},
  %s
  "linkSecret": "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff",
  "gateway": {"enabled": true, "logins": [{"name": "TV"}]}
}`, mode, engineKey)
	if err := os.WriteFile(filepath.Join(dir, "moviestracker.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestAStateFileFromTheTorrServerDaysStillOpens(t *testing.T) {
	for _, tc := range []struct {
		name, engine, mode string
		want               config.Legacy
	}{
		{"TorrServer chosen, run by Moviestracker", "torrserver", "managed", config.Legacy{TorrServer: true, Reachable: true}},
		{"no engine saved, run by Moviestracker", "", "managed", config.Legacy{TorrServer: true, Reachable: true}},
		{"the admin's own TorrServer", "torrserver", "external", config.Legacy{TorrServer: true, ExternalTorrServer: true, Reachable: true}},
		{"no mode saved, from before modes, with accounts", "torrserver", "", config.Legacy{TorrServer: true, ExternalTorrServer: true, Reachable: true}},
		{"seedpipe already chosen", "seedpipe", "external", config.Legacy{Reachable: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := config.Open(legacyFile(t, tc.engine, tc.mode))
			if err != nil {
				t.Fatalf("Open(): %v", err)
			}
			if got := store.Legacy(); got != tc.want {
				t.Errorf("Legacy() = %+v, want %+v", got, tc.want)
			}
			st := store.State()
			if len(st.Users) != 1 || st.Users[0].Username != "admin" || st.LinkSecret == "" || !st.Gateway.Enabled {
				t.Errorf("the accounts, link secret or Other apps were lost: %+v", st)
			}
			if st.Seedpipe != (config.Seedpipe{}) {
				t.Errorf("seedpipe = %+v, want the one Moviestracker runs", st.Seedpipe)
			}
		})
	}
}

func TestTheFirstSaveLeavesTorrServerSettingsOut(t *testing.T) {
	dir := legacyFile(t, "torrserver", "external")
	store, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(*config.State) error { return nil }); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "moviestracker.json")) // #nosec G304 -- the test's own file
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"torrserver"`, `"engine"`} {
		if strings.Contains(string(raw), key) {
			t.Errorf("the saved file still has %s:\n%s", key, raw)
		}
	}
	reopened, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.Legacy(); got != (config.Legacy{}) {
		t.Errorf("after a save, Legacy() = %+v, want nothing left", got)
	}
}

func TestSeedpipeEnvironmentVariablesOverrideTheSavedSeedpipe(t *testing.T) {
	vars := map[string]string{"SEEDPIPE_URL": "http://nas.lan:7373", "SEEDPIPE_TOKEN": "env-token"} // #nosec G101 -- test fixtures
	env := config.EnvFrom(func(name string) string { return vars[name] })
	got := env.Apply(config.State{Seedpipe: config.Seedpipe{Mode: config.EngineManaged, URL: "http://other:7373", Token: "saved"}}).Seedpipe
	if got.URL != "http://nas.lan:7373" || got.Token != "env-token" {
		t.Errorf("seedpipe in use = %+v", got)
	}
	if env.SeedpipeURL == "" {
		t.Error("SEEDPIPE_URL is not an override the Sources page can show")
	}
}

// An admin who tried their own seedpipe and went back to the TorrServer
// Moviestracker ran left that seedpipe saved: after the upgrade the app runs
// its own seedpipe, so that TorrServer's torrents can come over.
func TestASeedpipeTriedBeforeGoingBackToTorrServerIsNotUsed(t *testing.T) {
	dir := legacyFile(t, "torrserver", "managed")
	path := filepath.Join(dir, "moviestracker.json")
	raw, err := os.ReadFile(path) // #nosec G304 -- the test's own file
	if err != nil {
		t.Fatal(err)
	}
	raw = []byte(strings.Replace(string(raw), `"linkSecret"`, `"seedpipe": {"mode": "external", "url": "http://nas.lan:7373", "token": "old"},
  "linkSecret"`, 1))
	if err := os.WriteFile(path, raw, 0o600); err != nil { // #nosec G703 -- the test's own file
		t.Fatal(err)
	}
	store, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := store.State().Seedpipe; got != (config.Seedpipe{}) {
		t.Errorf("seedpipe = %+v, want the one Moviestracker runs", got)
	}

	// The admin's own TorrServer had no torrents here: their seedpipe stays.
	dir = legacyFile(t, "torrserver", "external")
	path = filepath.Join(dir, "moviestracker.json")
	raw, _ = os.ReadFile(path) // #nosec G304 -- the test's own file
	raw = []byte(strings.Replace(string(raw), `"linkSecret"`, `"seedpipe": {"mode": "external", "url": "http://nas.lan:7373", "token": "old"},
  "linkSecret"`, 1))
	if err := os.WriteFile(path, raw, 0o600); err != nil { // #nosec G703 -- the test's own file
		t.Fatal(err)
	}
	store, err = config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := store.State().Seedpipe; got.Mode != config.EngineExternal || got.URL != "http://nas.lan:7373" {
		t.Errorf("seedpipe = %+v, want the admin's own kept", got)
	}
}
