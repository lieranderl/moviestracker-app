// Package config persists MoviesTracker's local state (accounts, sessions,
// sources and the torrent engine) in its data directory.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// fileName is the state file inside the data directory.
const fileName = "moviestracker.json"

// Defaults for a fresh install.
const (
	DefaultJacRedURL = "https://jacred.su" // #nosec G101 -- "JacRed" is a service name, not a credential
	DefaultIMDbURL   = "https://get-imdb-rating-service-asjvzhlb3q-ew.a.run.app"
)

// Roles a local account can have.
const (
	RoleAdmin  = "admin"
	RoleViewer = "viewer"
)

// State is everything MoviesTracker keeps between runs.
type State struct {
	Users    []User    `json:"users"`
	Sessions []Session `json:"sessions"`
	Sources  Sources   `json:"sources"`
	// Seedpipe is the torrent engine.
	Seedpipe Seedpipe `json:"seedpipe,omitzero"`
	// LinkSecret signs the stream links given to external players; replacing
	// it cancels every link.
	LinkSecret string `json:"linkSecret,omitempty"`
	// SeedpipeLinks records that LinkSecret was made since seedpipe became
	// the only engine: links made before carry TorrServer's file numbers.
	SeedpipeLinks bool `json:"seedpipeLinks,omitempty"`
	// Titles are the movies and series the engine's torrents belong to, by
	// lowercase info hash, so the torrents page links to their pages.
	Titles map[string]TitleRef `json:"titles,omitempty"`
	// Gateway is what is left of Other apps, the removed door for TorrServe
	// and Lampa: read once at startup to tell an admin who had it on.
	Gateway Gateway `json:"gateway,omitzero"`
	// Updates is whether Moviestracker looks for new releases.
	Updates Updates `json:"updates,omitzero"`
}

// Updates is the administrator's choice about new releases: Moviestracker
// asks GitHub once a day unless Off.
type Updates struct {
	Off bool `json:"off,omitempty"`
}

// Gateway is the saved state of Other apps, which was removed: only whether
// it was on is read, and the apps' logins are dropped on the next save.
type Gateway struct {
	Enabled bool `json:"enabled,omitempty"`
}

// TitleRef names a TMDB title: Kind is "movie" or "tv".
type TitleRef struct {
	Kind string `json:"kind"`
	ID   int    `json:"id"`
}

// User is a local account. Only the bcrypt hash of its password is kept.
type User struct {
	Username     string    `json:"username"`
	Name         string    `json:"name"`
	Role         string    `json:"role"`
	PasswordHash string    `json:"passwordHash"`
	CreatedAt    time.Time `json:"createdAt"`
}

