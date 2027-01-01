// The cloud web app's seedpipe client: the visitor's own seedpipe is reached
// from their browser, never from Moviestracker's server. torrent-server.js gives
// the page what these calls return.
// It returns seedpipe's own JSON (docs/openapi.yaml in
// github.com/lieranderl/seedpipe); internal/seedpipe maps what the page
// relays.
//
// seedpipe must allow the page's origin (serve --cors-origin
// https://moviestracker.net) and run with a token, which stays in this
// browser (localStorage, by address). A <video> cannot send the token, so
// streams play from signed links seedpipe makes (POST …/playback).

const tokenKey = (url) => `mt-sp-token:${url}`;
const timeoutMs = 6000;
// linkSeconds is how long a signed stream link lives: seedpipe's longest,
// so a paused film still plays on.
export const linkSeconds = 43200;

// readToken is the token this browser keeps for the seedpipe at url, or "".
export const readToken = (url) => {
  try {
    return localStorage.getItem(tokenKey(url)) || "";
  } catch {
    return "";
  }
};

// saveToken keeps a seedpipe's token in this browser; an empty one forgets it.
export const saveToken = (url, token) => {
  try {
    if (token) localStorage.setItem(tokenKey(url), token);
    else localStorage.removeItem(tokenKey(url));
  } catch {
    // Storage blocked: the token lasts until the page closes.
  }
};

