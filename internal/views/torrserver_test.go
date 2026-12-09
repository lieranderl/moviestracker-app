package views_test

import (
	"fmt"
	"html"
	"regexp"
	"strings"
	"testing"

	"github.com/lieranderl/moviestracker-app/internal/torrents"
	"github.com/lieranderl/moviestracker-app/internal/torrserver"
	"github.com/lieranderl/moviestracker-app/internal/views"
)

// testLinks stands in for the signed share links the server makes.
var testLinks = views.StreamLinks{
	Direct: func(hash string, f torrents.File) string {
		return fmt.Sprintf("/s/%s.%d/%s", hash, f.Number, torrents.StreamFileName(hash, f))
	},
	HLS: func(hash string, f torrents.File) string {
		return fmt.Sprintf("/s/%s.%d/hls/master.m3u8", hash, f.Number)
	},
}

func torrPage(t *testing.T, gst bool) string {
	t.Helper()
	list := []torrents.Torrent{{Hash: "hash1", Title: "Movie", Files: []torrents.File{{Number: 1, Path: "dir/movie.mkv", Size: 1 << 30}}}}
	return html.UnescapeString(render(t, views.TorrServer(testUser, "http://nas:8090", "http://192.168.1.20:8095", testLinks, torrserver.InfoOf(torrserver.EchoInfo{Version: "1.0", GSTAvailable: gst}), list, views.GStreamerSetup{})))
}

