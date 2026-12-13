import { afterEach, beforeEach, expect, mock, test } from "bun:test";

const originalFetch = globalThis.fetch;
const originalWindow = globalThis.window;
const originalStorage = globalThis.localStorage;
globalThis.window = { location: { protocol: "https:" } };
await import("./torrserver.js");
const client = globalThis.window;
const server = "https://nas.example:8091";
const added = '{"hash":"08ada5a7a6183aae1e09d831df6748d566095a10"}';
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
  requests = mock(async () => new Response(added));
  globalThis.fetch = requests;
});

afterEach(() => {
  globalThis.fetch = originalFetch;
  globalThis.window = originalWindow;
  globalThis.localStorage = originalStorage;
});

const form = () => {
  const el = new EventTarget();
  const events = [];
  el.addEventListener("ts-added", (evt) => events.push(evt.detail));
  return { el, events };
};

test("a user adds a magnet directly to their TorrServer with title and poster", async () => {
  const { el, events } = form();
  await client.tsAddTorrent(el, server, {
    link: " magnet:?xt=urn:btih:08ada5a7a6183aae1e09d831df6748d566095a10 ",
    title: " Sintel ",
    poster: " https://image.tmdb.org/t/p/w500/sintel.jpg ",
  });
  expect(requests).toHaveBeenCalledTimes(1);
  const [target, init] = requests.mock.calls[0];
  expect(target.href).toBe("https://nas.example:8091/torrents");
  expect(init.method).toBe("POST");
  expect(init.headers["Content-Type"]).toBe("application/json");
  expect(JSON.parse(init.body)).toEqual({
    action: "add",
    link: "magnet:?xt=urn:btih:08ada5a7a6183aae1e09d831df6748d566095a10",
    title: "Sintel",
    poster: "https://image.tmdb.org/t/p/w500/sintel.jpg",
    save_to_db: true,
  });
  expect(events).toEqual([
    { adding: true, ok: false, problem: "", status: 0 },
    { adding: false, ok: true, problem: "", status: 0, added:1, refused:[], failed:[], engine: "" },
  ]);
});

test("a user uploads a torrent file with metadata and their browser-only login", async () => {
  client.tsSaveLogin(server, "евгений", "пароль");
  const { el, events } = form();
  await client.tsAddTorrent(el, server, {
    file: new File(["d4:infod4:name6:Sintelee"], "Sintel.torrent"),
    title: "Sintel",
    poster: "https://image.tmdb.org/t/p/w500/sintel.jpg",
  });
  const [target, init] = requests.mock.calls[0];
  expect(target.href).toBe("https://nas.example:8091/torrent/upload");
  expect(init.headers.Authorization).toBe("Basic 0LXQstCz0LXQvdC40Lk60L/QsNGA0L7Qu9GM");
  expect(init.headers["Content-Type"]).toBeUndefined();
  expect(init.body).toBeInstanceOf(FormData);
  expect(init.body.get("file").name).toBe("Sintel.torrent");
  expect(await init.body.get("file").text()).toBe("d4:infod4:name6:Sintelee");
  expect(init.body.get("save")).toBe("true");
  expect(init.body.get("title")).toBe("Sintel");
  expect(init.body.get("poster")).toBe("https://image.tmdb.org/t/p/w500/sintel.jpg");
  expect(events.at(-1).ok).toBe(true);
});

