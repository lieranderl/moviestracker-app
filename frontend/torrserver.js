// The cloud web app's TorrServer client (internal/web): the visitor's own
// TorrServer is reached from their browser, never from the server, so these
// calls are the one part Datastar cannot make itself (Basic auth, TorrServer's
// JSON API). Results go back to Datastar as events on the element that asked:
// data-on:ts-status="$tsStatus = evt.detail".
//
// A TorrServer's login stays in this browser (localStorage, by address).
//
// A server may be a seedpipe instead (store.EngineSeedpipe): which engine
// each address is stays in this browser too, and its calls go to
// seedpipe.js, which knows nothing of TorrServer. Dropping TorrServer later
// leaves only those branches.

import * as seedpipe from "./seedpipe.js";

const engineKey = (url) => `mt-engine:${url}`;

// engineOf is the engine of the server at url: "seedpipe", or "" for
// TorrServer.
const engineOf = (url) => {
  try {
    return localStorage.getItem(engineKey(url)) === "seedpipe" ? "seedpipe" : "";
  } catch {
    return "";
  }
};
const isSeedpipe = (url) => Boolean(url) && engineOf(url) === "seedpipe";

// tsSaveEngine keeps which engine the server at url is; the page writes it
// wherever it learns the servers (the selector, a server just added).
window.tsSaveEngine = (url, engine) => {
  try {
    if (engine === "seedpipe") localStorage.setItem(engineKey(url), engine);
    else localStorage.removeItem(engineKey(url));
  } catch {
    // Storage blocked: the server is taken for a TorrServer.
  }
};

// tsSaveEngines keeps the engines of the user's servers ({url: engine}).
window.tsSaveEngines = (engines) => {
  for (const [url, engine] of Object.entries(engines || {})) window.tsSaveEngine(url, engine);
};

// tsSaveToken keeps a seedpipe's token in this browser; an empty one
// forgets it.
window.tsSaveToken = (url, token) => seedpipe.saveToken(url, token);

const loginKey = (url) => `mt-ts-login:${url}`;
const timeoutMs = 6000;

const readLogin = (url) => {
  try {
    return JSON.parse(localStorage.getItem(loginKey(url)) || "null");
  } catch {
    return null;
  }
};

// tsSaveLogin keeps a TorrServer's login in this browser; an empty user
// forgets it.
window.tsSaveLogin = (url, user, pass) => {
  try {
    if (user) localStorage.setItem(loginKey(url), JSON.stringify({ user, pass: pass || "" }));
    else localStorage.removeItem(loginKey(url));
  } catch {
    // Storage blocked: the login lasts until the page closes.
  }
};

// tsForgetLogin forgets a server's login (or token) and engine in this
// browser.
window.tsForgetLogin = (url) => {
  window.tsSaveLogin(url, "", "");
  seedpipe.saveToken(url, "");
  window.tsSaveEngine(url, "");
};

// tsKept is what this browser keeps to sign in to the server at url, for
// the form that edits it: a TorrServer's username, and only whether a
// password (or a seedpipe's token) is kept.
window.tsKept = (url) => {
  if (isSeedpipe(url)) return { user: "", secret: Boolean(seedpipe.readToken(url)) };
  const login = readLogin(url);
  return { user: login?.user || "", secret: Boolean(login?.pass) };
};

// tsEditLogin keeps the login (or token) typed for the server saved at to,
// which was at url (empty: a new one). An empty token keeps the one it had,
// as does an empty password while the username is the same; an empty username
// forgets the login. The login at url stays (see tsForgetLogin).
window.tsEditLogin = (url, to, engine, { user = "", pass = "", token = "" }) => {
  window.tsSaveEngine(to, engine);
  if (engine === "seedpipe") {
    seedpipe.saveToken(to, token.trim() || seedpipe.readToken(url));
    return;
  }
  const kept = readLogin(url);
  const name = user.trim();
  window.tsSaveLogin(to, name, pass || (kept?.user === name ? kept.pass : ""));
};

// base64 encodes text as UTF-8, so logins beyond Latin-1 (Cyrillic) work;
// btoa alone takes Latin-1 only.
const base64 = (text) => btoa(String.fromCharCode(...new TextEncoder().encode(text)));

const headers = (url) => {
  const login = readLogin(url);
  return login ? { Authorization: `Basic ${base64(`${login.user}:${login.pass}`)}` } : {};
};

