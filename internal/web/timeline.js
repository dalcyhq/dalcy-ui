"use strict";

// The timeline: the project's base tracks and clips from `dalcy check --json`, before cuts, with each op as a marker.
// It zooms from the whole program down to single frames and draws only the visible span. The server sends the whole
// project as a "project" event; the page also loads it on start and on reconnect. The functions on T hold the
// timeline's arithmetic and keys; they have no DOM, so the tests run them in node.

const T = {};

T.maxPPF = 64; // pixels per frame at the deepest zoom: one frame is a full thumbnail
T.minTick = 70; // the ruler's labels are at least this many pixels apart

// baseFrames is the length of the base timeline: the end of its last clip.
T.baseFrames = (clips) => clips.reduce((n, c) => Math.max(n, c.end_frame), 0);

// tracks groups the clips by track index, in track order.
T.tracks = (clips) => {
  const by = new Map();
  for (const c of clips) {
    if (!by.has(c.track)) by.set(c.track, []);
    by.get(c.track).push(c);
  }
  return [...by.keys()].sort((a, b) => a - b).map((k) => ({ index: k, clips: by.get(k) }));
};

// toBase maps frame f of step i back to the base timeline. dalcy lists each step's frames in the program as the
// earlier steps left it, so every earlier cut that starts at or before f is added back, latest first. end marks an
// exclusive end frame, which stays put when it touches the start of a cut.
T.toBase = (steps, i, f, end) => {
  for (let k = i - 1; k >= 0; k--) {
    const s = steps[k];
    if (s.op !== "range.cut") continue;
    if (end ? f > s.from_frame : f >= s.from_frame) f += s.to_frame - s.from_frame;
  }
  return f;
};

// toProgram maps base frame f to the program after every step, or null when a cut removed it.
T.toProgram = (steps, f) => {
  for (const s of steps) {
    if (s.op !== "range.cut" || f < s.from_frame) continue;
    if (f < s.to_frame) return null;
    f -= s.to_frame - s.from_frame;
  }
  return f;
};

// markers places each step on the base timeline and keeps the frames dalcy listed.
T.markers = (steps) => steps.map((s, i) => ({
  index: s.index, op: s.op, id: s.id || "",
  from: T.toBase(steps, i, s.from_frame, false), to: T.toBase(steps, i, s.to_frame, true),
  listed: [s.from_frame, s.to_frame],
}));

// fit is the zoom that shows the whole timeline in width pixels.
T.fit = (frames, width) => (frames > 0 ? width / frames : 1);

// clampView keeps the zoom between the whole timeline and single frames, and the view inside the timeline.
T.clampView = (v, frames) => {
  const min = Math.min(T.fit(frames, v.width), T.maxPPF);
  const ppf = Math.min(Math.max(v.ppf, min), T.maxPPF);
  const span = v.width / ppf;
  const start = Math.min(Math.max(v.start, 0), Math.max(frames - span, 0));
  return { start, ppf, width: v.width };
};

// zoom scales the view by factor, within the zoom limits, and keeps frame anchor at the same x.
T.zoom = (v, factor, anchor, frames) => {
  const x = (anchor - v.start) * v.ppf;
  const ppf = T.clampView({ ...v, ppf: v.ppf * factor }, frames).ppf;
  return T.clampView({ start: anchor - x / ppf, ppf, width: v.width }, frames);
};

T.x = (v, f) => (f - v.start) * v.ppf;
T.frameAt = (v, x) => Math.floor(v.start + x / v.ppf);

// visible is the span of frames on screen, [first, end).
T.visible = (v) => [Math.floor(v.start), Math.ceil(v.start + v.width / v.ppf)];

// visibleClips are the clips that overlap the visible span; nothing else is drawn.
T.visibleClips = (clips, v) => {
  const [a, b] = T.visible(v);
  return clips.filter((c) => c.end_frame > a && c.start_frame < b);
};

// tickStep is the ruler's step in frames: the smallest round step whose labels stay T.minTick pixels apart.
T.tickStep = (ppf, fps) => {
  const r = Math.round(fps);
  const steps = [1, 2, 5, 10, r / 2, r, 2 * r, 5 * r, 10 * r, 30 * r, 60 * r, 300 * r, 600 * r, 1800 * r, 3600 * r];
  for (const s of steps) if (s >= 1 && Number.isInteger(s) && s * ppf >= T.minTick) return s;
  return steps[steps.length - 1];
};

// timecode shows frame f as minutes:seconds:frames.
T.timecode = (f, fps) => {
  const r = Math.round(fps);
  const s = Math.floor(f / r);
  return Math.floor(s / 60) + ":" + String(s % 60).padStart(2, "0") + ":" + String(f % r).padStart(2, "0");
};

T.seconds = (f, fps) => (f / fps).toFixed(2) + "s";

// speed is a clip's speed as a number: 1 without a speed, p/q for dalcy's "p/q", and null for a speed ramp or
// anything else, whose source frames dalcy check does not report.
T.speed = (c) => {
  if (c.speed === undefined) return 1;
  const m = /^(\d+)\/(\d+)$/.exec(c.speed);
  return m && +m[2] > 0 && +m[1] > 0 ? m[1] / m[2] : null;
};

// sourceFrame is the source frame a clip shows at base frame f, through its speed, kept inside the clip's source
// frames [in_frame, out_frame). It is null when the speed is not known or the clip has no source frames.
T.sourceFrame = (c, f) => {
  const r = T.speed(c);
  if (r === null || c.out_frame <= c.in_frame) return null;
  const s = c.in_frame + Math.floor((f - c.start_frame) * r + 1e-9);
  return Math.min(Math.max(s, c.in_frame), c.out_frame - 1);
};

// tiles cuts the visible part of a clip into thumbnail tiles of about tileW pixels. Tiles sit on fixed frame
// boundaries, so scrolling does not change which frame a tile shows. Each tile names its source frame.
T.tiles = (c, v, tileW) => {
  const per = Math.max(1, Math.round(tileW / v.ppf)); // frames per tile
  const [a, b] = T.visible(v);
  const first = Math.max(c.start_frame, c.start_frame + Math.floor((a - c.start_frame) / per) * per);
  const out = [];
  for (let f = first; f < Math.min(c.end_frame, b); f += per) {
    const end = Math.min(f + per, c.end_frame);
    out.push({ x: T.x(v, f), w: (end - f) * v.ppf, frame: T.sourceFrame(c, f) });
  }
  return out;
};

