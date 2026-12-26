import {beforeEach,afterEach,expect,test,mock} from "bun:test";

// hls.js stands in for the browser's Media Source Extensions: a fake records
// how the player configures it. Unsupported by default, as in bun.
const hlsInstances=[];
class FakeHls{
 static supported=false;
 static isSupported(){return FakeHls.supported}
 static Events={MANIFEST_LOADED:"manifestLoaded",MANIFEST_PARSED:"manifestParsed",SUBTITLE_TRACK_SWITCH:"subtitleTrackSwitch",ERROR:"error"};
 static ErrorDetails={MANIFEST_INCOMPATIBLE_CODECS_ERROR:"manifestIncompatibleCodecsError",BUFFER_INCOMPATIBLE_CODECS_ERROR:"bufferIncompatibleCodecsError",BUFFER_ADD_CODEC_ERROR:"bufferAddCodecError"};
 static ErrorTypes={NETWORK_ERROR:"networkError",MEDIA_ERROR:"mediaError"};
 constructor(config){this.config=config;this.handlers={};this.destroyed=false;hlsInstances.push(this)}
 on(name,fn){this.handlers[name]=fn}
 loadSource(url){this.source=url}
 attachMedia(media){this.media=media}
 destroy(){this.destroyed=true}
}
mock.module("hls.js",()=>({default:FakeHls}));

const savedWindow=globalThis.window;
const savedDocument=globalThis.document;
const savedStorage=globalThis.localStorage;
const savedFetch=globalThis.fetch;
const savedVTTCue=globalThis.VTTCue;
const playerWindow=Object.assign(new EventTarget(),{location:{origin:"https://movies.example"}});
globalThis.window=playerWindow;
const player=await import("./player.js");
player.setPlayerTimings({poll:1,keepalive:5,subtitles:5,release:40});
let video,events,stored;

const ranges=(...pairs)=>({length:pairs.length,start:(i)=>pairs[i][0],end:(i)=>pairs[i][1]});
const settle=async(n=10)=>{for(let i=0;i<n;i++)await new Promise((r)=>setTimeout(r,0))};
const wait=(ms)=>new Promise((r)=>setTimeout(r,ms));

beforeEach(()=>{
 globalThis.window=playerWindow;
 FakeHls.supported=false;
 hlsInstances.length=0;
 events=[];
 stored=null;
 video=new EventTarget();
 const dispatch=video.dispatchEvent.bind(video);
 video.dispatchEvent=(e)=>{events.push([e.type,e.detail]);return dispatch(e)};
 video.currentTime=0;
 video.currentSrc="";
 video.paused=true;
 video.playbackRate=1;
 video.duration=NaN;
 video.readyState=0;
 video.seekable=ranges();
 video.buffered=ranges();
 video.textTracks=[];
 video.addTextTrack=(kind,label,language)=>{
  const track={kind,label,language,mode:"hidden",cues:[],addCue(c){this.cues.push(c)},removeCue(c){this.cues=this.cues.filter((x)=>x!==c)}};
  video.textTracks.push(track);
  return track;
 };
 video.canPlayType=(type)=>(type==="application/vnd.apple.mpegurl"?"maybe":"");
 video.querySelectorAll=()=>[];
 video.play=()=>{video.paused=false;return Promise.resolve()};
 video.pause=()=>{video.paused=true};
 // Loading a source resets the speed to the default, as browsers do.
 video.load=()=>{video.playbackRate=1};
 video.removeAttribute=()=>{video.currentSrc=""};
 Object.defineProperty(video,"src",{set(value){video.currentSrc=value;video.currentTime=0;video.playbackRate=1},get(){return video.currentSrc}});
 globalThis.document={getElementById:()=>video,documentElement:{lang:"en"}};
 globalThis.localStorage={getItem:()=>stored,setItem:(_,v)=>{stored=v}};
 globalThis.VTTCue=class{constructor(startTime,endTime,text){Object.assign(this,{startTime,endTime,text})}};
});
afterEach(()=>{
 playerWindow.stopHlsVideo();
 globalThis.window=savedWindow;
 globalThis.document=savedDocument;
 globalThis.localStorage=savedStorage;
 globalThis.fetch=savedFetch;
 globalThis.VTTCue=savedVTTCue;
});