// call is a request to the TorrServer at url whose body read reads, answered
// with { value } or a problem the page explains: "mixed" (an http address on
// an https page, not this computer), "unreachable" (not running, blocked, or
// its certificate not trusted), "login" (it wants a login), "timeout",
// "status", or "aborted" (signal: a newer request replaced this one). The
// timeout covers reading the body too. With refusal, a "status" problem
// carries TorrServer's reason ({"error": "…"}) as error.
const call = async (url, path, { init = {}, read = (res) => res.text(), signal, timeout = timeoutMs, refusal = false } = {}) => {
  const target = new URL(path, `${url}/`);
  const local = ["localhost", "127.0.0.1", "[::1]"].includes(target.hostname);
  if (window.location.protocol === "https:" && target.protocol === "http:" && !local) {
    return { problem: "mixed" };
  }
  const ctl = new AbortController();
  const abort = () => ctl.abort();
  signal?.addEventListener("abort", abort);
  const timer = setTimeout(abort, timeout);
  try {
    const res = await fetch(target, { ...init, headers: { ...headers(url), ...init.headers }, signal: ctl.signal });
    if (res.status === 401) return { problem: "login", status: 401 };
    if (!res.ok && refusal) return { problem: "status", status: res.status, error: await reason(res) };
    if (!res.ok) return { problem: "status", status: res.status };
    return { value: await read(res) };
  } catch (err) {
    if (signal?.aborted) return { problem: "aborted" };
    return { problem: err.name === "AbortError" ? "timeout" : "unreachable" };
  } finally {
    clearTimeout(timer);
    signal?.removeEventListener("abort", abort);
  }
};

// reason is why TorrServer refused a request, from its {"error": "…"} body.
const reason = async (res) => {
  try {
    const { error } = await res.json();
    return typeof error === "string" ? error.slice(0, 500) : "";
  } catch {
    return "";
  }
};

const tell = (el, name, detail) => el?.dispatchEvent(new CustomEvent(name, { detail }));

// latest is each element's request in flight: a newer one aborts it, so a
// slow answer from a server picked before never overwrites the current one.
const latest = new WeakMap();

const begin = (el) => {
  latest.get(el)?.abort();
  const ctl = new AbortController();
  latest.set(el, ctl);
  return ctl.signal;
};

// status is a full ts-status detail: Datastar merges an object assigned to a
// signal, so every field is always sent.
// hlsSession: the server's HLS is a session the player drives (seedpipe).
const status = (fields) => ({ checking: false, ok: false, version: "", hls: false, hlsKnown: false, hlsSession: false, problem: "", status: 0, ...fields });

// canConvert says whether a -gst build's GStreamer works: its /gst/echo
// answers 200 with a health report ({"gstreamer": {"works": true}, …});
// other builds have no /gst/echo (404). Any other answer leaves it unknown:
// { hls, hlsKnown }.
const canConvert = async (url, signal) => {
  const gst = await call(url, "gst/echo", { read: (res) => res.json(), signal });
  if (gst.status === 404) return { hls: false, hlsKnown: true };
  if (gst.problem || !gst.value?.gstreamer || typeof gst.value.gstreamer !== "object" || Array.isArray(gst.value.gstreamer) || typeof gst.value.gstreamer.works !== "boolean") return { hls: false, hlsKnown: false };
  return { hls: gst.value.gstreamer.works === true, hlsKnown: true };
};

// tsCheck asks the TorrServer at url for its version and whether it can
// convert to HLS, then fires ts-status on el: { ok, version, hls, hlsKnown } or
// { ok: false, problem, status }. A newer check on el discards this one.
//
// It fires nothing before its first await: called from a data-effect, an
// The optional event keeps file-menu readiness separate while sharing cancellation.
// An event handled synchronously would make the effect depend on the signals
// the handler sets ($tsStatus), and every answer would start another check.
window.tsCheck = async (el, url, event = "ts-status") => {
  if (!url) return;
  const signal = begin(el);
  await Promise.resolve();
  if (signal.aborted) return;
  tell(el, event, status({ checking: true }));
  if (isSeedpipe(url)) {
    const sp = await seedpipe.check(url, signal);
    if (signal.aborted) return;
    tell(el, event, sp.problem ? status({ problem: sp.problem, status: sp.status || 0 }) : status({ ok: true, version: sp.version, hls: sp.hls === true, hlsKnown: true, hlsSession: true }));
    return;
  }
  const echo = await call(url, "echo", { signal });
  if (signal.aborted) return;
  if (echo.problem) {
    tell(el, event, status({ problem: echo.problem, status: echo.status || 0 }));
    return;
  }
  const hls = await canConvert(url, signal);
  if (signal.aborted) return;
  tell(el, event, status({ ok: true, version: echo.value.trim(), ...hls }));
};