// key applies one of the slice 1 keys to the playhead state {playhead, speed, mark: [in, out]}. Space plays and
// pauses, J/K/L shuttle (each J or L press doubles the speed up to 8), the arrows step one frame, I and O mark. It
// returns null for any other key.
T.key = (st, key, frames) => {
  const n = { playhead: st.playhead, speed: st.speed, mark: st.mark.slice() };
  const last = Math.max(frames - 1, 0);
  switch (key) {
    case " ": n.speed = st.speed ? 0 : 1; n.playhead = Math.round(st.playhead); break;
    case "l": case "L": n.speed = st.speed <= 0 ? 1 : Math.min(st.speed * 2, 8); break;
    case "j": case "J": n.speed = st.speed >= 0 ? -1 : Math.max(st.speed * 2, -8); break;
    case "k": case "K": n.speed = 0; n.playhead = Math.round(st.playhead); break;
    case "ArrowLeft": n.speed = 0; n.playhead = Math.max(Math.round(st.playhead) - 1, 0); break;
    case "ArrowRight": n.speed = 0; n.playhead = Math.min(Math.round(st.playhead) + 1, last); break;
    case "i": case "I":
      n.mark[0] = Math.round(st.playhead);
      if (n.mark[1] !== null && n.mark[1] <= n.mark[0]) n.mark[1] = null;
      break;
    case "o": case "O":
      n.mark[1] = Math.round(st.playhead) + 1;
      if (n.mark[0] !== null && n.mark[0] >= n.mark[1]) n.mark[0] = null;
      break;
    default: return null;
  }
  return n;
};

// advance moves a playing playhead by dt seconds and stops it at either end.
T.advance = (st, dt, fps, frames) => {
  if (!st.speed) return st;
  const f = st.playhead + st.speed * fps * dt;
  const last = Math.max(frames - 1, 0);
  if (f <= 0 || f >= last) return { ...st, playhead: Math.min(Math.max(f, 0), last), speed: 0 };
  return { ...st, playhead: f };
};

// clipKey names a clip within one revision: its ID, or for a clip without one, its place in the project as dalcy check
// gives it (tracks[T].clips[C]). Every clip dalcy check lists has one of the two.
T.clipKey = (c) => (c.id ? { clip: c.id } : { path: c.path });

T.sameClip = (a, b) => !!a && !!b && (a.id ? a.id === b.id : !b.id && a.path === b.path);

// clipName is how the timeline and chips name a clip.
T.clipName = (c) => c.id || c.path;

// selection is what the page sends to the server: the selected clip, the marked range and the playhead, in base
// frames of the loaded revision.
T.selection = (st, clip, revision) => {
  const sel = { revision, coordinate: "base", playhead: Math.round(st.playhead) };
  if (clip) Object.assign(sel, T.clipKey(clip));
  if (st.mark[0] !== null && st.mark[1] !== null) sel.frames = [st.mark[0], st.mark[1]];
  return sel;
};

// name is how the timeline names what a clip shows: the file from the project's media map, else the media key, and
// the kind (color, text) for a clip without media.
T.name = (media, c) => (c.media ? (media && media[c.media] && media[c.media].file) || c.media : c.kind);

// chips are the selection as the user reads it. Each carries the coordinate and the revision it was made in.
T.chips = (sel, check, media) => {
  const fps = check.fps;
  const tag = " · base · rev " + check.revision.slice(0, 8);
  const out = [];
  const c = (sel.clip || sel.path) && check.clips.find((x) => T.sameClip(x, { id: sel.clip, path: sel.path }));
  if (c) {
    const range = T.seconds(c.start_frame, fps) + "–" + T.seconds(c.end_frame, fps);
    out.push({ kind: "clip", text: T.clipName(c) + " (" + T.name(media, c) + ", " + range + ")" + tag });
  }
  if (sel.frames) out.push({ kind: "range", text: "range " + T.seconds(sel.frames[0], fps) + "–" +
    T.seconds(sel.frames[1], fps) + tag });
  out.push({ kind: "playhead", text: "playhead " + T.timecode(sel.playhead, fps) + tag });
  return out;
};

// lineDiff lists the lines of x and y, each marked " " (in both), "-" (only x) or "+" (only y), along a longest
// common subsequence: a plan card's change to the project file.
T.lineDiff = (x, y) => {
  const l = Array.from({ length: x.length + 1 }, () => new Array(y.length + 1).fill(0)), out = [];
  for (let i = x.length - 1; i >= 0; i--) {
    for (let j = y.length - 1; j >= 0; j--) {
      l[i][j] = x[i] === y[j] ? l[i + 1][j + 1] + 1 : Math.max(l[i + 1][j], l[i][j + 1]);
    }
  }
  for (let i = 0, j = 0; i < x.length || j < y.length;) {
    if (i < x.length && j < y.length && x[i] === y[j]) out.push(" " + x[i++]), j++;
    else if (j < y.length && (i === x.length || l[i][j + 1] >= l[i + 1][j])) out.push("+" + y[j++]);
    else out.push("-" + x[i++]);
  }
  return out;
};

// stepLabel names a plan step with its coordinate: op times are program times at that step (dalcy docs/design.md#ops).
T.stepLabel = (s, i) => s.op + ": program frames " + s.from_frame + "–" + s.to_frame + (i ? ", after the " + i +
  " earlier op" + (i > 1 ? "s" : "") : "") + "; " + s.frames_before + " → " + s.frames_after + " frames";

// shortcut applies the shortcut rule of design section 3.4 to a clip edit (kind delete, head or tail, by n frames):
// the program cut that gives exactly the clip edit's picture. It returns the cut's frames [from, to), why the clip
// edit is refused ("" when allowed), and the plan's name. A refused edit is still offered as the plain program cut.
T.shortcut = (check, pinned, clip, kind, n) => {
  const [s, e] = [clip.start_frame, clip.end_frame];
  const [from, to] = kind === "delete" ? [s, e] : kind === "head" ? [s, s + n] : [e - n, e];
  const next = check.clips.filter((c) => c.track === clip.track && c.start_frame > s)
    .sort((a, b) => a.start_frame - b.start_frame)[0];
  const why = check.steps.length ? "the project has ops, so the clip's program pieces are not known yet" :
    new Set(check.clips.map((c) => c.track)).size > 1 ? "clips are on more than one track" :
    pinned ? "a clip has at; a cut would move it, a clip edit would not" :
    clip.transition_frames > 0 || (next && next.transition_frames > 0) ? "the clip touches a transition" :
    kind !== "delete" && !(n < e - s) ? "a trim leaves at least one frame; removing the whole clip is a delete" : "";
  const name = why ? "cut program frames " + from + "–" + to + " from every track" : { delete: "delete clip ",
    head: "trim " + n + " frames from the head of ", tail: "trim " + n + " frames from the tail of " }[kind] +
    T.clipName(clip) + " (program frames " + from + "–" + to + ")";
  return { from, to, why, name };
};

// counter is the page's one source of request numbers, shared by every kind of request (selections, viewer requests,
// scope checks), so no two requests of a page share a number. It never reads a clock. Requests also carry the page's
// token, which the server gives each page load, so numbers of different pages never meet.
T.counter = (n = 0) => ({ next: () => ++n });

