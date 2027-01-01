import { afterEach, beforeEach, expect, mock, test } from "bun:test";

const originalFetch = globalThis.fetch;
const originalWindow = globalThis.window;
const originalStorage = globalThis.localStorage;
globalThis.window = { location: { protocol: "https:" } };
await import("./torrent-server.js");
const client = globalThis.window;
const server = "https://seedpipe.example:8443";
const hash = "08ada5a7a6183aae1e09d831df6748d566095a10";
const added = JSON.stringify({ info_hash: hash });
const torrentPath = `/api/v1/torrents/${hash}`;
let requests;
let storage;

beforeEach(() => {
  globalThis.window = client;
  client.location.protocol = "https:";
  storage = new Map();
  globalThis.localStorage = {
    getItem: (key) => storage.get(key) ?? null,
    setItem: (key, value) => storage.set(key, value),
    removeItem: (key) => storage.delete(key),
  };
  serve(() => new Response(added));
});

afterEach(() => {
  globalThis.fetch = originalFetch;
  globalThis.window = originalWindow;
  globalThis.localStorage = originalStorage;
});

// serve answers every request with reply(path, init, target).
const serve = (reply) => {
  requests = mock(async (target, init) => reply(target.pathname, init, target));
  globalThis.fetch = requests;
};

// serveTorrent answers for one torrent with files, and extra paths below it.
const serveTorrent = (files, extra = {}, summary = {}) =>
  serve((path) => {
    if (path === torrentPath) return Response.json({ info_hash: hash, name: "Sintel", file_count: files.length, ...summary });
    if (path === `${torrentPath}/files`) return Response.json(files);
    const reply = extra[path.slice(torrentPath.length)];
    return reply ? reply() : new Response("", { status: 404 });
  });

// heard collects the events an element is told.
const heard = (name) => {
  const el = new EventTarget();
  const events = [];
  el.addEventListener(name, (evt) => events.push(evt.detail));
  return { el, events };
};
const form = () => heard("ts-added");

test("a user adds a magnet straight to their seedpipe with title and poster", async () => {
  const { el, events } = form();
  await client.tsAddTorrent(el, server, {
    link: ` magnet:?xt=urn:btih:${hash} `,
    title: " Sintel ",
    poster: " https://image.tmdb.org/t/p/w500/sintel.jpg ",
  });
  expect(requests).toHaveBeenCalledTimes(1);
  const [target, init] = requests.mock.calls[0];
  expect(target.href).toBe(`${server}/api/v1/torrents?wait_seconds=3`);
  expect(init.method).toBe("POST");
  expect(JSON.parse(init.body)).toEqual({ link: `magnet:?xt=urn:btih:${hash}`, title: "Sintel", poster_url: "https://image.tmdb.org/t/p/w500/sintel.jpg" });
  expect(events).toEqual([
    { adding: true, ok: false, problem: "", status: 0 },
    { adding: false, ok: true, problem: "", status: 0, added: 1, refused: [], failed: [], engine: "seedpipe" },
  ]);
});

test("a user uploads a torrent file with metadata and their browser-only token", async () => {
  client.tsSaveToken(server, "s3cret");
  const { el, events } = form();
  await client.tsAddTorrent(el, server, { file: new File(["d4:infod4:name6:Sintelee"], "Sintel.torrent"), title: "Sintel" });
  const [target, init] = requests.mock.calls[0];
  expect(target.href).toBe(`${server}/api/v1/torrents`);
  expect(init.headers.Authorization).toBe("Bearer s3cret");
  expect(init.body.get("torrent").name).toBe("Sintel.torrent");
  expect(init.body.get("title")).toBe("Sintel");
  expect(events.at(-1).ok).toBe(true);
});