// shown is the list each element last reported, so an unchanged list is not
// posted again.
const shown = new WeakMap();

// tsList reads the TorrServer's torrents and, when they changed since el
// last reported them (or force), fires ts-torrents on el with them; the page
// posts them to the server, which renders them. Like tsCheck, it fires
// nothing before its first await.
window.tsList = async (el, url, force = false) => {
  if (!url) return;
  const signal = begin(el);
  await Promise.resolve();
  if (signal.aborted) return;
  const engine = engineOf(url);
  const list = engine === "seedpipe" ? await seedpipe.list(url, signal) : await call(url, "torrents", {
    init: { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ action: "list" }) },
    read: async (res) => { const value = await res.json(); return Array.isArray(value) ? value.map(withFiles) : value; },
    signal,
  });
  if (signal.aborted || list.problem || !Array.isArray(list.value)) return;
  const key = `${url} ${engine} ${JSON.stringify(list.value)}`;
  if (!force && shown.get(el) === key) return;
  shown.set(el, key);
  tell(el, "ts-torrents", { engine, torrents: list.value });
};

// tsSSL reads the HTTPS certificate of the TorrServer at url (MatriX.146 or
// later, started with --ssl) and, when it changed since el last reported it,
// fires ts-ssl on el with { url, status }: TorrServer's status, or null when
// there is none to show (no url, no HTTPS, an older TorrServer, no answer);
// the page posts it to the server, which renders it. Like tsCheck, it fires nothing before its
// first await.
window.tsSSL = async (el, url) => {
  const signal = begin(el);
  await Promise.resolve();
  if (signal.aborted) return;
  const st = url && !isSeedpipe(url) ? await call(url, "ssl/status", { read: (res) => res.json(), signal }) : {};
  if (signal.aborted) return;
  showSSL(el, url, st.value?.enabled === true ? st.value : null);
};

// showSSL fires ts-ssl on el with the certificate status of the TorrServer
// at url, unless el already showed it: the page shows it only while url is
// still the one picked.
const showSSL = (el, url, status) => {
  const key = `${url} ${JSON.stringify(status)}`;
  if (shown.get(el) === key) return;
  shown.set(el, key);
  tell(el, "ts-ssl", { url, status });
};

// sslChanges are TorrServer's certificate changes (MatriX.146), by action.
const sslChanges = {
  upload: ({ cert, key }) => {
    if (!(cert instanceof Blob) || !(key instanceof Blob) || !cert.size || !key.size) return null;
    const body = new FormData();
    body.append("cert", cert, cert.name || "cert.pem");
    body.append("key", key, key.name || "key.pem");
    return { path: "ssl/upload", init: { method: "POST", body } };
  },
  paths: ({ cert = "", key = "" }) => {
    if (!cert.trim() || !key.trim()) return null;
    const body = JSON.stringify({ cert: cert.trim(), key: key.trim() });
    return { path: "ssl/paths", init: { method: "POST", headers: { "Content-Type": "application/json" }, body } };
  },
  selfsigned: () => ({ path: "ssl/selfsigned", init: { method: "POST" } }),
  regenerate: () => ({ path: "ssl/regenerate", init: { method: "POST" } }),
};

// tsSSLChange changes the certificate of the TorrServer at url from this
// browser, so a private key never passes through Moviestracker: "upload"
// sends files ({cert, key}), "paths" names files on its machine ({cert,
// key}), "selfsigned" and "regenerate" go back to a self-signed one. It fires
// ts-ssl-change on el with { busy, ok, problem, status, error, url }, and
// ts-ssl with the certificate TorrServer serves afterwards (see showSSL).
window.tsSSLChange = async (el, url, action, fields = {}) => {
  const change = Object.hasOwn(sslChanges, action) && url && !isSeedpipe(url) ? sslChanges[action](fields) : undefined;
  if (change === undefined) return;
  const report = (detail) => tell(el, "ts-ssl-change", { busy: "", ok: false, problem: "", status: 0, error: "", url, ...detail });
  if (change === null) {
    report({ problem: "input" });
    return;
  }
  report({ busy: action });
  const res = await call(url, change.path, { init: change.init, read: (r) => r.json(), timeout: 30000, refusal: true });
  if (res.problem) {
    report({ problem: res.problem, status: res.status || 0, error: res.error || "" });
    return;
  }
  showSSL(el, url, res.value?.enabled === true ? res.value : null);
  report({ ok: true });
};

