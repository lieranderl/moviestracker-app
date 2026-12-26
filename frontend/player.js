// Streaming page helpers. Loaded only on /torrents as an ES module.
// Everything that Datastar can express declaratively (modals, toasts,
// heartbeat polling, state) lives in the templates; this file only wraps
// third-party/browser APIs that have no declarative equivalent.
import Hls from "hls.js";

let currentHls = null;
let currentUrl = null;
// The movie time (seconds) asked for before the video had loaded anything to
// seek in: Resume pressed early, or the place of the stream before. What
// loads next starts there.
let wanted = 0;
// The listeners that belong to the stream being loaded.
let loading = new AbortController();

const videoEl = () => document.getElementById("torr-video");

// Links leave this browser for other devices (and players), so they use the
// server's address for them ($linkOrigin): never localhost.
const absoluteUrl = (path, origin) =>
  path.startsWith("http") || path.startsWith("magnet:") ? path : (origin || window.location.origin) + path;

const destroyHls = () => {
  currentUrl = null;
  loading.abort();
  loading = new AbortController();
  closeSession();
  if (currentHls) {
    // Clear first: tearing down fires a final "subtitles off" switch that
    // must not overwrite the remembered choice.
    const hls = currentHls;
    currentHls = null;
    hls.destroy();
  }
  // hls.js leaves its subtitle <track> elements behind (still "showing");
  // the next stream would inherit them and skip its own subtitle selection.
  videoEl()?.querySelectorAll("track").forEach((t) => t.remove());
};

// Subtitles can be picked from the captions button over the video or the
// <video>'s native captions menu (hls.js exposes the HLS subtitle renditions
// as text tracks). Either way the choice is remembered and reported to
// Datastar as a torr-subtitle event carrying the track id (-1 = off).
const SUB_KEY = "torrSubtitle";

const loadSubPref = () => {
  try {
    return JSON.parse(localStorage.getItem(SUB_KEY)) || null;
  } catch {
    return null;
  }
};

const saveSubPref = (track) => {
  try {
    localStorage.setItem(SUB_KEY, JSON.stringify(track ? { lang: track.lang, name: track.name } : null));
  } catch {}
};

const notifySubtitle = (id) => videoEl()?.dispatchEvent(new CustomEvent("torr-subtitle", { detail: id }));

// A stream the browser cannot decode is reported to Datastar as a
// torr-unplayable event naming what it cannot play ("" once a stream starts),
// so the player says so instead of staying black.
const notifyUnplayable = (what) => videoEl()?.dispatchEvent(new CustomEvent("torr-unplayable", { detail: what }));

const aacProfiles = { 1: "AAC Main", 2: "AAC LC", 3: "AAC SSR", 4: "AAC LTP", 5: "HE-AAC", 29: "HE-AAC v2" };

// part names a part of a file in the page's language: "the HEVC video",
// or in Russian "видео HEVC".
const russianParts = { audio: "звук", video: "видео", format: "формат" };
const part = (name, kind) =>
  document.documentElement.lang === "ru" ? `${russianParts[kind]} ${name}` : `the ${name} ${kind}`;

// anyFormat is the file's format when the browser does not say which part it refuses.
const anyFormat = () => (document.documentElement.lang === "ru" ? "формат видео или звука" : "the video or audio format");

// describeCodec names an HLS CODECS entry for people: "mp4a.40.1" is
// "the AAC Main audio".
const describeCodec = (codec) => {
  const c = codec.toLowerCase();
  if (c.startsWith("mp4a.40.")) return part(aacProfiles[c.split(".")[2]] ?? "AAC", "audio");
  if (c === "ac-3") return part("Dolby Digital (AC-3)", "audio");
  if (c === "ec-3") return part("Dolby Digital Plus", "audio");
  if (c.startsWith("hvc1") || c.startsWith("hev1")) return part("HEVC", "video");
  if (c.startsWith("dvh1") || c.startsWith("dvhe")) return part("Dolby Vision", "video");
  if (c.startsWith("av01")) return part("AV1", "video");
  if (c.startsWith("vp09")) return part("VP9", "video");
  if (c.startsWith("avc1") || c.startsWith("avc3")) return part("H.264", "video");
  return part(codec, "format");
};

