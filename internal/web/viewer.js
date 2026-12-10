"use strict";

// The viewer, the progress strip and the scopes. The playhead on the timeline (a base frame) is the page's only
// position: the viewer follows it while paused, and while the viewer's video plays, the video time sets it. The viewer
// shows a clicked clip's source file, a dalcy draft of the program around the playhead, or a dalcy still when the
// browser cannot play. Drafts, stills and dalcy's scopes are server jobs, asked for with numbered requests (T.sender)
// and shown from the server's job list, so the viewer always shows the job of its latest request. The functions on V
// have no DOM, so the tests run them in node.

const V = {};

V.draftSpan = { before: 1, after: 4 }; // seconds of program around the playhead in a draft, as the server renders it

// draftTime is the time in a draft's file of program frame f; draftFrame is the program frame at time t.
V.draftTime = (job, f, fps) => (f - job.from + 0.5) / fps;
V.draftFrame = (job, t, fps) => Math.min(Math.max(job.from + Math.floor(t * fps + 1e-6), job.from), job.to - 1);

// sourceBase is the base frame where clip c shows source frame s, or null for a speed ramp or a frame outside it.
V.sourceBase = (c, s) => {
  const r = T.speed(c);
  if (r === null || s < c.in_frame || s >= c.out_frame) return null;
  return Math.min(c.start_frame + Math.floor((s - c.in_frame) / r + 1e-9), c.end_frame - 1);
};

// kind is which viewer a job's requests come from: "viewer" for drafts and stills, "scope" for dalcy's scopes, "final"
// for Render video, and "" for sheets, which no request makes.
V.kind = (k) => (k === "scope" || k === "final" ? k : k === "draft" || k === "still" ? "viewer" : "");

// jobName says what a job makes, in program time.
V.jobName = (j, fps) => {
  const tc = (f) => T.timecode(f, fps);
  if (j.kind === "sheet") return "Sheet " + j.name;
  if (j.kind === "final") return "Video " + tc(j.to);
  if (j.kind === "draft") return "Draft " + tc(j.from) + "–" + tc(j.to) + " · " + (j.to - j.from) + " frames";
  return (j.kind === "still" ? "Still " : "dalcy scope ") + tc(j.from);
};

// finalState is Render video's state from the session's newest render r and newest done render f: busy while r
// waits or runs, the failure of an r that did not finish, and whether f is of another revision than rev.
V.finalState = (r, f, rev) => {
  const busy = !!r && (r.state === "waiting" || r.state === "running");
  return { busy, failed: r && !busy && r.state !== "done" ? V.jobState(r, 0) : "", older: !!f && f.revision !== rev };
};

// jobState is the strip's text for a job; elapsed is the job's running time in seconds.
V.jobState = (j, elapsed) => ({
  waiting: "waiting for the job before it", running: "running " + elapsed.toFixed(1) + " s",
  done: "done in " + j.elapsed_s.toFixed(1) + " s", failed: "failed: " + j.error,
  superseded: "superseded by a newer request", stopped: "stopped: " + j.error,
}[j.state] || j.state);

// scopes2D counts a frame's pixels (RGBA, w×h) for the canvas 2D scopes: a waveform of w columns by 256 luma rows, a
// 256×256 vectorscope (Cb across, Cr up) and a 256-bin luma histogram. It uses BT.709.
V.scopes2D = (px, w, h) => {
  const wave = new Uint32Array(w * 256), vec = new Uint32Array(256 * 256), hist = new Uint32Array(256);
  for (let i = 0, n = w * h; i < n; i++) {
    const r = px[4 * i], g = px[4 * i + 1], b = px[4 * i + 2];
    const y = 0.2126 * r + 0.7152 * g + 0.0722 * b;
    const l = Math.min(255, Math.round(y));
    wave[(255 - l) * w + (i % w)]++;
    hist[l]++;
    const cb = Math.round(128 + ((b - y) / 1.8556) * 0.9), cr = Math.round(128 - ((r - y) / 1.5748) * 0.9);
    vec[Math.min(255, Math.max(0, cr)) * 256 + Math.min(255, Math.max(0, cb))]++;
  }
  return { wave, vec, hist };
};

