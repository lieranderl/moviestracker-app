package views_test

import (
	"fmt"
	"html"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/lieranderl/moviestracker-app/internal/torrents"
	"github.com/lieranderl/moviestracker-app/internal/views"
)

// engineInfo is an engine that answered; hls says it converts.
func engineInfo(hls bool) torrents.Info {
	return torrents.Info{Name: "seedpipe", Version: "1.6.0", HLS: torrents.Capability{Known: true, Available: hls}}
}

// testLinks stands in for the signed share links the server makes.
var testLinks = views.StreamLinks{
	Direct: func(hash string, f torrents.File) string {
		return fmt.Sprintf("/s/%s.%d/%s", hash, f.Number, torrents.StreamFileName(hash, f))
	},
}

func torrPage(t *testing.T, gst bool) string {
	t.Helper()
	list := []torrents.Torrent{{Hash: "hash1", Title: "Movie", Files: []torrents.File{{Number: 1, Path: "dir/movie.mkv", Size: 1 << 30}}}}
	return html.UnescapeString(render(t, views.TorrentServer(testUser, "http://nas:8090", "http://192.168.1.20:8095", testLinks, engineInfo(gst), list, views.GStreamerSetup{})))
}

func TestDirectAndHLSAreLabelledAndOnlyDirectIsShared(t *testing.T) {
	out := torrPage(t, true)
	for _, want := range []string{`aria-label="Direct: the original file"`, `aria-label="HLS: converted as it plays"`, "For VLC and other players, and TVs"} {
		if !strings.Contains(out, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if !strings.Contains(out, "'/api/torrents/playlist?hash=' + encodeURIComponent($activeHash)") {
		t.Error("the player lacks the playlist download")
	}
	if !strings.Contains(out, `data-clean="/s/hash1.1/movie.mkv"`) {
		t.Error("play buttons should carry the file's link for the player")
	}
	// The player drives a conversion itself, so its HLS has no link.
	for _, gone := range []string{"data-hls=", "Copy HLS link", "HLS .m3u8", "kind=hls", "Inspect tracks"} {
		if strings.Contains(out, gone) {
			t.Errorf("page still offers %q", gone)
		}
	}
	// Links for other devices never need this browser's sign-in.
	if regexp.MustCompile(`data-url="/api/`).MatchString(out) || strings.Contains(out, "Copy Playlist URL") {
		t.Error("a copy button hands out an address that needs signing in")
	}
}

func TestHLSControlsShowOnlyWhenTheEngineConverts(t *testing.T) {
	for _, gst := range []bool{true, false} {
		if want := fmt.Sprintf("gst: %t", gst); !strings.Contains(torrPage(t, gst), want) {
			t.Errorf("page signals should start with %q", want)
		}
	}
	out := torrPage(t, true)
	hls := regexp.MustCompile(`<div role="group" aria-label="HLS: converted as it plays" data-show="\$gst"`).FindAllString(out, -1)
	if len(hls) != 1 {
		t.Errorf("the file row's HLS group should show with $gst only; found %d", len(hls))
	}
}

func TestTorrentListUsesTwoColumnsOnXL(t *testing.T) {
	out := render(t, views.TorrentServerLiveFragment(nil, engineInfo(false), "http://a", testLinks))
	if !regexp.MustCompile(`id="torr-list-container" class="[^"]*xl:grid-cols-2`).MatchString(out) {
		t.Fatalf("torrent list should render two columns on xl screens")
	}
}

func TestPlayerOffersAudioPickerSeededFromRememberedLanguage(t *testing.T) {
	out := torrPage(t, true)
	if !strings.Contains(out, `id="torr-audio-picker"`) {
		t.Errorf("player modal should hold the audio picker slot")
	}
	if !strings.Contains(out, `audioLang: localStorage.getItem('torrAudioLang') || ''`) {
		t.Errorf("audio language preference should be seeded from localStorage")
	}
	if !strings.Contains(out, `@get('/api/torrents/tracks?hash=' + encodeURIComponent($activeHash) + '&index=' + $activeFileIndex`) {
		t.Errorf("playing a file as HLS should fetch its audio tracks")
	}
}

// The tracks of a slow file can take 20 seconds: by then another file may be
// playing, and the answer names none.
func TestTheTracksRequestEndsWithItsFile(t *testing.T) {
	out := html.UnescapeString(torrPage(t, true))
	i := strings.Index(out, `data-effect="$playNonce; $playerOpen`)
	if i < 0 {
		t.Fatal("no effect asks for the tracks each time a file is played, and ends when the player closes")
	}
	effect := out[i : i+strings.Index(out[i:], "</div>")]
	stop := strings.Index(effect, "$_tracks && $_tracks.abort()")
	leave := strings.Index(effect, "if (!$playerOpen")
	ask := strings.Index(effect, "requestCancellation: $_tracks = new AbortController()")
	if stop < 0 || leave < stop || ask < leave {
		t.Errorf("the request before does not end first: %s", effect)
	}
	// A refusal (the sign-in expired) is told, not waited for.
	if want := `data-on:datastar-fetch="evt.detail.el === el && ['error', 'retries-failed'].includes(evt.detail.type) && ($_hlsProblem = 'failed')"`; !strings.Contains(effect, want) {
		t.Errorf("a refused tracks request leaves the player waiting: %s", effect)
	}
}

func TestPlayerStatsStreamOnlyWhileThePlayerIsOpen(t *testing.T) {
	out := torrPage(t, true)
	if !strings.Contains(out, `id="torr-player-stats"`) {
		t.Errorf("player modal should hold the stats row")
	}
	if !strings.Contains(out, `data-effect="$playerOpen && $activeHash`) ||
		!strings.Contains(out, `@get('/api/torrents/player-stats?stop=1'`) {
		t.Errorf("the stats stream should run only while the player is open and end when it closes")
	}
	// Datastar ends an earlier stream to another address only when asked to:
	// without it the file played before keeps patching this one's stats.
	if n := strings.Count(out, "requestCancellation: 'cleanup'"); n != 2 {
		t.Errorf("the stats stream should end when the file changes and when the player closes; %d of 2 requests ask for it", n)
	}

}

func TestMediaInfoPanelToggles(t *testing.T) {
	out := torrPage(t, true)
	if !strings.Contains(out, `data-on:click="$mediaInfoOpen = !$mediaInfoOpen"`) {
		t.Errorf("player should offer a media info toggle")
	}
	if !strings.Contains(out, `<div data-show="$mediaInfoOpen">`) {
		t.Errorf("media info should show when toggled open, Direct or HLS")
	}
}

func TestPlayerControlsLiveInsideFullscreenContainer(t *testing.T) {
	out := torrPage(t, true)
	video := videoTag(out)
	if regexp.MustCompile(`\scontrols[\s>]`).MatchString(video) {
		t.Errorf("native controls hide our menus in fullscreen; video should not use them: %s", video)
	}
	if !strings.Contains(video, `data-ref:_video`) || !strings.Contains(video, `data-on:torr-subtitle="$subTrack = +evt.detail"`) {
		t.Errorf("video should expose itself to the control bar and report subtitle changes: %s", video)
	}
	start := strings.Index(out, `data-ref:_player`)
	end := strings.Index(out, `id="torr-player-stats"`)
	if start < 0 || end < start {
		t.Fatalf("player container with data-ref:_player should precede the stats row")
	}
	player := out[start:end]
	for _, want := range []string{
		`id="torr-audio-picker"`,
		`id="torr-subtitle-menu"`,
		`$_player.requestFullscreen()`,
		`aria-label="Play or pause"`,
		`aria-label="Seek"`,
	} {
		if !strings.Contains(player, want) {
			t.Errorf("expected %s inside the fullscreen player container", want)
		}
	}
}

// Streams end cleanly when the server shuts down; Datastar only reconnects
// after a clean end with retry: 'always', so the live views survive deploys.
func TestLiveStreamsReconnectAfterAServerRestart(t *testing.T) {
	pages := map[string]string{
		"streaming": torrPage(t, false),
	}
	for name, body := range pages {
		if !strings.Contains(html.UnescapeString(body), "?stream=true', {retry: 'always'})") {
			t.Errorf("%s page: stream is not reopened after the server ends it", name)
		}
	}
}

// Cards side by side share a row height, and their titles, action buttons and
// file rows line up however long each title is.
func TestTorrentCardsInARowLineUp(t *testing.T) {
	list := []torrents.Torrent{
		{Hash: "a", Title: "Short"},
		{Hash: "b", Title: "A much longer release title that wraps onto a second line", Files: []torrents.File{{Number: 1, Path: "v.mkv"}}},
	}
	out := render(t, views.TorrentServerListFragment(testLinks, list))
	if regexp.MustCompile(`id="torr-list-container" class="[^"]*items-start`).MatchString(out) {
		t.Error("list grid must stretch cards to the row height, not items-start")
	}
	if n := strings.Count(out, "min-h-[2lh]"); n != 2 {
		t.Errorf("titles reserving two lines = %d, want 2 (keeps buttons aligned)", n)
	}
	if n := strings.Count(out, "mt-auto"); n != 2 {
		t.Errorf("file rows pinned to the card bottom = %d, want 2", n)
	}
}

// A torrent is shown by its title, with the release's own name below: that
// is what tells two releases of one film apart, and it can be searched for.
func TestATorrentCardKeepsTheReleaseNameBelowItsTitle(t *testing.T) {
	out := render(t, views.TorrentServerListFragment(testLinks, []torrents.Torrent{
		{Hash: "a", CleanName: "Sintel (2010)", Name: "Sintel.2010.1080p.BluRay"},
		{Hash: "b", Name: "Cosmos.Laundromat"},
	}))
	for _, want := range []string{
		`title="Sintel (2010)"`, `data-name="sintel (2010) sintel.2010.1080p.bluray"`, `>Sintel.2010.1080p.BluRay</p>`,
		`data-name="cosmos.laundromat"`,
		// Removing one of two releases of a film says which.
		`data-title="Sintel (2010) · Sintel.2010.1080p.BluRay"`, `data-title="Cosmos.Laundromat"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the list lacks %s", want)
		}
	}
	if strings.Contains(out, ">Cosmos.Laundromat</p>") {
		t.Error("a torrent shown by its release name repeats it")
	}
}

func TestThePlayerNoLongerPollsFromTheBrowser(t *testing.T) {
	out := torrPage(t, true)
	// Timers may tidy the page (the double-tap hint), never ask the server.
	for _, timer := range regexp.MustCompile(`data-on-interval[^=]*="[^"]*"`).FindAllString(out, -1) {
		if strings.Contains(timer, "@get") || strings.Contains(timer, "@post") {
			t.Errorf("the Streaming page still polls the server: %s", timer)
		}
	}
	if !strings.Contains(out, "/api/torrents/player-stats?stream=true") {
		t.Error("the player does not open a stats stream")
	}
}

func TestDoubleTappingTheVideoSidesSeeksTenSeconds(t *testing.T) {
	out := torrPage(t, true)
	video := videoTag(out)
	for _, want := range []string{
		"evt.offsetX / el.clientWidth", // where on the video
		"x < 1 / 3", "x > 2 / 3",       // left third back, right third forward
		"window.playerSeek(el, window.playerTime(el) + step)", // movie time: a converted session maps it
		"document.fullscreenElement",                          // the middle still toggles fullscreen
		"touch-manipulation",                                  // no double-tap zoom over the video
	} {
		if !strings.Contains(video, want) {
			t.Errorf("video double tap lacks %q:\n%s", want, video)
		}
	}
	for _, want := range []string{`data-show="$_seekHint === 'back' ||`, `data-show="$_seekHint === 'fwd' ||`, "_seekHint: ''"} {
		if !strings.Contains(out, want) {
			t.Errorf("player lacks the seek feedback %q", want)
		}
	}
}

// videoTag is the player's <video> start tag; its attributes hold Datastar
// expressions that may contain ">", so it ends at the element's close.
func videoTag(page string) string {
	start := strings.Index(page, `<video`)
	end := strings.Index(page, `></video>`)
	if start < 0 || end < start {
		return ""
	}
	return page[start:end]
}

func TestOnlyTheCentreOfTheVideoPlaysAndPausesAndHoveringShowsWhatEachPartDoes(t *testing.T) {
	out := torrPage(t, true)
	video := videoTag(out)
	click := regexp.MustCompile(`data-on:click="([^"]*)"`).FindStringSubmatch(video)
	if click == nil || !strings.Contains(click[1], "x >= 1 / 3 && x <= 2 / 3") || !strings.Contains(click[1], "el.paused ? el.play() : el.pause()") {
		t.Errorf("a click should play or pause only in the centre third: %q", click)
	}
	for _, want := range []string{`data-on:pointermove="$_zone =`, `data-on:pointerleave="$_zone = ''"`} {
		if !strings.Contains(video, want) {
			t.Errorf("video lacks %s", want)
		}
	}
	for _, want := range []string{`aria-hidden="true" data-show="!($_waiting || $_opening || ($playKind === 'hls' && $audioTrack < 0)) && ($_paused || ($_zone === 'center' && !$_idle))"`, "$_zone === 'back'", "$_zone === 'fwd'"} {
		if !strings.Contains(out, want) {
			t.Errorf("player lacks the hover hint %q", want)
		}
	}
}

func TestEachStreamKindHasItsOwnPlayButtonAndThePlayerSwitchesBetweenThem(t *testing.T) {
	out := torrPage(t, true)
	plays := regexp.MustCompile(`<button[^>]*data-action="play"[^>]*>`).FindAllString(out, -1)
	kinds := map[string]int{}
	for _, b := range plays {
		m := regexp.MustCompile(`data-kind="(direct|hls)"`).FindStringSubmatch(b)
		if m == nil {
			t.Errorf("a play button without a stream kind: %s", b)
			continue
		}
		kinds[m[1]]++
	}
	if kinds["direct"] != 1 || kinds["hls"] != 1 {
		t.Errorf("want Direct and HLS play on the file row, got %v", kinds)
	}
	if !strings.Contains(out, `$playKind = d.kind === 'hls' && ($gst && $_mkv) ? 'hls' : 'direct'`) {
		t.Error("playing should follow the button's kind, falling back to Direct when the engine cannot convert it")
	}
	for _, kind := range []string{"direct", "hls"} {
		if !strings.Contains(out, fmt.Sprintf(`aria-label="Play %s"`, map[string]string{"direct": "Direct", "hls": "HLS"}[kind])) {
			t.Errorf("player lacks a switch to %s", kind)
		}
	}
}

// Direct and HLS are explained once, above the list: the buttons of each
// file and the player's switch carry no tooltips over the list.
func TestDirectAndHLSAreExplainedOnceAboveTheList(t *testing.T) {
	out := torrPage(t, true)
	if strings.Contains(out, "data-tip=") || regexp.MustCompile(`class="[^"]*\btooltip\b`).MatchString(out) {
		t.Error("Direct and HLS should have no tooltips")
	}
	legend := regexp.MustCompile(`(?s)<div id="stream-kinds".*?</div>\s*</div>\s*</div>`).FindString(out)
	for _, want := range []string{"Direct", "The original file, full quality", "HLS", "MKV files converted by the torrent server as they play here"} {
		if !strings.Contains(legend, want) {
			t.Errorf("stream kinds explainer lacks %q:\n%s", want, legend)
		}
	}
}

// A stream the browser cannot decode (the player reports torr-unplayable,
// naming the format) says so over the video and points to the players that
// can, instead of leaving the player black.
func TestThePlayerExplainsAStreamThisBrowserCannotPlay(t *testing.T) {
	out := torrPage(t, true)
	for _, want := range []string{
		`data-on:torr-unplayable="$_unplayable = evt.detail"`,
		`data-show="$_unplayable"`,
		`data-text="$_unplayable"`,
		"This browser cannot play",
		"for VLC, another player or your TV",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("player lacks %q", want)
		}
	}
}

