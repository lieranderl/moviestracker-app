import { afterEach, beforeEach, expect, mock, test } from "bun:test";
import * as seedpipe from "./seedpipe.js";

const originalFetch = globalThis.fetch;
const originalWindow = globalThis.window;
const originalStorage = globalThis.localStorage;
const server = "https://nas.example:8443";
const hash = "08ada5a7a6183aae1e09d831df6748d566095a10";
let requests;
let routes;

const json = (body, init = {}) => new Response(JSON.stringify(body), { status: 200, ...init, headers: { "Content-Type": "application/json", ...init.headers } });

beforeEach(() => {
  globalThis.window = { location: { protocol: "https:" } };
  const storage = new Map();
  globalThis.localStorage = {
    getItem: (key) => storage.get(key) ?? null,
    setItem: (key, value) => storage.set(key, value),
    removeItem: (key) => storage.delete(key),
  };
  routes = {};
  requests = mock(async (target, init) => {
    const key = `${init?.method || "GET"} ${target.pathname}${target.search}`;
    const route = routes[key];
    return route ? route(init) : new Response("", { status: 404 });
  });
  globalThis.fetch = requests;
});

afterEach(() => {
  globalThis.fetch = originalFetch;
  globalThis.window = originalWindow;
  globalThis.localStorage = originalStorage;
});

test("a user's seedpipe answers with its version, asked with their browser-only token", async () => {
  seedpipe.saveToken(server, "s3cret");
  routes["GET /api/v1/status"] = () => json({ version: "0.2.0", torrents: 0 });
  expect(await seedpipe.check(server)).toEqual({ version: "seedpipe 0.2.0", outdated: true, hls: false });
  expect(requests.mock.calls[0][1].headers.Authorization).toBe("Bearer s3cret");
});

test("a seedpipe that refuses the token, or throttles wrong ones, asks for a login", async () => {
  routes["GET /api/v1/status"] = () => new Response("", { status: 401 });
  expect((await seedpipe.check(server)).problem).toBe("login");
  routes["GET /api/v1/status"] = () => new Response("", { status: 429 });
  expect((await seedpipe.check(server)).problem).toBe("login");
});

test("an http seedpipe on another computer cannot be reached from the https page", async () => {
  expect((await seedpipe.check("http://192.168.1.5:8091")).problem).toBe("mixed");
  expect(requests).not.toHaveBeenCalled();
});

test("a seedpipe's list holds every page of torrents with their files, and the magnets it is resolving or gave up on", async () => {
  const other = "1111111111111111111111111111111111111111";
  const resolving = "2222222222222222222222222222222222222222";
  const failed = "3333333333333333333333333333333333333333";
  routes["GET /api/v1/torrents?limit=500"] = () => json([{ info_hash: hash, name: "Sintel", file_count: 1 }], { headers: { "X-Next-Cursor": "c2" } });
  routes["GET /api/v1/torrents?limit=500&cursor=c2"] = () => json([{ info_hash: other, name: "Waiting", file_count: 0 }]);
  routes[`GET /api/v1/torrents/${hash}/files`] = () => json([{ index: 0, path: "Sintel.mkv", length: 10 }]);
  routes["GET /api/v1/adds"] = () => json([{ info_hash: resolving, state: "resolving" }, { info_hash: failed, state: "failed", error: "metadata timeout" }, { info_hash: hash, state: "failed" }]);
  expect(await seedpipe.list(server)).toEqual({
    value: [
      { info_hash: hash, name: "Sintel", file_count: 1, files: [{ index: 0, path: "Sintel.mkv", length: 10 }] },
      { info_hash: other, name: "Waiting", file_count: 0 },
      { info_hash: resolving, file_count: 0 },
      { info_hash: failed, file_count: 0, state: "failed" },
    ],
  });
});

test("a user adds a magnet to their seedpipe with the title and its TMDB page", async () => {
  routes["POST /api/v1/torrents?wait_seconds=3"] = () => json({ info_hash: hash }, { status: 201 });
  const res = await seedpipe.add(server, { link: `magnet:?xt=urn:btih:${hash}`, title: "Sintel", poster: "https://image.tmdb.org/p.jpg", mediaId: 45745, mediaType: "movie" });
  expect(res).toEqual({ hash });
  expect(JSON.parse(requests.mock.calls[0][1].body)).toEqual({
    link: `magnet:?xt=urn:btih:${hash}`,
    title: "Sintel",
    poster_url: "https://image.tmdb.org/p.jpg",
    category: "movie",
    description_url: "https://www.themoviedb.org/movie/45745",
  });
});