// unsupportedPart is what of these codecs this browser cannot decode.
const unsupportedPart = (codecs) => {
  const refused = codecs.find((c) => !window.MediaSource?.isTypeSupported(`video/mp4; codecs="${c}"`));
  return refused ? describeCodec(refused) : anyFormat();
};

window.setSubtitleTrack = (id) => {
  if (session) {
    selectSessionSubtitle(session, id);
    return;
  }
  if (currentHls) {
    currentHls.subtitleTrack = id;
    return;
  }
  // Native HLS (Safari): the renditions are the video's text tracks.
  const video = videoEl();
  if (!video) return;
  [...video.textTracks].forEach((t, i) => (t.mode = i === id ? "showing" : "disabled"));
  notifySubtitle(id);
};

// Resolves the remembered choice against this manifest's subtitle renditions:
// the exact one (language + name), else any in that language. hls.js applies
// it via setSubtitleOption once the manifest is parsed.
const subtitlePreference = (tracks) => {
  const pref = loadSubPref();
  if (!pref?.lang) return undefined;
  const match =
    tracks.find((t) => t.lang === pref.lang && t.name === pref.name) ?? tracks.find((t) => t.lang === pref.lang);
  return match && { lang: match.lang, name: match.name };
};

// Starts playback. Reloading the same <video> (e.g. after an audio-track
// switch, which is a new GStreamer stream) resumes at the current position.
// Repeat calls for the stream already loaded are ignored: a second reload
// would read currentTime after the first one reset it to 0. They only play on.
// The cloud player explicitly forces retries after releasing its local
// playback lease.
window.playHlsVideo = (url, resume = true, force = false) => {
  const video = videoEl();
  if (!url || !video) return;
  if (!force && url === currentUrl) {
    video.play().catch(() => {});
    return;
  }
  const resumeAt = resume ? moviePlace(video) : wantedNext();
  destroyHls();
  currentUrl = url;
  wanted = resumeAt;
  video.addEventListener(
    "loadedmetadata",
    () => {
      // hls.js goes to its start position itself.
      if (wanted > 0 && (!currentHls || wanted !== resumeAt)) video.currentTime = wanted;
      wanted = 0;
    },
    { once: true, signal: loading.signal },
  );
  notifyUnplayable("");

  if (url.includes(".m3u8") && Hls.isSupported()) {
    const hls = new Hls({ enableWorker: true, lowLatencyMode: true, startPosition: resumeAt > 0 ? resumeAt : -1 });
    currentHls = hls;
    let codecs = [];
    hls.on(Hls.Events.MANIFEST_LOADED, (_, data) => {
      codecs = [...new Set(data.levels.flatMap((l) => [l.videoCodec, l.audioCodec]).filter(Boolean))];
    });
    hls.loadSource(url);
    hls.attachMedia(video);
    hls.on(Hls.Events.MANIFEST_PARSED, (_, data) => {
      const pref = subtitlePreference(data.subtitleTracks ?? []);
      if (pref) hls.setSubtitleOption(pref);
      video.play().catch(() => {});
    });
    hls.on(Hls.Events.SUBTITLE_TRACK_SWITCH, (_, data) => {
      if (hls !== currentHls) return;
      saveSubPref(hls.subtitleTracks[data.id]);
      notifySubtitle(data.id);
    });
    hls.on(Hls.Events.ERROR, (_, data) => {
      if (!data.fatal) return;
      if (
        data.details === Hls.ErrorDetails.MANIFEST_INCOMPATIBLE_CODECS_ERROR ||
        data.details === Hls.ErrorDetails.BUFFER_INCOMPATIBLE_CODECS_ERROR
      ) {
        // Retrying cannot help: this browser does not decode the stream.
        if (hls === currentHls) notifyUnplayable(unsupportedPart(codecs));
        destroyHls();
        return;
      }
      if (data.type === Hls.ErrorTypes.NETWORK_ERROR) hls.startLoad();
      else if (data.type === Hls.ErrorTypes.MEDIA_ERROR) hls.recoverMediaError();
      else destroyHls();
    });
  } else {
    // Native HLS (Safari) or progressive stream.
    video.addEventListener(
      "error",
      () => {
        if (currentUrl === url && video.error?.code === MediaError.MEDIA_ERR_SRC_NOT_SUPPORTED) {
          notifyUnplayable(anyFormat());
        }
      },
      { once: true, signal: loading.signal },
    );
    video.src = url;
    video.play().catch(() => {});
  }
};