// quarter reports whether the WebGL2 scopes should draw every fourth pixel: the median of the timed frames is over
// 8 ms.
V.quarter = (times) => {
  const s = times.slice().sort((a, b) => a - b);
  return s.length > 0 && s[Math.floor(s.length / 2)] > 8;
};

const WAVE_VS = `#version 300 es
uniform sampler2D f; uniform ivec2 size; uniform int step; uniform int mode;
void main() {
  int cols = size.x / step;
  ivec2 p = ivec2(gl_VertexID % cols, gl_VertexID / cols) * step;
  vec3 c = texelFetch(f, p, 0).rgb;
  float y = dot(c, vec3(0.2126, 0.7152, 0.0722));
  gl_Position = mode == 0 ? vec4(float(p.x) / float(size.x) * 2.0 - 1.0, y * 2.0 - 1.0, 0, 1)
                          : vec4((c.b - y) / 1.8556 * 1.8, (c.r - y) / 1.5748 * 1.8, 0, 1);
  gl_PointSize = 1.0;
}`;
const WAVE_FS = `#version 300 es
precision mediump float; uniform float k; out vec4 o;
void main() { o = vec4(0.35 * k, k, 0.35 * k, 1.0); }`;

// Scopes draws the waveform, vectorscope and histogram of the frame in the viewer. It asks for WebGL2 the first time
// it opens; without it, or after a lost context, it draws with canvas 2D at 480×270. The histogram is always canvas 2D
// from that small frame.
class Scopes {
  constructor() {
    this.gl = null; this.mode = ""; this.times = []; this.step = 1; this.key = "";
    this.small = Object.assign(document.createElement("canvas"), { width: 480, height: 270 });
    this.sx = this.small.getContext("2d", { willReadFrequently: true });
  }

  open() {
    if (this.mode) return;
    const c = $("scope-gl");
    c.addEventListener("webglcontextlost", (e) => { e.preventDefault(); this.fallback("The WebGL2 context was lost"); });
    const gl = c.getContext("webgl2", { premultipliedAlpha: false });
    if (!gl) return this.fallback("WebGL2 is not available in this browser");
    const sh = (type, src) => {
      const s = gl.createShader(type);
      gl.shaderSource(s, src);
      gl.compileShader(s);
      return s;
    };
    const p = gl.createProgram();
    gl.attachShader(p, sh(gl.VERTEX_SHADER, WAVE_VS));
    gl.attachShader(p, sh(gl.FRAGMENT_SHADER, WAVE_FS));
    gl.linkProgram(p);
    if (!gl.getProgramParameter(p, gl.LINK_STATUS)) return this.fallback("The scope shader did not compile");
    gl.useProgram(p);
    gl.bindVertexArray(gl.createVertexArray());
    gl.bindTexture(gl.TEXTURE_2D, gl.createTexture());
    for (const k of [gl.TEXTURE_MIN_FILTER, gl.TEXTURE_MAG_FILTER]) gl.texParameteri(gl.TEXTURE_2D, k, gl.NEAREST);
    gl.enable(gl.BLEND);
    gl.blendFunc(gl.ONE, gl.ONE);
    this.u = Object.fromEntries(["size", "step", "mode", "k"].map((n) => [n, gl.getUniformLocation(p, n)]));
    this.gl = gl;
    this.setMode("webgl2", "");
  }

  // clear blanks the scopes while there is no picture to measure.
  clear() {
    if (this.key === "none") return;
    this.key = "none";
    for (const id of ["scope-wave", "scope-vec", "scope-hist"]) {
      const c = $(id);
      c.getContext("2d").clearRect(0, 0, c.width, c.height);
    }
    if (this.gl) this.gl.clear(this.gl.COLOR_BUFFER_BIT);
  }

