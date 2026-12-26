package handlers_test

import (
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lieranderl/moviestracker-app/internal/config"
	"github.com/lieranderl/moviestracker-app/internal/handlers"
	"github.com/lieranderl/moviestracker-app/internal/tmdb"
)

// signedOut reports whether cookie no longer opens a page.
func signedOut(t *testing.T, l *local, cookie *http.Cookie) bool {
	t.Helper()
	rr := l.do(t, httptest.NewRequest(http.MethodGet, "/dashboard", nil), cookie)
	return rr.Code == http.StatusSeeOther && rr.Header().Get("Location") == "/login"
}

func TestOnlyAdministratorsSeeTheUsersPage(t *testing.T) {
	l := newLocal(t, func(st *config.Store) {
		addAccount(t, st, "admin", config.RoleAdmin)
		addAccount(t, st, "anna", config.RoleViewer)
	})
	rr := l.do(t, httptest.NewRequest(http.MethodGet, "/settings/users", nil), l.admin(t))
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "anna") || !strings.Contains(rr.Body.String(), "Add an account") {
		t.Fatalf("admin GET /settings/users = %d, want the account list and the add form:\n%s", rr.Code, rr.Body)
	}
	viewer := l.signIn(t, l.accounts.Lookup("anna"))
	if rr := l.do(t, httptest.NewRequest(http.MethodGet, "/settings/users", nil), viewer); rr.Code != http.StatusForbidden {
		t.Errorf("viewer GET /settings/users = %d, want 403", rr.Code)
	}
	if rr := l.action(t, "/api/settings/users", `{"newUsername":"eve","newPassword":"eve password 1","newRole":"admin"}`, viewer); rr.Code != http.StatusForbidden {
		t.Errorf("viewer adding an account = %d, want 403", rr.Code)
	}
}

func TestAnAdministratorAddsAViewerWhoCanSignInButNotChangeSettings(t *testing.T) {
	l := newLocal(t, withAdmin(t))
	rr := l.action(t, "/api/settings/users", `{"newUsername":"Anna","newName":"Anna K","newPassword":"anna password","newRole":"viewer"}`, l.admin(t))
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "Anna K") || !strings.Contains(rr.Body.String(), "can sign in") {
		t.Fatalf("add account = %d:\n%s", rr.Code, rr.Body)
	}
	anna, err := l.accounts.Authenticate("anna", "anna password")
	if err != nil {
		t.Fatalf("the new account cannot sign in: %v", err)
	}
	if rr := l.do(t, httptest.NewRequest(http.MethodGet, "/settings/sources", nil), l.signIn(t, anna)); rr.Code != http.StatusForbidden {
		t.Errorf("viewer GET /settings/sources = %d, want 403", rr.Code)
	}

	rr = l.action(t, "/api/settings/users", `{"newUsername":"anna","newPassword":"other password","newRole":"viewer"}`, l.admin(t))
	if !strings.Contains(rr.Body.String(), "already exists") {
		t.Errorf("a second anna was not refused:\n%s", rr.Body)
	}
}

func TestAUsernameThatCannotBeIsRefusedWithTheRule(t *testing.T) {
	l := newLocal(t, withAdmin(t))
	admin := l.admin(t)
	for _, username := range []string{"a/b", "a b", "anna@example.com", "", " "} {
		rr := l.action(t, "/api/settings/users", `{"newUsername":"`+username+`","newPassword":"a long password","newRole":"viewer"}`, admin)
		if !strings.Contains(rr.Body.String(), "Username must be letters, digits") {
			t.Errorf("adding %q does not say what a username can be:\n%s", username, rr.Body)
		}
	}
	if n := len(l.accounts.List()); n != 1 {
		t.Errorf("%d accounts, want the administrator's only", n)
	}
}

// The form is far below the accounts on a phone: what became of it is said
// beside its button, and what became of an account above the accounts.
func TestTheAddAccountFormSaysWhatBecameOfItBesideItsButton(t *testing.T) {
	l := newLocal(t, withPeople(t, "anna"))
	admin := l.admin(t)
	const table, form, button = "<table", `data-on:submit="@post('/api/settings/users'`, `<button type="submit"`
	add := func(username string) string {
		return l.action(t, "/api/settings/users", `{"newUsername":"`+username+`","newPassword":"a long password","newRole":"viewer"}`, admin).Body.String()
	}
	for _, c := range []struct{ what, body, message, after, before string }{
		{"a username that is taken", add("anna"), "already exists", form, button},
		{"a username that cannot be", add("an/na"), "alert-error", form, button},
		{"an account added", add("bob"), "can sign in now", form, button},
		{"a role changed", l.action(t, "/api/settings/users/anna/role/admin", `{}`, admin).Body.String(), "is an administrator now", `id="users-section"`, table},
	} {
		at := strings.Index(c.body, c.message)
		if after, before := strings.Index(c.body, c.after), strings.Index(c.body, c.before); after < 0 || at < after || before < at {
			t.Errorf("%s: %q is at %d, want it between %s (%d) and %s (%d):\n%s", c.what, c.message, at, c.after, after, c.before, before, c.body)
		}
		if strings.Count(c.body, c.message) > 1 {
			t.Errorf("%s: %q is said twice", c.what, c.message)
		}
	}
}