// tsSSLDownload saves the certificate (never the key) of the TorrServer at
// url, to trust it on a device; it needs this browser's login, so a plain
// link cannot fetch it.
window.tsSSLDownload = async (url) => {
  if (!webAddress(url) || isSeedpipe(url)) return;
  const res = await call(url, "ssl/cert", { read: (r) => r.blob() });
  if (!res.value) return;
  const href = URL.createObjectURL(res.value);
  const anchor = document.createElement("a");
  anchor.href = href;
  anchor.download = `${new URL(url).hostname}.crt`;
  anchor.click();
  URL.revokeObjectURL(href);
};

// tsTorrentAction asks the TorrServer to drop a torrent's cache ("drop") or
// remove it ("rem"), then lists its torrents again, unless another
// TorrServer was picked meanwhile (the page keeps the pick in
// localStorage): that one's list is already being read.
window.tsTorrentAction = async (el, url, action, hash) => {
  if (!url || !["drop", "rem"].includes(action)) return;
  if (isSeedpipe(url)) {
    // seedpipe frees a torrent's cache itself: only removing applies.
    if (action === "rem") await seedpipe.remove(url, hash);
  } else {
    await call(url, "torrents", {
      init: { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ action, hash }) },
    });
  }
  let picked = url;
  try {
    picked = localStorage.getItem("mt-ts-selected") ?? url;
  } catch {
    // Storage blocked: assume the pick did not change.
  }
  if (picked === url) await window.tsList(el, url, true);
};

// tsAddTorrent sends the form's torrent straight to TorrServer. Datastar
// owns the progress, errors and list refresh through ts-added events.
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
    if (url.protocol === "torrs:") return true;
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
      tell(el, "ts-added", { adding: false, ok: false, problem: "input", status: 0, added:0, refused, failed, engine: engineOf(url) });
      return;
    }
    if (accepted.length > 1) title = poster = "";
    let result = {}, addedCount = 0, failure = {};
    const toSeedpipe = isSeedpipe(url);
    for (const job of accepted) {
      const {link,file}=job;
      if (toSeedpipe) {
        result = await seedpipe.add(url, { link, file, title, poster, mediaId, mediaType }, signal);
        if (signal.aborted) return;
        if (result.problem) { failed.push((job.file?.name || job.link).slice(0,512)); failure = result; }
        else addedCount++;
        continue;
      }
      let path = "torrents";
      const metadata = Number.isSafeInteger(mediaId) && mediaId > 0 && ["movie", "tv"].includes(mediaType)
        ? { category: mediaType, data: JSON.stringify({ tmdb: { id: mediaId, type: mediaType } }) }
        : {};
      let init = {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ action: "add", link, title, poster, save_to_db: true, ...metadata }),
      };
      if (file) {
        const body = new FormData();
        body.append("file", file, file.name);
        body.append("save", "true");
        body.append("title", title);
        body.append("poster", poster);
        path = "torrent/upload";
        init = { method: "POST", body };
      }
      // Adding may wait for torrent metadata, unlike connection checks.
      result = await call(url, path, {
        init, signal, timeout: 30000,
        read: (res) => res.json().catch(() => null),
      });
      if (signal.aborted) return;
      // The upload endpoint can answer HTTP 200 with null when it rejected
      // the file. Only a returned torrent confirms it was actually added.
      if (!result.problem && !/^[a-f0-9]{40}$/i.test(result.value?.hash || "")) {
        result.problem = "status";
        result.status = 200;
      }
      if (result.problem) { failed.push((job.file?.name || job.link).slice(0,512)); failure = result; }
      else addedCount++;
    }
    tell(el, "ts-added", { adding: false, ok: addedCount > 0 && !refused.length && !failed.length, problem: failure.problem || (refused.length ? "input" : ""), status: failure.status || 0, added:addedCount, refused, failed, engine: engineOf(url) });
  } finally {
    if (adding.get(el) === signal) adding.delete(el);
  }
};