  fallback(why) {
    this.gl = null;
    this.setMode("2d", why + ", so the waveform and vectorscope are drawn with canvas 2D at 480×270.");
  }

  setMode(mode, note) {
    this.mode = mode;
    $("scope-gl").hidden = mode !== "webgl2";
    $("scope-wave").hidden = $("scope-vec").hidden = mode === "webgl2";
    $("scope-note").textContent = note;
    this.key = "";
    this.label();
  }

  label() {
    $("scope-mode").textContent = this.mode === "2d" ? "canvas 2D, 480×270" :
      "WebGL2, " + (this.step > 1 ? "every fourth pixel (a frame took over 8 ms)" : "every pixel");
  }

  // draw redraws when the frame changed: src is the viewer's <video> or <img>.
  draw(src) {
    const w = src.videoWidth || src.naturalWidth, h = src.videoHeight || src.naturalHeight;
    const key = src.currentSrc + "@" + (src.currentTime ?? "") + "@" + w;
    if (!w || (key === this.key && (src.paused ?? true))) return;
    this.key = key;
    this.sx.drawImage(src, 0, 0, 480, 270);
    const s = V.scopes2D(this.sx.getImageData(0, 0, 480, 270).data, 480, 270);
    plot($("scope-hist"), s.hist, 256, 1, "bars");
    if (this.mode === "2d") {
      plot($("scope-wave"), s.wave, 480, 256);
      plot($("scope-vec"), s.vec, 256, 256);
      return;
    }
    const gl = this.gl, t0 = performance.now();
    gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA8, gl.RGBA, gl.UNSIGNED_BYTE, src);
    gl.clearColor(0, 0, 0, 1);
    gl.clear(gl.COLOR_BUFFER_BIT);
    gl.uniform2i(this.u.size, w, h);
    gl.uniform1i(this.u.step, this.step);
    const n = Math.floor(w / this.step) * Math.floor(h / this.step);
    for (const [mode, x, vw] of [[0, 0, 512], [1, 512, 256]]) {
      gl.viewport(x, 0, vw, 256);
      gl.uniform1i(this.u.mode, mode);
      gl.uniform1f(this.u.k, Math.min(1, (1.5 * vw * 256) / n));
      gl.drawArrays(gl.POINTS, 0, n);
    }
    if (this.times.length < 10) { // time the first frames, including the upload, and drop to quarter size if slow
      gl.finish();
      this.times.push(performance.now() - t0);
      if (this.times.length === 10 && V.quarter(this.times)) { this.step = 4; this.label(); }
    }
  }
}

// plot draws counts on a canvas of w×h cells, brighter for more, or as histogram bars.
function plot(canvas, counts, w, h, bars) {
  canvas.width = w;
  canvas.height = bars ? 128 : h;
  const g = canvas.getContext("2d");
  const max = counts.reduce((m, v) => Math.max(m, v), 1);
  if (bars) {
    g.fillStyle = "#111";
    g.fillRect(0, 0, w, 128);
    g.fillStyle = "#8c8";
    counts.forEach((v, i) => { const bh = Math.ceil((v / max) * 128); g.fillRect(i, 128 - bh, 1, bh); });
    return;
  }
  const img = g.createImageData(w, h);
  const scale = 255 / Math.log1p(max);
  counts.forEach((v, i) => {
    const a = Math.log1p(v) * scale;
    img.data.set([a * 0.35, a, a * 0.35, 255], 4 * i);
  });
  g.putImageData(img, 0, 0);
}

// vw.mode is what the user asked the viewer for; vw.shown is the picture on screen and what it is (its mode, clip or
// job), or null while the asked-for picture is not ready. jobsRev is the newest job list's number.
const vw = { mode: null, clip: null, jobs: [], jobsRev: 0, at: 0, send: null, scopeSend: null, scopes: null, err: "",
  shown: null, final: null, render: null, finalSend: null, finalErr: "" };

