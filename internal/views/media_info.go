package views

import (
	"context"
	"fmt"
	"strings"

	"github.com/lieranderl/moviestracker-app/internal/torrents"
)

// mediaInfoRow is one line of the player's media info: a label (English,
// translated where rendered) and its values, one per track for tracks.
type mediaInfoRow struct {
	Label  string
	Values []string
}

// mediaInfoRows describe a file as its header does. What the engine could
// not read is left out.
func mediaInfoRows(ctx context.Context, m torrents.MediaInfo) []mediaInfoRow {
	var rows []mediaInfoRow
	add := func(label string, values ...string) {
		var kept []string
		for _, v := range values {
			if v != "" {
				kept = append(kept, v)
			}
		}
		if len(kept) > 0 {
			rows = append(rows, mediaInfoRow{label, kept})
		}
	}
	var video, audio, subs []string
	for _, t := range m.Tracks {
		switch t.Kind {
		case "video":
			size := ""
			if t.Width > 0 && t.Height > 0 {
				size = fmt.Sprintf("%d×%d", t.Width, t.Height)
			}
			video = append(video, joinDot(codecName(t.Codec), size, hdrName(t.HDR)))
		case "audio":
			audio = append(audio, joinDot(trackLanguage(t), codecName(t.Codec), t.Name))
		case "subtitle":
			subs = append(subs, joinDot(trackLanguage(t), codecName(t.Codec), t.Name))
		}
	}
	add("Container", containerName(m.Container))
	add("Video", video...)
	add("Audio", audio...)
	add("Subtitles", subs...)
	if m.Duration > 0 {
		add("Duration", clockTime(m.Duration))
	}
	if m.Size > 0 {
		add("Size", torrents.FormatBytes(m.Size))
	}
	if rate := m.Bitrate(); rate > 0 {
		add("Average bitrate", trf(ctx, "%.1f Mbps", rate/1e6))
	}
	return rows
}

// mediaSummary names a file's picture in a few words: "2160p · HEVC · HDR (PQ)".
func mediaSummary(m torrents.MediaInfo) string {
	for _, t := range m.Tracks {
		if t.Kind == "video" {
			return joinDot(resolutionName(t.Width, t.Height), codecName(t.Codec), hdrName(t.HDR))
		}
	}
	return ""
}

// resolutionName is the format a picture is sold as: a wide film has fewer
// lines than its format, so the width counts too.
func resolutionName(width, height int) string {
	for _, f := range []struct{ w, h int }{{3840, 2160}, {2560, 1440}, {1920, 1080}, {1280, 720}} {
		if width*100 >= f.w*95 || height*100 >= f.h*95 {
			return fmt.Sprintf("%dp", f.h)
		}
	}
	if height > 0 {
		return fmt.Sprintf("%dp", height)
	}
	return ""
}

func hdrName(transfer string) string {
	if transfer == "" {
		return ""
	}
	return "HDR (" + transfer + ")"
}

func containerName(c string) string {
	if name := map[string]string{
		"matroska": "Matroska (MKV)", "webm": "WebM", "mp4": "MP4", "mov": "QuickTime (MOV)",
		"mpegts": "MPEG-TS", "mpegps": "MPEG-PS", "ogg": "Ogg", "asf": "ASF (WMV)",
	}[c]; name != "" {
		return name
	}
	return strings.ToUpper(c)
}

// codecName maps Matroska codec ids to familiar names; another id is shown
// as it is.
func codecName(id string) string {
	for _, c := range []struct{ prefix, name string }{
		{"V_MPEGH/ISO/HEVC", "HEVC"}, {"V_MPEG4/ISO/AVC", "H.264"}, {"V_AV1", "AV1"}, {"V_VP9", "VP9"}, {"V_VP8", "VP8"},
		{"V_MPEG4/", "MPEG-4"}, {"V_MPEG2", "MPEG-2"}, {"V_MS/VFW/FOURCC", "VFW"},
		{"A_EAC3", "E-AC3"}, {"A_AC3", "AC3"}, {"A_DTS", "DTS"}, {"A_TRUEHD", "TrueHD"}, {"A_AAC", "AAC"}, {"A_MPEG/L3", "MP3"},
		{"A_OPUS", "Opus"}, {"A_FLAC", "FLAC"}, {"A_VORBIS", "Vorbis"}, {"A_PCM", "PCM"},
		{"S_TEXT/UTF8", "SRT"}, {"S_TEXT/ASS", "ASS"}, {"S_TEXT/SSA", "SSA"}, {"S_TEXT/WEBVTT", "WebVTT"},
		{"S_HDMV/PGS", "PGS"}, {"S_VOBSUB", "VobSub"},
	} {
		if strings.HasPrefix(id, c.prefix) {
			return c.name
		}
	}
	return id
}

// trackLanguage is a track's language in capitals; "und" is Matroska's
// "undetermined", which says nothing.
func trackLanguage(t torrents.MediaTrack) string {
	if strings.EqualFold(t.Language, "und") {
		return ""
	}
	return strings.ToUpper(t.Language)
}

// trackLabel renders "ENG · E-AC3 · Atmos" for the audio and subtitle pickers.
func trackLabel(ctx context.Context, t torrents.MediaTrack) string {
	if label := joinDot(trackLanguage(t), codecName(t.Codec), t.Name); label != "" {
		return label
	}
	return trf(ctx, "Track %d", t.ID)
}

func joinDot(parts ...string) string {
	var kept []string
	for _, p := range parts {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, " · ")
}

// streamHealth is how well a file downloads for playback, for people.
type streamHealth struct{ Label, Help, Tone, Icon string }

// streamHealths by health; one not known yet has none.
var streamHealths = map[torrents.Health]streamHealth{
	torrents.HealthOK:       {"Smooth", "It downloads faster than it plays", "badge-success badge-soft", "circle-check"},
	torrents.HealthMarginal: {"May pause", "It downloads about as fast as it plays, so it may pause", "badge-warning badge-soft", "triangle-alert"},
	torrents.HealthTooSlow:  {"Too slow", "It downloads slower than it plays, so it will pause. Try a smaller release or one with more seeders", "badge-error badge-soft", "triangle-alert"},
}

// bufferSeconds is how much video is ready ahead of the player.
func bufferSeconds(ctx context.Context, s torrents.Stream) string {
	if sec := int(s.Buffered.Seconds()); sec < 120 {
		return trf(ctx, "Buffer %d s", sec)
	}
	return trf(ctx, "Buffer %d min", int(s.Buffered.Minutes()))
}