// Player reads are browser-to-TorrServer requests; their events contain media
// data only. Datastar posts those data to the cloud for rendering.
const playerLoads = new WeakMap();
const playerMedia = new WeakMap();
const hashOK = (hash) => /^[a-f0-9]{40}$/i.test(hash);
const playerProblem = (result) => ({ problem: result.problem || "", status: result.status || 0 });
const withFiles = (torrent) => {
  if (!torrent || typeof torrent !== "object") return null;
  if (!torrent.file_stats?.length && torrent.data) {
    try { torrent.file_stats = JSON.parse(torrent.data).TorrServer?.Files || []; } catch {}
  }
  return torrent;
};
const getTorrent = (url, hash, signal) => call(url, "torrents", {
  init: {method: "POST", headers: {"Content-Type":"application/json"}, body:JSON.stringify({action:"get",hash})},
  read: async (res) => {
    const torrent = withFiles(await res.json());
    if (!torrent || torrent.hash !== hash) throw new TypeError("Invalid torrent metadata");
    return torrent;
  }, signal,
});

// seedpipeTracks reads the audio and subtitle tracks seedpipe can convert in
// the probe's shape the player reads (Index is seedpipe's track id), asking
// again while seedpipe still reads the file's header. null when it cannot
// tell: the conversion then plays the file's default audio.
const seedpipeTracks = async (url, hash, index, signal) => {
  for (let attempt = 0; attempt < 6 && !signal.aborted; attempt++) {
    let tracks;
    try {
      tracks = await seedpipe.tracks(url, hash, index, signal);
    } catch {
      return null;
    }
    if (tracks.state === "ready") {
      const kinds = { audio: "audio", subtitle: "sub" };
      return {
        Container: "",
        Tracks: tracks.tracks
          .filter((t) => t.enabled && t.supported && kinds[t.kind] && /^[1-9][0-9]*$/.test(t.id))
          .map((t) => ({ Index: Number(t.id), Type: kinds[t.kind], Codec: t.codec || "", Title: t.name || "", Language: t.language || "" })),
      };
    }
    if (tracks.state !== "pending") return null;
    await new Promise((resolve) => setTimeout(resolve, 1000));
  }
  return null;
};

window.tsPlayerLoad = async (el, url, hash, index, kind, nonce) => {
  if (!webAddress(url) || !hashOK(hash) || !Number.isSafeInteger(index) || index < 1 || !["direct","hls"].includes(kind)) return;
  playerLoads.get(el)?.abort();
  const ctl = new AbortController();
  playerLoads.set(el, ctl);
  await Promise.resolve();
  if (ctl.signal.aborted) return;
  const engine = engineOf(url);
  if (engine === "seedpipe") {
    let result = await seedpipe.torrent(url, hash, ctl.signal);
    if (ctl.signal.aborted) return;
    // seedpipe numbers files from 0, Moviestracker from 1.
    if ((result.problem === "status" && result.status === 404) || (result.value?.files?.length && !result.value.files.some((f) => f.index === index - 1))) {
      result = { problem: "missing", status: 404 };
    }
    // seedpipe converts only MKV files: others play Direct. A file whose
    // name could not be read may be one: seedpipe then says if it converts.
    const named = result.value?.files?.find((f) => f.index === index - 1)?.path;
    const mkv = named == null || /\.mkv$/i.test([].concat(named).join("/"));
    const probe = !result.problem && kind === "hls" && mkv ? await seedpipeTracks(url, hash, index, ctl.signal) : null;
    if (ctl.signal.aborted) return;
    playerMedia.set(el, { url, hash, index, probe });
    tell(el, "ts-player", { engine, hash, index, kind, nonce, mkv, torrent: result.value || null, probe, ...playerProblem(result), probeProblem: "" });
    return;
  }
  let result = await getTorrent(url, hash, ctl.signal);
  if (ctl.signal.aborted) return;
  // TorrServer answered without the torrent, or listed the torrent's files
  // without this one (a torrent still fetching its metadata lists none):
  // the page leads back to its sources instead of a broken player.
  if ((result.problem === "status" && result.status === 404) || (result.value?.file_stats?.length && !result.value.file_stats.some((f) => f.id === index))) {
    result = { problem: "missing", status: 404 };
  }
  let probe = {value: null};
  if (!result.problem && kind === "hls") {
    probe = await call(url, `gst/${hash}/probe?index=${index}`, {signal:ctl.signal, read:res=>res.json(),timeout:30000});
  }
  if (ctl.signal.aborted) return;
  playerMedia.set(el,{url,hash,index,probe:probe.value || null});
  tell(el,"ts-player",{hash,index,kind,nonce,torrent:result.value || null,probe:probe.value || null,...playerProblem(result),probeProblem:probe.problem || ""});
};