// program is the playhead's program frame, or null when a cut removed it.
function program() {
  const c = check();
  return c ? T.toProgram(c.steps, Math.round(tl.st.playhead)) : null;
}

// latestJob is the job of the newest request of a kind ("viewer" or "scope"), or undefined. A job is matched by its
// page token, number and kind, so a job of another page or kind never stands in for it.
function latestJob(kind) {
  const seq = (kind === "scope" ? vw.scopeSend : vw.send).latest();
  return vw.jobs.find((j) => seq > 0 && j.token === tl.token && j.id === seq && V.kind(j.kind) === kind);
}

// drawable is the one check for every path that draws from the viewer's picture: it returns the element showing the
// picture of the newest viewer request (or the clicked clip's source), or null while that picture is not on screen or
// the tab is hidden.
function drawable() {
  const sh = vw.shown;
  if (!sh || document.hidden) return null;
  const el = sh.mode === "still" ? $("viewer-still") : $("viewer-video");
  if (el.hidden) return null;
  if (sh.mode === "source") return vw.mode === "source" && T.sameClip(sh.clip, vw.clip) ? el : null;
  return sh.job === latestJob("viewer") ? el : null;
}

function request(send, kind) {
  const c = check(), f = program();
  if (!c || f === null) return;
  send(JSON.stringify({ kind, revision: c.revision, frame: f }));
}

// show sets the viewer from the current state: the mode, the clip, the playhead and the job of the latest viewer
// request. A picture shows only when it is the one asked for: a draft or still that is not ready yet shows its state
// with no picture, never an older picture under its label.
function show() {
  const c = check(), video = $("viewer-video"), img = $("viewer-still");
  if (!c || !vw.mode) return;
  const f = program(), fps = c.fps, tc = (n) => T.timecode(n, fps);
  const at = f === null ? "this frame is cut from the program" : "program " + tc(f);
  const job = latestJob("viewer");
  const pending = (kind, j) => !j ? kind + " pending · asking dalcy-ui" : V.jobName(j, fps) + " · " +
    (j.state === "waiting" || j.state === "running" ? "pending, " : "") + V.jobState(j, elapsed(j, performance.now()));
  let pic = null, label = "";
  if (vw.mode === "source") {
    const m = tl.project.media[vw.clip.media] || {};
    const s = T.sourceFrame(vw.clip, Math.round(tl.st.playhead));
    const inside = s !== null && tl.st.playhead >= vw.clip.start_frame && tl.st.playhead < vw.clip.end_frame;
    if (!m.url) vw.mode = "still";
    else {
      label = "Source " + (m.file || vw.clip.media) + " · " + at + (inside ? "" : " · the playhead is outside this clip");
      pic = { url: m.url, seek: inside ? (s + 0.5) / fps : null, shown: { mode: "source", clip: vw.clip } };
    }
  }
  if (vw.mode === "draft") {
    if (job && job.kind === "draft" && job.state === "done") {
      const inside = f !== null && f >= job.from && f < job.to;
      label = "Draft " + tc(job.from) + "–" + tc(job.to) + " · " + at +
        (inside ? "" : " · outside this draft; press D for a new one");
      pic = { url: job.files.video, seek: inside ? V.draftTime(job, f, fps) : null, shown: { mode: "draft", job } };
    } else label = pending("Draft", job && job.kind === "draft" ? job : null);
  }
  if (vw.mode === "still") {
    const mine = job && job.kind === "still" && job.from === f ? job : null;
    if (f === null) label = "Still · " + at;
    else if (!mine) request(vw.send, "still");
    if (f !== null && mine && mine.state === "done") {
      label = "Still from dalcy · " + at;
      pic = { image: mine.files.image, shown: { mode: "still", job: mine } };
    } else if (f !== null) label = pending("Still", mine);
  }
  if (pic && pic.image && img.getAttribute("src") !== pic.image) img.src = pic.image;
  if (pic && pic.image && !(img.complete && img.naturalWidth)) [pic, label] = [null, label + " · loading"];
  if (pic && pic.url && video.getAttribute("src") !== pic.url) video.src = pic.url;
  if (pic && pic.url && video.paused && pic.seek !== null && Math.abs(video.currentTime - pic.seek) > 0.5 / fps) {
    video.currentTime = pic.seek;
  }
  img.hidden = !(pic && pic.image);
  video.hidden = !(pic && pic.url);
  if (video.hidden && !video.paused) video.pause();
  vw.shown = pic ? pic.shown : null;
  controls();
  $("viewer-label").textContent = label + (vw.err ? " · " + vw.err : "");
}