window.stopHlsVideo = () => {
  const video = videoEl();
  if (video) {
    video.pause();
    video.removeAttribute("src");
    video.load();
  }
  destroyHls();
  wanted = 0;
  notifyUnplayable("");
};

// ---------------------------------------------------------------------------
// Session HLS: a seedpipe converts a Matroska file into a growing HLS stream
// that starts at a chosen movie time. The stream's media time 0 (or, for
// Safari's native HLS, video.seekable.start(0)) is the session's start_ms, so
// the player keeps the movie timeline itself: playerTime, playerDuration and
// playerSeek speak movie seconds, and a seek outside what is converted opens
// a new session there. seedpipe converts at the pace of the clock, pauses or
// not, and lists only the last half minute: earlier parts are there only
// while the browser still holds them.

const timings = { poll: 300, keepalive: 15000, subtitles: 2500, release: 2500 };

// setPlayerTimings shortens the session timers (status poll, keepalive,
// subtitle refresh, the longest wait for a session to end) in tests.
export const setPlayerTimings = (overrides) => Object.assign(timings, overrides);

// The video's movie <-> media mapping: media time origin is movie time startS.
export const toMovieTime = (media, startS, origin) => startS + media - origin;
export const toMediaTime = (movie, startS, origin) => movie - startS + origin;

const clamp = (value, min, max) => Math.min(max, Math.max(min, value));

// convertedEnd is how far the stream has been converted: the furthest end of
// the seekable and buffered ranges.
export const convertedEnd = (...rangeLists) => {
  let end = -Infinity;
  for (const r of rangeLists) for (let i = 0; i < (r?.length ?? 0); i++) end = Math.max(end, r.end(i));
  return end;
};

// seekDecision says whether media time target is in what the stream offers,
// from start to end ("inside": set currentTime), or needs a new session
// ("reopen"). The last second before the converted end is kept as a margin.
export const seekDecision = (target, start, end, margin = 1) =>
  target >= start && target <= end - margin ? "inside" : "reopen";

// heldUntil is how far the browser holds the stream without a gap from media
// time at: at itself when it holds nothing there.
export const heldUntil = (buffered, at) => {
  for (let i = 0; i < (buffered?.length ?? 0); i++) {
    if (buffered.start(i) <= at && at <= buffered.end(i)) return buffered.end(i);
  }
  return at;
};

const vttTime = (time) => time.split(":").reduce((seconds, field) => 60 * seconds + Number(field), 0);

// parseVtt reads WebVTT cues: [{start, end, text}] in seconds.
export const parseVtt = (text) => {
  const cues = [];
  for (const block of text.split(/\r?\n\r?\n/)) {
    const lines = block.split(/\r?\n/);
    const timing = lines.findIndex((line) => line.includes(" --> "));
    if (timing < 0 || !lines[timing + 1]) continue;
    const [start, end] = lines[timing].split(" --> ").map((p) => vttTime(p.trim().split(/\s/)[0]));
    if (!Number.isFinite(start) || !Number.isFinite(end) || end <= start) continue;
    cues.push({ start, end, text: lines.slice(timing + 1).join("\n") });
  }
  return cues;
};

// retimeCues moves movie-time cues onto the session's media timeline,
// dropping those that end before it begins.
export const retimeCues = (cues, startS, origin) =>
  cues
    .map((c) => ({ ...c, end: toMediaTime(c.end, startS, origin), start: toMediaTime(c.start, startS, origin) }))
    .filter((c) => c.end > origin)
    .map((c) => ({ ...c, start: Math.max(origin, c.start) }));

