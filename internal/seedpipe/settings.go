package seedpipe

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"time"
)

const settingsPath = "/api/v1/settings"

// restartPoll is how often a restarting seedpipe is asked whether it is back.
const restartPoll = 100 * time.Millisecond

// Settings are seedpipe's engine settings, by field name (cache_mib, peers…).
type Settings struct {
	// Values are what seedpipe's next start uses: the saved value, else
	// seedpipe's default; each an int64 or a bool. A field this seedpipe
	// does not have is missing.
	Values map[string]any
	// Persisted says seedpipe can save settings; PersistenceError is why not.
	Persisted        bool
	PersistenceError string
	// RestartRequired says the saved settings differ from the running ones;
	// RestartSupported, that Restart can apply them.
	RestartRequired, RestartSupported bool
	// PeerPortError is why the peer port set could not be opened. PeerPort
	// is the port in use instead, or 0 when none could be opened.
	PeerPortError string
	PeerPort      int

	locked []string
}

// Locked reports whether a launch option of seedpipe fixes field, so that a
// saved value is ignored.
func (s Settings) Locked(field string) bool { return slices.Contains(s.locked, field) }

// settingsView is seedpipe's answer to GET and PUT /api/v1/settings.
type settingsView struct {
	Saved    map[string]json.RawMessage `json:"saved"`
	Defaults map[string]json.RawMessage `json:"defaults"`
	Running  struct {
		BTPort int `json:"bt_port"`
	} `json:"running"`
	Locked           []string `json:"locked"`
	Persisted        bool     `json:"persisted"`
	PersistenceError string   `json:"persistence_error"`
	RestartSupported bool     `json:"restart_supported"`
	RestartRequired  bool     `json:"restart_required"`
	BTPortError      string   `json:"bt_port_error"`
}

func (v settingsView) settings() (Settings, error) {
	s := Settings{
		Values: map[string]any{}, Persisted: v.Persisted, PersistenceError: v.PersistenceError,
		RestartRequired: v.RestartRequired, RestartSupported: v.RestartSupported, PeerPortError: v.BTPortError, PeerPort: v.Running.BTPort,
		locked: v.Locked,
	}
	for field, raw := range v.Defaults {
		if saved := v.Saved[field]; isSet(saved) && !s.Locked(field) {
			raw = saved
		}
		value, err := settingValue(raw)
		if err != nil {
			return Settings{}, fmt.Errorf("seedpipe setting %s: %w", field, err)
		}
		s.Values[field] = value
	}
	return s, nil
}

// isSet reports whether a saved value is one: null means the default.
func isSet(raw json.RawMessage) bool { return len(raw) > 0 && string(raw) != "null" }

func settingValue(raw json.RawMessage) (any, error) {
	var on bool
	if json.Unmarshal(raw, &on) == nil && isSet(raw) {
		return on, nil
	}
	var n *int64
	if err := json.Unmarshal(raw, &n); err != nil || n == nil {
		return nil, fmt.Errorf("%s is neither a whole number nor on or off", raw)
	}
	return *n, nil
}

// Settings reads seedpipe's engine settings.
func (e *Engine) Settings(ctx context.Context) (Settings, error) {
	c, err := e.client()
	if err != nil {
		return Settings{}, err
	}
	var view settingsView
	if _, err := c.get(ctx, settingsPath, &view); err != nil {
		return Settings{}, err
	}
	return view.settings()
}

// SaveSettings saves changes (int64 or bool, by field) and returns the
// settings after it. seedpipe replaces every saved value at once, so the
// others are read first and sent back; a value that is seedpipe's default is
// left unsaved, to follow the default of a later seedpipe. Speed limits and
// no_upload apply at once, the rest at the next start (Restart).
func (e *Engine) SaveSettings(ctx context.Context, changes map[string]any) (Settings, error) {
	e.settings.Lock()
	defer e.settings.Unlock()
	c, err := e.client()
	if err != nil {
		return Settings{}, err
	}
	var view settingsView
	if _, err := c.get(ctx, settingsPath, &view); err != nil {
		return Settings{}, err
	}
	next := map[string]json.RawMessage{}
	for field, raw := range view.Saved {
		if isSet(raw) {
			next[field] = raw
		}
	}
	for field, value := range changes {
		standard, ok := view.Defaults[field]
		if !ok {
			return Settings{}, fmt.Errorf("this seedpipe has no setting %s", field)
		}
		raw, err := json.Marshal(value)
		if err != nil {
			return Settings{}, err
		}
		if string(raw) == string(standard) {
			delete(next, field)
			continue
		}
		next[field] = raw
	}
	var after settingsView
	if _, err := c.exchange(ctx, http.MethodPut, settingsPath, next, &after); err != nil {
		return Settings{}, err
	}
	return after.settings()
}

// Restart restarts seedpipe's engine in place to apply saved settings, and
// returns once it runs with them. Streams and HLS sessions end. The old
// engine may answer for a moment after the request, so it is over only when
// an engine started since answers.
func (e *Engine) Restart(ctx context.Context) error {
	c, err := e.client()
	if err != nil {
		return err
	}
	req, err := c.request(ctx, http.MethodPost, "/api/v1/restart", "", nil)
	if err != nil {
		return err
	}
	asked := time.Now()
	if _, err := c.do(req, nil); err != nil {
		return err
	}
	tick := time.NewTicker(restartPoll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("seedpipe did not come back: %w", ctx.Err())
		case <-tick.C:
		}
		st, err := e.Status(ctx)
		if err != nil || time.Duration(st.UptimeMS)*time.Millisecond > time.Since(asked) {
			continue
		}
		e.mu.Lock()
		e.cache.at = time.Time{}
		e.mu.Unlock()
		return nil
	}
}