// sender returns the one queue of posts of a kind: a function that takes the latest body the page wants on the
// server. Each new body gets the next number from next (the page's counter), so a return to an earlier body is newer
// than the one it replaces. The server keeps only the highest number of the kind and takes a lower or equal one as a
// no-op, so a post can be sent again, or arrive late, without moving the server back.
// A new body restarts the wait of delay ms. One post runs at a time; post(body, seq, signal) resolves when the server
// answered and throws when it did not, and a post with no answer after limit ms is aborted. Every outcome ends the
// same way: while the server has not answered the latest number, the queue posts it again, at once after an answer
// and after a wait that doubles up to 8 s after a failure. report gets each failure's message, and null after an answer.
T.sender = (post, delay, timer = setTimeout, cancel = clearTimeout, report = () => {}, limit = 5000,
  next = T.counter().next) => {
  let want = null, seq = 0, acked = 0, busy = false, t = 0, wait = delay;
  const attempt = (w) => new Promise((done) => {
    const ctl = new AbortController();
    const stop = timer(() => { ctl.abort(); done("no answer within " + limit / 1000 + " s"); }, limit);
    Promise.resolve().then(() => post(w.body, w.seq, ctl.signal))
      .then(() => done(null), (e) => done((e && e.message) || String(e) || "the post failed"))
      .finally(() => cancel(stop));
  });
  const flush = async () => {
    if (busy || !want || acked >= want.seq) return;
    busy = true;
    const w = want;
    const err = await attempt(w);
    busy = false;
    report(err);
    cancel(t);
    if (err === null) {
      acked = Math.max(acked, w.seq);
      wait = delay;
      flush();
      return;
    }
    t = timer(flush, wait);
    wait = Math.min(wait * 2, 8000);
  };
  const send = (body) => {
    if (!want || body !== want.body) {
      seq = next();
      want = { body, seq };
    }
    cancel(t);
    t = timer(flush, delay);
  };
  send.latest = () => (want ? want.seq : 0);
  return send;
};

// Thumbs seeks one hidden <video> per media URL to each wanted frame and keeps the drawn tiles. A URL whose video
// fails to load is marked bad and its clips are drawn without thumbnails.
class Thumbs {
  constructor(onReady, height) {
    this.onReady = onReady;
    this.height = height;
    this.videos = new Map();
    this.cache = new Map();
  }

  bad(url) { return this.videos.get(url)?.bad === true; }

  aspect(url) {
    const v = this.videos.get(url)?.video;
    return v && v.videoWidth ? v.videoWidth / v.videoHeight : 16 / 9;
  }

  // get returns the tile for a source frame, or null after asking for it.
  get(url, frame, fps) {
    const key = url + "@" + frame;
    const tile = this.cache.get(key);
    if (tile) return tile;
    const s = this.source(url);
    if (!s.bad && !s.wanted.includes(frame)) s.wanted.push(frame);
    s.fps = fps;
    this.next(url, s);
    return null;
  }

  // forget drops the frames asked for before a redraw, so only tiles still on screen are seeked.
  forget() { for (const s of this.videos.values()) s.wanted = []; }

  source(url) {
    let s = this.videos.get(url);
    if (s) return s;
    const video = document.createElement("video");
    s = { video, wanted: [], busy: false, ready: false, bad: false, fps: 24 };
    this.videos.set(url, s);
    video.muted = true;
    video.preload = "auto";
    video.addEventListener("loadedmetadata", () => { s.ready = true; this.next(url, s); });
    video.addEventListener("error", () => { s.bad = true; s.busy = false; this.onReady(); });
    video.addEventListener("seeked", () => this.seeked(url, s));
    video.src = url;
    return s;
  }

  next(url, s) {
    if (s.busy || !s.ready || s.bad || s.wanted.length === 0) return;
    s.busy = true;
    s.frame = s.wanted.shift();
    s.video.currentTime = (s.frame + 0.5) / s.fps;
  }

  seeked(url, s) {
    const c = document.createElement("canvas");
    c.height = this.height;
    c.width = Math.round(this.height * this.aspect(url));
    c.getContext("2d").drawImage(s.video, 0, 0, c.width, c.height);
    this.cache.set(url + "@" + s.frame, c);
    if (this.cache.size > 800) this.cache.delete(this.cache.keys().next().value);
    s.busy = false;
    this.onReady();
    this.next(url, s);
  }
}

// The page part below reads and draws the DOM.

const RULER = 24, ROW = 16, TRACK = 56, THUMB = 44;

const ids = T.counter();
const tl = {
  project: null, rev: 0, csrf: "", view: null, selClip: null,
  st: { playhead: 0, speed: 0, mark: [null, null] },
  thumbs: null, frame: 0, send: null, token: 0, tokenAsk: 0, tokenWait: null, stale: false, ended: false,
  online: false, busy: false, link: "idle", renewal: null,
};

// LINK is the page's one state machine for what it waits on from dalcy-ui, held in tl.link and changed only by move:
// idle; sending, a chat message on its way; renewing, the page getting its CSRF value or token; failed, that or a send
// ran out of time or tries. A step that waits always ends under the page's deadline, so sending and renewing always
// end, and failed leaves the controls on. Only the user's input leads out of failed (retry, see input), so every kind
// of request it starts renews and is sent with new tries. An event the table does not list for the state changes
// nothing.
const LINK = {
  idle: { send: "sending", renew: "renewing" },
  sending: { sent: "idle", sendFailed: "failed" },
  renewing: { send: "sending", renewed: "idle", renewalFailed: "failed" }, // a send shares the renewal
  failed: { retry: "idle" },
};
function move(event) {
  tl.link = LINK[tl.link][event] || tl.link;
  controls();
}