func torrPageWith(t *testing.T, files ...torrents.File) string {
	t.Helper()
	list := []torrents.Torrent{{Hash: "hash1", Title: "Show", Files: files}}
	return html.UnescapeString(render(t, views.TorrentServer(testUser, "http://nas:8090", "http://192.168.1.20:8095", testLinks, engineInfo(true), list, views.GStreamerSetup{})))
}

// A torrent is played from its files: the card itself has no second set of
// Play and link buttons for its main file.
func TestTorrentsArePlayedFromTheirFiles(t *testing.T) {
	out := torrPage(t, true)
	card := regexp.MustCompile(`(?s)<article id="torr-card-hash1".*?<details`).FindString(out)
	if card == "" {
		t.Fatal("no torrent card")
	}
	if strings.Contains(card, `data-action="play"`) || strings.Contains(card, "data-url=\"/s/") {
		t.Errorf("the card repeats its file's Play and link buttons:\n%s", card)
	}
	if !regexp.MustCompile(`<details[^>]*id="torr-files-details-hash1"[^>]*open`).MatchString(out) {
		t.Error("a torrent of one video should show its file, and so its Play buttons, open")
	}
}

// The web app's playlists come from the user's own server, by its address,
// from the player and from a torrent's card; one that could not be had is told.
func TestTheWebAppDownloadsPlaylistsFromTheChosenServer(t *testing.T) {
	out := html.UnescapeString(render(t, views.WebTorrentServerPage(testUser, nil)))
	const failed = `.then(saved => { if (!saved) { $toastError = true; $toast = 'The torrent server could not load playback information. Check the connection or login, then retry.' } })`
	for _, want := range []string{
		`data-on:click__prevent="tsDownloadPlaylist($tsSelected, $activeHash)` + failed + `"`,
		`case 'playlist': evt.preventDefault(); tsDownloadPlaylist($tsSelected, d.hash)` + failed + `; break`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the Streaming page lacks %s", want)
		}
	}
}

