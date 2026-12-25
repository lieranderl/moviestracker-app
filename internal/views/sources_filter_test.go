package views_test

import (
	"html"
	"regexp"
	"strings"
	"testing"

	"github.com/lieranderl/moviestracker-app/internal/jacred"
	"github.com/lieranderl/moviestracker-app/internal/views"
)

func releases() []jacred.Result {
	return []jacred.Result{
		{Tracker: "knaben", Title: "The Odyssey 2026 1080p", Quality: 1080, Seeders: 145},
		{Tracker: "knaben", Title: "The Odyssey 2026 2160p", Quality: 2160, Seeders: 48},
		{Tracker: "bitru", Title: "Одиссея / The Odyssey (2026)", Seeders: 153},
		{Tracker: `rutracker"><img src=x onerror=alert(1)>`, Title: "hostile tracker"},
	}
}

func TestReleasesCanBeFilteredByOneOrMoreTrackers(t *testing.T) {
	out := html.UnescapeString(render(t, views.TorrentResults(releases(), "seeders", "", false)))
	// A toggle per tracker, busiest first, with its count; All clears the choice.
	knaben, bitru := strings.Index(out, `value="knaben"`), strings.Index(out, `value="bitru"`)
	if knaben < 0 || bitru < 0 || knaben > bitru {
		t.Errorf("tracker toggles missing or not busiest first (knaben at %d, bitru at %d)", knaben, bitru)
	}
	for _, want := range []string{
		`aria-label="Filter by tracker"`, `data-bind="trackers"`, "Knaben", "BitRu",
		`data-on:click="$trackers = $trackers.map(() => '')"`, `data-class="{ 'menu-active': !$trackers.some(Boolean) }"`,
		`data-tracker="knaben"`, "$trackers.includes(el.dataset.tracker)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("sources lack %q", want)
		}
	}
	if !regexp.MustCompile(`value="knaben"[^>]*>[\s\S]{0,200}?2<`).MatchString(out) {
		t.Error("the Knaben toggle does not show its 2 releases")
	}
}

func TestTrackerNamesNeverEnterDatastarExpressions(t *testing.T) {
	out := render(t, views.TorrentResults(releases(), "seeders", "", false))
	expr := regexp.MustCompile(`data-(?:on|show|effect|init|text|class|attr|bind)[\w:.\-]*="([^"]*)"`)
	for _, m := range expr.FindAllStringSubmatch(out, -1) {
		if strings.Contains(html.UnescapeString(m[1]), "alert(1)") {
			t.Fatalf("a tracker name leaked into a Datastar expression: %s", m[0])
		}
	}
}

// The search carries the qualities and HDR picked before it.
func TestTheSourcesSearchSendsThePickedQualitiesAndHDR(t *testing.T) {
	search := views.SourcesSearch("movie", 27205)
	for _, want := range []string{"/^(sort|qual|hdr|sourceSeason)$/"} {
		if !strings.Contains(search, want) {
			t.Errorf("search %q lacks %q", search, want)
		}
	}
}

// Results filter by the voices (dubbing) they carry, any number of them;
// quality is picked before searching, so there are no quality tabs.
func TestReleasesCanBeFilteredByVoice(t *testing.T) {
	rs := []jacred.Result{
		{Tracker: "rutracker", Title: "A", Voices: []string{"Дубляж", "LostFilm"}},
		{Tracker: "kinozal", Title: "B", Voices: []string{"Дубляж"}},
		{Tracker: "rutor", Title: "C"},
	}
	out := html.UnescapeString(render(t, views.TorrentResults(rs, "seeders", "", false)))
	dub, lost := strings.Index(out, `value="Дубляж"`), strings.Index(out, `value="LostFilm"`)
	if dub < 0 || lost < 0 || dub > lost {
		t.Errorf("voice toggles missing or not commonest first (%d, %d)", dub, lost)
	}
	for _, want := range []string{
		`aria-label="Filter by voice"`, `data-bind="voices"`, `data-voices="Дубляж|LostFilm"`,
		"el.dataset.voices.split('|').some(v => v && $voices.includes(v))",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("results lack %q", want)
		}
	}
	if strings.Contains(out, `aria-label="Filter by quality"`) || strings.Contains(out, "$q ===") {
		t.Error("the quality tabs should be gone: quality is picked before searching")
	}
}

