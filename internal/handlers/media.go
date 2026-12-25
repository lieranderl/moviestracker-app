package handlers

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/auth"
	"github.com/lieranderl/moviestracker-app/internal/i18n"
	"github.com/lieranderl/moviestracker-app/internal/jacred"
	"github.com/lieranderl/moviestracker-app/internal/tmdb"
	"github.com/lieranderl/moviestracker-app/internal/torrents"
	"github.com/lieranderl/moviestracker-app/internal/views"

	"github.com/a-h/templ"
	"github.com/starfederation/datastar-go/datastar"
)

const (
	torrentSearchTimeout = 20 * time.Second
	torrStatsTimeout     = 3 * time.Second
	torrGoneAfter        = 10 * time.Second // a list may be from before an add
)

var errDetailsUnavailable = errors.New("tmdb details provider not configured")

// pageUser returns the signed-in user or redirects to the sign-in flow.
func (c *Catalog) pageUser(w http.ResponseWriter, r *http.Request) *auth.User {
	user := c.userFromRequest(r)
	if user == nil {
		ToSignIn(w, r, c.signIn)
	}
	return user
}

// apiUser returns the signed-in user or answers 401.
func (c *Catalog) apiUser(w http.ResponseWriter, r *http.Request) *auth.User {
	user := c.userFromRequest(r)
	if user == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
	}
	return user
}

// positiveInt parses a TMDB id or season number.
func positiveInt(raw string) (int, bool) {
	n, err := strconv.Atoi(raw)
	return n, err == nil && n > 0
}

func (c *Catalog) detailsContext(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), c.catalogTimeout)
}

// renderMediaError answers a failed TMDB lookup with a 404 or 502 page.
func renderMediaError(w http.ResponseWriter, r *http.Request, user *auth.User, err error) {
	ctx := r.Context()
	status, heading, message := http.StatusBadGateway, i18n.T(ctx, "TMDB is unavailable"), i18n.T(ctx, "Movie and TV metadata could not be loaded from TMDB right now. Please try again in a moment.")
	if errors.Is(err, tmdb.ErrNotFound) {
		status, heading, message = http.StatusNotFound, i18n.T(ctx, "Title not found"), i18n.T(ctx, "TMDB has no entry for this address.")
	} else {
		slog.Warn("tmdb details lookup failed", "path", logPath(r.URL.Path), "error", logError(err))
	}
	templ.Handler(views.MediaError(user, heading, message), templ.WithStatus(status)).ServeHTTP(w, r)
}

// detailTarget resolves the signed-in user and the {id} of a title page. It
// answers the request itself (redirect, 404 or 502) and returns ok=false when
// the page cannot be served.
func (c *Catalog) detailTarget(w http.ResponseWriter, r *http.Request) (*auth.User, int, bool) {
	user := c.pageUser(w, r)
	if user == nil {
		return nil, 0, false
	}
	id, ok := positiveInt(r.PathValue("id"))
	if !ok {
		renderMediaError(w, r, user, tmdb.ErrNotFound)
		return nil, 0, false
	}
	if c.clients().Details == nil {
		renderMediaError(w, r, user, errDetailsUnavailable)
		return nil, 0, false
	}
	return user, id, true
}

func (c *Catalog) handleMoviePage(w http.ResponseWriter, r *http.Request) {
	user, id, ok := c.detailTarget(w, r)
	if !ok {
		return
	}
	ctx, cancel := c.detailsContext(r)
	defer cancel()
	movie, err := c.clients().Details.Movie(ctx, id)
	if err != nil {
		renderMediaError(w, r, user, err)
		return
	}
	templ.Handler(views.MoviePage(user, movie)).ServeHTTP(w, c.releaseFilters.withFilters(r))
}

func (c *Catalog) handlePersonPage(w http.ResponseWriter, r *http.Request) {
	user, id, ok := c.detailTarget(w, r)
	if !ok {
		return
	}
	ctx, cancel := c.detailsContext(r)
	defer cancel()
	person, err := c.clients().Details.Person(ctx, id)
	if err != nil {
		renderMediaError(w, r, user, err)
		return
	}
	templ.Handler(views.PersonPage(user, person)).ServeHTTP(w, r)
}