// fakeSeedpipe answers like seedpipe's HLS control routes: each start makes
// a session that is ready at once from the requested keyframe.
const fakeSeedpipe=(overrides={})=>{
 const api={starts:[],closed:[],rates:[],polls:[],next:1,
  start(ms){api.starts.push(ms);return Promise.resolve({id:`s${api.next++}`})},
  status(id){api.polls.push(id);const n=api.starts[Number(id.slice(1))-1];return Promise.resolve({state:"ready",stream:`https://sp.example/hls/${id}/index.m3u8`,subtitles:`https://sp.example/hls/${id}/subs/`,start_ms:n,duration_ms:7200000,audio:"2"})},
  close(id){api.closed.push(id);return Promise.resolve()},
  rate(id,percent){api.rates.push([id,percent]);return Promise.resolve()},
  ...overrides};
 return api;
};

// becomePlayable is the browser reaching a playable state on the session's
// stream, whose media timeline begins at origin.
const becomePlayable=(origin=0,end=origin+30)=>{
 video.seekable=ranges([origin,end]);
 video.readyState=4;
 video.currentTime=origin;
 video.dispatchEvent(new Event("canplay"));
};

test("switching a file starts at its beginning while changing its stream preserves position",()=>{
 playerWindow.playHlsVideo("https://nas.example/stream?link=one&index=1&play");
 video.currentTime=47;
 playerWindow.playHlsVideo("https://nas.example/gst/one/master.m3u8?index=1&audio=1");
 video.dispatchEvent(new Event("loadedmetadata"));
 expect(video.currentTime).toBe(47);
 playerWindow.playHlsVideo("https://nas.example/stream?link=one&index=2&play",false);
 video.dispatchEvent(new Event("loadedmetadata"));
 expect(video.currentTime).toBe(0);
});

test("retrying the same stream reloads playback and preserves its position",()=>{
 let plays=0;video.play=()=>{plays++;return Promise.resolve()};
 const url="https://nas.example/stream?link=one&index=1&play";
 playerWindow.playHlsVideo(url);
 video.currentTime=47;
 playerWindow.playHlsVideo(url,true,true);
 video.dispatchEvent(new Event("loadedmetadata"));
 expect(plays).toBe(2);
 expect(video.currentTime).toBe(47);
});

test("a converted stream opens where the viewer left off and reports movie time",async()=>{
 const api=fakeSeedpipe();
 await playerWindow.playHlsSession("ih/0/a2",api,600);
 expect(api.starts).toEqual([600000]);
 expect(video.src).toBe("https://sp.example/hls/s1/index.m3u8#t=0");
 expect(playerWindow.playerTime(video)).toBe(600);
 becomePlayable(10);
 video.currentTime=25;
 expect(playerWindow.playerTime(video)).toBe(615);
 expect(playerWindow.playerDuration(video)).toBe(7200);
 expect(events).toContainEqual(["durationchange",undefined]);
 expect(events).toContainEqual(["timeupdate",undefined]);
 expect(events).toContainEqual(["torr-hls-problem",""]);
});

test("hls.js plays a converted stream from its first segment as a growing playlist",async()=>{
 FakeHls.supported=true;
 await playerWindow.playHlsSession("ih/0/a2",fakeSeedpipe(),0);
 expect(hlsInstances).toHaveLength(1);
 expect(hlsInstances[0].config).toEqual({startPosition:0,enableWorker:false});
 expect(hlsInstances[0].source).toBe("https://sp.example/hls/s1/index.m3u8");
 expect(hlsInstances[0].media).toBe(video);
 becomePlayable(0);
 video.currentTime=12;
 expect(playerWindow.playerTime(video)).toBe(12);
});

test("seeking within the converted part of the stream does not start a new session",async()=>{
 const api=fakeSeedpipe();
 await playerWindow.playHlsSession("ih/0/a2",api,600);
 becomePlayable(0,120);
 await playerWindow.playerSeek(video,650);
 expect(video.currentTime).toBe(50);
 expect(api.starts).toEqual([600000]);
 expect(api.closed).toEqual([]);
});

test("seeking past the converted part opens a session at the target and closes the old one",async()=>{
 const api=fakeSeedpipe();
 await playerWindow.playHlsSession("ih/0/a2",api,600);
 becomePlayable(0,120);
 await playerWindow.playerSeek(video,2000);
 expect(api.starts).toEqual([600000,2000000]);
 expect(api.closed).toEqual(["s1"]);
 expect(video.src).toBe("https://sp.example/hls/s2/index.m3u8#t=0");
 becomePlayable(0);
 expect(playerWindow.playerTime(video)).toBe(2000);
});

