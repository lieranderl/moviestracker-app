package seedpipe

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Program is the seedpipe Moviestracker runs, and the HLS worker beside it.
type Program struct {
	Binary   string // "" when there is no seedpipe to run
	Worker   string // "" when there is no worker beside Binary
	Version  string // "" when unknown (MT_SEEDPIPE_BIN or the old flat folder)
	Override bool   // chosen by MT_SEEDPIPE_BIN
}

// OKFile is the file a downloaded seedpipe folder holds once it is complete
// and checked. A folder without it is never run.
const OKFile = ".ok"

// Choose returns the seedpipe program to run.
//
// MT_SEEDPIPE_BIN always wins, as FindBinary reads it: a path that does not
// exist means no seedpipe at all, so a typo is not silently ignored.
// Otherwise it runs the newest of the seedpipe beside the Moviestracker
// executable (the version seedpipe.lock pins) and the complete downloads in
// <dataDir>/seedpipe/bin/<version>/ that are of the same major version, no
// older than the lock's, not marked bad and not pending. On a tie the
// bundled one wins. With none of them it runs the old
// <dataDir>/seedpipe/bin/seedpipe ("seedpipe.exe" on Windows), if any.
func Choose(getenv func(string) string, executable, dataDir string) Program {
	if strings.TrimSpace(getenv("MT_SEEDPIPE_BIN")) != "" {
		binary := FindBinary(getenv, executable, dataDir)
		return Program{Binary: binary, Worker: FindWorker(binary), Override: true}
	}
	bundled := ""
	if p := filepath.Join(filepath.Dir(executable), programName("seedpipe")); isProgram(p) {
		bundled = absolute(p)
	}
	base, baseOK := ParseVersion(Bundled().Version)
	binary, version, found := "", Version{}, false
	if baseOK {
		binary, version, found = newestDownload(dataDir, base)
	}
	switch {
	case found && (bundled == "" || base.Less(version)):
		return Program{Binary: binary, Worker: FindWorker(binary), Version: version.String()}
	case bundled != "":
		return Program{Binary: bundled, Worker: FindWorker(bundled), Version: Bundled().Version}
	}
	if flat := filepath.Join(binDir(dataDir), programName("seedpipe")); isProgram(flat) {
		flat = absolute(flat)
		return Program{Binary: flat, Worker: FindWorker(flat)}
	}
	return Program{}
}

// newestDownload is the newest complete download Moviestracker may run in
// place of base.
func newestDownload(dataDir string, base Version) (binary string, version Version, found bool) {
	entries, err := os.ReadDir(binDir(dataDir))
	if err != nil {
		return "", Version{}, false
	}
	bad, err := BadVersions(dataDir)
	if err != nil {
		// Any download may be one marked bad.
		return "", Version{}, false
	}
	pending := Pending(dataDir)
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || name == ".download" || name == badFile || name == pendingFile {
			continue
		}
		// Only folders named exactly as the markers name a version count.
		v, ok := ParseVersion(name)
		if !ok || v.String() != name || !v.CompatibleWith(base) {
			continue
		}
		if _, isBad := bad[name]; isBad || name == pending {
			continue
		}
		dir := filepath.Join(binDir(dataDir), name)
		p := filepath.Join(dir, programName("seedpipe"))
		if !exists(filepath.Join(dir, OKFile)) || !isProgram(p) || FindWorker(p) == "" {
			continue
		}
		if !found || version.Less(v) {
			binary, version, found = absolute(p), v, true
		}
	}
	return binary, version, found
}

const (
	badFile     = "bad.json"
	pendingFile = "pending"
)

// BadVersions are the downloaded seedpipe versions not to run, each with
// the reason; none when the list does not exist. A list that exists but
// cannot be read is an error, and then no download is run.
func BadVersions(dataDir string) (map[string]string, error) {
	data, err := os.ReadFile(filepath.Join(binDir(dataDir), badFile)) // #nosec G304 -- Moviestracker's own data folder
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the bad seedpipe versions: %w", err)
	}
	var bad map[string]string
	if err := json.Unmarshal(data, &bad); err != nil || bad == nil {
		return nil, fmt.Errorf("the list of bad seedpipe versions is damaged: %s", filepath.Join(binDir(dataDir), badFile))
	}
	return bad, nil
}

// MarkBad keeps the downloaded seedpipe version from being run, saying why.
// It leaves a list it cannot read as it is, not to forget what it holds.
func MarkBad(dataDir, version, reason string) error {
	bad, err := BadVersions(dataDir)
	if err != nil {
		return err
	}
	bad[version] = reason
	return writeBad(dataDir, bad)
}

// ClearBad lets the downloaded seedpipe version run again.
func ClearBad(dataDir, version string) error {
	bad, err := BadVersions(dataDir)
	if err != nil {
		return err
	}
	if _, ok := bad[version]; !ok {
		return nil
	}
	delete(bad, version)
	return writeBad(dataDir, bad)
}

func writeBad(dataDir string, bad map[string]string) error {
	data, err := json.MarshalIndent(bad, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the bad seedpipe versions: %w", err)
	}
	return writeAtomic(filepath.Join(binDir(dataDir), badFile), data)
}

// Pending is the downloaded seedpipe version waiting for its first run to
// prove it works, or "" when there is none. It is not chosen while pending.
func Pending(dataDir string) string {
	data, err := os.ReadFile(filepath.Join(binDir(dataDir), pendingFile)) // #nosec G304 -- Moviestracker's own data folder
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// SetPending marks the downloaded seedpipe version as pending.
func SetPending(dataDir, version string) error {
	return writeAtomic(filepath.Join(binDir(dataDir), pendingFile), []byte(version+"\n"))
}

// ClearPending leaves no version pending.
func ClearPending(dataDir string) error {
	err := os.Remove(filepath.Join(binDir(dataDir), pendingFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("clear the pending seedpipe version: %w", err)
	}
	return nil
}

// writeAtomic replaces path with data, readable by the user only, so a
// reader never sees half of it, nor an empty file after a power cut: the
// data is on disk before the new name, and the new name (except on Windows)
// before it returns.
func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("make %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*")
	if err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	// Written already: an error now would tell otherwise.
	if err := syncDir(dir); err != nil {
		slog.Warn("cannot put the folder on disk", "path", dir, "error", err)
	}
	return nil
}

// syncDir puts the names in dir on disk. Windows cannot open a folder to
// sync it, so there it does nothing.
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir) // #nosec G304 -- Moviestracker's own data folder
	if err != nil {
		return err
	}
	err = d.Sync()
	if closeErr := d.Close(); err == nil {
		err = closeErr
	}
	return err
}

// binDir is where Moviestracker keeps the seedpipe programs it downloads.
func binDir(dataDir string) string {
	return filepath.Join(dataDir, "seedpipe", "bin")
}

// programName is name as a program is named here: "name.exe" on Windows.
func programName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}