// follow sets the playhead from the viewer's playing video, through what the video shows.
function follow() {
  const c = check(), video = $("viewer-video"), sh = vw.shown;
  if (!c || !sh || video.paused || video.hidden) return;
  let base = null;
  if (sh.mode === "source") base = V.sourceBase(sh.clip, Math.floor(video.currentTime * c.fps + 1e-6));
  if (sh.mode === "draft") base = T.toBase(c.steps, c.steps.length, V.draftFrame(sh.job, video.currentTime, c.fps));
  if (base === null || base === Math.round(tl.st.playhead)) return;
  tl.st = { ...tl.st, playhead: base, speed: 0 };
  keepInView();
  update();
}

// showJobs fills the activity list, newest first; a running job has a moving bar, since dalcy reports no progress. times
// only updates the texts, so the bars keep moving.
function showJobs(times) {
  const c = check(), list = $("jobs");
  const fps = c ? c.fps : 24, now = performance.now();
  const jobs = vw.jobs.slice().reverse();
  if (!times) {
    $("activity").hidden = !jobs.length;
    $("job-status").textContent = ["waiting", "running", "failed"].flatMap((state) => {
      const count = jobs.filter((j) => j.state === state).length;
      return count ? [count + " " + state] : [];
    }).join(" · ");
    list.replaceChildren(...jobs.map((j) => {
      const li = document.createElement("li");
      li.className = "job " + j.state;
      li.append(document.createElement("span"));
      if (j.state === "running") li.append(Object.assign(document.createElement("span"), { className: "bar" }));
      return li;
    }));
  }
  jobs.forEach((j, i) => {
    list.children[i].firstChild.textContent = V.jobName(j, fps) + " · " + V.jobState(j, elapsed(j, now));
  });
  const sj = latestJob("scope");
  $("scope-dalcy").hidden = !sj;
  if (sj) {
    $("scope-dalcy-status").textContent = "dalcy scope at " + T.timecode(sj.from, fps) + " (FFmpeg) · " +
      V.jobState(sj, elapsed(sj, now));
    for (const k of ["waveform", "vectorscope"]) {
      const el = $("dalcy-" + k), done = sj.state === "done";
      if (done && el.getAttribute("src") !== sj.files[k]) el.src = sj.files[k];
      el.hidden = !(done && el.complete && el.naturalWidth); // an earlier check's image never shows under this one
    }
  }
}

function elapsed(j, now) { return j.elapsed_s + (j.state === "running" ? (now - vw.at) / 1000 : 0); }

// setJobs takes a job list from GET /api/jobs or a jobs event, unless the page already has a newer one.
function setJobs(list) {
  if (!list || list.rev <= vw.jobsRev) return;
  [vw.jobs, vw.jobsRev, vw.final, vw.render] = [list.jobs || [], list.rev, list.final || null, list.render || null];
  vw.at = performance.now();
  showJobs();
  show();
  showFinal();
}

// renderFinal asks dalcy-ui for a final render of the whole program (Render video).
function renderFinal() {
  const c = check();
  if (c && !tl.stale && !tl.ended) vw.finalSend(JSON.stringify({ kind: "final", revision: c.revision, frame: 0 }));
  showFinal();
}