// ACTIONS is the media page's one table of what the user can do: every button (by id, or by data-action for the ones
// made per chip, plan request or sheet), every form and every shortcut key, with what it runs. input is the only
// listener that runs them. A key row lists its keys; mod means Ctrl or ⌘ is held, and field that the key works while
// typing in a field. A row runs only while its button (or control, for a key) is on and when, if any, allows it.
const ACTIONS = [
  { name: "zoom-in", run: () => zoomBy(2) },
  { name: "zoom-out", run: () => zoomBy(0.5) },
  { name: "zoom-fit", run: () => zoomBy(0) },
  { name: "new-edit", run: () => newEdit() },
  { name: "remove-chip", run: (b) => { // a chip of the timeline
    if (b.dataset.kind === "clip") tl.selClip = null; else tl.st.mark = [null, null];
    update();
  } },
  { name: "zoom in key", keys: ["=", "+"], when: check, run: () => zoomBy(2) },
  { name: "zoom out key", keys: ["-"], when: check, run: () => zoomBy(0.5) },
  { name: "transport keys", keys: [" ", "j", "J", "k", "K", "l", "L", "ArrowLeft", "ArrowRight", "i", "I", "o", "O"],
    when: check, run: (b, e) => transport(e.key) },
  { name: "transport-back", run: () => transport("ArrowLeft") }, // the transport keys' buttons, for touch
  { name: "transport-play", run: () => transport(" ") },
  { name: "transport-next", run: () => transport("ArrowRight") },
  { name: "mark-in", run: () => transport("i") },
  { name: "mark-out", run: () => transport("o") },
  { name: "pane", local: true, run: (b) => showPane(b.dataset.pane) }, // a tab of the narrow layout
  { name: "review-plans", local: true, run: () => {
    $("review-card").value = String(pl.cards.at(-1)?.key ?? "");
    $("plan-review").showModal();
    selectReviewCard();
  } },
  { name: "review-plans-close", local: true, run: () => $("plan-review").close() },
  { name: "viewer-play", run: () => { const v = $("viewer-video"); if (v.paused) v.play(); else v.pause(); } },
  { name: "draft-here", run: () => draft() },
  { name: "draft key", keys: ["d", "D"], control: "draft-here", run: () => draft() },
  { name: "scopes-toggle", run: () => toggleScopes() },
  { name: "final-render", run: () => renderFinal() },
  { name: "scope-check", run: () => request(vw.scopeSend, "scope") },
  { name: "open-sheet", run: (img) => openSheet(sheets.get(img.dataset.file)) },
  { name: "drawer-form", run: () => sendFrom($("drawer-text")) },
  { name: "bar", run: () => { if (!$("bar").hidden) sendFrom($("bar-text")); } },
  { name: "bar key", keys: ["k", "K"], mod: true, field: true, run: () => openBar() },
  { name: "bar slash", keys: ["/"], run: () => openBar() },
  { name: "close key", keys: ["Escape"], field: true, local: true, run: () => {
    if ($("plan-review").open) return $("plan-review").close();
    $("bar").hidden = $("ask-menu").hidden = true;
    $("viewer").close();
  } },
  { name: "ask-this", run: () => askThis() },
  { name: "restart", run: () => chatWrite(() => post("/api/chat/restart", {})) },
  { name: "new-conversation", run: () => newConversation(dw.confirm) }, // while Claude answers, the second click
  { name: "answer", run: (b) => // Allow or Decline of a plan request
    chatWrite(() => post("/api/chat/answer", { id: b.dataset.id, allow: b.dataset.allow === "true" })) },
  { name: "drop-chip", run: (b) => dropChip(b.dataset.text) }, // a chip of the drawer or the bar
  { name: "plan-cut", run: () => makePlan("plan-cut") },
  { name: "cut key", keys: ["b", "B"], control: "plan-cut", run: () => makePlan("plan-cut") },
  { name: "delete key", keys: ["Delete"], control: "shortcut-delete", run: () => makePlan("shortcut-delete") },
  { name: "grade-form", run: () => makePlan("grade-form") },
  { name: "shortcut-delete", run: () => makePlan("shortcut-delete") },
  { name: "shortcut-head", run: () => makePlan("shortcut-head") },
  { name: "shortcut-tail", run: () => makePlan("shortcut-tail") },
  { name: "plan-apply", run: (b) => planAction(b) }, // the buttons of a plan card
  { name: "plan-draft", run: (b) => planAction(b) },
  { name: "plan-preview", run: (b) => planAction(b) },
  { name: "plan-discard", run: (b) => planAction(b) },
  { name: "plan-rebuild", run: (b) => planAction(b) },
];

// row finds the ACTIONS row of a user event and the element it acts on: the button or form, or none for a key. A key
// typed in a field (but a field row's), or with Ctrl, ⌘ or Alt held (but a mod row's Ctrl or ⌘), has no row. A form's
// own submit button (one with no row) is the form's row; buttons the page makes are type="button" and submit nothing.
function row(e) {
  if (e.type === "keydown") {
    const typing = e.target.closest?.("input, textarea, select, button"), mod = !!(e.ctrlKey || e.metaKey);
    return [ACTIONS.find((a) => a.keys?.includes(e.key) && !e.altKey && !!a.mod === mod && (a.field || !typing)), null];
  }
  const named = (x) => x && ACTIONS.find((a) => !a.keys && a.name === (x.dataset?.action || x.id));
  let el = e.type === "submit" ? e.target : e.target.closest?.("button, [data-action]");
  if (!named(el) && el?.type === "submit" && el.form) el = el.form;
  return [named(el), el];
}

// input is the page's one listener for the user's clicks, keys and form submits; start() adds it in the capture phase,
// so it runs before anything else sees the event. It runs the event's row once. It is also the only way out of failed:
// there a click or submit anywhere, or a shortcut key, is the retry. The page first gets what it lacks, so a control
// that needs the project comes back on too, and then runs the row once. Requests the page retries by itself never
// leave failed. A local row (a tab) needs nothing from dalcy-ui: it runs at once and still starts the retry.
function input(e) {
  const [a, el] = row(e);
  if (!a && e.type === "keydown") return; // only a shortcut is input
  if (a) e.preventDefault();
  const run = () => {
    if (a && !(el || $(a.control || "") || {}).disabled && (!a.when || a.when())) a.run(el, e);
  };
  if (tl.link !== "failed") return run();
  const pending = tl.renewal;
  move("retry");
  if (a?.local) run();
  const then = a?.local ? () => {} : run;
  // A failed send may leave its last renewal pending. If that renewal fails too, this click gets a fresh attempt.
  if (!tl.csrf || !tl.project || !tl.token) (pending ? pending.catch(() => renew()) : renew()).then(then, () => {});
  else then();
}

function $(id) { return document.getElementById(id); }

// transport applies a transport key (T.key) to the playhead, from the key or its button.
function transport(key) {
  tl.st = T.key(tl.st, key, frames());
  keepInView();
  update();
}

// showPane opens one pane of the narrow layout: media, edit (the viewer above the timeline) or chat. The wide layout
// shows every pane, so there it changes nothing on screen.
// showPane shows one pane of the narrow layout. A hidden Chat pane cannot follow new messages, so Chat opens at the
// newest message when it was left at its end (or never shown), and where the user left it after scrolling up.
function showPane(name) {
  const d = $("drawer"), hidden = d.clientHeight === 0;
  if (!hidden && name !== "chat") dw.chatEnd = d.scrollHeight - d.scrollTop - d.clientHeight < FOLLOW_PX;
  document.body.dataset.pane = name;
  for (const b of document.querySelectorAll("#tabs button")) {
    if (b.dataset.pane === name) b.setAttribute("aria-current", "page"); else b.removeAttribute("aria-current");
  }
  draw(); // a hidden canvas has no width
  controls();
  if (name === "chat" && hidden && dw.chatEnd !== false) d.scrollTop = 1e9;
}

function check() { return tl.project && tl.project.state === "ready" ? tl.project.check : null; }

function frames() { const c = check(); return c ? T.baseFrames(c.clips) : 0; }

// lane is the height of the markers lane: one row per op, so overlapping ops stay readable.
function lane() { const c = check(); return Math.max(c ? c.steps.length : 0, 1) * ROW + 6; }