test("invalid links and files are refused before contacting the server", async () => {
  for (const input of [
    {},
    { link: "javascript:alert(1)" },
    { link: "ftp://example.com/movie.torrent" },
    { link: "torrs://CBTorrentPayload" },
    { link: "magnet:?dn=Sintel" },
    { link: "https://user:password@example.com/movie.torrent" },
    { link: "https://example.com/movie.torrent", file: new File(["de"], "movie.torrent") },
    { file: new File(["not a torrent"], "movie.torrent") },
    { file: new File(["de"], "movie.txt") },
    { file: new File([], "movie.torrent") },
    { file: new File([new Uint8Array((4 << 20) + 1)], "movie.torrent") },
    { link: "https://example.com/movie.torrent", poster: "javascript:alert(1)" },
  ]) {
    const { el, events } = form();
    await client.tsAddTorrent(el, server, input);
    expect(events.at(-1)).toMatchObject({ adding: false, ok: false, problem: "input" });
  }
  expect(requests).not.toHaveBeenCalled();
});

test("a base32 info-hash is sent as the magnet seedpipe takes", async () => {
  const { el, events } = form();
  await client.tsAddTorrent(el, server, { links: "3i42h3s6nnfq2msvx7xzkyayscx5qbyj" });
  expect(JSON.parse(requests.mock.calls[0][1].body)).toEqual({ link: "magnet:?xt=urn:btih:3I42H3S6NNFQ2MSVX7XZKYAYSCX5QBYJ" });
  requests.mockClear();
  await client.tsAddTorrent(el, server, { links: "magnet:?xt=urn:btih:3i42h3s6nnfq2msvx7xzkyayscx5qbyj&dn=My+film" });
  expect(JSON.parse(requests.mock.calls[0][1].body)).toEqual({ link: "magnet:?xt=urn:btih:3I42H3S6NNFQ2MSVX7XZKYAYSCX5QBYJ&dn=My+film" });
  expect(events.at(-1).ok).toBe(true);
});

test("switching servers aborts an add and suppresses its late success", async () => {
  let finish;
  requests.mockImplementation(() => new Promise((resolve) => { finish = resolve; }));
  const { el, events } = form();
  const pending = client.tsAddTorrent(el, server, { link: "https://example.com/movie.torrent" });
  await Promise.resolve();
  const requestSignal = requests.mock.calls[0][1].signal;
  await client.tsResetAdd(el, "https://other.example");
  expect(requestSignal.aborted).toBe(true);
  finish(new Response(added));
  await pending;
  expect(events.at(-1)).toEqual({ adding: false, ok: false, problem: "", status: 0 });
  expect(events.filter((event) => event.ok)).toHaveLength(0);
});

test("submitting twice while an add is pending sends only one request", async () => {
  let finish;
  requests.mockImplementation(() => new Promise((resolve) => { finish = resolve; }));
  const { el, events } = form();
  const input = { link: "https://example.com/movie.torrent" };
  const pending = client.tsAddTorrent(el, server, input);
  await Promise.resolve();
  await client.tsAddTorrent(el, server, input);
  expect(requests).toHaveBeenCalledTimes(1);
  finish(new Response(added));
  await pending;
  expect(events.at(-1).ok).toBe(true);
});

test("failures are reported without success and the form can retry", async () => {
  for (const [reply, problem, status] of [
    [() => new Response("Unauthorized", { status: 401 }), "login", 401],
    [() => new Response("failed", { status: 500 }), "status", 500],
    [() => { throw new TypeError("Failed to fetch"); }, "unreachable", 0],
    [() => { throw new DOMException("Timed out", "AbortError"); }, "timeout", 0],
  ]) {
    requests.mockImplementation(reply);
    const { el, events } = form();
    await client.tsAddTorrent(el, server, { link: "http://example.com/movie.torrent" });
    expect(events.at(-1)).toMatchObject({ adding: false, ok: false, problem, status });
    requests.mockImplementation(() => new Response(added));
    await client.tsAddTorrent(el, server, { link: "http://example.com/movie.torrent" });
    expect(events.at(-1).ok).toBe(true);
  }
});