// The current session: null outside session mode.
let session = null;
let sessionEpoch = 0;
// One TextTrack per subtitle track id and video: they cannot be removed.
const sessionTextTracks = new WeakMap();

// A problem converting the stream is reported to Datastar as a
// torr-hls-problem event naming it ("" once a session starts or is ready).
const notifyProblem = (code) => videoEl()?.dispatchEvent(new CustomEvent("torr-hls-problem", { detail: code }));

// While a conversion is being prepared there is nothing to play yet: Datastar
// is told by a torr-hls-opening event.
const notifyOpening = (opening) => videoEl()?.dispatchEvent(new CustomEvent("torr-hls-opening", { detail: opening }));

const problemCodes = new Set(["busy", "unconvertible", "unavailable", "seek", "conversion", "expired"]);

const reportProblem = (code) => {
  if (code === "unsupported") notifyUnplayable(anyFormat());
  else notifyProblem(problemCodes.has(code) ? code : "failed");
};

const quietly = (fn) => {
  try {
    Promise.resolve(fn()).catch(() => {});
  } catch {}
};

// seedpipe runs two conversions at most, and an ended one keeps its place
// until its worker has stopped: ending is what the next start waits for.
let ending = Promise.resolve();
const endsWith = (work) => {
  ending = Promise.allSettled([ending, work]);
};
const placeFreed = () => Promise.race([ending, sleep(timings.release)]);

// releaseServer ends the server side of the session (best effort).
const releaseServer = (s) => {
  clearInterval(s.keepaliveTimer);
  s.keepaliveTimer = null;
  const id = s.id;
  s.id = null;
  if (id) endsWith(new Promise((done) => done(s.api.close(id))));
};

const stopSubtitleRefresh = (s) => {
  clearInterval(s.subtitleTimer);
  s.subtitleTimer = null;
};

const clearCues = (track) => {
  for (const cue of [...(track?.cues ?? [])]) track.removeCue(cue);
};

// detachMedia drops the session's stream from the video, keeping the session.
const detachMedia = (s, video) => {
  s.hls?.destroy();
  s.hls = null;
  s.ready = false;
  stopSubtitleRefresh(s);
  clearCues(s.textTrack);
  if (video?.currentSrc) {
    video.pause();
    video.removeAttribute("src");
    video.load();
  }
};

function closeSession() {
  const s = session;
  if (!s) return;
  session = null;
  sessionEpoch++;
  notifyOpening(false);
  releaseServer(s);
  detachMedia(s, null);
  s.listeners.abort();
  if (s.textTrack) s.textTrack.mode = "disabled";
}

const sessionTime = (s, video) => {
  if (!s.ready) return s.target;
  const movie = Math.max(0, toMovieTime(video.currentTime, s.startS, s.origin));
  return s.durationS > 0 ? Math.min(s.durationS, movie) : movie;
};

// moviePlace is the movie time the viewer is at, or asked for while nothing
// was loaded yet.
const moviePlace = (video) => {
  if (session) return sessionTime(session, video);
  return wanted || (video.currentSrc || currentHls ? video.currentTime : 0);
};

// wantedNext is the movie time asked for before what loads next was known. One
// asked for while another file was loading is that file's.
const wantedNext = () => (session || currentUrl ? 0 : wanted);

// listedFrom is the media time the stream's playlist begins at now.
const listedFrom = (s, video) => {
  if (s.hls) return s.hls.latestLevelDetails?.fragmentStart ?? s.origin;
  return video.seekable?.length ? video.seekable.start(0) : s.origin;
};

// followsOn is whether the film after what the browser holds from media time at
// is still listed.
const followsOn = (s, video, at) => heldUntil(video.buffered, at) + 0.5 >= listedFrom(s, video);

// isOffered is whether the session can still play on from media time at.
const isOffered = (s, video, at) =>
  (heldUntil(video.buffered, at) > at && followsOn(s, video, at)) ||
  seekDecision(at, listedFrom(s, video), convertedEnd(video.seekable, video.buffered)) === "inside";