func TestDirectAndHLSLinksAreLabelledAndKeptApart(t *testing.T) {
	out := torrPage(t, true)
	for _, want := range []string{
		`aria-label="Direct: the original file"`, `aria-label="HLS: converted as it plays"`,
		"For VLC and other players, and TVs", "Plays in any browser, on phones and TVs",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	for _, kind := range []string{"direct", "hls"} {
		if !strings.Contains(out, "'/api/torrents/playlist?hash=' + encodeURIComponent($activeHash) + '&kind="+kind) {
			t.Errorf("the player lacks the %s playlist download", kind)
		}
	}
	if !strings.Contains(out, `data-clean="/s/hash1.1/movie.mkv"`) || !strings.Contains(out, `data-hls="/s/hash1.1/hls/master.m3u8"`) {
		t.Error("play buttons should carry both links for the player")
	}
	// Links for other devices never need this browser's sign-in.
	if regexp.MustCompile(`data-url="/api/`).MatchString(out) || strings.Contains(out, "Copy Playlist URL") {
		t.Error("a copy button hands out an address that needs signing in")
	}
}

func TestHLSControlsShowOnlyWithGStreamer(t *testing.T) {
	for _, gst := range []bool{true, false} {
		want := "gst: false"
		if gst {
			want = "gst: true"
		}
		if !strings.Contains(torrPage(t, gst), want) {
			t.Errorf("page signals should start with %q", want)
		}
	}
	out := torrPage(t, true)
	hls := regexp.MustCompile(`<[a-z]+[^>]*(?:aria-label="HLS: converted as it plays"|aria-label="HLS: converted by GStreamer"|Copy HLS link|\$probeOpen = true")[^>]*>`).FindAllString(out, -1)
	if len(hls) < 4 {
		t.Fatalf("expected HLS groups on the file row and the player, and the file menu's HLS link and tracks; found %d", len(hls))
	}
	for _, m := range hls {
		if !strings.Contains(m, `data-show="$gst`) {
			t.Errorf("HLS control must be gated by $gst: %s", m)
		}
	}
}

func TestTorrentListUsesTwoColumnsOnXL(t *testing.T) {
	out := render(t, views.TorrServerLiveFragment(nil, torrserver.InfoOf(torrserver.EchoInfo{}), "http://a", testLinks, false))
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
	if !strings.Contains(out, `if ($playKind === 'hls') {
		@get('/api/torrserver/tracks?hash=' + h + '&index=' + $activeFileIndex`) {
		t.Errorf("playing a file through GStreamer should fetch its audio tracks")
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
}

func TestMediaInfoPanelToggles(t *testing.T) {
	out := torrPage(t, true)
	if !strings.Contains(out, `data-on:click="$mediaInfoOpen = !$mediaInfoOpen"`) {
		t.Errorf("player should offer a Media Info toggle")
	}
	if !strings.Contains(out, `data-show="$playKind === 'hls' && $mediaInfoOpen"`) {
		t.Errorf("media info panel should only show when toggled open while HLS plays")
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
		"torrserver": torrPage(t, false),
	}
	for name, body := range pages {
		if !strings.Contains(html.UnescapeString(body), "?stream=true', {retry: 'always'})") {
			t.Errorf("%s page: stream is not reopened after the server ends it", name)
		}
	}
}

func TestSetupGuideExplainsHowToInstallTorrServerWhenItIsOffline(t *testing.T) {
	out := html.UnescapeString(render(t, views.TorrServerGuide(torrserver.InfoOf(torrserver.EchoInfo{}), "http://127.0.0.1:8090", false)))
	for _, want := range []string{
		"bash ./installTorrServerMac.sh --install --gst", // macOS, GStreamer build
		"brew install gstreamer",                         // macOS GStreamer runtime
		"TorrServer-gst-windows-amd64.exe",               // Windows build with GStreamer built in
		"http://127.0.0.1:8090",                          // where to check it runs
		"Why GStreamer",
		"https://github.com/YouROK/TorrServer#gstreamer",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("offline guide lacks %q", want)
		}
	}
}

func TestSetupGuideSuggestsTheGStreamerBuildWhenMissing(t *testing.T) {
	out := html.UnescapeString(render(t, views.TorrServerGuide(torrserver.InfoOf(torrserver.EchoInfo{Version: "MatriX.145"}), "http://nas:8090", false)))
	for _, want := range []string{"GStreamer build", "--install --gst", "TorrServer-gst-windows-amd64.exe", "VLC"} {
		if !strings.Contains(out, want) {
			t.Errorf("no-GStreamer hint lacks %q", want)
		}
	}
	if strings.Contains(out, "Set up TorrServer") {
		t.Error("TorrServer is running: the install guide should not be shown")
	}
}

func TestSetupGuideIsHiddenWhenGStreamerWorks(t *testing.T) {
	out := render(t, views.TorrServerGuide(torrserver.InfoOf(torrserver.EchoInfo{Version: "MatriX.145", GSTAvailable: true}), "http://nas:8090", false))
	if strings.Contains(out, "install") || !strings.Contains(out, `id="torr-setup-guide"`) {
		t.Errorf("want only the empty guide anchor, got:\n%s", out)
	}
}

// Cards side by side share a row height, and their titles, action buttons and
// file rows line up however long each title is.
func TestTorrentCardsInARowLineUp(t *testing.T) {
	list := []torrents.Torrent{
		{Hash: "a", Title: "Short"},
		{Hash: "b", Title: "A much longer release title that wraps onto a second line", Files: []torrents.File{{Number: 1, Path: "v.mkv"}}},
	}
	out := render(t, views.TorrServerListFragment(testLinks, list))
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

func TestThePlayerNoLongerPollsFromTheBrowser(t *testing.T) {
	out := torrPage(t, true)
	// Timers may tidy the page (the double-tap hint), never ask the server.
	for _, timer := range regexp.MustCompile(`data-on-interval[^=]*="[^"]*"`).FindAllString(out, -1) {
		if strings.Contains(timer, "@get") || strings.Contains(timer, "@post") {
			t.Errorf("the TorrServer page still polls the server: %s", timer)
		}
	}
	if !strings.Contains(out, "/api/torrents/player-stats?stream=true") {
		t.Error("the player does not open a stats stream")
	}
}

func TestMediaInfoSaysWhetherHDRIsKeptOrToneMapped(t *testing.T) {
	video := func(transfer string, mastering bool) *torrserver.ProbeResult {
		return &torrserver.ProbeResult{Container: "Matroska", Tracks: []torrserver.ProbeTrack{
			{Type: "video", CapsName: "video/x-h265", VideoTransfer: transfer, HasMasteringDisplayInfo: mastering, Width: 3840, Height: 2072},
		}}
	}
	for _, tc := range []struct {
		name   string
		probe  *torrserver.ProbeResult
		output string // VIDEO-RANGE of the HLS master playlist
		want   string
	}{
		{"HDR10 remuxed", video("pq", true), "PQ", "HDR10 · Kept"},
		{"PQ without mastering data", video("pq", false), "PQ", "PQ HDR · Kept"},
		{"HLG remuxed", video("hlg", false), "HLG", "HLG · Kept"},
		{"SDR stays SDR", video("", false), "", "SDR"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := html.UnescapeString(render(t, views.TorrMediaInfo(tc.probe, 0, &torrserver.HLSOutput{VideoCodec: "hvc1.2.4.L153", Width: 3840, Height: 2072, VideoRange: tc.output})))
			if !strings.Contains(out, ">"+tc.want+"<") {
				t.Errorf("HDR output lacks %q:\n%s", tc.want, out)
			}
		})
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
	for _, want := range []string{`aria-hidden="true" data-show="$_paused || ($_zone === 'center' && !$_idle)"`, "$_zone === 'back'", "$_zone === 'fwd'"} {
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
	// The HLS play sits inside the HLS group, shown when the engine converts
	// (a session engine, only MKV: this file is one).
	group := regexp.MustCompile(`(?s)<div role="group" aria-label="HLS: converted as it plays"[^>]*>.*?</div>`).FindString(out)
	if !strings.Contains(group, `data-kind="hls"`) || !strings.Contains(group, `data-show="$gst && (!$hlsSession || true)"`) {
		t.Errorf("HLS play belongs in the conversion-gated HLS group: %s", group)
	}
	if !strings.Contains(out, `$playKind = d.kind === 'hls' && ($gst && (!$hlsSession || $_mkv)) ? 'hls' : 'direct'`) {
		t.Error("playing should follow the button's kind, falling back to Direct without GStreamer")
	}
	for _, kind := range []string{"direct", "hls"} {
		if !strings.Contains(out, fmt.Sprintf(`aria-label="Play %s"`, map[string]string{"direct": "Direct", "hls": "HLS"}[kind])) {
			t.Errorf("player lacks a switch to %s", kind)
		}
	}
	if !strings.Contains(out, `data-show="$playKind === 'hls' && $mediaInfoOpen"`) {
		t.Error("media info describes the GStreamer output, so only while HLS plays")
	}
}

func TestTheMacAppsTorrServerOffersGStreamerInsteadOfAnotherBuild(t *testing.T) {
	gst := views.GStreamerSetup{Can: true, Admin: true, Pinned: "1.28.7", Size: "146 MB"}
	guide := html.UnescapeString(render(t, views.TorrServerGuide(torrserver.InfoOf(torrserver.EchoInfo{Version: "MatriX.145"}), "http://127.0.0.1:18090", true)))
	if strings.Contains(guide, "GStreamer build") || strings.Contains(guide, "brew install") {
		t.Errorf("Moviestracker's own TorrServer is the GStreamer build: no install advice, got:\n%s", guide)
	}
	page := html.UnescapeString(render(t, views.TorrServer(testUser, "http://127.0.0.1:18090", "http://192.168.1.20:8095", testLinks, torrserver.InfoOf(torrserver.EchoInfo{Version: "MatriX.145"}), nil, gst)))
	if !strings.Contains(page, "Install GStreamer (146 MB)") || !strings.Contains(page, "/api/gstreamer?compact=1") {
		t.Error("the TorrServer page should offer GStreamer, kept current by its own stream")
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
	for _, want := range []string{"Direct", "The original file, full quality", "HLS", "Converted by GStreamer as it plays"} {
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
	return html.UnescapeString(render(t, views.TorrServer(testUser, "http://nas:8090", "http://192.168.1.20:8095", testLinks, torrserver.InfoOf(torrserver.EchoInfo{Version: "1.0", GSTAvailable: true}), list, views.GStreamerSetup{})))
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

// With one video there is nothing to put in a playlist; with several, the
// playlists of all files download and the browser can play them in a row.
func TestSeveralVideosCanBePlayedInARowOrAsAPlaylist(t *testing.T) {
	one := torrPage(t, true)
	if strings.Contains(one, "/api/torrents/playlist?hash=hash1&kind=direct\" download aria-label") || strings.Contains(one, `data-action="playall"`) {
		t.Error("a single video offers a playlist of all files")
	}
	out := torrPageWith(t,
		torrents.File{Number: 1, Path: "Show/e01.mkv", Size: 1 << 30},
		torrents.File{Number: 2, Path: "Show/e01.srt", Size: 1 << 10},
		torrents.File{Number: 3, Path: "Show/e02.mkv", Size: 1 << 30},
	)
	for _, kind := range []string{"direct", "hls"} {
		if !strings.Contains(out, "/api/torrents/playlist?hash=hash1&kind="+kind) {
			t.Errorf("no %s playlist of all files", kind)
		}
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
	for _, want := range []string{`data-hash="hash1"`, `data-index="1"`, `data-title="movie.mkv"`, `data-path="dir/movie.mkv"`, `data-clean="/s/hash1.1/movie.mkv"`, `data-hls="/s/hash1.1/hls/master.m3u8"`, `data-video="true"`, `aria-label="More for this file"`} {
		if !strings.Contains(more, want) {
			t.Errorf("the file's menu button lacks %s: %s", want, more)
		}
	}
	row := regexp.MustCompile(`(?s)<li class="py-2.5.*?</li>`).FindString(out)
	if strings.Contains(row, `data-action="copy"`) || strings.Contains(row, `data-action="probe"`) {
		t.Error("copying links and inspecting tracks belong in the file's menu, not on the row")
	}
}

// The file's menu opens it in VLC or IINA, copies its links and inspects
// its tracks; VLC on a computer needs the vlc-protocol handler.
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
		`window.copyLink($_file.hls, $linkOrigin)`,
		`$probeHash = $_file.hash; $probeIndex = $_file.index; $probeOpen = true`,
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
	if !regexp.MustCompile(`<button[^>]*data-show="\$gst && !\$hlsSession && \$_file\.video"[^>]*copyLink\(\$_file\.hls`).MatchString(menu) {
		t.Error("copying the HLS link needs GStreamer, which a session engine's HLS is not")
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

func torrPageEcho(t *testing.T, echo torrserver.EchoInfo) string {
	t.Helper()
	list := []torrents.Torrent{{Hash: "hash1", Title: "Movie", Files: []torrents.File{{Number: 1, Path: "dir/movie.mkv", Size: 1 << 30}}}}
	return html.UnescapeString(render(t, views.TorrServer(testUser, "http://nas:8090", "http://192.168.1.20:8095", testLinks, torrserver.InfoOf(echo), list, views.GStreamerSetup{})))
}

// Without HLS, Direct's help never sends people to HLS: it names VLC instead.
// HLS is suggested only while TorrServer can convert ($gst).
func TestDirectPlayHelpSuggestsHLSOnlyWhenTorrServerConverts(t *testing.T) {
	out := torrPageEcho(t, torrserver.EchoInfo{Version: "1.0", GSTKnown: true})
	direct := regexp.MustCompile(`<button[^>]*data-kind="direct"[^>]*>`).FindString(out)
	title := regexp.MustCompile(`\stitle="([^"]*)"`).FindStringSubmatch(direct)
	if title == nil || strings.Contains(title[1], "HLS") || !strings.Contains(title[1], "VLC") {
		t.Errorf("Direct's help without HLS should name VLC, not HLS: %s", direct)
	}
	if !strings.Contains(direct, `data-attr:title="$gst ?`) {
		t.Errorf("Direct's help should follow TorrServer's HLS support: %s", direct)
	}
}

// Whether TorrServer converts is shown as known yes, known no, or unknown.
func TestTheStatusLineTellsAFailedGStreamerCheckFromNoGStreamer(t *testing.T) {
	for _, c := range []struct {
		echo      torrserver.EchoInfo
		want, not string
		signals   string
	}{
		{torrserver.EchoInfo{Version: "1.0", GSTKnown: true, GSTAvailable: true, GSTVersion: "1.28"}, "GStreamer v1.28 Active", "Couldn't check GStreamer", "gst: true, gstKnown: true"},
		{torrserver.EchoInfo{Version: "1.0", GSTKnown: true}, "GStreamer Inactive", "Couldn't check GStreamer", "gst: false, gstKnown: true"},
		{torrserver.EchoInfo{Version: "1.0"}, "Couldn't check GStreamer", "GStreamer Inactive", "gst: false, gstKnown: false"},
	} {
		out := torrPageEcho(t, c.echo)
		status := regexp.MustCompile(`(?s)<div id="torr-status".*?</div>`).FindString(out)
		if !strings.Contains(status, c.want) || strings.Contains(status, c.not) {
			t.Errorf("%+v: status should say %q, not %q:\n%s", c.echo, c.want, c.not, status)
		}
		if !strings.Contains(out, c.signals) {
			t.Errorf("%+v: page signals lack %q", c.echo, c.signals)
		}
	}
}

// A file this browser cannot play offers what can play it: HLS when
// TorrServer converts, otherwise VLC, saying whether conversion is missing
// or could not be checked.
func TestAnUnplayableFileOffersTheAlternativeThatApplies(t *testing.T) {
	out := torrPageEcho(t, torrserver.EchoInfo{Version: "1.0", GSTKnown: true})
	notice := regexp.MustCompile(`(?s)<div[^>]*data-show="\$_unplayable" role="alert">.*?</div>\s*</div>`).FindString(out)
	if notice == "" {
		t.Fatal("no unplayable notice")
	}
	hls := regexp.MustCompile(`(?s)<div data-show="\(\$gst && \(!\$hlsSession \|\| \$_mkv\)\) && \$playKind !== 'hls'">.*?</div>`).FindString(notice)
	if hls == "" || !strings.Contains(notice, "Play HLS") || !strings.Contains(hls, "$playKind = 'hls'") {
		t.Errorf("with HLS the notice should switch to it:\n%s", notice)
	}
	for _, want := range []string{
		`data-show="$gstKnown && !$gst && !$hlsSession"`, "This server cannot convert it to HLS",
		`data-show="$gstKnown && !$gst && $hlsSession"`, "started with --web-hls, and GStreamer installed",
		`data-show="$gst && $hlsSession && !$_mkv"`, "converts only MKV files",
		`data-show="!$gstKnown"`, "Couldn't check whether this server can convert it to HLS",
		"for VLC, another player or your TV",
	} {
		if !strings.Contains(notice, want) {
			t.Errorf("notice lacks %q:\n%s", want, notice)
		}
	}
}

func TestALongTrackMenuScrollsInsideThePlayer(t *testing.T) {
	tracks := []torrserver.ProbeTrack{{Index: 0, Type: "subtitle", Language: "en"}, {Index: 1, Type: "subtitle", Language: "ru"}}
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

func TestTheWheelScrollsAnOpenMenuInsteadOfTurningTheVolume(t *testing.T) {
	wheel := regexp.MustCompile(`data-ref:_player[^<]*data-on:wheel="([^"]*)"`).FindStringSubmatch(torrPage(t, true))
	if wheel == nil {
		t.Fatal("the player has no wheel handler")
	}
	guard := strings.Index(wheel[1], "evt.target.closest('.dropdown-content')")
	if guard < 0 || guard > strings.Index(wheel[1], "evt.preventDefault()") {
		t.Errorf("the wheel is taken from an open menu: %s", wheel[1])
	}
}

func TestAFileWithOneAudioTrackStillShowsIt(t *testing.T) {
	out := render(t, views.TorrAudioPicker([]torrserver.ProbeTrack{{Index: 0, Type: "audio", Language: "en", Channels: 6}}, 0))
	for _, want := range []string{`data-track="0"`, `data-lang="en"`, ">EN · 5.1<"} {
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
	out := html.UnescapeString(render(t, views.TorrAudioPicker([]torrserver.ProbeTrack{{Index: 0, Type: "audio", Language: "en"}}, 0)))
	pick := regexp.MustCompile(`(?s)data-on:click="(const b = [^"]*)"`).FindStringSubmatch(out)
	if pick == nil {
		t.Fatalf("the audio menu has no pick handler:\n%s", out)
	}
	guard := strings.Index(pick[1], "+b.dataset.track !== $audioTrack")
	if guard < 0 || guard > strings.Index(pick[1], "localStorage.setItem") {
		t.Errorf("picking the playing track overwrites the remembered language: %s", pick[1])
	}
}

// A torrent card stays calm: only removing is red, an idle torrent shows no
// empty peers and speeds, and the hash stays out of the text.
func TestATorrentCardKeepsRedForRemovingAndHidesWhatIsEmpty(t *testing.T) {
	hash := "acf60056170cf53b38411412335b9aaaaaaaaaaa"
	idle := torrents.Torrent{Hash: hash, Title: "Resident Evil (2026)", State: torrents.StateIdle}
	working := torrents.Torrent{Hash: "bb" + hash[2:], Title: "Top Gun", State: torrents.StateActive, DownloadRate: 2048, Seeders: 3, TotalPeers: 9}
	out := html.UnescapeString(render(t, views.TorrServerListFragment(testLinks, []torrents.Torrent{idle, working})))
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
	for label, red := range map[string]bool{"Copy magnet link": false, "Drop cache": false, "Remove torrent": true} {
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

func TestTheTorrentsPageSpeaksOfSeedpipeWhileItIsTheEngine(t *testing.T) {
	ctx := views.WithEngineKind(t.Context(), "seedpipe")
	page := func(info torrents.Info) string {
		var b strings.Builder
		if err := views.TorrServer(testUser, "seedpipe", "", testLinks, info, nil, views.GStreamerSetup{}).Render(ctx, &b); err != nil {
			t.Fatal(err)
		}
		return html.UnescapeString(b.String())
	}
	online := page(torrents.Info{Name: "seedpipe", Version: "0.2.0", HLS: torrents.Capability{Known: true}})
	if !strings.Contains(online, ">0.2.0<") {
		t.Error("the status line lacks seedpipe's version")
	}
	offline := page(torrents.Info{Name: "seedpipe"})
	if !strings.Contains(offline, "seedpipe does not answer yet. Check it in Settings → Sources.") {
		t.Error("an offline seedpipe should point to Sources")
	}
	for name, out := range map[string]string{"online": online, "offline": offline} {
		// HLS parts stay hidden: seedpipe never turns $gst on.
		if !strings.Contains(out, "gst: false") {
			t.Errorf("%s seedpipe page turns HLS on", name)
		}
		for _, gone := range []string{"Set up TorrServer", "Couldn't check GStreamer", "GStreamer v", "GStreamer Inactive", "TorrServer address", "In-browser HLS streaming"} {
			if strings.Contains(out, gone) {
				t.Errorf("%s seedpipe page shows %q", name, gone)
			}
		}
	}
}

func TestLivePatchesFollowAnEngineSwitchMidStream(t *testing.T) {
	kind := "torrserver"
	ctx := views.WithEngineKindOf(t.Context(), func() string { return kind })
	patch := func() string {
		var b strings.Builder
		if err := views.TorrServerLiveFragment(nil, torrents.Info{Name: "seedpipe", Version: "0.2.0"}, "seedpipe", testLinks, false).Render(ctx, &b); err != nil {
			t.Fatal(err)
		}
		return html.UnescapeString(b.String())
	}
	if !strings.Contains(patch(), "Couldn't check GStreamer") {
		t.Fatal("TorrServer's patch lacks its GStreamer status")
	}
	kind = "seedpipe" // an admin switches engines while the page streams
	if out := patch(); strings.Contains(out, "GStreamer") || strings.Contains(out, "Set up TorrServer") {
		t.Error("a patch after the switch still speaks of TorrServer")
	}
}

// A session engine (seedpipe) converts MKV for this player only: its HLS
// plays through a session the player drives, offers no links or playlists
// for other players, and says why a conversion could not run.
func TestASessionEnginesHLSPlaysHereOnlyAndSaysWhyItCouldNotRun(t *testing.T) {
	list := []torrents.Torrent{{Hash: "hash1", Title: "Movie", Files: []torrents.File{
		{Number: 1, Path: "dir/movie.mkv", Size: 1 << 30}, {Number: 2, Path: "dir/movie.mp4", Size: 1 << 30},
	}}}
	info := torrents.Info{Name: "seedpipe", Version: "0.7.0", HLS: torrents.Capability{Known: true, Available: true}, HLSSession: true}
	out := html.UnescapeString(render(t, views.TorrServer(testUser, "Your seedpipe", "http://192.168.1.20:8095", testLinks, info, list, views.GStreamerSetup{})))
	for _, want := range []string{
		"hlsSession: true",
		`data-show="$gst && (!$hlsSession || true)"`,  // the MKV's HLS play
		`data-show="$gst && (!$hlsSession || false)"`, // the MP4's
		"window.playHlsSession(file + ':' + audio, window.appHlsApi($activeHash, +$activeFileIndex, audio)",
		`data-on:torr-hls-problem="$_hlsProblem = evt.detail"`,
		// A status poll that fails a moment must not restart what plays.
		"if ($playKind === 'hls' && @peek(() => $hlsSession)) {",
		// The tracks answer may turn the play Direct: its stream follows.
		"const url = $playKind === 'hls' ? '/api/torrents/stream/gst/' + encodeURIComponent($activeHash) + '/master.m3u8?index=' + $activeFileIndex + '&audio=' + $audioTrack : '/api/torrents/stream/stream?link=' + encodeURIComponent($activeHash) + '&index=' + $activeFileIndex + '&play'",
		"already converting as many files as it can",
		"converts only MKV files to HLS. Play this file Direct.",
		"MKV files converted by the torrent server as they play here",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("seedpipe page lacks %q", want)
		}
	}
	for _, shared := range []*regexp.Regexp{
		regexp.MustCompile(`<a[^>]*data-show="\$gst"[^>]*>\s*<svg[^>]*>.*?</svg>\s*HLS \.m3u8`),
		regexp.MustCompile(`<[a-z]+[^>]*data-show="\$gst(?: && \$_file\.video)?"[^>]*>[^<]*(?:<svg|Copy HLS link|Inspect)`),
	} {
		if m := shared.FindString(out); m != "" {
			t.Errorf("an HLS link or probe is shown on $gst alone, so a session engine would offer it: %s", m)
		}
	}
}
