package web

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
	"github.com/lieranderl/moviestracker-app/internal/store"
	"github.com/lieranderl/moviestracker-app/internal/torrents"
)

// The browser relays what it read from the user's torrent server as that
// server sent it, and names the engine; internal/seedpipe turns it into
// Moviestracker's torrents, so the shared views never see its JSON. A page
// open since Moviestracker still streamed from TorrServers relays theirs:
// that is refused.

var (
	errUnknownEngine = errors.New("unknown torrent engine")
	errTooLarge      = errors.New("too many torrents or files")
)

// relayedTorrents maps a relayed torrent list, within maxTorrents torrents
// of maxFilesPerTorrent files each.
func relayedTorrents(engine string, raw json.RawMessage) ([]torrents.Torrent, error) {
	if engine != store.EngineSeedpipe {
		return nil, errUnknownEngine
	}
	var list []seedpipe.Listed
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	if len(list) > maxTorrents || slices.ContainsFunc(list, func(t seedpipe.Listed) bool { return len(t.Files) > maxFilesPerTorrent }) {
		return nil, errTooLarge
	}
	return seedpipe.FromBrowser(list), nil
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

// relayedMedia maps a file's relayed tracks and media info, within
// maxMediaTracks each.
func relayedMedia(tracks, info json.RawMessage) ([]torrents.MediaTrack, torrents.MediaInfo, error) {
	list, err := seedpipe.TracksFromBrowser(tracks)
	if err != nil {
		return nil, torrents.MediaInfo{}, err
	}
	media, err := seedpipe.MediaInfoFromBrowser(info)
	if err != nil {
		return nil, torrents.MediaInfo{}, err
	}
	if len(list.Tracks) > maxMediaTracks || len(media.Tracks) > maxMediaTracks {
		return nil, torrents.MediaInfo{}, errTooLarge
	}
	return list.Tracks, media, nil
}