test("an HTTPS page explains a remote HTTP server without sending a request", async () => {
  const { el, events } = form();
  await client.tsAddTorrent(el, "http://nas.example:7373", { link: "https://example.com/movie.torrent" });
  expect(requests).not.toHaveBeenCalled();
  expect(events.at(-1)).toMatchObject({ adding: false, ok: false, problem: "mixed" });
});

test("an HTTPS page can add to localhost with its saved token", async () => {
  client.tsSaveToken("http://localhost:7373", "s3cret");
  const { el, events } = form();
  await client.tsAddTorrent(el, "http://localhost:7373", { link: "https://example.com/movie.torrent" });
  expect(requests.mock.calls[0][0].href).toBe("http://localhost:7373/api/v1/torrents?wait_seconds=3");
  expect(requests.mock.calls[0][1].headers.Authorization).toBe("Bearer s3cret");
  expect(events.at(-1).ok).toBe(true);
});

test("a title page adds a release with its TMDB page and category", async () => {
  const { el, events } = form();
  await client.tsAddTorrent(el, server, { link: `magnet:?xt=urn:btih:${hash}`, title: "Dune (2021)", mediaId: 438631, mediaType: "movie" });
  expect(JSON.parse(requests.mock.calls[0][1].body)).toMatchObject({ category: "movie", description_url: "https://www.themoviedb.org/movie/438631" });
  expect(events.at(-1).ok).toBe(true);
});

test("the shared add form sends multiple links and files directly to the server", async () => {
  const { el, events } = form();
  await client.tsAddTorrent(el, server, { links: "https://tracker.example/one.torrent\nhttps://tracker.example/two.torrent", files: [new File(["d4:infodee"], "fixture.torrent")], title: "Ignored for a batch" });
  expect(requests).toHaveBeenCalledTimes(3);
  expect(JSON.parse(requests.mock.calls[0][1].body)).toEqual({ link: "https://tracker.example/one.torrent" });
  expect(requests.mock.calls[2][1].body.get("torrent").name).toBe("fixture.torrent");
  expect(events.at(-1)).toMatchObject({ ok: true, added: 3 });
});

// seedpipe downloads two links at a time, and holds a slow magnet 3 seconds.
test("a long list goes a few at a time, links two at a time", async () => {
  let links = 0, magnets = 0, mostLinks = 0, mostMagnets = 0;
  requests.mockImplementation(async (_, init) => {
    const magnet = JSON.parse(init.body).link.startsWith("magnet:");
    if (magnet) mostMagnets = Math.max(mostMagnets, ++magnets);
    else mostLinks = Math.max(mostLinks, ++links);
    await new Promise((resolve) => setTimeout(resolve, 5));
    if (magnet) magnets--;
    else links--;
    return JSON.parse(init.body).link.includes("dead") ? Response.json({ title: "no" }, { status: 502 }) : Response.json({ info_hash: hash });
  });
  const { el, events } = form();
  const list = [...Array(12)].map((_, i) => `magnet:?xt=urn:btih:${String(i).padStart(40, "0")}`);
  const web = [...Array(5)].map((_, i) => `https://tracker.example/${i % 2 ? "dead" : "good"}${i}.torrent`);
  await client.tsAddTorrent(el, server, { links: [...web, ...list].join("\n") });
  expect(requests).toHaveBeenCalledTimes(17);
  expect(mostLinks).toBe(2);
  expect(mostMagnets).toBe(4);
  expect(events.at(-1)).toMatchObject({ added: 15, failed: [web[1], web[3]], problem: "status", status: 502 });
});