func TestAResetPasswordSignsThatPersonOutEverywhere(t *testing.T) {
	l := newLocal(t, func(st *config.Store) {
		addAccount(t, st, "admin", config.RoleAdmin)
		addAccount(t, st, "anna", config.RoleViewer)
	})
	annasPhone := l.signIn(t, l.accounts.Lookup("anna"))
	rr := l.action(t, "/api/settings/users/anna/password", `{"resetPassword":"a brand new password"}`, l.admin(t))
	if !strings.Contains(rr.Body.String(), "New password saved") {
		t.Fatalf("reset password:\n%s", rr.Body)
	}
	if !signedOut(t, l, annasPhone) {
		t.Error("anna's phone is still signed in with the old password")
	}
	if _, err := l.accounts.Authenticate("anna", "a brand new password"); err != nil {
		t.Errorf("the new password does not work: %v", err)
	}
}

// bcrypt takes 72 bytes: 72 Latin letters or 36 Russian ones.
func TestAPasswordThatIsTooLongIsRefusedWithTheReason(t *testing.T) {
	longest, tooLong := strings.Repeat("пароль", 6), strings.Repeat("пароль", 6)+"!"
	const reason = "assword is too long: use at most 72 Latin or 36 Russian letters."

	setup := newLocal(t, nil, withSetupCode("7KQ4-M2XD"))
	first := `{"setupCode":"7KQ4-M2XD","accepted":true,"username":"evgenii","password":"`
	if rr := setup.action(t, "/api/setup", first+tooLong+`"}`, nil); !strings.Contains(rr.Body.String(), "The p"+reason) || !setup.accounts.NeedsSetup() {
		t.Errorf("setup with 73 bytes:\n%s\nwant %q", rr.Body, "The p"+reason)
	}
	if setup.action(t, "/api/setup", first+longest+`"}`, nil); setup.accounts.NeedsSetup() {
		t.Error("setup refused a password of 72 bytes")
	}

	l := newLocal(t, withPeople(t, "anna"))
	admin := l.admin(t)
	for what, rr := range map[string]*httptest.ResponseRecorder{
		"add an account": l.action(t, "/api/settings/users", `{"newUsername":"bob","newPassword":"`+tooLong+`","newRole":"viewer"}`, admin),
		"reset":          l.action(t, "/api/settings/users/anna/password", `{"resetPassword":"`+tooLong+`"}`, admin),
	} {
		if !strings.Contains(rr.Body.String(), "P"+reason) {
			t.Errorf("%s with 73 bytes:\n%s\nwant %q", what, rr.Body, "P"+reason)
		}
	}
	if l.accounts.Lookup("bob") != nil {
		t.Error("bob was added with a password that is too long")
	}
	if rr := l.action(t, "/api/settings/users/anna/password", `{"resetPassword":"`+longest+`"}`, admin); !strings.Contains(rr.Body.String(), "New password saved") {
		t.Errorf("a password of 72 bytes was refused:\n%s", rr.Body)
	}
}