test("a magnet seedpipe still looks for after 3 seconds counts as added", async () => {
  routes["POST /api/v1/torrents?wait_seconds=3"] = () => new Response("", { status: 503, headers: { Location: `/api/v1/adds/${hash}` } });
  expect(await seedpipe.add(server, { link: `magnet:?xt=urn:btih:${hash}` })).toEqual({ hash });
});

test("a busy seedpipe without an add job did not add", async () => {
  routes["POST /api/v1/torrents?wait_seconds=3"] = () => new Response("", { status: 503 });
  expect((await seedpipe.add(server, { link: `magnet:?xt=urn:btih:${hash}` })).problem).toBe("status");
});

test("a user uploads a torrent file to their seedpipe", async () => {
  routes["POST /api/v1/torrents"] = () => json({ info_hash: hash }, { status: 201 });
  await seedpipe.add(server, { file: new File(["d4:infoe"], "Sintel.torrent"), title: "Sintel" });
  const body = requests.mock.calls[0][1].body;
  expect(body).toBeInstanceOf(FormData);
  expect(body.get("torrent").name).toBe("Sintel.torrent");
  expect(body.get("title")).toBe("Sintel");
});

test("a user removes a torrent from their seedpipe", async () => {
  routes[`DELETE /api/v1/torrents/${hash}`] = () => new Response(null, { status: 204 });
  expect((await seedpipe.remove(server, hash)).problem).toBeUndefined();
});

test("a file plays from a signed link seedpipe makes, valid for twelve hours", async () => {
  routes[`POST /api/v1/torrents/${hash}/playback`] = () => json({ path: `/api/v1/stream/${hash}/0?exp=1&sig=abc` });
  expect(await seedpipe.streamLink(server, hash, 1)).toEqual({ value: `${server}/api/v1/stream/${hash}/0?exp=1&sig=abc` });
  expect(JSON.parse(requests.mock.calls[0][1].body)).toEqual({ file: 0, ttl_seconds: 43200 });
});

test("where a file was left is kept in seedpipe, in milliseconds", async () => {
  routes[`PUT /api/v1/torrents/${hash}/files/1/resume`] = () => new Response(null, { status: 204 });
  await seedpipe.saveResume(server, hash, 2, 61.7, 5400.5);
  expect(JSON.parse(requests.mock.calls[0][1].body)).toEqual({ position_ms: 61000, duration_ms: 5400500 });
  routes[`GET /api/v1/torrents/${hash}/files`] = () => json([{ index: 1, resume_position_ms: 61500 }]);
  expect(await seedpipe.resumeAt(server, hash, 2)).toBe(61);
});

test("a position is kept without a length the player does not know", async () => {
  routes[`PUT /api/v1/torrents/${hash}/files/1/resume`] = () => new Response(null, { status: 204 });
  for (const length of [undefined, 0, NaN, Infinity]) {
    await seedpipe.saveResume(server, hash, 2, 61.7, length);
    expect(JSON.parse(requests.mock.calls.at(-1)[1].body)).toEqual({ position_ms: 61000 });
  }
});

test("a file another player finished is not resumed near its end", async () => {
  routes[`GET /api/v1/torrents/${hash}/files`] = () => json([{ index: 1, resume_position_ms: 5300000, resume_finished: true }]);
  expect(await seedpipe.resumeAt(server, hash, 2)).toBe(0);
});

test("a torrent's playlist is seedpipe's signed one, asked for without playing a file", async () => {
  routes[`POST /api/v1/torrents/${hash}/playback`] = () => json({ path: `/playlist/${hash}.m3u?exp=1&sig=abc` });
  routes[`GET /playlist/${hash}.m3u?exp=1&sig=abc`] = () => new Response("#EXTM3U\n");
  expect(await seedpipe.playlist(server, hash)).toMatchObject({ value: "#EXTM3U\n" });
  expect(JSON.parse(requests.mock.calls[0][1].body)).toEqual({ ttl_seconds: 43200 });
});