// TorrServer (MatriX.142+) keeps where each file was left for its other
// players, when its TrackTimecode setting is on. Both calls are best effort.
const viewedCall = (url, body, read) => call(url, "viewed", {
  init: { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) }, read,
});

window.tsViewedSet = (url, hash, index, seconds) => {
  if (!webAddress(url) || !hashOK(hash) || !Number.isSafeInteger(index) || index < 1 || !(seconds >= 0)) return Promise.resolve();
  if (isSeedpipe(url)) return seedpipe.saveResume(url, hash, index, seconds);
  return viewedCall(url, { action: "set", hash, file_index: index, timecode: Math.floor(seconds) }, (res) => res.text());
};

window.tsTimecode = async (url, hash, index) => {
  if (!webAddress(url) || !hashOK(hash)) return 0;
  if (isSeedpipe(url)) return Number.isSafeInteger(index) && index > 0 ? seedpipe.resumeAt(url, hash, index) : 0;
  const list = await viewedCall(url, { action: "list", hash }, (res) => res.json());
  const at = Array.isArray(list.value) ? list.value.find((v) => v?.file_index === index)?.timecode : 0;
  return Number.isFinite(at) && at > 0 ? Math.floor(at) : 0;
};

const playerSessions = new WeakMap();
const playerLeases = new WeakMap();

// TorrServer shares one HLS task per hash across tabs and devices. Stop this
// viewer's heartbeat and let TorrServer expire an idle task; hash-wide removal
// would interrupt another viewer that still uses it.
window.tsPlayerRelease = (el) => {
  playerLeases.delete(el);
  const session = playerSessions.get(el);
  playerSessions.delete(el);
  session?.tick?.abort();
  return Promise.resolve();
};

window.tsPlayerCancel = (el) => {
  playerLoads.get(el)?.abort();
  return window.tsPlayerRelease(el);
};

window.tsPlayerLease = async (el, url, hash, index, kind, audio) => {
  if (!webAddress(url) || !hashOK(hash) || !Number.isSafeInteger(index) || index < 1 || !["direct","hls"].includes(kind) || !Number.isSafeInteger(audio) || audio < 0) return null;
  const key=JSON.stringify([url,hash,index,kind,audio]);
  const current=playerSessions.get(el);
  if (current?.key===key) return null;
  const cleanup=window.tsPlayerRelease(el);
  const lease={};
  playerLeases.set(el,lease);
  await cleanup;
  if (playerLeases.get(el)!==lease) return null;
  const session={key,url,hash,index,kind,audio,engine:engineOf(url)};
  playerSessions.set(el,session);
  if (session.engine === "seedpipe") {
    // A <video> cannot send the token: it plays a link seedpipe signed.
    const link = await seedpipe.streamLink(url, hash, index);
    if (playerSessions.get(el) !== session) return null;
    if (!link.value) {
      // Forget this lease, so a retry asks seedpipe again.
      playerSessions.delete(el);
      tell(el, "ts-player-stats", { engine: session.engine, hash, index, kind, audio, probe: null, master: "", torrent: null, ...playerProblem(link), heartbeatProblem: "", cacheSize: 0 });
      return null;
    }
    const links = { direct: link.value, hls: "", file: `${hash}:${index}`, stream: link.value };
    // HLS: seedpipe converts the file as a session the player drives.
    return kind === "hls" ? { ...links, stream: "", session: seedpipe.hlsApi(url, hash, index, audio) } : links;
  }
  const direct=new URL(`stream?link=${hash}&index=${index}&play`,`${url}/`).href;
  const hls=new URL(`gst/${hash}/master.m3u8?index=${index}&audio=${audio}`,`${url}/`).href;
  return {direct,hls,file:`${hash}:${index}`,stream:kind==="hls"?hls:direct};
};

