package web

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/lieranderl/moviestracker-app/internal/handlers"
	"github.com/lieranderl/moviestracker-app/internal/i18n"
	"github.com/lieranderl/moviestracker-app/internal/store"
)

const (
	sessionCookie = "mt_session"
	sessionTTL    = 30 * 24 * time.Hour
	// storeTimeout bounds each call to the user store, so a slow Firestore
	// cannot hold a page (the server itself has no write timeout).
	storeTimeout = 5 * time.Second
)

// User is a visitor signed in with Google.
type User struct {
	ID    string `json:"sub"` // Google's stable account ID
	Email string `json:"email"`
	Name  string `json:"name"`
	// Picture is the account's profile image, an HTTPS URL, or "".
	Picture string `json:"picture,omitempty"`
}

// session is what the session cookie carries, signed.
type session struct {
	User
	Expires int64 `json:"exp"`
	// Issued is when the user signed in (Unix seconds): a session issued
	// before their account was deleted has ended.
	Issued      int64 `json:"iat"`
	IssuedNanos int64 `json:"iatN,omitempty"`
}

// issuedAt reads precise issuance for new cookies and seconds for old cookies.
func (s session) issuedAt() time.Time {
	if s.IssuedNanos != 0 {
		return time.Unix(0, s.IssuedNanos)
	}
	return time.Unix(s.Issued, 0)
}

// currentUser is the visitor's user when they are signed in: a session
// cookie this app signed that has not expired, issued after the account
// was last deleted.
func (a *app) signedSession(r *http.Request) (session, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil || len(a.cfg.SessionKey) < 32 {
		return session{}, false
	}
	var s session
	if err := a.signer.open(c.Value, &s); err != nil || s.ID == "" || a.now().Unix() >= s.Expires {
		return session{}, false
	}
	return s, true
}

type checkedSessionKey struct{}
type checkedSession struct {
	session session
	valid   bool
	// unread: the cookie is good, but the store did not say whether the
	// account was deleted since. Nobody is signed in then.
	unread bool
}

func (a *app) authenticateSession(r *http.Request) checkedSession {
	s, ok := a.signedSession(r)
	if !ok {
		return checkedSession{}
	}
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	deleted, err := a.cfg.Store.AccountDeletedAt(ctx, s.ID)
	if err != nil {
		slog.Warn("checking account revocation failed", "error", handlers.LogError(err))
		return checkedSession{unread: true}
	}
	if !deleted.IsZero() && !s.issuedAt().After(deleted) {
		return checkedSession{}
	}
	return checkedSession{session: s, valid: true}
}

