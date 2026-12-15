package handlers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/config"
	"github.com/lieranderl/moviestracker-app/internal/i18n"
	"github.com/lieranderl/moviestracker-app/internal/views"

	"github.com/a-h/templ"
	"github.com/starfederation/datastar-go/datastar"
)

// What saving a section of TorrServer's settings costs, in the web app.
const (
	settingsTimeout = 10 * time.Second
	reconnectCost   = "Saving makes TorrServer reconnect (about 2 seconds)."
	gstCost         = "Applied at once to new streams."
	httpsCost       = "TorrServer reads these when it starts with --ssl, so restart it to apply them."
)

func (s *Server) handleSettingsIndex(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/settings/sources", http.StatusSeeOther)
}

// handleSettingsPage serves /settings/{section}: one of seedpipe's sections,
// Users or Security.
func (s *Server) handleSettingsPage(w http.ResponseWriter, r *http.Request) {
	user := s.adminPage(w, r)
	if user == nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), settingsTimeout)
	defer cancel()
	switch id := r.PathValue("section"); id {
	case "security":
		templ.Handler(views.SecurityPage(user, views.SourceStatus{})).ServeHTTP(w, r)
	case "users":
		templ.Handler(views.UsersPage(user, s.usersView(r.Context(), user))).ServeHTTP(w, r)
	default:
		sec, ok := seedpipeSectionByID(id)
		if !ok {
			http.NotFound(w, r)
			return
		}
		templ.Handler(views.SettingsPage(user, s.seedpipeSectionView(ctx, sec))).ServeHTTP(w, r)
	}
}

func sectionView(sec settingsSection, saveURL string) views.SettingsSection {
	v := views.SettingsSection{ID: sec.ID, Title: sec.Title, Icon: sec.Icon, Intro: sec.Intro, SaveURL: saveURL, Values: map[string]any{}}
	for _, f := range sec.Fields {
		field := views.SettingField{Key: f.Key, Label: f.Label, Help: f.Help, Kind: string(f.Kind), Unit: f.Unit, Min: f.Min, Max: f.Max}
		if f.OrZero {
			field.Min = 0
		}
		for _, c := range f.Choices {
			field.Choices = append(field.Choices, views.SettingChoice{Value: fmt.Sprint(c.Value), Label: c.Label})
		}
		v.Fields = append(v.Fields, field)
	}
	return v
}

// outOfRange is a number outside a setting's range.
type outOfRange struct {
	min, max int64
	unit     string
	orZero   bool
}

func (e outOfRange) Error() string {
	if e.orZero {
		return strings.TrimSpace(fmt.Sprintf("must be 0 or between %d and %d %s", e.min, e.max, e.unit))
	}
	return strings.TrimSpace(fmt.Sprintf("must be between %d and %d %s", e.min, e.max, e.unit))
}

// fieldProblem says, in the request's language, why f's value was refused.
func fieldProblem(ctx context.Context, f settingField, err error) views.SourceStatus {
	reason := i18n.T(ctx, err.Error())
	if r, ok := errors.AsType[outOfRange](err); ok {
		format := "must be between %d and %d %s"
		if r.orZero {
			format = "must be 0 or between %d and %d %s"
		}
		reason = strings.TrimSpace(i18n.Tf(ctx, format, r.min, r.max, i18n.T(ctx, r.unit)))
	}
	return failed("%s %s.", i18n.T(ctx, f.Label), reason)
}

// parse turns a posted form value into what TorrServer stores.
func (f settingField) parse(posted any) (any, error) {
	switch f.Kind {
	case kindBool:
		b, ok := posted.(bool)
		if !ok {
			return nil, errors.New("must be on or off")
		}
		return b != f.Invert, nil
	case kindInt:
		var n int64
		switch v := posted.(type) {
		case float64:
			n = int64(v)
		case string:
			parsed, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			if err != nil {
				return nil, errors.New("must be a whole number")
			}
			n = parsed
		default:
			return nil, errors.New("must be a whole number")
		}
		if (n < f.Min || n > f.Max) && (n != 0 || !f.OrZero) {
			return nil, outOfRange{f.Min, f.Max, f.Unit, f.OrZero}
		}
		return n * max(f.Scale, 1), nil
	case kindSelect:
		for _, c := range f.Choices {
			if fmt.Sprint(c.Value) == fmt.Sprint(posted) {
				return c.Value, nil
			}
		}
		return nil, errors.New("is not one of the choices")
	default:
		text, ok := posted.(string)
		if !ok {
			return nil, errors.New("must be text")
		}
		text = strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
		if f.Check != nil {
			if err := f.Check(text); err != nil {
				return nil, err
			}
		}
		return text, nil
	}
}

// readSection reads the posted values of one section, keyed by field.
func readSection(r *http.Request, id string) (map[string]any, error) {
	var sig map[string]map[string]any
	if err := datastar.ReadSignals(r, &sig); err != nil {
		return nil, err
	}
	return sig[id], nil
}

// handleCancelLinks replaces the link secret: every shared link stops working.
func (s *Server) handleCancelLinks(w http.ResponseWriter, r *http.Request) {
	if s.adminAPI(w, r) == nil {
		return
	}
	st := succeeded("All shared links are cancelled. Links copied from now on work.")
	if err := s.store.Update(func(state *config.State) error {
		state.LinkSecret = ""
		return nil
	}); err != nil {
		st = failed(saveFailed)
	} else if signer, err := linkSigner(s.store); err != nil {
		st = failed("%v", err)
	} else {
		s.links.Store(signer)
	}
	patchSource(w, r, views.SecurityLinks(st), nil)
}