// tsFileLink is a link to a torrent's file that VLC, a TV or a copied link
// opens without this browser's login: a seedpipe signs one (it lives
// seedpipe.linkSeconds); a TorrServer's is its plain stream address. ''
// when there is none.
window.tsFileLink = async (url, hash, index) => {
  if (!webAddress(url) || !hashOK(hash) || !Number.isSafeInteger(index) || index < 1) return "";
  if (isSeedpipe(url)) return (await seedpipe.streamLink(url, hash, index)).value || "";
  return new URL(`stream?link=${hash}&index=${index}&play`, `${url}/`).href;
};

window.tsPlayerTick = async (el) => {
  const session=playerSessions.get(el);
  if (!session || session.tick) return;
  const ctl=new AbortController();
  session.tick=ctl;
  try {
    if (session.engine === "seedpipe") {
      const torrent = await seedpipe.torrent(session.url, session.hash, ctl.signal);
      if (ctl.signal.aborted || playerSessions.get(el) !== session) return;
      tell(el, "ts-player-stats", { engine: session.engine, hash: session.hash, index: session.index, kind: session.kind, audio: session.audio, probe: null, master: "", torrent: torrent.value || null, ...playerProblem(torrent), heartbeatProblem: "", cacheSize: 0 });
      return;
    }
    const torrent=await getTorrent(session.url,session.hash,ctl.signal);
    if (session.cacheSize === undefined && !ctl.signal.aborted) {
      const settings = await settingsGet(session.url,"streaming",ctl.signal);
      // A failed read is retried on the next tick; only an answer is kept.
      const capacity = settings.value?.CacheSize;
      if (!settings.problem) session.cacheSize = Number.isSafeInteger(capacity) && capacity > 0 ? capacity : 0;
    }
    let heartbeat={};
    // The master playlist starts TorrServer's HLS task: a heartbeat before
    // it finds none (404).
    if (session.kind === "hls" && !session.master && !ctl.signal.aborted) {
      const master = await call(session.url,`gst/${session.hash}/master.m3u8?index=${session.index}&audio=${session.audio}`,{signal:ctl.signal,read:res=>res.text()});
      if (master.value?.includes("#EXT-X-STREAM-INF:") && master.value.length <= 65536) session.master = master.value;
      heartbeat = master.problem ? master : {};
    }
    if (session.kind==="hls" && !heartbeat.problem && !ctl.signal.aborted) {
      heartbeat=await call(session.url,`gst/${session.hash}/heartbeat`,{signal:ctl.signal,read:res=>res.json()});
    }
    if (ctl.signal.aborted || playerSessions.get(el)!==session) return;
    const media = playerMedia.get(el);
    const probe = media?.url === session.url && media.hash === session.hash && media.index === session.index ? media.probe : null;
    tell(el,"ts-player-stats",{hash:session.hash,index:session.index,kind:session.kind,audio:session.audio,probe,master:session.master || "",torrent:torrent.value || null,...playerProblem(torrent),heartbeatProblem:heartbeat.problem || "",cacheSize:session.cacheSize || 0});
  } finally { if (session.tick===ctl) session.tick=null; }
};

const playerFileLoads = new WeakMap();

window.tsPlayerFiles = async (el, url, hash) => {
  if (!webAddress(url) || !hashOK(hash)) return;
  playerFileLoads.get(el)?.abort();
  const ctl = new AbortController();
  playerFileLoads.set(el, ctl);
  const signal = ctl.signal;
  const engine = engineOf(url);
  const result = engine === "seedpipe" ? await seedpipe.torrent(url, hash, signal) : await getTorrent(url,hash,signal);
  if (signal.aborted) return;
  tell(el,"ts-files",{engine,url,hash,index:1,kind:"direct",torrent:result.value || null,...playerProblem(result)});
};

// Settings requests have their own lifetime, independent of list polling.
const settingsLoads = new WeakMap();
const settingsBegin = (el) => {
  settingsLoads.get(el)?.abort();
  const ctl = new AbortController();
  settingsLoads.set(el, ctl);
  return ctl.signal;
};
const object = (value) => value !== null && typeof value === "object" && !Array.isArray(value);
const settingsGet = async (url, section, signal) => {
  const gst = section === "gstreamer";
  const result = await call(url, gst ? "gst/settings" : "settings", {
    init: gst ? {} : { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ action: "get" }) },
    read: (res) => res.json(), signal,
  });
  if (result.problem) return result;
  if (gst && result.value?.built_in === false) return { problem: "no-gstreamer" };
  const value = gst ? result.value?.config : result.value;
  return object(value) ? { value } : { problem: "invalid" };
};