// Session is a signed-in browser. Only a hash of its token is kept, so the
// state file cannot be used to take over a session.
type Session struct {
	TokenHash string    `json:"tokenHash"`
	Username  string    `json:"username"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// Sources are the external services discovery depends on.
type Sources struct {
	TMDBKey      string `json:"tmdbKey"`
	JacRedURL    string `json:"jacredUrl"`
	JacRedAPIKey string `json:"jacredApiKey"`
	IMDbURL      string `json:"imdbUrl"`
	IMDbOff      bool   `json:"imdbOff"`
}

// Engine modes: Moviestracker runs seedpipe itself, or uses one at URL.
const (
	EngineManaged  = "managed"
	EngineExternal = "external"
)

// EngineSeedpipe is the torrent engine, as pages name it.
const EngineSeedpipe = "seedpipe"

// Seedpipe is the seedpipe engine: managed by Moviestracker (its own token is
// kept in <data>/seedpipe), or an existing seedpipe at URL. An empty Mode
// means managed when a seedpipe program is available and external otherwise.
type Seedpipe struct {
	Mode string `json:"mode,omitempty"`
	URL  string `json:"url,omitempty"`
	// Token is an existing seedpipe's API token. It has to be sent, so it is
	// kept as is; the state file is readable by its owner only.
	Token string `json:"token,omitempty"`
}

// Legacy is what a state file saved before seedpipe became the only torrent
// engine says about TorrServer. It is read once, when the file opens: the
// next save leaves it out.
type Legacy struct {
	// TorrServer is set when the file was saved while TorrServer was the
	// engine (chosen, or the default when none was).
	TorrServer bool
	// ExternalTorrServer is set when that TorrServer was the admin's own,
	// not the one Moviestracker ran.
	ExternalTorrServer bool
	// Reachable is set when TorrServer had been opened to other devices,
	// which Other apps took over before it was removed.
	Reachable bool
}

// legacyState is the part of an old state file Legacy is read from.
type legacyState struct {
	Engine     string            `json:"engine"`
	Users      []json.RawMessage `json:"users"`
	TorrServer *struct {
		Mode    string `json:"mode"`
		Startup struct {
			Reachable bool `json:"reachable"`
		} `json:"startup"`
	} `json:"torrserver"`
}

func (l legacyState) legacy() Legacy {
	if l.TorrServer == nil {
		return Legacy{}
	}
	era := l.Engine != EngineSeedpipe
	return Legacy{
		TorrServer:         era,
		ExternalTorrServer: era && l.external(),
		Reachable:          l.TorrServer.Startup.Reachable,
	}
}

// external reports whether the TorrServer was the admin's own. An install
// with accounts that never saved a mode predates modes, when Moviestracker
// used the TorrServer at its URL.
func (l legacyState) external() bool {
	return l.TorrServer.Mode == EngineExternal || (l.TorrServer.Mode == "" && len(l.Users) > 0)
}

// Store is the state file of one data directory. It is safe for concurrent use.
type Store struct {
	mu     sync.Mutex
	path   string
	state  State
	legacy Legacy
}

// Open loads the state of dir, creating the directory (owner-only) if needed.
// A missing state file is a fresh install.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	s := &Store{path: filepath.Join(dir, fileName), state: freshState()}
	raw, err := os.ReadFile(s.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return s, nil
	case err != nil:
		return nil, fmt.Errorf("read state: %w", err)
	}
	if err := json.Unmarshal(raw, &s.state); err != nil {
		return nil, fmt.Errorf("parse %s: %w", s.path, err)
	}
	var old legacyState
	if err := json.Unmarshal(raw, &old); err == nil {
		s.legacy = old.legacy()
	}
	// The TorrServer Moviestracker ran was in use: so is the seedpipe it runs
	// now, whatever seedpipe was tried before, so its torrents come over.
	if s.legacy.TorrServer && !s.legacy.ExternalTorrServer {
		s.state.Seedpipe = Seedpipe{}
	}
	return s, nil
}

func freshState() State {
	return State{
		Sources: Sources{JacRedURL: DefaultJacRedURL, IMDbURL: DefaultIMDbURL},
	}
}

// Legacy is what the state file said about TorrServer when it opened.
func (s *Store) Legacy() Legacy { return s.legacy }

// Dir is the data directory.
func (s *Store) Dir() string { return filepath.Dir(s.path) }

// State returns a copy of the current state.
func (s *Store) State() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.clone()
}

// Update applies fn to a copy of the state and saves the result. Nothing
// changes when fn or the save fails.
func (s *Store) Update(fn func(*State) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state.clone()
	if err := fn(&next); err != nil {
		return err
	}
	if err := s.write(next); err != nil {
		return err
	}
	s.state = next
	return nil
}

// write replaces the state file atomically: a crash leaves the old or the new
// file, never a torn one.
func (s *Store) write(st State) error {
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("encode state: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), fileName+".*.tmp")
	if err != nil {
		return fmt.Errorf("save state: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("save state: %w", err)
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("save state: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("save state: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("save state: %w", err)
	}
	if err := os.Rename(tmp.Name(), s.path); err != nil {
		return fmt.Errorf("save state: %w", err)
	}
	return nil
}

// clone copies st deeply enough that neither copy's slices and maps are
// the other's: State hands out snapshots that pages read while Update
// changes the next state.
func (st State) clone() State {
	c := st
	c.Users = append([]User(nil), st.Users...)
	c.Sessions = append([]Session(nil), st.Sessions...)
	c.Titles = maps.Clone(st.Titles)
	return c
}
