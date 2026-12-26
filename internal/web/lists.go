package web

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/lieranderl/moviestracker-app/internal/i18n"
	"github.com/lieranderl/moviestracker-app/internal/releases"
	"github.com/lieranderl/moviestracker-app/internal/tmdb"
)

// feedTTL is how long a page of a release feed is kept: the backend adds
// releases a few times a day, and every home page shows three feeds.
const feedTTL = 5 * time.Minute

// deepTTL is how long the pages past a feed's newest are kept for the look
// for alerts. On a day with more releases than a page holds every look reads
// them, and the backend charges for each release it skips to get there.
const deepTTL = 30 * time.Minute

// releaseLists is TMDB's details with the backend's release feeds among its
// lists, so the catalog's rows and browse pages show them like TMDB's.
type releaseLists struct {
	tmdb.DetailsProvider
	feeds *cachedFeeds
}

// Title preserves optional lightweight naming through the release-feed adapter.
func (l releaseLists) Title(ctx context.Context, kind string, id int) (tmdb.MediaItem, error) {
	if names, ok := l.DetailsProvider.(tmdb.TitleProvider); ok {
		return names.Title(ctx, kind, id)
	}
	return tmdb.MediaItem{}, errors.New("title naming is not available")
}

// List implements tmdb.DetailsProvider.
func (l releaseLists) List(ctx context.Context, list tmdb.List) ([]tmdb.MediaItem, error) {
	if feed, ok := releases.FeedOf(list); ok {
		p, err := l.feeds.Page(ctx, feed, 1)
		return p.Items, err
	}
	return l.DetailsProvider.List(ctx, list)
}

// ListPage implements tmdb.DetailsProvider.
func (l releaseLists) ListPage(ctx context.Context, list tmdb.List, page int) (tmdb.Page, error) {
	if feed, ok := releases.FeedOf(list); ok {
		return l.feeds.Page(ctx, feed, page)
	}
	return l.DetailsProvider.ListPage(ctx, list, page)
}

// cachedFeeds keeps each page of the feeds read, in each language, for
// feedTTL; requests that miss it at once share one read. Failed reads are
// not kept. It holds at most every page of three feeds in two languages and,
// of the deep ones (see deep), those read for the looks going on, all dropped
// after deepTTL, so it needs no other bound.
type cachedFeeds struct {
	src     releases.Source
	posters tmdb.PosterProvider // nil keeps the backend's posters
	now     func() time.Time
	reading singleflight.Group

	mu        sync.Mutex
	pages     map[feedPage]cachedPage
	looked    *cachedFeeds // see deep
	lookAgain time.Time
}

type feedPage struct {
	feed releases.Feed
	page int
	lang i18n.Lang
	look string // the look it was read for alone; "" for everyone
}

type cachedPage struct {
	page    tmdb.Page
	expires time.Time
}

func newCachedFeeds(src releases.Source, posters tmdb.PosterProvider, now func() time.Time) *cachedFeeds {
	return &cachedFeeds{src: src, posters: posters, now: now, pages: map[feedPage]cachedPage{}}
}

// Poster lookups for a feed page run a few at a time, and the page waits
// for them only so long: TMDB's cache fetches apart from the request, so a
// lookup's own deadline would not bound it. A page whose posters did not
// all come is kept only briefly, so the next one shows those the lookups
// still running leave in TMDB's cache.
const (
	posterLookups = 4
	posterWait    = 3 * time.Second
	partialTTL    = 30 * time.Second
)

// posterResult is one release's poster, by its place on the page.
type posterResult struct {
	at     int
	poster string
}

// localizePosters gives a page's releases their posters in ctx's language,
// and says whether every one came. The backend keeps each release's Russian
// poster, as it titles them; a poster TMDB does not give in time stays.
func (c *cachedFeeds) localizePosters(ctx context.Context, p tmdb.Page) (tmdb.Page, bool) {
	if c.posters == nil || i18n.FromContext(ctx) == i18n.Russian || len(p.Items) == 0 {
		return p, true
	}
	results := make(chan posterResult, len(p.Items)) // never blocks a lookup that outlives the wait
	slots := make(chan struct{}, posterLookups)
	for i, it := range p.Items {
		go func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			poster, err := c.posters.MoviePoster(ctx, it.ID)
			if err != nil {
				poster = ""
			}
			results <- posterResult{at: i, poster: poster}
		}()
	}
	items := slices.Clone(p.Items)
	wait := time.NewTimer(posterWait)
	defer wait.Stop()
	for range items {
		select {
		case r := <-results:
			if r.poster != "" {
				items[r.at].PosterPath = r.poster
			}
		case <-wait.C:
			p.Items = items
			return p, false
		case <-ctx.Done():
			p.Items = items
			return p, false
		}
	}
	p.Items = items
	return p, true
}

// deep is the feeds for a look past their newest pages, read page by page
// from the first: each page is kept as long as the look, so none is older
// than the one before it. Looks begun within deepTTL share one, so however
// many users ask, the backend is read once for all of them.
func (c *cachedFeeds) deep() *cachedFeeds {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now := c.now(); c.looked == nil || !now.Before(c.lookAgain) {
		c.looked = newCachedFeeds(c.src, nil, func() time.Time { return now }) // its pages never expire
		c.lookAgain = now.Add(deepTTL)
	}
	return c.looked
}

// Page implements releases.Source.
func (c *cachedFeeds) Page(ctx context.Context, feed releases.Feed, page int) (tmdb.Page, error) {
	return c.page(ctx, feedPage{feed: feed, page: page, lang: i18n.FromContext(ctx)})
}

// pagesOf reads pages for one look alone, by its ID, so none is older than
// the look; "" reads those for everyone.
func (c *cachedFeeds) pagesOf(look string) func(context.Context, releases.Feed, int) (tmdb.Page, error) {
	return func(ctx context.Context, feed releases.Feed, page int) (tmdb.Page, error) {
		return c.page(ctx, feedPage{feed: feed, page: page, lang: i18n.FromContext(ctx), look: look})
	}
}

func (c *cachedFeeds) page(ctx context.Context, key feedPage) (tmdb.Page, error) {
	c.mu.Lock()
	hit, ok := c.pages[key]
	c.mu.Unlock()
	if ok && c.now().Before(hit.expires) {
		return hit.page, nil
	}
	// The shared read is not cut short when the request that started it
	// goes away: the others still wait for it, each as long as it may.
	read := c.reading.DoChan(fmt.Sprint(key), func() (any, error) {
		p, err := c.src.Page(context.WithoutCancel(ctx), key.feed, key.page)
		if err != nil {
			return tmdb.Page{}, err
		}
		p, complete := c.localizePosters(context.WithoutCancel(ctx), p)
		ttl := feedTTL
		if !complete {
			ttl = partialTTL
		}
		c.mu.Lock()
		c.pages[key] = cachedPage{page: p, expires: c.now().Add(ttl)}
		c.mu.Unlock()
		return p, nil
	})
	select {
	case r := <-read:
		if r.Err != nil {
			return tmdb.Page{}, r.Err
		}
		return r.Val.(tmdb.Page), nil
	case <-ctx.Done():
		return tmdb.Page{}, ctx.Err()
	}
}