test("the player reports the seek target while the new session is being prepared",async()=>{
 let release;
 const api=fakeSeedpipe();
 await playerWindow.playHlsSession("ih/0/a2",api,600);
 becomePlayable(0,120);
 api.status=(id)=>new Promise((resolve)=>{release=()=>resolve({state:"ready",stream:`https://sp.example/hls/${id}/index.m3u8`,subtitles:"",start_ms:2990000,duration_ms:7200000})});
 const seeking=playerWindow.playerSeek(video,3000);
 await settle();
 expect(playerWindow.playerTime(video)).toBe(3000);
 release();
 await seeking;
 becomePlayable(5);
 expect(video.currentTime).toBe(15);
 expect(playerWindow.playerTime(video)).toBe(3000);
});

test("seeking beyond the end stops at the movie's length",async()=>{
 const api=fakeSeedpipe();
 await playerWindow.playHlsSession("ih/0/a2",api,0);
 becomePlayable(0,30);
 await playerWindow.playerSeek(video,99999);
 expect(api.starts).toEqual([0,7200000]);
});

test("switching the audio track reopens the stream at the current movie position",async()=>{
 const api=fakeSeedpipe();
 await playerWindow.playHlsSession("ih/0/a2",api,600);
 becomePlayable(0,120);
 video.currentTime=42;
 await playerWindow.playHlsSession("ih/0/a3",api,true);
 expect(api.starts).toEqual([600000,642000]);
 expect(api.closed).toEqual(["s1"]);
});

test("playing the same stream again is ignored unless forced",async()=>{
 const api=fakeSeedpipe();
 await playerWindow.playHlsSession("ih/0/a2",api,0);
 await playerWindow.playHlsSession("ih/0/a2",api,0);
 expect(api.starts).toEqual([0]);
 await playerWindow.playHlsSession("ih/0/a2",api,0,true);
 expect(api.starts).toEqual([0,0]);
});

test("another file starts at its beginning",async()=>{
 const api=fakeSeedpipe();
 await playerWindow.playHlsSession("ih/0/a2",api,600);
 becomePlayable(0,120);
 video.currentTime=42;
 await playerWindow.playHlsSession("ih/1/a2",api,false);
 expect(api.starts).toEqual([600000,0]);
});

test("a stream the browser cannot decode is reported as unplayable",async()=>{
 const api=fakeSeedpipe({status:()=>Promise.resolve({state:"failed",error:"unsupported"})});
 await playerWindow.playHlsSession("ih/0/a2",api,0);
 expect(events).toContainEqual(["torr-unplayable","the video or audio format"]);
 expect(api.closed).toEqual(["s1"]);
});

test("a busy torrent server is reported as a conversion problem",async()=>{
 const api=fakeSeedpipe({start:()=>Promise.reject(Object.assign(new Error("busy"),{problem:"busy"}))});
 await playerWindow.playHlsSession("ih/0/a2",api,0);
 expect(events.filter(([type])=>type==="torr-hls-problem").map(([,d])=>d)).toEqual(["","busy"]);
});

test("a conversion that stops or an unknown problem is reported by its code",async()=>{
 await playerWindow.playHlsSession("ih/0/a2",fakeSeedpipe({status:()=>Promise.resolve({state:"failed",error:"seek"})}),0);
 await playerWindow.playHlsSession("ih/1/a2",fakeSeedpipe({start:()=>Promise.reject(new Error("boom"))}),0);
 expect(events.filter(([type])=>type==="torr-hls-problem").map(([,d])=>d)).toEqual(["","seek","","failed"]);
});

test("the session is polled until its stream is ready",async()=>{
 const api=fakeSeedpipe();
 const ready=api.status;
 let polls=0;
 api.status=(id)=>++polls<3?Promise.resolve({state:"starting"}):ready(id);
 await playerWindow.playHlsSession("ih/0/a2",api,0);
 expect(polls).toBe(3);
 expect(video.src).toBe("https://sp.example/hls/s1/index.m3u8#t=0");
});

test("a superseded session is closed as soon as it starts",async()=>{
 let release;
 const api=fakeSeedpipe();
 const start=api.start;
 api.start=(ms)=>ms===0?new Promise((r)=>{release=()=>r(start(ms))}):start(ms);
 const first=playerWindow.playHlsSession("ih/0/a2",api,0);
 await settle();
 await playerWindow.playHlsSession("ih/1/a2",api,30);
 release();
 await first;
 expect(api.closed).toContain("s2");
 expect(video.src).toBe("https://sp.example/hls/s1/index.m3u8#t=0");
});

