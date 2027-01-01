// The cloud web app's torrent-server client (internal/web): the visitor's own
// seedpipe is reached from their browser, never from the server, so these
// calls are the one part Datastar cannot make itself. seedpipe.js speaks
// seedpipe's API; this file gives the page its results as events on the
// element that asked: data-on:ts-status="$tsStatus = evt.detail".

import * as seedpipe from "./seedpipe.js";

// engine names the server the relayed JSON comes from (internal/web/engines.go).
const engine = "seedpipe";
const selectedKey = "mt-ts-selected";

// Moviestracker once streamed from TorrServers too and kept their logins
// here, and which engine each address was. Both go, once, with the pick of a
// server that was not a seedpipe: nothing streams from it any more.
const forgetTorrServers = () => {
  const done = "mt-seedpipe-only";
  try {
    if (localStorage.getItem(done)) return;
    const picked = localStorage.getItem(selectedKey);
    if (picked && localStorage.getItem(`mt-engine:${picked}`) !== engine) localStorage.removeItem(selectedKey);
    for (const key of Object.keys(localStorage)) {
      if (key.startsWith("mt-engine:") || key.startsWith("mt-ts-login:")) localStorage.removeItem(key);
    }
    localStorage.setItem(done, "1");
  } catch {
    // Storage blocked: nothing was kept.
  }
};
forgetTorrServers();

// tsSaveToken keeps a server's token in this browser; an empty one forgets it.
window.tsSaveToken = (url, token) => seedpipe.saveToken(url, token);

// tsKept is whether this browser keeps a token for the server at url.
window.tsKept = (url) => Boolean(seedpipe.readToken(url));

// tsEditToken keeps the token typed for the server saved at to, which was at
// url (empty: a new one). An empty token keeps the one it had.
window.tsEditToken = (url, to, token) => seedpipe.saveToken(to, token.trim() || (url ? seedpipe.readToken(url) : ""));

const tell = (el, name, detail) => el?.dispatchEvent(new CustomEvent(name, { detail }));

// latest is each element's request in flight: a newer one aborts it, so a
// slow answer from a server picked before never overwrites the current one.
const latest = new WeakMap();

const begin = (el, requests = latest) => {
  requests.get(el)?.abort();
  const ctl = new AbortController();
  requests.set(el, ctl);
  return ctl.signal;
};

// status is a full ts-status detail: Datastar merges an object assigned to a
// signal, so every field is always sent.
const status = (fields) => ({ checking: false, ok: false, version: "", outdated: false, hls: false, hlsKnown: false, problem: "", status: 0, ...fields });
const problemOf = (result) => ({ problem: result.problem || "", status: result.status || 0 });

// tsCheck asks the server at url for its version and whether it converts to
// HLS, then fires ts-status on el: { ok, version, outdated, hls, hlsKnown } or
// { ok: false, problem, status }. A newer check on el discards this one.
// Another event name keeps the file menu's readiness apart.
//
// It fires nothing before its first await: called from a data-effect, an
// event handled synchronously would make the effect depend on the signals
// the handler sets ($tsStatus), and every answer would start another check.
window.tsCheck = async (el, url, event = "ts-status") => {
  if (!url) return;
  const signal = begin(el);
  await Promise.resolve();
  if (signal.aborted) return;
  tell(el, event, status({ checking: true }));
  const res = await seedpipe.check(url, signal);
  if (signal.aborted) return;
  tell(el, event, res.problem ? status(problemOf(res)) : status({ ok: true, version: res.version, outdated: res.outdated === true, hls: res.hls === true, hlsKnown: true }));
};

// shown is the list each element last reported, so an unchanged list is not
// posted again.
const shown = new WeakMap();

// tsList reads the server's torrents and, when they changed since el last
// reported them (or force), fires ts-torrents on el with them; the page
// posts them to the server, which renders them. Like tsCheck, it fires
// nothing before its first await.
window.tsList = async (el, url, force = false) => {
  if (!url) return;
  const signal = begin(el);
  await Promise.resolve();
  if (signal.aborted) return;
  const list = await seedpipe.list(url, signal);
  if (signal.aborted || list.problem || !Array.isArray(list.value)) return;
  const key = `${url} ${JSON.stringify(list.value)}`;
  if (!force && shown.get(el) === key) return;
  shown.set(el, key);
  tell(el, "ts-torrents", { engine, torrents: list.value });
};

