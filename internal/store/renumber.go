package store

import (
	"context"
	"fmt"
	"maps"
	"strings"
)

// Locate says where an engine keeps the file that was saved as number and
// file, by it or by another engine: its number and path there; false when it
// has no such file.
type Locate func(number int, file string) (index int, path string, ok bool)

// renumbered is kept, one account's records by progressID, with those of the
// torrent hash moved to where locate finds their files. saved is what a record
// says of its file. Where two records meet on one file, better keeps a rather
// than b. It is false when nothing moved.
func renumbered[T any](kept map[string]T, hash string, locate Locate, saved func(T) (int, string), move func(T, int, string) T, better func(a, b T) bool) (map[string]T, bool) {
	out, moved := maps.Clone(kept), map[string]T{}
	changed := false
	for id, r := range kept {
		if !strings.HasPrefix(id, strings.ToLower(hash)+"-") {
			continue
		}
		index, path, ok := locate(saved(r))
		if !ok {
			continue
		}
		_, was := saved(r)
		to, err := progressID(hash, index)
		if err != nil {
			continue
		}
		delete(out, id)
		changed = changed || to != id || path != was
		if other, taken := moved[to]; !taken || better(r, other) {
			moved[to] = r
		}
	}
	for id, r := range moved {
		index, path, _ := locate(saved(r))
		out[id] = move(r, index, path)
	}
	return out, changed
}

func progressFile(p Progress) (int, string) { return p.Index, p.File }

func moveProgress(p Progress, index int, path string) Progress {
	p.Index, p.File = index, path
	return p
}

func laterProgress(a, b Progress) bool { return a.UpdatedAt.After(b.UpdatedAt) }

// RenumberProgress implements ProgressStore.
func (f *ProgressFile) RenumberProgress(_ context.Context, uid, hash string, locate Locate) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	files, changed := renumbered(f.users[uid], hash, locate, progressFile, moveProgress, laterProgress)
	if !changed {
		return nil
	}
	users := maps.Clone(f.users)
	users[uid] = files
	if err := writeJSONFile(f.path, users); err != nil {
		return fmt.Errorf("renumber progress: %w", err)
	}
	f.users = users
	return nil
}

// Renumber moves what every account watched of the torrent hash to the file
// numbers of another engine, keeping when it was watched. Files locate does
// not know stay as they are.
func (f *ProgressFile) Renumber(hash string, locate Locate) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	users, changed := renumberedUsers(f.users, hash, locate, progressFile, moveProgress, laterProgress)
	if !changed {
		return nil
	}
	if err := writeJSONFile(f.path, users); err != nil {
		return fmt.Errorf("renumber progress: %w", err)
	}
	f.users = users
	return nil
}

func mappedFile(m EpisodeMapping) (int, string) { return m.Index, m.File }

func moveMapping(m EpisodeMapping, index int, path string) EpisodeMapping {
	m.Index, m.File = index, path
	return m
}

// laterMapping prefers the confirmation not moved yet: numbers are moved each
// time the new engine is used, so it was made since, in the other engine.
func laterMapping(locate Locate) func(a, b EpisodeMapping) bool {
	return func(a, _ EpisodeMapping) bool {
		index, path, _ := locate(a.Index, a.File)
		return a.Index != index || a.File != path
	}
}

// RenumberEpisodeMappings implements EpisodeMappingStore.
func (f *EpisodeMappingFile) RenumberEpisodeMappings(_ context.Context, uid, hash string, locate Locate) error {
	if err := checkMappingOwner(uid); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	kept, changed := renumbered(f.users[uid], hash, locate, mappedFile, moveMapping, laterMapping(locate))
	if !changed {
		return nil
	}
	return f.save(uid, kept)
}

// Renumber moves every account's confirmed episodes of the torrent hash to
// the file numbers of another engine. Files locate does not know stay as
// they are.
func (f *EpisodeMappingFile) Renumber(hash string, locate Locate) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	users, changed := renumberedUsers(f.users, hash, locate, mappedFile, moveMapping, laterMapping(locate))
	if !changed {
		return nil
	}
	if err := writeJSONFile(f.path, users); err != nil {
		return fmt.Errorf("renumber episode mappings: %w", err)
	}
	f.users = users
	return nil
}

func renumberedUsers[T any](users map[string]map[string]T, hash string, locate Locate, saved func(T) (int, string), move func(T, int, string) T, better func(a, b T) bool) (map[string]map[string]T, bool) {
	out, changed := maps.Clone(users), false
	for uid, kept := range users {
		if next, moved := renumbered(kept, hash, locate, saved, move, better); moved {
			out[uid], changed = next, true
		}
	}
	return out, changed
}
