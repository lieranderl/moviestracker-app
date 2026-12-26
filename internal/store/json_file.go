package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
)

// readJSONFile reads path into v; a missing file leaves v as it is. So does
// a damaged one, which is not JSON (a power cut can cut a file short): it is
// put aside, so the app starts and nothing in it is lost.
func readJSONFile(path string, v any) error {
	data, err := os.ReadFile(filepath.Clean(path)) // the data directory's file, not user input
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	err = json.Unmarshal(data, v)
	var damage *json.SyntaxError
	if !errors.As(err, &damage) {
		return err
	}
	aside, moveErr := putAside(path)
	if moveErr != nil {
		return errors.Join(err, moveErr)
	}
	slog.Warn("a library file is damaged; it was put aside, and what it kept starts empty", "file", path, "kept_as", aside, "error", err)
	return nil
}

// putAside renames path to path.damaged, or path.damaged-2 and so on when
// there are damaged files already, and returns the new name.
func putAside(path string) (string, error) {
	for n := 1; ; n++ {
		aside := path + ".damaged"
		if n > 1 {
			aside = fmt.Sprintf("%s-%d", aside, n)
		}
		switch _, err := os.Lstat(aside); {
		case errors.Is(err, fs.ErrNotExist):
			return aside, os.Rename(path, aside)
		case err != nil:
			return "", err
		}
	}
}

// writeJSONFile replaces path with v atomically, readable by its owner only.
func writeJSONFile(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	// On disk before it takes path's name: a power cut must not leave an
	// empty file there.
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// saveUser makes part what users, kept in the file at path, holds for uid, in
// both. When the write fails users stays as it was, so the library shows only
// what its file has and trying again saves it anew. A changed map is passed as
// an editable copy, never as the one users holds. The caller holds the lock of
// users.
func saveUser[T any](path string, users *map[string]T, uid string, part T) error {
	next := editable(*users)
	next[uid] = part
	if err := writeJSONFile(path, next); err != nil {
		return err
	}
	*users = next
	return nil
}

// editable is a copy of m to put entries in and take them out, never nil.
func editable[M ~map[K]V, K comparable, V any](m M) M {
	next := make(M, len(m)+1)
	maps.Copy(next, m)
	return next
}

// forgetUser takes what users, kept in the file at path, holds for uid out of
// both. When the write fails users stays as it was, so trying again forgets
// it anew. The caller holds the lock of users.
func forgetUser[T any](path string, users *map[string]T, uid string) error {
	if _, kept := (*users)[uid]; !kept {
		return nil
	}
	left := maps.Clone(*users)
	delete(left, uid)
	if err := writeJSONFile(path, left); err != nil {
		return err
	}
	*users = left
	return nil
}