// tsRemoveTorrent removes a torrent and returns whether it is gone: one the
// server did not have counts too. It then lists the server's torrents again,
// unless another was picked meanwhile (the page keeps the pick in
// localStorage): that one's list is already being read.
window.tsRemoveTorrent = async (el, url, hash) => {
  if (!url) return false;
  const res = await seedpipe.remove(url, hash);
  if (res.problem && res.status !== 404) return false;
  let picked = url;
  try {
    picked = localStorage.getItem(selectedKey) ?? url;
  } catch {
    // Storage blocked: assume the pick did not change.
  }
  if (picked === url) await window.tsList(el, url, true);
  return true;
};

const webAddress = (value) => {
  try {
    const url = new URL(value);
    return ["http:", "https:"].includes(url.protocol) && !url.username && !url.password;
  } catch {
    return false;
  }
};

const torrentLink = (value) => {
  if (webAddress(value) || /^(?:[a-f0-9]{40}|[a-z2-7]{32})$/i.test(value)) return true;
  try {
    const url = new URL(value);
    return url.protocol === "magnet:" && url.searchParams.getAll("xt").some((xt) => /^urn:btih:(?:[a-f0-9]{40}|[a-z2-7]{32})$/i.test(xt));
  } catch {
    return false;
  }
};

// A server selection change cancels the old form operation. Like tsCheck,
// this reports after an await so a data-effect never tracks its own result.
const adding = new WeakMap();

window.tsResetAdd = async (el) => {
  adding.delete(el);
  const signal = begin(el);
  await Promise.resolve();
  if (!signal.aborted) tell(el, "ts-added", { adding: false, ok: false, problem: "", status: 0 });
};

// addAll adds jobs ({ link } or { file }) a few at a time and returns their
// results in order. seedpipe downloads two .torrent files at a time, and a link
// that waits for its turn loses that time. Once it answers nothing at all, the
// rest are not tried.
const addAll = async (jobs, add, signal) => {
  const results = [];
  let answered = 0;
  let silent = null;
  const run = async (i) => {
    const before = answered;
    results[i] = silent ?? (await add(jobs[i]));
    if (results[i].problem !== "timeout") answered++;
    else if (answered === before) silent = results[i];
  };
  const work = (queue, width) =>
    Promise.all(Array.from({ length: width }, async () => {
      while (queue.length && !signal.aborted) await run(queue.shift());
    }));
  const web = [], others = [];
  jobs.forEach(({ link }, i) => (/^http/i.test(link ?? "") ? web : others).push(i));
  await Promise.all([work(web, 2), work(others, 4)]);
  return results;
};

