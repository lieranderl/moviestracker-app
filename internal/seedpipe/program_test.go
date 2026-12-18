package seedpipe_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
)

// exe is the name of a program on this system: "seedpipe.exe" on Windows.
func exe(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// program writes a stand-in program at path, making its folder.
func program(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o700); err != nil { // #nosec G306 -- a program
		t.Fatal(err)
	}
	return path
}

// bundledVersion is the version seedpipe.lock pins.
func bundledVersion(t *testing.T) seedpipe.Version {
	t.Helper()
	v, ok := seedpipe.ParseVersion(seedpipe.Bundled().Version)
	if !ok {
		t.Fatalf("the lock's version %q is not a version", seedpipe.Bundled().Version)
	}
	return v
}

// bundled puts seedpipe and its worker beside a Moviestracker executable and
// returns that executable and the seedpipe program.
func bundled(t *testing.T) (executable, binary string) {
	t.Helper()
	dir := t.TempDir()
	binary = program(t, filepath.Join(dir, exe("seedpipe")))
	program(t, filepath.Join(dir, exe("seedpipe-hls-worker")))
	return filepath.Join(dir, "moviestracker"), binary
}

// nothingBundled is a Moviestracker executable without seedpipe beside it.
func nothingBundled(t *testing.T) string {
	return filepath.Join(t.TempDir(), "moviestracker")
}