// goOnWithoutGap reopens the session where the viewer is once the film right
// after what the browser holds is no longer listed (a long pause, or several
// short ones): the browser's player would jump over it.
const goOnWithoutGap = (s, video) => {
  if (session !== s || !s.ready || s.expired || !s.id || video.paused || video.seeking) return;
  if (!followsOn(s, video, video.currentTime)) openSession(s, sessionTime(s, video), true);
};

const postRate = (s, video) => {
  const id = s.id;
  if (id) quietly(() => s.api.rate(id, clamp(Math.round(video.playbackRate * 100), 50, 200)));
};

const startKeepalive = (s, epoch) => {
  clearInterval(s.keepaliveTimer);
  s.keepaliveTimer = setInterval(() => {
    const id = s.id;
    if (!id || epoch !== sessionEpoch) return;
    const expire = () => {
      if (epoch !== sessionEpoch || s.id !== id) return;
      s.expired = true;
      releaseServer(s);
      const video = videoEl();
      if (video && !video.paused) openSession(s, sessionTime(s, video), true);
    };
    // A request that does not reach the server is retried on the next tick.
    s.api.status(id).then(
      (info) => {
        if (info?.state === "failed") expire();
        // A late answer about a session already replaced says nothing now.
        else if (info?.subtitles && epoch === sessionEpoch && s.id === id) s.subtitles = info.subtitles;
      },
      (err) => {
        if (err?.problem === "expired") expire();
      },
    );
  }, timings.keepalive);
};

const renderSubtitles = (s, text) => {
  const track = s.textTrack;
  if (!track || !s.ready) return;
  for (const cue of retimeCues(parseVtt(text), s.startS, s.origin)) {
    const key = `${cue.start}:${cue.end}:${cue.text}`;
    if (s.renderedCues.has(key)) continue;
    s.renderedCues.add(key);
    track.addCue(new VTTCue(cue.start, cue.end, cue.text));
  }
};

const refreshSubtitles = async (s, id) => {
  if (session !== s || !s.ready || s.subtitleId !== id || !s.subtitles) return;
  const prefix = s.subtitles;
  try {
    const response = await fetch(`${prefix}${id}.vtt`, { cache: "no-store" });
    if (response.status !== 200) return;
    const text = await response.text();
    if (session === s && s.ready && s.subtitleId === id && s.subtitles === prefix) renderSubtitles(s, text);
  } catch {}
};

// showSessionSubtitle (re)builds the selected track's cues from the current
// session and keeps them growing with the conversion.
const showSessionSubtitle = (s) => {
  stopSubtitleRefresh(s);
  clearCues(s.textTrack);
  s.renderedCues = new Set();
  const id = s.subtitleId;
  if (id == null || !s.ready) return;
  void refreshSubtitles(s, id);
  s.subtitleTimer = setInterval(() => refreshSubtitles(s, id), timings.subtitles);
};

function selectSessionSubtitle(s, id, remember = true) {
  const video = videoEl();
  const track = s.subtitleTracks.find((t) => String(t.id) === String(id));
  if (s.textTrack) {
    clearCues(s.textTrack);
    s.textTrack.mode = "disabled";
  }
  if (!track || !video) {
    s.subtitleId = null;
    s.textTrack = null;
    stopSubtitleRefresh(s);
    if (remember) saveSubPref(null);
    notifySubtitle(-1);
    return;
  }
  let tracks = sessionTextTracks.get(video);
  if (!tracks) sessionTextTracks.set(video, (tracks = new Map()));
  const key = String(track.id);
  if (!tracks.has(key)) tracks.set(key, video.addTextTrack("subtitles", track.name || track.lang || "", track.lang || ""));
  s.subtitleId = key;
  s.textTrack = tracks.get(key);
  s.textTrack.mode = "showing";
  if (remember) saveSubPref(track);
  notifySubtitle(track.id);
  showSessionSubtitle(s);
}