test("changing the playback speed tells the torrent server the clamped rate",async()=>{
 const api=fakeSeedpipe();
 video.playbackRate=1.5;
 await playerWindow.playHlsSession("ih/0/a2",api,0);
 expect(api.rates).toEqual([["s1",150]]);
 video.playbackRate=4;
 video.dispatchEvent(new Event("ratechange"));
 video.playbackRate=0.25;
 video.dispatchEvent(new Event("ratechange"));
 expect(api.rates).toEqual([["s1",150],["s1",200],["s1",50]]);
});

test("stopping playback closes the session and leaves session mode",async()=>{
 const api=fakeSeedpipe();
 await playerWindow.playHlsSession("ih/0/a2",api,600);
 playerWindow.stopHlsVideo();
 expect(api.closed).toEqual(["s1"]);
 video.currentTime=3;
 expect(playerWindow.playerTime(video)).toBe(3);
 expect(playerWindow.playerDuration(video)).toBe(0);
 video.dispatchEvent(new Event("ratechange"));
 expect(api.rates).toEqual([]);
});

test("leaving the page closes the session and playing again reopens it where it was",async()=>{
 const api=fakeSeedpipe();
 await playerWindow.playHlsSession("ih/0/a2",api,600);
 becomePlayable(0,120);
 video.currentTime=10;
 playerWindow.dispatchEvent(new Event("pagehide"));
 expect(api.closed).toEqual(["s1"]);
 video.dispatchEvent(new Event("play"));
 await settle();
 expect(api.starts).toEqual([600000,610000]);
});

test("a paused session is kept alive and reopened on play once it has expired",async()=>{
 const api=fakeSeedpipe();
 await playerWindow.playHlsSession("ih/0/a2",api,600);
 becomePlayable(0,120);
 video.pause();
 video.currentTime=20;
 const polls=api.polls.length;
 await wait(20);
 expect(api.polls.length).toBeGreaterThan(polls);
 api.status=()=>Promise.reject(Object.assign(new Error("gone"),{problem:"expired"}));
 await wait(20);
 expect(api.closed).toEqual(["s1"]);
 expect(api.starts).toEqual([600000]);
 api.status=fakeSeedpipe().status;
 video.dispatchEvent(new Event("play"));
 await settle();
 expect(api.starts).toEqual([600000,620000]);
});

test("outside session mode the player uses the video's own clock",()=>{
 video.currentTime=12;
 video.readyState=1;
 video.duration=100;
 expect(playerWindow.playerTime(video)).toBe(12);
 expect(playerWindow.playerDuration(video)).toBe(100);
 playerWindow.playerSeek(video,150);
 expect(video.currentTime).toBe(100);
 video.duration=Infinity;
 expect(playerWindow.playerDuration(video)).toBe(0);
});

const vtt="WEBVTT\n\n00:09:58.000 --> 00:10:01.000\nBefore\n\n00:10:04.500 --> 00:10:06.000 align:start\nHello\nthere\n\n01:00.000 --> 01:00.000\nEmpty\n";

test("WebVTT cues are read in movie time",()=>{
 expect(player.parseVtt(vtt)).toEqual([
  {start:598,end:601,text:"Before"},
  {start:604.5,end:606,text:"Hello\nthere"},
 ]);
});

test("subtitle cues are moved onto the session's media timeline",()=>{
 expect(player.retimeCues([{start:590,end:599,text:"gone"},{start:598,end:601,text:"a"},{start:604.5,end:606,text:"b"}],600,10)).toEqual([
  {start:10,end:11,text:"a"},
  {start:14.5,end:16,text:"b"},
 ]);
});

test("a seek is a plain seek only within what is already converted",()=>{
 expect(player.seekDecision(50,0,120)).toBe("inside");
 expect(player.seekDecision(119.5,0,120)).toBe("reopen");
 expect(player.seekDecision(-1,0,120)).toBe("reopen");
 expect(player.toMediaTime(650,600,10)).toBe(60);
 expect(player.toMovieTime(60,600,10)).toBe(650);
});

const subtitleTracks=[{id:"3",lang:"en",name:"English"},{id:"4",lang:"ru",name:"Russian"}];

const serveSubtitles=()=>{
 const urls=[];
 globalThis.fetch=(url)=>{urls.push(url);return Promise.resolve({status:200,text:()=>Promise.resolve(vtt)})};
 return urls;
};