// reason is seedpipe's problem+json body: its detail, and its type's last
// part (the slug, such as hls-busy).
const reason = async (res) => {
  try {
    const p = await res.json();
    return {
      error: typeof p?.detail === "string" ? p.detail.slice(0, 500) : "",
      slug: typeof p?.type === "string" ? p.type.split(/[/#:]/).pop() : "",
    };
  } catch {
    return { error: "", slug: "" };
  }
};

// call is a request to the seedpipe at url, answered with { value, headers }
// or a problem the page explains: "mixed" (an http address on an https
// page, not this computer), "unreachable" (not running, the page's origin not
// allowed with --cors-origin, or its certificate not trusted), "login" (no
// token, a wrong one, or too many wrong ones: 401, 403, 429), "host" (it was
// started without a token, so it refuses this address), "timeout",
// "status" (with seedpipe's reason as error and its problem type as slug), or
// "aborted". A 429 with a problem type other than sign-in throttling (such as
// hls-busy) is a "status".
const call = async (url, path, { method = "GET", body, json, read = (res) => res.json(), signal, timeout = timeoutMs, ok = [], keepalive = false } = {}) => {
  const target = new URL(path, `${url}/`);
  const local = ["localhost", "127.0.0.1", "[::1]"].includes(target.hostname);
  if (globalThis.window?.location?.protocol === "https:" && target.protocol === "http:" && !local) {
    return { problem: "mixed" };
  }
  const headers = {};
  const token = readToken(url);
  if (token) headers.Authorization = `Bearer ${token}`;
  if (json !== undefined) {
    headers["Content-Type"] = "application/json";
    body = JSON.stringify(json);
  }
  const ctl = new AbortController();
  const abort = () => ctl.abort();
  signal?.addEventListener("abort", abort);
  const timer = setTimeout(abort, timeout);
  try {
    const init = { method, headers, body, signal: ctl.signal };
    if (keepalive) init.keepalive = true;
    const res = await fetch(target, init);
    if (res.status === 403 && (await reason(res)).slug === "host-not-allowed") return { problem: "host", status: res.status };
    if ([401, 403].includes(res.status)) return { problem: "login", status: res.status };
    if (!res.ok && !ok.includes(res.status)) {
      const why = await reason(res);
      if (res.status === 429 && !why.slug.startsWith("hls-")) return { problem: "login", status: res.status };
      return { problem: "status", status: res.status, ...why, headers: res.headers };
    }
    return { value: res.ok ? await read(res) : null, status: res.status, headers: res.headers };
  } catch (err) {
    if (signal?.aborted) return { problem: "aborted" };
    return { problem: err.name === "AbortError" ? "timeout" : "unreachable" };
  } finally {
    clearTimeout(timer);
    signal?.removeEventListener("abort", abort);
  }
};

const hashPath = (hash) => `api/v1/torrents/${encodeURIComponent(hash)}`;

// isOutdated says a seedpipe release is older than 1.9: those take a
// conversion that broke off for the film's end (before 1.8) or call a film
// that plays well too slow. Builds without a release number are left alone.
const isOutdated = (version) => {
  const release = /^(\d+)\.(\d+)\.\d+/.exec(version);
  if (!release) return false;
  const [major, minor] = release.slice(1).map(Number);
  return major < 1 || (major === 1 && minor < 9);
};

// check is seedpipe's version, whether an update is advised, and whether it
// converts Matroska files to HLS for desktop browsers: { version, outdated,
// hls } or a problem.
export const check = async (url, signal) => {
  const res = await call(url, "api/v1/status", { signal });
  if (res.problem) return res;
  const version = typeof res.value?.version === "string" ? res.value.version : "";
  return version ? { version: `seedpipe ${version}`, outdated: isOutdated(version), hls: res.value.hls === true } : { problem: "status", status: res.status };
};

// filesCache keeps each torrent's files by address and hash: a torrent's
// files never change, so the list reads them once.
const filesCache = new Map();

const filesOf = async (url, hash, signal) => {
  const key = `${url} ${hash}`;
  if (filesCache.has(key)) return { value: filesCache.get(key) };
  const res = await call(url, `${hashPath(hash)}/files`, { signal });
  if (!res.problem && Array.isArray(res.value) && res.value.length) filesCache.set(key, res.value);
  return res;
};

// withFiles is a torrent summary with its files, once seedpipe knows them
// (file_count > 0; a magnet still resolving has none).
const withFiles = async (url, summary, signal) => {
  if (!(summary?.file_count > 0)) return summary;
  const files = await filesOf(url, summary.info_hash, signal);
  return Array.isArray(files.value) ? { ...summary, files: files.value } : summary;
};

// maxListed is how many torrents the page relays (internal/web's
// maxTorrents): a bigger library shows its first ones.
const maxListed = 500;

// list is the torrents seedpipe holds, page by page, each with its files,
// then the magnets it is still resolving and those it gave up on (state
// "failed"), up to maxListed: { value } or a problem.
export const list = async (url, signal) => {
  const out = [];
  const seen = new Set();
  let cursor = "";
  for (let page = 0; page < 20; page++) {
    const query = new URLSearchParams({ limit: String(maxListed) });
    if (cursor) query.set("cursor", cursor);
    const res = await call(url, `api/v1/torrents?${query}`, { signal });
    if (res.problem) return res;
    if (!Array.isArray(res.value)) return { problem: "status", status: res.status };
    for (const summary of res.value) {
      out.push(await withFiles(url, summary, signal));
      seen.add(summary.info_hash);
    }
    cursor = res.headers?.get("X-Next-Cursor") || "";
    if (!cursor || !res.value.length || out.length >= maxListed) break;
  }
  const adds = await call(url, "api/v1/adds", { signal });
  for (const job of Array.isArray(adds.value) ? adds.value : []) {
    if (seen.has(job?.info_hash)) continue;
    if (job?.state === "resolving") out.push({ info_hash: job.info_hash, file_count: 0 });
    if (job?.state === "failed") out.push({ info_hash: job.info_hash, file_count: 0, state: "failed" });
  }
  return { value: out.slice(0, maxListed) };
};

// torrent is one torrent with its files: { value } or a problem; a torrent
// seedpipe does not hold is status 404.
export const torrent = async (url, hash, signal) => {
  const res = await call(url, hashPath(hash), { signal });
  if (res.problem) return res;
  if (res.value?.info_hash !== hash) return { problem: "status", status: 200 };
  return { value: await withFiles(url, res.value, signal) };
};

// live is torrent with its live stats (seedpipe's …/status) as status; a
// seedpipe that cannot give them leaves it out.
export const live = async (url, hash, signal) => {
  const [res, stats] = await Promise.all([torrent(url, hash, signal), call(url, `${hashPath(hash)}/status`, { signal })]);
  return res.value && stats.value ? { value: { ...res.value, status: stats.value } } : res;
};

// mediaCache keeps each file's media info once seedpipe has read its header:
// a file never changes, and its header leaves seedpipe's memory later.
const mediaCache = new Map();

// media is what a file (numbered from 1) is, seedpipe's MediaInfo, or null.
export const media = async (url, hash, index, signal) => {
  const key = `${url} ${hash} ${index}`;
  if (mediaCache.has(key)) return mediaCache.get(key);
  const { value = null } = await call(url, `${hashPath(hash)}/files/${index - 1}/info`, { signal });
  if (value?.header_resident === true) mediaCache.set(key, value);
  return value;
};

// linkFor is link as seedpipe takes it: an info-hash alone only in hex, a
// base32 one in a magnet, in upper case.
const linkFor = (link) =>
  /^[a-z2-7]{32}$/i.test(link)
    ? `magnet:?xt=urn:btih:${link.toUpperCase()}`
    : link.replace(/^(magnet:\?(?:.*&)?xt=urn:btih:)([a-z2-7]{32})(?=&|$)/i, (_, start, hash) => start + hash.toUpperCase());

const tmdbPage = (type, id) => `https://www.themoviedb.org/${type}/${id}`;

// add sends a link or a .torrent file, with the title it was added for:
// { hash } or a problem. seedpipe holds a magnet's add for wait_seconds (20
// when not told), then answers 503 with its add job and keeps resolving it:
// that is added, and the list shows it.
export const add = async (url, { link, file, title, poster, mediaId, mediaType }, signal) => {
  const meta = {};
  if (title) meta.title = title;
  if (poster) meta.poster_url = poster;
  if (Number.isSafeInteger(mediaId) && mediaId > 0 && ["movie", "tv"].includes(mediaType)) {
    meta.category = mediaType === "tv" ? "series" : "movie";
    meta.description_url = tmdbPage(mediaType, mediaId);
  }
  let init;
  if (file) {
    const body = new FormData();
    body.append("torrent", file, file.name);
    for (const [k, v] of Object.entries(meta)) body.append(k, v);
    init = { method: "POST", body };
  } else {
    init = { method: "POST", json: { link: linkFor(link), ...meta } };
  }
  const res = await call(url, `api/v1/torrents${file ? "" : "?wait_seconds=3"}`, { ...init, signal, timeout: 30000, ok: [503] });
  if (res.problem) return res;
  if (res.status === 503) {
    const job = /\/api\/v1\/adds\/([a-f0-9]{40})$/i.exec(res.headers?.get("Location") || "");
    return job ? { hash: job[1].toLowerCase() } : { problem: "status", status: 503 };
  }
  const hash = res.value?.info_hash;
  return /^[a-f0-9]{40}$/i.test(hash || "") ? { hash } : { problem: "status", status: res.status };
};

// remove deletes a torrent (and cancels a magnet still resolving).
export const remove = (url, hash) => call(url, hashPath(hash), { method: "DELETE", read: () => null });

// signed is the absolute address of a link seedpipe signed (a root path).
const signed = (url, path) => (typeof path === "string" && path.startsWith("/") ? new URL(path, `${url}/`).href : "");

// streamLink is a signed link to a torrent's file (numbered from 1, as
// Moviestracker's are; seedpipe's from 0) that a <video>, VLC or a TV
// can open without the token: { value } or a problem.
export const streamLink = async (url, hash, index) => {
  const res = await call(url, `${hashPath(hash)}/playback`, { method: "POST", json: { file: index - 1, ttl_seconds: linkSeconds } });
  if (res.problem) return res;
  const link = signed(url, res.value?.path);
  return link ? { value: link } : { problem: "status", status: res.status };
};

// playlist is the text of a signed M3U playlist of a torrent's files:
// { value } or a problem. Asking for the link loads and plays nothing.
export const playlist = async (url, hash) => {
  const res = await call(url, `${hashPath(hash)}/playback`, { method: "POST", json: { ttl_seconds: linkSeconds } });
  if (res.problem) return res;
  const link = signed(url, res.value?.path);
  return link ? call(url, link, { read: (list) => list.text() }) : { problem: "status", status: res.status };
};

// saveResume tells seedpipe where a file was left, in seconds. With the
// file's length, when the player knows it, seedpipe marks one left at its end
// watched.
export const saveResume = (url, hash, index, seconds, length) => {
  const json = { position_ms: Math.floor(seconds) * 1000 };
  const ms = Math.round(length * 1000);
  if (Number.isSafeInteger(ms) && ms > 0) json.duration_ms = ms;
  return call(url, `${hashPath(hash)}/files/${index - 1}/resume`, { method: "PUT", json, read: () => null });
};

// resumeAt is where seedpipe says a file was left, in whole seconds (0 if
// nowhere, or played to its end).
export const resumeAt = async (url, hash, index) => {
  const res = await call(url, `${hashPath(hash)}/files`);
  const file = Array.isArray(res.value) ? res.value.find((f) => f?.index === index - 1) : null;
  const ms = file?.resume_finished === true ? 0 : file?.resume_position_ms;
  return Number.isFinite(ms) && ms > 0 ? Math.floor(ms / 1000) : 0;
};

// Desktop HLS (seedpipe 0.7, serve --web-hls): seedpipe converts a Matroska
// file to HLS for a browser that cannot play it. Unlike the calls above,
// these reject with an Error whose problem is call's kind or one of their
// own: "busy" (both of seedpipe's sessions in use), "unconvertible" (no such
// torrent, or a file that is not .mkv or .mk3d), "unavailable" (HLS is off) and, for a
// session, "expired". The player consumes them as rejections.

// slugProblems are seedpipe's problem types the player tells apart.
const slugProblems = { "hls-busy": "busy", "not-convertible": "unconvertible", "hls-unavailable": "unavailable" };

// must is a call's value, or rejects with its problem.
const must = (res, missing = {}) => {
  if (!res.problem) return res.value;
  const problem = (res.problem === "status" && (slugProblems[res.slug] || missing[res.status])) || res.problem;
  throw Object.assign(new Error(res.error || `seedpipe: ${problem}`), { problem, status: res.status, slug: res.slug });
};

const fileHls = (hash, index) => `${hashPath(hash)}/files/${index - 1}`;
const sessionPath = (id) => `api/v1/hls/${encodeURIComponent(id)}`;
const malformed = (status) => Object.assign(new Error("seedpipe: unexpected answer"), { problem: "status", status });

// absolute makes a session's signed stream and subtitles paths absolute
// addresses on the seedpipe.
const absolute = (url, value) => {
  const out = { ...value };
  for (const key of ["stream", "subtitles"]) {
    if (key in out) out[key] = signed(url, out[key]);
  }
  return out;
};

// tracks is a file's (numbered from 1) Matroska tracks: { state: "pending" |
// "unavailable" | "ready", tracks: [{ id, kind, codec, language, name,
// default, forced, enabled, supported }] } as seedpipe lists them. While they
// are pending seedpipe is told to read the file: it reads nothing of a torrent
// it has only stored, as after a restart, until something loads it.
export const tracks = async (url, hash, index, signal) => {
  const res = await call(url, `${fileHls(hash, index)}/tracks`, { signal });
  const { state, tracks: list = [] } = must(res) ?? {};
  if (typeof state !== "string" || !Array.isArray(list)) throw malformed(res.status);
  if (state === "pending") await call(url, `${fileHls(hash, index)}/prebuffer`, { method: "POST", json: { seconds: 1 }, signal });
  return { state, tracks: list };
};

// hlsStart starts converting a file (numbered from 1) at startMs, with the
// audio track whose seedpipe id is audio (0: the default): { id, stream,
// subtitles }, the stream and subtitles prefix absolute signed addresses.
export const hlsStart = async (url, hash, index, { startMs = 0, audio = 0 } = {}, signal) => {
  const json = { start_ms: Math.max(0, Math.floor(startMs)) };
  if (audio > 0) json.audio = String(audio);
  const res = await call(url, `${fileHls(hash, index)}/hls`, { method: "POST", json, signal, timeout: 15000 });
  const value = must(res);
  const out = { id: value?.id, stream: signed(url, value?.stream), subtitles: signed(url, value?.subtitles) };
  if (typeof out.id !== "string" || !out.id || !out.stream) throw malformed(res.status);
  return out;
};

// hlsStatus is a session's state, seedpipe's own with its stream and
// subtitles prefix absolute and signed anew: { state: "starting" } |
// { state: "ready", stream, subtitles, start_ms, duration_ms, audio } |
// { state: "failed", error }. A session seedpipe no longer holds is "expired".
export const hlsStatus = async (url, id, signal) => {
  const res = await call(url, sessionPath(id), { signal });
  const value = must(res, { 404: "expired" });
  if (typeof value?.state !== "string") throw malformed(res.status);
  return absolute(url, value);
};

// hlsClose ends a session, even as the page unloads; it never rejects.
export const hlsClose = async (url, id) => {
  try {
    await call(url, sessionPath(id), { method: "DELETE", read: () => null, keepalive: true });
  } catch {
    // Closing is best effort: seedpipe ends an idle session after 45 s.
  }
};

// hlsRate tells seedpipe the playback rate, in percent (50 to 200), so the
// conversion keeps pace.
export const hlsRate = async (url, id, percent) => {
  const value = Math.min(200, Math.max(50, Math.round(percent)));
  must(await call(url, `${sessionPath(id)}/rate`, { method: "POST", json: { percent: value }, read: () => null }));
};

// hlsApi is the player's driver for one file's conversions, with the audio
// track chosen (0: the default).
export const hlsApi = (url, hash, index, audio = 0) => ({
  start: (startMs) => hlsStart(url, hash, index, { startMs, audio }),
  status: (id) => hlsStatus(url, id),
  close: (id) => hlsClose(url, id),
  rate: (id, percent) => hlsRate(url, id, percent),
});
