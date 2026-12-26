package store

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"cloud.google.com/go/firestore"
	"cloud.google.com/go/firestore/apiv1/firestorepb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Firestore is a Store in a Firestore database. On Cloud Run it signs in as
// the service's account; with FIRESTORE_EMULATOR_HOST set it uses that
// emulator instead.
type Firestore struct {
	opts   options
	client *firestore.Client
}

// NewFirestore opens database in the Google Cloud project.
func NewFirestore(ctx context.Context, project, database string, opts ...Option) (*Firestore, error) {
	client, err := firestore.NewClientWithDatabase(ctx, project, database)
	if err != nil {
		return nil, fmt.Errorf("open firestore %s/%s: %w", project, database, err)
	}
	return &Firestore{opts: newOptions(opts), client: client}, nil
}

// Close releases the connection to Firestore.
func (f *Firestore) Close() error { return f.client.Close() }

func (f *Firestore) userDoc(uid string) *firestore.DocumentRef {
	return f.client.Collection("users").Doc(uid)
}

// userRecord is a users/{uid} document.
type userRecord struct {
	Language string `firestore:"language,omitempty"`
}

// Preferences implements Store.
func (f *Firestore) Preferences(ctx context.Context, uid string) (Preferences, error) {
	snap, err := f.userDoc(uid).Get(ctx)
	if notFound(err) {
		return Preferences{}, nil
	}
	if err != nil {
		return Preferences{}, fmt.Errorf("read preferences: %w", err)
	}
	var rec userRecord
	if err := snap.DataTo(&rec); err != nil {
		return Preferences{}, fmt.Errorf("read preferences: %w", err)
	}
	return Preferences(rec), nil
}

// SavePreferences implements Store.
func (f *Firestore) SavePreferences(ctx context.Context, uid string, p Preferences) error {
	err := f.accountSet(ctx, uid, f.userDoc(uid), map[string]any{"language": p.Language}, firestore.MergeAll)
	if err != nil {
		return fmt.Errorf("save preferences: %w", err)
	}
	return nil
}

// favoriteRecord is a users/{uid}/favorites/{kind}-{id} document.
type favoriteRecord struct {
	Kind    string    `firestore:"kind"`
	TMDBID  int       `firestore:"tmdbId"`
	Title   string    `firestore:"title"`
	Poster  string    `firestore:"poster,omitempty"`
	AddedAt time.Time `firestore:"addedAt"`
}

func (f *Firestore) favorites(uid string) *firestore.CollectionRef {
	return f.userDoc(uid).Collection("favorites")
}

// Favorites implements Store.
func (f *Firestore) Favorites(ctx context.Context, uid string) ([]Favorite, error) {
	docs, err := f.favorites(uid).OrderBy("addedAt", firestore.Desc).Documents(ctx).GetAll()
	if err != nil {
		return nil, fmt.Errorf("read favourites: %w", err)
	}
	favs := make([]Favorite, 0, len(docs))
	for _, doc := range docs {
		var rec favoriteRecord
		if err := doc.DataTo(&rec); err != nil {
			return nil, fmt.Errorf("read favourite %s: %w", doc.Ref.ID, err)
		}
		favs = append(favs, Favorite(rec))
	}
	return favs, nil
}

// IsFavorite implements Store.
func (f *Firestore) IsFavorite(ctx context.Context, uid, kind string, tmdbID int) (bool, error) {
	id, err := titleID(kind, tmdbID)
	if err != nil {
		return false, err
	}
	_, err = f.favorites(uid).Doc(id).Get(ctx)
	if notFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read favourite: %w", err)
	}
	return true, nil
}

// AddFavorite implements Store.
func (f *Firestore) AddFavorite(ctx context.Context, uid string, fav Favorite) error {
	id, err := titleID(fav.Kind, fav.TMDBID)
	if err != nil {
		return err
	}
	if fav.AddedAt.IsZero() {
		fav.AddedAt = f.opts.now()
	}
	fav.AddedAt = fav.AddedAt.UTC()
	err = f.changeLibrary(ctx, uid, func(tx *firestore.Transaction) error {
		return tx.Create(f.favorites(uid).Doc(id), favoriteRecord(fav))
	})
	if status.Code(err) == codes.AlreadyExists {
		return nil
	}
	if err != nil {
		return fmt.Errorf("add favourite: %w", err)
	}
	return nil
}

// changeLibrary makes a change to the user's library and gives the library
// a new stamp in one transaction, so a change is never kept without its
// stamp (which would leave summaries of the library stale).
func (f *Firestore) changeLibrary(ctx context.Context, uid string, change func(*firestore.Transaction) error) error {
	return f.accountTransaction(ctx, uid, func(_ context.Context, tx *firestore.Transaction) error {
		if err := change(tx); err != nil {
			return err
		}
		return tx.Set(f.userDoc(uid), map[string]any{"libraryStamp": rand.Text()}, firestore.MergeAll)
	})
}

// LibraryStamp implements Store.
func (f *Firestore) LibraryStamp(ctx context.Context, uid string) (string, error) {
	snap, err := f.userDoc(uid).Get(ctx)
	if notFound(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the library stamp: %w", err)
	}
	stamp, _ := snap.Data()["libraryStamp"].(string)
	return stamp, nil
}

// FavoritesPage implements Store. Ordered by addedAt and then document ID,
// both descending, it needs only the single-field index on addedAt.
func (f *Firestore) FavoritesPage(ctx context.Context, uid, after string) ([]Favorite, string, error) {
	q := f.favorites(uid).OrderBy("addedAt", firestore.Desc).OrderBy(firestore.DocumentID, firestore.Desc)
	if after != "" {
		at, id, err := parseCursor(after)
		if err != nil {
			return nil, "", err
		}
		q = q.StartAfter(at, id)
	}
	docs, err := q.Limit(libraryPageSize + 1).Documents(ctx).GetAll()
	if err != nil {
		return nil, "", fmt.Errorf("read favourites: %w", err)
	}
	favs := make([]Favorite, 0, len(docs))
	for _, doc := range docs {
		var rec favoriteRecord
		if err := doc.DataTo(&rec); err != nil {
			return nil, "", fmt.Errorf("read favourite %s: %w", doc.Ref.ID, err)
		}
		favs = append(favs, Favorite(rec))
	}
	if len(favs) <= libraryPageSize {
		return favs, "", nil
	}
	last := favs[libraryPageSize-1]
	return favs[:libraryPageSize], pageCursor(last.AddedAt, favoriteKey(last)), nil
}

// RemoveFavorite implements Store.
func (f *Firestore) RemoveFavorite(ctx context.Context, uid, kind string, tmdbID int) error {
	id, err := titleID(kind, tmdbID)
	if err != nil {
		return err
	}
	err = f.changeLibrary(ctx, uid, func(tx *firestore.Transaction) error {
		return tx.Delete(f.favorites(uid).Doc(id))
	})
	if err != nil {
		return fmt.Errorf("remove favourite: %w", err)
	}
	return nil
}

// torrentServerRecord is a users/{uid}/torrservers/{id} document.
type torrentServerRecord struct {
	Name    string    `firestore:"name"`
	URL     string    `firestore:"url"`
	Engine  string    `firestore:"engine,omitempty"` // missing: TorrServer
	AddedAt time.Time `firestore:"addedAt"`
}

func (f *Firestore) torrentServers(uid string) *firestore.CollectionRef {
	return f.userDoc(uid).Collection("torrservers")
}

// TorrentServers implements Store.
func (f *Firestore) TorrentServers(ctx context.Context, uid string) ([]TorrentServer, error) {
	docs, err := f.torrentServers(uid).OrderBy("addedAt", firestore.Asc).Documents(ctx).GetAll()
	if err != nil {
		return nil, fmt.Errorf("read TorrentServers: %w", err)
	}
	out := make([]TorrentServer, 0, len(docs))
	for _, doc := range docs {
		var rec torrentServerRecord
		if err := doc.DataTo(&rec); err != nil {
			return nil, fmt.Errorf("read TorrentServer %s: %w", doc.Ref.ID, err)
		}
		out = append(out, TorrentServer{ID: doc.Ref.ID, Name: rec.Name, URL: rec.URL, Engine: rec.Engine, AddedAt: rec.AddedAt})
	}
	return out, nil
}

