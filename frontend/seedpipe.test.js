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
  expect(await seedpipe.check(server)).toEqual({ version: "seedpipe 0.2.0" });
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

test("a seedpipe's list holds every page of torrents with their files, and the magnets it is resolving", async () => {
  const other = "1111111111111111111111111111111111111111";
  const resolving = "2222222222222222222222222222222222222222";
  routes["GET /api/v1/torrents?limit=500"] = () => json([{ info_hash: hash, name: "Sintel", file_count: 1 }], { headers: { "X-Next-Cursor": "c2" } });
  routes["GET /api/v1/torrents?limit=500&cursor=c2"] = () => json([{ info_hash: other, name: "Waiting", file_count: 0 }]);
  routes[`GET /api/v1/torrents/${hash}/files`] = () => json([{ index: 0, path: "Sintel.mkv", length: 10 }]);
  routes["GET /api/v1/adds"] = () => json([{ info_hash: resolving, state: "resolving" }, { info_hash: hash, state: "done" }]);
  expect(await seedpipe.list(server)).toEqual({
    value: [
      { info_hash: hash, name: "Sintel", file_count: 1, files: [{ index: 0, path: "Sintel.mkv", length: 10 }] },
      { info_hash: other, name: "Waiting", file_count: 0 },
      { info_hash: resolving, file_count: 0 },
    ],
  });
});

test("a user adds a magnet to their seedpipe with the title and its TMDB page", async () => {
  routes["POST /api/v1/torrents"] = () => json({ info_hash: hash }, { status: 201 });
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

test("a magnet seedpipe is still resolving counts as added", async () => {
  routes["POST /api/v1/torrents"] = () => new Response("", { status: 503, headers: { Location: `/api/v1/adds/${hash}` } });
  expect(await seedpipe.add(server, { link: `magnet:?xt=urn:btih:${hash}` })).toEqual({ hash });
});

test("a busy seedpipe without an add job did not add", async () => {
  routes["POST /api/v1/torrents"] = () => new Response("", { status: 503 });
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
  await seedpipe.saveResume(server, hash, 2, 61.7);
  expect(JSON.parse(requests.mock.calls[0][1].body)).toEqual({ position_ms: 61000 });
  routes[`GET /api/v1/torrents/${hash}/files`] = () => json([{ index: 1, resume_position_ms: 61500 }]);
  expect(await seedpipe.resumeAt(server, hash, 2)).toBe(61);
});

test("a torrent's playlist is seedpipe's signed one", async () => {
  routes["POST /api/v1/play"] = () => json({ url: "/s", playlist: "/api/v1/playlist/x?sig=1" });
  routes["GET /api/v1/playlist/x?sig=1"] = () => new Response("#EXTM3U\n");
  expect(await seedpipe.playlist(server, hash)).toMatchObject({ value: "#EXTM3U\n" });
});