// becomeReady maps the session's media timeline once the stream is playable.
const becomeReady = (s, epoch, video, native) => {
  if (epoch !== sessionEpoch || s.ready) return;
  s.origin = native && video.seekable?.length ? video.seekable.start(0) : 0;
  s.ready = true;
  const target = toMediaTime(s.target, s.startS, s.origin);
  if (target > s.origin + 0.5 && seekDecision(target, s.origin, convertedEnd(video.seekable, video.buffered), 0) === "inside") {
    video.currentTime = target;
  }
  notifyProblem("");
  notifyOpening(false);
  video.dispatchEvent(new Event("durationchange"));
  video.dispatchEvent(new Event("timeupdate"));
  if (s.subtitleId != null) showSessionSubtitle(s);
  else if (!s.subtitleChosen) {
    s.subtitleChosen = true;
    const pref = subtitlePreference(s.subtitleTracks);
    const match = pref && s.subtitleTracks.find((t) => t.lang === pref.lang && t.name === pref.name);
    if (match) selectSessionSubtitle(s, match.id, false);
  }
};

const attachStream = (s, epoch, info, video) => {
  s.startS = (info.start_ms ?? 0) / 1000;
  s.durationS = (info.duration_ms ?? 0) / 1000;
  s.subtitles = info.subtitles;
  s.origin = 0;
  const native = !Hls.isSupported();
  if (native && !video.canPlayType?.("application/vnd.apple.mpegurl")) {
    notifyUnplayable(anyFormat());
    releaseServer(s);
    return;
  }
  const onPlayable = () => becomeReady(s, epoch, video, native);
  video.addEventListener("canplay", onPlayable, { once: true, signal: s.listeners.signal });
  if (native) {
    video.src = `${info.stream}#t=0`;
  } else {
    const hls = new Hls({ startPosition: 0, enableWorker: false });
    s.hls = hls;
    hls.on(Hls.Events.ERROR, (_, data) => {
      if (!data.fatal || epoch !== sessionEpoch) return;
      const d = data.details;
      if (
        d === Hls.ErrorDetails.MANIFEST_INCOMPATIBLE_CODECS_ERROR ||
        d === Hls.ErrorDetails.BUFFER_INCOMPATIBLE_CODECS_ERROR ||
        d === Hls.ErrorDetails.BUFFER_ADD_CODEC_ERROR
      ) {
        notifyUnplayable(anyFormat());
        releaseServer(s);
        detachMedia(s, video);
      } else if (data.type === Hls.ErrorTypes.NETWORK_ERROR) hls.startLoad();
      else if (data.type === Hls.ErrorTypes.MEDIA_ERROR) hls.recoverMediaError();
      else {
        s.failed = true;
        notifyProblem("failed");
        releaseServer(s);
        detachMedia(s, video);
      }
    });
    hls.loadSource(info.stream);
    hls.attachMedia(video);
  }
  if (s.rate && video.playbackRate !== s.rate) video.playbackRate = s.rate;
  if (video.playbackRate !== 1) postRate(s, video);
  startKeepalive(s, epoch);
  if (s.keepPlaying) video.play().catch(() => {});
};

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

// openSession starts a seedpipe session at movie time `at` and attaches its
// stream once converted, superseding any earlier open.
async function openSession(s, at, autoplay) {
  const epoch = ++sessionEpoch;
  const video = videoEl();
  // Loading a new source resets the speed: the new session keeps it.
  if (video) s.rate = video.playbackRate;
  releaseServer(s);
  detachMedia(s, video);
  s.expired = false;
  s.failed = false;
  s.target = Math.max(0, s.durationS > 0 ? Math.min(s.durationS, at) : at);
  s.keepPlaying = autoplay;
  notifyProblem("");
  notifyOpening(true);
  await placeFreed();
  if (epoch !== sessionEpoch) return;
  let id;
  try {
    const starting = s.api.start(Math.round(s.target * 1000));
    // Superseded meanwhile, it is ended as soon as it has started.
    endsWith(starting.then((started) => (epoch === sessionEpoch ? undefined : s.api.close(started.id))));
    ({ id } = await starting);
  } catch (err) {
    if (epoch === sessionEpoch) {
      s.failed = true;
      reportProblem(err?.problem);
    }
    return;
  }
  if (epoch !== sessionEpoch) return;
  s.id = id;
  for (;;) {
    let info;
    try {
      info = await s.api.status(id);
    } catch (err) {
      if (epoch !== sessionEpoch) return;
      releaseServer(s);
      s.failed = true;
      reportProblem(err?.problem || "expired");
      return;
    }
    if (epoch !== sessionEpoch) return;
    if (info?.state === "failed") {
      releaseServer(s);
      s.failed = true;
      reportProblem(info.error);
      return;
    }
    if (info?.state === "ready") {
      if (video) attachStream(s, epoch, info, video);
      return;
    }
    await sleep(timings.poll);
    if (epoch !== sessionEpoch) return;
  }
}