// SaveTorrentServer implements Store.
func (f *Firestore) SaveTorrentServer(ctx context.Context, uid string, t TorrentServer) (TorrentServer, error) {
	t, err := checkTorrentServer(t)
	if err != nil {
		return TorrentServer{}, err
	}
	if t.ID != "" {
		doc := f.torrentServers(uid).Doc(t.ID)
		err := f.accountUpdate(ctx, uid, doc, []firestore.Update{{Path: "name", Value: t.Name}, {Path: "url", Value: t.URL}})
		if err == nil {
			snap, err := doc.Get(ctx)
			if err != nil {
				return TorrentServer{}, fmt.Errorf("read TorrentServer: %w", err)
			}
			var rec torrentServerRecord
			if err := snap.DataTo(&rec); err != nil {
				return TorrentServer{}, fmt.Errorf("read TorrentServer: %w", err)
			}
			return TorrentServer{ID: t.ID, Name: rec.Name, URL: rec.URL, Engine: rec.Engine, AddedAt: rec.AddedAt}, nil
		}
		if !notFound(err) {
			return TorrentServer{}, fmt.Errorf("save TorrentServer: %w", err)
		}
	}
	if t.ID == "" {
		t.ID = newID()
	}
	t.AddedAt = f.opts.now().UTC()
	if err := f.accountSet(ctx, uid, f.torrentServers(uid).Doc(t.ID), torrentServerRecord{Name: t.Name, URL: t.URL, Engine: t.Engine, AddedAt: t.AddedAt}); err != nil {
		return TorrentServer{}, fmt.Errorf("save TorrentServer: %w", err)
	}
	return t, nil
}

// RemoveTorrentServer implements Store.
func (f *Firestore) RemoveTorrentServer(ctx context.Context, uid, id string) error {
	if id == "" || strings.Contains(id, "/") {
		return nil
	}
	if err := f.accountDelete(ctx, uid, f.torrentServers(uid).Doc(id)); err != nil {
		return fmt.Errorf("remove TorrentServer: %w", err)
	}
	return nil
}

// progressRecord is a users/{uid}/progress/{hash}-{file} document.
// Positions are whole seconds.
type progressRecord struct {
	Hash      string    `firestore:"hash"`
	Index     int       `firestore:"index"`
	File      string    `firestore:"file,omitempty"`
	Title     string    `firestore:"title"`
	Poster    string    `firestore:"poster,omitempty"`
	Kind      string    `firestore:"kind,omitempty"`
	TMDBID    int       `firestore:"tmdbId,omitempty"`
	Position  int64     `firestore:"position"`
	Duration  int64     `firestore:"duration"`
	UpdatedAt time.Time `firestore:"updatedAt"`
}

func (f *Firestore) progress(uid string) *firestore.CollectionRef {
	return f.userDoc(uid).Collection("progress")
}

// SaveProgress implements Store.
func (f *Firestore) SaveProgress(ctx context.Context, uid string, p Progress) error {
	id, err := progressID(p.Hash, p.Index)
	if err != nil {
		return err
	}
	p.UpdatedAt = f.opts.now().UTC()
	rec := recordOf(p)
	if err := f.accountTransaction(ctx, uid, func(_ context.Context, tx *firestore.Transaction) error { return tx.Set(f.progress(uid).Doc(id), rec) }); err != nil {
		return fmt.Errorf("save progress: %w", err)
	}
	return nil
}

// ResetProgress implements Store.
func (f *Firestore) ResetProgress(ctx context.Context, uid, hash string, index int) error {
	id, err := progressID(hash, index)
	if err != nil {
		return err
	}
	doc := f.progress(uid).Doc(id)
	if err := f.accountTransaction(ctx, uid, func(_ context.Context, tx *firestore.Transaction) error {
		if _, err := tx.Get(doc); notFound(err) {
			return nil
		} else if err != nil {
			return err
		}
		return tx.Update(doc, []firestore.Update{{Path: "position", Value: int64(0)}})
	}); err != nil {
		return fmt.Errorf("reset progress: %w", err)
	}
	return nil
}

// RenumberProgress implements Store.
func (f *Firestore) RenumberProgress(ctx context.Context, uid, hash string, locate Locate) error {
	keep := func(p Progress) any { return recordOf(p) }
	if err := renumberDocs(ctx, f, uid, f.progress(uid), hash, locate, readProgress, keep, progressFile, moveProgress, laterProgress); err != nil {
		return fmt.Errorf("renumber progress: %w", err)
	}
	return nil
}

// renumberDocs is renumbered for the documents of one of an account's
// collections, in one transaction.
func renumberDocs[T comparable](ctx context.Context, f *Firestore, uid string, in *firestore.CollectionRef, hash string, locate Locate,
	read func(*firestore.DocumentSnapshot) (T, error), keep func(T) any,
	saved func(T) (int, string), move func(T, int, string) T, better func(a, b T) bool,
) error {
	return f.accountTransaction(ctx, uid, func(_ context.Context, tx *firestore.Transaction) error {
		docs, err := tx.Documents(in.Where("hash", "==", hash)).GetAll()
		if err != nil {
			return err
		}
		kept := make(map[string]T, len(docs))
		for _, doc := range docs {
			if kept[doc.Ref.ID], err = read(doc); err != nil {
				return err
			}
		}
		files, changed := renumbered(kept, hash, locate, saved, move, better)
		if !changed {
			return nil
		}
		for id := range kept {
			if _, stays := files[id]; !stays {
				if err := tx.Delete(in.Doc(id)); err != nil {
					return err
				}
			}
		}
		for id, r := range files {
			if r == kept[id] {
				continue
			}
			if err := tx.Set(in.Doc(id), keep(r)); err != nil {
				return err
			}
		}
		return nil
	})
}

// Progress implements Store.
func (f *Firestore) Progress(ctx context.Context, uid, hash string, index int) (Progress, bool, error) {
	id, err := progressID(hash, index)
	if err != nil {
		return Progress{}, false, err
	}
	snap, err := f.progress(uid).Doc(id).Get(ctx)
	if notFound(err) {
		return Progress{}, false, nil
	}
	if err != nil {
		return Progress{}, false, fmt.Errorf("read progress: %w", err)
	}
	p, err := readProgress(snap)
	return p, err == nil, err
}

// RecentProgress implements Store.
func (f *Firestore) RecentProgress(ctx context.Context, uid string, limit int) ([]Progress, error) {
	docs, err := f.progress(uid).OrderBy("updatedAt", firestore.Desc).Limit(recentWindow).Documents(ctx).GetAll()
	if err != nil {
		return nil, fmt.Errorf("read progress: %w", err)
	}
	all := make([]Progress, 0, len(docs))
	for _, doc := range docs {
		p, err := readProgress(doc)
		if err != nil {
			return nil, err
		}
		all = append(all, p)
	}
	return unfinished(all, limit), nil
}

func recordOf(p Progress) progressRecord {
	return progressRecord{
		Hash: p.Hash, Index: p.Index, File: p.File, Title: p.Title, Poster: p.Poster, Kind: p.Kind, TMDBID: p.TMDBID,
		Position: int64(p.Position / time.Second), Duration: int64(p.Duration / time.Second), UpdatedAt: p.UpdatedAt,
	}
}

func readProgress(snap *firestore.DocumentSnapshot) (Progress, error) {
	var rec progressRecord
	if err := snap.DataTo(&rec); err != nil {
		return Progress{}, fmt.Errorf("read progress %s: %w", snap.Ref.ID, err)
	}
	return Progress{
		Hash: rec.Hash, Index: rec.Index, File: rec.File, Title: rec.Title, Poster: rec.Poster, Kind: rec.Kind, TMDBID: rec.TMDBID,
		Position: time.Duration(rec.Position) * time.Second, Duration: time.Duration(rec.Duration) * time.Second, UpdatedAt: rec.UpdatedAt,
	}, nil
}

// titleStateRecord is a users/{uid}/titles/{kind}-{id} document.
type titleStateRecord struct {
	Kind      string    `firestore:"kind"`
	TMDBID    int       `firestore:"tmdbId"`
	Title     string    `firestore:"title"`
	Poster    string    `firestore:"poster,omitempty"`
	State     string    `firestore:"state"`
	UpdatedAt time.Time `firestore:"updatedAt"`
	// ListKey orders the title in its watch list (listKey): a list's pages
	// are a range of it, which the single-field index serves.
	ListKey string `firestore:"listKey"`
}

// listKey orders a title in its state's list: the state, then when it was
// marked ("watched/01790000000000000000").
func listKey(state string, at time.Time) string {
	return fmt.Sprintf("%s/%020d", state, at.UnixNano())
}

