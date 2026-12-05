// The cloud web app's seedpipe client: the visitor's own seedpipe is reached
// from their browser, never from Moviestracker's server, like TorrServer in
// torrserver.js, which hands calls here for a server that is a seedpipe.
// It returns seedpipe's own JSON (docs/openapi.yaml in
// github.com/lieranderl/seedpipe); internal/seedpipe maps what the page
// relays. It knows nothing of TorrServer.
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

const readToken = (url) => {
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

// detail is seedpipe's reason from its problem+json body.
const detail = async (res) => {
  try {
    const p = await res.json();
    return typeof p?.detail === "string" ? p.detail.slice(0, 500) : "";
  } catch {
    return "";
  }
};

// call is a request to the seedpipe at url, answered with { value, headers }
// or a problem in torrserver.js's terms: "mixed" (an http address on an https
// page, not this computer), "unreachable" (not running, the page's origin not
// allowed with --cors-origin, or its certificate not trusted), "login" (no
// token, a wrong one, or too many wrong ones: 401, 403, 429), "timeout",
// "status" (with seedpipe's reason as error), or "aborted".
const call = async (url, path, { method = "GET", body, json, read = (res) => res.json(), signal, timeout = timeoutMs, ok = [] } = {}) => {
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
    const res = await fetch(target, { method, headers, body, signal: ctl.signal });
    if ([401, 403, 429].includes(res.status)) return { problem: "login", status: res.status };
    if (!res.ok && !ok.includes(res.status)) return { problem: "status", status: res.status, error: await detail(res), headers: res.headers };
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

// check is seedpipe's version: { version } or a problem.
export const check = async (url, signal) => {
  const res = await call(url, "api/v1/status", { signal });
  if (res.problem) return res;
  const version = typeof res.value?.version === "string" ? res.value.version : "";
  return version ? { version: `seedpipe ${version}` } : { problem: "status", status: res.status };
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
// then the magnets it is still resolving, up to maxListed: { value } or a
// problem.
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
    if (job?.state === "resolving" && !seen.has(job.info_hash)) out.push({ info_hash: job.info_hash, file_count: 0 });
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

const tmdbPage = (type, id) => `https://www.themoviedb.org/${type}/${id}`;

// add sends a link or a .torrent file, with the title it was added for:
// { hash } or a problem. A magnet seedpipe keeps resolving after its wait
// answers 503 with its add job: that is added, and the list shows it.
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
    init = { method: "POST", json: { link, ...meta } };
  }
  const res = await call(url, "api/v1/torrents", { ...init, signal, timeout: 30000, ok: [503] });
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
// { value } or a problem.
export const playlist = async (url, hash) => {
  const play = await call(url, "api/v1/play", { method: "POST", json: { link: hash, ttl_seconds: linkSeconds }, timeout: 30000 });
  if (play.problem) return play;
  if (typeof play.value?.playlist !== "string") return { problem: "status", status: play.status };
  return call(url, play.value.playlist, { read: (res) => res.text() });
};

// saveResume tells seedpipe where a file was left, in seconds.
export const saveResume = (url, hash, index, seconds) =>
  call(url, `${hashPath(hash)}/files/${index - 1}/resume`, { method: "PUT", json: { position_ms: Math.floor(seconds) * 1000 }, read: () => null });

// resumeAt is where seedpipe says a file was left, in whole seconds (0 if
// nowhere).
export const resumeAt = async (url, hash, index) => {
  const res = await call(url, `${hashPath(hash)}/files`);
  const ms = Array.isArray(res.value) ? res.value.find((f) => f?.index === index - 1)?.resume_position_ms : 0;
  return Number.isFinite(ms) && ms > 0 ? Math.floor(ms / 1000) : 0;
};
