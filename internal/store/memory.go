package store

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"
)

// Memory is a Store in this process's memory: gone when it stops.
type Memory struct {
	opts   options
	mu     sync.Mutex
	users  map[string]*memoryUser
	shared map[string]sharedList // by share ID
	// deleted is when each deleted account was deleted.
	deleted map[string]time.Time
	stamps  int // library changes, of every user
}

// sharedList is whose list a link opens.
type sharedList struct{ uid, id string }

type memoryUser struct {
	muted          map[int]MutedTitle
	feeds          map[string]AlertFeed
	prefs          Preferences
	stamp          int // the library change last made
	favorites      map[string]Favorite
	torrentServers []TorrentServer // in the order added
	progress       map[string]Progress
	titles         map[string]TitleState
	updates        map[string]Update
	filters        ReleaseFilters
	lists          shelf
	reviews        map[string]Review
	episodes       map[int]seriesEpisodes // by series ID
	checkpoints    AlertCheckpoints
	feedback       map[string]feedbackEntry
	follows        map[int]FollowedSeries // by series ID
	presets        map[string]DiscoveryPreset
	mappings       map[string]EpisodeMapping
}

// NewMemory returns an empty in-memory store.
func NewMemory(opts ...Option) *Memory {
	return &Memory{opts: newOptions(opts), users: map[string]*memoryUser{}, shared: map[string]sharedList{}}
}

// user is uid's data, created empty on first use. m.mu must be held.
func (m *Memory) user(uid string) *memoryUser {
	u, ok := m.users[uid]
	if !ok {
		u = &memoryUser{favorites: map[string]Favorite{}, progress: map[string]Progress{}, titles: map[string]TitleState{}, updates: map[string]Update{}, lists: shelf{}, reviews: map[string]Review{}, episodes: map[int]seriesEpisodes{}}
		m.users[uid] = u
	}
	return u
}

// Preferences implements Store.
func (m *Memory) Preferences(_ context.Context, uid string) (Preferences, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.user(uid).prefs, nil
}

// SavePreferences implements Store.
func (m *Memory) SavePreferences(ctx context.Context, uid string, p Preferences) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAccountSession(ctx, uid); err != nil {
		return err
	}
	m.user(uid).prefs = p
	return nil
}

// Favorites implements Store.
func (m *Memory) Favorites(_ context.Context, uid string) ([]Favorite, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	favs := make([]Favorite, 0, len(m.user(uid).favorites))
	for _, f := range m.user(uid).favorites {
		favs = append(favs, f)
	}
	slices.SortFunc(favs, func(a, b Favorite) int { return b.AddedAt.Compare(a.AddedAt) })
	return favs, nil
}

// IsFavorite implements Store.
func (m *Memory) IsFavorite(_ context.Context, uid, kind string, tmdbID int) (bool, error) {
	id, err := titleID(kind, tmdbID)
	if err != nil {
		return false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.user(uid).favorites[id]
	return ok, nil
}

// AddFavorite implements Store.
func (m *Memory) AddFavorite(ctx context.Context, uid string, f Favorite) error {
	id, err := titleID(f.Kind, f.TMDBID)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAccountSession(ctx, uid); err != nil {
		return err
	}
	favs := m.user(uid).favorites
	if _, ok := favs[id]; !ok {
		f.AddedAt = cmp.Or(f.AddedAt, m.opts.now()).UTC()
		favs[id] = f
		m.libraryChanged(uid)
	}
	return nil
}

// libraryChanged gives the user's library a new stamp; m.mu is held.
func (m *Memory) libraryChanged(uid string) {
	m.stamps++
	m.user(uid).stamp = m.stamps
}

// LibraryStamp implements Store.
func (m *Memory) LibraryStamp(_ context.Context, uid string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return strconv.Itoa(m.user(uid).stamp), nil
}

// FavoritesPage implements Store.
func (m *Memory) FavoritesPage(ctx context.Context, uid, after string) ([]Favorite, string, error) {
	favs, _ := m.Favorites(ctx, uid)
	return pageOf(favs, favoriteAt, favoriteKey, after, libraryPageSize)
}

// TitleStatesPage implements Store.
func (m *Memory) TitleStatesPage(ctx context.Context, uid, state, after string) ([]TitleState, string, error) {
	list, _ := m.TitleStates(ctx, uid, state)
	return pageOf(list, titleAt, titleKey, after, libraryPageSize)
}

// RemoveFavorite implements Store.
func (m *Memory) RemoveFavorite(ctx context.Context, uid, kind string, tmdbID int) error {
	id, err := titleID(kind, tmdbID)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAccountSession(ctx, uid); err != nil {
		return err
	}
	delete(m.user(uid).favorites, id)
	m.libraryChanged(uid)
	return nil
}

// TorrentServers implements Store.
func (m *Memory) TorrentServers(_ context.Context, uid string) ([]TorrentServer, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.user(uid).torrentServers), nil
}