// download puts a complete downloaded seedpipe v into dataDir and returns
// its seedpipe program.
func download(t *testing.T, dataDir string, v seedpipe.Version) string {
	t.Helper()
	dir := filepath.Join(dataDir, "seedpipe", "bin", v.String())
	binary := program(t, filepath.Join(dir, exe("seedpipe")))
	program(t, filepath.Join(dir, exe("seedpipe-hls-worker")))
	if err := os.WriteFile(filepath.Join(dir, seedpipe.OKFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return binary
}

func noEnv(string) string { return "" }

func TestMT_SEEDPIPE_BINAlwaysWins(t *testing.T) {
	executable, _ := bundled(t)
	data := t.TempDir()
	newer := bundledVersion(t)
	newer.Patch++
	download(t, data, newer)
	dir := t.TempDir()
	custom := program(t, filepath.Join(dir, exe("seedpipe")))
	worker := program(t, filepath.Join(dir, exe("seedpipe-hls-worker")))
	getenv := func(k string) string {
		if k == "MT_SEEDPIPE_BIN" {
			return custom
		}
		return ""
	}
	want := seedpipe.Program{Binary: custom, Worker: worker, Override: true}
	if got := seedpipe.Choose(getenv, executable, data); got != want {
		t.Errorf("chose %+v, want %+v", got, want)
	}
}

func TestAMistypedMT_SEEDPIPE_BINMeansNoSeedpipe(t *testing.T) {
	executable, _ := bundled(t)
	data := t.TempDir()
	download(t, data, bundledVersion(t))
	getenv := func(k string) string {
		if k == "MT_SEEDPIPE_BIN" {
			return filepath.Join(data, "typo")
		}
		return ""
	}
	want := seedpipe.Program{Override: true}
	if got := seedpipe.Choose(getenv, executable, data); got != want {
		t.Errorf("chose %+v, want %+v", got, want)
	}
}

func TestTheBundledSeedpipeIsChosenWhenNothingWasDownloaded(t *testing.T) {
	executable, binary := bundled(t)
	want := seedpipe.Program{
		Binary:  binary,
		Worker:  filepath.Join(filepath.Dir(binary), exe("seedpipe-hls-worker")),
		Version: seedpipe.Bundled().Version,
	}
	if got := seedpipe.Choose(noEnv, executable, t.TempDir()); got != want {
		t.Errorf("chose %+v, want %+v", got, want)
	}
	if got := seedpipe.Choose(noEnv, nothingBundled(t), t.TempDir()); got != (seedpipe.Program{}) {
		t.Errorf("chose %+v with no seedpipe anywhere", got)
	}
}

func TestADownloadedNewerSeedpipeWinsOverTheBundledOne(t *testing.T) {
	executable, _ := bundled(t)
	data := t.TempDir()
	base := bundledVersion(t)
	patch, minor := base, base
	patch.Patch++
	minor.Minor++
	minor.Patch = 0
	download(t, data, patch)
	binary := download(t, data, minor)
	want := seedpipe.Program{
		Binary:  binary,
		Worker:  filepath.Join(filepath.Dir(binary), exe("seedpipe-hls-worker")),
		Version: minor.String(),
	}
	if got := seedpipe.Choose(noEnv, executable, data); got != want {
		t.Errorf("chose %+v, want %+v", got, want)
	}
}

func TestANewerBundledSeedpipeWinsOverAnOlderDownload(t *testing.T) {
	base := bundledVersion(t)
	older := base
	switch {
	case base.Patch > 0:
		older.Patch--
	case base.Minor > 0:
		older.Minor--
	default:
		t.Skipf("no older seedpipe of the same major than %s", base)
	}
	executable, binary := bundled(t)
	data := t.TempDir()
	download(t, data, older)
	download(t, data, base) // the same version as the bundled one
	if got := seedpipe.Choose(noEnv, executable, data); got.Binary != binary || got.Version != base.String() {
		t.Errorf("chose %+v, want the bundled %s", got, binary)
	}
}

func TestIncompleteBadPendingOrOtherMajorDownloadsAreSkipped(t *testing.T) {
	data := t.TempDir()
	base := bundledVersion(t)
	at := func(patch int) seedpipe.Version {
		return seedpipe.Version{Major: base.Major, Minor: base.Minor, Patch: base.Patch + patch}
	}
	good := download(t, data, at(1))

	unfinished := download(t, data, at(2))
	if err := os.Remove(filepath.Join(filepath.Dir(unfinished), seedpipe.OKFile)); err != nil {
		t.Fatal(err)
	}
	workerless := download(t, data, at(3))
	if err := os.Remove(filepath.Join(filepath.Dir(workerless), exe("seedpipe-hls-worker"))); err != nil {
		t.Fatal(err)
	}
	download(t, data, at(4))
	if err := seedpipe.MarkBad(data, at(4).String(), "it did not start"); err != nil {
		t.Fatal(err)
	}
	download(t, data, at(5))
	if err := seedpipe.SetPending(data, at(5).String()); err != nil {
		t.Fatal(err)
	}
	download(t, data, seedpipe.Version{Major: base.Major + 1})
	program(t, filepath.Join(data, "seedpipe", "bin", "not-a-version", exe("seedpipe")))

	if got := seedpipe.Choose(noEnv, nothingBundled(t), data); got.Binary != good || got.Version != at(1).String() {
		t.Errorf("chose %+v, want %s", got, good)
	}
	if got := seedpipe.Pending(data); got != at(5).String() {
		t.Errorf("pending = %q, want %q", got, at(5))
	}

	if err := seedpipe.ClearPending(data); err != nil {
		t.Fatal(err)
	}
	if got := seedpipe.Pending(data); got != "" {
		t.Errorf("pending = %q after it was cleared", got)
	}
	if got := seedpipe.Choose(noEnv, nothingBundled(t), data); got.Version != at(5).String() {
		t.Errorf("chose %+v, want %s once it is no longer pending", got, at(5))
	}
}

func TestAVersionMarkedBadCanBeClearedAgain(t *testing.T) {
	executable, bundledBinary := bundled(t)
	data := t.TempDir()
	newer := bundledVersion(t)
	newer.Patch++
	binary := download(t, data, newer)

	if err := seedpipe.MarkBad(data, newer.String(), "it did not start"); err != nil {
		t.Fatal(err)
	}
	if got, err := seedpipe.BadVersions(data); err != nil || got[newer.String()] != "it did not start" || len(got) != 1 {
		t.Errorf("bad versions = %v, %v", got, err)
	}
	if got := seedpipe.Choose(noEnv, executable, data); got.Binary != bundledBinary {
		t.Errorf("chose %+v, want the bundled one over a bad download", got)
	}

	if err := seedpipe.ClearBad(data, newer.String()); err != nil {
		t.Fatal(err)
	}
	if got, err := seedpipe.BadVersions(data); err != nil || len(got) != 0 {
		t.Errorf("bad versions = %v, %v after clearing", got, err)
	}
	if got := seedpipe.Choose(noEnv, executable, data); got.Binary != binary {
		t.Errorf("chose %+v, want the download once it is no longer bad", got)
	}
	if err := seedpipe.ClearBad(data, "9.9.9"); err != nil {
		t.Errorf("clearing a version never marked bad: %v", err)
	}
}

func TestADamagedListOfBadVersionsTrustsNoDownload(t *testing.T) {
	for name, list := range map[string]string{
		"empty":       "",
		"cut short":   `{"1.0.0": "it did`,
		"not reasons": `{"1.0.0": 1}`,
	} {
		t.Run(name, func(t *testing.T) {
			executable, bundledBinary := bundled(t)
			data := t.TempDir()
			newer := bundledVersion(t)
			newer.Patch++
			download(t, data, newer)
			path := filepath.Join(data, "seedpipe", "bin", "bad.json")
			if err := os.WriteFile(path, []byte(list), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := seedpipe.Choose(noEnv, executable, data); got.Binary != bundledBinary {
				t.Errorf("chose %+v, want the bundled one while any download may be bad", got)
			}
			if _, err := seedpipe.BadVersions(data); err == nil {
				t.Error("the damaged list reads as fine")
			}
			// The versions it held are not forgotten by marking another.
			if err := seedpipe.MarkBad(data, "9.9.9", "it did not start"); err == nil {
				t.Error("marked a version bad over the damaged list")
			}
			if err := seedpipe.ClearBad(data, "9.9.9"); err == nil {
				t.Error("cleared a version over the damaged list")
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != list { // #nosec G304 -- the test's temporary directory
				t.Errorf("the damaged list became %q, %v", got, err)
			}
		})
	}
}

func TestTheOldFlatSeedpipeIsUsedOnlyWhenNothingElseExists(t *testing.T) {
	data := t.TempDir()
	flat := program(t, filepath.Join(data, "seedpipe", "bin", exe("seedpipe")))
	worker := program(t, filepath.Join(data, "seedpipe", "bin", exe("seedpipe-hls-worker")))
	want := seedpipe.Program{Binary: flat, Worker: worker}
	if got := seedpipe.Choose(noEnv, nothingBundled(t), data); got != want {
		t.Errorf("chose %+v, want %+v", got, want)
	}

	executable, binary := bundled(t)
	if got := seedpipe.Choose(noEnv, executable, data); got.Binary != binary {
		t.Errorf("chose %+v, want the bundled one over the old flat one", got)
	}

	downloaded := download(t, data, bundledVersion(t))
	if got := seedpipe.Choose(noEnv, nothingBundled(t), data); got.Binary != downloaded {
		t.Errorf("chose %+v, want the download over the old flat one", got)
	}
}
