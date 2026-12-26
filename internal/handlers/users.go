package handlers

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/lieranderl/moviestracker-app/internal/auth"
	"github.com/lieranderl/moviestracker-app/internal/config"
	"github.com/lieranderl/moviestracker-app/internal/i18n"
	"github.com/lieranderl/moviestracker-app/internal/store"
	"github.com/lieranderl/moviestracker-app/internal/views"

	"github.com/starfederation/datastar-go/datastar"
)

// usersView lists the accounts for the Users settings page.
func (s *Server) usersView(ctx context.Context, me *auth.User) views.UsersView {
	v := views.UsersView{Me: me.Username}
	for _, a := range s.accounts.List() {
		v.Accounts = append(v.Accounts, views.UserRow{
			Username: a.Username, Name: a.Name, Admin: a.Role == config.RoleAdmin,
			Created: i18n.Date(ctx, a.CreatedAt), Known: !a.CreatedAt.IsZero(),
		})
	}
	return v
}

// patchUsers answers a Users action with the refreshed page section.
func (s *Server) patchUsers(w http.ResponseWriter, r *http.Request, me *auth.User, st views.SourceStatus, signals map[string]any) {
	patchSource(w, r, views.UsersSection(s.usersView(r.Context(), me), st, views.SourceStatus{}), signals)
}

// patchAddUser is patchUsers for the "Add an account" form, which says st
// beside its button: the top of the section may be off the screen.
func (s *Server) patchAddUser(w http.ResponseWriter, r *http.Request, me *auth.User, st views.SourceStatus, signals map[string]any) {
	patchSource(w, r, views.UsersSection(s.usersView(r.Context(), me), views.SourceStatus{}, st), signals)
}

// accountProblem says what went wrong with an account change, in words.
func accountProblem(ctx context.Context, err error) views.SourceStatus {
	switch {
	case errors.Is(err, auth.ErrAccountExists), errors.Is(err, auth.ErrInvalidAccount), errors.Is(err, auth.ErrPasswordTooLong),
		errors.Is(err, auth.ErrInvalidRole), errors.Is(err, auth.ErrLastAdmin), errors.Is(err, auth.ErrNoAccount):
		msg := []rune(i18n.T(ctx, err.Error()))
		return failed("%s.", strings.ToUpper(string(msg[:1]))+string(msg[1:]))
	}
	return failed(saveFailed)
}

// libraryFile is one of the data directory's files with what each account
// saved: its name there, and how to delete an account's part of it.
type libraryFile struct {
	name   string
	forget func(ctx context.Context, username string) error
}

// forgetAccount deletes everything the library files keep for username: its
// lists, history, ratings, notes and filters.
func (s *Server) forgetAccount(ctx context.Context, username string) error {
	var errs []error
	for _, f := range s.libraryFiles {
		errs = append(errs, f.forget(ctx, username))
	}
	return errors.Join(errs...)
}

// clearLeftovers empties the library files for username, which has no account
// yet, so a new one never sees what an earlier one saved. That may be all that
// is left of an account lost with the settings file, so it is put aside first:
// keptIn is the file it is in then, "" when there was nothing.
func (s *Server) clearLeftovers(ctx context.Context, username string) (keptIn string, err error) {
	names := make([]string, len(s.libraryFiles))
	for i, f := range s.libraryFiles {
		names[i] = f.name
	}
	path, err := store.PutLeftoversAside(s.store.Dir(), username, names)
	if err != nil {
		return "", err
	}
	if path != "" {
		slog.Warn("a new account's username had a library already; it was put aside, and the account starts empty", "username", logValue(username), "kept_as", logValue(path))
		keptIn = filepath.Base(path)
	}
	return keptIn, s.forgetAccount(ctx, username)
}

// notAdded says why an account could not be added, and where the library that
// was under its username is by now: keptIn, "" when there was none.
func notAdded(ctx context.Context, err error, keptIn string) views.SourceStatus {
	if keptIn == "" {
		return accountProblem(ctx, err)
	}
	return failed("The account could not be added: check that the data directory is writable. What was saved under this username before is kept in %s there.", keptIn)
}

