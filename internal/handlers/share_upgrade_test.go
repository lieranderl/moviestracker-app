package handlers_test

import (
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/config"
	"github.com/lieranderl/moviestracker-app/internal/handlers"
	"github.com/lieranderl/moviestracker-app/internal/streamlink"
)

const oldLinkSecret = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"

// stateDir is a data directory whose settings file holds raw.
func stateDir(t *testing.T, raw string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "moviestracker.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// oldLink is a link to Dune signed with oldLinkSecret.
func oldLink(t *testing.T) string {
	t.Helper()
	raw, err := hex.DecodeString(oldLinkSecret)
	if err != nil {
		t.Fatal(err)
	}
	return "/s/" + streamlink.NewSigner(raw, time.Hour).Token(duneHash, 1) + "/Dune.2021.mkv"
}

func TestLinksSharedInTheTorrServerDaysStopWorkingOnceAfterTheUpgrade(t *testing.T) {
	engine := handlers.NewSeedpipeDouble(t, duneOnSeedpipe())
	dir := stateDir(t, fmt.Sprintf(`{
  "torrserver": {"mode": "managed", "url": "http://127.0.0.1:18090"},
  "engine": "torrserver",
  "linkSecret": %q
}`, oldLinkSecret))

	l := newLocalIn(t, dir, withAdmin(t), withSeedpipeAt(t, engine.URL))
	if rr := l.do(t, httptest.NewRequest(http.MethodGet, oldLink(t), nil), nil); rr.Code == http.StatusOK {
		t.Error("a link shared from TorrServer still plays after the upgrade")
	}
	fresh := shareLink.FindString(l.do(t, httptest.NewRequest(http.MethodGet, "/torrents", nil), l.admin(t)).Body.String())
	if rr := l.do(t, httptest.NewRequest(http.MethodGet, fresh, nil), nil); fresh == "" || rr.Code != http.StatusOK {
		t.Fatalf("a link made after the upgrade (%q) = %d, want it to play", fresh, rr.Code)
	}
	rotated := l.store.State()
	if rotated.LinkSecret == oldLinkSecret || !rotated.SeedpipeLinks {
		t.Fatalf("after the upgrade the secret is unchanged or the change is not recorded: %+v", rotated.SeedpipeLinks)
	}
	l.server.Close()

	// The next start keeps the links made since.
	again := newLocalIn(t, dir, func(*config.Store) {}, withSeedpipeAt(t, engine.URL))
	if got := again.store.State().LinkSecret; got != rotated.LinkSecret {
		t.Error("the secret changed again on the next start")
	}
	if rr := again.do(t, httptest.NewRequest(http.MethodGet, fresh, nil), nil); rr.Code != http.StatusOK {
		t.Errorf("a link made after the upgrade = %d on the next start, want it to play", rr.Code)
	}
}

func TestLinksOfAnInstallThatNeverRanTorrServerKeepWorking(t *testing.T) {
	engine := handlers.NewSeedpipeDouble(t, duneOnSeedpipe())
	dir := stateDir(t, fmt.Sprintf(`{"linkSecret": %q}`, oldLinkSecret))
	l := newLocalIn(t, dir, withAdmin(t), withSeedpipeAt(t, engine.URL))
	if rr := l.do(t, httptest.NewRequest(http.MethodGet, oldLink(t), nil), nil); rr.Code != http.StatusOK {
		t.Errorf("a link signed before = %d, want it to play: only TorrServer's links are cancelled", rr.Code)
	}
	if got := l.store.State().LinkSecret; got != oldLinkSecret {
		t.Error("the secret was changed for an install that never ran TorrServer")
	}
}