// SaveTorrentServer implements Store.
func (m *Memory) SaveTorrentServer(ctx context.Context, uid string, t TorrentServer) (TorrentServer, error) {
	t, err := checkTorrentServer(t)
	if err != nil {
		return TorrentServer{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAccountSession(ctx, uid); err != nil {
		return TorrentServer{}, err
	}
	u := m.user(uid)
	if i := slices.IndexFunc(u.torrentServers, func(s TorrentServer) bool { return s.ID == t.ID }); t.ID != "" && i >= 0 {
		u.torrentServers[i].Name, u.torrentServers[i].URL = t.Name, t.URL
		return u.torrentServers[i], nil
	}
	t.ID, t.AddedAt = cmp.Or(t.ID, newID()), m.opts.now().UTC()
	u.torrentServers = append(u.torrentServers, t)
	return t, nil
}

// RemoveTorrentServer implements Store.
func (m *Memory) RemoveTorrentServer(ctx context.Context, uid, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAccountSession(ctx, uid); err != nil {
		return err
	}
	u := m.user(uid)
	u.torrentServers = slices.DeleteFunc(u.torrentServers, func(s TorrentServer) bool { return s.ID == id })
	return nil
}

// SaveProgress implements Store.
func (m *Memory) SaveProgress(ctx context.Context, uid string, p Progress) error {
	id, err := progressID(p.Hash, p.Index)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAccountSession(ctx, uid); err != nil {
		return err
	}
	p.UpdatedAt = m.opts.now().UTC()
	m.user(uid).progress[id] = p
	return nil
}

// ResetProgress implements Store.
func (m *Memory) ResetProgress(ctx context.Context, uid, hash string, index int) error {
	id, err := progressID(hash, index)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAccountSession(ctx, uid); err != nil {
		return err
	}
	files := m.user(uid).progress
	if p, ok := files[id]; ok {
		p.Position = 0
		files[id] = p
	}
	return nil
}

// RenumberProgress implements Store.
func (m *Memory) RenumberProgress(ctx context.Context, uid, hash string, locate Locate) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAccountSession(ctx, uid); err != nil {
		return err
	}
	u := m.user(uid)
	if files, changed := renumbered(u.progress, hash, locate, progressFile, moveProgress, laterProgress); changed {
		u.progress = files
	}
	return nil
}

// Progress implements Store.
func (m *Memory) Progress(_ context.Context, uid, hash string, index int) (Progress, bool, error) {
	id, err := progressID(hash, index)
	if err != nil {
		return Progress{}, false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.user(uid).progress[id]
	return p, ok, nil
}

// RecentProgress implements Store.
func (m *Memory) RecentProgress(_ context.Context, uid string, limit int) ([]Progress, error) {
	m.mu.Lock()
	all := slices.Collect(maps.Values(m.user(uid).progress))
	m.mu.Unlock()
	slices.SortFunc(all, func(a, b Progress) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	return unfinished(all[:min(len(all), recentWindow)], limit), nil
}

// SetTitleState implements Store.
func (m *Memory) SetTitleState(ctx context.Context, uid string, ts TitleState) error {
	id, err := checkTitleState(ts)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAccountSession(ctx, uid); err != nil {
		return err
	}
	m.libraryChanged(uid)
	if ts.State == "" {
		delete(m.user(uid).titles, id)
		return nil
	}
	ts.UpdatedAt = markTime(m.opts.now())
	m.user(uid).titles[id] = ts
	return nil
}

// ChangeTitleState implements Store.
func (m *Memory) ChangeTitleState(ctx context.Context, uid string, ts, from TitleState) (TitleState, error) {
	id, err := checkTitleState(ts)
	if err != nil {
		return TitleState{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAccountSession(ctx, uid); err != nil {
		return TitleState{}, err
	}
	titles := m.user(uid).titles
	if !sameMark(titles[id], from) {
		return TitleState{}, ErrTitleStateChanged
	}
	m.libraryChanged(uid)
	if ts.State == "" {
		delete(titles, id)
		return ts, nil
	}
	ts = stampTitleState(ts, m.opts.now())
	titles[id] = ts
	return ts, nil
}

// TitleState implements Store.
func (m *Memory) TitleState(_ context.Context, uid, kind string, tmdbID int) (TitleState, error) {
	id, err := titleID(kind, tmdbID)
	if err != nil {
		return TitleState{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.user(uid).titles[id], nil
}

// TitleStates implements Store.
func (m *Memory) TitleStates(_ context.Context, uid, state string) ([]TitleState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []TitleState{}
	for _, ts := range m.user(uid).titles {
		if ts.State == state {
			out = append(out, ts)
		}
	}
	slices.SortFunc(out, newestFirst)
	return out, nil
}

// AddUpdates implements Store.
func (m *Memory) AddUpdates(ctx context.Context, uid string, updates []Update) error {
	ids := make([]string, len(updates))
	for i, u := range updates {
		id, err := updateID(u)
		if err != nil {
			return err
		}
		ids[i] = id
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAccountSession(ctx, uid); err != nil {
		return err
	}
	kept := m.user(uid).updates
	for i, u := range updates {
		if _, ok := kept[ids[i]]; !ok {
			u.FoundAt, u.Seen = u.FoundAt.UTC(), false
			kept[ids[i]] = u
		}
	}
	return nil
}

// Updates implements Store.
func (m *Memory) Updates(_ context.Context, uid, after string) ([]Update, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := slices.Collect(maps.Values(m.user(uid).updates))
	slices.SortFunc(out, newestFound)
	if after != "" {
		at, id, err := parseCursor(after)
		if err != nil {
			return nil, "", err
		}
		last := Update{FoundAt: at}
		out = slices.DeleteFunc(out, func(u Update) bool {
			return newestFound(u, last) < 0 || (u.FoundAt.Equal(at) && u.ID() >= id)
		})
	}
	if len(out) <= updateLimit {
		return out, "", nil
	}
	return out[:updateLimit], updateCursor(out[updateLimit-1]), nil
}

// UnseenUpdates implements Store.
func (m *Memory) UnseenUpdates(_ context.Context, uid string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, u := range m.user(uid).updates {
		if !u.Seen {
			n++
		}
	}
	return n, nil
}

// MarkUpdatesSeen implements Store.
func (m *Memory) MarkUpdatesSeen(ctx context.Context, uid string, ids []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAccountSession(ctx, uid); err != nil {
		return err
	}
	kept := m.user(uid).updates
	for _, id := range ids {
		if u, ok := kept[id]; ok {
			u.Seen = true
			kept[id] = u
		}
	}
	return nil
}

// MarkAllUpdatesSeen implements Store.
func (m *Memory) MarkAllUpdatesSeen(ctx context.Context, uid string, through time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAccountSession(ctx, uid); err != nil {
		return err
	}
	kept := m.user(uid).updates
	for id, u := range kept {
		if !u.FoundAt.After(through) {
			u.Seen = true
			kept[id] = u
		}
	}
	return nil
}

// ReleaseFilters implements Store.
func (m *Memory) ReleaseFilters(_ context.Context, uid string) (ReleaseFilters, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f := m.user(uid).filters
	f.Qualities = slices.Clone(f.Qualities)
	return f, nil
}

// SaveReleaseFilters implements Store.
func (m *Memory) SaveReleaseFilters(ctx context.Context, uid string, f ReleaseFilters) error {
	if err := CheckReleaseFilters(f); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAccountSession(ctx, uid); err != nil {
		return err
	}
	f.Qualities = slices.Clone(f.Qualities)
	m.user(uid).filters = f
	return nil
}

// CreateCustomList implements Store.
func (m *Memory) CreateCustomList(ctx context.Context, uid, name string, titles ...ListTitle) (CustomList, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAccountSession(ctx, uid); err != nil {
		return CustomList{}, err
	}
	return m.user(uid).lists.create(name, titles, m.opts.now().UTC())
}

// CustomLists implements Store.
func (m *Memory) CustomLists(_ context.Context, uid string) ([]CustomList, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.user(uid).lists.all(), nil
}

// RemoveCustomList implements Store.
func (m *Memory) RemoveCustomList(ctx context.Context, uid, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAccountSession(ctx, uid); err != nil {
		return err
	}
	lists := m.user(uid).lists
	delete(m.shared, lists[id].ShareID)
	return lists.delete(id)
}

// ShareList implements Store.
func (m *Memory) ShareList(ctx context.Context, uid, id string, on bool) (CustomList, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAccountSession(ctx, uid); err != nil {
		return CustomList{}, err
	}
	lists := m.user(uid).lists
	l, ok := lists[id]
	if !ok {
		return CustomList{}, ErrNoList
	}
	switch {
	case on && l.ShareID == "":
		l.ShareID = newShareID()
		m.shared[l.ShareID] = sharedList{uid: uid, id: id}
	case !on && l.ShareID != "":
		delete(m.shared, l.ShareID)
		l.ShareID = ""
	}
	lists[id] = l
	l, _ = lists.get(id)
	return l, nil
}

// SharedList implements Store.
func (m *Memory) SharedList(_ context.Context, shareID string) (CustomList, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ref, ok := m.shared[shareID]
	if !ok {
		return CustomList{}, false, nil
	}
	l, ok := m.user(ref.uid).lists.get(ref.id)
	return l, ok, nil
}

// CustomList implements Store.
func (m *Memory) CustomList(_ context.Context, uid, id string) (CustomList, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.user(uid).lists.get(id)
	return l, ok, nil
}

// AddToList implements Store.
func (m *Memory) AddToList(ctx context.Context, uid, id string, t ListTitle) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAccountSession(ctx, uid); err != nil {
		return err
	}
	_, err := m.user(uid).lists.add(id, t, m.opts.now().UTC())
	return err
}

// RemoveFromList implements Store.
func (m *Memory) RemoveFromList(ctx context.Context, uid, id, kind string, tmdbID int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAccountSession(ctx, uid); err != nil {
		return err
	}
	_, err := m.user(uid).lists.remove(id, kind, tmdbID, m.opts.now().UTC())
	return err
}

// SaveReview implements Store.
func (m *Memory) SaveReview(ctx context.Context, uid string, r Review) error {
	r, id, empty, err := checkReview(r)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAccountSession(ctx, uid); err != nil {
		return err
	}
	m.libraryChanged(uid) // ratings shape recommendations
	if empty {
		delete(m.user(uid).reviews, id)
		return nil
	}
	r.UpdatedAt = m.opts.now().UTC()
	m.user(uid).reviews[id] = r
	return nil
}

// Review implements Store.
func (m *Memory) Review(_ context.Context, uid, kind string, tmdbID int) (Review, error) {
	id, err := titleID(kind, tmdbID)
	if err != nil {
		return Review{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.user(uid).reviews[id], nil
}

// ExportAccount implements Store.
func (m *Memory) ExportAccount(ctx context.Context, uid string) (Account, error) {
	favs, _ := m.Favorites(ctx, uid)
	servers, _ := m.TorrentServers(ctx, uid)
	watched, _ := m.TitleStates(ctx, uid, Watched)
	want, _ := m.TitleStates(ctx, uid, WantToWatch)
	filters, _ := m.ReleaseFilters(ctx, uid)
	lists, _ := m.CustomLists(ctx, uid)
	follows, _ := m.FollowedSeries(ctx, uid)
	feedback, _ := accountFeedback(ctx, m, uid)
	choices, _ := withAlertChoices(ctx, m, uid, Account{})
	m.mu.Lock()
	defer m.mu.Unlock()
	u := m.user(uid)
	updates := slices.SortedFunc(maps.Values(u.updates), newestFound)
	return Account{
		Preferences: u.prefs, Favorites: favs, TorrentServers: servers,
		Progress:    slices.SortedFunc(maps.Values(u.progress), func(a, b Progress) int { return b.UpdatedAt.Compare(a.UpdatedAt) }),
		TitleStates: append(watched, want...), Updates: updates, ReleaseFilters: filters, Lists: lists,
		Reviews: slices.Collect(maps.Values(u.reviews)), Episodes: u.watchedEpisodes(),
		Follows: follows, Feedback: feedback, MutedAlerts: choices.MutedAlerts, AlertFeeds: choices.AlertFeeds,
		DiscoveryPresets: discoveryPresetList(u.presets),
		EpisodeMappings:  slices.Collect(maps.Values(u.mappings)),
	}, nil
}

// AccountDeletedAt implements Store.
func (m *Memory) AccountDeletedAt(_ context.Context, uid string) (time.Time, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	at := m.deleted[uid]
	if m.opts.now().Sub(at) > DeletedAccountKept {
		return time.Time{}, nil
	}
	return at, nil
}

// DeleteAccount implements Store.
func (m *Memory) DeleteAccount(ctx context.Context, uid string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if onlyResumeDeletion(ctx) {
		return nil
	}
	if err := m.checkAccountSession(ctx, uid); err != nil {
		return err
	}
	if m.deleted == nil {
		m.deleted = map[string]time.Time{}
	}
	at := m.opts.now().UTC()
	if issued, ok := accountSessionTime(ctx, uid); ok && issued.After(at) {
		at = issued
	}
	m.deleted[uid] = deletionFenceTime(at)
	for id, s := range m.shared {
		if s.uid == uid {
			delete(m.shared, id)
		}
	}
	delete(m.users, uid)
	return nil
}

// WatchedEpisodes implements Store.
func (m *Memory) WatchedEpisodes(_ context.Context, uid string, tvID int) (map[int][]int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.user(uid).episodes[tvID].bySeason(), nil
}

// MarkEpisodes implements Store.
func (m *Memory) MarkEpisodes(ctx context.Context, uid string, tvID, season int, episodes []int, watched bool) error {
	if err := checkEpisodes(tvID, season, episodes); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAccountSession(ctx, uid); err != nil {
		return err
	}
	all := m.user(uid).episodes
	if all[tvID] == nil {
		all[tvID] = seriesEpisodes{}
	}
	all[tvID].mark(season, episodes, watched)
	return nil
}

// watchedEpisodes are all the user's watched episodes, by series.
func (u *memoryUser) watchedEpisodes() map[int]map[int][]int {
	out := map[int]map[int][]int{}
	for tvID, series := range u.episodes {
		if seasons := series.bySeason(); len(seasons) > 0 {
			out[tvID] = seasons
		}
	}
	return out
}

// checkAccountSession runs while mu is held, together with the mutation.
func (m *Memory) checkAccountSession(ctx context.Context, uid string) error {
	if issued, ok := accountSessionTime(ctx, uid); ok {
		if at := m.deleted[uid]; !at.IsZero() && !issued.After(at) {
			return ErrAccountDeleted
		}
	}
	return nil
}

// AccountDeletionPending implements Store; memory deletion is atomic.
func (m *Memory) AccountDeletionPending(context.Context, string) (bool, error) { return false, nil }

// Follow implements Store.
func (m *Memory) Follow(ctx context.Context, uid string, f FollowedSeries, on bool) error {
	if err := checkFollow(f); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAccountSession(ctx, uid); err != nil {
		return err
	}
	u := m.user(uid)
	if u.follows == nil {
		u.follows = map[int]FollowedSeries{}
	}
	if on {
		f.At = m.opts.now().UTC()
		u.follows[f.TMDBID] = f
	} else {
		delete(u.follows, f.TMDBID)
	}
	return nil
}

// Following implements Store.
func (m *Memory) Following(_ context.Context, uid string, tvID int) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.user(uid).follows[tvID]
	return ok, nil
}

// FollowedSeries implements Store.
func (m *Memory) FollowedSeries(_ context.Context, uid string) ([]FollowedSeries, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := slices.Collect(maps.Values(m.user(uid).follows))
	slices.SortFunc(out, newestFollowed)
	return out, nil
}

// AlertCheckpoints implements Store.
func (m *Memory) AlertCheckpoints(_ context.Context, uid string) (AlertCheckpoints, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.user(uid).checkpoints
	c.Feeds, c.Begun = maps.Clone(c.Feeds), maps.Clone(c.Begun)
	return c, nil
}

// SaveAlertCheckpoints implements Store.
func (m *Memory) SaveAlertCheckpoints(ctx context.Context, uid string, c AlertCheckpoints) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAccountSession(ctx, uid); err != nil {
		return err
	}
	c.Feeds, c.Begun = maps.Clone(c.Feeds), maps.Clone(c.Begun)
	m.user(uid).checkpoints = c
	return nil
}

func (m *Memory) SetFeedback(ctx context.Context, uid string, f Feedback, ref TitleRef, on bool) error {
	key, err := feedbackKey(f, ref)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAccountSession(ctx, uid); err != nil {
		return err
	}
	u := m.user(uid)
	if u.feedback == nil {
		u.feedback = map[string]feedbackEntry{}
	}
	if on {
		ref.At = m.opts.now().UTC()
		u.feedback[key] = feedbackEntry{f, ref}
	} else {
		delete(u.feedback, key)
	}
	m.libraryChanged(uid)
	return nil
}

func (m *Memory) FeedbackOn(_ context.Context, uid string, f Feedback) ([]TitleRef, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return feedbackOn(m.user(uid).feedback, f), nil
}

func (m *Memory) ResetFeedback(ctx context.Context, uid string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAccountSession(ctx, uid); err != nil {
		return err
	}
	m.user(uid).feedback = nil
	m.libraryChanged(uid)
	return nil
}

func (m *Memory) Reviews(_ context.Context, uid string) ([]Review, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Collect(maps.Values(m.user(uid).reviews)), nil
}

func (m *Memory) MuteAlerts(ctx context.Context, uid string, t MutedTitle, on bool) error {
	if t.TMDBID <= 0 {
		return errors.New("mute alerts: no movie")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAccountSession(ctx, uid); err != nil {
		return err
	}
	u := m.user(uid)
	if !on {
		delete(u.muted, t.TMDBID)
		return nil
	}
	if u.muted == nil {
		u.muted = map[int]MutedTitle{}
	}
	t.At = m.opts.now().UTC()
	u.muted[t.TMDBID] = t
	return nil
}

func (m *Memory) MutedAlerts(_ context.Context, uid string) ([]MutedTitle, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.SortedFunc(maps.Values(m.user(uid).muted), newestMuted), nil
}

func (m *Memory) SetAlertFeed(ctx context.Context, uid, feed string, on bool) error {
	if feed == "" {
		return errors.New("alert feed: none named")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAccountSession(ctx, uid); err != nil {
		return err
	}
	u := m.user(uid)
	if u.feeds == nil {
		u.feeds = map[string]AlertFeed{}
	}
	choice := AlertFeed{Off: true}
	if on {
		choice = AlertFeed{On: m.opts.now().UTC()}
	}
	u.feeds[feed] = choice
	return nil
}

func (m *Memory) AlertFeeds(_ context.Context, uid string) (map[string]AlertFeed, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return maps.Clone(m.user(uid).feeds), nil
}