function showProject(p) {
  if (!p || p.rev <= tl.rev) return; // an older project arrived after a newer one
  tl.rev = p.rev;
  tl.project = p;
  document.dispatchEvent(new CustomEvent("project", { detail: p }));
  tl.selClip = null;
  tl.st = { playhead: 0, speed: 0, mark: [null, null] };
  const error = p.state === "error" ? "dalcy check failed: " + p.error : "";
  $("project-error").textContent = error;
  $("timeline-status").textContent = p.state === "none" ? "This folder has no project yet." : error;
  if (p.state === "ready") {
    const c = p.check;
    $("timeline-facts").textContent = c.clips.length + " clips · " + c.steps.length + " ops · " + c.fps + " fps · rev " +
      c.revision.slice(0, 8);
    tl.view = null;
  }
  update();
  controls();
}

// controls sets every control of the media page from the whole state: the page's CSRF value and token, whether a
// later page took over, the event stream, the project, a running New edit and the viewer's picture. It is the only
// code that enables or disables a control, and every change of that state calls it. A control that cannot work yet
// stays shown, disabled, with the reason as its title.
function controls() {
  const p = tl.project, ready = p && p.state === "ready";
  const loading = tl.link === "failed" ? "dalcy-ui did not answer; click anywhere on the page to try again." :
    "The page is still loading.";
  const ask = tl.ended ? "The dalcy-ui session ended. Start dalcy-ui again." :
    tl.stale ? "This page is out of date; reload it to work here." :
    !tl.online ? "dalcy-ui is not reachable; reconnecting." :
    tl.link === "renewing" && tl.csrf && p ? "The page is getting a new token from dalcy-ui." :
    tl.link === "renewing" || !p && tl.link !== "failed" ? "The page is still loading." : ""; // a click renews
  const noProject = ready ? "" : !p ? loading : p.state === "none" ? "To start a project, choose New edit in Media." :
    "The folder has no project dalcy check accepts.";
  const video = typeof vw === "object" && vw.shown && vw.shown.mode !== "still" ? "" : "No video is in the viewer.";
  const why = {
    "new-edit": ask || (tl.busy ? "dalcy init is running." : !p ? loading : p.state !== "none" ?
      "The folder already has a project." : typeof im === "object" && im.busy ? "Files are being added." : ""),
    "zoom-out": noProject, "zoom-in": noProject, "zoom-fit": noProject, "scopes-toggle": noProject,
    "viewer-play": noProject || video, "draft-here": ask || noProject, "scope-check": ask || noProject,
    "final-render": ask || noProject || (typeof vw === "object" && V.finalState(vw.render, null, "").busy ?
      "dalcy is rendering the video." : ""),
    "transport-back": noProject, "transport-play": noProject, "transport-next": noProject, "mark-in": noProject,
    "mark-out": noProject,
    "import-files": ask || (typeof im === "object" && im.busy ? "Files are being added." : ""),
  };
  // The drawer: Claude must be installed and its chat loaded, and a conversation Claude could not resume replaced by a
  // new one. The reason a message cannot go is shown in the drawer, not only as a title.
  const d = typeof dw === "object" ? dw : { missing: false, st: null, cards: [] };
  const chat = ask || (d.missing ? "Claude is not installed; install Claude Code and sign in to it to use the drawer." :
    !d.st ? "The drawer is still loading." : "");
  const talk = chat || (d.st.lost ? "The saved conversation could not be continued; start a New conversation." : "");
  const send = talk || (d.st.status === "working" ? "Claude is answering." : tl.link === "sending" ? "Sending…" : "");
  Object.assign(why, { "drawer-send": send, "drawer-text": send, "bar-text": send, "ask-this": talk,
    "restart": talk || (d.st.status === "idle" || d.st.status === "stopped" ? "Claude is not running." : ""),
    "new-conversation": chat });
  // Plans: the user actions from the selection, a refused clip shortcut offered as the plain program cut, and the
  // card buttons from each card's state.
  const u = typeof pl === "object" && ready ? userPlans() : {};
  for (const id of ["plan-cut", "grade-make", "shortcut-delete", "shortcut-head", "shortcut-tail"]) {
    why[id] = ask || noProject || (u[id === "grade-make" ? "grade-form" : id] || {}).why || "";
  }
  for (const k of ["delete", "head", "tail"]) {
    const b = $("shortcut-" + k), offer = (u["shortcut-" + k] || {}).offer;
    b.textContent = offer ? "Program cut" : { delete: "Delete clip", head: "Trim head", tail: "Trim tail" }[k];
    b.className = offer ? "refused" : "";
    if (offer && !why[b.id]) why[b.id] = "Not a clip edit: " + offer + ". This cuts the same program frames instead.";
  }
  const cards = typeof pl === "object" ? pl.buttons.map((b) => [b, planWhy(b, ask, send)]) : [];
  const all = [...Object.entries(why).map(([id, reason]) => [$(id), reason]), ...d.cards.map((b) => [b, talk]),
    ...cards];
  for (const [b, reason] of all) {
    const on = b.className === "refused" && reason.startsWith("Not a clip edit"); // greyed, still a cut
    Object.assign(b, { disabled: !!reason && !on, title: reason }); // Allow, Decline: d.cards
  }
  $("drawer-why").textContent = send;
  $("new-conversation").textContent = d.confirm ? "Click again to stop the reply and start a new conversation" :
    "New conversation";
  // A touch screen never shows a title, so each part of the page (.why-scope) also lists the distinct reasons of its
  // shown controls in its .why line; the drawer's leaves out the one #drawer-why shows. The Chat tab counts the plan
  // requests and cards that wait for the user.
  const lines = new Map();
  for (const [b, reason] of all) {
    const box = reason && b.getClientRects().length ? b.closest(".why-scope") : null;
    if (box && !(box.id === "drawer" && reason === send)) lines.set(box, (lines.get(box) || new Set()).add(reason));
  }
  for (const w of document.querySelectorAll(".why")) w.textContent = [...(lines.get(w.closest(".why-scope")) || [])].join(" ");
  const waiting = (d.st ? d.st.requests.filter((q) => q.state === "pending").length : 0) +
    (typeof pl === "object" ? pl.cards.filter((c) => c.state === "ready").length : 0);
  $("chat-count").textContent = waiting ? String(waiting) : "";
}

// refused handles dalcy-ui refusing the page itself, and reports whether r was such a refusal: a later page took
// over (the page is out of date), the token is unknown, or the CSRF value was refused. The page drops what was refused
// and renews it.
function refused(r) {
  const page = r.headers.get("X-Dalcy-Page");
  if (page && r.headers.get("X-Dalcy-Token") !== String(tl.token)) return true; // about a token the page dropped
  if (page === "stale") outOfDate();
  else if (page === "unknown" || r.status === 403) {
    if (page) [tl.token, tl.tokenWait] = [0, null];
    else tl.csrf = "";
    renew().catch(() => {}); // a request waiting for it shares it; it ends renewed or failed
  } else return false;
  return true;
}

