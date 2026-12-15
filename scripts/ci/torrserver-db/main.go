// Command torrserver-db writes a database like the one the TorrServer that
// older Moviestracker releases ran kept in <data>/engine/config.db, holding
// one torrent, and prints that torrent's info hash. scripts/ci/docker-e2e.sh
// puts it in a data folder to check the first start after an upgrade brings
// the torrent into seedpipe (internal/tsimport).
//
//	go run ./scripts/ci/torrserver-db <path>
package main

import (
	"crypto/sha1" // #nosec G505 -- BitTorrent v1 names torrents by SHA-1
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"

	"go.etcd.io/bbolt"
)

// kept is a torrent as TorrServer MatriX keeps it: JSON in the bucket
// "Torrents", by info hash.
type kept struct {
	InfoBytes   []byte
	InfoHash    string
	DisplayName string
	Trackers    [][]string
	Title       string `json:"title"`
	Category    string `json:"category"`
	Timestamp   int64  `json:"timestamp"`
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: torrserver-db <path>")
		os.Exit(2)
	}
	hash, err := write(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, "torrserver-db:", err)
		os.Exit(1)
	}
	fmt.Println(hash)
}

// write makes the database at path with one small single-file torrent,
// without trackers so nothing reaches out, and returns its info hash.
func write(path string) (string, error) {
	const name = "Moviestracker upgrade check.mkv"
	info := fmt.Appendf(nil, "d6:lengthi5e4:name%d:%s12:piece lengthi65536e6:pieces20:aaaaaaaaaaaaaaaaaaaae", len(name), name)
	sum := sha1.Sum(info) // #nosec G401 -- BitTorrent v1 names torrents by SHA-1
	t := kept{
		InfoBytes: info, InfoHash: hex.EncodeToString(sum[:]), DisplayName: name,
		Title: name, Category: "movie", Timestamp: 1767225600,
	}
	raw, err := json.Marshal(t)
	if err != nil {
		return "", err
	}
	db, err := bbolt.Open(path, 0o600, nil)
	if err != nil {
		return "", err
	}
	err = db.Update(func(tx *bbolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists([]byte("Torrents"))
		if err != nil {
			return err
		}
		return b.Put([]byte(t.InfoHash), raw)
	})
	if cerr := db.Close(); err == nil {
		err = cerr
	}
	return t.InfoHash, err
}