test("a playlist link that is not seedpipe's own is refused", async () => {
  routes[`POST /api/v1/torrents/${hash}/playback`] = () => json({ path: "http://elsewhere.example/x.m3u" });
  expect(await seedpipe.playlist(server, hash)).toEqual({ problem: "status", status: 200 });
});

const problem = (status, slug) =>
  new Response(JSON.stringify({ type: `https://seedpipe.dev/problems/${slug}`, title: slug, status, detail: slug }), { status, headers: { "Content-Type": "application/problem+json" } });
const session = "a".repeat(64);
const signedStream = `/hls/${session}/1700000000/sig/index.m3u8`;
const signedSubs = `/hls/${session}/1700000000/sig/subs/`;

test("a seedpipe without a token, reached by a host name, is not reported as refusing one", async () => {
  routes["GET /api/v1/status"] = () => problem(403, "host-not-allowed");
  expect(await seedpipe.check(server)).toEqual({ problem: "host", status: 403 });
  routes["GET /api/v1/status"] = () => problem(403, "cross-site-request");
  expect(await seedpipe.check(server)).toEqual({ problem: "login", status: 403 });
  routes["GET /api/v1/status"] = () => new Response("Forbidden", { status: 403 });
  expect(await seedpipe.check(server)).toEqual({ problem: "login", status: 403 });
});

test("a seedpipe that converts Matroska for desktop browsers says so", async () => {
  routes["GET /api/v1/status"] = () => json({ version: "0.7.0", hls: true });
  expect(await seedpipe.check(server)).toEqual({ version: "seedpipe 0.7.0", outdated: true, hls: true });
});

test("a file's tracks are asked for by seedpipe's file number", async () => {
  const tracks = [{ id: "2", kind: "audio", codec: "ac3", language: "eng", name: null, default: true, forced: false, enabled: true, supported: true }];
  routes[`GET /api/v1/torrents/${hash}/files/1/tracks`] = () => json({ state: "ready", tracks });
  expect(await seedpipe.tracks(server, hash, 2)).toEqual({ state: "ready", tracks });
});

test("a conversion starts where asked, with the default audio, and plays from absolute signed links", async () => {
  seedpipe.saveToken(server, "s3cret");
  routes[`POST /api/v1/torrents/${hash}/files/0/hls`] = () =>
    json({ id: session, status: `/api/v1/hls/${session}`, stream: signedStream, subtitles: signedSubs }, { status: 202 });
  expect(await seedpipe.hlsStart(server, hash, 1, { startMs: 61000 })).toEqual({ id: session, stream: `${server}${signedStream}`, subtitles: `${server}${signedSubs}` });
  const [, init] = requests.mock.calls[0];
  expect(JSON.parse(init.body)).toEqual({ start_ms: 61000 });
  expect(init.headers.Authorization).toBe("Bearer s3cret");
});

test("a conversion of a chosen audio track names it as seedpipe's track id", async () => {
  routes[`POST /api/v1/torrents/${hash}/files/0/hls`] = () => json({ id: session, stream: signedStream, subtitles: signedSubs }, { status: 202 });
  await seedpipe.hlsStart(server, hash, 1, { audio: 3 });
  expect(JSON.parse(requests.mock.calls[0][1].body)).toEqual({ start_ms: 0, audio: "3" });
});

test("a conversion seedpipe cannot start says why", async () => {
  const start = () => seedpipe.hlsStart(server, hash, 1);
  routes[`POST /api/v1/torrents/${hash}/files/0/hls`] = () => problem(429, "hls-busy");
  await expect(start()).rejects.toMatchObject({ problem: "busy" });
  routes[`POST /api/v1/torrents/${hash}/files/0/hls`] = () => problem(404, "not-convertible");
  await expect(start()).rejects.toMatchObject({ problem: "unconvertible" });
  routes[`POST /api/v1/torrents/${hash}/files/0/hls`] = () => problem(404, "hls-unavailable");
  await expect(start()).rejects.toMatchObject({ problem: "unavailable" });
  routes[`POST /api/v1/torrents/${hash}/files/0/hls`] = () => new Response("", { status: 401 });
  await expect(start()).rejects.toMatchObject({ problem: "login" });
  await expect(start()).rejects.toBeInstanceOf(Error);
});

