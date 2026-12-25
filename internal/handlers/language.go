package handlers

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/lieranderl/moviestracker-app/internal/i18n"
)

// langCookieName keeps the interface language a browser chose.
const langCookieName = "mt_lang"

// requestLang is the language a request's pages are in: the one its browser
// chose, else the one it prefers.
func requestLang(r *http.Request) i18n.Lang {
	if c, err := r.Cookie(langCookieName); err == nil {
		if lang, ok := i18n.Parse(c.Value); ok {
			return lang
		}
	}
	return i18n.Negotiate(r.Header.Get("Accept-Language"))
}

// Language puts the request's language in its context, for pages and TMDB.
// The cloud web app (internal/web) uses it too.
func Language(next http.Handler) http.Handler { return language(next) }

// language puts the request's language in its context, for pages and TMDB.
func language(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(i18n.WithLang(r.Context(), requestLang(r))))
	})
}

// handleLanguage remembers the language a visitor picked and takes them
// back to the page they picked it on.
func (s *Server) handleLanguage(w http.ResponseWriter, r *http.Request) {
	SetLanguage(s.secureCookies, nil)(w, r)
}

// SetLanguage handles POST /api/language: it remembers the language a
// visitor picked (secure: the cookie only travels over HTTPS), tells picked
// when it is not nil, and takes them back to the page they picked it on.
func SetLanguage(secure bool, picked func(*http.Request, i18n.Lang)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
		lang, ok := i18n.Parse(r.PostFormValue("lang"))
		if !ok {
			http.Error(w, i18n.T(r.Context(), "There is no such language."), http.StatusBadRequest)
			return
		}
		RememberLanguage(w, lang, secure)
		if picked != nil {
			picked(r, lang)
		}
		http.Redirect(w, r, BackTo(r.Referer()), http.StatusSeeOther) // #nosec G710 -- BackTo keeps only a path on this server
	}
}

// RememberLanguage keeps lang as the browser's interface language, in the
// cookie the language middleware reads.
func RememberLanguage(w http.ResponseWriter, lang i18n.Lang, secure bool) {
	cookie := &http.Cookie{
		Name:     langCookieName,
		Value:    string(lang),
		Path:     "/",
		MaxAge:   consentMaxAge,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	}
	cookie.Secure = secure
	http.SetCookie(w, cookie)
}

// BackTo is the path of the page an address names, to send a visitor back
// to, or "/" when it names none of ours. The host is not checked but dropped,
// so whoever wrote the address, it never leads to another site.
func BackTo(address string) string {
	u, err := url.Parse(address)
	if err != nil || !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") || strings.HasPrefix(u.Path, "/\\") || strings.HasPrefix(u.Path, "/api/") {
		return "/"
	}
	back := &url.URL{Path: u.Path, RawQuery: u.RawQuery}
	return back.String()
}