func newTitleStateRecord(ts TitleState) titleStateRecord {
	return titleStateRecord{ts.Kind, ts.TMDBID, ts.Title, ts.Poster, ts.State, ts.UpdatedAt, listKey(ts.State, ts.UpdatedAt)}
}

func (rec titleStateRecord) titleState() TitleState {
	return TitleState{rec.Kind, rec.TMDBID, rec.Title, rec.Poster, rec.State, rec.UpdatedAt}
}

func (f *Firestore) titles(uid string) *firestore.CollectionRef {
	return f.userDoc(uid).Collection("titles")
}

// SetTitleState implements Store.
func (f *Firestore) SetTitleState(ctx context.Context, uid string, ts TitleState) error {
	id, err := checkTitleState(ts)
	if err != nil {
		return err
	}
	if ts.State == "" {
		err := f.changeLibrary(ctx, uid, func(tx *firestore.Transaction) error {
			return tx.Delete(f.titles(uid).Doc(id))
		})
		if err != nil {
			return fmt.Errorf("clear watch state: %w", err)
		}
		return nil
	}
	ts.UpdatedAt = markTime(f.opts.now())
	err = f.changeLibrary(ctx, uid, func(tx *firestore.Transaction) error {
		return tx.Set(f.titles(uid).Doc(id), newTitleStateRecord(ts))
	})
	if err != nil {
		return fmt.Errorf("save watch state: %w", err)
	}
	return nil
}

// ChangeTitleState implements Store: the state is read and changed in one
// transaction.
func (f *Firestore) ChangeTitleState(ctx context.Context, uid string, ts, from TitleState) (TitleState, error) {
	id, err := checkTitleState(ts)
	if err != nil {
		return TitleState{}, err
	}
	if ts.State != "" {
		ts = stampTitleState(ts, f.opts.now())
	}
	doc := f.titles(uid).Doc(id)
	err = f.changeLibrary(ctx, uid, func(tx *firestore.Transaction) error {
		var kept titleStateRecord
		snap, err := tx.Get(doc)
		switch {
		case notFound(err):
		case err != nil:
			return err
		default:
			if err := snap.DataTo(&kept); err != nil {
				return err
			}
		}
		if !sameMark(TitleState{State: kept.State, UpdatedAt: kept.UpdatedAt}, from) {
			return ErrTitleStateChanged
		}
		if ts.State == "" {
			return tx.Delete(doc)
		}
		return tx.Set(doc, newTitleStateRecord(ts))
	})
	if errors.Is(err, ErrTitleStateChanged) {
		return TitleState{}, err
	}
	if err != nil {
		return TitleState{}, fmt.Errorf("change watch state: %w", err)
	}
	return ts, nil
}

// TitleState implements Store.
func (f *Firestore) TitleState(ctx context.Context, uid, kind string, tmdbID int) (TitleState, error) {
	id, err := titleID(kind, tmdbID)
	if err != nil {
		return TitleState{}, err
	}
	snap, err := f.titles(uid).Doc(id).Get(ctx)
	if notFound(err) {
		return TitleState{}, nil
	}
	if err != nil {
		return TitleState{}, fmt.Errorf("read watch state: %w", err)
	}
	var rec titleStateRecord
	if err := snap.DataTo(&rec); err != nil {
		return TitleState{}, fmt.Errorf("read watch state: %w", err)
	}
	return rec.titleState(), nil
}

// TitleStates implements Store. They are sorted here: ordering by updatedAt
// in a query filtered by state would need a composite index.
func (f *Firestore) TitleStates(ctx context.Context, uid, state string) ([]TitleState, error) {
	docs, err := f.titles(uid).Where("state", "==", state).Documents(ctx).GetAll()
	if err != nil {
		return nil, fmt.Errorf("read watch states: %w", err)
	}
	out := make([]TitleState, 0, len(docs))
	for _, doc := range docs {
		var rec titleStateRecord
		if err := doc.DataTo(&rec); err != nil {
			return nil, fmt.Errorf("read watch state %s: %w", doc.Ref.ID, err)
		}
		out = append(out, rec.titleState())
	}
	slices.SortFunc(out, newestFirst)
	return out, nil
}

// TitleStatesPage implements Store. Its query is a range of listKey, which
// the single-field index serves; ordering by updatedAt within a state
// would need a composite index.
func (f *Firestore) TitleStatesPage(ctx context.Context, uid, state, after string) ([]TitleState, string, error) {
	if err := f.keyWatchLists(ctx, uid); err != nil {
		return nil, "", err
	}
	q := f.titles(uid).Where("listKey", ">=", state+"/").Where("listKey", "<", state+"0").
		OrderBy("listKey", firestore.Desc).OrderBy(firestore.DocumentID, firestore.Desc)
	if after != "" {
		at, id, err := parseCursor(after)
		if err != nil {
			return nil, "", err
		}
		q = q.StartAfter(listKey(state, at), id)
	}
	docs, err := q.Limit(libraryPageSize + 1).Documents(ctx).GetAll()
	if err != nil {
		return nil, "", fmt.Errorf("read watch states: %w", err)
	}
	out := make([]TitleState, 0, len(docs))
	for _, doc := range docs {
		var rec titleStateRecord
		if err := doc.DataTo(&rec); err != nil {
			return nil, "", fmt.Errorf("read watch state %s: %w", doc.Ref.ID, err)
		}
		out = append(out, rec.titleState())
	}
	if len(out) <= libraryPageSize {
		return out, "", nil
	}
	last := out[libraryPageSize-1]
	return out[:libraryPageSize], pageCursor(last.UpdatedAt, titleKey(last)), nil
}

// keyWatchLists gives the user's watch states saved before listKey was
// kept their key, once: the user's document then says it was done.
func (f *Firestore) keyWatchLists(ctx context.Context, uid string) error {
	snap, err := f.userDoc(uid).Get(ctx)
	switch {
	case err == nil:
		if done, _ := snap.Data()["watchListsKeyed"].(bool); done {
			return nil
		}
	case !notFound(err):
		return fmt.Errorf("read the user: %w", err)
	}
	docs, err := f.titles(uid).Documents(ctx).GetAll()
	if err != nil {
		return fmt.Errorf("read watch states: %w", err)
	}
	bw := f.client.BulkWriter(ctx)
	var jobs []*firestore.BulkWriterJob
	for _, doc := range docs {
		var rec titleStateRecord
		if err := doc.DataTo(&rec); err != nil {
			bw.End()
			return fmt.Errorf("read watch state %s: %w", doc.Ref.ID, err)
		}
		if key := listKey(rec.State, rec.UpdatedAt); rec.ListKey != key {
			// Only if unchanged since read: a state saved meanwhile wrote its
			// own key, which this one must not overwrite.
			job, err := bw.Update(doc.Ref, []firestore.Update{{Path: "listKey", Value: key}}, firestore.LastUpdateTime(doc.UpdateTime))
			if err != nil {
				bw.End()
				return fmt.Errorf("key watch state %s: %w", doc.Ref.ID, err)
			}
			jobs = append(jobs, job)
		}
	}
	bw.End()
	for _, job := range jobs {
		if _, err := job.Results(); err != nil && status.Code(err) != codes.NotFound && status.Code(err) != codes.FailedPrecondition {
			return fmt.Errorf("key watch state: %w", err)
		}
	}
	if err := f.accountSet(ctx, uid, f.userDoc(uid), map[string]any{"watchListsKeyed": true}, firestore.MergeAll); err != nil {
		return fmt.Errorf("note the watch lists keyed: %w", err)
	}
	return nil
}

// updateRecord is a users/{uid}/updates/{feed}-{id} document.
type updateRecord struct {
	Feed    string    `firestore:"feed"`
	TMDBID  int       `firestore:"tmdbId"`
	Title   string    `firestore:"title"`
	Poster  string    `firestore:"poster,omitempty"`
	FoundAt time.Time `firestore:"foundAt"`
	Seen    bool      `firestore:"seen"`
	Episode string    `firestore:"episode,omitempty"`
}

func (f *Firestore) updates(uid string) *firestore.CollectionRef {
	return f.userDoc(uid).Collection("updates")
}

// AddUpdates implements Store.
func (f *Firestore) AddUpdates(ctx context.Context, uid string, updates []Update) error {
	for _, u := range updates {
		id, err := updateID(u)
		if err != nil {
			return err
		}
		u.FoundAt, u.Seen = u.FoundAt.UTC(), false
		err = f.accountCreate(ctx, uid, f.updates(uid).Doc(id), updateRecord(u))
		if err != nil && status.Code(err) != codes.AlreadyExists {
			return fmt.Errorf("add update: %w", err)
		}
	}
	return nil
}

