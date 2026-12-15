package handlers

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/config"
	"github.com/lieranderl/moviestracker-app/internal/streamlink"
	"github.com/lieranderl/moviestracker-app/internal/torrents"
	"github.com/lieranderl/moviestracker-app/internal/views"
)

// shareLinkTTL is how long a link given to an external player keeps working.
const shareLinkTTL = 7 * 24 * time.Hour

// linkSigner returns the signer of share links, creating the secret on first
// use. Links made while TorrServer was the engine name its file numbers,
// which seedpipe's differ from: the secret they were signed with is
// replaced once, so they stop working rather than play another file.
func linkSigner(store *config.Store) (*streamlink.Signer, error) {
	st := store.State()
	secret := st.LinkSecret
	if secret == "" || !st.SeedpipeLinks && store.Legacy().TorrServer {
		b := make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			return nil, fmt.Errorf("generate link secret: %w", err)
		}
		err := store.Update(func(st *config.State) error {
			if st.LinkSecret == secret {
				st.LinkSecret = hex.EncodeToString(b)
			}
			st.SeedpipeLinks = true
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("save link secret: %w", err)
		}
		secret = store.State().LinkSecret
	}
	raw, err := hex.DecodeString(secret)
	if err != nil {
		return nil, fmt.Errorf("link secret is not hex: %w", err)
	}
	return streamlink.NewSigner(raw, shareLinkTTL), nil
}

// shareLink is the signed path an external player opens for one file.
func (s *Server) shareLink(hash string, f torrents.File) string {
	return "/s/" + s.links.Load().Token(hash, f.Number) + "/" + url.PathEscape(torrents.StreamFileName(hash, f))
}

// streamLinks gives views the share link of each file. seedpipe's HLS is a
// session the player drives, so it has no HLS link to share.
func (s *Server) streamLinks() views.StreamLinks {
	return views.StreamLinks{Direct: s.shareLink, HLS: func(string, torrents.File) string { return "" }, Page: s.titlePages()}
}

// engineLabel is how pages name the engine in use. Its address stays in
// Settings → Sources: pages and links never reveal it.
func (s *Server) engineLabel() string {
	if s.seedpipeManaged() {
		return "Run by Moviestracker"
	}
	return "Your seedpipe"
}

// sharedViewer names who plays through a shared link: no account.
const sharedViewer = "Shared link"

// handleShareLink streams what a signed link grants to anyone holding it:
// /s/<token>/<file name> plays the file. Nothing else of the engine is
// reachable.
func (s *Server) handleShareLink(w http.ResponseWriter, r *http.Request) {
	token, rest, _ := strings.Cut(r.PathValue("rest"), "/")
	grant, err := s.links.Load().Verify(token)
	if err != nil {
		status := http.StatusNotFound
		if errors.Is(err, streamlink.ErrExpired) {
			status = http.StatusGone
		}
		http.Error(w, "This link is not valid (any more). Get a new one from Moviestracker.", status)
		return
	}
	if strings.HasPrefix(rest, "hls/") {
		http.NotFound(w, r) // TorrServer's GStreamer HLS: seedpipe's has no links
		return
	}
	play := s.playRequest(r, sharedViewer)
	play.Hash, play.File = grant.Hash, grant.File
	s.proxyStream(w, r, grant.Hash, grant.File, &play, nil)
}