test("a server that answers nothing is not asked for every torrent of a list", async () => {
  const wait = globalThis.setTimeout;
  globalThis.setTimeout = (done, ms) => wait(done, ms === 30000 ? 5 : ms);
  try {
    requests.mockImplementation((_, init) => new Promise((_, reject) => init.signal.addEventListener("abort", () => reject(new DOMException("", "AbortError")))));
    const { el, events } = form();
    const list = [...Array(20)].map((_, i) => `magnet:?xt=urn:btih:${String(i).padStart(40, "0")}`);
    await client.tsAddTorrent(el, server, { links: list.join("\n") });
    expect(requests.mock.calls.length).toBeLessThan(9);
    expect(events.at(-1)).toMatchObject({ added: 0, failed: list, problem: "timeout" });
  } finally {
    globalThis.setTimeout = wait;
  }
});

test("a batch adds valid entries and continues after a failure", async () => {
  const { el, events } = form();
  serve((_, init) => new Response(added, { status: init.body.includes("two.torrent") ? 500 : 200 }));
  await client.tsAddTorrent(el, server, { links: "file:///private.txt\nhttps://tracker.example/one.torrent\nhttps://tracker.example/two.torrent\nhttps://tracker.example/three.torrent" });
  expect(requests).toHaveBeenCalledTimes(3);
  expect(events.at(-1)).toMatchObject({ ok: false, added: 2, refused: ["file:///private.txt"], failed: ["https://tracker.example/two.torrent"] });
});

test("a server is checked with its token for its version and HLS", async () => {
  client.tsSaveToken(server, "s3cret");
  serve(() => Response.json({ version: "1.6.0", hls: true }));
  const { el, events } = heard("ts-status");
  await client.tsCheck(el, server);
  const [target, init] = requests.mock.calls[0];
  expect(target.href).toBe(`${server}/api/v1/status`);
  expect(init.headers.Authorization).toBe("Bearer s3cret");
  expect(events.at(-1)).toEqual({ checking: false, ok: true, version: "seedpipe 1.6.0", outdated: true, hls: true, hlsKnown: true, problem: "", status: 0 });
  serve(() => new Response("", { status: 401 }));
  await client.tsCheck(el, server);
  expect(events.at(-1)).toMatchObject({ ok: false, hlsKnown: false, problem: "login", status: 401 });
});

test("only a seedpipe release older than 1.9 is called outdated", async () => {
  const { el, events } = heard("ts-status");
  const outdated = async (version) => {
    serve(() => Response.json({ version, hls: true }));
    await client.tsCheck(el, server);
    return events.at(-1).outdated;
  };
  for (const version of ["0.7.2", "1.5.2", "1.8.0"]) expect(await outdated(version)).toBe(true);
  for (const version of ["1.9.0", "1.11.0", "2.0.0", "dev"]) expect(await outdated(version)).toBe(false);
});

test("a file-menu check reports readiness apart from the list's connection", async () => {
  serve(() => Response.json({ version: "1.6.0", hls: true }));
  const { el, events } = heard("ts-status");
  const readiness = [];
  el.addEventListener("ts-readiness", (evt) => readiness.push(evt.detail));
  await client.tsCheck(el, server, "ts-readiness");
  expect(events).toEqual([]);
  expect(readiness.at(-1)).toMatchObject({ ok: true, hls: true });
});

test("a server's list is told once until it changes, or is asked for", async () => {
  serve((path) => Response.json(path === "/api/v1/torrents" ? [{ info_hash: hash, file_count: 0 }] : []));
  const { el, events } = heard("ts-torrents");
  await client.tsList(el, server);
  await client.tsList(el, server);
  expect(events).toEqual([{ engine: "seedpipe", torrents: [{ info_hash: hash, file_count: 0 }] }]);
  await client.tsList(el, server, true);
  expect(events).toHaveLength(2);
});

test("a removed torrent is deleted on the server and the list read again", async () => {
  serve((_, init) => (init.method === "DELETE" ? new Response(null, { status: 204 }) : Response.json([])));
  const { el, events } = heard("ts-torrents");
  expect(await client.tsRemoveTorrent(el, server, hash)).toBe(true);
  expect(requests.mock.calls.find(([, init]) => init.method === "DELETE")[0].href).toBe(`${server}${torrentPath}`);
  expect(events).toEqual([{ engine: "seedpipe", torrents: [] }]);
});