// Updates implements Store. Ordered by foundAt and then document ID, both
// descending, it needs only Firestore's single-field index on foundAt.
func (f *Firestore) Updates(ctx context.Context, uid, after string) ([]Update, string, error) {
	q := f.updates(uid).OrderBy("foundAt", firestore.Desc).OrderBy(firestore.DocumentID, firestore.Desc)
	if after != "" {
		at, id, err := parseCursor(after)
		if err != nil {
			return nil, "", err
		}
		q = q.StartAfter(at, id)
	}
	docs, err := q.Limit(updateLimit + 1).Documents(ctx).GetAll()
	if err != nil {
		return nil, "", fmt.Errorf("read updates: %w", err)
	}
	out := make([]Update, 0, len(docs))
	for _, doc := range docs {
		var rec updateRecord
		if err := doc.DataTo(&rec); err != nil {
			return nil, "", fmt.Errorf("read update %s: %w", doc.Ref.ID, err)
		}
		out = append(out, Update(rec))
	}
	if len(out) <= updateLimit {
		return out, "", nil
	}
	return out[:updateLimit], updateCursor(out[updateLimit-1]), nil
}

// UnseenUpdates implements Store, counting on the server.
func (f *Firestore) UnseenUpdates(ctx context.Context, uid string) (int, error) {
	unseen := f.updates(uid).Where("seen", "==", false)
	res, err := unseen.NewAggregationQuery().WithCount("n").Get(ctx)
	if err != nil {
		return 0, fmt.Errorf("count unseen updates: %w", err)
	}
	n, ok := res["n"].(*firestorepb.Value)
	if !ok {
		return 0, fmt.Errorf("count unseen updates: no count in %v", res)
	}
	return int(n.GetIntegerValue()), nil
}

// MarkUpdatesSeen implements Store.
func (f *Firestore) MarkUpdatesSeen(ctx context.Context, uid string, ids []string) error {
	refs := make([]*firestore.DocumentRef, len(ids))
	for i, id := range ids {
		refs[i] = f.updates(uid).Doc(id)
	}
	return f.markSeen(ctx, uid, refs)
}

// MarkAllUpdatesSeen implements Store. It reads the unseen updates and
// leaves those found after through: filtering on foundAt in the query too
// would need a composite index.
func (f *Firestore) MarkAllUpdatesSeen(ctx context.Context, uid string, through time.Time) error {
	docs, err := f.updates(uid).Where("seen", "==", false).Documents(ctx).GetAll()
	if err != nil {
		return fmt.Errorf("read unseen updates: %w", err)
	}
	var refs []*firestore.DocumentRef
	for _, doc := range docs {
		var rec updateRecord
		if err := doc.DataTo(&rec); err != nil {
			return fmt.Errorf("read update %s: %w", doc.Ref.ID, err)
		}
		if !rec.FoundAt.After(through) {
			refs = append(refs, doc.Ref)
		}
	}
	return f.markSeen(ctx, uid, refs)
}