// With one video there is nothing to put in a playlist; with several, the
// playlists of all files download and the browser can play them in a row.
func TestSeveralVideosCanBePlayedInARowOrAsAPlaylist(t *testing.T) {
	one := torrPage(t, true)
	if strings.Contains(one, `href="/api/torrents/playlist?hash=hash1"`) || strings.Contains(one, `data-action="playall"`) {
		t.Error("a single video offers a playlist of all files")
	}
	out := torrPageWith(t,
		torrents.File{Number: 1, Path: "Show/e01.mkv", Size: 1 << 30},
		torrents.File{Number: 2, Path: "Show/e01.srt", Size: 1 << 10},
		torrents.File{Number: 3, Path: "Show/e02.mkv", Size: 1 << 30},
	)
	if !strings.Contains(out, `href="/api/torrents/playlist?hash=hash1"`) {
		t.Error("no playlist of all files")
	}
	all := regexp.MustCompile(`(?s)<button[^>]*data-action="play"[^>]*>(?:\s*<svg.*?</svg>)?\s*Play all`).FindString(out)
	if all == "" {
		t.Fatal("no Play all button")
	}
	if !strings.Contains(all, `data-index="1"`) || !strings.Contains(all, `data-kind="hls"`) {
		t.Errorf("Play all should start the first video, converted when it can be: %s", all)
	}
	for _, want := range []string{
		"data-on:ended=", `aria-label="Next file"`,
		"@get('/api/torrents/queue?hash=' + encodeURIComponent($activeHash)",
		`id="torr-playlist"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the player should follow the torrent's playlist: lacks %q", want)
		}
	}
}

// The playlist menu lists the torrent's videos, marking the one playing.
func TestThePlaylistMenuListsTheVideos(t *testing.T) {
	out := html.UnescapeString(render(t, views.TorrPlaylist([]torrents.File{{Number: 1, Path: "Show/e01.mkv"}, {Number: 3, Path: "Show/e02.mkv"}})))
	for _, want := range []string{`aria-label="Playlist"`, `data-at="0"`, `data-at="1"`, "$activeFileIndex === 3", "2.", ">E02</span>", ">e02.mkv</span>"} {
		if !strings.Contains(out, want) {
			t.Errorf("playlist menu lacks %q:\n%s", want, out)
		}
	}
	if one := render(t, views.TorrPlaylist([]torrents.File{{Number: 1, Path: "movie.mkv"}})); strings.Contains(one, "data-at") {
		t.Error("one video needs no playlist menu")
	}
}

// Fullscreen hides the header: the title shows over the video instead.
func TestFullscreenShowsWhatIsPlaying(t *testing.T) {
	out := torrPage(t, true)
	if !regexp.MustCompile(`(?s)<div[^>]*data-show="\$_fs"[^>]*>\s*<p[^>]*>\s*<span data-text="\$streamTitle">`).MatchString(out) {
		t.Error("fullscreen should show the playing file's title")
	}
}

// ↑ and ↓ turn the volume up and down, like the wheel.
func TestArrowKeysTurnTheVolume(t *testing.T) {
	out := torrPage(t, true)
	for _, want := range []string{"case 'ArrowUp': turn(0.05)", "case 'ArrowDown': turn(-0.05)"} {
		if !strings.Contains(out, want) {
			t.Errorf("player keys lack %q", want)
		}
	}
}

// Escape closes the menu that is open over the video; only without one does
// it reach the dialog, which closes the player.
func TestEscapeClosesAPlayerMenuBeforeThePlayer(t *testing.T) {
	out := html.UnescapeString(torrPage(t, true))
	for _, want := range []string{
		"case 'Escape': if (!($_audioMenu || $_subMenu || $_listMenu)) return",
		"$_audioMenu = $_subMenu = $_listMenu = false; break",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("player keys lack %q", want)
		}
	}
}

// Releasing the seek handle where it was pressed changes nothing, so no
// change event tells: the clock must go on all the same.
func TestTheClockGoesOnAfterTheSeekHandleIsOnlyPressed(t *testing.T) {
	out := html.UnescapeString(torrPage(t, true))
	for _, want := range []string{`data-on:pointerup__window="$_seeking = false"`, `data-on:pointercancel__window="$_seeking = false"`} {
		if !strings.Contains(out, want) {
			t.Errorf("the seek bar lacks %s", want)
		}
	}
}

// Reading a file's tracks and preparing its conversion can take most of a
// minute: the player shows it is at work, not a Play icon over a black
// picture.
func TestThePlayerShowsThatAConversionIsBeingPrepared(t *testing.T) {
	out := html.UnescapeString(torrPage(t, true))
	const busy = "($_waiting || $_opening || ($playKind === 'hls' && $audioTrack < 0))"
	for _, want := range []string{
		`data-on:torr-hls-opening="$_opening = evt.detail"`,
		`aria-hidden="true" data-show="` + busy + ` && !$_unplayable && !$_hlsProblem"`,
		`data-show="!` + busy + ` && ($_paused || ($_zone === 'center' && !$_idle))"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the player lacks %s", want)
		}
	}
}