// Starts converted playback through a seedpipe session. key names the stream
// (file and audio track): a repeat call for it only plays on, unless forced or
// its open failed (a retry).
// resume: true keeps the current movie position (e.g. an audio switch), a
// number starts there (seconds), anything else starts at 0, or where Resume
// was pressed before anything had loaded. api: {start(ms)
// -> {id}, status(id), close(id), rate(id, percent)}; subtitleTracks:
// [{id, lang, name}] with Matroska track ids. Resolves once the stream is
// attached (or the open failed or was superseded).
window.playHlsSession = (key, api, resume = true, force = false, subtitleTracks = []) => {
  const video = videoEl();
  if (!key || !api || !video) return Promise.resolve();
  if (!force && session?.key === key && !session.failed) {
    session.keepPlaying = true;
    if (session.ready) video.play().catch(() => {});
    return Promise.resolve();
  }
  let at = wantedNext();
  if (typeof resume === "number" && Number.isFinite(resume)) at = resume;
  else if (resume === true) at = moviePlace(video);
  wanted = 0;
  // What the file's previous stream knew (another audio track of it).
  const fileOf = (k) => k.replace(/[:/][^:/]*$/, "");
  const previous = session && fileOf(session.key) === fileOf(key) ? session : null;
  destroyHls();
  notifyUnplayable("");
  const s = {
    key,
    api,
    subtitleTracks: subtitleTracks ?? [],
    subtitleId: null,
    subtitleChosen: false,
    textTrack: null,
    renderedCues: new Set(),
    listeners: new AbortController(),
    id: null,
    hls: null,
    ready: false,
    expired: false,
    failed: false,
    target: at,
    startS: 0,
    durationS: previous?.durationS ?? 0,
    origin: 0,
    keepPlaying: true,
  };
  // An audio switch keeps the chosen subtitle track.
  if (previous?.subtitleId != null && s.subtitleTracks.some((t) => String(t.id) === previous.subtitleId)) {
    s.subtitleId = previous.subtitleId;
    s.textTrack = previous.textTrack;
    if (s.textTrack) s.textTrack.mode = "showing";
    s.subtitleChosen = true;
  }
  session = s;
  const { signal } = s.listeners;
  video.addEventListener("ratechange", () => postRate(s, video), { signal });
  video.addEventListener(
    "play",
    () => {
      if (s.expired && session === s) openSession(s, sessionTime(s, video), true);
    },
    { signal },
  );
  for (const event of ["play", "timeupdate", "waiting"]) {
    video.addEventListener(event, () => goOnWithoutGap(s, video), { signal });
  }
  return openSession(s, at, true);
};

// playerTime is the movie position in seconds: in session mode the media
// time mapped onto the movie (the target while a session opens), before
// anything has loaded the place asked for.
window.playerTime = (video) => {
  if (session) return sessionTime(session, video);
  return video.readyState ? video.currentTime : wanted || video.currentTime;
};

// playerDuration is the movie length in seconds (0 when unknown).
window.playerDuration = (video) => {
  if (session) return session.durationS > 0 ? session.durationS : 0;
  return Number.isFinite(video.duration) ? video.duration : 0;
};

