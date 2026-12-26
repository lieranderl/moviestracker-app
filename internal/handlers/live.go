package handlers

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/lieranderl/moviestracker-app/internal/live"
	"github.com/lieranderl/moviestracker-app/internal/sources"
	"github.com/lieranderl/moviestracker-app/internal/stats"
	"github.com/lieranderl/moviestracker-app/internal/torrents"
	"github.com/lieranderl/moviestracker-app/internal/views"

	"github.com/a-h/templ"
	"github.com/starfederation/datastar-go/datastar"
)

// Live topics. A player topic is
// "player:<hash>:<file>".
const (
	topicEngine   = "engine"
	topicTorrents = "torrents"
	topicPlays    = "plays"    // what plays through the proxy
	topicSystem   = "system"   // this machine and the engine's storage
	topicSeedpipe = "seedpipe" // what seedpipe measures of itself
	topicSources  = "sources"  // how TMDB, JacRed and IMDb last answered
	playerPrefix  = "player:"
)

// sparkSamples is how many list polls a sparkline shows (2 minutes at 2s).
const sparkSamples = 60

// torrentsState is the torrent list with its recent total speeds.
type torrentsState struct {
	List     []torrents.Torrent
	Down, Up []float64 // total download/upload speed per poll, oldest first
}

// playerState is what the player shows of the playing file: its torrent's
// live figures and what the file is.
type playerState struct {
	Stats *torrents.Torrent
	Media torrents.MediaInfo
}

// playerTopic names the live topic of a torrent's file being played.
func playerTopic(hash string, file int) string {
	return playerPrefix + hash + ":" + strconv.Itoa(file)
}

// playerState reads what the player shows of file. Its media info is best
// effort: the engine may still be reading the header.
func (s *Server) playerState(ctx context.Context, hash string, file int) (playerState, error) {
	engine := s.torrentEngine()
	stats, err := engine.Torrent(ctx, hash)
	if err != nil {
		return playerState{}, err
	}
	state := playerState{Stats: &stats}
	if inspector, ok := engine.(torrents.MediaInspector); ok {
		state.Media, _ = inspector.MediaInfo(ctx, hash, file)
	}
	return state, nil
}

// liveTopic resolves live topics to their pollers. The engine topic holds
// torrents.Info.
func (s *Server) liveTopic(every LivePolling) live.Source {
	return func(topic string) (live.Poller, bool) {
		switch topic {
		case topicEngine:
			return live.Poller{Interval: every.Engine, Fetch: func(ctx context.Context) (any, error) {
				return s.torrentEngine().Info(ctx)
			}}, true
		case topicTorrents:
			down, up := stats.NewHistory(sparkSamples), stats.NewHistory(sparkSamples)
			return live.Poller{Interval: every.Torrents, Fetch: func(ctx context.Context) (any, error) {
				list, err := s.torrentEngine().List(ctx)
				if err != nil {
					return nil, err
				}
				totals := stats.TotalsOf(list)
				down.Add(totals.Download)
				up.Add(totals.Upload)
				return torrentsState{List: list, Down: down.Values(), Up: up.Values()}, nil
			}}, true
		case topicPlays:
			return live.Poller{Interval: every.Player, Fetch: func(context.Context) (any, error) {
				return s.plays.Active(), nil
			}}, true
		case topicSystem:
			return live.Poller{Interval: every.Engine, Fetch: s.systemFetch()}, true
		case topicSeedpipe:
			return live.Poller{Interval: every.Engine, Fetch: s.seedpipeFetch()}, true
		case topicGStreamer:
			return live.Poller{Interval: every.Player, Fetch: func(context.Context) (any, error) {
				return s.gstStatus(), nil
			}}, true
		case topicSeedpipeUpdate:
			return live.Poller{Interval: every.Player, Fetch: func(context.Context) (any, error) {
				return s.seedpipeUpdateStatus(), nil
			}}, true
		case topicSources:
			return live.Poller{Interval: every.Torrents, Fetch: func(context.Context) (any, error) {
				if s.connector.Health == nil {
					return map[string]sources.ServiceHealth{}, nil
				}
				return s.connector.Health.Snapshot(), nil
			}}, true
		}
		rest, ok := strings.CutPrefix(topic, playerPrefix)
		if !ok {
			return live.Poller{}, false
		}
		hash, number, _ := strings.Cut(rest, ":")
		file, err := strconv.Atoi(number)
		if !isHexHash(hash) || err != nil || file < 1 {
			return live.Poller{}, false
		}
		return live.Poller{Interval: every.Player, Fetch: func(ctx context.Context) (any, error) {
			return s.playerState(ctx, hash, file)
		}}, true
	}
}

// liveValue returns a topic's value as T, or T's zero value when there is
// none yet or the last poll failed.
func liveValue[T any](sub *live.Subscription, topic string) T {
	v, _ := sub.Snapshot(topic).Value.(T)
	return v
}

// streamPlayerStats keeps the player's stats row and media info current
// until the player closes.
func (s *Server) streamPlayerStats(w http.ResponseWriter, r *http.Request, hash string, file int) {
	if !isHexHash(hash) || file < 1 {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	if !s.acquireSSE() {
		w.Header().Set("Retry-After", "2")
		http.Error(w, "Too Many Requests", http.StatusTooManyRequests)
		return
	}
	defer s.releaseSSE()
	sse := datastar.NewSSE(w, r)
	ctx, cancel := s.streamContext(r)
	defer cancel()
	topic := playerTopic(hash, file)
	sub := s.live.Subscribe(topic)
	defer sub.Close()

	var lastStats, lastMedia string
	for {
		select {
		case <-ctx.Done():
			return
		case <-sub.C:
		}
		state := liveValue[playerState](sub, topic)
		if err := patchIfChanged(ctx, sse, views.TorrPlayerStats(state.Stats, file, state.Media), &lastStats); err != nil {
			logSSEError(r, "patch player stats", err)
			return
		}
		if err := patchIfChanged(ctx, sse, views.TorrMediaInfo(state.Media), &lastMedia); err != nil {
			logSSEError(r, "patch media info", err)
			return
		}
	}
}

// patchIfChanged renders c and patches it only when the HTML differs from
// *last, so an unchanged view is not morphed again.
func patchIfChanged(ctx context.Context, sse *datastar.ServerSentEventGenerator, c templ.Component, last *string) error {
	var buf strings.Builder
	if err := c.Render(ctx, &buf); err != nil {
		return err
	}
	if html := buf.String(); html != *last {
		*last = html
		patchesSent.Add(1)
		return sse.PatchElements(html)
	}
	patchesSkipped.Add(1)
	return nil
}

// patchesSent and patchesSkipped count live patches since start: sent, or
// not sent because nothing changed. The dashboard shows them.
var patchesSent, patchesSkipped atomic.Int64