// Direct plays the file as it is: seedpipe's converted subtitles are HLS's.
func TestTheSubtitleMenuBelongsToHLS(t *testing.T) {
	out := html.UnescapeString(torrPage(t, true))
	if !regexp.MustCompile(`data-show="\$playKind === 'hls'">\s*<div id="torr-subtitle-menu"`).MatchString(out) {
		t.Error("the subtitle menu shows on a Direct stream")
	}
}

// On a Russian keyboard the keys marked K, F and M type other letters.
func TestLetterShortcutsWorkOnANonLatinKeyboard(t *testing.T) {
	out := html.UnescapeString(torrPage(t, true))
	if want := "/^[^ -~]$/.test(evt.key) && /^Key/.test(evt.code) ? evt.code.slice(3).toLowerCase() : evt.key"; !strings.Contains(out, want) {
		t.Errorf("player keys lack %q", want)
	}
}

// Beside its buttons a phone's player has no room for the time: it stands at
// the seek bar there, and never wraps.
func TestThePlayersTimeStaysOnOneLineOnAPhone(t *testing.T) {
	out := torrPage(t, true)
	for _, class := range []string{"sm:hidden", "hidden sm:inline ml-2"} {
		if !regexp.MustCompile(`class="` + class + ` [^"]*whitespace-nowrap[^"]*" data-text="new Date`).MatchString(out) {
			t.Errorf("no one-line time with %q", class)
		}
	}
}