// tsAddTorrent sends the form's torrents straight to the user's server.
// Datastar owns the progress, errors and list refresh through ts-added events.
window.tsAddTorrent = async (el, url, { link = "", title = "", poster = "", file, links, files, mediaId, mediaType } = {}) => {
  if (adding.has(el)) return;
  const signal = begin(el);
  adding.set(el, signal);
  try {
    await Promise.resolve();
    if (signal.aborted) return;
    tell(el, "ts-added", { adding: true, ok: false, problem: "", status: 0 });
    link = link.trim();
    title = title.trim();
    poster = poster.trim();
    const batch = links !== undefined || files !== undefined;
    const jobs = batch
      ? [...(links || "").split(/[\r\n]+/).map(link => link.trim().replace(/^["']|["']$/g," ").trim()).filter(Boolean).map(link => ({link})), ...Array.from(files || []).map(file => ({file}))]
      : [{link,file}];
    const refused = [], failed = [], accepted = [];
    const validContext = webAddress(url) && (!poster || webAddress(poster));
    let fileCount = 0;
    for (const job of jobs) {
      let valid = validContext;
      if (job.file) {
        valid = valid && !job.link && ++fileCount <= 20 && /\.torrent$/i.test(job.file.name) && job.file.size > 0 && job.file.size <= (4 << 20);
        if (valid) valid = (await job.file.slice(0,1).text().catch(()=>"")) === "d";
      } else { valid = valid && torrentLink(job.link); }
      if (valid) accepted.push(job);
      else refused.push((job.file?.name || job.link || "").slice(0,512));
    }
    if (signal.aborted) return;
    if (!accepted.length) {
      tell(el, "ts-added", { adding: false, ok: false, problem: "input", status: 0, added:0, refused, failed, engine });
      return;
    }
    if (accepted.length > 1) title = poster = "";
    let addedCount = 0, failure = {};
    const results = await addAll(accepted, ({ link, file }) => seedpipe.add(url, { link, file, title, poster, mediaId, mediaType }, signal), signal);
    if (signal.aborted) return;
    accepted.forEach(({ link, file }, i) => {
      if (results[i].problem) {
        failed.push((file?.name || link).slice(0, 512));
        failure = results[i];
      } else addedCount++;
    });
    tell(el, "ts-added", { adding: false, ok: addedCount > 0 && !refused.length && !failed.length, problem: failure.problem || (refused.length ? "input" : ""), status: failure.status || 0, added:addedCount, refused, failed, engine });
  } finally {
    if (adding.get(el) === signal) adding.delete(el);
  }
};

// Player reads go from the browser to the user's server; their events carry
// media data only. Datastar posts those to the cloud for rendering.
const playerLoads = new WeakMap();
const hashOK = (hash) => /^[a-f0-9]{40}$/i.test(hash);
const fileOK = (url, hash, index) => webAddress(url) && hashOK(hash) && Number.isSafeInteger(index) && index > 0;

// tracksWithin is how long the header of a file may take to arrive, in ms (as
// in handleTorrentServerTracks): a conversion cannot start before it either.
const tracksWithin = 20000;

// readTracks reads the tracks seedpipe can convert, asking again while it
// still reads the file's header (it holds each answer for up to 3 s while it
// waits for it). null when it cannot tell: the conversion then plays the
// file's default audio.
const readTracks = async (url, hash, index, signal) => {
  const until = Date.now() + tracksWithin;
  while (Date.now() < until && !signal.aborted) {
    let tracks;
    try {
      tracks = await seedpipe.tracks(url, hash, index, signal);
    } catch {
      return null;
    }
    if (tracks.state === "ready") return tracks;
    if (tracks.state !== "pending") return null;
    await new Promise((resolve) => setTimeout(resolve, 250));
  }
  return null;
};

// filePath is a file's path as one string: seedpipe lists its parts.
const filePath = (file) => [].concat(file?.path ?? []).join("/");

// tsPlayerLoad reads what the player needs of a file (numbered from 1;
// seedpipe's from 0) and fires ts-player with it. A torrent or file the
// server no longer has is "missing": the page then leads back to its sources
// instead of a broken player.
window.tsPlayerLoad = async (el, url, hash, index, kind, nonce) => {
  if (!fileOK(url, hash, index) || !["direct", "hls"].includes(kind)) return;
  const signal = begin(el, playerLoads);
  await Promise.resolve();
  if (signal.aborted) return;
  let result = await seedpipe.live(url, hash, signal);
  if (signal.aborted) return;
  const files = result.value?.files;
  const file = files?.find((f) => f.index === index - 1);
  if ((result.problem === "status" && result.status === 404) || (files?.length && !file)) result = { problem: "missing", status: 404 };
  // seedpipe converts only MKV files (MK3D is one in 3D): others play Direct.
  // A file whose name could not be read may be one: seedpipe then says if it
  // converts.
  const mkv = !file || /\.mk(v|3d)$/i.test(filePath(file));
  const [tracks, media] = result.problem
    ? [null, null]
    : await Promise.all([kind === "hls" && mkv ? readTracks(url, hash, index, signal) : null, seedpipe.media(url, hash, index, signal)]);
  if (signal.aborted) return;
  tell(el, "ts-player", { engine, hash, index, kind, nonce, mkv, torrent: result.value || null, tracks, media, ...problemOf(result) });
};

// tsFindFile is the number of the file that was watched as number and path,
// by the path: another server, such as the TorrServers Moviestracker once
// used, may number a torrent's files in another order and start their paths
// with the torrent's name. It is number when no file tells otherwise.
window.tsFindFile = async (url, hash, number, path) => {
  if (!path || !fileOK(url, hash, number)) return number;
  const { value } = await seedpipe.torrent(url, hash);
  const numbers = new Map((value?.files || []).map((f) => [filePath(f), f.index + 1]));
  const own = numbers.get(path);
  if (value?.name && path.startsWith(`${value.name}/`)) {
    const inside = numbers.get(path.slice(value.name.length + 1));
    if (inside && own !== number) return inside;
  }
  if (own) return own;
  for (let rest = path; rest.includes("/"); ) {
    rest = rest.slice(rest.indexOf("/") + 1);
    if (numbers.has(rest)) return numbers.get(rest);
  }
  return number;
};

// The server keeps where each file was left for its other players. Both
// calls are best effort.
window.tsViewedSet = (url, hash, index, seconds, length) =>
  fileOK(url, hash, index) && seconds >= 0 ? seedpipe.saveResume(url, hash, index, seconds, length) : Promise.resolve();

window.tsTimecode = async (url, hash, index) => (fileOK(url, hash, index) ? seedpipe.resumeAt(url, hash, index) : 0);

const playerSessions = new WeakMap();
const playerLeases = new WeakMap();

window.tsPlayerRelease = (el) => {
  playerLeases.delete(el);
  playerSessions.get(el)?.tick?.abort();
  playerSessions.delete(el);
};

window.tsPlayerCancel = (el) => {
  playerLoads.get(el)?.abort();
  window.tsPlayerRelease(el);
};

// tsPlayerLease is what the player plays a file from: { file, direct,
// stream } with a link seedpipe signed, as a <video> cannot send the token;
// for HLS, session drives the conversion instead of stream. null when el
// already plays it, or it was closed or changed meanwhile.
window.tsPlayerLease = async (el, url, hash, index, kind, audio) => {
  if (!fileOK(url, hash, index) || !["direct", "hls"].includes(kind) || !Number.isSafeInteger(audio) || audio < 0) return null;
  const key = JSON.stringify([url, hash, index, kind, audio]);
  if (playerSessions.get(el)?.key === key) return null;
  window.tsPlayerRelease(el);
  const lease = {};
  playerLeases.set(el, lease);
  await Promise.resolve();
  if (playerLeases.get(el) !== lease) return null;
  const session = { key, url, hash, index, kind, audio };
  playerSessions.set(el, session);
  const link = await seedpipe.streamLink(url, hash, index);
  if (playerSessions.get(el) !== session) return null;
  if (!link.value) {
    // Forget this lease, so a retry asks seedpipe again.
    playerSessions.delete(el);
    tell(el, "ts-player-stats", { engine, hash, index, kind, torrent: null, media: null, ...problemOf(link) });
    return null;
  }
  const links = { direct: link.value, file: `${hash}:${index}`, stream: link.value };
  return kind === "hls" ? { ...links, stream: "", session: seedpipe.hlsApi(url, hash, index, audio) } : links;
};

// tsFileLink is a link to a torrent's file that VLC, a TV or a copied link
// opens without the token: seedpipe signs it (it lives seedpipe.linkSeconds).
// '' when there is none.
window.tsFileLink = async (url, hash, index) => (fileOK(url, hash, index) && (await seedpipe.streamLink(url, hash, index)).value) || "";

// tsPlayerTick reads the playing file's live figures and fires
// ts-player-stats with them; one still being read is not asked again.
window.tsPlayerTick = async (el) => {
  const session = playerSessions.get(el);
  if (!session || session.tick) return;
  const { url, hash, index, kind } = session;
  const ctl = new AbortController();
  session.tick = ctl;
  try {
    const [torrent, media] = await Promise.all([seedpipe.live(url, hash, ctl.signal), seedpipe.media(url, hash, index, ctl.signal)]);
    if (ctl.signal.aborted || playerSessions.get(el) !== session) return;
    tell(el, "ts-player-stats", { engine, hash, index, kind, torrent: torrent.value || null, media, ...problemOf(torrent) });
  } finally {
    if (session.tick === ctl) session.tick = null;
  }
};

const fileLoads = new WeakMap();

window.tsPlayerFiles = async (el, url, hash) => {
  if (!webAddress(url) || !hashOK(hash)) return;
  const signal = begin(el, fileLoads);
  const result = await seedpipe.torrent(url, hash, signal);
  if (signal.aborted) return;
  tell(el, "ts-files", { engine, url, hash, index: 1, kind: "direct", torrent: result.value || null, ...problemOf(result) });
};

// tsDownloadPlaylist saves a torrent's playlist: seedpipe signs its links, so
// it is saved as seedpipe sends it. It is whether that worked.
window.tsDownloadPlaylist = async (url, hash) => {
  if (!webAddress(url) || !hashOK(hash)) return false;
  const list = await seedpipe.playlist(url, hash);
  if (typeof list.value !== "string") return false;
  const href = URL.createObjectURL(new Blob([list.value], { type: "audio/x-mpegurl" }));
  const anchor = document.createElement("a");
  anchor.href = href;
  anchor.download = `${hash}.m3u8`;
  anchor.click();
  URL.revokeObjectURL(href);
  return true;
};