// markSeen marks these update documents seen; ones that do not exist are
// left alone, so marking cannot create an update.
func (f *Firestore) markSeen(ctx context.Context, uid string, refs []*firestore.DocumentRef) error {
	for start := 0; start < len(refs); start += 400 {
		batch := refs[start:min(start+400, len(refs))]
		err := f.accountTransaction(ctx, uid, func(_ context.Context, tx *firestore.Transaction) error {
			docs, err := tx.GetAll(batch)
			if err != nil {
				return err
			}
			for _, doc := range docs {
				if doc.Exists() {
					if err := tx.Update(doc.Ref, []firestore.Update{{Path: "seen", Value: true}}); err != nil {
						return err
					}
				}
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("mark updates seen: %w", err)
		}
	}
	return nil
}

// releaseFiltersRecord is the releaseFilters field of a users/{uid}
// document.
type releaseFiltersRecord struct {
	Sort           string `firestore:"sort,omitempty"`
	Qualities      []int  `firestore:"qualities,omitempty"`
	HDR            bool   `firestore:"hdr,omitempty"`
	HideRecordings bool   `firestore:"hideRecordings,omitempty"`
}

// ReleaseFilters implements Store.
func (f *Firestore) ReleaseFilters(ctx context.Context, uid string) (ReleaseFilters, error) {
	snap, err := f.userDoc(uid).Get(ctx)
	if notFound(err) {
		return ReleaseFilters{}, nil
	}
	if err != nil {
		return ReleaseFilters{}, fmt.Errorf("read release filters: %w", err)
	}
	var rec struct {
		Filters releaseFiltersRecord `firestore:"releaseFilters"`
	}
	if err := snap.DataTo(&rec); err != nil {
		return ReleaseFilters{}, fmt.Errorf("read release filters: %w", err)
	}
	return ReleaseFilters(rec.Filters), nil
}

// SaveReleaseFilters implements Store. Only the field is replaced, so the
// user's other preferences stay.
func (f *Firestore) SaveReleaseFilters(ctx context.Context, uid string, filters ReleaseFilters) error {
	if err := CheckReleaseFilters(filters); err != nil {
		return err
	}
	err := f.accountSet(ctx, uid, f.userDoc(uid), map[string]any{"releaseFilters": releaseFiltersRecord(filters)}, firestore.Merge([]string{"releaseFilters"}))
	if err != nil {
		return fmt.Errorf("save release filters: %w", err)
	}
	return nil
}

func notFound(err error) bool {
	var se interface{ GRPCStatus() *status.Status }
	return errors.As(err, &se) && se.GRPCStatus().Code() == codes.NotFound
}

// customListRecord is a users/{uid}/lists/{id} document. Its titles are in
// it, newest first: a list holds few enough for one document.
type customListRecord struct {
	Name      string            `firestore:"name"`
	Titles    []listTitleRecord `firestore:"titles"`
	ShareID   string            `firestore:"shareId,omitempty"`
	UpdatedAt time.Time         `firestore:"updatedAt"`
}

// sharedListRecord is a sharedLists/{shareId} document: whose list its
// link opens.
type sharedListRecord struct {
	UID  string `firestore:"uid"`
	List string `firestore:"list"`
}

type listTitleRecord struct {
	Kind    string    `firestore:"kind"`
	TMDBID  int       `firestore:"tmdbId"`
	Title   string    `firestore:"title"`
	Poster  string    `firestore:"poster,omitempty"`
	AddedAt time.Time `firestore:"addedAt"`
}

func (f *Firestore) lists(uid string) *firestore.CollectionRef {
	return f.userDoc(uid).Collection("lists")
}

// list is list id's document; ok is false when id, as a URL gives it, is
// no document ID.
func (f *Firestore) list(uid, id string) (doc *firestore.DocumentRef, ok bool) {
	if id == "" || strings.ContainsAny(id, "/.") {
		return nil, false
	}
	return f.lists(uid).Doc(id), true
}

func toListRecord(l CustomList) customListRecord {
	rec := customListRecord{Name: l.Name, Titles: make([]listTitleRecord, len(l.Titles)), ShareID: l.ShareID, UpdatedAt: l.UpdatedAt}
	for i, t := range l.Titles {
		rec.Titles[i] = listTitleRecord(t)
	}
	return rec
}

func readCustomList(snap *firestore.DocumentSnapshot) (CustomList, error) {
	var rec customListRecord
	if err := snap.DataTo(&rec); err != nil {
		return CustomList{}, fmt.Errorf("read list %s: %w", snap.Ref.ID, err)
	}
	l := CustomList{ID: snap.Ref.ID, Name: rec.Name, Titles: make([]ListTitle, len(rec.Titles)), ShareID: rec.ShareID, UpdatedAt: rec.UpdatedAt}
	for i, t := range rec.Titles {
		l.Titles[i] = ListTitle(t)
	}
	return l, nil
}

// listCount is the users/{uid} field that counts the user's lists: the
// transactions that make and delete lists keep it, so lists made at once
// still stop at maxLists.
const listCount = "listCount"

// CreateCustomList implements Store.
func (f *Firestore) CreateCustomList(ctx context.Context, uid, name string, titles ...ListTitle) (CustomList, error) {
	l, err := newList(name, titles, f.opts.now().UTC())
	if err != nil {
		return CustomList{}, err
	}
	err = f.accountTransaction(ctx, uid, func(ctx context.Context, tx *firestore.Transaction) error {
		n, err := f.listCount(tx, uid)
		if err != nil {
			return err
		}
		if n >= maxLists {
			return ErrTooManyLists
		}
		if err := tx.Create(f.lists(uid).Doc(l.ID), toListRecord(l)); err != nil {
			return err
		}
		return tx.Set(f.userDoc(uid), map[string]any{listCount: n + 1}, firestore.Merge([]string{listCount}))
	})
	if errors.Is(err, ErrTooManyLists) {
		return CustomList{}, err
	}
	if err != nil {
		return CustomList{}, fmt.Errorf("make list: %w", err)
	}
	return l, nil
}

// listCount is how many lists the user has, read in tx.
func (f *Firestore) listCount(tx *firestore.Transaction, uid string) (int64, error) {
	snap, err := tx.Get(f.userDoc(uid))
	if notFound(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n, err := snap.DataAt(listCount)
	if err != nil {
		return 0, nil // no list made yet
	}
	count, _ := n.(int64)
	return count, nil
}

// CustomLists implements Store. They are sorted here, like watch states.
func (f *Firestore) CustomLists(ctx context.Context, uid string) ([]CustomList, error) {
	docs, err := f.lists(uid).Documents(ctx).GetAll()
	if err != nil {
		return nil, fmt.Errorf("read lists: %w", err)
	}
	out := make([]CustomList, 0, len(docs))
	for _, doc := range docs {
		l, err := readCustomList(doc)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	slices.SortFunc(out, recentlyChanged)
	return out, nil
}

// RemoveCustomList implements Store. Its link goes with it.
func (f *Firestore) RemoveCustomList(ctx context.Context, uid, id string) error {
	return f.changeList(ctx, uid, id, func(tx *firestore.Transaction, doc *firestore.DocumentRef, l CustomList) error {
		n, err := f.listCount(tx, uid)
		if err != nil {
			return err
		}
		if l.ShareID != "" {
			if err := tx.Delete(f.sharedLists().Doc(l.ShareID)); err != nil {
				return err
			}
		}
		if err := tx.Delete(doc); err != nil {
			return err
		}
		return tx.Set(f.userDoc(uid), map[string]any{listCount: max(n-1, 0)}, firestore.Merge([]string{listCount}))
	})
}

func (f *Firestore) sharedLists() *firestore.CollectionRef { return f.client.Collection("sharedLists") }

// ShareList implements Store.
func (f *Firestore) ShareList(ctx context.Context, uid, id string, on bool) (CustomList, error) {
	var out CustomList
	err := f.changeList(ctx, uid, id, func(tx *firestore.Transaction, doc *firestore.DocumentRef, l CustomList) error {
		out = l
		switch {
		case on && l.ShareID == "":
			out.ShareID = newShareID()
			if err := tx.Create(f.sharedLists().Doc(out.ShareID), sharedListRecord{UID: uid, List: id}); err != nil {
				return err
			}
		case !on && l.ShareID != "":
			out.ShareID = ""
			if err := tx.Delete(f.sharedLists().Doc(l.ShareID)); err != nil {
				return err
			}
		default:
			return nil
		}
		return tx.Set(doc, toListRecord(out))
	})
	return out, err
}

// SharedList implements Store.
func (f *Firestore) SharedList(ctx context.Context, shareID string) (CustomList, bool, error) {
	if shareID == "" || strings.ContainsAny(shareID, "/.") {
		return CustomList{}, false, nil
	}
	snap, err := f.sharedLists().Doc(shareID).Get(ctx)
	if notFound(err) {
		return CustomList{}, false, nil
	}
	if err != nil {
		return CustomList{}, false, fmt.Errorf("read shared list: %w", err)
	}
	var ref sharedListRecord
	if err := snap.DataTo(&ref); err != nil {
		return CustomList{}, false, fmt.Errorf("read shared list: %w", err)
	}
	l, ok, err := f.CustomList(ctx, ref.UID, ref.List)
	if err != nil || !ok || l.ShareID != shareID {
		return CustomList{}, false, err
	}
	return l, true, nil
}

// CustomList implements Store.
func (f *Firestore) CustomList(ctx context.Context, uid, id string) (CustomList, bool, error) {
	doc, ok := f.list(uid, id)
	if !ok {
		return CustomList{}, false, nil
	}
	snap, err := doc.Get(ctx)
	if notFound(err) {
		return CustomList{}, false, nil
	}
	if err != nil {
		return CustomList{}, false, fmt.Errorf("read list: %w", err)
	}
	l, err := readCustomList(snap)
	return l, err == nil, err
}

// changeList changes list id in a transaction, in which change writes.
func (f *Firestore) changeList(ctx context.Context, uid, id string, change func(*firestore.Transaction, *firestore.DocumentRef, CustomList) error) error {
	doc, ok := f.list(uid, id)
	if !ok {
		return ErrNoList
	}
	err := f.accountTransaction(ctx, uid, func(ctx context.Context, tx *firestore.Transaction) error {
		snap, err := tx.Get(doc)
		if notFound(err) {
			return ErrNoList
		}
		if err != nil {
			return err
		}
		l, err := readCustomList(snap)
		if err != nil {
			return err
		}
		return change(tx, doc, l)
	})
	if err != nil && !errors.Is(err, ErrNoList) && !errors.Is(err, ErrListFull) {
		return fmt.Errorf("change list: %w", err)
	}
	return err
}

// changeTitles changes list id's titles: change says whether it did.
func (f *Firestore) changeTitles(ctx context.Context, uid, id string, change func(CustomList) (CustomList, bool, error)) error {
	return f.changeList(ctx, uid, id, func(tx *firestore.Transaction, doc *firestore.DocumentRef, l CustomList) error {
		l, changed, err := change(l)
		if err != nil || !changed {
			return err
		}
		return tx.Set(doc, toListRecord(l))
	})
}

// AddToList implements Store.
func (f *Firestore) AddToList(ctx context.Context, uid, id string, t ListTitle) error {
	if _, err := titleID(t.Kind, t.TMDBID); err != nil {
		return err
	}
	at := f.opts.now().UTC()
	return f.changeTitles(ctx, uid, id, func(l CustomList) (CustomList, bool, error) { return withTitle(l, t, at) })
}

// RemoveFromList implements Store.
func (f *Firestore) RemoveFromList(ctx context.Context, uid, id, kind string, tmdbID int) error {
	at := f.opts.now().UTC()
	return f.changeTitles(ctx, uid, id, func(l CustomList) (CustomList, bool, error) {
		l, changed := withoutTitle(l, kind, tmdbID, at)
		return l, changed, nil
	})
}

// reviewRecord is a users/{uid}/reviews/{kind}-{id} document.
type reviewRecord struct {
	Kind      string    `firestore:"kind"`
	TMDBID    int       `firestore:"tmdbId"`
	Title     string    `firestore:"title"`
	Poster    string    `firestore:"poster,omitempty"`
	Rating    int       `firestore:"rating,omitempty"`
	Note      string    `firestore:"note,omitempty"`
	UpdatedAt time.Time `firestore:"updatedAt"`
}

func (f *Firestore) reviews(uid string) *firestore.CollectionRef {
	return f.userDoc(uid).Collection("reviews")
}

// SaveReview implements Store.
func (f *Firestore) SaveReview(ctx context.Context, uid string, r Review) error {
	r, id, empty, err := checkReview(r)
	if err != nil {
		return err
	}
	// Ratings shape recommendations: a change gives the library a new stamp.
	doc := f.reviews(uid).Doc(id)
	if empty {
		if err := f.changeLibrary(ctx, uid, func(tx *firestore.Transaction) error { return tx.Delete(doc) }); err != nil {
			return fmt.Errorf("clear review: %w", err)
		}
		return nil
	}
	r.UpdatedAt = f.opts.now().UTC()
	if err := f.changeLibrary(ctx, uid, func(tx *firestore.Transaction) error { return tx.Set(doc, reviewRecord(r)) }); err != nil {
		return fmt.Errorf("save review: %w", err)
	}
	return nil
}

// Review implements Store.
func (f *Firestore) Review(ctx context.Context, uid, kind string, tmdbID int) (Review, error) {
	id, err := titleID(kind, tmdbID)
	if err != nil {
		return Review{}, err
	}
	snap, err := f.reviews(uid).Doc(id).Get(ctx)
	if notFound(err) {
		return Review{}, nil
	}
	if err != nil {
		return Review{}, fmt.Errorf("read review: %w", err)
	}
	var rec reviewRecord
	if err := snap.DataTo(&rec); err != nil {
		return Review{}, fmt.Errorf("read review: %w", err)
	}
	return Review(rec), nil
}

// userCollections are the collections under users/{uid}.
var userCollections = []string{
	"favorites", "torrservers", "progress", "titles", "updates", "lists",
	"reviews", "episodes", "follows", "feedback", "episodeMappings",
}

// ExportAccount implements Store.
func (f *Firestore) ExportAccount(ctx context.Context, uid string) (Account, error) {
	var a Account
	var err error
	if a.Preferences, err = f.Preferences(ctx, uid); err != nil {
		return Account{}, err
	}
	if a.Favorites, err = f.Favorites(ctx, uid); err != nil {
		return Account{}, err
	}
	if a.TorrentServers, err = f.TorrentServers(ctx, uid); err != nil {
		return Account{}, err
	}
	if a.ReleaseFilters, err = f.ReleaseFilters(ctx, uid); err != nil {
		return Account{}, err
	}
	if a.Lists, err = f.CustomLists(ctx, uid); err != nil {
		return Account{}, err
	}
	for _, state := range []string{Watched, WantToWatch} {
		list, err := f.TitleStates(ctx, uid, state)
		if err != nil {
			return Account{}, err
		}
		a.TitleStates = append(a.TitleStates, list...)
	}
	progress, err := f.progress(uid).OrderBy("updatedAt", firestore.Desc).Documents(ctx).GetAll()
	if err != nil {
		return Account{}, fmt.Errorf("read progress: %w", err)
	}
	for _, doc := range progress {
		p, err := readProgress(doc)
		if err != nil {
			return Account{}, err
		}
		a.Progress = append(a.Progress, p)
	}
	updates, err := f.updates(uid).OrderBy("foundAt", firestore.Desc).Documents(ctx).GetAll()
	if err != nil {
		return Account{}, fmt.Errorf("read updates: %w", err)
	}
	for _, doc := range updates {
		var rec updateRecord
		if err := doc.DataTo(&rec); err != nil {
			return Account{}, fmt.Errorf("read update %s: %w", doc.Ref.ID, err)
		}
		a.Updates = append(a.Updates, Update(rec))
	}
	reviews, err := f.reviews(uid).Documents(ctx).GetAll()
	if err != nil {
		return Account{}, fmt.Errorf("read reviews: %w", err)
	}
	for _, doc := range reviews {
		var rec reviewRecord
		if err := doc.DataTo(&rec); err != nil {
			return Account{}, fmt.Errorf("read review %s: %w", doc.Ref.ID, err)
		}
		a.Reviews = append(a.Reviews, Review(rec))
	}
	episodes, err := f.episodes(uid).Documents(ctx).GetAll()
	if err != nil {
		return Account{}, fmt.Errorf("read watched episodes: %w", err)
	}
	a.Episodes = map[int]map[int][]int{}
	for _, doc := range episodes {
		var rec episodesRecord
		tvID, err := strconv.Atoi(doc.Ref.ID)
		if err != nil || doc.DataTo(&rec) != nil {
			return Account{}, fmt.Errorf("read watched episodes %s", doc.Ref.ID)
		}
		a.Episodes[tvID] = rec.Seasons.bySeason()
	}
	if a.Feedback, err = accountFeedback(ctx, f, uid); err != nil {
		return Account{}, err
	}
	if a.Follows, err = f.FollowedSeries(ctx, uid); err != nil {
		return Account{}, err
	}
	if a.DiscoveryPresets, err = f.DiscoveryPresets(ctx, uid); err != nil {
		return Account{}, err
	}
	mappings, err := f.episodeMappings(uid).Documents(ctx).GetAll()
	if err != nil {
		return Account{}, fmt.Errorf("read episode mappings: %w", err)
	}
	for _, doc := range mappings {
		var mapping EpisodeMapping
		if err := doc.DataTo(&mapping); err != nil {
			return Account{}, fmt.Errorf("read episode mapping: %w", err)
		}
		a.EpisodeMappings = append(a.EpisodeMappings, mapping)
	}
	return withAlertChoices(ctx, f, uid, a)
}

// DeleteAccount implements Store. Shared links go first, so none is left
// pointing at a deleted list; the user's document goes last, so a retry
// after a failure still finds what is left.
func (f *Firestore) DeleteAccount(ctx context.Context, uid string) error {
	owner, err := f.beginAccountDeletion(ctx, uid)
	if err != nil || owner == "" {
		return err
	}
	links, err := f.sharedLists().Where("uid", "==", uid).Documents(ctx).GetAll()
	if err != nil {
		return fmt.Errorf("read shared links: %w", err)
	}
	refs := make([]*firestore.DocumentRef, 0, len(links))
	for _, doc := range links {
		refs = append(refs, doc.Ref)
	}
	if err := f.deleteAccountDocs(ctx, uid, owner, refs); err != nil {
		return err
	}
	for _, name := range userCollections {
		docs, err := f.userDoc(uid).Collection(name).DocumentRefs(ctx).GetAll()
		if err != nil {
			return fmt.Errorf("read %s: %w", name, err)
		}
		if err := f.deleteAccountDocs(ctx, uid, owner, docs); err != nil {
			return err
		}
	}
	if err := f.deletionTransaction(ctx, uid, owner, func(tx *firestore.Transaction) error {
		if err := tx.Delete(f.userDoc(uid)); err != nil {
			return err
		}
		return tx.Update(f.deletedAccounts().Doc(uid), []firestore.Update{{Path: "pending", Value: false}, {Path: "owner", Value: firestore.Delete}})
	}); err != nil {
		return fmt.Errorf("complete account deletion: %w", err)
	}
	f.pruneDeletedAccounts(ctx)
	return nil
}

// beginAccountDeletion claims cleanup ownership atomically. A newer retry can
// replace the owner; every batch checks ownership, so an older worker stops.
func (f *Firestore) beginAccountDeletion(ctx context.Context, uid string) (string, error) {
	owner := rand.Text()
	now := f.opts.now().UTC()
	claimed := false
	err := f.client.RunTransaction(ctx, func(_ context.Context, tx *firestore.Transaction) error {
		claimed = false
		snap, err := tx.Get(f.deletedAccounts().Doc(uid))
		if err != nil && !notFound(err) {
			return err
		}
		var at time.Time
		var pending bool
		if err == nil {
			at, _ = snap.Data()["at"].(time.Time)
			pending, _ = snap.Data()["pending"].(bool)
		}
		if onlyResumeDeletion(ctx) && !pending {
			return nil
		}
		if issued, ok := accountSessionTime(ctx, uid); ok {
			if !pending && !at.IsZero() && !issued.After(at) {
				return ErrAccountDeleted
			}
			if issued.After(now) {
				now = issued
			}
		}
		if !pending {
			at = deletionFenceTime(now)
		}
		claimed = true
		return tx.Set(f.deletedAccounts().Doc(uid), map[string]any{"at": at, "pending": true, "owner": owner})
	})
	if err != nil {
		return "", fmt.Errorf("begin account deletion: %w", err)
	}
	if !claimed {
		return "", nil
	}
	return owner, nil
}

func (f *Firestore) deletionTransaction(ctx context.Context, uid, owner string, change func(*firestore.Transaction) error) error {
	return f.client.RunTransaction(ctx, func(_ context.Context, tx *firestore.Transaction) error {
		snap, err := tx.Get(f.deletedAccounts().Doc(uid))
		if notFound(err) {
			return ErrAccountDeleted
		}
		if err != nil {
			return err
		}
		pending, _ := snap.Data()["pending"].(bool)
		kept, _ := snap.Data()["owner"].(string)
		if !pending || kept != owner {
			return ErrAccountDeleted
		}
		return change(tx)
	})
}

func (f *Firestore) deleteAccountDocs(ctx context.Context, uid, owner string, refs []*firestore.DocumentRef) error {
	for start := 0; start < len(refs); start += 400 {
		batch := refs[start:min(start+400, len(refs))]
		if err := f.deletionTransaction(ctx, uid, owner, func(tx *firestore.Transaction) error {
			for _, ref := range batch {
				if err := tx.Delete(ref); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return fmt.Errorf("delete account records: %w", err)
		}
	}
	return nil
}

// deletedAccounts are deletedAccounts/{uid} documents: when each deleted
// account was deleted, kept DeletedAccountKept.
func (f *Firestore) deletedAccounts() *firestore.CollectionRef {
	return f.client.Collection("deletedAccounts")
}

// pruneDeletedAccounts removes only the completed snapshots read: a note
// replaced by a new deletion is protected by its update-time precondition.
func (f *Firestore) pruneDeletedAccounts(ctx context.Context) {
	stale, err := f.deletedAccounts().Where("at", "<", f.opts.now().UTC().Add(-DeletedAccountKept)).Limit(100).Documents(ctx).GetAll()
	if err != nil {
		slog.Warn("reading stale deleted-account notes failed", "error", err)
		return
	}
	bw := f.client.BulkWriter(ctx)
	jobs := make([]*firestore.BulkWriterJob, 0, len(stale))
	for _, doc := range stale {
		if pending, _ := doc.Data()["pending"].(bool); pending {
			continue
		}
		job, err := bw.Delete(doc.Ref, firestore.LastUpdateTime(doc.UpdateTime))
		if err != nil {
			slog.Warn("dropping stale deleted-account note failed", "error", err)
			continue
		}
		jobs = append(jobs, job)
	}
	bw.End()
	for _, job := range jobs {
		if _, err := job.Results(); err != nil && status.Code(err) != codes.NotFound && status.Code(err) != codes.FailedPrecondition {
			slog.Warn("dropping stale deleted-account note failed", "error", err)
		}
	}
}

// AccountDeletedAt implements Store.
func (f *Firestore) AccountDeletedAt(ctx context.Context, uid string) (time.Time, error) {
	snap, err := f.deletedAccounts().Doc(uid).Get(ctx)
	if notFound(err) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("read the deleted account: %w", err)
	}
	at, _ := snap.Data()["at"].(time.Time)
	pending, _ := snap.Data()["pending"].(bool)
	if !pending && f.opts.now().Sub(at) > DeletedAccountKept {
		return time.Time{}, nil
	}
	return at, nil
}

// episodesRecord is a users/{uid}/episodes/{tvID} document: the series'
// watched episodes by season.
type episodesRecord struct {
	Seasons seriesEpisodes `firestore:"seasons"`
}

func (f *Firestore) episodes(uid string) *firestore.CollectionRef {
	return f.userDoc(uid).Collection("episodes")
}

// WatchedEpisodes implements Store.
func (f *Firestore) WatchedEpisodes(ctx context.Context, uid string, tvID int) (map[int][]int, error) {
	snap, err := f.episodes(uid).Doc(strconv.Itoa(tvID)).Get(ctx)
	if notFound(err) {
		return map[int][]int{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read watched episodes: %w", err)
	}
	var rec episodesRecord
	if err := snap.DataTo(&rec); err != nil {
		return nil, fmt.Errorf("read watched episodes: %w", err)
	}
	return rec.Seasons.bySeason(), nil
}

// MarkEpisodes implements Store, in a transaction so marks made at once
// are all kept.
func (f *Firestore) MarkEpisodes(ctx context.Context, uid string, tvID, season int, episodes []int, watched bool) error {
	if err := checkEpisodes(tvID, season, episodes); err != nil {
		return err
	}
	doc := f.episodes(uid).Doc(strconv.Itoa(tvID))
	err := f.accountTransaction(ctx, uid, func(ctx context.Context, tx *firestore.Transaction) error {
		rec := episodesRecord{Seasons: seriesEpisodes{}}
		snap, err := tx.Get(doc)
		switch {
		case err == nil:
			if err := snap.DataTo(&rec); err != nil {
				return err
			}
			if rec.Seasons == nil {
				rec.Seasons = seriesEpisodes{}
			}
		case !notFound(err):
			return err
		}
		rec.Seasons.mark(season, episodes, watched)
		if len(rec.Seasons) == 0 {
			return tx.Delete(doc)
		}
		return tx.Set(doc, rec)
	})
	if err != nil {
		return fmt.Errorf("mark episodes: %w", err)
	}
	return nil
}

// accountTransaction fences an authenticated write against account deletion.
// Both the write and deletion lock the same revocation document.
func (f *Firestore) accountTransaction(ctx context.Context, uid string, change func(context.Context, *firestore.Transaction) error) error {
	return f.client.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		if issued, ok := accountSessionTime(ctx, uid); ok {
			snap, err := tx.Get(f.deletedAccounts().Doc(uid))
			if err != nil && !notFound(err) {
				return err
			}
			if err == nil {
				if pending, _ := snap.Data()["pending"].(bool); pending {
					return ErrAccountDeleted
				}
				if at, ok := snap.Data()["at"].(time.Time); ok && !issued.After(at) {
					return ErrAccountDeleted
				}
			}
		}
		return change(ctx, tx)
	})
}

func (f *Firestore) accountSet(ctx context.Context, uid string, doc *firestore.DocumentRef, data any, opts ...firestore.SetOption) error {
	return f.accountTransaction(ctx, uid, func(_ context.Context, tx *firestore.Transaction) error { return tx.Set(doc, data, opts...) })
}
func (f *Firestore) accountUpdate(ctx context.Context, uid string, doc *firestore.DocumentRef, updates []firestore.Update) error {
	return f.accountTransaction(ctx, uid, func(_ context.Context, tx *firestore.Transaction) error { return tx.Update(doc, updates) })
}
func (f *Firestore) accountCreate(ctx context.Context, uid string, doc *firestore.DocumentRef, data any) error {
	return f.accountTransaction(ctx, uid, func(_ context.Context, tx *firestore.Transaction) error { return tx.Create(doc, data) })
}
func (f *Firestore) accountDelete(ctx context.Context, uid string, doc *firestore.DocumentRef) error {
	return f.accountTransaction(ctx, uid, func(_ context.Context, tx *firestore.Transaction) error { return tx.Delete(doc) })
}

// AccountDeletionPending implements Store.
func (f *Firestore) AccountDeletionPending(ctx context.Context, uid string) (bool, error) {
	snap, err := f.deletedAccounts().Doc(uid).Get(ctx)
	if notFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read pending account deletion: %w", err)
	}
	pending, _ := snap.Data()["pending"].(bool)
	return pending, nil
}

// followRecord is a users/{uid}/follows/{tvID} document.
type followRecord struct {
	TMDBID int       `firestore:"tmdbId"`
	Title  string    `firestore:"title"`
	Poster string    `firestore:"poster,omitempty"`
	At     time.Time `firestore:"at"`
}

func (f *Firestore) follows(uid string) *firestore.CollectionRef {
	return f.userDoc(uid).Collection("follows")
}

// Follow implements Store.
func (f *Firestore) Follow(ctx context.Context, uid string, s FollowedSeries, on bool) error {
	if err := checkFollow(s); err != nil {
		return err
	}
	doc := f.follows(uid).Doc(strconv.Itoa(s.TMDBID))
	var err error
	if on {
		err = f.accountSet(ctx, uid, doc, followRecord{s.TMDBID, s.Title, s.Poster, f.opts.now().UTC()})
	} else {
		err = f.accountDelete(ctx, uid, doc)
	}
	if err != nil {
		return fmt.Errorf("follow a series: %w", err)
	}
	return nil
}

// Following implements Store.
func (f *Firestore) Following(ctx context.Context, uid string, tvID int) (bool, error) {
	_, err := f.follows(uid).Doc(strconv.Itoa(tvID)).Get(ctx)
	if notFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read a followed series: %w", err)
	}
	return true, nil
}

// FollowedSeries implements Store.
func (f *Firestore) FollowedSeries(ctx context.Context, uid string) ([]FollowedSeries, error) {
	docs, err := f.follows(uid).Documents(ctx).GetAll()
	if err != nil {
		return nil, fmt.Errorf("read followed series: %w", err)
	}
	out := make([]FollowedSeries, 0, len(docs))
	for _, doc := range docs {
		var rec followRecord
		if err := doc.DataTo(&rec); err != nil {
			return nil, fmt.Errorf("read followed series %s: %w", doc.Ref.ID, err)
		}
		out = append(out, FollowedSeries(rec))
	}
	slices.SortFunc(out, newestFollowed)
	return out, nil
}

// AlertCheckpoints implements Store: the alertCheckpoints map of the user's
// document.
func (f *Firestore) AlertCheckpoints(ctx context.Context, uid string) (AlertCheckpoints, error) {
	snap, err := f.userDoc(uid).Get(ctx)
	if notFound(err) {
		return AlertCheckpoints{}, nil
	}
	if err != nil {
		return AlertCheckpoints{}, fmt.Errorf("read alert checkpoints: %w", err)
	}
	raw, _ := snap.Data()["alertCheckpoints"].(map[string]any)
	c := AlertCheckpoints{Feeds: map[string]time.Time{}, Known: map[string][]int{}, Begun: map[string]BegunLook{}}
	c.Library, _ = raw["library"].(string)
	feeds, _ := raw["feeds"].(map[string]any)
	for feed, v := range feeds {
		if at, ok := v.(time.Time); ok {
			c.Feeds[feed] = at
		}
	}
	known, _ := raw["known"].(map[string]any)
	for feed, v := range known {
		if ids := intList(v); len(ids) > 0 {
			c.Known[feed] = ids
		}
	}
	begun, _ := raw["begun"].(map[string]any)
	for feed, v := range begun {
		look, _ := v.(map[string]any)
		newest, _ := look["newest"].(time.Time)
		if pages, _ := look["pages"].(int64); pages > 0 {
			id, _ := look["id"].(string)
			c.Begun[feed] = BegunLook{ID: id, Newest: newest, Pages: int(pages), Known: intList(look["known"])}
		}
	}
	return c, nil
}

// intList is a document's list of numbers; nil when v is none.
func intList(v any) []int {
	list, _ := v.([]any)
	var out []int
	for _, n := range list {
		if n, ok := n.(int64); ok {
			out = append(out, int(n))
		}
	}
	return out
}

// SaveAlertCheckpoints implements Store.
func (f *Firestore) SaveAlertCheckpoints(ctx context.Context, uid string, c AlertCheckpoints) error {
	feeds := make(map[string]any, len(c.Feeds))
	for feed, at := range c.Feeds {
		feeds[feed] = at.UTC()
	}
	begun := make(map[string]any, len(c.Begun))
	for feed, look := range c.Begun {
		begun[feed] = map[string]any{"id": look.ID, "newest": look.Newest.UTC(), "pages": look.Pages, "known": look.Known}
	}
	// Merging on the field replaces it whole, dropping feeds no longer kept.
	data := map[string]any{"alertCheckpoints": map[string]any{"library": c.Library, "feeds": feeds, "known": c.Known, "begun": begun}}
	if err := f.accountSet(ctx, uid, f.userDoc(uid), data, firestore.Merge([]string{"alertCheckpoints"})); err != nil {
		return fmt.Errorf("save alert checkpoints: %w", err)
	}
	return nil
}

// feedbackRecord is a users/{uid}/feedback/{feedbackKey} document.
type feedbackRecord struct {
	Feedback string    `firestore:"feedback"`
	Kind     string    `firestore:"kind"`
	TMDBID   int       `firestore:"tmdbId"`
	Title    string    `firestore:"title"`
	At       time.Time `firestore:"at"`
}

func (f *Firestore) feedback(uid string) *firestore.CollectionRef {
	return f.userDoc(uid).Collection("feedback")
}

// SetFeedback implements Store, with a new library stamp in the same
// transaction: recommendations worked out before must be again.
func (f *Firestore) SetFeedback(ctx context.Context, uid string, fb Feedback, ref TitleRef, on bool) error {
	key, err := feedbackKey(fb, ref)
	if err != nil {
		return err
	}
	doc := f.feedback(uid).Doc(key)
	err = f.changeLibrary(ctx, uid, func(tx *firestore.Transaction) error {
		if !on {
			return tx.Delete(doc)
		}
		return tx.Set(doc, feedbackRecord{string(fb), ref.Kind, ref.TMDBID, ref.Title, f.opts.now().UTC()})
	})
	if err != nil {
		return fmt.Errorf("save recommendation feedback: %w", err)
	}
	return nil
}

// FeedbackOn implements Store. Filtering by feedback alone needs only its
// single-field index; the order is made here.
func (f *Firestore) FeedbackOn(ctx context.Context, uid string, fb Feedback) ([]TitleRef, error) {
	docs, err := f.feedback(uid).Where("feedback", "==", string(fb)).Documents(ctx).GetAll()
	if err != nil {
		return nil, fmt.Errorf("read recommendation feedback: %w", err)
	}
	entries := map[string]feedbackEntry{}
	for _, doc := range docs {
		var rec feedbackRecord
		if err := doc.DataTo(&rec); err != nil {
			return nil, fmt.Errorf("read recommendation feedback %s: %w", doc.Ref.ID, err)
		}
		entries[doc.Ref.ID] = feedbackEntry{Feedback(rec.Feedback), TitleRef{rec.Kind, rec.TMDBID, rec.Title, rec.At}}
	}
	return feedbackOn(entries, fb), nil
}

// ResetFeedback implements Store.
func (f *Firestore) ResetFeedback(ctx context.Context, uid string) error {
	docs, err := f.feedback(uid).DocumentRefs(ctx).GetAll()
	if err != nil {
		return fmt.Errorf("read recommendation feedback: %w", err)
	}
	err = f.changeLibrary(ctx, uid, func(tx *firestore.Transaction) error {
		for _, doc := range docs {
			if err := tx.Delete(doc); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("reset recommendation feedback: %w", err)
	}
	return nil
}

// followRecord is a users/{uid}/follows/{tvID} document.

// Follow implements Store.

// Following implements Store.

// FollowedSeries implements Store.

func (f *Firestore) Reviews(ctx context.Context, uid string) ([]Review, error) {
	docs, err := f.reviews(uid).Documents(ctx).GetAll()
	if err != nil {
		return nil, fmt.Errorf("read reviews: %w", err)
	}
	out := make([]Review, 0, len(docs))
	for _, doc := range docs {
		var rec reviewRecord
		if err := doc.DataTo(&rec); err != nil {
			return nil, fmt.Errorf("read review %s: %w", doc.Ref.ID, err)
		}
		out = append(out, Review(rec))
	}
	return out, nil
}
func (f *Firestore) MuteAlerts(ctx context.Context, uid string, t MutedTitle, on bool) error {
	if t.TMDBID <= 0 {
		return fmt.Errorf("mute alerts: no movie")
	}
	var entry any = firestore.Delete
	if on {
		entry = map[string]any{"title": t.Title, "at": f.opts.now().UTC()}
	}
	data := map[string]any{"mutedAlerts": map[string]any{strconv.Itoa(t.TMDBID): entry}}
	if err := f.accountSet(ctx, uid, f.userDoc(uid), data, firestore.MergeAll); err != nil {
		return fmt.Errorf("mute alerts: %w", err)
	}
	return nil
}

func (f *Firestore) MutedAlerts(ctx context.Context, uid string) ([]MutedTitle, error) {
	snap, err := f.userDoc(uid).Get(ctx)
	if notFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read muted alerts: %w", err)
	}
	raw, _ := snap.Data()["mutedAlerts"].(map[string]any)
	out := make([]MutedTitle, 0, len(raw))
	for key, v := range raw {
		id, err := strconv.Atoi(key)
		entry, ok := v.(map[string]any)
		if err != nil || !ok {
			continue
		}
		t := MutedTitle{TMDBID: id}
		t.Title, _ = entry["title"].(string)
		t.At, _ = entry["at"].(time.Time)
		out = append(out, t)
	}
	slices.SortFunc(out, newestMuted)
	return out, nil
}

func (f *Firestore) SetAlertFeed(ctx context.Context, uid, feed string, on bool) error {
	if feed == "" {
		return errors.New("alert feed: none named")
	}
	choice := map[string]any{"off": true}
	if on {
		choice = map[string]any{"off": false, "on": f.opts.now().UTC()}
	}
	// Merging on the feed's field replaces its choice whole.
	data := map[string]any{"alertFeeds": map[string]any{feed: choice}}
	if err := f.accountSet(ctx, uid, f.userDoc(uid), data, firestore.Merge([]string{"alertFeeds", feed})); err != nil {
		return fmt.Errorf("set alert feed: %w", err)
	}
	return nil
}

func (f *Firestore) AlertFeeds(ctx context.Context, uid string) (map[string]AlertFeed, error) {
	snap, err := f.userDoc(uid).Get(ctx)
	if notFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read alert feeds: %w", err)
	}
	raw, _ := snap.Data()["alertFeeds"].(map[string]any)
	out := make(map[string]AlertFeed, len(raw))
	for feed, v := range raw {
		entry, _ := v.(map[string]any)
		var c AlertFeed
		c.Off, _ = entry["off"].(bool)
		c.On, _ = entry["on"].(time.Time)
		out[feed] = c
	}
	return out, nil
}