// Moviestracker runs on Macs, Windows PCs and home servers: its help names
// no platform's browser or player as the way to watch.
func TestStreamHelpSpeaksForEveryPlatform(t *testing.T) {
	out := torrPage(t, true)
	for _, mac := range []string{"Safari", "iPhone", "Apple TV", "(macOS)"} {
		if strings.Contains(out, mac) {
			t.Errorf("the page tells people %q", mac)
		}
	}
	if !regexp.MustCompile(`openInPlayer\('iina'[^"]*"\s+data-show="[^"]*Macintosh`).MatchString(out) {
		t.Error("IINA, a Mac player, should be offered on Macs only")
	}
}

// Browsers open vlc:// and iina:// links silently or not at all: when the
// player did not open, the page says so.
func TestAPlayerThatDidNotOpenIsExplained(t *testing.T) {
	out := torrPage(t, true)
	for _, player := range []string{"vlc", "iina"} {
		if !regexp.MustCompile(`window\.openInPlayer\('` + player + `'[^"]*\.then\(opened => opened \|\| \(\$toastError = true, \$toast = '[^']*did not open`).MatchString(out) {
			t.Errorf("opening %s says nothing when it does not open", player)
		}
	}
}

// Scrolling over the video turns the volume up (wheel or fingers up) or
// down, following Macs' inverted "natural" scrolling.
func TestScrollingOverTheVideoChangesTheVolume(t *testing.T) {
	out := torrPage(t, true)
	wheel := regexp.MustCompile(`data-ref:_player[^<]*data-on:wheel="([^"]*)"`).FindStringSubmatch(out)
	if wheel == nil || !strings.Contains(wheel[1], "evt.deltaY") || !strings.Contains(wheel[1], ".volume =") ||
		!strings.Contains(wheel[1], "webkitDirectionInvertedFromDevice ?? (") { // ?? cannot mix with && unparenthesised
		t.Errorf("the player does not turn the volume with the wheel: %v", wheel)
	}
}

// A file row stays compact: Play buttons and one menu holding the rest.
func TestAFileRowOpensAMenuWithTheFilesLinks(t *testing.T) {
	out := torrPage(t, true)
	more := regexp.MustCompile(`<button[^>]*data-action="more"[^>]*>`).FindString(out)
	for _, want := range []string{`data-hash="hash1"`, `data-index="1"`, `data-title="movie.mkv"`, `data-path="dir/movie.mkv"`, `data-clean="/s/hash1.1/movie.mkv"`, `data-video="true"`, `aria-label="More for this file"`} {
		if !strings.Contains(more, want) {
			t.Errorf("the file's menu button lacks %s: %s", want, more)
		}
	}
	row := regexp.MustCompile(`(?s)<li class="py-2.5.*?</li>`).FindString(out)
	if strings.Contains(row, `data-action="copy"`) {
		t.Error("copying links belongs in the file's menu, not on the row")
	}
}

// The file's menu opens it in VLC or IINA and copies its link; VLC on a computer needs the vlc-protocol handler.
func TestTheFileMenuOpensExternalPlayersAndCopiesLinks(t *testing.T) {
	out := torrPage(t, true)
	if !strings.Contains(out, `case 'more':`) || !strings.Contains(out, `$fileMenuOpen = true`) {
		t.Error("the file's menu button does not open the menu")
	}
	menu := regexp.MustCompile(`(?s)<dialog id="torr-file-menu".*?</dialog>`).FindString(out)
	if menu == "" {
		t.Fatal("the page has no file menu")
	}
	for _, want := range []string{
		`data-text="$_file.title"`,
		`window.openInPlayer('vlc', $_file.clean, $linkOrigin)`,
		`window.openInPlayer('iina', $_file.clean, $linkOrigin)`,
		`window.copyLink($_file.clean, $linkOrigin)`,
		`href="https://github.com/northsea4/vlc-protocol"`,
		"VLC must be installed",
	} {
		if !strings.Contains(menu, want) {
			t.Errorf("the file menu lacks %q", want)
		}
	}
	if !regexp.MustCompile(`openInPlayer\('iina'[^"]*"\s+data-show="[^"]*Macintosh`).MatchString(menu) {
		t.Error("IINA should be offered on Macs only")
	}
}