test("a removal does not list a server the user has left", async () => {
  storage.set("mt-ts-selected", "https://other.example");
  serve((_, init) => (init.method === "DELETE" ? new Response(null, { status: 204 }) : Response.json([])));
  const { el, events } = heard("ts-torrents");
  expect(await client.tsRemoveTorrent(el, server, hash)).toBe(true);
  expect(events).toEqual([]);
});

test("a removal says whether the torrent is gone from the server", async () => {
  const { el } = heard("ts-torrents");
  const answer = (reply) => serve((_, init) => (init.method === "DELETE" ? reply() : Response.json([])));
  answer(() => new Response("", { status: 503 }));
  expect(await client.tsRemoveTorrent(el, server, hash)).toBe(false);
  answer(() => { throw new TypeError("Failed to fetch"); });
  expect(await client.tsRemoveTorrent(el, server, hash)).toBe(false);
  // Removed elsewhere meanwhile: it is gone, as asked.
  answer(() => new Response("", { status: 404 }));
  expect(await client.tsRemoveTorrent(el, server, hash)).toBe(true);
});

test("routine list polling cannot cancel the viewer's file refresh", async () => {
  const { el, events } = heard("ts-files");
  let finish;
  serve((path) => (path === torrentPath ? new Promise((resolve) => { finish = resolve; }) : Response.json([])));
  const files = client.tsPlayerFiles(el, server, hash);
  await client.tsList(el, server, true);
  finish(Response.json({ info_hash: hash, name: "Sintel", file_count: 0 }));
  await files;
  expect(events).toHaveLength(1);
  expect(events[0]).toMatchObject({ engine: "seedpipe", hash, torrent: { name: "Sintel" } });
});

test("a file plays from the signed link seedpipe makes", async () => {
  serve(() => Response.json({ path: `/stream/${hash}/0/Sintel.mkv?playback=1.0.ab` }));
  const { el } = heard("ts-player-stats");
  const signed = `${server}/stream/${hash}/0/Sintel.mkv?playback=1.0.ab`;
  expect(await client.tsPlayerLease(el, server, hash, 1, "direct", 0)).toEqual({ direct: signed, file: `${hash}:1`, stream: signed });
  expect(requests.mock.calls[0][0].href).toBe(`${server}${torrentPath}/playback`);
  // The page asks again on every patch: a file already playing is not restarted.
  expect(await client.tsPlayerLease(el, server, hash, 1, "direct", 0)).toBeNull();
});

test("a file's link for VLC or a TV is one seedpipe signed", async () => {
  serve(() => Response.json({ path: `/stream/${hash}/1/a.mkv?playback=9.1.cd` }));
  expect(await client.tsFileLink(server, hash, 2)).toBe(`${server}/stream/${hash}/1/a.mkv?playback=9.1.cd`);
  serve(() => new Response("", { status: 503 }));
  expect(await client.tsFileLink(server, hash, 2)).toBe("");
});

test("a file whose link could not be signed says why and plays when the user retries", async () => {
  const { el, events } = heard("ts-player-stats");
  serve(() => new Response("", { status: 503 }));
  expect(await client.tsPlayerLease(el, server, hash, 1, "direct", 0)).toBeNull();
  expect(events.at(-1)).toMatchObject({ problem: "status", status: 503, torrent: null });
  serve(() => Response.json({ path: `/stream/${hash}/0/a.mkv?playback=1.0.ab` }));
  expect((await client.tsPlayerLease(el, server, hash, 1, "direct", 0))?.stream).toBe(`${server}/stream/${hash}/0/a.mkv?playback=1.0.ab`);
});

test("a player closed while its link is signed does not start", async () => {
  let finish;
  serve(() => new Promise((resolve) => { finish = resolve; }));
  const el = new EventTarget();
  const lease = client.tsPlayerLease(el, server, hash, 1, "direct", 0);
  await new Promise((resolve) => setTimeout(resolve));
  client.tsPlayerCancel(el);
  finish(Response.json({ path: "/stream/x" }));
  expect(await lease).toBeNull();
});