test("choosing a subtitle track shows its cues on the session's timeline and remembers it",async()=>{
 const urls=serveSubtitles();
 await playerWindow.playHlsSession("ih/0/a2",fakeSeedpipe(),600,false,subtitleTracks);
 becomePlayable(10);
 playerWindow.setSubtitleTrack("3");
 await settle();
 expect(urls[0]).toBe("https://sp.example/hls/s1/subs/3.vtt");
 const track=video.textTracks[0];
 expect([track.kind,track.label,track.language,track.mode]).toEqual(["subtitles","English","en","showing"]);
 expect(track.cues.map((c)=>[c.startTime,c.endTime,c.text])).toEqual([[10,11,"Before"],[14.5,16,"Hello\nthere"]]);
 expect(JSON.parse(stored)).toEqual({lang:"en",name:"English"});
 expect(events).toContainEqual(["torr-subtitle","3"]);
 playerWindow.setSubtitleTrack(-1);
 expect(track.mode).toBe("disabled");
 expect(track.cues).toEqual([]);
 expect(stored).toBe("null");
 expect(events).toContainEqual(["torr-subtitle",-1]);
});

test("subtitles that are not converted yet are fetched again until they arrive",async()=>{
 let answers=0;
 globalThis.fetch=()=>Promise.resolve(++answers<3?{status:204,text:()=>Promise.resolve("")}:{status:200,text:()=>Promise.resolve(vtt)});
 await playerWindow.playHlsSession("ih/0/a2",fakeSeedpipe(),600,false,subtitleTracks);
 becomePlayable(10);
 playerWindow.setSubtitleTrack("3");
 await wait(30);
 expect(answers).toBeGreaterThanOrEqual(3);
 expect(video.textTracks[0].cues).toHaveLength(2);
});

test("the remembered subtitle language is chosen when a session is ready and rebuilt after a seek",async()=>{
 stored=JSON.stringify({lang:"ru",name:"Russian"});
 const urls=serveSubtitles();
 const api=fakeSeedpipe();
 await playerWindow.playHlsSession("ih/0/a2",api,600,false,subtitleTracks);
 becomePlayable(0,2);
 await settle();
 expect(urls[0]).toBe("https://sp.example/hls/s1/subs/4.vtt");
 expect(events).toContainEqual(["torr-subtitle","4"]);
 await playerWindow.playerSeek(video,604);
 expect(api.starts).toEqual([600000,604000]);
 becomePlayable(0);
 await settle();
 expect(urls).toContain("https://sp.example/hls/s2/subs/4.vtt");
 expect(video.textTracks[0].cues.map((c)=>[c.startTime,c.endTime])).toEqual([[0.5,2]]);
});

test("a new session keeps the viewer's playback speed",async()=>{
 const api=fakeSeedpipe();
 await playerWindow.playHlsSession("ih/0/a2",api,0);
 becomePlayable(0,30);
 video.playbackRate=1.5;
 video.dispatchEvent(new Event("ratechange"));
 await playerWindow.playerSeek(video,2000);
 expect(video.playbackRate).toBe(1.5);
 expect(api.rates).toContainEqual(["s2",150]);
});

test("a keepalive that fails to reach the torrent server keeps the session",async()=>{
 const api=fakeSeedpipe();
 await playerWindow.playHlsSession("ih/0/a2",api,0);
 becomePlayable(0,30);
 video.pause();
 const status=api.status;
 api.status=()=>Promise.reject(new Error("network"));
 await wait(20);
 api.status=status;
 const polls=api.polls.length;
 await wait(20);
 expect(api.closed).toEqual([]);
 expect(api.starts).toEqual([0]);
 expect(api.polls.length).toBeGreaterThan(polls);
});