// showFinal shows Render video's state from the session's newest render, whichever page asked for it, and the newest
// done render as a link that saves it, with its own length, marked older when the project changed since.
function showFinal() {
  const c = check(), f = vw.final, st = V.finalState(vw.render, f, c ? c.revision : "");
  $("final-render").disabled = !c || st.busy || tl.stale || tl.ended;
  $("final-state").textContent = vw.finalErr || [st.busy ? "Rendering the video; this takes minutes." : st.failed,
    f ? (st.older ? "Older render, from before the last change: " : "Ready: ") + size(f.size) + ", " +
      length(f.length_s) : ""].filter(Boolean).join(" · ");
  const a = $("final-save");
  a.hidden = !f;
  if (f) [a.href, a.download] = [f.files.video, f.name];
}

async function loadJobs() {
  const r = await fetch("/api/jobs", { cache: "no-store" });
  if (r.ok) setJobs(await r.json());
}

// scopeLoop is the only path that draws the browser scopes; it draws from drawable() or clears them.
function scopeLoop() {
  if (!$("scopes").hidden && vw.scopes.mode) {
    const src = drawable();
    if (src) vw.scopes.draw(src);
    else vw.scopes.clear();
  }
  follow();
  requestAnimationFrame(scopeLoop);
}

function viewerSender(set) {
  return T.sender(async (body, seq, signal) => {
    if (!tl.stale) await answer(await post("/api/view", { ...JSON.parse(body), seq }, signal));
  }, 250, setTimeout, clearTimeout, (err) => { set(err ? "the request did not reach dalcy-ui; retrying. " + err : ""); },
  WAIT_MS, ids.next);
}

// draft asks for a draft of the program at the playhead (Draft here, D).
function draft() {
  if (program() === null) { $("viewer-label").textContent = "This frame is cut from the program; no draft."; return; }
  vw.mode = "draft";
  request(vw.send, "draft");
  show();
}

function toggleScopes() {
  $("scopes").hidden = !$("scopes").hidden;
  if (!$("scopes").hidden) vw.scopes.open();
}

function startViewer() {
  vw.scopes = new Scopes();
  vw.send = viewerSender((e) => { vw.err = e; show(); });
  vw.scopeSend = viewerSender((e) => { $("scope-note").textContent = e; });
  vw.finalSend = viewerSender((e) => { vw.finalErr = e; showFinal(); });
  $("final-render").addEventListener("click", renderFinal);
  const video = $("viewer-video");
  document.addEventListener("project", (e) => {
    vw.mode = vw.clip = vw.shown = null;
    video.removeAttribute("src");
    video.hidden = $("viewer-still").hidden = true;
    $("viewer-label").textContent = "Click a clip to see its source, or press D for a draft of the program here.";
    showFinal();
  });
  document.addEventListener("timeline", () => {
    if (tl.selClip && !T.sameClip(tl.selClip, vw.clip)) [vw.mode, vw.clip] = ["source", tl.selClip];
    if (tl.st.speed) video.pause();
    show();
  });
  video.addEventListener("error", () => { if (video.getAttribute("src")) { vw.mode = "still"; show(); } });
  video.addEventListener("play", () => { tl.st = { ...tl.st, speed: 0 }; });
  $("viewer-still").addEventListener("load", show);
  for (const k of ["waveform", "vectorscope"]) $("dalcy-" + k).addEventListener("load", () => showJobs());
  events.addEventListener("jobs", (e) => setJobs(JSON.parse(e.data)));
  events.addEventListener("open", loadJobs);
  setInterval(() => { if (vw.jobs.some((j) => j.state === "running")) { showJobs(true); show(); } }, 500);
  loadJobs();
  requestAnimationFrame(scopeLoop);
}

if (typeof module === "object") module.exports = { V };
else startViewer();