// playerSeek moves to a movie position in seconds. In session mode a position
// the stream still offers is a plain seek; any other opens a new session there.
// Resolves once done.
window.playerSeek = (video, seconds) => {
  const s = session;
  if (!s) {
    const end = Number.isFinite(video.duration) ? video.duration : Infinity;
    // An empty video would keep the place for whatever it loads next.
    if (video.readyState) video.currentTime = clamp(seconds, 0, end);
    else wanted = clamp(seconds, 0, end);
    return Promise.resolve();
  }
  const target = clamp(seconds, 0, s.durationS > 0 ? s.durationS : Infinity);
  if (s.ready && !s.expired && s.id) {
    const media = toMediaTime(target, s.startS, s.origin);
    if (media >= s.origin && isOffered(s, video, media)) {
      video.currentTime = media;
      return Promise.resolve();
    }
  }
  return openSession(s, target, s.ready ? !video.paused : s.keepPlaying);
};

// A page that goes away ends its session; coming back reopens it on play.
// appHlsApi drives a conversion for the self-hosted app's player: the app
// relays each call to the torrent server with its token, and serves the
// signed media under its own address. A refusal rejects with .problem
// (busy, unconvertible, unavailable, expired or failed), as playHlsSession
// expects; closing never fails.
window.appHlsApi = (hash, index, audio = 0) => {
  const base = "/api/torrents/hls";
  const send = async (method, url, body) => {
    let res;
    try {
      res = await fetch(url, {
        method,
        cache: "no-store",
        credentials: "same-origin",
        keepalive: method === "DELETE",
        ...(body && { headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) }),
      });
    } catch {
      throw Object.assign(new Error("failed"), { problem: "failed" });
    }
    if (res.ok) return res.status === 204 ? undefined : res.json();
    let problem = "";
    try {
      problem = (await res.json())?.problem || "";
    } catch {}
    throw Object.assign(new Error(problem || "failed"), { problem: problem || (res.status === 404 ? "expired" : "failed") });
  };
  const session = (id) => `${base}/${encodeURIComponent(id)}`;
  return {
    start: (startMs) =>
      send("POST", `${base}?hash=${encodeURIComponent(hash)}&index=${index}`, {
        start_ms: Math.max(0, Math.floor(startMs)),
        audio,
      }),
    status: (id) => send("GET", session(id)),
    close: (id) => send("DELETE", session(id)).then(
      () => undefined,
      () => undefined,
    ),
    rate: (id, percent) => send("POST", `${session(id)}/rate`, { percent }),
  };
};

window.addEventListener?.("pagehide", () => {
  if (!session) return;
  sessionEpoch++;
  session.expired = true;
  releaseServer(session);
});

// Copies a stream/magnet/playlist link. Resolves to true on success so the
// caller can drive the toast via a Datastar signal.
window.copyLink = async (path, origin) => {
  const text = absoluteUrl(path, origin);
  try {
    if (navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(text);
      return true;
    }
    // Clipboard API is unavailable on insecure origins (plain-HTTP LAN access).
    const textarea = document.createElement("textarea");
    textarea.value = text;
    textarea.setAttribute("readonly", "");
    textarea.className = "fixed opacity-0 pointer-events-none";
    document.body.append(textarea);
    textarea.select();
    const ok = document.execCommand("copy");
    textarea.remove();
    return ok;
  } catch (err) {
    console.error("Failed to copy:", err);
    return false;
  }
};

// Launches an external player via its URL scheme. Resolves to whether it
// opened: browsers give no answer, but a player that opens (or the browser's
// "Open VLC?" prompt) takes the focus from this page, and a link nothing
// handles leaves it where it was.
window.openInPlayer = (player, streamPath, origin) => {
  const fullUrl = absoluteUrl(streamPath, origin);
  const targets = {
    vlc: `vlc://${fullUrl}`,
    iina: `iina://weblink?url=${encodeURIComponent(fullUrl)}`,
    potplayer: `potplayer://${fullUrl}`,
  };
  if (!targets[player]) return Promise.resolve(false);
  return new Promise((resolve) => {
    let left = false;
    const away = () => (left = true);
    window.addEventListener("blur", away);
    document.addEventListener("visibilitychange", away);
    window.location.href = targets[player];
    setTimeout(() => {
      window.removeEventListener("blur", away);
      document.removeEventListener("visibilitychange", away);
      resolve(left || !document.hasFocus());
    }, 1500);
  });
};