test("invalid links and files are refused before contacting TorrServer", async () => {
  for (const input of [
    {},
    { link: "javascript:alert(1)" },
    { link: "ftp://example.com/movie.torrent" },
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

test("switching TorrServers aborts an add and suppresses its late success", async () => {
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

test("TorrServer failures are reported without success and the form can retry", async () => {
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

test("an HTTPS page explains a remote HTTP TorrServer without sending a request", async () => {
  const { el, events } = form();
  await client.tsAddTorrent(el, "http://nas.example:8090", { link: "https://example.com/movie.torrent" });
  expect(requests).not.toHaveBeenCalled();
  expect(events.at(-1)).toMatchObject({ adding: false, ok: false, problem: "mixed" });
});

test("an HTTPS page can add to localhost with its saved login", async () => {
  client.tsSaveLogin("http://localhost:8090", "user", "pass");
  const { el, events } = form();
  await client.tsAddTorrent(el, "http://localhost:8090", { link: "https://example.com/movie.torrent" });
  expect(requests.mock.calls[0][0].href).toBe("http://localhost:8090/torrents");
  expect(requests.mock.calls[0][1].headers.Authorization).toBe("Basic dXNlcjpwYXNz");
  expect(events.at(-1).ok).toBe(true);
});

test("an upload rejected inside TorrServer is a failure even with HTTP 200", async () => {
  for (const body of ["null", "[]", "{}", "not JSON"]) {
    requests.mockImplementation(() => new Response(body));
    const { el, events } = form();
    await client.tsAddTorrent(el, server, { file: new File(["definitely invalid torrent"], "bad.torrent") });
    expect(events.at(-1)).toMatchObject({ adding: false, ok: false, problem: "status", status: 200 });
  }
});

test("a title page adds a release with its TMDB identity and category", async () => {
  const { el, events } = form();
  await client.tsAddTorrent(el, server, {
    link: "magnet:?xt=urn:btih:08ada5a7a6183aae1e09d831df6748d566095a10",
    title: "Dune (2021)", poster: "https://image.tmdb.org/t/p/w500/d.jpg",
    mediaId: 438631, mediaType: "movie",
  });
  const body = JSON.parse(requests.mock.calls[0][1].body);
  expect(body.category).toBe("movie");
  expect(JSON.parse(body.data)).toEqual({ tmdb: { id: 438631, type: "movie" } });
  expect(events.at(-1).ok).toBe(true);
});

test("a viewer loads files and HLS tracks using only their browser's TorrServer login", async () => {
  client.tsSaveLogin(server, "viewer", "browser-secret");
  const el = new EventTarget();
  const events = [];
  el.addEventListener("ts-player", (evt) => events.push(evt.detail));
  requests.mockImplementation(async (target) => new Response(JSON.stringify(target.pathname.endsWith('/probe')
    ? { Tracks: [{Index:0,Type:"audio",Language:"en"}] }
    : { hash: "08ada5a7a6183aae1e09d831df6748d566095a10", file_stats: [{id:1,path:"Sintel.mp4"}] })));
  await client.tsPlayerLoad(el, server, "08ada5a7a6183aae1e09d831df6748d566095a10", 1, "hls", 1);
  expect(requests.mock.calls.map(([target]) => target.href)).toEqual([
    "https://nas.example:8091/torrents",
    "https://nas.example:8091/gst/08ada5a7a6183aae1e09d831df6748d566095a10/probe?index=1",
  ]);
  expect(requests.mock.calls.every(([, init]) => init.headers.Authorization === `Basic ${btoa('viewer:browser-secret')}`)).toBe(true);
  expect(events[0].probe.Tracks[0].Language).toBe("en");
  expect(JSON.stringify(events)).not.toContain("browser-secret");
});

test("an HLS viewer sends heartbeats and stops them when closing", async () => {
 const el=new EventTarget();
 client.tsSaveLogin(server,"viewer","browser-secret");
 const links=await client.tsPlayerLease(el,server,"08ada5a7a6183aae1e09d831df6748d566095a10",1,"hls",0);
 expect(links.stream).toBe("https://nas.example:8091/gst/08ada5a7a6183aae1e09d831df6748d566095a10/master.m3u8?index=1&audio=0");
 await client.tsPlayerTick(el);
 await client.tsPlayerRelease(el);
 await client.tsPlayerRelease(el);
 expect(requests.mock.calls.map(([target])=>target.pathname)).toEqual(["/torrents","/settings","/gst/08ada5a7a6183aae1e09d831df6748d566095a10/master.m3u8","/gst/08ada5a7a6183aae1e09d831df6748d566095a10/heartbeat"]);
 await client.tsPlayerTick(el);
 expect(requests).toHaveBeenCalledTimes(4);
});

test("an HLS viewer starts TorrServer's task before its first heartbeat", async () => {
  const el = new EventTarget();
  const hash = "08ada5a7a6183aae1e09d831df6748d566095a10";
  const stats = [];
  el.addEventListener("ts-player-stats", evt => stats.push(evt.detail));
  // TorrServer has no HLS task for a file until its master playlist is asked for.
  let task = false;
  requests.mockImplementation(async target => {
    if (target.pathname.endsWith("/master.m3u8")) { task = true; return new Response("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1\nv.m3u8"); }
    if (target.pathname.endsWith("/heartbeat")) return task ? Response.json({}) : new Response("", {status: 404});
    return Response.json(target.pathname === "/torrents" ? {hash} : {});
  });
  await client.tsPlayerLease(el, server, hash, 1, "hls", 0);
  await client.tsPlayerTick(el);
  expect(requests.mock.calls.map(([target]) => target.pathname)).toEqual(["/torrents", "/settings", `/gst/${hash}/master.m3u8`, `/gst/${hash}/heartbeat`]);
  expect(stats.at(-1).heartbeatProblem).toBe("");
  await client.tsPlayerRelease(el);
});

test("changing an HLS audio track does not remove another viewer's shared task", async () => {
  const el = new EventTarget();
  const hash = "08ada5a7a6183aae1e09d831df6748d566095a10";
  await client.tsPlayerLease(el, server, hash, 1, "hls", 0);
  const next = await client.tsPlayerLease(el, server, hash, 1, "hls", 1);
  expect(next.stream).toEndWith("index=1&audio=1");
  expect(requests).not.toHaveBeenCalled();
  await client.tsPlayerRelease(el);
});

test("closing during a slow probe prevents a late result from reopening playback",async()=>{
 const el=new EventTarget();const events=[];
 el.addEventListener('ts-player',evt=>events.push(evt.detail));
 let finish;
 requests.mockImplementation(async target=> target.pathname.endsWith('/probe') ? new Promise(resolve=>{finish=resolve}) : new Response(JSON.stringify({hash:'08ada5a7a6183aae1e09d831df6748d566095a10',file_stats:[]})));
 const loading=client.tsPlayerLoad(el,server,'08ada5a7a6183aae1e09d831df6748d566095a10',1,'hls',1);
 while(!finish) await new Promise(resolve=>setTimeout(resolve,1));
 await client.tsPlayerCancel(el);
 finish(new Response('{"Tracks":[]}'));
 await loading;
 expect(events).toEqual([]);
});

test("invalid playback metadata reports a failure instead of leaving the player loading", async () => {
  const hash = "aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111";
  for (const value of [null, [], {hash:"bbbb1111bbbb1111bbbb1111bbbb1111bbbb1111"}]) {
    globalThis.fetch = async () => Response.json(value);
    const el = new EventTarget();
    const events = [];
    el.addEventListener("ts-player", evt => events.push(evt.detail));
    await client.tsPlayerLoad(el, server, hash, 1, "direct", 1);
    expect(events[0].problem).toBe("unreachable");
    expect(events[0].torrent).toBeNull();
  }
});

test("closing one viewer does not remove the HLS task used by another viewer", async () => {
  const first = new EventTarget();
  const second = new EventTarget();
  const hash = "aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111";
  await client.tsPlayerLease(first, server, hash, 1, "hls", 0);
  await client.tsPlayerLease(second, server, hash, 1, "hls", 0);
  await client.tsPlayerRelease(first);
  expect(requests).not.toHaveBeenCalled();
  requests.mockImplementation(async target => Response.json(target.pathname === "/torrents" ? {hash} : {}));
  await client.tsPlayerTick(second);
  expect(requests.mock.calls.map(([target]) => target.pathname)).toEqual(["/torrents", "/settings", `/gst/${hash}/master.m3u8`, `/gst/${hash}/heartbeat`]);
  await client.tsPlayerRelease(second);
});

test("routine list polling cannot cancel the viewer's file refresh", async () => {
  const el = new EventTarget();
  const hash = "aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111";
  const events = [];
  el.addEventListener("ts-files", evt => events.push(evt.detail));
  let finish;
  requests.mockImplementation(async (target, init) => JSON.parse(init.body).action === "get"
    ? new Promise(resolve => {finish = resolve}) : Response.json([]));
  const files = client.tsPlayerFiles(el, server, hash);
  await client.tsList(el, server, true);
  finish(Response.json({hash, file_stats:[{id:1,path:"Sintel.mp4"}]}));
  await files;
  expect(events).toHaveLength(1);
  expect(events[0].torrent.file_stats[0].path).toBe("Sintel.mp4");
});

test("settings read relays only editable fields and keeps the login in the browser", async () => {
 client.tsSaveLogin(server, "viewer", "secret");
 requests.mockImplementation(async () => Response.json({CacheSize:268435456, TMDBApiKey:"private", NewOption:7}));
 const el = new EventTarget();
 const events = [];
 el.addEventListener("ts-settings", evt => events.push(evt.detail));
 await client.tsSettingsRead(el, server, "streaming", ["CacheSize"], 1);
 expect(requests.mock.calls[0][0].href).toBe(server + "/settings");
 expect(JSON.parse(requests.mock.calls[0][1].body)).toEqual({action:"get"});
 expect(requests.mock.calls[0][1].headers.Authorization).toBe("Basic dmlld2VyOnNlY3JldA==");
 expect(events.at(-1)).toEqual({url:server, section:"streaming", nonce:1, values:{CacheSize:268435456}, problem:"", status:0});
});

test("saving merges validated changes into fresh settings preserving future fields", async () => {
 const el = new EventTarget(); const events = [];
 el.addEventListener("ts-settings-saved", evt => events.push(evt.detail));
 requests.mockImplementation(async (_target, init) => {
  if (JSON.parse(init.body).action === "get") return Response.json({CacheSize:67108864, NewOption:{enabled:true}, TMDBApiKey:"private"});
  return new Response("");
 });
 await client.tsSettingsWrite(el,server,"streaming",{CacheSize:268435456},3);
 expect(JSON.parse(requests.mock.calls[1][1].body)).toEqual({action:"set",sets:{CacheSize:268435456,NewOption:{enabled:true},TMDBApiKey:"private"}});
 expect(events.at(-1)).toEqual({url:server,nonce:3,busy:false,ok:true,problem:"",status:0});
});

test("GStreamer saves preserve new fields and report rejected credentials", async () => {
 const el = new EventTarget(); const saved = [];
 el.addEventListener("ts-settings-saved",evt => saved.push(evt.detail));
 requests.mockImplementation(async (_target,init) => init.method === "POST" ? new Response("",{status:401}) : Response.json({built_in:true,config:{MaxTasks:4,NewCodec:true}}));
 await client.tsSettingsWrite(el,server,"gstreamer",{MaxTasks:2},4);
 expect(JSON.parse(requests.mock.calls[1][1].body)).toEqual({action:"set",config:{MaxTasks:2,NewCodec:true}});
 expect(saved.at(-1).problem).toBe("login");
 expect(saved.at(-1).ok).toBe(false);
});

test("switching servers during a settings read suppresses the old reply", async () => {
 const el = new EventTarget(); const events = []; let oldReply;
 el.addEventListener("ts-settings",evt => events.push(evt.detail));
 requests.mockImplementationOnce(() => new Promise(resolve => {oldReply = resolve}));
 requests.mockImplementationOnce(async () => Response.json({CacheSize:134217728}));
 const old = client.tsSettingsRead(el,server,"streaming",["CacheSize"],5);
 await Promise.resolve();
 await client.tsSettingsRead(el,"https://other.example","streaming",["CacheSize"],6);
 oldReply(Response.json({CacheSize:67108864})); await old;
 expect(events).toHaveLength(1);
 expect(events[0].url).toBe("https://other.example");
});

test("unsupported GStreamer builds and malformed settings cannot trigger saves", async () => {
 for (const value of [null, [], {built_in:false}, {built_in:true,config:null}]) {
  const el = new EventTarget(); const saved = [];
  el.addEventListener("ts-settings-saved",evt => saved.push(evt.detail));
  requests.mockClear(); requests.mockImplementation(async () => Response.json(value));
  await client.tsSettingsWrite(el,server,"gstreamer",{MaxTasks:2},7);
  expect(requests).toHaveBeenCalledTimes(1);
  expect(saved.at(-1).ok).toBe(false);
 }
});

test("closing settings during the fresh read prevents a late write", async () => {
 const el = new EventTarget(); let reply;
 requests.mockImplementation(() => new Promise(resolve => {reply=resolve}));
 const save = client.tsSettingsWrite(el,server,"streaming",{CacheSize:134217728},10);
 await Promise.resolve();
 client.tsSettingsCancel(el);
 reply(Response.json({CacheSize:67108864})); await save;
 expect(requests).toHaveBeenCalledTimes(1);
});

test("shared player stats receive actual cache capacity without relaying settings secrets", async () => {
 const el = new EventTarget(); const events = []; const hash = "08ada5a7a6183aae1e09d831df6748d566095a10";
 el.addEventListener("ts-player-stats",evt=>events.push(evt.detail));
 requests.mockImplementation(async target => Response.json(target.pathname === "/torrents" ? {hash,preloaded_bytes:33554432} : target.pathname === "/settings" ? {CacheSize:67108864,TMDBApiKey:"private"} : {}));
 await client.tsPlayerLease(el,server,hash,1,"hls",0); await client.tsPlayerTick(el);
 expect(events[0].cacheSize).toBe(67108864);
 expect(JSON.stringify(events)).not.toContain("private");
 await client.tsPlayerRelease(el);
});

test("media comparison relays the selected audio and master playlist without login", async () => {
 const el = new EventTarget();
 const events=[]; el.addEventListener("ts-player-stats",evt=>events.push(evt.detail));
 const hash="08ada5a7a6183aae1e09d831df6748d566095a10";
 const probe={Tracks:[{Index:1,Type:"audio",Codec:"opus"}]};
 const master='#EXTM3U\n#EXT-X-STREAM-INF:CODECS="avc1.640028,mp4a.40.2"\nmain.m3u8\n';
 client.tsSaveLogin(server,"viewer","browser-secret");
 requests.mockImplementation(async target=> {
  if(target.pathname.endsWith("/probe")) return Response.json(probe);
  if(target.pathname.endsWith("master.m3u8")) return new Response(master);
  return Response.json(target.pathname === "/torrents" ? {hash} : {});
 });
 await client.tsPlayerLoad(el,server,hash,1,"hls",1);
 await client.tsPlayerLease(el,server,hash,1,"hls",1);
 await client.tsPlayerTick(el);
 expect(events[0].audio).toBe(1);
 expect(events[0].probe).toEqual(probe);
 expect(events[0].master).toBe(master);
 expect(JSON.stringify(events)).not.toContain("browser-secret");
 expect(requests.mock.calls.find(([target])=>target.pathname.endsWith("master.m3u8"))[0].search).toBe("?index=1&audio=1");
 await client.tsPlayerCancel(el);
});

test("a failed settings read is retried on the next tick instead of reporting no cache", async () => {
 const el = new EventTarget(); const events = []; const hash = "08ada5a7a6183aae1e09d831df6748d566095a10";
 el.addEventListener("ts-player-stats",evt=>events.push(evt.detail));
 let settingsReads = 0;
 requests.mockImplementation(async target => {
  if (target.pathname === "/settings") return ++settingsReads === 1 ? new Response("", {status:503}) : Response.json({CacheSize:67108864});
  return Response.json(target.pathname === "/torrents" ? {hash} : {});
 });
 await client.tsPlayerLease(el,server,hash,1,"direct",0);
 await client.tsPlayerTick(el); await client.tsPlayerTick(el); await client.tsPlayerTick(el);
 expect(events.map(e => e.cacheSize)).toEqual([0, 67108864, 67108864]);
 expect(settingsReads).toBe(2);
 await client.tsPlayerRelease(el);
});

test("the shared add form sends multiple links and files directly to TorrServer", async () => {
 const {el,events}=form();
 const file = new File(["d4:infodee"],"fixture.torrent");
 await client.tsAddTorrent(el,server,{links:`https://tracker.example/one.torrent\nhttps://tracker.example/two.torrent`,files:[file],title:"Ignored for a batch"});
 expect(requests).toHaveBeenCalledTimes(3);
 expect(JSON.parse(requests.mock.calls[0][1].body).title).toBe("");
 expect(requests.mock.calls[2][0].pathname).toBe("/torrent/upload");
 expect(requests.mock.calls[2][1].body.get("file").name).toBe("fixture.torrent");
 expect(events.at(-1).ok).toBe(true);
});

test("a shared form batch adds valid entries and continues after a TorrServer failure", async () => {
 const {el,events}=form();
 requests.mockImplementation(async target => new Response(target.pathname === '/torrents' && requests.mock.calls.length === 2 ? "failure" : added,{status:requests.mock.calls.length === 2 ? 500 : 200}));
 await client.tsAddTorrent(el,server,{links:"file:///private.txt\nhttps://tracker.example/one.torrent\nhttps://tracker.example/two.torrent\nhttps://tracker.example/three.torrent"});
 expect(requests).toHaveBeenCalledTimes(3);
 expect(events.at(-1).added).toBe(2);
 expect(events.at(-1).refused).toEqual(["file:///private.txt"]);
 expect(events.at(-1).failed).toEqual(["https://tracker.example/two.torrent"]);
 expect(events.at(-1).ok).toBe(false);
});

const certificateEvents = () => {
  const el = new EventTarget();
  const events = [];
  el.addEventListener("ts-ssl", (evt) => events.push(evt.detail));
  return { el, events };
};

test("the TorrServer page reads the certificate of a TorrServer serving HTTPS, once", async () => {
  const status = { enabled: true, port: "8091", cert: { source: "user", issuer: "CN=R11,O=Let's Encrypt,C=US", trusted: true } };
  globalThis.fetch = requests = mock(async () => new Response(JSON.stringify(status)));
  client.tsSaveLogin(server, "admin", "secret");
  const { el, events } = certificateEvents();
  await client.tsSSL(el, server);
  await client.tsSSL(el, server); // unchanged: not posted again
  const [target, init] = requests.mock.calls[0];
  expect(target.href).toBe("https://nas.example:8091/ssl/status");
  expect(init.headers.Authorization).toBe(`Basic ${btoa("admin:secret")}`);
  expect(events).toEqual([{ url: server, status }]);
});

test("a TorrServer without HTTPS or older than MatriX.146 shows no certificate", async () => {
  const { el, events } = certificateEvents();
  globalThis.fetch = requests = mock(async () => new Response(JSON.stringify({ enabled: true, cert: {} })));
  await client.tsSSL(el, server);
  globalThis.fetch = requests = mock(async () => new Response("404 page not found", { status: 404 }));
  await client.tsSSL(el, server);
  await client.tsSSL(el, ""); // none picked, or it does not answer
  expect(events).toEqual([{ url: server, status: { enabled: true, cert: {} } }, { url: server, status: null }, { url: "", status: null }]);
});

const certificateChanges = () => {
  const el = new EventTarget();
  const events = [];
  for (const name of ["ts-ssl", "ts-ssl-change"]) el.addEventListener(name, (evt) => events.push([name, evt.detail]));
  return { el, events };
};
const sslStatus = (source) => ({ enabled: true, port: "8091", cert: { source, issuer: "CN=R11,O=Let's Encrypt,C=US" } });
const change = (fields) => ({ busy: "", ok: false, problem: "", status: 0, error: "", url: server, ...fields });

test("a user uploads a certificate and key straight from their browser to TorrServer", async () => {
  globalThis.fetch = requests = mock(async () => new Response(JSON.stringify(sslStatus("user"))));
  client.tsSaveLogin(server, "admin", "secret");
  const { el, events } = certificateChanges();
  await client.tsSSLChange(el, server, "upload", {
    cert: new File(["made-up certificate"], "fullchain.pem"),
    key: new File(["made-up key"], "privkey.pem"),
  });
  const [target, init] = requests.mock.calls[0];
  expect(target.href).toBe("https://nas.example:8091/ssl/upload");
  expect(init.method).toBe("POST");
  expect(init.headers.Authorization).toBe(`Basic ${btoa("admin:secret")}`);
  expect(await init.body.get("cert").text()).toBe("made-up certificate");
  expect(await init.body.get("key").text()).toBe("made-up key");
  expect(events).toEqual([
    ["ts-ssl-change", change({ busy: "upload" })],
    ["ts-ssl", { url: server, status: sslStatus("user") }],
    ["ts-ssl-change", change({ ok: true })],
  ]);
});

test("a user points TorrServer at certificate files on its machine", async () => {
  globalThis.fetch = requests = mock(async () => new Response(JSON.stringify(sslStatus("user"))));
  const { el } = certificateChanges();
  await client.tsSSLChange(el, server, "paths", { cert: " /etc/ssl/fullchain.pem ", key: "/etc/ssl/privkey.pem" });
  const [target, init] = requests.mock.calls[0];
  expect(target.href).toBe("https://nas.example:8091/ssl/paths");
  expect(init.headers["Content-Type"]).toBe("application/json");
  expect(JSON.parse(init.body)).toEqual({ cert: "/etc/ssl/fullchain.pem", key: "/etc/ssl/privkey.pem" });
});

test("a user goes back to a self-signed certificate or makes a new one", async () => {
  globalThis.fetch = requests = mock(async () => new Response(JSON.stringify(sslStatus("self-signed"))));
  const { el } = certificateChanges();
  await client.tsSSLChange(el, server, "selfsigned");
  await client.tsSSLChange(el, server, "regenerate");
  expect(requests.mock.calls.map(([target, init]) => [target.href, init.method])).toEqual([
    ["https://nas.example:8091/ssl/selfsigned", "POST"],
    ["https://nas.example:8091/ssl/regenerate", "POST"],
  ]);
});

test("TorrServer's reason for refusing a certificate is shown to the user", async () => {
  globalThis.fetch = requests = mock(async () => new Response(JSON.stringify({ error: "private key does not match certificate" }), { status: 400 }));
  const { el, events } = certificateChanges();
  await client.tsSSLChange(el, server, "upload", { cert: new File(["a"], "a.pem"), key: new File(["b"], "b.pem") });
  expect(events.at(-1)).toEqual(["ts-ssl-change", change({ problem: "status", status: 400, error: "private key does not match certificate" })]);
});

test("a certificate change without both files or paths never reaches TorrServer", async () => {
  const { el, events } = certificateChanges();
  await client.tsSSLChange(el, server, "upload", { cert: new File(["a"], "a.pem") });
  await client.tsSSLChange(el, server, "paths", { cert: "/etc/ssl/fullchain.pem", key: " " });
  await client.tsSSLChange(el, server, "delete");
  expect(requests).not.toHaveBeenCalled();
  expect(events).toEqual([["ts-ssl-change", change({ problem: "input" })], ["ts-ssl-change", change({ problem: "input" })]]);
});

test("a user downloads TorrServer's certificate with their browser-only login", async () => {
  globalThis.fetch = requests = mock(async () => new Response("made-up certificate"));
  client.tsSaveLogin(server, "admin", "secret");
  const anchor = { click: mock(() => {}) };
  const originalDocument = globalThis.document;
  globalThis.document = { createElement: () => anchor };
  try {
    await client.tsSSLDownload(server);
  } finally {
    globalThis.document = originalDocument;
  }
  const [target, init] = requests.mock.calls[0];
  expect(target.href).toBe("https://nas.example:8091/ssl/cert");
  expect(init.headers.Authorization).toBe(`Basic ${btoa("admin:secret")}`);
  expect(anchor.download).toBe("nas.example.crt");
  expect(anchor.click).toHaveBeenCalledTimes(1);
});

test("another address of the same TorrServer shows its certificate again", async () => {
  const status = { enabled: true, port: "8091", cert: { source: "self-signed" } };
  globalThis.fetch = requests = mock(async () => new Response(JSON.stringify(status)));
  const { el, events } = certificateEvents();
  await client.tsSSL(el, server);
  await client.tsSSL(el, "http://localhost:8090");
  expect(events).toEqual([{ url: server, status }, { url: "http://localhost:8090", status }]);
});

test("a certificate change names its TorrServer, so a late one is not shown for another", async () => {
  let finish;
  const other = { enabled: true, port: "8091", cert: { source: "user" } };
  globalThis.fetch = requests = mock((target) =>
    target.href.endsWith("/ssl/selfsigned") ? new Promise((resolve) => { finish = resolve; }) : Promise.resolve(new Response(JSON.stringify(other))));
  const { el, events } = certificateChanges();
  const pending = client.tsSSLChange(el, server, "selfsigned");
  await client.tsSSL(el, "http://localhost:8090"); // picked meanwhile
  finish(new Response(JSON.stringify(sslStatus("self-signed"))));
  await pending;
  expect(events.filter(([name]) => name === "ts-ssl").at(-1)).toEqual(["ts-ssl", { url: server, status: sslStatus("self-signed") }]);
});

test("the player tells the user's TorrServer where a file was left, for its other players", async () => {
  const hash = "08ada5a7a6183aae1e09d831df6748d566095a10";
  await client.tsViewedSet(server, hash, 2, 2530.7);
  const [target, init] = requests.mock.calls[0];
  expect(target.href).toBe("https://nas.example:8091/viewed");
  expect(JSON.parse(init.body)).toEqual({ action: "set", hash, file_index: 2, timecode: 2530 });
  await client.tsViewedSet(server, "not-a-hash", 2, 10);
  expect(requests).toHaveBeenCalledTimes(1);
});

test("the player reads where TorrServer's other players left a file", async () => {
  const hash = "08ada5a7a6183aae1e09d831df6748d566095a10";
  globalThis.fetch = async () => Response.json([{ hash, file_index: 1, timecode: 0 }, { hash, file_index: 2, timecode: 600.5 }]);
  expect(await client.tsTimecode(server, hash, 2)).toBe(600);
  expect(await client.tsTimecode(server, hash, 1)).toBe(0);
  globalThis.fetch = async () => new Response("", { status: 404 });
  expect(await client.tsTimecode(server, hash, 2)).toBe(0);
});

test("the TorrServer check tells HLS it could not check from HLS the TorrServer cannot do", async () => {
  const cases = [
    [Response.json({}), { hls: false, hlsKnown: false }],
    [Response.json({gstreamer:null}), { hls: false, hlsKnown: false }],
    [Response.json({gstreamer:[]}), { hls: false, hlsKnown: false }],
    [Response.json({gstreamer:{}}), { hls: false, hlsKnown: false }],
    [Response.json({gstreamer:{works:null}}), { hls: false, hlsKnown: false }],
    [new Response("404 page not found", { status: 404 }), { hls: false, hlsKnown: true }],
    [Response.json({ gstreamer: { works: false } }), { hls: false, hlsKnown: true }],
    [Response.json({ gstreamer: { works: true } }), { hls: true, hlsKnown: true }],
    [new Response("boom", { status: 500 }), { hls: false, hlsKnown: false }],
    [new Response("<html>"), { hls: false, hlsKnown: false }],
    [new TypeError("Failed to fetch"), { hls: false, hlsKnown: false }],
  ];
  for (const [gst, want] of cases) {
    globalThis.fetch = mock(async (url) => {
      if (String(url).endsWith("/gst/echo")) {
        if (gst instanceof Error) throw gst;
        return gst.clone();
      }
      return new Response("MatriX.146");
    });
    const el = new EventTarget();
    const statuses = [];
    el.addEventListener("ts-status", (evt) => statuses.push(evt.detail));
    await client.tsCheck(el, server);
    expect(statuses.at(-1)).toMatchObject({ ok: true, version: "MatriX.146", ...want });
  }
});

test("a file TorrServer no longer has is reported missing, not as a connection problem", async () => {
  const hash = "08ada5a7a6183aae1e09d831df6748d566095a10";
  const load = async (respond, index) => {
    const el = new EventTarget();
    const events = [];
    el.addEventListener("ts-player", (evt) => events.push(evt.detail));
    globalThis.fetch = requests = mock(respond);
    await client.tsPlayerLoad(el, server, hash, index, "direct", 1);
    return events.at(-1);
  };
  expect((await load(async () => new Response("not found", { status: 404 }), 1)).problem).toBe("missing");
  const gone = await load(async () => Response.json({ hash, file_stats: [{ id: 1, path: "Sintel.mp4" }] }), 3);
  expect(gone.problem).toBe("missing");
  expect(gone.torrent).toBeNull();
  expect((await load(async () => new Response("boom", { status: 500 }), 1)).problem).toBe("status");
});

test("refreshing playback readiness reads capabilities without loading or probing media", async () => {
  globalThis.fetch = requests = mock(async (url) => {
    const endpoint = new URL(url).pathname;
    if (endpoint === "/echo") return new Response("MatriX.147.2");
    if (endpoint === "/gst/echo") return Response.json({gstreamer:{works:true}});
    throw new Error(`Unexpected media request: ${endpoint}`);
  });
  const el = new EventTarget();
  const statuses = [];
  el.addEventListener("ts-status", (evt) => statuses.push(evt.detail));
  await client.tsCheck(el, server);
  expect(requests.mock.calls.map(([url]) => new URL(url).pathname)).toEqual(["/echo", "/gst/echo"]);
  expect(statuses.at(-1)).toMatchObject({ok:true,hls:true,hlsKnown:true});
});

test("a file-menu capability check reports readiness separately from torrent-list connection state", async () => {
  globalThis.fetch = mock(async (url) => new URL(url).pathname === "/echo" ? new Response("MatriX.147.2") : Response.json({gstreamer:{works:true}}));
  const el = new EventTarget();
  const connection = [], readiness = [];
  el.addEventListener("ts-status", (evt) => connection.push(evt.detail));
  el.addEventListener("ts-readiness", (evt) => readiness.push(evt.detail));
  await client.tsCheck(el, server, "ts-readiness");
  expect(connection).toEqual([]);
  expect(readiness.at(-1)).toMatchObject({ok:true,hls:true,hlsKnown:true});
});

const seedpipeServer = "https://seedpipe.example:8443";
const seedpipeHash = "08ada5a7a6183aae1e09d831df6748d566095a10";

test("a server the user added as a seedpipe is checked with its token, not as a TorrServer", async () => {
  client.tsSaveEngines({ [seedpipeServer]: "seedpipe" });
  client.tsSaveToken(seedpipeServer, "s3cret");
  requests = mock(async () => new Response(JSON.stringify({ version: "0.2.0" })));
  globalThis.fetch = requests;
  const el = new EventTarget();
  const events = [];
  el.addEventListener("ts-status", (evt) => events.push(evt.detail));
  await client.tsCheck(el, seedpipeServer);
  const [target, init] = requests.mock.calls[0];
  expect(target.href).toBe(`${seedpipeServer}/api/v1/status`);
  expect(init.headers.Authorization).toBe("Bearer s3cret");
  expect(events.at(-1)).toMatchObject({ ok: true, version: "seedpipe 0.2.0", hls: false, hlsKnown: true });
});

test("a seedpipe's list is told with its engine, so the page relays it as seedpipe's", async () => {
  client.tsSaveEngine(seedpipeServer, "seedpipe");
  requests = mock(async (target) => new Response(target.pathname === "/api/v1/torrents" ? JSON.stringify([{ info_hash: seedpipeHash, file_count: 0 }]) : "[]"));
  globalThis.fetch = requests;
  const el = new EventTarget();
  const events = [];
  el.addEventListener("ts-torrents", (evt) => events.push(evt.detail));
  await client.tsList(el, seedpipeServer);
  expect(events).toEqual([{ engine: "seedpipe", torrents: [{ info_hash: seedpipeHash, file_count: 0 }] }]);
});

test("a TorrServer's list is told with no engine", async () => {
  requests = mock(async () => new Response("[]"));
  globalThis.fetch = requests;
  const el = new EventTarget();
  const events = [];
  el.addEventListener("ts-torrents", (evt) => events.push(evt.detail));
  await client.tsList(el, server);
  expect(events).toEqual([{ engine: "", torrents: [] }]);
});

test("a seedpipe file plays from the signed link seedpipe makes", async () => {
  client.tsSaveEngine(seedpipeServer, "seedpipe");
  requests = mock(async () => new Response(JSON.stringify({ path: `/stream/${seedpipeHash}/0/Sintel.mkv?playback=1.0.ab` })));
  globalThis.fetch = requests;
  const links = await client.tsPlayerLease(new EventTarget(), seedpipeServer, seedpipeHash, 1, "direct", 0);
  const signed = `${seedpipeServer}/stream/${seedpipeHash}/0/Sintel.mkv?playback=1.0.ab`;
  expect(links).toEqual({ direct: signed, hls: "", file: `${seedpipeHash}:1`, stream: signed });
  expect(requests.mock.calls[0][0].href).toBe(`${seedpipeServer}/api/v1/torrents/${seedpipeHash}/playback`);
});

test("removing a torrent from a seedpipe deletes it there, and its cache cannot be dropped", async () => {
  client.tsSaveEngine(seedpipeServer, "seedpipe");
  requests = mock(async () => new Response("[]"));
  globalThis.fetch = requests;
  await client.tsTorrentAction(new EventTarget(), seedpipeServer, "drop", seedpipeHash);
  expect(requests.mock.calls.some(([, init]) => init.method === "DELETE")).toBe(false);
  await client.tsTorrentAction(new EventTarget(), seedpipeServer, "rem", seedpipeHash);
  expect(requests.mock.calls.find(([, init]) => init.method === "DELETE")[0].href).toBe(`${seedpipeServer}/api/v1/torrents/${seedpipeHash}`);
});

test("forgetting a seedpipe forgets its token and engine too", async () => {
  client.tsSaveEngine(seedpipeServer, "seedpipe");
  client.tsSaveToken(seedpipeServer, "s3cret");
  client.tsForgetLogin(seedpipeServer);
  expect(storage.size).toBe(0);
});

test("a seedpipe file's link for VLC or a TV is one seedpipe signed", async () => {
  client.tsSaveEngine(seedpipeServer, "seedpipe");
  requests = mock(async () => new Response(JSON.stringify({ path: `/stream/${seedpipeHash}/1/a.mkv?playback=9.1.cd` })));
  globalThis.fetch = requests;
  expect(await client.tsFileLink(seedpipeServer, seedpipeHash, 2)).toBe(`${seedpipeServer}/stream/${seedpipeHash}/1/a.mkv?playback=9.1.cd`);
  expect(await client.tsFileLink(server, seedpipeHash, 2)).toBe(`${server}/stream?link=${seedpipeHash}&index=2&play`);
});

test("a seedpipe file whose link could not be signed plays when the user retries", async () => {
  client.tsSaveEngine(seedpipeServer, "seedpipe");
  const el = new EventTarget();
  globalThis.fetch = mock(async () => new Response("", { status: 503 }));
  expect(await client.tsPlayerLease(el, seedpipeServer, seedpipeHash, 1, "direct", 0)).toBeNull();
  globalThis.fetch = mock(async () => new Response(JSON.stringify({ path: `/stream/${seedpipeHash}/0/a.mkv?playback=1.0.ab` })));
  expect((await client.tsPlayerLease(el, seedpipeServer, seedpipeHash, 1, "direct", 0))?.stream).toBe(`${seedpipeServer}/stream/${seedpipeHash}/0/a.mkv?playback=1.0.ab`);
});

test("a seedpipe with its HLS build converts for this browser's player only", async () => {
  client.tsSaveEngines({ [seedpipeServer]: "seedpipe" });
  globalThis.fetch = mock(async () => Response.json({ version: "0.7.0", hls: true }));
  const el = new EventTarget();
  const events = [];
  el.addEventListener("ts-status", (evt) => events.push(evt.detail));
  await client.tsCheck(el, seedpipeServer);
  expect(events.at(-1)).toMatchObject({ ok: true, hls: true, hlsKnown: true, hlsSession: true });
});

test("a seedpipe file played as HLS offers the tracks seedpipe can convert, by seedpipe's ids", async () => {
  client.tsSaveEngine(seedpipeServer, "seedpipe");
  let reads = 0;
  globalThis.fetch = mock(async (target) => {
    const path = target.pathname;
    if (path === `/api/v1/torrents/${seedpipeHash}`) return Response.json({ info_hash: seedpipeHash, name: "Sintel", file_count: 1 });
    if (path === `/api/v1/torrents/${seedpipeHash}/files`) return Response.json([{ index: 0, path: ["Sintel", "Sintel.mkv"], bytes: 10 }, { index: 1, path: ["Sintel", "Trailer.mp4"], bytes: 1 }]);
    if (path === `/api/v1/torrents/${seedpipeHash}/files/0/tracks`) {
      if (reads++ === 0) return Response.json({ state: "pending", tracks: [] });
      return Response.json({ state: "ready", tracks: [
        { id: "1", kind: "video", codec: "V_MPEG4/ISO/AVC", language: "und", name: null, default: true, forced: false, enabled: true, supported: true },
        { id: "2", kind: "audio", codec: "A_AC3", language: "rus", name: "Dub", default: true, forced: false, enabled: true, supported: true },
        { id: "3", kind: "audio", codec: "A_TRUEHD", language: "eng", name: null, default: false, forced: false, enabled: true, supported: false },
        { id: "4", kind: "subtitle", codec: "S_TEXT/UTF8", language: "eng", name: "Full", default: false, forced: false, enabled: true, supported: true },
      ] });
    }
    return new Response("", { status: 404 });
  });
  const el = new EventTarget();
  const events = [];
  el.addEventListener("ts-player", (evt) => events.push(evt.detail));
  await client.tsPlayerLoad(el, seedpipeServer, seedpipeHash, 1, "hls", 7);
  expect(events.at(-1).probe).toEqual({ Container: "", Tracks: [
    { Index: 2, Type: "audio", Codec: "A_AC3", Title: "Dub", Language: "rus" },
    { Index: 4, Type: "sub", Codec: "S_TEXT/UTF8", Title: "Full", Language: "eng" },
  ] });
  expect(reads).toBe(2);
  expect(events.at(-1).mkv).toBe(true);
  // seedpipe converts only MKV files: another plays Direct, with no tracks to ask for.
  await client.tsPlayerLoad(el, seedpipeServer, seedpipeHash, 2, "hls", 8);
  expect(events.at(-1)).toMatchObject({ nonce: 8, mkv: false, probe: null });
  expect(reads).toBe(2);
});

test("a seedpipe file whose name could not be read is still offered for conversion", async () => {
  client.tsSaveEngine(seedpipeServer, "seedpipe");
  globalThis.fetch = mock(async (target) => {
    const path = target.pathname;
    if (path === `/api/v1/torrents/${seedpipeHash}`) return Response.json({ info_hash: seedpipeHash, name: "Sintel", file_count: 1 });
    if (path === `/api/v1/torrents/${seedpipeHash}/files/0/tracks`) return Response.json({ state: "ready", tracks: [] });
    return new Response("", { status: 503 });
  });
  const el = new EventTarget();
  const events = [];
  el.addEventListener("ts-player", (evt) => events.push(evt.detail));
  await client.tsPlayerLoad(el, seedpipeServer, seedpipeHash, 1, "hls", 9);
  expect(events.at(-1)).toMatchObject({ nonce: 9, mkv: true, probe: { Container: "", Tracks: [] } });
});

test("a seedpipe file played as HLS hands the player a conversion of the chosen audio", async () => {
  client.tsSaveEngine(seedpipeServer, "seedpipe");
  client.tsSaveToken(seedpipeServer, "s3cret");
  const calls = [];
  globalThis.fetch = mock(async (target, init) => {
    calls.push([init?.method || "GET", target.pathname, init?.body]);
    if (target.pathname.endsWith("/playback")) return Response.json({ path: `/stream/${seedpipeHash}/0/a.mkv?playback=1.0.ab` });
    return new Response(JSON.stringify({ id: "s1", status: "/api/v1/hls/s1", stream: "/hls/s1/1/x/index.m3u8", subtitles: "/hls/s1/1/x/subs/" }), { status: 202, headers: { "Content-Type": "application/json" } });
  });
  const links = await client.tsPlayerLease(new EventTarget(), seedpipeServer, seedpipeHash, 1, "hls", 4);
  expect(links.direct).toBe(`${seedpipeServer}/stream/${seedpipeHash}/0/a.mkv?playback=1.0.ab`);
  expect(links.stream).toBe("");
  const started = await links.session.start(30000);
  expect(started.stream).toBe(`${seedpipeServer}/hls/s1/1/x/index.m3u8`);
  expect(calls.at(-1)).toEqual(["POST", `/api/v1/torrents/${seedpipeHash}/files/0/hls`, JSON.stringify({ start_ms: 30000, audio: "4" })]);
});

test("editing a TorrServer shows its username, and only whether a password is kept", () => {
  client.tsSaveLogin(server, "ann", "s3cret");
  expect(client.tsKept(server)).toEqual({ user: "ann", secret: true });
  expect(client.tsKept("https://other.example")).toEqual({ user: "", secret: false });
});

test("an address changed in an edit keeps the password left empty", async () => {
  client.tsSaveLogin(server, "ann", "s3cret");
  client.tsEditLogin(server, "https://new.example", "", { user: "ann", pass: "" });
  await client.tsCheck(new EventTarget(), "https://new.example");
  expect(requests.mock.calls[0][1].headers.Authorization).toBe(`Basic ${btoa("ann:s3cret")}`);
});

test("an edit changes a TorrServer's password, and an emptied username forgets the login", () => {
  client.tsSaveLogin(server, "ann", "old");
  client.tsEditLogin(server, server, "", { user: " ann ", pass: "new" });
  expect(JSON.parse(storage.get(`mt-ts-login:${server}`))).toEqual({ user: "ann", pass: "new" });
  client.tsEditLogin(server, server, "", { user: "", pass: "" });
  expect(storage.size).toBe(0);
});

test("another user's password is not kept for a new username", () => {
  client.tsSaveLogin(server, "ann", "s3cret");
  client.tsEditLogin(server, server, "", { user: "bob", pass: "" });
  expect(JSON.parse(storage.get(`mt-ts-login:${server}`))).toEqual({ user: "bob", pass: "" });
});

test("an edit of a seedpipe changes its token, or keeps it when left empty", async () => {
  client.tsSaveEngine(seedpipeServer, "seedpipe");
  client.tsSaveToken(seedpipeServer, "old");
  expect(client.tsKept(seedpipeServer)).toEqual({ user: "", secret: true });
  client.tsEditLogin(seedpipeServer, "https://new.example", "seedpipe", { token: "" });
  await client.tsCheck(new EventTarget(), "https://new.example");
  expect(requests.mock.calls[0][1].headers.Authorization).toBe("Bearer old");
  client.tsEditLogin(seedpipeServer, seedpipeServer, "seedpipe", { token: " new " });
  expect(storage.get(`mt-sp-token:${seedpipeServer}`)).toBe("new");
});

test("a new server's login is kept as typed, not a forgotten one's at its address", () => {
  client.tsSaveToken(seedpipeServer, "stale");
  client.tsEditLogin("", seedpipeServer, "seedpipe", { token: "" });
  expect(client.tsKept(seedpipeServer)).toEqual({ user: "", secret: false });
  client.tsEditLogin("", server, "", { user: "ann", pass: "s3cret" });
  expect(client.tsKept(server)).toEqual({ user: "ann", secret: true });
});
