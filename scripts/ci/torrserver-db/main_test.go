package main

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/store"
	"github.com/lieranderl/moviestracker-app/internal/torrents"
	"github.com/lieranderl/moviestracker-app/internal/tsimport"
)

// library takes torrents as seedpipe does: a .torrent file, then its files.
type library struct {
	mu       sync.Mutex
	uploaded map[string][]byte
}

func (l *library) UploadFor(_ context.Context, filename string, data []byte, _ torrents.Add) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.uploaded[strings.TrimSuffix(filename, ".torrent")] = data
	return nil
}

func (l *library) Add(context.Context, torrents.Add) error { return torrents.ErrRefused }

func (l *library) Torrent(_ context.Context, hash string) (torrents.Torrent, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.uploaded[hash]; !ok {
		return torrents.Torrent{}, torrents.ErrNotFound
	}
	return torrents.Torrent{Hash: hash, Files: []torrents.File{{Number: 1, Path: "Moviestracker upgrade check.mkv", Size: 5}}}, nil
}

func (l *library) has(hash string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.uploaded[hash]) > 0
}

func TestTheUpgradeChecksDatabaseComesOverAsATorrentFile(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "config.db")
	hash, err := write(db)
	if err != nil {
		t.Fatal(err)
	}
	if len(hash) != 40 {
		t.Fatalf("info hash %q is not 40 hex digits", hash)
	}
	lib := &library{uploaded: map[string][]byte{}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	importer := tsimport.New(db, filepath.Join(dir, "torrserver-import.json"))
	go importer.Run(ctx, func(string, store.Locate) error { return nil })
	importer.Ready(lib)

	for deadline := time.Now().Add(10 * time.Second); !lib.has(hash); {
		if time.Now().After(deadline) {
			t.Fatalf("torrent %s did not come over", hash)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
