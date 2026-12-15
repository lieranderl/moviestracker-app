package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/process"

	"github.com/lieranderl/moviestracker-app/internal/config"
)

// torrServerVariables set up TorrServer, which is no longer a torrent engine.
var torrServerVariables = []string{
	"MT_ENGINE",
	"TORRSERVER_URL",
	"TORRSERVER_USER",
	"TORRSERVER_PASSWORD",
	"MT_TORRSERVER_BIN",
	"MT_TORRSERVER_LISTEN",
	"MT_TORRSERVER_TLS_LISTEN",
}

// ignoredVariables are the TorrServer variables set in the environment.
func ignoredVariables(getenv func(string) string) []string {
	var set []string
	for _, name := range torrServerVariables {
		if strings.TrimSpace(getenv(name)) != "" {
			set = append(set, name)
		}
	}
	return set
}

// sayTorrServerIsGone tells an admin coming from TorrServer, on the
// dashboard's problems, what seedpipe as the only engine changed for them.
func sayTorrServerIsGone(log *slog.Logger, legacy config.Legacy, getenv func(string) string) {
	if names := ignoredVariables(getenv); len(names) > 0 {
		log.Warn("seedpipe is the only torrent engine now, so these environment variables are ignored: "+strings.Join(names, ", "), "variables", strings.Join(names, ","))
	}
	if legacy.ExternalTorrServer || strings.TrimSpace(getenv("TORRSERVER_URL")) != "" {
		log.Warn("Moviestracker now streams with seedpipe, not the TorrServer you set up: that TorrServer's torrents were not brought over, so add them again")
	}
}

// leftoverTorrServerURL is where the TorrServer Moviestracker ran listened,
// unless that port was taken.
const leftoverTorrServerURL = "http://127.0.0.1:18090"

// leftoverTorrServerURLs are where a TorrServer an earlier run left may
// listen: its usual address, and the port of each running program started
// with this data folder's engineDir as its --path, as Moviestracker started
// TorrServer, since one that found its port taken used another.
func leftoverTorrServerURLs(engineDir string) []string {
	urls := []string{leftoverTorrServerURL}
	procs, err := process.Processes()
	if err != nil {
		return urls
	}
	want := filepath.Clean(engineDir)
	for _, p := range procs {
		args, err := p.CmdlineSlice()
		if err != nil {
			continue
		}
		var path, port string
		for i := 0; i+1 < len(args); i++ {
			switch args[i] {
			case "--path":
				path = args[i+1]
			case "--port":
				port = args[i+1]
			}
		}
		n, err := strconv.Atoi(port)
		if path == "" || filepath.Clean(path) != want || err != nil || n <= 0 || n > 65535 {
			continue
		}
		if url := "http://127.0.0.1:" + strconv.Itoa(n); !slices.Contains(urls, url) {
			urls = append(urls, url)
		}
	}
	return urls
}

// leftoverUser is the login Moviestracker gave the TorrServer it ran.
const leftoverUser = "moviestracker"

// stopLeftoverTorrServer shuts down the TorrServer an earlier Moviestracker
// ran at base and left running (macOS has no parent-death signal): it would
// keep its database in engineDir locked, so its torrents could never come
// over. Only a TorrServer that takes that Moviestracker's login and refuses
// a wrong one is stopped; it waits up to wait for it to go, and reports
// whether there was one.
func stopLeftoverTorrServer(ctx context.Context, engineDir, base string, wait time.Duration) bool {
	if _, err := os.Stat(filepath.Join(engineDir, "config.db")); err != nil {
		return false
	}
	password := leftoverPassword(engineDir)
	if password == "" {
		return false
	}
	client := &http.Client{Timeout: 2 * time.Second}
	if !acceptsLogin(ctx, client, base, password) || acceptsLogin(ctx, client, base, password+"-wrong") {
		return false
	}
	slog.Info("stopping the TorrServer an earlier run left running", "address", base)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/shutdown", nil)
	if err != nil {
		return false
	}
	req.SetBasicAuth(leftoverUser, password)
	if resp, err := client.Do(req); err == nil {
		_ = resp.Body.Close()
	}
	for deadline := time.Now().Add(wait); acceptsLogin(ctx, client, base, password); {
		if time.Now().After(deadline) {
			slog.Warn("the TorrServer an earlier run left running did not stop", "address", base)
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	return true
}

// leftoverPassword is the TorrServer password in engineDir's accs.db, or ""
// when there is none.
func leftoverPassword(engineDir string) string {
	raw, err := os.ReadFile(filepath.Join(engineDir, "accs.db")) // #nosec G304 -- the data directory's own file
	if err != nil {
		return ""
	}
	var accounts map[string]string
	if json.Unmarshal(raw, &accounts) != nil || len(accounts[leftoverUser]) < 32 {
		return ""
	}
	return accounts[leftoverUser]
}

// acceptsLogin reports whether the TorrServer at base reads its settings
// for password.
func acceptsLogin(ctx context.Context, client *http.Client, base, password string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/settings", strings.NewReader(`{"action":"get"}`))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(leftoverUser, password)
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}