test("the app's player drives a conversion through the app's own routes",async()=>{
 const calls=[];
 const answers={
  "POST /api/torrents/hls?hash=AB&index=2":[202,{id:"s1"}],
  "GET /api/torrents/hls/s1":[200,{state:"ready",stream:"/api/torrents/stream/hls/s1/1/x/index.m3u8"}],
  "POST /api/torrents/hls/s1/rate":[204,null],
  "DELETE /api/torrents/hls/s1":[204,null],
 };
 globalThis.fetch=async(url,init={})=>{
  const key=`${init.method||"GET"} ${url}`;
  calls.push([key,init.body??null,!!init.keepalive]);
  const [status,body]=answers[key]??[404,{problem:"expired"}];
  return {ok:status<300,status,json:async()=>body};
 };
 const api=playerWindow.appHlsApi("AB",2,5);
 expect(await api.start(90500.7)).toEqual({id:"s1"});
 expect((await api.status("s1")).state).toBe("ready");
 await api.rate("s1",150);
 await api.close("s1");
 expect(calls).toEqual([
  ["POST /api/torrents/hls?hash=AB&index=2",JSON.stringify({start_ms:90500,audio:5}),false],
  ["GET /api/torrents/hls/s1",null,false],
  ["POST /api/torrents/hls/s1/rate",JSON.stringify({percent:150}),false],
  ["DELETE /api/torrents/hls/s1",null,true],
 ]);
 const gone=await api.status("s2").catch((e)=>e);
 expect(gone.problem).toBe("expired");
 answers["POST /api/torrents/hls?hash=AB&index=2"]=[429,{problem:"busy"}];
 expect((await api.start(0).catch((e)=>e)).problem).toBe("busy");
 globalThis.fetch=async()=>{throw new TypeError("offline")};
 expect((await api.start(0).catch((e)=>e)).problem).toBe("failed");
 expect(await api.close("s1")).toBeUndefined();
});

test("retrying a conversion that could not start opens it again",async()=>{
 let busy=true;
 const api=fakeSeedpipe();
 const start=api.start;
 api.start=(ms)=>busy?Promise.reject(Object.assign(new Error("busy"),{problem:"busy"})):start(ms);
 await playerWindow.playHlsSession("ih/0/a2",api,0);
 busy=false;
 await playerWindow.playHlsSession("ih/0/a2",api,0);
 expect(api.starts).toEqual([0]);
 expect(video.src).toBe("https://sp.example/hls/s1/index.m3u8#t=0");
});

test("switching a converted stream to Direct keeps the movie position",async()=>{
 const api=fakeSeedpipe();
 await playerWindow.playHlsSession("ih/0/a2",api,3600);
 becomePlayable(0,600);
 video.currentTime=300;
 playerWindow.playHlsVideo("https://ts.example/stream/a.mkv",true);
 expect(api.closed).toEqual(["s1"]);
 expect(video.src).toBe("https://ts.example/stream/a.mkv");
 video.readyState=1;
 video.dispatchEvent(new Event("loadedmetadata"));
 expect(video.currentTime).toBe(3900);
});

test("another file does not take the previous file's length",async()=>{
 const api=fakeSeedpipe();
 await playerWindow.playHlsSession("ih/0/a2",api,0);
 expect(playerWindow.playerDuration(video)).toBe(7200);
 let ready;
 api.status=()=>new Promise((resolve)=>{ready=resolve});
 playerWindow.playHlsSession("ih/1/a2",api,false);
 await settle();
 expect(playerWindow.playerDuration(video)).toBe(0);
 playerWindow.playerSeek(video,9000);
 await settle();
 expect(api.starts.at(-1)).toBe(9000000);
 ready({state:"ready",stream:"https://sp.example/hls/s3/index.m3u8",start_ms:9000000,duration_ms:10800000});
 await settle();
 expect(playerWindow.playerDuration(video)).toBe(10800);
});

test("a late keepalive answer about a replaced session keeps the new session's subtitles",async()=>{
 const urls=serveSubtitles();
 const api=fakeSeedpipe();
 const status=api.status;
 let late;
 await playerWindow.playHlsSession("ih/0/a2",api,0,false,subtitleTracks);
 becomePlayable(0,30);
 api.status=(id)=>id==="s1"?new Promise((resolve)=>{late=resolve}):status(id);
 await wait(20);
 expect(late).toBeDefined();
 playerWindow.playerSeek(video,3000);
 await settle();
 becomePlayable(0,30);
 // Keepalive answers about the new session say nothing of its subtitles.
 api.status=(id)=>id==="s1"?new Promise((resolve)=>{late=resolve}):Promise.resolve({state:"ready"});
 late({state:"ready",subtitles:"https://sp.example/hls/s1/subs/"});
 await settle();
 playerWindow.setSubtitleTrack("3");
 await settle();
 expect(urls.at(-1)).toBe("https://sp.example/hls/s2/subs/3.vtt");
});

test("retrying after the browser's player gave up on a conversion opens it again",async()=>{
 FakeHls.supported=true;
 const api=fakeSeedpipe();
 await playerWindow.playHlsSession("ih/0/a2",api,0);
 hlsInstances[0].handlers.error("error",{fatal:true,type:"otherError",details:"internalException"});
 expect(events).toContainEqual(["torr-hls-problem","failed"]);
 expect(api.closed).toEqual(["s1"]);
 await playerWindow.playHlsSession("ih/0/a2",api,0);
 expect(api.starts).toEqual([0,0]);
 expect(hlsInstances.at(-1).source).toBe("https://sp.example/hls/s2/index.m3u8");
});