// Only the form's allowlisted fields leave the browser. Other settings may
// contain secrets, and are retained locally only for read/merge/write.
let settingsNonce = 0;
window.tsSettingsRead = async (el, url, section, keys, nonce = ++settingsNonce) => {
  const signal = settingsBegin(el);
  await Promise.resolve();
  if (!url || isSeedpipe(url) || signal.aborted) return;
  tell(el, "ts-settings-loading", {url,section,nonce});
  const result = await settingsGet(url, section, signal);
  if (signal.aborted) return;
  const values = Object.fromEntries(keys.filter(key => Object.hasOwn(result.value || {}, key)).map(key => [key, result.value[key]]));
  tell(el, "ts-settings", { url, section, nonce, values, problem: result.problem || "", status: result.status || 0 });
};

// A validated patch is merged with a fresh object immediately before saving:
// TorrServer replaces the entire settings object, including unknown fields.
window.tsSettingsWrite = async (el, url, section, changes, nonce) => {
  const signal = settingsBegin(el);
  await Promise.resolve();
  if (!url || isSeedpipe(url) || signal.aborted) return;
  const report = (fields) => tell(el, "ts-settings-saved", {url, nonce, busy:false, ok:false, problem:"", status:0, ...fields});
  report({busy:true});
  const current = await settingsGet(url, section, signal);
  if (signal.aborted) return;
  if (current.problem) { report({problem:current.problem,status:current.status || 0}); return; }
  // A version change can remove fields after the form was loaded. Do not
  // recreate unsupported settings in the newer object.
  if (Object.keys(changes).some(key => !Object.hasOwn(current.value,key))) { report({problem:"invalid"}); return; }
  const merged = {...current.value, ...changes};
  const gst = section === "gstreamer";
  const result = await call(url, gst ? "gst/settings" : "settings", {
    init: {method:"POST", headers:{"Content-Type":"application/json"}, body:JSON.stringify(gst ? {action:"set",config:merged} : {action:"set",sets:merged})}, signal,
  });
  if (signal.aborted) return;
  report({ok:!result.problem,problem:result.problem || "",status:result.status || 0});
};
window.tsSettingsCancel = (el) => settingsLoads.get(el)?.abort();

const probeLoads = new WeakMap();
window.tsProbe = async (el,url,hash,index) => {
  probeLoads.get(el)?.abort();
  const ctl = new AbortController(); probeLoads.set(el,ctl);
  await Promise.resolve();
  if (ctl.signal.aborted || !webAddress(url) || isSeedpipe(url) || !hashOK(hash) || !Number.isSafeInteger(index) || index < 1) return;
  tell(el,"ts-probe-loading",{});
  const result = await call(url,`gst/${hash}/probe?index=${index}`,{signal:ctl.signal,read:res=>res.json(),timeout:30000});
  if (!ctl.signal.aborted) tell(el,"ts-probe",{url,hash,index,probe:result.value || null,...playerProblem(result)});
};
window.tsProbeCancel = el => probeLoads.get(el)?.abort();

// A download is a browser capability: construct the same M3U entries using
// direct TorrServer URLs rather than the local app's signed proxy URLs.
window.tsDownloadPlaylist = async (el,url,hash,kind) => {
  if (!webAddress(url) || !hashOK(hash) || !["direct","hls"].includes(kind)) return;
  let blob;
  if (isSeedpipe(url)) {
    // seedpipe signs its own playlist's links, so it is saved as it sends it.
    const list = await seedpipe.playlist(url, hash);
    if (typeof list.value !== "string") return;
    blob = new Blob([list.value], { type: "audio/x-mpegurl" });
  } else {
    const result = await getTorrent(url,hash);
    if (!result.value) return;
    const response = await fetch("/api/ts/playlist",{method:"POST",headers:{"Content-Type":"application/json"},body:JSON.stringify({url,kind,torrent:result.value})});
    if (!response.ok) return;
    blob = await response.blob();
  }
  const href = URL.createObjectURL(blob);
  const anchor = document.createElement("a"); anchor.href = href; anchor.download = `${hash}-${kind}.m3u8`;
  anchor.click(); URL.revokeObjectURL(href);
};