// renew gets the page's CSRF value and project, or its token, when it lacks one, one renewal at a time, and returns
// the token. Outside a send it is the renewing state, which ends renewed or failed. From failed it asks nothing:
// only a click, the retry, leads on.
function renew() {
  if (tl.link === "failed") return Promise.reject(new Error("dalcy-ui did not answer; try again."));
  return tl.renewal ??= (async () => {
    move("renew");
    try {
      if (tl.csrf && tl.project) await pageToken().catch((err) => { if (tl.csrf) throw err; }); // a 403 drops it
      if (!tl.csrf || !tl.project) await loadProject(); // the CSRF value and project, and then the token
      if (!tl.csrf || !tl.token) throw new Error("dalcy-ui did not give the page its CSRF value and token.");
      move("renewed");
      return tl.token;
    } catch (err) {
      move("renewalFailed");
      throw err;
    } finally {
      tl.renewal = null;
    }
  })();
}

// WAIT_MS is how long the page waits for an answer of dalcy-ui that holds a control off: the page token, the CSRF
// value, and a chat message with its answer.
const WAIT_MS = 10000;

// timed is the page's one deadline: it runs step(signal) and rejects once WAIT_MS has passed or outer aborts, and then
// aborts signal too, so the step's request ends with the wait.
async function timed(step, outer) {
  const stop = new AbortController(), timer = setTimeout(() => stop.abort(), WAIT_MS);
  outer?.addEventListener("abort", () => stop.abort());
  const late = new Promise((_, fail) => stop.signal.addEventListener("abort",
    () => fail(new Error("dalcy-ui did not answer within " + WAIT_MS / 1000 + " s."))));
  try {
    return await Promise.race([step(stop.signal), late]);
  } finally {
    clearTimeout(timer);
  }
}

async function loadProject() {
  const [r, p] = await timed(async (signal) => {
    const r = await fetch("/api/project", { cache: "no-store", signal });
    return [r, r.ok ? await r.json() : null];
  });
  if (!r.ok) return;
  tl.csrf = r.headers.get("X-Dalcy-CSRF") || tl.csrf;
  try { await pageToken(); } catch { return; } finally { controls(); } // the project shows once the page has its token
  showProject(p);
}

// pageToken returns the page's one token, the number dalcy-ui gives each page load. It is the only code that asks for
// one (POST /api/page). Callers at the same time share one request and its answer. renew, for when dalcy-ui does not
// know the held token, drops it and asks again. An answer becomes the held token only when it answers the newest
// request; a caller waiting on an older request gets the newest one's token. Every end of the newest request
// (a token, a refusal, a network error, an abort) clears it in one place and sets the controls again.
function pageToken() {
  if (tl.token) return Promise.resolve(tl.token);
  if (tl.tokenWait) return tl.tokenWait;
  if (!tl.csrf) return Promise.reject(new Error("The page is still loading.")); // never a request dalcy-ui refuses
  const ask = ++tl.tokenAsk;
  tl.tokenWait = (async () => {
    try {
      const [r, token] = await timed(async (signal) => {
        const r = await fetch("/api/page", { method: "POST", cache: "no-store", body: "{}", signal,
          headers: { "Content-Type": "application/json", "X-Dalcy-CSRF": tl.csrf } });
        return [r, r.ok ? (await r.json()).token : 0];
      });
      if (r.status === 403) tl.csrf = "";
      if (!r.ok) throw new Error("dalcy-ui answered " + r.status + " to the page token request");
      if (ask !== tl.tokenAsk) return pageToken();
      tl.token = token;
      return token;
    } catch (err) {
      if (ask !== tl.tokenAsk) return pageToken();
      throw err;
    } finally {
      if (ask === tl.tokenAsk) tl.tokenWait = null; // the next caller asks again
      controls();
    }
  })();
  controls(); // the controls wait with the request
  return tl.tokenWait;
}

// answer takes dalcy-ui's answer to a numbered request of this page. A refusal of the page (see refused) or an answer
// for another token counts as no answer, so the request is sent again, unless the page is out of date: then it stops
// asking. A 409 means the project changed under the page: it loads the project again, and the old request counts as
// answered. Any other refusal is retried.
async function answer(r) {
  if (refused(r)) {
    if (!tl.stale) throw new Error("dalcy-ui refused the page (" + r.status + "); the page is setting itself up again");
  } else if (r.headers.get("X-Dalcy-Token") !== String(tl.token)) throw new Error("the answer was for another page");
  else if (r.status === 409) loadProject();
  else if (!r.ok) throw new Error("dalcy-ui answered " + r.status + " " + (await r.text()).trim());
}

// outOfDate stops the page's requests and says why, once.
function outOfDate() {
  if (tl.stale) return;
  tl.stale = true;
  controls();
  $("stale").textContent = "This page is out of date: the folder was opened again in another tab or by a reload. " +
    "Reload this page to work here.";
}

// post sends a request that changes dalcy-ui's state, with the page's token, renewing the token or CSRF value first
// when the page lacks one. A refusal of the page (see refused) renews what was refused, and the request is sent again,
// at most twice (the CSRF value, then the token), so a click of any kind reaches dalcy-ui once the page has what it
// needs. Every POST of the page but the token request itself goes through it.
async function post(path, body, signal) {
  for (let n = 0; ; n++) {
    const token = tl.csrf && tl.token ? tl.token : await renew();
    const r = await fetch(path, {
      method: "POST", cache: "no-store", body: JSON.stringify({ ...body, token }), signal,
      headers: { "Content-Type": "application/json", "X-Dalcy-CSRF": tl.csrf },
    });
    if (n === 2 || !refused(r) || tl.stale) return r; // a later page took over: never sent again
  }
}

// upload is post for a file: it sends the file itself as the body, with the token in the query, and reports the
// share sent so far to shown. It renews and resends as post does. The answer has ok, status, text and headers.
async function upload(file, shown) {
  for (let n = 0; ; n++) {
    const token = tl.csrf && tl.token ? tl.token : await renew();
    const r = await new Promise((done, fail) => {
      const x = new XMLHttpRequest();
      x.open("POST", "/api/upload?name=" + encodeURIComponent(file.name) + "&token=" + token);
      x.setRequestHeader("Content-Type", "application/octet-stream");
      x.setRequestHeader("X-Dalcy-CSRF", tl.csrf);
      x.upload.onprogress = (e) => { if (e.lengthComputable) shown(Math.floor(100 * e.loaded / e.total) + "%"); };
      x.onload = () => done({ ok: x.status === 200, status: x.status, text: x.responseText,
        headers: { get: (h) => x.getResponseHeader(h) } });
      x.onerror = () => fail(new Error("the connection to dalcy-ui broke"));
      x.send(file);
    });
    if (n === 2 || !refused(r) || tl.stale) return r;
  }
}