// seedpipe converts at the pace of the clock, whatever the viewer does, and
// lists only the last half minute of it. windowed is hls.js after a while of
// that: buffered is what the browser holds, listed where the playlist begins.
const windowed=(at,buffered,listed,end)=>{
 hlsInstances.at(-1).latestLevelDetails={fragmentStart:listed};
 video.seekable=ranges([0,end]);
 video.buffered=ranges(...buffered);
 video.currentTime=at;
};

test("rewinding to a part the torrent server no longer lists converts it again",async()=>{
 FakeHls.supported=true;
 const api=fakeSeedpipe();
 await playerWindow.playHlsSession("ih/0/a2",api,600);
 becomePlayable(0);
 windowed(300,[[250,336]],312,342);
 await playerWindow.playerSeek(video,860); // still in the browser
 expect(video.currentTime).toBe(260);
 await playerWindow.playerSeek(video,939); // listed, not loaded yet
 expect(video.currentTime).toBe(339);
 expect(api.starts).toEqual([600000]);
 await playerWindow.playerSeek(video,700);
 expect(api.starts).toEqual([600000,700000]);
});

test("a long pause skips nothing: playing on converts what is no longer listed",async()=>{
 FakeHls.supported=true;
 const api=fakeSeedpipe();
 await playerWindow.playHlsSession("ih/0/a2",api,600);
 becomePlayable(0);
 video.pause();
 windowed(8,[[0,38]],20,50);
 video.play();
 video.dispatchEvent(new Event("play"));
 await settle();
 expect(api.starts).toEqual([600000]); // what follows is still there
 video.pause();
 windowed(8,[[0,38]],80,110);
 video.dispatchEvent(new Event("timeupdate"));
 await settle();
 expect(api.starts).toEqual([600000]); // nothing is converted for a paused viewer
 video.play();
 video.dispatchEvent(new Event("play"));
 await settle();
 expect(api.starts).toEqual([600000,608000]);
 expect(video.paused).toBe(false);
});

test("short pauses that add up skip nothing either",async()=>{
 FakeHls.supported=true;
 const api=fakeSeedpipe();
 await playerWindow.playHlsSession("ih/0/a2",api,600);
 becomePlayable(0);
 windowed(30,[[0,38],[42,60]],40,70);
 video.dispatchEvent(new Event("timeupdate"));
 await settle();
 expect(api.starts).toEqual([600000,630000]);
});

// twoSlots is a torrent server that runs two conversions at most, one of them
// another viewer's, and frees a place only once a closed one has stopped.
const twoSlots=()=>{
 const api=fakeSeedpipe();
 const start=api.start;
 let taken=1;
 api.start=(ms)=>{
  if(taken>=2){api.refused=(api.refused??0)+1;return Promise.reject(Object.assign(new Error("busy"),{problem:"busy"}));}
  taken++;
  return wait(3).then(()=>start(ms));
 };
 api.close=(id)=>{api.closed.push(id);return wait(10).then(()=>{taken--;});};
 return api;
};

test("beside another viewer, a skip and an audio change wait for the old conversion to stop",async()=>{
 const api=twoSlots();
 await playerWindow.playHlsSession("ih/0/a2",api,600);
 becomePlayable(0);
 await playerWindow.playerSeek(video,2000);
 becomePlayable(0);
 await playerWindow.playHlsSession("ih/0/a3",api,true);
 expect(api.starts).toEqual([600000,2000000,2000000]);
 expect(api.refused).toBeUndefined();
 expect(events.filter(([type,d])=>type==="torr-hls-problem"&&d)).toEqual([]);
});

test("holding the skip key starts one conversion where it ends",async()=>{
 const api=twoSlots();
 await playerWindow.playHlsSession("ih/0/a2",api,600);
 becomePlayable(0);
 const skips=[];
 for(let i=1;i<=8;i++){skips.push(playerWindow.playerSeek(video,600+100*i));await wait(1);}
 await Promise.all(skips);
 expect(api.starts.at(-1)).toBe(1400000);
 expect(api.starts.length).toBeLessThan(5);
 expect(api.refused).toBeUndefined();
});