test("a file played as HLS offers seedpipe's tracks, once it has read them", async () => {
  let reads = 0;
  const tracks = [{ id: "2", kind: "audio", codec: "A_AC3", language: "rus", name: "Dub", default: true, enabled: true, supported: true }];
  serveTorrent([{ index: 0, path: ["Sintel", "Sintel.mkv"], bytes: 10 }, { index: 1, path: ["Sintel", "Trailer.mp4"], bytes: 1 }, { index: 2, path: ["Sintel", "Sintel 3D.mk3d"], bytes: 9 }], {
    "/files/2/tracks": () => Response.json({ state: "ready", tracks }),
    "/files/0/tracks": () => Response.json(reads++ === 0 ? { state: "pending" } : { state: "ready", tracks }),
  });
  const { el, events } = heard("ts-player");
  await client.tsPlayerLoad(el, "https://tracks.example", hash, 1, "hls", 7);
  expect(events.at(-1)).toMatchObject({ engine: "seedpipe", nonce: 7, mkv: true, tracks: { state: "ready", tracks } });
  expect(reads).toBe(2);
  // seedpipe converts only MKV files: another plays Direct, with no tracks to ask for.
  await client.tsPlayerLoad(el, "https://tracks.example", hash, 2, "hls", 8);
  expect(events.at(-1)).toMatchObject({ nonce: 8, mkv: false, tracks: null });
  expect(reads).toBe(2);
  // An MK3D is an MKV in 3D.
  await client.tsPlayerLoad(el, "https://tracks.example", hash, 3, "hls", 9);
  expect(events.at(-1)).toMatchObject({ nonce: 9, mkv: true, tracks: { state: "ready", tracks } });
});

test("a film seedpipe has only stored is loaded, so its tracks can be offered", async () => {
  let loaded = false;
  const tracks = [{ id: "2", kind: "audio", codec: "A_AC3", language: "rus", name: "Dub", default: true, enabled: true, supported: true }];
  serveTorrent([{ index: 0, path: ["Sintel.mkv"], bytes: 10 }], {
    "/files/0/tracks": () => Response.json(loaded ? { state: "ready", tracks } : { state: "pending" }),
    "/files/0/prebuffer": () => {
      loaded = true;
      return Response.json({ session_id: 1, ready: false });
    },
  });
  const { el, events } = heard("ts-player");
  await client.tsPlayerLoad(el, "https://stored.example", hash, 1, "hls", 7);
  expect(events.at(-1)).toMatchObject({ nonce: 7, tracks: { state: "ready", tracks } });
});

test("a file whose name could not be read is still offered for conversion", async () => {
  serve((path) => {
    if (path === torrentPath) return Response.json({ info_hash: hash, name: "Sintel", file_count: 1 });
    if (path === `${torrentPath}/files/0/tracks`) return Response.json({ state: "ready", tracks: [] });
    return new Response("", { status: 503 });
  });
  const { el, events } = heard("ts-player");
  await client.tsPlayerLoad(el, "https://nameless.example", hash, 1, "hls", 9);
  expect(events.at(-1)).toMatchObject({ nonce: 9, mkv: true, problem: "", tracks: { state: "ready", tracks: [] } });
});

test("a torrent or file the server no longer has is missing, not a connection problem", async () => {
  const { el, events } = heard("ts-player");
  serve(() => new Response("", { status: 404 }));
  await client.tsPlayerLoad(el, "https://gone.example", hash, 1, "direct", 1);
  expect(events.at(-1)).toMatchObject({ problem: "missing", status: 404, torrent: null });
  serveTorrent([{ index: 0, path: ["Sintel.mkv"], bytes: 10 }]);
  await client.tsPlayerLoad(el, "https://gone.example", hash, 5, "direct", 2);
  expect(events.at(-1)).toMatchObject({ problem: "missing", torrent: null });
});