func TestEachReleaseShowsItsSourceCodecAndAudio(t *testing.T) {
	rs := []jacred.Result{
		{Tracker: "knaben", Title: "Spider-Man.2026.1080p.WEBRip.AAC5.1.10bits.x265", Quality: 1080, Seeders: 9},
		{Tracker: "knaben", Title: "Spider-Man (2026) CAMRip", Quality: 720, Seeders: 3},
	}
	out := html.UnescapeString(render(t, views.TorrentResults(rs, "seeders", "", false)))
	for _, want := range []string{">WEBRip<", ">HEVC<", ">10-bit<", ">5.1<", ">CAM<"} {
		if !strings.Contains(out, want) {
			t.Errorf("rows lack the badge %q", want)
		}
	}
	if !regexp.MustCompile(`badge-warning[^"]*"[^>]*>CAM<`).MatchString(out) {
		t.Error("a cinema recording's CAM badge should warn")
	}
}

func TestCinemaRecordingsCanBeHidden(t *testing.T) {
	rs := []jacred.Result{
		{Tracker: "knaben", Title: "Spider-Man (2026) WEB-DL 1080p", Quality: 1080},
		{Tracker: "knaben", Title: "Spider-Man (2026) CAMRip", Quality: 720},
	}
	out := html.UnescapeString(render(t, views.TorrentResults(rs, "seeders", "", false)))
	for _, want := range []string{`data-bind="hideRecordings"`, "Hide cinema recordings", `data-recording="true"`, "!($hideRecordings && el.dataset.recording)"} {
		if !strings.Contains(out, want) {
			t.Errorf("results lack %q", want)
		}
	}
	none := html.UnescapeString(render(t, views.TorrentResults(rs[:1], "seeders", "", false)))
	if strings.Contains(none, "Hide cinema recordings") {
		t.Error("with no cinema recordings, there is nothing to hide")
	}
}

// The tracker, voice and recording filters work on the rows of the page:
// when they hide every release, the list says so and offers to clear them.
func TestAListWhoseFiltersHideEveryReleaseSaysSoAndClearsThem(t *testing.T) {
	out := html.UnescapeString(render(t, views.TorrentResults(releases(), "seeders", "", false)))
	note := regexp.MustCompile(`(?s)<li class="hidden" data-class:hidden="([^"]*)">.*?</li>`).FindStringSubmatch(out)
	if note == nil || !strings.Contains(note[0], "No releases match your filters.") {
		t.Fatal("a list with every release hidden is an empty box without a word")
	}
	row := regexp.MustCompile(`data-tracker="knaben"[^>]*data-show="([^"]*)"`).FindStringSubmatch(out)
	if row == nil || !strings.Contains(note[1], strings.ReplaceAll(row[1], "el.dataset", "row.dataset")) {
		t.Errorf("the note does not go by what hides the rows: %s", note[1])
	}
	for _, want := range []string{"Clear filters", "$trackers = $trackers.map(() => '')", "$voices = $voices.map(() => '')", "$hideRecordings = false", "@post('/api/preferences/release-filters'"} {
		if !strings.Contains(note[0], want) {
			t.Errorf("the note's button lacks %q:\n%s", want, note[0])
		}
	}
}

func TestTrackerAndVoiceFiltersAreDropdownsSayingHowManyArePicked(t *testing.T) {
	rs := []jacred.Result{
		{Tracker: "knaben", Title: "A", Voices: []string{"Дубляж"}},
		{Tracker: "bitru", Title: "B", Voices: []string{"LostFilm"}},
	}
	out := html.UnescapeString(render(t, views.TorrentResults(rs, "seeders", "", false)))
	if n := strings.Count(out, `class="dropdown"`); n != 2 {
		t.Errorf("filter dropdowns = %d, want one for trackers and one for voices", n)
	}
	for _, want := range []string{"$trackers.filter(Boolean).length || 'All'", "$voices.filter(Boolean).length || 'All'"} {
		if !strings.Contains(out, want) {
			t.Errorf("a dropdown does not say how many are picked: lacks %q", want)
		}
	}
}

func TestAReleaseKnownOnlyAsTenBitStillSaysSo(t *testing.T) {
	rs := []jacred.Result{{Tracker: "knaben", Title: "Movie.2026.1080p.10bit", Quality: 1080}}
	if out := render(t, views.TorrentResults(rs, "seeders", "", false)); !strings.Contains(out, ">10-bit<") {
		t.Error("a release whose only known format is 10-bit lacks its badge")
	}
}

func TestPickingASortOrderRemembersIt(t *testing.T) {
	out := html.UnescapeString(render(t, views.TorrentResults(releases(), "seeders", "", false)))
	if !strings.Contains(out, "$sort = 'bitrate'; ; @post('/api/preferences/release-filters'") {
		t.Errorf("the bitrate sort button does not save the filters:\n%s", out)
	}
}