test("a conversion's status carries fresh absolute signed links", async () => {
  routes[`GET /api/v1/hls/${session}`] = () => json({ state: "ready", stream: signedStream, subtitles: signedSubs, start_ms: 60000, duration_ms: 888000, audio: null });
  expect(await seedpipe.hlsStatus(server, session)).toEqual({
    state: "ready",
    stream: `${server}${signedStream}`,
    subtitles: `${server}${signedSubs}`,
    start_ms: 60000,
    duration_ms: 888000,
    audio: null,
  });
  routes[`GET /api/v1/hls/${session}`] = () => json({ state: "starting" });
  expect(await seedpipe.hlsStatus(server, session)).toEqual({ state: "starting" });
});

test("a conversion seedpipe no longer holds has expired", async () => {
  routes[`GET /api/v1/hls/${session}`] = () => problem(404, "hls-session-not-found");
  await expect(seedpipe.hlsStatus(server, session)).rejects.toMatchObject({ problem: "expired" });
});

test("a finished conversion is closed even as the page unloads, and closing never fails", async () => {
  routes[`DELETE /api/v1/hls/${session}`] = () => new Response(null, { status: 204 });
  await seedpipe.hlsClose(server, session);
  expect(requests.mock.calls[0][1]).toMatchObject({ method: "DELETE", keepalive: true });
  globalThis.fetch = mock(async () => {
    throw new TypeError("offline");
  });
  expect(await seedpipe.hlsClose(server, session)).toBeUndefined();
});

test("a playback rate change is told to seedpipe in percent", async () => {
  routes[`POST /api/v1/hls/${session}/rate`] = () => new Response(null, { status: 204 });
  await seedpipe.hlsRate(server, session, 150);
  expect(JSON.parse(requests.mock.calls[0][1].body)).toEqual({ percent: 150 });
});

test("the player's conversion driver starts, polls, rates and closes one file's conversions", async () => {
  routes[`POST /api/v1/torrents/${hash}/files/1/hls`] = () => json({ id: session, stream: signedStream, subtitles: signedSubs }, { status: 202 });
  routes[`GET /api/v1/hls/${session}`] = () => json({ state: "starting" });
  routes[`POST /api/v1/hls/${session}/rate`] = () => new Response(null, { status: 204 });
  routes[`DELETE /api/v1/hls/${session}`] = () => new Response(null, { status: 204 });
  const api = seedpipe.hlsApi(server, hash, 2, 4);
  expect((await api.start(30000)).stream).toBe(`${server}${signedStream}`);
  expect(JSON.parse(requests.mock.calls[0][1].body)).toEqual({ start_ms: 30000, audio: "4" });
  expect(await api.status(session)).toEqual({ state: "starting" });
  await api.rate(session, 125);
  await api.close(session);
  expect(requests.mock.calls.map(([t, i]) => `${i.method || "GET"} ${t.pathname}`)).toEqual([
    `POST /api/v1/torrents/${hash}/files/1/hls`,
    `GET /api/v1/hls/${session}`,
    `POST /api/v1/hls/${session}/rate`,
    `DELETE /api/v1/hls/${session}`,
  ]);
});

test("a torrent's live stats come with it, and are left out when seedpipe has none", async () => {
  const at = "https://live.example";
  routes[`GET /api/v1/torrents/${hash}`] = () => json({ info_hash: hash, file_count: 0 });
  expect(await seedpipe.live(at, hash)).toMatchObject({ value: { info_hash: hash } });
  routes[`GET /api/v1/torrents/${hash}/status`] = () => json({ peers: { connected: 3 } });
  expect((await seedpipe.live(at, hash)).value).toEqual({ info_hash: hash, file_count: 0, status: { peers: { connected: 3 } } });
});

test("what a file is, is asked for until seedpipe has read its header, then kept", async () => {
  const at = "https://media.example";
  const path = `GET /api/v1/torrents/${hash}/files/0/info`;
  expect(await seedpipe.media(at, hash, 1)).toBeNull();
  routes[path] = () => json({ header_resident: false });
  expect(await seedpipe.media(at, hash, 1)).toEqual({ header_resident: false });
  routes[path] = () => json({ header_resident: true, container: "matroska" });
  await seedpipe.media(at, hash, 1);
  delete routes[path];
  expect(await seedpipe.media(at, hash, 1)).toEqual({ header_resident: true, container: "matroska" });
  expect(requests).toHaveBeenCalledTimes(3);
});
