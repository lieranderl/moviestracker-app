package torrserver

import (
	"time"

	"github.com/lieranderl/moviestracker-app/internal/torrents"
)

// EchoOf is TorrServer's own report in info (zero for another engine's or
// none), for TorrServer-only pages and features.
func EchoOf(info torrents.Info) EchoInfo {
	echo, _ := info.Detail.(EchoInfo)
	return echo
}

// ToTorrents maps TorrServer's torrents to Moviestracker's.
func ToTorrents(list []Torrent) []torrents.Torrent {
	if list == nil {
		return nil
	}
	out := make([]torrents.Torrent, len(list))
	for i, t := range list {
		out[i] = ToTorrent(t)
	}
	return out
}

// ToTorrent maps a TorrServer torrent (as its API or the browser sends it)
// to Moviestracker's.
func ToTorrent(t Torrent) torrents.Torrent {
	kind, id := t.TMDB()
	out := torrents.Torrent{
		Hash: t.Hash, Title: t.Title, Name: t.Name, Poster: t.Poster, Category: t.Category,
		TMDB: torrents.TitleRef{Kind: kind, ID: id}, Size: t.TorrentSize, State: stateOf(t.Stat),
		Loaded: t.LoadedSize, Buffered: t.Preloaded, DownloadRate: t.Download, UploadRate: t.Upload,
		Seeders: t.Connected, ActivePeers: t.ActivePeers, TotalPeers: t.TotalPeers,
		Downloaded: t.Downloaded, Uploaded: t.Uploaded, Files: ToFiles(t.FileStats),
	}
	if t.Timestamp > 0 {
		out.Added = time.Unix(t.Timestamp, 0)
	}
	return out
}

// ToFiles maps TorrServer's files (numbered from 1, as Moviestracker's are).
func ToFiles(files []FileStat) []torrents.File {
	if files == nil {
		return nil
	}
	out := make([]torrents.File, len(files))
	for i, f := range files {
		out[i] = torrents.File{Number: f.ID, Path: f.Path, Size: f.Length}
	}
	return out
}

// stateOf maps TorrServer's stat codes.
func stateOf(stat int) torrents.State {
	switch stat {
	case 0:
		return torrents.StateAdded
	case 1:
		return torrents.StateResolving
	case 2:
		return torrents.StatePreloading
	case 3:
		return torrents.StateActive
	case 4:
		return torrents.StateClosed
	case statInDB:
		return torrents.StateIdle
	}
	return torrents.StateUnknown
}