// A file row leads with what tells files apart: the episode and the file's
// name, with its folder inside the release when the release has several.
// The full release path stays in the tooltip and the file's menu.
func TestFileRowsShowTheEpisodeAndFileNameBeforeTheReleasePath(t *testing.T) {
	const root = "Breaking.Bad.S01-S02.2160p.WEB-DL.DDP5.1.Atmos.HDR.HEVC-GROUP/"
	out := torrPageWith(t,
		torrents.File{Number: 1, Path: root + "Season 1/Breaking.Bad.S01E02.Cats.in.the.Bag.2160p.mkv", Size: 1 << 30},
		torrents.File{Number: 2, Path: root + "Season 2/Серия 07.mkv", Size: 1 << 30},
		torrents.File{Number: 3, Path: root + "Season 2/Breaking.Bad.S02.Extras.txt", Size: 1 << 10},
	)
	rows := regexp.MustCompile(`(?s)<li class="py-2.5.*?</li>`).FindAllString(out, -1)
	if len(rows) != 3 {
		t.Fatalf("want 3 file rows, got %d", len(rows))
	}
	for i, want := range []struct{ code, name, folder, path string }{
		{"S01E02", "Breaking.Bad.S01E02.Cats.in.the.Bag.2160p.mkv", "Season 1", root + "Season 1/Breaking.Bad.S01E02.Cats.in.the.Bag.2160p.mkv"},
		{"S02E07", "Серия 07.mkv", "Season 2", root + "Season 2/Серия 07.mkv"},
		{"", "Breaking.Bad.S02.Extras.txt", "Season 2", root + "Season 2/Breaking.Bad.S02.Extras.txt"},
	} {
		row := rows[i]
		name := regexp.MustCompile(`<div class="[^"]*truncate"[^>]*title="([^"]*)"[^>]*>(?:\s*<span class="badge[^"]*">([^<]*)</span>)?\s*<span[^>]*>([^<]*)</span>`).FindStringSubmatch(row)
		if name == nil {
			t.Fatalf("row %d has no file name line:\n%s", i+1, row)
		}
		if name[1] != want.path || name[2] != want.code || name[3] != want.name {
			t.Errorf("row %d shows title=%q code=%q name=%q, want %q %q %q", i+1, name[1], name[2], name[3], want.path, want.code, want.name)
		}
		if !strings.Contains(row, want.folder) || strings.Contains(row, ">"+root) {
			t.Errorf("row %d should show its folder %q, not the release path:\n%s", i+1, want.folder, row)
		}
		if !strings.Contains(row, `data-path="`+want.path+`"`) {
			t.Errorf("row %d should keep the full path for the file's menu", i+1)
		}
	}
	if !strings.Contains(rows[0], `data-title="S01E02 · Breaking.Bad.S01E02.Cats.in.the.Bag.2160p.mkv"`) {
		t.Error("the player should be titled with the episode and file name")
	}
	if !strings.Contains(rows[0], `data-clean="/s/hash1.1/Breaking.Bad.S01E02.Cats.in.the.Bag.2160p.mkv"`) {
		t.Error("the file's stream link changed")
	}
}

// A release whose files share one folder needs no folder on each row.
func TestFilesOfOneFolderShowNoFolder(t *testing.T) {
	out := torrPageWith(t,
		torrents.File{Number: 1, Path: "Show.S01/Show.S01E01.mkv", Size: 1 << 30},
		torrents.File{Number: 2, Path: "Show.S01/Show.S01E02.mkv", Size: 1 << 30},
	)
	if strings.Contains(out, "Show.S01 ·") || regexp.MustCompile(`>\s*Show\.S01\s*<`).MatchString(out) {
		t.Error("the shared release folder is repeated on each row")
	}
}

// Without HLS, Direct's help never sends people to HLS: it names VLC instead.
// HLS is suggested only while the engine can convert ($gst).
func TestDirectPlayHelpSuggestsHLSOnlyWhenTheEngineConverts(t *testing.T) {
	out := torrPage(t, false)
	direct := regexp.MustCompile(`<button[^>]*data-kind="direct"[^>]*>`).FindString(out)
	title := regexp.MustCompile(`\stitle="([^"]*)"`).FindStringSubmatch(direct)
	if title == nil || strings.Contains(title[1], "HLS") || !strings.Contains(title[1], "VLC") {
		t.Errorf("Direct's help without HLS should name VLC, not HLS: %s", direct)
	}
	if !strings.Contains(direct, `data-attr:title="$gst ?`) {
		t.Errorf("Direct's help should follow the engine's HLS support: %s", direct)
	}
}

// A file this browser cannot play offers what can play it: HLS when
// the engine converts, otherwise VLC, saying whether conversion is missing
// or could not be checked.
func TestAnUnplayableFileOffersTheAlternativeThatApplies(t *testing.T) {
	out := torrPage(t, false)
	notice := regexp.MustCompile(`(?s)<div[^>]*data-show="\$_unplayable" role="alert">.*?</div>\s*</div>`).FindString(out)
	if notice == "" {
		t.Fatal("no unplayable notice")
	}
	hls := regexp.MustCompile(`(?s)<div data-show="\(\$gst && \$_mkv\) && \$playKind !== 'hls'">.*?</div>`).FindString(notice)
	if hls == "" || !strings.Contains(notice, "Play HLS") || !strings.Contains(hls, "$playKind = 'hls'") {
		t.Errorf("with HLS the notice should switch to it:\n%s", notice)
	}
	for _, want := range []string{
		`data-show="$gstKnown && !$gst"`, "needs seedpipe started with --web-hls, and GStreamer installed",
		`data-show="$gst && !$_mkv"`, "converts only MKV files",
		`data-show="!$gstKnown"`, "Couldn't check whether this server can convert it to HLS",
		"for VLC, another player or your TV",
	} {
		if !strings.Contains(notice, want) {
			t.Errorf("notice lacks %q:\n%s", want, notice)
		}
	}
}