// newEdit asks dalcy-ui to run dalcy init. Whatever happens, New edit is set from the state again at the end.
async function newEdit() {
  tl.busy = true;
  controls();
  const status = $("timeline-status");
  status.textContent = "Running dalcy init…";
  try {
    const r = await post("/api/edit/new", {});
    if (refused(r) && !tl.stale) status.textContent = "New edit failed: the page was setting itself up; try again.";
    else if (!r.ok && !tl.stale) status.textContent = "New edit failed: " + (await r.text()).trim();
    else if (r.ok && document.body.dataset.pane === "media") showPane("edit");
  } catch (err) {
    status.textContent = "New edit failed: " + err.message;
  } finally {
    tl.busy = false;
    controls();
  }
}

// sendSelection tells the server the current selection once it settles, with the playhead's program frame (null when
// a cut removed it). A 409 means the project changed under the page, so the page loads it again.
function sendSelection() {
  const c = check();
  if (c) tl.send(JSON.stringify({ ...T.selection(tl.st, tl.selClip, c.revision), program: program() }));
}

function showChips() {
  const c = check();
  const ul = $("chips");
  if (!c) { ul.replaceChildren(); return; }
  const sel = T.selection(tl.st, tl.selClip, c.revision);
  ul.replaceChildren(...T.chips(sel, c, tl.project.media).map((chip) => {
    const li = el("li", "chip", chip.text);
    if (chip.kind !== "playhead") {
      const x = el("button", "", "×");
      x.type = "button";
      x.setAttribute("aria-label", "Remove");
      Object.assign(x.dataset, { action: "remove-chip", kind: chip.kind });
      li.append(x);
    }
    return li;
  }));
}

// update redraws after the playhead, marks or selection changed, and tells the viewer.
function update() {
  draw();
  showChips();
  controls(); // the plan actions follow the selection
  sendSelection();
  document.dispatchEvent(new Event("timeline"));
}

function draw() {
  const c = check();
  const canvas = $("timeline");
  if (!c || !canvas.getContext) return;
  const tracks = T.tracks(c.clips);
  const dpr = window.devicePixelRatio || 1;
  const width = canvas.clientWidth;
  if (!width) return; // hidden in another pane of the narrow layout
  const height = RULER + lane() + tracks.length * TRACK;
  canvas.style.height = height + "px";
  canvas.width = Math.round(width * dpr);
  canvas.height = Math.round(height * dpr);
  const n = frames();
  tl.view = T.clampView(tl.view ? { ...tl.view, width } : { start: 0, ppf: T.fit(n, width), width }, n);
  const v = tl.view;
  const g = canvas.getContext("2d");
  g.setTransform(dpr, 0, 0, dpr, 0, 0);
  const css = getComputedStyle(canvas);
  const color = (name) => css.getPropertyValue(name).trim();
  g.fillStyle = color("--card");
  g.fillRect(0, 0, width, height);
  g.font = "11px system-ui, sans-serif";
  g.textBaseline = "middle";
  drawRuler(g, v, c, width, color);
  drawMarkers(g, v, c, height, color);
  tl.thumbs.forget();
  tracks.forEach((t, i) => drawTrack(g, v, c, t, RULER + lane() + i * TRACK, color));
  drawMarks(g, v, height, color);
  const px = T.x(v, tl.st.playhead);
  g.fillStyle = color("--error");
  g.fillRect(Math.round(px) - 1, 0, 2, height);
  $("zoom-level").textContent = v.ppf >= 1 ? v.ppf.toFixed(v.ppf < 10 ? 1 : 0) + " px per frame" :
    (1 / v.ppf).toFixed(1) + " frames per px";
}

function drawRuler(g, v, c, width, color) {
  const step = T.tickStep(v.ppf, c.fps);
  const [a, b] = T.visible(v);
  g.fillStyle = color("--muted");
  for (let f = Math.floor(a / step) * step; f <= b; f += step) {
    const x = T.x(v, f);
    g.fillRect(Math.round(x), RULER - 8, 1, 8);
    g.fillText(T.timecode(f, c.fps), x + 3, RULER / 2 - 2);
  }
  if (v.ppf >= 6) for (let f = a; f <= b; f++) g.fillRect(Math.round(T.x(v, f)), RULER - 3, 1, 3);
  g.fillRect(0, RULER - 1, width, 1);
}

function drawMarkers(g, v, c, height, color) {
  T.markers(c.steps).forEach((m, row) => {
    const x0 = T.x(v, m.from), x1 = T.x(v, m.to);
    if (x1 < 0 || x0 > v.width) return;
    const cut = m.op === "range.cut";
    const y = RULER + 3 + row * ROW;
    g.globalAlpha = cut ? 0.18 : 0.35;
    g.fillStyle = cut ? color("--error") : color("--muted");
    if (cut) g.fillRect(x0, y, Math.max(x1 - x0, 1), height - y);
    else g.fillRect(x0, y, Math.max(x1 - x0, 1), ROW - 2);
    g.globalAlpha = 1;
    g.fillStyle = color("--text");
    const label = "op " + m.index + " " + m.op + (m.id ? " " + m.id : "") + " (listed " + m.listed.join("–") + ")";
    g.fillText(label, Math.max(x0, 0) + 3, y + ROW / 2 - 1);
  });
}

function drawTrack(g, v, c, t, y, color) {
  const media = tl.project.media || {};
  for (const clip of T.visibleClips(t.clips, v)) {
    const x0 = T.x(v, clip.start_frame), x1 = T.x(v, clip.end_frame);
    const left = Math.max(x0, 0), right = Math.min(x1, v.width);
    g.fillStyle = color("--bg");
    g.fillRect(left, y + 4, right - left, TRACK - 8);
    const src = (clip.media && media[clip.media]) || {};
    let note = src.note || "";
    if (src.url && tl.thumbs.bad(src.url)) note = "no thumbnails: the browser cannot play this file";
    else if (src.url && T.speed(clip) === null) note = "no thumbnails: dalcy check does not give a speed ramp's frames";
    else if (!src.url && !note) note = "no thumbnails";
    g.save();
    g.beginPath();
    g.rect(left, y + 4, right - left, TRACK - 8);
    g.clip();
    if (src.url && !note) {
      const tileW = THUMB * tl.thumbs.aspect(src.url);
      for (const tile of T.tiles(clip, v, tileW)) {
        const img = tl.thumbs.get(src.url, tile.frame, c.fps);
        if (img) g.drawImage(img, tile.x, y + 6, Math.min(tile.w, tileW), THUMB);
      }
    }
    const label = T.clipName(clip) + " · " + T.name(media, clip) + (note ? " · " + note : "");
    g.fillStyle = color("--card");
    g.fillRect(left + 2, y + TRACK - 20, g.measureText(label).width + 6, 14);
    g.fillStyle = color("--text");
    g.fillText(label, left + 5, y + TRACK - 13);
    g.restore();
    const selected = T.sameClip(tl.selClip, clip);
    g.strokeStyle = selected ? color("--text") : color("--line");
    g.lineWidth = selected ? 2 : 1;
    g.strokeRect(x0 + 0.5, y + 4.5, x1 - x0 - 1, TRACK - 9);
  }
}