// titleInfo is what torrent search and the torrent server need to know about a title.
type titleInfo struct {
	id     int
	query  jacred.Query
	label  string
	poster string
	tv     *tmdb.TVDetails // set for series
	// minutes a movie runs, and how many episodes the searched season has:
	// what a release's bitrate is estimated over.
	minutes, seasonEpisodes int
}

// withRuntimes is a copy of results (which JacRed's cache shares), each
// timed by how long it plays: the movie, or the season's episodes it holds.
func (t titleInfo) withRuntimes(results []jacred.Result) []jacred.Result {
	out := slices.Clone(results)
	for i, r := range out {
		minutes := t.minutes
		if t.tv != nil {
			minutes = t.tv.EpisodeRuntime * r.Episodes(t.seasonEpisodes)
		}
		out[i].Runtime = time.Duration(minutes) * time.Minute
	}
	return out
}

// lookupTitle resolves ?type=movie|tv&id=N through TMDB, so clients can only
// search for real titles.
func (c *Catalog) lookupTitle(ctx context.Context, r *http.Request) (titleInfo, string, error) {
	mediaType := r.URL.Query().Get("type")
	id, ok := positiveInt(r.URL.Query().Get("id"))
	if !ok || (mediaType != "movie" && mediaType != "tv") {
		return titleInfo{}, mediaType, tmdb.ErrNotFound
	}
	if c.clients().Details == nil {
		return titleInfo{}, mediaType, errDetailsUnavailable
	}
	if mediaType == "tv" {
		tv, err := c.clients().Details.TV(ctx, id)
		if err != nil {
			return titleInfo{}, mediaType, err
		}
		year, _ := strconv.Atoi(tv.ReleaseYear())
		return titleInfo{
			id:     id,
			query:  jacred.Query{Title: tv.Title, OriginalTitle: tv.OriginalTitle, EnglishTitle: tv.EnglishTitle, IMDbID: tv.ImdbID, Year: year},
			label:  views.PageTitle(tv.MediaItem),
			poster: tv.PosterURL(),
			tv:     tv,
		}, mediaType, nil
	}
	movie, err := c.clients().Details.Movie(ctx, id)
	if err != nil {
		return titleInfo{}, mediaType, err
	}
	year, _ := strconv.Atoi(movie.ReleaseYear())
	return titleInfo{
		id:      id,
		query:   jacred.Query{Title: movie.Title, OriginalTitle: movie.OriginalTitle, EnglishTitle: movie.EnglishTitle, IMDbID: movie.ImdbID, Year: year},
		label:   views.PageTitle(movie.MediaItem),
		poster:  movie.PosterURL(),
		minutes: movie.Runtime,
	}, mediaType, nil
}

// sortParam returns a supported result order, defaulting to seeders.
func sortParam(r *http.Request) string {
	switch sort := r.URL.Query().Get("sort"); sort {
	case "date", "size", "bitrate":
		return sort
	default:
		return "seeders"
	}
}

