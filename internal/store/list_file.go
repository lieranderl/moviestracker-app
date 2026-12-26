package store

import (
	"context"
	"fmt"
	"sync"
)

// ListFile is a CustomListStore in one owner-only JSON file, replaced
// atomically on every change.
type ListFile struct {
	opts  options
	path  string
	mu    sync.Mutex
	users map[string]shelf
}

// OpenListFile reads the lists kept at path; a missing file is none.
func OpenListFile(path string, opts ...Option) (*ListFile, error) {
	f := &ListFile{opts: newOptions(opts), path: path, users: map[string]shelf{}}
	if err := readJSONFile(path, &f.users); err != nil {
		return nil, fmt.Errorf("read lists %s: %w", path, err)
	}
	return f, nil
}

// change applies change to uid's lists and saves them when it says it
// changed them. f.mu must be held.
func (f *ListFile) change(uid string, change func(shelf) (bool, error)) error {
	lists := editable(f.users[uid]) // changes replace a list's titles, never edit them
	changed, err := change(lists)
	if err != nil || !changed {
		return err
	}
	if err := saveUser(f.path, &f.users, uid, lists); err != nil {
		return fmt.Errorf("save lists: %w", err)
	}
	return nil
}

// CreateCustomList implements CustomListStore.
func (f *ListFile) CreateCustomList(_ context.Context, uid, name string, titles ...ListTitle) (CustomList, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var l CustomList
	err := f.change(uid, func(s shelf) (bool, error) {
		var err error
		l, err = s.create(name, titles, f.opts.now().UTC())
		return err == nil, err
	})
	if err != nil {
		return CustomList{}, err
	}
	return l, nil
}

// CustomLists implements CustomListStore.
func (f *ListFile) CustomLists(_ context.Context, uid string) ([]CustomList, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.users[uid].all(), nil
}

// RemoveCustomList implements CustomListStore.
func (f *ListFile) RemoveCustomList(_ context.Context, uid, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.change(uid, func(s shelf) (bool, error) { return true, s.delete(id) })
}

// CustomList implements CustomListStore.
func (f *ListFile) CustomList(_ context.Context, uid, id string) (CustomList, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	l, ok := f.users[uid].get(id)
	return l, ok, nil
}

// AddToList implements CustomListStore.
func (f *ListFile) AddToList(_ context.Context, uid, id string, t ListTitle) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.change(uid, func(s shelf) (bool, error) { return s.add(id, t, f.opts.now().UTC()) })
}

// RemoveFromList implements CustomListStore.
func (f *ListFile) RemoveFromList(_ context.Context, uid, id, kind string, tmdbID int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.change(uid, func(s shelf) (bool, error) { return s.remove(id, kind, tmdbID, f.opts.now().UTC()) })
}

// DeleteAccountLists removes the lists of a local account, so nobody who
// gets its username later finds them.
func (f *ListFile) DeleteAccountLists(_ context.Context, uid string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := forgetUser(f.path, &f.users, uid); err != nil {
		return fmt.Errorf("delete lists: %w", err)
	}
	return nil
}