function drawMarks(g, v, height, color) {
  const [a, b] = tl.st.mark;
  g.fillStyle = color("--text");
  if (a !== null && b !== null) {
    g.globalAlpha = 0.12;
    g.fillRect(T.x(v, a), 0, (b - a) * v.ppf, height);
    g.globalAlpha = 1;
  }
  for (const f of [a, b]) if (f !== null) g.fillRect(Math.round(T.x(v, f)), 0, 1, height);
}

// clipAt finds the clip under a point of the canvas.
function clipAt(x, y) {
  const c = check();
  const i = Math.floor((y - RULER - lane()) / TRACK);
  const t = T.tracks(c.clips)[i];
  if (!t || y < RULER + lane()) return null;
  const f = T.frameAt(tl.view, x);
  return t.clips.find((cl) => f >= cl.start_frame && f < cl.end_frame) || null;
}

function zoomBy(factor, anchor) {
  if (!tl.view) return;
  tl.view = T.zoom(tl.view, factor, anchor ?? tl.st.playhead, frames());
  draw();
}

// keepInView scrolls so a moving playhead stays on screen.
function keepInView() {
  const v = tl.view;
  if (!v) return;
  const x = T.x(v, tl.st.playhead);
  if (x < 0 || x > v.width) tl.view = T.clampView({ ...v, start: tl.st.playhead - (x < 0 ? v.width / v.ppf : 0) }, frames());
}

// tg is a touch gesture on the timeline: the touches down by pointer ID, its kind ("" until known, then drag, pinch
// or hold), the long-press timer, the pinch's start, and whether the click that follows is eaten. A tap stays the
// canvas's click; one finger moved past TAP_PX drags the playhead; two fingers zoom around and pan with their
// midpoint; a finger held HOLD_MS opens "Ask about this", as a right-click does.
const tg = { pts: new Map(), kind: "", hold: 0, pinch: null, eat: false };
const TAP_PX = 8, HOLD_MS = 500;

function startTouch(canvas) {
  const spread = () => {
    const [a, b] = [...tg.pts.values()], r = canvas.getBoundingClientRect();
    return { d: Math.hypot(a.x - b.x, a.y - b.y) || 1, x: (a.x + b.x) / 2 - r.left };
  };
  canvas.addEventListener("pointerdown", (e) => {
    if (e.pointerType === "mouse" || !tl.view) return;
    if (tg.pts.size === 0) [tg.kind, tg.eat] = ["", false];
    tg.pts.set(e.pointerId, { x: e.clientX, y: e.clientY, x0: e.clientX, y0: e.clientY });
    clearTimeout(tg.hold);
    if (tg.pts.size === 1) tg.hold = setTimeout(() => { if (!tg.kind) { tg.kind = "hold"; askMenu(e); } }, HOLD_MS);
    if (tg.pts.size === 2) {
      const s = spread();
      [tg.kind, tg.pinch] = ["pinch", { ...s, view: tl.view, frame: tl.view.start + s.x / tl.view.ppf }];
    }
  });
  canvas.addEventListener("pointermove", (e) => {
    const p = tg.pts.get(e.pointerId);
    if (!p) return;
    [p.x, p.y] = [e.clientX, e.clientY];
    if (!tg.kind && Math.hypot(p.x - p.x0, p.y - p.y0) > TAP_PX) {
      tg.kind = "drag";
      clearTimeout(tg.hold);
    }
    if (tg.kind === "drag") {
      const x = e.clientX - canvas.getBoundingClientRect().left;
      tl.st = { ...tl.st, speed: 0, playhead: Math.min(Math.max(T.frameAt(tl.view, x), 0), Math.max(frames() - 1, 0)) };
      update();
    } else if (tg.kind === "pinch" && tg.pts.size === 2) {
      const s = spread(), v = tg.pinch.view;
      const ppf = T.clampView({ ...v, ppf: v.ppf * (s.d / tg.pinch.d) }, frames()).ppf; // the zoom limits first, as T.zoom
      tl.view = T.clampView({ start: tg.pinch.frame - s.x / ppf, ppf, width: v.width }, frames());
      draw();
    }
  });
  const up = (e) => {
    if (!tg.pts.delete(e.pointerId)) return;
    clearTimeout(tg.hold);
    tg.eat = !!tg.kind;
  };
  canvas.addEventListener("pointerup", up);
  canvas.addEventListener("pointercancel", up);
}

function tick(now) {
  const c = check();
  if (c && tl.st.speed) {
    const dt = tl.frame ? (now - tl.frame) / 1000 : 0;
    tl.st = T.advance(tl.st, dt, c.fps, frames());
    keepInView();
    update();
  }
  tl.frame = now;
  requestAnimationFrame(tick);
}


function start() {
  for (const type of ["click", "keydown", "submit"]) document.addEventListener(type, input, true);
  tl.thumbs = new Thumbs(() => draw(), THUMB);
  tl.send = T.sender(async (body, seq, signal) => {
    if (!tl.stale) await answer(await post("/api/selection", { ...JSON.parse(body), seq }, signal));
  }, 250, setTimeout, clearTimeout, (err) => {
    $("selection-status").textContent = err ? "The selection did not reach dalcy-ui; retrying. " + err : "";
  }, WAIT_MS, ids.next);
  const canvas = $("timeline");
  canvas.addEventListener("click", (e) => {
    if (tg.eat) { // the click a drag, pinch or long press ends with: it neither selects nor closes the Ask menu
      tg.eat = false;
      e.stopPropagation();
      return;
    }
    const r = canvas.getBoundingClientRect();
    const x = e.clientX - r.left, y = e.clientY - r.top;
    if (!tl.view) return;
    tl.selClip = y < RULER + lane() ? tl.selClip : clipAt(x, y);
    tl.st = { ...tl.st, speed: 0, playhead: Math.min(Math.max(T.frameAt(tl.view, x), 0), Math.max(frames() - 1, 0)) };
    update();
  });
  canvas.addEventListener("wheel", (e) => {
    if (!tl.view) return;
    e.preventDefault();
    const r = canvas.getBoundingClientRect();
    if (e.ctrlKey || e.metaKey) zoomBy(e.deltaY < 0 ? 1.25 : 0.8, T.frameAt(tl.view, e.clientX - r.left));
    else {
      const d = Math.abs(e.deltaX) > Math.abs(e.deltaY) ? e.deltaX : e.deltaY;
      tl.view = T.clampView({ ...tl.view, start: tl.view.start + d / tl.view.ppf }, frames());
      draw();
    }
  }, { passive: false });
  startTouch(canvas);
  window.addEventListener("resize", draw);
  events.addEventListener("project", (e) => showProject(JSON.parse(e.data)));
  events.addEventListener("open", () => { tl.online = true; loadProject(); });
  events.addEventListener("error", () => { tl.online = false; controls(); });
  tl.online = events.readyState === 1;
  renew().catch(() => {});
  requestAnimationFrame(tick);
}

if (typeof module === "object") module.exports = { T };
else start();