test("closing while a file loads prevents a late result from reopening playback", async () => {
  const waiting = [];
  serve(() => new Promise((resolve) => waiting.push(resolve)));
  const { el, events } = heard("ts-player");
  const loading = client.tsPlayerLoad(el, server, hash, 1, "direct", 1);
  await new Promise((resolve) => setTimeout(resolve));
  client.tsPlayerCancel(el);
  for (const finish of waiting) finish(Response.json({ info_hash: hash, file_count: 0 }));
  await loading;
  expect(events).toEqual([]);
});

test("the player's stats carry the torrent's live figures and what the file is", async () => {
  const status = { peers: { connected: 3, known: 9, seeders: 2 }, streams: [{ file_index: 0, health: "ok" }] };
  const media = { header_resident: true, container: "matroska", tracks: [] };
  serveTorrent([{ index: 0, path: ["Sintel.mkv"], bytes: 10 }], {
    "/playback": () => Response.json({ path: "/stream/x" }),
    "/status": () => Response.json(status),
    "/files/0/info": () => Response.json(media),
  });
  const { el, events } = heard("ts-player-stats");
  await client.tsPlayerTick(el);
  expect(events).toEqual([]);
  await client.tsPlayerLease(el, "https://stats.example", hash, 1, "direct", 0);
  await client.tsPlayerTick(el);
  expect(events.at(-1)).toMatchObject({ engine: "seedpipe", hash, index: 1, kind: "direct", problem: "", media, torrent: { info_hash: hash, status } });
  client.tsPlayerRelease(el);
  await client.tsPlayerTick(el);
  expect(events).toHaveLength(1);
});

test("a file played as HLS hands the player a conversion of the chosen audio", async () => {
  const calls = [];
  serve((path, init) => {
    calls.push([init?.method || "GET", path, init?.body]);
    if (path.endsWith("/playback")) return Response.json({ path: `/stream/${hash}/0/a.mkv?playback=1.0.ab` });
    return Response.json({ id: "s1", stream: "/hls/s1/1/x/index.m3u8", subtitles: "/hls/s1/1/x/subs/" }, { status: 202 });
  });
  const links = await client.tsPlayerLease(new EventTarget(), server, hash, 1, "hls", 4);
  expect(links.direct).toBe(`${server}/stream/${hash}/0/a.mkv?playback=1.0.ab`);
  expect(links.stream).toBe("");
  expect((await links.session.start(30000)).stream).toBe(`${server}/hls/s1/1/x/index.m3u8`);
  expect(calls.at(-1)).toEqual(["POST", `${torrentPath}/files/0/hls`, JSON.stringify({ start_ms: 30000, audio: "4" })]);
});

test("where a file was left is kept on the server for its other players", async () => {
  serve((_, init) => (init.method === "PUT" ? new Response(null, { status: 204 }) : Response.json([{ index: 1, resume_position_ms: 600900 }])));
  await client.tsViewedSet(server, hash, 2, 754.6, 5400);
  expect(requests.mock.calls[0][0].pathname).toBe(`${torrentPath}/files/1/resume`);
  expect(JSON.parse(requests.mock.calls[0][1].body)).toEqual({ position_ms: 754000, duration_ms: 5400000 });
  expect(await client.tsTimecode(server, hash, 2)).toBe(600);
  expect(await client.tsTimecode(server, hash, 1)).toBe(0);
});