// qualitiesParam reads ?quality=2160,1080: the qualities JacRed files
// releases under, anything else dropped.
func qualitiesParam(r *http.Request) []int {
	var out []int
	for v := range strings.SplitSeq(r.URL.Query().Get("quality"), ",") {
		switch n, _ := strconv.Atoi(v); n {
		case 2160, 1080, 720, 480:
			if !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
	}
	return out
}

// scopeToSeason narrows a series search to ?season=N, dated by the show's
// first year and the season's own air year.
func scopeToSeason(title *titleInfo, r *http.Request) bool {
	n, err := strconv.Atoi(r.URL.Query().Get("season"))
	if err != nil {
		return false
	}
	for _, season := range title.tv.Seasons {
		if season.Number == n {
			title.query.Season = n
			title.seasonEpisodes = season.EpisodeCount
			if len(season.AirDate) >= 4 {
				title.query.SeasonYear, _ = strconv.Atoi(season.AirDate[:4])
			}
			title.label += " · " + i18n.Tf(r.Context(), "Season %d", n)
			return true
		}
	}
	return false
}

// handleTorrentSearch runs only when the user asks for sources. It streams a
// searching state immediately, then the sorted JacRed results (or an
// explanation) once the upstream answers.
func (c *Catalog) handleTorrentSearch(w http.ResponseWriter, r *http.Request) {
	if c.apiUser(w, r) == nil {
		return
	}
	sourceChoices(r)
	sse := datastar.NewSSE(w, r)
	ctx, cancel := context.WithTimeout(r.Context(), torrentSearchTimeout)
	defer cancel()

	title, mediaType, err := c.lookupTitle(ctx, r)
	if err != nil {
		patchTorrentError(r, sse, i18n.T(r.Context(), "This title could not be loaded from TMDB, so sources cannot be searched."))
		return
	}
	if title.tv != nil && !scopeToSeason(&title, r) {
		patchTorrentError(r, sse, i18n.T(r.Context(), "Choose a season to search for sources."))
		return
	}
	if err := sse.PatchElementTempl(views.TorrentSearching(title.label)); err != nil {
		logSSEError(r, "patch torrent searching", err)
		return
	}
	if c.clients().Torrents == nil {
		patchTorrentError(r, sse, i18n.T(r.Context(), "Torrent search is not configured on this server."))
		return
	}
	title.query.Qualities, title.query.HDR = qualitiesParam(r), r.URL.Query().Get("hdr") == "1"
	filtered := len(title.query.Qualities) > 0 || title.query.HDR
	if len(title.query.Qualities) == 0 {
		// JacRed's best-seeded page of everything can be crowded with other
		// titles of the same name; a page per quality is not.
		title.query.Qualities = []int{2160, 1080, 720, 480}
	}
	results, err := c.clients().Torrents.Search(ctx, title.query)
	if err != nil {
		slog.Warn("jacred search failed", "title", title.label, "error", err)
		patchTorrentError(r, sse, jacredProblem(r.Context(), err))
		return
	}
	sort := sortParam(r)
	search := views.SourcesSearch(mediaType, title.id)
	if err := sse.PatchElementTempl(views.TorrentResults(jacred.Sort(title.withRuntimes(results), sort), sort, search, filtered)); err != nil {
		logSSEError(r, "patch torrent results", err)
	}
}

// jacredProblem says why a JacRed search failed, and what to do about it.
func jacredProblem(ctx context.Context, err error) string {
	if views.IsCloud(ctx) && (errors.Is(err, jacred.ErrKeyNeeded) || errors.Is(err, jacred.ErrBlocked)) {
		return i18n.T(ctx, "JacRed is unavailable right now. Please try again later.")
	}
	var limit *jacred.LimitError
	switch {
	case errors.Is(err, jacred.ErrKeyNeeded):
		return i18n.T(ctx, "JacRed needs a key to search. An administrator adds a free one in Settings → Sources.")
	case errors.Is(err, jacred.ErrBlocked):
		return i18n.T(ctx, "JacRed has blocked the account of this server's key. An administrator can check it at jacred.su.")
	case errors.As(err, &limit):
		if limit.Retry <= 0 {
			return i18n.T(ctx, "Today's JacRed searches are used up. Please try again later.")
		}
		return i18n.Tf(ctx, "Today's JacRed searches are used up. Please try again in %s.", waitText(ctx, limit.Retry))
	default:
		return i18n.T(ctx, "JacRed is not responding right now. Please try again later.")
	}
}

// waitText says a wait the way people do: "20 minutes", "about 3 hours".
func waitText(ctx context.Context, d time.Duration) string {
	hours, minutes := int(d.Round(time.Hour)/time.Hour), max(1, int(d.Round(time.Minute)/time.Minute))
	switch {
	case d >= 90*time.Minute:
		return i18n.N(ctx, hours, "about %d hour", "about %d hours")
	case d >= 50*time.Minute:
		return i18n.T(ctx, "about an hour")
	default:
		return i18n.N(ctx, minutes, "%d minute", "%d minutes")
	}
}

func patchTorrentError(r *http.Request, sse *datastar.ServerSentEventGenerator, message string) {
	if err := sse.PatchElementTempl(views.TorrentSearchError(message)); err != nil {
		logSSEError(r, "patch torrent error", err)
	}
}

type torrentAddSignals struct {
	Magnet string `json:"torrMagnet"`
}

// handleTorrentAdd sends a release to the engine in use, titled and
// postered from TMDB, then starts a live progress card for it.
func (s *Server) handleTorrentAdd(w http.ResponseWriter, r *http.Request) {
	if s.apiUser(w, r) == nil {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	var signals torrentAddSignals
	if err := datastar.ReadSignals(r, &signals); err != nil {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	sse := datastar.NewSSE(w, r)
	hash := magnetInfoHash(signals.Magnet)
	if hash == "" {
		patchToast(r, sse, i18n.T(r.Context(), "That is not a magnet link."), true)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	title, mediaType, err := s.lookupTitle(ctx, r)
	if err != nil {
		slog.Warn("torrent add title lookup failed", "error", err)
	}
	add := torrents.Add{Link: signals.Magnet, Title: title.label, Poster: title.poster, Category: mediaType, TMDB: torrents.TitleRef{Kind: mediaType, ID: title.id}}
	if err := s.torrentEngine().Add(ctx, add); err != nil {
		slog.Warn("engine add failed", "engine", s.engineName(), "error", logError(err))
		patchToast(r, sse, i18n.Tf(r.Context(), "%s did not accept the release. Check that it is running.", s.engineName()), true)
		return
	}
	if title.id > 0 && (mediaType == "movie" || mediaType == "tv") {
		s.rememberTitle(hash, mediaType, title.id)
	}
	if err := sse.PatchElementTempl(views.TorrActivity(hash, cmp.Or(title.label, "New torrent"))); err != nil {
		logSSEError(r, "patch torrent activity", err)
		return
	}
	patchToast(r, sse, i18n.Tf(r.Context(), "Added to %s", s.engineName()), false)
}

func patchToast(r *http.Request, sse *datastar.ServerSentEventGenerator, message string, isError bool) {
	if err := sse.MarshalAndPatchSignals(map[string]any{"toast": message, "toastError": isError}); err != nil {
		logSSEError(r, "patch toast", err)
	}
}

// magnetInfoHash returns the lowercase hex BTIH of a magnet URI, or "".
func magnetInfoHash(magnet string) string {
	if !strings.HasPrefix(magnet, "magnet:?") {
		return ""
	}
	_, rest, ok := strings.Cut(magnet, "xt=urn:btih:")
	if !ok {
		return ""
	}
	hash, _, _ := strings.Cut(rest, "&")
	if !isHexHash(hash) {
		return ""
	}
	return strings.ToLower(hash)
}

func isHexHash(hash string) bool {
	if len(hash) != 40 {
		return false
	}
	for _, c := range hash {
		if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
			return false
		}
	}
	return true
}

// handleTorrentServerStatus reports whether the active torrent server answers.
func (s *Server) handleTorrentServerStatus(w http.ResponseWriter, r *http.Request) {
	if s.apiUser(w, r) == nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	endpoint := s.engineURL()
	info, err := s.torrentEngine().Info(ctx)
	online := err == nil && info.Online()
	sse := datastar.NewSSE(w, r)
	if err := sse.PatchElementTempl(views.TorrentServerStatus(online, info.Version, cmp.Or(endpoint, "not configured"))); err != nil {
		logSSEError(r, "patch torrent server status", err)
	}
}

// handleTorrentServerState sets the navbar's $_tsNav: whether the active
// torrent server answers.
func (s *Server) handleTorrentServerState(w http.ResponseWriter, r *http.Request) {
	if s.apiUser(w, r) == nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	state := "offline"
	if info, err := s.torrentEngine().Info(ctx); err == nil && info.Online() {
		state = "online"
	}
	if err := datastar.NewSSE(w, r).MarshalAndPatchSignals(map[string]string{"_tsNav": state}); err != nil {
		logSSEError(r, "patch torrent server state", err)
	}
}

// handleRecentTorrents fills home's row of the torrents last added to the
// active torrent server; a torrent server that does not answer leaves it empty.
func (s *Server) handleRecentTorrents(w http.ResponseWriter, r *http.Request) {
	if s.apiUser(w, r) == nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	list, err := s.torrentEngine().List(ctx)
	if err != nil {
		slog.Debug("listing recent torrents failed", "error", logError(err))
		list = nil
	}
	if err := datastar.NewSSE(w, r).PatchElementTempl(views.RecentTorrents(list, s.titlePages())); err != nil {
		logSSEError(r, "patch recent torrents", err)
	}
}

// handleTorrentStats shows one torrent's download stats. With stream=true it
// follows the shared torrent list until the page closes, making no torrent server
// requests of its own.
func (s *Server) handleTorrentStats(w http.ResponseWriter, r *http.Request) {
	if s.apiUser(w, r) == nil {
		return
	}
	hash := strings.ToLower(r.URL.Query().Get("hash"))
	if !isHexHash(hash) {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	if r.URL.Query().Get("stream") != "true" {
		ctx, cancel := context.WithTimeout(r.Context(), torrStatsTimeout)
		defer cancel()
		var stats *torrents.Torrent
		if t, err := s.torrentEngine().Torrent(ctx, hash); err == nil {
			stats = &t
		}
		if err := datastar.NewSSE(w, r).PatchElementTempl(views.TorrActivityStats(stats)); err != nil {
			logSSEError(r, "patch torrent stats", err)
		}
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
	sub := s.live.Subscribe(topicTorrents)
	defer sub.Close()
	// An idle list wakes nobody.
	tick := time.NewTicker(torrGoneAfter / 2)
	defer tick.Stop()
	var last string
	var kept *torrents.Torrent // as last listed
	var missing time.Time      // since when the list lacks it
	for {
		select {
		case <-ctx.Done():
			return
		case <-sub.C:
		case <-tick.C:
		}
		state, listed := sub.Snapshot(topicTorrents).Value.(torrentsState)
		var found *torrents.Torrent
		for _, t := range state.List {
			if strings.EqualFold(t.Hash, hash) {
				found = &t
				break
			}
		}
		card := views.TorrActivityStats(found)
		switch {
		case found != nil:
			kept, missing = found, time.Time{}
		case kept != nil && kept.State == torrents.StateFailed:
			// The engine forgets a failed torrent after a while.
			card = views.TorrActivityStats(kept)
		case !listed:
			missing = time.Time{}
		case missing.IsZero():
			missing = time.Now()
		case time.Since(missing) >= torrGoneAfter:
			card = views.TorrActivityGone()
		}
		if err := patchIfChanged(ctx, sse, card, &last); err != nil {
			logSSEError(r, "patch torrent stats stream", err)
			return
		}
	}
}

// sourceChoices puts a source search's choices, sent as Datastar signals
// (sort, qual, hdr, sourceSeason), into its query, where the search reads
// them; a search without signals keeps its query as it is.
func sourceChoices(r *http.Request) {
	q := r.URL.Query()
	raw := q.Get("datastar")
	if raw == "" {
		return
	}
	// Only the choices sent are taken: a page from before sends none, and
	// keeps those in its query.
	var s map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &s) != nil {
		return
	}
	if v, ok := s["sort"]; ok {
		var sort string
		if json.Unmarshal(v, &sort) == nil {
			q.Set("sort", sort)
		}
	}
	if v, ok := s["qual"]; ok {
		var qual []string
		if json.Unmarshal(v, &qual) == nil {
			q.Set("quality", strings.Join(slices.DeleteFunc(qual, func(v string) bool { return v == "" }), ","))
		}
	}
	if v, ok := s["hdr"]; ok {
		var hdr bool
		if json.Unmarshal(v, &hdr) == nil {
			q.Del("hdr")
			if hdr {
				q.Set("hdr", "1")
			}
		}
	}
	if v, ok := s["sourceSeason"]; ok {
		var season any
		if json.Unmarshal(v, &season) == nil && season != nil {
			q.Set("season", fmt.Sprint(season))
		}
	}
	r.URL.RawQuery = q.Encode()
}