// The dialog stays open over the page when a reset is refused, so the reason
// is said in it, and only there: the page behind it is dimmed.
func TestARefusedResetSaysWhyInItsDialog(t *testing.T) {
	l := newLocal(t, withPeople(t, "anna"))
	admin := l.admin(t)
	page := html.UnescapeString(l.do(t, httptest.NewRequest(http.MethodGet, "/settings/users", nil), admin).Body.String())
	_, dialog, _ := strings.Cut(page, `<dialog id="users-reset-modal"`)
	dialog, _, _ = strings.Cut(dialog, "</dialog>")
	field, reason, save := strings.Index(dialog, `data-bind="resetPassword"`), strings.Index(dialog, `data-text="$resetError"`), strings.Index(dialog, "Save password")
	if field < 0 || reason < field || save < reason {
		t.Errorf("the dialog has its field at %d, the reason at %d and its button at %d, want them in this order:\n%s", field, reason, save, dialog)
	}
	for when, want := range map[string]string{
		"the dialog opens":  `$resetError = ''; $resetOpen = true"`,
		"the dialog closes": `data-on:close="$resetOpen = false; $resetPassword = ''; $resetError = ''"`,
		"it is sent again":  `data-on:submit="$resetError = ''; @post('/api/settings/users/'`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the reason stays when %s: the page lacks %s", when, want)
		}
	}

	for lang, want := range map[string]string{
		"en": "Password is too long: use at most 72 Latin or 36 Russian letters.",
		"ru": "Пароль слишком длинный, можно не более 72 латинских или 36 русских букв.",
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/settings/users/anna/password", strings.NewReader(`{"resetPassword":"`+strings.Repeat("a", 77)+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept-Language", lang)
		body := l.do(t, req, admin).Body.String()
		if !strings.Contains(body, `"resetError":"`+want+`"`) || strings.Count(body, want) != 1 {
			t.Errorf("%s: want %q said once, in the dialog:\n%s", lang, want, body)
		}
		if strings.Contains(body, "resetOpen\":") {
			t.Errorf("%s: a refused reset closes the dialog:\n%s", lang, body)
		}
	}
}

// A new password is often a reaction to a leaked one: whoever used it
// must not stay signed in, but the browser making the change does.
func TestANewPasswordForYourselfSignsOutYourOtherBrowsers(t *testing.T) {
	l := newLocal(t, withAdmin(t))
	laptop, phone := l.admin(t), l.admin(t)
	rr := l.action(t, "/api/settings/users/admin/password", `{"resetPassword":"a brand new password"}`, laptop)
	if !strings.Contains(rr.Body.String(), "other browsers are signed out") {
		t.Fatalf("own password change does not say the other browsers are signed out:\n%s", rr.Body)
	}
	if !signedOut(t, l, phone) {
		t.Error("the phone is still signed in with the old password")
	}
	if signedOut(t, l, laptop) {
		t.Error("the browser that changed the password was signed out")
	}
}

func TestARoleChangeAppliesAtOnce(t *testing.T) {
	l := newLocal(t, func(st *config.Store) {
		addAccount(t, st, "admin", config.RoleAdmin)
		addAccount(t, st, "anna", config.RoleViewer)
	})
	anna := l.signIn(t, l.accounts.Lookup("anna"))
	l.action(t, "/api/settings/users/anna/role/admin", `{}`, l.admin(t))
	if rr := l.do(t, httptest.NewRequest(http.MethodGet, "/settings/users", nil), anna); rr.Code != http.StatusOK {
		t.Errorf("anna after becoming an administrator: GET /settings/users = %d, want 200", rr.Code)
	}
	l.action(t, "/api/settings/users/anna/role/viewer", `{}`, l.admin(t))
	if rr := l.do(t, httptest.NewRequest(http.MethodGet, "/settings/users", nil), anna); rr.Code != http.StatusForbidden {
		t.Errorf("anna back to viewer: GET /settings/users = %d, want 403", rr.Code)
	}
}

func TestDeletingAnAccountSignsItOutButAdministratorsCannotDeleteThemselves(t *testing.T) {
	l := newLocal(t, func(st *config.Store) {
		addAccount(t, st, "admin", config.RoleAdmin)
		addAccount(t, st, "anna", config.RoleViewer)
	})
	anna := l.signIn(t, l.accounts.Lookup("anna"))
	admin := l.admin(t)
	l.action(t, "/api/settings/users/anna/delete", `{}`, admin)
	if l.accounts.Lookup("anna") != nil || !signedOut(t, l, anna) {
		t.Error("anna's account or session survived deletion")
	}

	rr := l.action(t, "/api/settings/users/admin/delete", `{}`, admin)
	if !strings.Contains(rr.Body.String(), "your own account") || l.accounts.Lookup("admin") == nil {
		t.Errorf("an administrator deleted their own account:\n%s", rr.Body)
	}
	rr = l.action(t, "/api/settings/users/admin/role/viewer", `{}`, admin)
	if !strings.Contains(rr.Body.String(), "your own account") || !l.accounts.Lookup("admin").IsAdmin() {
		t.Errorf("an administrator demoted themselves:\n%s", rr.Body)
	}
}

func TestReusingADeletedUsernameDoesNotExposeItsSavedFilters(t *testing.T) {
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"genres":[],"results":[],"total_pages":1}`))
	}))
	t.Cleanup(fake.Close)
	l := newLocal(t, func(st *config.Store) {
		addAccount(t, st, "admin", config.RoleAdmin)
		addAccount(t, st, "anna", config.RoleViewer)
	}, func(cfg *handlers.Config) { cfg.Details = tmdb.NewClient("fixture", tmdb.WithBaseURL(fake.URL)) })
	anna := l.signIn(t, l.accounts.Lookup("anna"))
	admin := l.admin(t)
	saved := l.action(t, "/api/discovery-presets?runtime=90", `{"presetName":"Private Friday"}`, anna)
	if !strings.Contains(saved.Body.String(), "Private Friday") {
		t.Fatal("preset was not saved")
	}
	l.action(t, "/api/settings/users/anna/delete", `{}`, admin)
	l.action(t, "/api/settings/users", `{"newUsername":"anna","newPassword":"new anna password","newRole":"viewer"}`, admin)
	replacement := l.signIn(t, l.accounts.Lookup("anna"))
	got := l.do(t, httptest.NewRequest(http.MethodGet, "/discover", nil), replacement)
	if strings.Contains(got.Body.String(), "Private Friday") {
		t.Error("replacement account inherited deleted user's presets")
	}
	stale := l.action(t, "/api/discovery-presets", `{"presetName":"Stale write"}`, anna)
	if stale.Code == http.StatusOK {
		t.Error("deleted session saved a preset")
	}
}