// A TorrServer numbered files in another order and started their paths with
// the torrent's name.
test("a file watched on a TorrServer is found on seedpipe by its path", async () => {
  const at = "https://find.example";
  serveTorrent([{ index: 0, path: ["b.mkv"] }, { index: 1, path: ["Season 1", "a.mkv"] }]);
  expect(await client.tsFindFile(at, hash, 1, "Sintel/Season 1/a.mkv")).toBe(2);
  expect(await client.tsFindFile(at, hash, 2, "Sintel/b.mkv")).toBe(1);
  expect(await client.tsFindFile(at, hash, 2, "Season 1/a.mkv")).toBe(2);
  expect(await client.tsFindFile(at, hash, 2, "Old name/b.mkv")).toBe(1);
  // Nothing tells: the number it had is kept.
  expect(await client.tsFindFile(at, hash, 2, "gone.mkv")).toBe(2);
  const before = requests.mock.calls.length;
  expect(await client.tsFindFile(at, hash, 2, "")).toBe(2);
  expect(requests.mock.calls).toHaveLength(before);
});

test("an edit changes a token, or keeps it when left empty", async () => {
  client.tsSaveToken(server, "old");
  expect(client.tsKept(server)).toBe(true);
  client.tsEditToken(server, "https://new.example", "");
  await client.tsCheck(new EventTarget(), "https://new.example");
  expect(requests.mock.calls[0][1].headers.Authorization).toBe("Bearer old");
  client.tsEditToken(server, server, " new ");
  expect(storage.get(`mt-sp-token:${server}`)).toBe("new");
});

test("a new server's token is kept as typed, not a forgotten one's at its address", () => {
  client.tsSaveToken(server, "stale");
  client.tsEditToken("", server, "");
  expect(client.tsKept(server)).toBe(false);
  expect(storage.size).toBe(0);
});

test("TorrServer logins and picks kept by older versions are forgotten once", async () => {
  // Like a browser's storage, its keys are its own and its methods are not.
  const browser = (items) => Object.assign(Object.create({
    getItem(key) { return this[key] ?? null; },
    setItem(key, value) { this[key] = value; },
    removeItem(key) { delete this[key]; },
  }), items);
  globalThis.localStorage = browser({
    "mt-ts-selected": "http://localhost:8090", "mt-ts-login:http://localhost:8090": "{}", "mt-engine:http://localhost:7373": "seedpipe",
    "mt-sp-token:http://localhost:7373": "s3cret", "mt-theme": "dark",
  });
  await import("./torrent-server.js?old-torrserver");
  expect({ ...localStorage }).toEqual({ "mt-sp-token:http://localhost:7373": "s3cret", "mt-theme": "dark", "mt-seedpipe-only": "1" });
  // A seedpipe that was picked stays picked, and so does a later pick.
  globalThis.localStorage = browser({ "mt-ts-selected": "http://localhost:7373", "mt-engine:http://localhost:7373": "seedpipe" });
  await import("./torrent-server.js?old-seedpipe");
  expect(localStorage.getItem("mt-ts-selected")).toBe("http://localhost:7373");
  await import("./torrent-server.js?again");
  expect(localStorage.getItem("mt-ts-selected")).toBe("http://localhost:7373");
});

test("downloading a playlist saves it, or says that it could not", async () => {
  const saved = [];
  const originalDocument = globalThis.document;
  globalThis.document = { createElement: () => ({ click() { saved.push(this.download); } }) };
  try {
    serve((path) => {
      if (path === `${torrentPath}/playback`) return Response.json({ path: `/playlist/${hash}.m3u?sig=abc` });
      return path === `/playlist/${hash}.m3u` ? new Response("#EXTM3U\n") : new Response("", { status: 404 });
    });
    expect(await client.tsDownloadPlaylist(server, hash)).toBe(true);
    expect(saved).toEqual([`${hash}.m3u8`]);
    serve(() => new Response("", { status: 401 }));
    expect(await client.tsDownloadPlaylist(server, hash)).toBe(false);
    serve(() => { throw new TypeError("Failed to fetch"); });
    expect(await client.tsDownloadPlaylist(server, hash)).toBe(false);
    expect(await client.tsDownloadPlaylist("", hash)).toBe(false);
    expect(saved).toHaveLength(1);
  } finally {
    globalThis.document = originalDocument;
  }
});