// handleCreateUser adds an account from the "Add an account" form.
func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	s.accountData.Lock()
	defer s.accountData.Unlock()
	me := s.adminAPI(w, r)
	if me == nil {
		return
	}
	var sig struct {
		Username string `json:"newUsername"`
		Name     string `json:"newName"`
		Password string `json:"newPassword"`
		Role     string `json:"newRole"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	if err := datastar.ReadSignals(r, &sig); err != nil {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	// An account that is refused leaves the library under its username alone.
	if err := auth.CheckAccount(sig.Username, sig.Password, sig.Role); err != nil {
		s.patchAddUser(w, r, me, accountProblem(r.Context(), err), map[string]any{"newPassword": ""})
		return
	}
	name := strings.ToLower(strings.TrimSpace(sig.Username))
	var keptIn string
	if s.accounts.Lookup(name) == nil {
		var err error
		if keptIn, err = s.clearLeftovers(r.Context(), name); err != nil {
			slog.Error("clearing the library under a new account's username failed", "username", logValue(name), "error", logError(err))
			s.patchAddUser(w, r, me, notAdded(r.Context(), err, keptIn), nil)
			return
		}
	}
	if err := s.accounts.Create(sig.Username, sig.Name, sig.Password, sig.Role); err != nil {
		s.patchAddUser(w, r, me, notAdded(r.Context(), err, keptIn), map[string]any{"newPassword": ""})
		return
	}
	st := succeeded("%s can sign in now as %s.", accountName(s.accounts, name), name)
	if keptIn != "" {
		st = succeeded("%s can sign in now as %s. What was saved under this username before is kept in %s in the data directory; the new account starts empty.", accountName(s.accounts, name), name, keptIn)
	}
	s.patchAddUser(w, r, me, st,
		map[string]any{"newUsername": "", "newName": "", "newPassword": "", "newRole": config.RoleViewer})
}

func accountName(accounts *auth.Accounts, username string) string {
	if u := accounts.Lookup(username); u != nil {
		return u.Name
	}
	return username
}

// handleUserAction resets a password, changes a role or deletes an account.
// Administrators cannot demote or delete themselves: another one has to, so
// nobody locks themselves out by accident.
func (s *Server) handleUserAction(w http.ResponseWriter, r *http.Request) {
	s.accountData.Lock()
	defer s.accountData.Unlock()
	me := s.adminAPI(w, r)
	if me == nil {
		return
	}
	username := strings.ToLower(r.PathValue("username"))
	action := r.PathValue("action")
	if role := r.PathValue("role"); role != "" {
		if username == me.Username {
			s.patchUsers(w, r, me, failed("You cannot change the role of your own account; another administrator can."), nil)
			return
		}
		if err := s.accounts.SetRole(username, role); err != nil {
			s.patchUsers(w, r, me, accountProblem(r.Context(), err), nil)
			return
		}
		st := succeeded("%s is a viewer now.", accountName(s.accounts, username))
		if role == config.RoleAdmin {
			st = succeeded("%s is an administrator now.", accountName(s.accounts, username))
		}
		s.patchUsers(w, r, me, st, nil)
		return
	}

	switch action {
	case "password":
		var sig struct {
			Password string `json:"resetPassword"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
		if err := datastar.ReadSignals(r, &sig); err != nil {
			http.Error(w, "Bad Request", http.StatusBadRequest)
			return
		}
		if err := s.accounts.SetPassword(username, sig.Password); err != nil {
			// The dialog is still open over the page, so it says why itself.
			why := accountProblem(r.Context(), err)
			s.patchUsers(w, r, me, views.SourceStatus{},
				map[string]any{"resetPassword": "", "resetError": i18n.Tf(r.Context(), why.Message, why.Args...)})
			return
		}
		st := succeeded("New password saved; %s is signed out everywhere.", accountName(s.accounts, username))
		if username == me.Username {
			st = succeeded("New password saved for %s; your other browsers are signed out.", accountName(s.accounts, username))
			if cookie, err := r.Cookie(auth.SessionCookieName); err == nil {
				s.sessions.EndOtherSessionsOf(username, cookie.Value)
			}
		} else {
			s.sessions.EndSessionsOf(username)
		}
		s.patchUsers(w, r, me, st,
			map[string]any{"resetPassword": "", "resetOpen": false})
	case "delete":
		if username == me.Username {
			s.patchUsers(w, r, me, failed("You cannot delete your own account; another administrator can."), nil)
			return
		}
		// A library without its account may be all that is left of it: stay
		// away from it.
		if s.accounts.Lookup(username) == nil {
			s.patchUsers(w, r, me, accountProblem(r.Context(), auth.ErrNoAccount), nil)
			return
		}
		name := accountName(s.accounts, username)
		// The library goes first: while some of it cannot be deleted, the
		// account stays in the list, to try again.
		if err := s.forgetAccount(r.Context(), username); err != nil {
			slog.Error("deleting an account's library failed", "username", logValue(username), "error", logError(err))
			s.patchUsers(w, r, me, accountProblem(r.Context(), err), nil)
			return
		}
		if err := s.accounts.Delete(username); err != nil {
			s.patchUsers(w, r, me, accountProblem(r.Context(), err), nil)
			return
		}
		s.sessions.EndSessionsOf(username)
		// A request that was still running may have saved something since. The
		// account is gone by now, so there is nothing to try again.
		if err := s.forgetAccount(r.Context(), username); err != nil {
			slog.Error("deleting what a deleted account saved last failed", "username", logValue(username), "error", logError(err))
		}
		s.patchUsers(w, r, me, succeeded("%s's account is deleted.", name), nil)
	default:
		http.NotFound(w, r)
	}
}