// sessionContext checks revocation once per request, never across requests or
// instances. Store writes use the same session in their atomic deletion fence.
func (a *app) sessionContext(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/static/") || r.URL.Path == "/healthz" || r.URL.Path == "/readyz" {
			next.ServeHTTP(w, r)
			return
		}
		checked := a.authenticateSession(r)
		ctx := context.WithValue(r.Context(), checkedSessionKey{}, checked)
		if checked.valid {
			ctx = store.WithAccountSession(ctx, checked.session.ID, checked.session.issuedAt())
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// checked is r's session as sessionContext checked it.
func (a *app) checked(r *http.Request) checkedSession {
	if checked, ok := r.Context().Value(checkedSessionKey{}).(checkedSession); ok {
		return checked
	}
	return a.authenticateSession(r)
}

func (a *app) currentUser(r *http.Request) (User, bool) {
	checked := a.checked(r)
	return checked.session.User, checked.valid
}

// handleSignInCallback is where Google sends the visitor back: the code is
// traded for an ID token of a verified Google account, which signs them in.
func (a *app) handleSignInCallback(w http.ResponseWriter, r *http.Request) {
	if !a.signInReady() {
		http.Error(w, i18n.T(r.Context(), "Sign-in is not set up."), http.StatusServiceUnavailable)
		return
	}
	// The attempt is used once, whatever comes of it.
	http.SetCookie(w, a.cookie(signInCookie, "", signInPath, -1))
	if r.URL.Query().Has("error") { // the visitor cancelled at Google
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	c, err := r.Cookie(signInCookie)
	var at attempt
	if err != nil || a.signer.open(c.Value, &at) != nil || a.now().Unix() >= at.Expires ||
		subtle.ConstantTimeCompare([]byte(at.State), []byte(r.URL.Query().Get("state"))) != 1 {
		http.Error(w, i18n.T(r.Context(), "This sign-in has expired or was not started here. Please sign in again."), http.StatusBadRequest)
		return
	}
	tok, err := a.oauth().Exchange(r.Context(), r.URL.Query().Get("code"), oauth2.VerifierOption(at.Verifier))
	if err != nil {
		slog.Warn("google sign-in: code exchange failed", "error", err)
		http.Error(w, i18n.T(r.Context(), "Google did not confirm the sign-in. Please sign in again."), http.StatusBadGateway)
		return
	}
	raw, _ := tok.Extra("id_token").(string)
	user, err := a.userFromIDToken(raw)
	if err != nil {
		slog.Warn("google sign-in: ID token refused", "error", err)
		http.Error(w, i18n.T(r.Context(), "This Google account cannot sign in here."), http.StatusForbidden)
		return
	}
	// Finish a previously requested deletion before issuing a fresh session.
	{
		ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
		pending, err := a.cfg.Store.AccountDeletionPending(ctx, user.ID)
		if err == nil && pending {
			err = a.cfg.Store.DeleteAccount(store.ResumeAccountDeletion(ctx), user.ID)
		}
		cancel()
		if err != nil {
			slog.Warn("completing account deletion before sign-in failed", "error", handlers.LogError(err))
			msg := i18n.T(r.Context(), "Your data could not be read right now. Please try again in a moment.")
			if pending {
				msg = i18n.T(r.Context(), "Your account could not be deleted completely. Please try again: what is left is deleted then.")
			}
			http.Error(w, msg, http.StatusServiceUnavailable)
			return
		}
	}
	issued := a.now()
	{
		ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
		deleted, err := a.cfg.Store.AccountDeletedAt(ctx, user.ID)
		cancel()
		if err != nil {
			slog.Warn("checking when an account was deleted failed", "error", handlers.LogError(err))
			http.Error(w, i18n.T(r.Context(), "Your data could not be read right now. Please try again in a moment."), http.StatusServiceUnavailable)
			return
		}
		if !issued.After(deleted) {
			issued = deleted.Add(time.Nanosecond)
		}
	}
	sealed, err := a.signer.seal(session{User: user, Expires: issued.Add(sessionTTL).Unix(), Issued: issued.Unix(), IssuedNanos: issued.UnixNano()})
	if err != nil {
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, a.cookie(sessionCookie, sealed, "/", sessionTTL))
	// The language they picked before, on any browser.
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	if prefs, err := a.cfg.Store.Preferences(ctx, user.ID); err != nil {
		slog.Warn("reading a user's preferences failed", "error", err)
	} else if lang, ok := i18n.Parse(prefs.Language); ok {
		handlers.RememberLanguage(w, lang, a.secure())
	}
	http.Redirect(w, r, handlers.BackTo(at.Next), http.StatusSeeOther) // #nosec G710 -- BackTo keeps only a path on this server
}

// idClaims are the ID token claims the web app reads.
type idClaims struct {
	Issuer        string          `json:"iss"`
	Audience      json.RawMessage `json:"aud"` // a string or a list of them
	Subject       string          `json:"sub"`
	Email         string          `json:"email"`
	EmailVerified any             `json:"email_verified"` // true, or "true" in older tokens
	Name          string          `json:"name"`
	Picture       string          `json:"picture"`
	Expires       int64           `json:"exp"`
}

// userFromIDToken is the user an ID token names. The token came straight
// from Google's token endpoint over TLS, which authenticates it (OpenID
// Connect Core 1.0, 3.1.3.7, rule 6), so its signature is not checked; its
// issuer, audience and expiry are, and the email must be verified.
func (a *app) userFromIDToken(raw string) (User, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return User{}, errors.New("not a JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return User{}, fmt.Errorf("decode claims: %w", err)
	}
	var c idClaims
	if err := json.Unmarshal(payload, &c); err != nil {
		return User{}, fmt.Errorf("read claims: %w", err)
	}
	switch {
	case c.Issuer != "https://accounts.google.com" && c.Issuer != "accounts.google.com":
		return User{}, fmt.Errorf("issuer %q is not Google", c.Issuer)
	case !audienceHas(c.Audience, a.cfg.Google.ClientID):
		return User{}, errors.New("token is for another client")
	case a.now().Unix() >= c.Expires:
		return User{}, errors.New("token expired")
	case c.Subject == "":
		return User{}, errors.New("no account ID")
	case c.Email == "" || (c.EmailVerified != true && c.EmailVerified != "true"):
		return User{}, errors.New("email not verified")
	}
	return User{ID: c.Subject, Email: c.Email, Name: c.Name, Picture: httpsURL(c.Picture)}, nil
}

// httpsURL is raw when it is an absolute HTTPS URL, else "".
func httpsURL(raw string) string {
	if u, err := url.Parse(raw); err != nil || u.Scheme != "https" || u.Host == "" {
		return ""
	}
	return raw
}

func audienceHas(aud json.RawMessage, clientID string) bool {
	var one string
	if json.Unmarshal(aud, &one) == nil {
		return one == clientID
	}
	var many []string
	if json.Unmarshal(aud, &many) == nil {
		for _, a := range many {
			if a == clientID {
				return true
			}
		}
	}
	return false
}

// userID is the signed-in user's Google account ID, by which their data is
// kept.
func (a *app) userID(r *http.Request) (string, bool) {
	user, ok := a.currentUser(r)
	return user.ID, ok
}