func TestALongTrackMenuScrollsInsideThePlayer(t *testing.T) {
	tracks := []torrents.MediaTrack{{ID: 3, Kind: "subtitle", Language: "en"}, {ID: 4, Kind: "subtitle", Language: "ru"}}
	menu := regexp.MustCompile(`<ul class="dropdown-content menu[^"]*"`).FindString(render(t, views.TorrSubtitleMenu(tracks)))
	// A menu wraps into columns unless told not to, and the player clips it,
	// so its height has to follow the player's, however small that is.
	for _, want := range []string{"flex-nowrap", "overflow-y-auto", "100cqh"} {
		if !strings.Contains(menu, want) {
			t.Errorf("the track menu lacks %s: %s", want, menu)
		}
	}
	player := regexp.MustCompile(`<div class="([^"]*)"[^>]*data-ref:_player`).FindStringSubmatch(torrPage(t, true))
	if player == nil || !strings.Contains(player[1], "[container-type:size]") {
		t.Errorf("the track menu cannot measure the player: %v", player)
	}
}

// On a phone the video is lower than an error over it is long, and the player
// clips it: the error has to scroll for its buttons to be in reach.
func TestAnErrorOverTheVideoScrollsInsideThePlayer(t *testing.T) {
	out := torrPage(t, true)
	for _, shown := range []string{"$_unplayable", "$_hlsProblem && !$_unplayable"} {
		panel := regexp.MustCompile(`<div class="([^"]*)" data-show="` + regexp.QuoteMeta(shown) + `" role="alert">`).FindStringSubmatch(out)
		if panel == nil {
			t.Fatalf("the player has no error shown on %s", shown)
		}
		if !strings.Contains(panel[1], "overflow-y-auto") {
			t.Errorf("the error shown on %s cannot scroll: %s", shown, panel[1])
		}
	}
}

func TestTheWheelScrollsAMenuOrAnErrorInsteadOfTurningTheVolume(t *testing.T) {
	wheel := regexp.MustCompile(`data-ref:_player[^<]*data-on:wheel="([^"]*)"`).FindStringSubmatch(torrPage(t, true))
	if wheel == nil {
		t.Fatal("the player has no wheel handler")
	}
	guard := strings.Index(wheel[1], "evt.target.closest('.dropdown-content, [role=alert]')")
	if guard < 0 || guard > strings.Index(wheel[1], "evt.preventDefault()") {
		t.Errorf("the wheel is taken from an open menu or an error: %s", wheel[1])
	}
}

func TestAFileWithOneAudioTrackStillShowsIt(t *testing.T) {
	out := render(t, views.TorrAudioPicker([]torrents.MediaTrack{{ID: 2, Kind: "audio", Language: "en", Codec: "A_AC3"}}, 2))
	for _, want := range []string{`data-track="2"`, `data-lang="en"`, ">EN · AC3<"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %s in:\n%s", want, out)
		}
	}
	if out := render(t, views.TorrAudioPicker(nil, 0)); strings.Contains(out, "<details") {
		t.Errorf("a file without audio tracks should have no audio menu:\n%s", out)
	}
}

// With one track the menu is a label: clicking it must not replace the
// language remembered for the next file.
func TestPickingThePlayingAudioTrackKeepsTheRememberedLanguage(t *testing.T) {
	out := html.UnescapeString(render(t, views.TorrAudioPicker([]torrents.MediaTrack{{ID: 2, Kind: "audio", Language: "en"}}, 2)))
	pick := regexp.MustCompile(`(?s)data-on:click="(const b = [^"]*)"`).FindStringSubmatch(out)
	if pick == nil {
		t.Fatalf("the audio menu has no pick handler:\n%s", out)
	}
	guard := strings.Index(pick[1], "+b.dataset.track !== $audioTrack")
	if guard < 0 || guard > strings.Index(pick[1], "localStorage.setItem") {
		t.Errorf("picking the playing track overwrites the remembered language: %s", pick[1])
	}
}

// The card a release's page shows of its download says when it failed,
// without empty peers and speed.
func TestADownloadThatFailedSaysWhy(t *testing.T) {
	out := html.UnescapeString(render(t, views.TorrActivityStats(&torrents.Torrent{Hash: "hash1", State: torrents.StateFailed})))
	if !strings.Contains(out, ">Failed<") || !strings.Contains(out, "No peer sent its info") || strings.Contains(out, "0 B/s") {
		t.Errorf("a failed download reads:\n%s", out)
	}
}

// A torrent card stays calm: only removing is red, an idle torrent shows no
// empty peers and speeds, and the hash stays out of the text.
func TestATorrentCardKeepsRedForRemovingAndHidesWhatIsEmpty(t *testing.T) {
	hash := "acf60056170cf53b38411412335b9aaaaaaaaaaa"
	idle := torrents.Torrent{Hash: hash, Title: "Resident Evil (2026)", State: torrents.StateIdle}
	working := torrents.Torrent{Hash: "bb" + hash[2:], Title: "Top Gun", State: torrents.StateActive, DownloadRate: 2048, Seeders: 3, TotalPeers: 9}
	out := html.UnescapeString(render(t, views.TorrentServerListFragment(testLinks, []torrents.Torrent{idle, working})))
	card := func(h string) string {
		c, _, _ := strings.Cut(out[strings.Index(out, `id="torr-card-`+h+`"`):], "</article>")
		return c
	}

	idleCard := card(hash)
	if !strings.Contains(idleCard, "Idle · saved") || strings.Contains(idleCard, "Dropped") {
		t.Error("an idle torrent is not called idle")
	}
	if strings.Contains(idleCard, `class="stats `) {
		t.Error("an idle torrent shows its empty peers and speeds")
	}
	if !strings.Contains(card("bb"+hash[2:]), `class="stats `) {
		t.Error("a working torrent hides its peers and speeds")
	}
	if strings.Contains(idleCard, ">"+hash+"<") {
		t.Error("the card spells out its hash")
	}
	for label, red := range map[string]bool{"Copy magnet link": false, "Remove torrent": true} {
		b := regexp.MustCompile(`<button[^>]*aria-label="` + label + `"[^>]*>`).FindString(idleCard)
		if b == "" {
			t.Fatalf("the card lacks %s", label)
		}
		tinted := regexp.MustCompile(`text-(accent|warning|error)`).MatchString(b)
		if tinted != red || (red && !strings.Contains(b, "text-error")) {
			t.Errorf("%s tinted = %t, want only Remove in red: %s", label, tinted, b)
		}
	}
}

