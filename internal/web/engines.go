package web

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
	"github.com/lieranderl/moviestracker-app/internal/store"
	"github.com/lieranderl/moviestracker-app/internal/torrents"
	"github.com/lieranderl/moviestracker-app/internal/torrserver"
)

// The browser relays what it read from the user's torrent server as that
// server sent it; engine names which one ("" is TorrServer). Each engine's
// own mapping turns it into Moviestracker's torrents, so the shared views
// never see either engine's JSON.

var (
	errUnknownEngine = errors.New("unknown torrent engine")
	errTooLarge      = errors.New("too many torrents or files")
)

// relayedTorrents maps a relayed torrent list, within maxTorrents torrents
// of maxFilesPerTorrent files each.
func relayedTorrents(engine string, raw json.RawMessage) ([]torrents.Torrent, error) {
	switch engine {
	case "", "torrserver":
		var list []torrserver.Torrent
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, err
		}
		if len(list) > maxTorrents || slices.ContainsFunc(list, func(t torrserver.Torrent) bool { return len(t.FileStats) > maxFilesPerTorrent }) {
			return nil, errTooLarge
		}
		return torrserver.ToTorrents(list), nil
	case store.EngineSeedpipe:
		var list []seedpipe.Listed
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, err
		}
		if len(list) > maxTorrents || slices.ContainsFunc(list, func(t seedpipe.Listed) bool { return len(t.Files) > maxFilesPerTorrent }) {
			return nil, errTooLarge
		}
		return seedpipe.FromBrowser(list), nil
	}
	return nil, errUnknownEngine
}

// relayedTorrent maps one relayed torrent, as relayedTorrents does.
func relayedTorrent(engine string, raw json.RawMessage) (torrents.Torrent, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return torrents.Torrent{}, errors.New("no torrent")
	}
	list, err := relayedTorrents(engine, append(append([]byte{'['}, raw...), ']'))
	if err != nil {
		return torrents.Torrent{}, err
	}
	return list[0], nil
}
