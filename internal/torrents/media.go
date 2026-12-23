package torrents

import (
	"context"
	"time"
)

// MediaInspector is an engine that can say what a media file is. It must
// never fetch anything for the answer: the live pollers call it.
type MediaInspector interface {
	// MediaInfo is what file (1-based) of the torrent is, as far as the
	// engine has read it; ErrNotFound when it does not hold it.
	MediaInfo(ctx context.Context, hash string, file int) (MediaInfo, error)
}

// MediaInfo is what a file's header says it is.
type MediaInfo struct {
	// Ready is false until the engine has read the file's header: ask again.
	Ready bool
	// Container is its format ("matroska", "mp4"…), empty when unknown.
	Container string
	// Duration is 0 when unknown.
	Duration time.Duration
	Size     int64
	// Tracks are empty when the engine reads none in this container.
	Tracks []MediaTrack
}

// Bitrate is the file's average in bits per second, 0 when unknown.
func (m MediaInfo) Bitrate() float64 {
	if m.Size <= 0 || m.Duration <= 0 {
		return 0
	}
	return float64(m.Size) * 8 / m.Duration.Seconds()
}

// Health is whether a file downloads fast enough to play without pauses.
type Health int

const (
	// HealthUnknown is a stream that just started, or one the engine cannot
	// judge.
	HealthUnknown Health = iota
	HealthOK
	// HealthMarginal barely keeps up.
	HealthMarginal
	// HealthTooSlow does not keep up: it will pause.
	HealthTooSlow
)

// Stream is a player reading a file of a torrent.
type Stream struct {
	File   int // Moviestracker's, 1-based
	Health Health
	// Buffered is how much video the engine holds ahead of the player;
	// BufferKnown is false until it knows the file's bitrate.
	Buffered    time.Duration
	BufferKnown bool
	// NeededRate is the bytes per second the file plays at, 0 when unknown.
	NeededRate float64
	// Sent is how many bytes the player was given.
	Sent int64
}

// StreamOf is how file plays. Of several readers of one file (a player opens
// more than one, a conversion reads it too) it is the one sent the most.
func (t Torrent) StreamOf(file int) (Stream, bool) {
	var best Stream
	found := false
	for _, s := range t.Streams {
		if s.File == file && (!found || s.Sent > best.Sent) {
			best, found = s, true
		}
	}
	return best, found
}
