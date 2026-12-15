package seedpipe_test

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lieranderl/moviestracker-app/internal/seedpipe"
	"github.com/lieranderl/moviestracker-app/internal/torrents"
)

// uploads starts a seedpipe that answers each upload with reply and returns
// the engine for it and the forms it got.
func uploads(t *testing.T, reply func(form map[string]string) (int, string)) (*seedpipe.Engine, *[]map[string]string) {
	t.Helper()
	var got []map[string]string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		form := map[string]string{}
		file, _, err := r.FormFile("torrent")
		if err != nil {
			t.Errorf("no torrent in the form: %v", err)
			return
		}
		data, _ := io.ReadAll(file)
		form["torrent"] = string(data)
		for k, v := range r.MultipartForm.Value {
			form[k] = v[0]
		}
		got = append(got, form)
		status, kind := reply(form)
		if kind != "" {
			w.Header().Set("Content-Type", "application/problem+json")
		}
		w.WriteHeader(status)
		if kind != "" {
			_, _ = io.WriteString(w, `{"type":"urn:seedpipe:problem:`+kind+`"}`)
		}
	}))
	t.Cleanup(ts.Close)
	return seedpipe.NewEngine(ts.URL, token), &got
}

func TestAnUploadedTorrentReachesSeedpipeIntact(t *testing.T) {
	const file = "d4:infod4:name1:a6:lengthi1e12:piece lengthi16384e6:pieces20:\x00\r\n--\xff\x01aaaaaaaaaaaaaee"
	e, got := uploads(t, func(map[string]string) (int, string) { return http.StatusCreated, "" })
	if err := e.Upload(t.Context(), "show.torrent", []byte(file), "Show (2026)"); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"torrent": file, "title": "Show (2026)"}
	if len(*got) != 1 || !maps.Equal((*got)[0], want) {
		t.Errorf("seedpipe got %q, want %q", *got, want)
	}
}

var throne = torrents.Add{Title: "Game of Thrones", Poster: "https://image.tmdb.org/t/p/w300/x.jpg", Category: "tv", TMDB: torrents.TitleRef{Kind: "tv", ID: 1399}}

func TestATorrentFileKeepsItsTitleAndPoster(t *testing.T) {
	e, got := uploads(t, func(map[string]string) (int, string) { return http.StatusCreated, "" })
	if err := e.UploadFor(t.Context(), "x.torrent", []byte("d4:info"), throne); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"torrent": "d4:info", "title": "Game of Thrones", "poster_url": "https://image.tmdb.org/t/p/w300/x.jpg",
		"category": "series", "description_url": "https://www.themoviedb.org/tv/1399",
	}
	if len(*got) != 1 || !maps.Equal((*got)[0], want) {
		t.Errorf("seedpipe got %v, want %v", *got, want)
	}
}

func TestATorrentFileIsAddedWithoutDetailsSeedpipeRefuses(t *testing.T) {
	e, got := uploads(t, func(form map[string]string) (int, string) {
		if form["title"] != "" {
			return http.StatusBadRequest, "invalid-torrent-details"
		}
		return http.StatusCreated, ""
	})
	if err := e.UploadFor(t.Context(), "x.torrent", []byte("d4:info"), throne); err != nil {
		t.Fatal(err)
	}
	if n := len(*got); n != 2 || len((*got)[n-1]) != 1 || (*got)[n-1]["torrent"] != "d4:info" {
		t.Errorf("seedpipe got %v, want the file alone the second time", *got)
	}
}

func TestAMagnetIsAddedWithoutDetailsSeedpipeRefuses(t *testing.T) {
	var got []map[string]string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := map[string]string{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		got = append(got, body)
		if body["title"] != "" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"type":"urn:seedpipe:problem:invalid-torrent-details"}`)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(ts.Close)
	add := throne
	add.Link = "magnet:?xt=urn:btih:f7fc7856a1fedeeb2aaccbf675a794569738d3fe"
	if err := seedpipe.NewEngine(ts.URL, token).Add(t.Context(), add); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !maps.Equal(got[1], map[string]string{"link": add.Link}) {
		t.Errorf("seedpipe got %v, want the link alone the second time", got)
	}
}

func TestATorrentSeedpipeCannotTakeIsToldApartFromABusySeedpipe(t *testing.T) {
	for _, tt := range []struct {
		status  int
		kind    string
		refused bool
	}{
		{http.StatusBadRequest, "invalid-torrent", true},
		{http.StatusUnprocessableEntity, "piece-too-large", true},
		{http.StatusRequestEntityTooLarge, "invalid-body", true},
		{http.StatusServiceUnavailable, "torrent-unavailable", false},
		{http.StatusInternalServerError, "", false},
		{http.StatusUnauthorized, "authentication-required", false},
	} {
		e, _ := uploads(t, func(map[string]string) (int, string) { return tt.status, tt.kind })
		err := e.UploadFor(t.Context(), "x.torrent", []byte("d4:info"), torrents.Add{})
		if err == nil || errors.Is(err, torrents.ErrRefused) != tt.refused {
			t.Errorf("%d %s: error %v, refused for good should be %v", tt.status, tt.kind, err, tt.refused)
		}
	}
}