// The two ways to play are explained above the list until the viewer says
// they have read it; the play buttons keep explaining themselves.
func TestTheStreamKindsAreExplainedUntilDismissed(t *testing.T) {
	out := html.UnescapeString(torrPage(t, true))
	legend := regexp.MustCompile(`<div id="stream-kinds"[^>]*>`).FindString(out)
	if !strings.Contains(legend, `data-show="!$_streamKindsSeen"`) {
		t.Errorf("the explanation never goes away: %s", legend)
	}
	for _, want := range []string{
		"_streamKindsSeen: localStorage.getItem('mt-stream-kinds-seen') === '1'",
		"localStorage.setItem('mt-stream-kinds-seen', '1'); $_streamKindsSeen = true",
		"Got it",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

// On a touch screen a file's play buttons and its menu are finger-sized;
// with a mouse they stay compact.
func TestAFilesPlayButtonsAreFingerSizedOnTouchScreens(t *testing.T) {
	out := html.UnescapeString(torrPageWith(t, torrents.File{Number: 1, Path: "Dune.2021.2160p.mkv", Size: 9e9}))
	for _, re := range []string{
		`<button[^>]*data-action="play"[^>]*data-kind="direct"[^>]*>`,
		`<button[^>]*data-action="play"[^>]*data-kind="hls"[^>]*>`,
		`<button[^>]*data-action="more"[^>]*>`,
	} {
		b := regexp.MustCompile(re).FindString(out)
		if b == "" {
			t.Fatalf("page lacks %s", re)
		}
		if !strings.Contains(b, "btn-xs") || !strings.Contains(b, "pointer-coarse:btn-md") {
			t.Errorf("a file's button is not finger-sized on touch screens: %s", b)
		}
	}
}

func TestTheStreamingPageSaysHowSeedpipeIs(t *testing.T) {
	page := func(info torrents.Info) string {
		return html.UnescapeString(render(t, views.TorrentServer(testUser, "Your seedpipe", "", testLinks, info, nil, views.GStreamerSetup{})))
	}
	online := page(engineInfo(false))
	if !strings.Contains(online, ">1.6.0<") || strings.Contains(online, "does not answer yet") {
		t.Error("the status line lacks seedpipe's version, or says it does not answer")
	}
	offline := page(torrents.Info{Name: "seedpipe"})
	if !strings.Contains(offline, "seedpipe does not answer yet. Check it in Settings → Sources.") {
		t.Error("an offline seedpipe should point to Sources")
	}
	for _, out := range []string{online, offline} {
		if strings.Contains(out, "TorrServer ") {
			t.Error("the page still speaks of TorrServer")
		}
	}
}

// seedpipe converts MKV for this player only, as a session the player
// drives, and the page says why a conversion could not run.
func TestHLSPlaysHereOnlyAndSaysWhyItCouldNotRun(t *testing.T) {
	out := torrPageWith(t, torrents.File{Number: 1, Path: "dir/movie.mkv", Size: 1 << 30}, torrents.File{Number: 2, Path: "dir/movie.mp4", Size: 1 << 30}, torrents.File{Number: 3, Path: "dir/movie.3D.mk3d", Size: 1 << 30})
	hls := map[string]bool{}
	for _, button := range regexp.MustCompile(`<button[^>]*data-action="play"[^>]*>`).FindAllString(out, -1) {
		if strings.Contains(button, `data-kind="hls"`) {
			hls[regexp.MustCompile(`data-index="(\d)"`).FindStringSubmatch(button)[1]] = true
		}
	}
	if !hls["1"] || !hls["3"] {
		t.Errorf("an MKV and an MK3D, an MKV in 3D, should offer HLS: %v", hls)
	}
	if hls["2"] {
		t.Error("an MP4 offers HLS, which only MKV files have")
	}
	for _, want := range []string{
		"window.playHlsSession(file + ':' + audio, window.appHlsApi($activeHash, +$activeFileIndex, audio)",
		`data-on:torr-hls-problem="$_hlsProblem = evt.detail"`,
		// The tracks answer may turn the play Direct: its stream follows.
		"if ($playKind === 'hls') {",
		"const url = '/api/torrents/stream/stream?link=' + encodeURIComponent($activeHash) + '&index=' + $activeFileIndex + '&play'",
		"already converting as many files as it can",
		"converts only MKV files to HLS. Play this file Direct.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

// The offer to resume lies over the video's lower left, where an error's
// buttons are on a phone held sideways. It waits until the error is gone.
func TestTheResumeOfferLeavesAnErrorsButtonsFree(t *testing.T) {
	out := html.UnescapeString(render(t, views.TorrResume(strings.Repeat("a", 40), 1, 2*time.Minute)))
	show := regexp.MustCompile(`role="status"[^>]*? data-show="([^"]*)"`).FindStringSubmatch(out)
	if show == nil || !strings.Contains(show[1], "!$_unplayable && !$_hlsProblem") {
		t.Errorf("the offer to resume shows over an error: %q", show)
	}
}