test("a torrent server that never confirms a close does not hold up the next conversion",async()=>{
 const api=fakeSeedpipe({close:()=>new Promise(()=>{})});
 await playerWindow.playHlsSession("ih/0/a2",api,600);
 becomePlayable(0);
 await playerWindow.playerSeek(video,2000);
 expect(api.starts).toEqual([600000,2000000]);
});

test("Resume pressed before the conversion starts is where it starts",async()=>{
 const api=fakeSeedpipe();
 playerWindow.playerSeek(video,600);
 await playerWindow.playHlsSession("ih/0/a2",api,false);
 expect(api.starts).toEqual([600000]);
 playerWindow.stopHlsVideo();
 await playerWindow.playHlsSession("ih/1/a2",api,false);
 expect(api.starts).toEqual([600000,0]);
});

test("HLS after a try of Direct the browser refused goes on where the viewer was",async()=>{
 const api=fakeSeedpipe();
 await playerWindow.playHlsSession("ih/0/a2",api,3600);
 becomePlayable(0);
 video.readyState=0;
 playerWindow.playHlsVideo("https://nas.example/stream/a.mkv",true);
 await playerWindow.playHlsSession("ih/0/a2",api,true);
 expect(api.starts).toEqual([3600000,3600000]);
 video.currentTime=0;
 video.dispatchEvent(new Event("loadedmetadata"));
 expect(video.currentTime).toBe(0); // Direct's place is not set on the conversion
});

test("the player tells while a conversion is being prepared",async()=>{
 const api=fakeSeedpipe();
 const opening=()=>events.filter(([type])=>type==="torr-hls-opening").map(([,d])=>d);
 await playerWindow.playHlsSession("ih/0/a2",api,600);
 expect(opening().at(-1)).toBe(true);
 becomePlayable(0);
 expect(opening().at(-1)).toBe(false);
 playerWindow.playerSeek(video,2000);
 expect(opening().at(-1)).toBe(true);
 playerWindow.stopHlsVideo();
 expect(opening().at(-1)).toBe(false);
});

test("picking the file that is playing plays on",async()=>{
 const api=fakeSeedpipe();
 await playerWindow.playHlsSession("ih/0/a2",api,600);
 becomePlayable(0);
 video.pause(); // while its tracks are read again
 await playerWindow.playHlsSession("ih/0/a2",api,true);
 expect(video.paused).toBe(false);
 expect(api.starts).toEqual([600000]);
 playerWindow.playHlsVideo("https://nas.example/stream/a.mp4",false);
 video.pause();
 playerWindow.playHlsVideo("https://nas.example/stream/a.mp4",true);
 expect(video.paused).toBe(false);
});

// A browser keeps a place set on an empty video for whatever loads next, the
// next episode too: the player must hold it itself.
test("Resume pressed before anything has loaded is for that file alone",async()=>{
 const api=fakeSeedpipe();
 video.currentTime=0;
 video.readyState=0;
 playerWindow.playerSeek(video,600);
 expect(video.currentTime).toBe(0);
 expect(playerWindow.playerTime(video)).toBe(600);
 // The tracks answer turned the file to Direct.
 playerWindow.playHlsVideo("https://nas.example/stream/a.mp4",false);
 video.readyState=1;
 video.dispatchEvent(new Event("loadedmetadata"));
 expect(video.currentTime).toBe(600);
 // Resume while one episode loads, then Next.
 video.currentTime=0;
 video.readyState=0;
 playerWindow.playHlsVideo("https://nas.example/stream/b.mp4",false);
 playerWindow.playerSeek(video,900);
 playerWindow.playHlsVideo("https://nas.example/stream/c.mp4",false);
 video.readyState=1;
 video.dispatchEvent(new Event("loadedmetadata"));
 expect(video.currentTime).toBe(0);
 video.readyState=0;
 playerWindow.playHlsVideo("https://nas.example/stream/d.mp4",false);
 playerWindow.playerSeek(video,900);
 await playerWindow.playHlsSession("ih/4/a2",api,false);
 expect(api.starts).toEqual([0]);
});

test("a skip to the very end of what a long pause left converts from there",async()=>{
 FakeHls.supported=true;
 const api=fakeSeedpipe();
 await playerWindow.playHlsSession("ih/0/a2",api,600);
 becomePlayable(0);
 video.pause();
 windowed(8,[[0,36],[52,82]],52,82);
 await playerWindow.playerSeek(video,635.8);
 expect(api.starts).toEqual([600000,635800]);
});
