"use strict";

// Rendered previews and the job activity. Only the latest request for the live revision can supply the picture.
const V = {};
V.draftFrame = (job, t, fps) => Math.min(Math.max(job.from + Math.floor(t * fps + 1e-6), job.from), job.to - 1);
V.previewWarnings = (picture, c) => {
  if (!picture || !c) return [];
  const warnings = [];
  if (picture.revision !== c.revision) warnings.push("Preview is out of date.");
  // A growing clip says what is ready in its status.
  if (picture.kind === "draft" && !picture.clip && (picture.from > 0 || picture.to < c.frames)) {
    warnings.push("Preview covers " + T.timecode(picture.from, c.fps) + "–" + T.timecode(picture.to, c.fps) + " only.");
  }
  return warnings;
};

// jobName says what a job makes, in program time.
V.jobName = (j, fps) => {
  const tc = (f) => T.timecode(f, j.fps || fps);
  if (j.kind === "sheet") return "Sheet " + j.name;
  if (j.kind === "final") return "Video " + tc(j.to);
  if (j.kind === "draft") {
    const frames = j.to - j.from;
    return "Draft " + tc(j.from) + "–" + tc(j.to) + " · Total duration " + tc(frames) +
      " · " + frames.toLocaleString("en-US") + " total frames";
  }
  if (j.kind === "still") return "Still " + tc(j.from);
  return j.kind;
};

// finalState is Render video's state from the session's newest render r and newest done render f: busy while r
// waits or runs, the failure of an r that did not finish, and whether f is of another revision than rev.
V.finalState = (r, f, rev) => {
  const busy = !!r && (r.state === "waiting" || r.state === "running");
  return { busy, failed: r && !busy && r.state !== "done" ? V.jobState(r, 0) : "", older: !!f && f.revision !== rev };
};

// jobState is the strip's text for a job; elapsed is the job's running time in seconds.
V.jobState = (j, elapsed) => ({
  waiting: "waiting for the job before it",
  running: j.kind === "draft" ? "running (" + elapsed.toFixed(1) + " s elapsed)" : "running " + elapsed.toFixed(1) + " s",
  done: "done in " + j.elapsed_s.toFixed(1) + " s", failed: "failed: " + j.error,
  superseded: "superseded by a newer request", stopped: "stopped: " + j.error,
}[j.state] || j.state);

// V.effects describes a layer op's effects: each effect's name and settings, such as "color (contrast 1.2)". A
// setting that holds more settings, such as a mask, reads as its name.
V.effects = (op) => (op?.effects || []).flatMap((e) => Object.entries(e)).map(([name, v]) => name +
  (v && typeof v === "object" ? " (" + Object.entries(v).map(([k, x]) => k + (x && typeof x === "object" ? "" :
    " " + x)).join(", ") + ")" : v === true || v == null ? "" : " " + v)).join(", ");

// V.applied names each step of a checked project in program time, oldest first. ops are the project file's ops at
// the same revision, or none; a step uses the op of its index only when both name the same op.
V.applied = (c, ops) => (c.steps || []).map((s) => {
  const op = ops?.[s.index]?.op === s.op ? ops[s.index] : null, tc = (f) => T.timecode(f, c.fps);
  const range = tc(s.from_frame) + "–" + tc(s.to_frame), effects = V.effects(op), id = s.id || op?.id;
  const shorter = s.frames_before - s.frames_after; // picture frames; a cut of sound after the picture removes none
  if (s.op === "range.cut") return { title: "Cut " + range + " from the project",
    detail: shorter > 0 ? shorter + " picture frames shorter" : "" };
  const name = (s.op === "layer.add" ? "Layer" : s.op) + (id ? " " + id : "");
  return { title: name, detail: name + (effects ? ": " + effects : "") + " · Applied to " + range };
});

V.mergeApplied = (steps, edits, positions, summaries = [], groups = []) => {
  const entries = edits.map((detail, i) => ({ title: appliedSummary(detail, summaries[i]), detail }));
  const additions = new Map(), grouped = new Set();
  entries.forEach((entry, i) => {
    const media = /^media, ([^:]+): added\b/.exec(entry.detail);
    if (media && Number.isInteger(groups[i])) additions.set(groups[i] + ":" + media[1], i);
  });
  entries.forEach((entry, i) => {
    const clip = /^track \d+, clip \d+: added\b/.test(entry.detail) &&
      /\bmedia ([^,\s]+)/.exec(entry.detail);
    if (!clip || !Number.isInteger(groups[i])) return;
    const source = groups[i] + ":" + clip[1], mediaIndex = additions.get(source);
    if (mediaIndex === undefined) return;
    const mediaEntry = entries[mediaIndex];
    const clipID = /\bid ([^,\s]+)/.exec(entry.detail)?.[1];
    if (!mediaEntry.clipIDs) mediaEntry.clipIDs = [];
    if (clipID) mediaEntry.clipIDs.push(clipID);
    mediaEntry.detail += "; " + entry.detail;
    grouped.add(i);
  });
  for (const entry of entries) {
    if (entry.clipIDs) entry.title += " and " + entry.clipIDs.map((id) => "clip " + id).join(", ");
  }
  const result = [], slots = [];
  let last = 0;
  edits.forEach((_, i) => { last = Math.max(last, Math.min(Math.max(positions[i] ?? steps.length, 0), steps.length));
    slots.push(last); });
  let j = 0;
  for (let i = 0; i <= steps.length; i++) {
    while (j < edits.length && slots[j] === i) {
      if (!grouped.has(j)) result.push({ title: entries[j].title, detail: entries[j].detail });
      j++;
    }
    if (i < steps.length) result.push(steps[i]);
  }
  return result;
};

function appliedSummary(detail, summary) {
  const media = /^media, ([^:]+): added\b/.exec(detail);
  if (media) return "Added media " + media[1];
  const clip = /^track (\d+), clip (\d+): added\b/.exec(detail);
  if (clip) {
    const id = /\bid ([^,\s]+)/.exec(detail)?.[1] || "clip " + clip[2];
    const source = /(?:^|, )media ([^,\s]+)/.exec(detail)?.[1];
    return "Added clip " + id + (source ? " from media " + source : "");
  }
  return summary || detail.split("\n")[0];
}

V.transitions = (c, edits) => (c?.clips || []).flatMap((clip) => {
  if (!clip.transition) return [];
  const match = /^tracks\[(\d+)\]\.clips\[(\d+)\]$/.exec(clip.path || "");
  const prefix = match && `track ${Number(match[1]) + 1}, clip ${Number(match[2]) + 1}, transition`;
  if (prefix && edits.some((entry) => entry.startsWith(prefix + ":") || entry.startsWith(prefix + ","))) return [];
  const name = clip.transition[0].toUpperCase() + clip.transition.slice(1);
  return [{ title: name + " into " + (clip.id || clip.path),
    detail: clip.transition_frames + " frames at " + T.timecode(clip.start_frame, c.fps) }];
});

// vw.preview is the job of the session's newest draft or still request, from the newest job list.
//
// vw.progressive is a Full preview: one clip (clip.js) that grows by a section at a time until the project is rendered,
// whether or not the video plays. sections holds the rendered ones in program order, { from, to, job, blob }, with no
// blob when the page does not hold the file. current is the clip as a job, from frame 0 to the end of the last section.
// all is false after the user stopped it: then it renders only what a seek needs.
const vw = { jobs: [], jobsRev: 0, at: 0, send: null, revision: "", kind: "", requested: 0, preview: null,
  shown: null, previous: null, agentID: null, seenAgent: null, err: "", final: null, render: null, finalSend: null, finalErr: "",
  jobsLive: true, jobsConnection: 0, requestsPaused: false, previewAck: 0, previewChecked: 0, previewRejected: 0,
  progressive: null, coverage: null, resumeFrame: null, coverageNotice: "", seekTarget: null, seek: 0,
  restoreRevision: "",
  cacheCheckedRevision: "", watchedFrame: 0,
  savedSegments: [], manualSegments: [], timelineScrubbing: false,
  coverageLabelKey: "", videoSource: "", playback: null, updatePause: false, clip: null };

// FULL_PREVIEW_BYTES is how much of a Full preview's files the page holds. It drops the sections farthest from the
// position first. When the user comes near one, dalcy-ui reads it from the saved sections, or renders it again if it
// could not be saved.
const FULL_PREVIEW_BYTES = 512 * 1024 * 1024;

function pendingJob(job) { return job?.state === "waiting" || job?.state === "running"; }

function program() {
  const c = check(), job = vw.shown;
  if (!c || !job || c.revision !== vw.revision) return null;
  return job.kind === "still" ? job.from : V.draftFrame(job, $("viewer-video").currentTime, c.fps);
}

function showTime() {
  const frame = program();
  $("point-time").textContent = frame === null ? "this time" : T.timecode(frame, check().fps);
  updatePreviewNavigation(check());
}

function renderedRange(job) {
  return job?.state === "done" && job.files?.video && Number.isInteger(job.from) && Number.isInteger(job.to) &&
    job.to > job.from ? { from: job.from, to: job.to } : null;
}

function rememberRendered(job, c) {
  const range = renderedRange(job);
  if (!range || job.revision && job.revision !== c.revision) return;
  const ranges = vw.coverage.ranges;
  ranges.push(range);
  ranges.sort((a, b) => a.from - b.from);
  for (let i = 1; i < ranges.length;) {
    const previous = ranges[i - 1], current = ranges[i];
    if (current.from <= previous.to) {
      previous.to = Math.max(previous.to, current.to);
      ranges.splice(i, 1);
      continue;
    }
    i++;
  }
}

function updatePreviewNavigation(c) {
  if (!c || c.frames < 1) return;
  if (!vw.coverage || vw.coverage.revision !== c.revision) {
    const projectChanged = !!vw.coverage;
    const invalidated = projectChanged && [...vw.savedSegments, ...vw.manualSegments]
      .some((range) => range.revision !== c.revision);
    vw.coverage = { revision: c.revision, frames: c.frames, fps: c.fps, ranges: [] };
    vw.resumeFrame = null;
    // The position still holds the place watched before the edit; the preview of the edited project opens there.
    vw.watchedFrame = projectChanged ? Number($("preview-position").value) || 0 : 0;
    if (projectChanged) {
      vw.cacheCheckedRevision = "";
      if (vw.restoreRevision !== c.revision) vw.restoreRevision = "";
      vw.savedSegments = [];
      vw.manualSegments = [];
    }
    if (projectChanged) {
      vw.coverageNotice = invalidated ? "Saved sections were cleared because the project changed." : "";
    }
    if (projectChanged) newSeek(null);
    vw.seekTarget = null;
    vw.timelineScrubbing = false;
  }
  if (!vw.shown?.clip) rememberRendered(vw.shown, c);
  if (vw.progressive?.revision === c.revision) {
    for (const section of vw.progressive.sections || []) rememberRendered(section.job, c);
  }

  const rail = $("preview-position"), frame = program();
  rail.max = String(c.frames - 1);
  if (vw.timelineScrubbing) { /* the rail stays where the user drags it */ }
  else if (vw.seekTarget !== null) rail.value = String(vw.seekTarget);
  else if (frame !== null) rail.value = String(Math.max(0, Math.min(c.frames - 1, frame)));
  const p = vw.progressive;
  const shown = vw.revision === c.revision && !vw.shown?.clip ? vw.shown : null;
  const held = p?.revision === c.revision && !p.decodeError ? (p.sections || []).filter((section) => section.blob) : [];
  const available = [...held.map((section) => section.job), shown]
    .filter((job) => job?.revision === c.revision).map(renderedRange).filter(Boolean);
  available.push(...vw.savedSegments.filter((range) => range.revision === c.revision));
  available.push(...vw.manualSegments.filter((range) => range.revision === c.revision));
  const rendering = [];
  if (p?.active && Number.isInteger(p.pendingFrom))
    rendering.push({ from: p.pendingFrom, to: p.pendingTo ?? Math.min(p.pendingFrom + 4 * c.fps, c.frames) });
  else if (pendingJob(vw.preview) && Number.isInteger(vw.preview.from) && Number.isInteger(vw.preview.to))
    rendering.push({ from: vw.preview.from, to: vw.preview.to });
  const boundaries = new Set([0, c.frames]);
  for (const range of [...available, ...rendering, ...vw.coverage.ranges]) {
    boundaries.add(Math.max(0, Math.min(c.frames, range.from)));
    boundaries.add(Math.max(0, Math.min(c.frames, range.to)));
  }
  const points = [...boundaries].sort((a, b) => a - b), colors = {
    available: "#286f3b", rendered: "#9b791e", rendering: "#2874ad", pending: "#d8dce2",
  };
  const statusFor = (f) => available.some((r) => f >= r.from && f < r.to) ? "available" :
    rendering.some((r) => f >= r.from && f < r.to) ? "rendering" :
      vw.coverage.ranges.some((r) => f >= r.from && f < r.to) ? "rendered" : "pending";
  const stops = [];
  for (let i = 0; i < points.length - 1; i++) {
    const from = points[i], to = points[i + 1], color = colors[statusFor((from + to) / 2)];
    stops.push(`${color} ${from * 100 / c.frames}%`, `${color} ${to * 100 / c.frames}%`);
  }
  rail.style.setProperty("--preview-coverage", `linear-gradient(to right, ${stops.join(", ")})`);
  const position = vw.seekTarget !== null && !vw.timelineScrubbing ? vw.seekTarget :
    vw.timelineScrubbing || frame === null ? Number(rail.value) : frame;
  const status = statusFor(position), names = { available: "ready to play", rendered: "rendered before",
    rendering: "rendering now", pending: "not rendered" };
  const total = T.timecode(c.frames, c.fps), at = T.timecode(position, c.fps);
  rail.setAttribute("aria-valuetext", `${at} of ${total}; ${names[status]}`);
  const ranges = [...vw.coverage.ranges, ...available].sort((a, b) => a.from - b.from);
  let covered = 0, end = 0;
  for (const range of ranges) {
    covered += Math.max(0, range.to - Math.max(range.from, end));
    end = Math.max(end, range.to);
  }
  const renderedPercent = Math.min(100, Math.round(covered * 100 / c.frames));
  const notice = vw.coverageNotice;
  const labelKey = `${position}|${renderedPercent}|${notice}`;
  if (vw.timelineScrubbing || labelKey !== vw.coverageLabelKey) {
    // The label under the player says what happens now; this line places the slider and counts what is rendered.
    $("preview-coverage").textContent = `${at} of ${total} · ${renderedPercent}% rendered` + (notice && ` · ${notice}`);
    vw.coverageLabelKey = labelKey;
  }
}

// newSeek starts the one seek that counts, to frame, or to none, and returns its number. Everything that an earlier seek
// still waits for (a section to render, a source to load) no longer moves the picture; the
// renders go on. Code that acts on a seek later than in the same call checks its number against vw.seek.
function newSeek(frame) {
  vw.seekTarget = frame;
  // A new seek replaces one that failed. failProgressive keeps that frame and only then ends the seek.
  if (frame !== null && vw.progressive) vw.progressive.failedSeek = null;
  if (vw.playback) vw.playback.pendingFrame = null;
  return ++vw.seek;
}

function navigatePreview(frame) {
  const c = check();
  if (!c || !Number.isInteger(frame) || frame < 0 || frame >= c.frames || tl.stale || tl.ended ||
      vw.requestsPaused) return;
  if (vw.progressive?.revision === c.revision && (vw.progressive.active || vw.progressive.current)) {
    seekFullPreview(vw.progressive, frame);
    return;
  }
  if (vw.cacheCheckedRevision === c.revision) {
    startFullPreview(c, frame);
    return;
  }
  newSeek(frame);
  vw.watchedFrame = frame;
  previewLive();
}

function show() {
  const c = check(), video = $("viewer-video"), image = $("viewer-still");
  const seq = vw.send.latest();
  const currentRevision = !!c && vw.revision === c.revision;
  const active = currentRevision && seq > 0;
  // The Jobs list holds only the session's recent jobs; vw.preview is the session's newest preview job, in any state.
  const mine = (j) => !!j && j.token === tl.token && j.id === seq && j.kind === vw.kind;
  const retained = currentRevision && !seq && !vw.requestsPaused && vw.previous?.revision === c.revision ?
    vw.previous : null;
  const job = active ? (vw.agentID !== null && vw.preview?.id === vw.agentID ? vw.preview :
    ([vw.preview, ...vw.jobs].find(mine) || null)) : retained;
  vw.shown = job?.state === "done" && (job.files?.video || job.files?.image) ? job : null;
  const progressive = vw.progressive;
  const progressiveCurrent = progressive && progressive.revision === c?.revision ?
    progressive.current : null;
  if (progressiveCurrent) vw.shown = progressiveCurrent.job;
  if (vw.shown) vw.previous = vw.shown;
  const missing = active && !job && (vw.agentID !== null || vw.previewChecked >= seq);
  const rejected = active && !job && vw.previewRejected === seq;
  const updating = !!c && vw.jobsLive && ((active && !missing && !rejected && (!job || pendingJob(job))) || pendingJob(vw.render));
  const picture = progressiveCurrent?.job || vw.shown || ((updating || !vw.jobsLive || missing || rejected) && vw.previous);
  const out = picture?.files || {};
  const videoSource = progressiveCurrent?.url || out.video;
  if (videoSource && video.getAttribute("src") !== videoSource) {
    vw.updatePause = false;
    vw.clip?.close();
    vw.clip = progressive?.clip?.url === videoSource ? progressive.clip : null;
    video.src = videoSource;
  }
  vw.videoSource = videoSource ? videoSourceIdentity(videoSource) : "";
  if (out.image && image.getAttribute("src") !== out.image) image.src = out.image;
  // After an edit the picture of the project before it stays until the new clip has its first section.
  video.hidden = !videoSource && !(progressive && video.getAttribute("src"));
  image.hidden = !out.image;
  if ((video.hidden || updating && !progressiveCurrent) && !video.paused) {
    vw.updatePause = true; // the page pauses here, not the user: playback that waits for a frame goes on there
    video.pause();
  }
  // The overlay takes every click on the video, so it must not cover a Full preview, which plays on while it renders.
  $("viewer-updating").hidden = !updating || !!progressiveCurrent;
  $("result-picture").classList.toggle("updating-empty", updating && !out.video && !out.image);
  const status = progressive ? progressiveStatus(progressive, c) :
    !vw.jobsLive ? "Preview status unavailable." :
    missing ? "Preview job is no longer available." :
    rejected ? "Preview request expired." :
    job ? V.jobName(job, c.fps) + " · " + V.jobState(job, elapsed(job, performance.now())) :
      active ? "Preview pending…" : "Render a preview of the current project.";
  const warnings = V.previewWarnings(picture, c);
  $("viewer-label").textContent = [status, ...warnings, active && vw.err ? vw.err : ""].filter(Boolean).join(" ");
  // The message over the player lets clicks through, so the player's own controls still work.
  const wait = !!progressive && progressive.revision === c?.revision && progressive.active &&
    (!progressive.current || vw.seekTarget !== null || waitingForRender(progressive, c));
  $("viewer-wait").hidden = !wait;
  $("viewer-wait").textContent = wait ? status : "";
  showTime();
  controls();
}

// progressiveStatus says what the preview does now and, where the user can do something about it, what. The label under
// the player shows it, and so does a message over the player while the picture has to wait.
function progressiveStatus(p, c) {
  const fps = Math.max(c?.fps || 1, 1), at = (frame) => T.timecode(frame, fps);
  // end is where what is ready from the watched frame on stops: at a gap, or at the end of the clip.
  const watched = p.current ? watchedFrame(p, c) : 0, gap = p.current ? firstMissing(p, c, watched) : 0;
  const end = gap === null || gap < watched ? c.frames : gap;
  const warning = !p.cacheWarning ? "" : /storage is full/.test(p.cacheWarning) ?
    " · Storage is full (4 GiB): new parts render again after a reload." : " · " + p.cacheWarning;
  if (p.error) return "Rendering failed: " + p.error.replace(/\.$/, "") +
    (p.error.includes("\n") ? "\n" : ". ") + "Press Play to try again." + warning;
  if (p.complete) return "All " + at(c.frames) + " is rendered." + warning;
  if (p.active && !vw.jobsLive) return "Connection lost. Checking whether rendering goes on…" + warning;
  if (p.message) return p.message + warning;
  if (!p.active) return "Rendering stopped. Press Play to render on" +
    (vw.resumeFrame === null ? "." : " from " + at(vw.resumeFrame) + ".") + warning;
  if (!p.current) return "Rendering the first seconds. Play starts as soon as they are ready." + warning;
  if (vw.seekTarget !== null) return "Rendering " + at(vw.seekTarget) + " first. The picture moves there when it is ready." +
    warning;
  if (waitingForRender(p, c)) return "Waiting for " + at(end) + " to render. Playback goes on by itself." +
    warning;
  const now = p.pendingFrom === null ? "" : " · rendering " + at(p.pendingFrom) + "–" + at(p.pendingTo);
  return "Ready to " + at(end) + " of " + at(c.frames) + now + warning;
}

// waitingForRender reports whether playback is at the end of what is rendered and waits for more.
function waitingForRender(p, c) {
  const video = $("viewer-video");
  // A browser stops some frames before the end of what it has, with no data to go on with.
  if (!vw.playback?.requested || !p.current || video.readyState >= 3) return false;
  const frame = Math.floor(video.currentTime * c.fps), gap = firstMissing(p, c, frame);
  return gap !== null && gap >= frame && gap - frame <= c.fps;
}

function clearProgressive() {
  vw.progressive?.fetchController?.abort();
  vw.progressive = null;
  vw.resumeFrame = null;
}

// firstMissing is the first frame from the frame at on, and then from frame 0 on, that no section covers, or null.
function firstMissing(p, c, at = 0) {
  for (let frame of [at, 0]) {
    for (const section of p.sections) if (frame >= section.from && frame < section.to) frame = section.to;
    if (frame < c.frames) return frame;
  }
  return null;
}

// watchedFrame is the frame that the user waits for, or the one on screen in p's clip.
function watchedFrame(p, c) {
  if (vw.seekTarget !== null) return vw.seekTarget;
  if (!p.clip || vw.clip !== p.clip) return 0;
  return Math.max(0, Math.min(Math.floor($("viewer-video").currentTime * c.fps + 1e-6), p.current.job.to - 1));
}

// missingSection is the section to render for a frame that no section covers. It ends where the next section starts. A
// saved section is asked for with its own frames, so that dalcy-ui finds it.
function missingSection(p, c, frame) {
  const step = 4 * Math.max(c.fps, 1), first = step / 2; // a shorter first section starts the video sooner
  const saved = [...vw.savedSegments, ...vw.manualSegments].filter((range) => range.revision === p.revision);
  const lastEnd = (ranges) => Math.max(0, ...ranges.map((range) => range.to).filter((to) => to <= frame));
  const starts = [...p.sections, ...saved].map((range) => range.from), open = lastEnd(p.sections);
  const covering = saved.find((range) => frame >= range.from && frame < range.to && range.from >= open);
  const base = lastEnd([...p.sections, ...saved]) || (frame < first ? 0 : first);
  const from = covering ? covering.from : base + Math.floor((frame - base) / step) * step;
  const to = Math.min(covering ? covering.to : from + (from === 0 ? first : step), from + step, c.frames,
    ...starts.filter((start) => start > from));
  // A saved section longer than a request may be is asked for in parts.
  if (frame < to) return { from, to };
  return { from: frame, to: Math.min(frame + step, c.frames, ...starts.filter((start) => start > frame)) };
}

// nextSection is the section that a Full preview asks for next, or null: the one the user waits for, the two after it
// that playback reaches next, and then the first one after the position that is not rendered.
function nextSection(p, c) {
  const at = watchedFrame(p, c), i = p.sections.findIndex((section) => at >= section.from && at < section.to);
  if (i < 0) return { ...missingSection(p, c, at), now: true };
  const dropped = p.sections.slice(i, i + 3).find((section) => !section.blob);
  if (dropped) return { from: dropped.from, to: dropped.to, now: dropped === p.sections[i] };
  const frame = p.all ? firstMissing(p, c, at) : null;
  return frame === null ? null : missingSection(p, c, frame);
}

// dropFarSections keeps the files that the page holds under FULL_PREVIEW_BYTES.
function dropFarSections(p, c) {
  const at = watchedFrame(p, c), i = p.sections.findIndex((section) => at < section.to);
  const far = p.sections.filter((section, k) => section.blob && (k < i || k > i + 2))
    .sort((a, b) => Math.abs(b.from - at) - Math.abs(a.from - at));
  let size = p.sections.reduce((n, section) => n + (section.blob?.size || 0), 0);
  for (const section of far) {
    if (size <= FULL_PREVIEW_BYTES) return;
    size -= section.blob.size;
    section.blob = null;
  }
}

// growClip gives the player the sections. The clip still grows while the Full preview renders on.
function growClip(p, c) {
  p.clip?.set(p.sections, p.active && p.all && firstMissing(p, c) !== null);
}

// openClip starts the clip of a Full preview that has its first section.
function openClip(p, c) {
  p.clip = C.open(Math.max(c.fps, 1), () => watchedFrame(p, c), () => {
    if (vw.progressive !== p || vw.clip !== p.clip) return;
    if (!settleSeek(p)) updatePreviewNavigation(check());
  }, (err) => {
    if (vw.progressive !== p) return;
    p.decodeError = true;
    p.active = true; // failProgressive ends a Full preview once
    failProgressive(p, err.message || String(err));
  });
}

// settleSeek moves the video to the frame the user waits for, once the player holds its section.
function settleSeek(p) {
  const frame = vw.seekTarget, video = $("viewer-video"), c = check();
  const section = frame === null ? null : p.sections.find(({ from, to }) => frame >= from && frame < to);
  if (!section || !c || vw.clip !== p.clip || video.readyState < 1) return false;
  if (!p.clip.holds(section.from, section.to)) return false;
  vw.seekTarget = null;
  // A hundredth of a frame past its start: the browser cuts the time to whole microseconds, which would show the frame
  // before.
  video.currentTime = (frame + 0.01) / Math.max(c.fps, 1);
  vw.coverageNotice = "";
  if (vw.playback?.requested && video.paused) video.play().catch(playbackRefused);
  show();
  return true;
}

// seekFullPreview moves a Full preview to a frame. The picture stays where it is until the frame's section is here.
function seekFullPreview(p, frame) {
  const c = check();
  newSeek(frame);
  if (settleSeek(p)) {
    followPlayback();
    return;
  }
  if (p.sections.some((section) => section.blob && frame >= section.from && frame < section.to)) p.clip.tend();
  else if (p.error) {
    startFullPreview(c);
    return;
  } else {
    vw.coverageNotice = "";
    requestProgressiveNext(p, true);
  }
  show();
}

// followPlayback keeps the sections around the position in the player.
function followPlayback(seeked = false) {
  const p = vw.progressive;
  if (!p?.current || vw.clip !== p.clip || p.revision !== check()?.revision) return;
  p.clip.tend();
  if (!p.error) requestProgressiveNext(p, seeked);
}

function videoSourceIdentity(source) {
  if (!source) return "";
  try { return new URL(source, document.baseURI).href; }
  catch { return String(source); }
}

function isCurrentVideoError(video) {
  const source = video.currentSrc || video.src;
  return !!source && videoSourceIdentity(source) === vw.videoSource;
}

async function boundedSegment(url, signal) {
  const response = await fetch(url, { cache: "no-store", signal });
  if (!response.ok || !response.body) throw new Error("could not read the rendered segment (HTTP " + response.status + ")");
  const reader = response.body.getReader(), chunks = [];
  let size = 0;
  try {
    while (true) {
      const part = await reader.read();
      if (part.done) break;
      size += part.value.byteLength;
      if (size > 64 * 1024 * 1024) {
        await reader.cancel();
        throw new Error("the segment exceeds the 64 MiB browser limit");
      }
      chunks.push(part.value);
    }
  } catch (err) {
    await reader.cancel().catch(() => {});
    throw err;
  }
  if (size < 1) throw new Error("the rendered segment is empty");
  return new Blob(chunks, { type: "video/mp4" });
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
      const count = jobs.filter((j) => j.state === state && (vw.jobsLive || !pendingJob(j))).length;
      return count ? [count + " " + state] : [];
    }).join(" · ");
    list.replaceChildren(...jobs.map((j) => {
      const li = document.createElement("li");
      li.className = "job " + (!vw.jobsLive && pendingJob(j) ? "" : j.state);
      li.append(document.createElement("span"));
      if (j.state === "running") li.append(Object.assign(document.createElement("span"), { className: "bar" }));
      return li;
    }));
  }
  jobs.forEach((j, i) => {
    const state = !vw.jobsLive && pendingJob(j) ? "status unavailable" : V.jobState(j, elapsed(j, now));
    list.children[i].firstChild.textContent = V.jobName(j, fps) + " · " + state;
  });
}

function elapsed(j, now) { return j.elapsed_s + (j.state === "running" ? (now - vw.at) / 1000 : 0); }

// setJobs takes a job list from GET /api/jobs or a jobs event, unless the page already has a newer one.
function setJobs(list, refresh = false) {
  if (!list || tl.ended || tl.stale || vw.requestsPaused || list.rev < vw.jobsRev || (list.rev === vw.jobsRev && !refresh)) return;
  vw.jobsLive = true;
  [vw.jobs, vw.jobsRev, vw.final, vw.render] = [list.jobs || [], list.rev, list.final || null, list.render || null];
  vw.preview = list.preview || null;
  if (vw.preview?.token === 0 && vw.preview.id < 0 && vw.preview.revision === check()?.revision &&
      vw.preview.id !== vw.seenAgent) {
    vw.agentID = vw.preview.id;
    vw.seenAgent = vw.preview.id;
    vw.revision = vw.preview.revision;
    vw.kind = "draft";
  }
  if (vw.progressive?.active) observeProgressive(vw.preview, vw.progressive);
  else if (vw.progressive && vw.preview?.state === "done" &&
      vw.preview.id === vw.send.latest() && !vw.preview.progressive) clearProgressive();
  vw.at = performance.now();
  showJobs();
  show();
  showFinal();
}

function observeProgressive(job, p) {
  if (!job || !job.progressive || job.revision !== p.revision || job.token !== tl.token ||
      job.id !== p.requestSeq || job.from !== p.pendingFrom) return;
  if (pendingJob(job)) {
    p.message = "";
    return;
  }
  if (job.state === "done") {
    p.message = "";
    if (!job.files?.video) failProgressive(p, "the completed segment has no playable video", false);
    else if (p.handled !== job.id) {
      p.handled = job.id;
      void loadProgressiveSegment(job, p);
    }
    return;
  }
  if (["failed", "superseded", "discarded", "stopped"].includes(job.state)) {
    failProgressive(p, job.error || "the next segment " + job.state, false);
    return;
  }
  p.message = "Rendering status could not be confirmed; retry is paused.";
  show();
}

async function loadProgressiveSegment(job, p) {
  let blob = null;
  const controller = new AbortController();
  p.fetchController = controller;
  try {
    blob = await boundedSegment(job.files.video, controller.signal);
  } catch (err) {
    if (controller.signal.aborted) return;
    if (p.fetchController === controller) p.fetchController = null;
    failProgressive(p, err.message || String(err));
    return;
  }
  if (p.fetchController === controller) p.fetchController = null;
  const c = check();
  if (vw.progressive !== p || !p.active || controller.signal.aborted) return;
  if (p.revision !== c?.revision) {
    failProgressive(p, "the project changed while the segment was loading");
    return;
  }
  if (job.cache_warning) p.cacheWarning = job.cache_warning;
  else {
    const ranges = job.cache_mode === "manual" ? vw.manualSegments : vw.savedSegments;
    ranges.splice(0, ranges.length, ...ranges.filter((range) => range.from !== job.from || range.to !== job.to));
    ranges.push({ from: job.from, to: job.to, size: 0,
      mode: job.cache_mode === "manual" ? "manual" : "full", revision: job.revision });
    ranges.sort((a, b) => a.from - b.from);
  }
  p.pendingFrom = null;
  p.seriesTo = job.to;
  p.sections = [...p.sections.filter((section) => section.from !== job.from), { from: job.from, to: job.to, job, blob }]
    .sort((a, b) => a.from - b.from);
  if (!p.clip) openClip(p, c);
  p.current = { url: p.clip.url, job: { ...job, clip: true, from: 0, to: p.sections.at(-1).to,
    files: { video: p.clip.url } } };
  p.message = "";
  dropFarSections(p, c);
  growClip(p, c);
  show();
  requestProgressiveNext(p);
}

// requestProgressiveNext asks for the section that a Full preview needs next. urgent also replaces a running request
// when the user waits for another section.
function requestProgressiveNext(p, urgent = false) {
  if (vw.progressive !== p || p.pendingFrom !== null && !urgent) return;
  const c = check();
  if (!c || c.revision !== p.revision || tl.stale || tl.ended || vw.requestsPaused) {
    failProgressive(p, "the project changed or the page ended");
    return;
  }
  const next = nextSection(p, c);
  if (p.pendingFrom !== null) {
    const at = watchedFrame(p, c);
    if (!next?.now || next.from === p.pendingFrom || at >= p.pendingFrom && at < p.pendingTo) return;
    p.fetchController?.abort();
    p.fetchController = null;
  }
  if (next) {
    p.active = true;
    requestProgressiveSection(p, next);
    return;
  }
  if (!p.active) return;
  p.active = false;
  p.complete = firstMissing(p, c) === null;
  vw.resumeFrame = p.complete ? null : firstMissing(p, c);
  p.message = "";
  growClip(p, c);
  show();
}

// sectionAfter is the section that a Full preview asks for after section, or null when it needs no render. dalcy-ui
// renders it beside section while the machine has room, so that the clip still grows in order.
function sectionAfter(p, c, section) {
  if (!p.all || section.to >= c.frames) return null;
  const sections = [...p.sections.filter((s) => s.from !== section.from), section].sort((a, b) => a.from - b.from);
  if (sections.some((s) => section.to >= s.from && section.to < s.to)) return null;
  const next = missingSection({ ...p, sections }, c, section.to);
  const saved = [...vw.savedSegments, ...vw.manualSegments]
    .some((range) => range.revision === p.revision && range.from === next.from);
  return saved ? null : next;
}

// requestProgressiveSection asks for a section. dalcy-ui continues its series only from the last section it rendered
// (p.seriesTo), so any other section, and any request that replaces an unfinished one, starts a new series.
function requestProgressiveSection(p, { from, to, now }) {
  const c = check(), seriesStart = p.seriesTo !== from && !(from === 0 && p.seriesTo === undefined);
  p.seriesTo = null;
  p.pendingFrom = from;
  p.pendingTo = to;
  const saved = [...vw.savedSegments, ...vw.manualSegments]
    .some((range) => range.revision === p.revision && range.from === from);
  const usual = Math.min(from + 4 * Math.max(c.fps, 1), c.frames);
  const frames = !saved && to === usual ? 0 : to - from; // dalcy-ui takes 0 as the usual length
  // Nothing renders beside the section that the user waits for, nor once sections can no longer be saved.
  p.ahead = now || p.cacheWarning ? null : sectionAfter(p, c, { from, to });
  requestPreview("draft", from, true, seriesStart, frames);
}

// playbackRefused records that the browser did not start the video, unless a later source replaced this one.
function playbackRefused(err) {
  if (err?.name === "NotAllowedError" && vw.playback) vw.playback.requested = false;
}

// togglePlayback pauses or plays the preview. A pause also holds while playback waits for a section. Play also renders on
// after Stop, and tries again after an error.
function togglePlayback() {
  const c = check(), video = $("viewer-video");
  if (vw.playback?.requested) {
    vw.playback.requested = false;
    vw.playback.pendingFrame = null;
    video.pause();
    show();
    return;
  }
  if (!c || tl.stale || tl.ended || vw.requestsPaused) return;
  const p = vw.progressive, checked = vw.cacheCheckedRevision === c.revision;
  vw.playback = { requested: true, revision: c.revision, pendingFrame: null };
  if (!p || p.revision !== c.revision || p.error || !p.active && !p.current) {
    const at = vw.seekTarget ?? (p?.error && p.revision === c.revision ? p.failedSeek : null) ?? vw.watchedFrame;
    if (checked) startFullPreview(c, p?.error && p.current && p.revision === c.revision ? null : at);
    else previewLive();
    // The pause of a video whose source changes does not end playback that waits for a frame.
    vw.updatePause = true;
    vw.playback = { requested: true, revision: c.revision, pendingFrame: at };
  } else {
    if (!p.active && !p.complete) resumeFullPreview(p, c);
    if (!p.current && vw.seekTarget === null) newSeek(0); // nothing to play yet
    if (vw.seekTarget !== null) vw.playback.pendingFrame = vw.seekTarget; // playback starts there, once it is here
    else if (video.ended && !p.complete) {
      // A clip that ends at the program's end has its gaps before that.
      seekFullPreview(p, p.current.job.to < c.frames ? p.current.job.to : firstMissing(p, c) ?? 0);
      vw.playback.pendingFrame = vw.seekTarget;
    } else video.play().catch(playbackRefused);
  }
  show();
}

// resumeFullPreview renders on after Stop.
function resumeFullPreview(p, c) {
  p.all = true;
  vw.resumeFrame = null;
  vw.coverageNotice = "";
  p.message = "";
  requestProgressiveNext(p);
  growClip(p, c);
}

function cancelProgressiveRequest(revision) {
  // A newer page token already cancels its predecessor server-side; ended sessions cancel their job context.
  if (tl.stale || tl.ended || !tl.token) return Promise.resolve();
  return post("/api/view", { cancel: true, seq: ids.next(), revision });
}

function failProgressive(p, message, cancelServer = true) {
  if (vw.progressive !== p || !p.active) return;
  const c = check();
  vw.resumeFrame = c?.revision === p.revision ? firstMissing(p, c) : null;
  p.active = false;
  p.fetchController?.abort();
  p.fetchController = null;
  p.failedSeek = vw.seekTarget; // Play tries that frame again
  newSeek(null);
  // A video that plays goes on to the end of the clip.
  if (vw.playback?.revision === p.revision && (!p.current || $("viewer-video").paused)) vw.playback.requested = false;
  p.error = String(message);
  p.pendingFrom = null;
  if (c) growClip(p, c);
  if (cancelServer) void cancelProgressiveRequest(p.revision).catch(() => {});
  show();
}

function reconcileProgressiveSnapshot(list, ack) {
  const p = vw.progressive;
  if (!p?.active || !p.requestSeq || p.requestSeq !== vw.send.latest() || p.token !== tl.token ||
      !vw.jobsLive || p.revision !== check()?.revision || ack < p.requestSeq || vw.previewAck < p.requestSeq ||
      !Number.isSafeInteger(list?.rev) || list.rev < vw.jobsRev) return;
  if (p.pendingFrom === null) return; // the requested section is already loaded; a paused preview asks for no other
  const job = list?.preview;
  if (job?.id === p.requestSeq && job.token === p.token && job.kind === "draft" && job.revision === p.revision &&
      job.progressive && job.from === p.pendingFrom) {
    if (pendingJob(job)) {
      p.message = "";
      return;
    }
    observeProgressive(job, p);
    return;
  }
  // A successful, post-ack snapshot is authoritative. Do not cancel here: a different
  // preview may now own the session's current job.
  failProgressive(p, "the server no longer lists this segment; press Play to retry", false);
}

// renderFinal asks dalcy-ui for a final render of the whole program (Render video).
function renderFinal() {
  const c = check();
  if (c && !tl.stale && !tl.ended && !vw.requestsPaused) {
    vw.finalSend(JSON.stringify({ kind: "final", revision: c.revision, frame: 0 }));
  }
  showFinal();
}

// showFinal shows Render video's state from the session's newest render, whichever page asked for it, and the newest
// done render as a link that saves it, with its own length, marked older when the project changed since.
function showFinal() {
  const c = check(), f = vw.final, st = V.finalState(vw.jobsLive ? vw.render : null, f, c ? c.revision : "");
  controls(); // Render video waits while the session renders
  $("final-state").textContent = vw.finalErr || [st.busy ? "Rendering the video…" : st.failed,
    f ? (st.older ? "Older render, from before the last change: " : "Ready: ") + size(f.size) + ", " +
      length(f.length_s) : ""].filter(Boolean).join(" · ");
  const a = $("final-save");
  a.hidden = !f;
  if (f) [a.href, a.download] = [f.files.video, f.name];
  if (typeof yt === "object" && yt.final !== (f ? f.files.video : "")) { // Upload sends the newest render
    yt.final = f ? f.files.video : "";
    loadYouTube();
  }
}

async function loadJobs() {
  if (vw.requestsPaused || tl.ended) return;
  const connection = vw.jobsConnection, ack = vw.previewAck;
  try {
    const [r, list] = await timed(async (signal) => {
      const r = await fetch("/api/jobs", { cache: "no-store", signal });
      return [r, r.ok ? await r.json() : null];
    });
    if (connection !== vw.jobsConnection || tl.ended || tl.stale || !r.ok || !projectResponse(r)) return;
    const currentSnapshot = Number.isSafeInteger(list?.rev) && list.rev >= vw.jobsRev;
    if (currentSnapshot) {
      vw.previewChecked = Math.max(vw.previewChecked, ack);
      setJobs(list, true);
      reconcileProgressiveSnapshot(list, ack);
    } else show();
  } catch {
    // The next refresh can reconcile the jobs once the connection recovers.
  }
}

async function loadProgressiveCache() {
  const c = check();
  if (!c || tl.ended || tl.stale || vw.requestsPaused) return false;
  const revision = c.revision;
  const projectVersion = tl.projectVersion;
  try {
    const [response, listing] = await timed(async (signal) => {
      const r = await fetch("/api/progressive-cache", { cache: "no-store", signal });
      if (!r.ok) throw new Error("saved preview range check failed");
      return [r, await r.json()];
    });
    if (!response.ok || !projectResponse(response) || check()?.revision !== revision || listing?.revision !== revision) {
      return false;
    }
    // The first project response can establish identity after previewLive starts. Once any response has established
    // identity, projectResponse rejects a response from a different project and marks this page stale.
    if (projectVersion && tl.projectVersion !== projectVersion) return false;
    if (!tl.projectVersion || response.headers.get("X-Dalcy-Project") !== tl.projectVersion) return false;
    const validSegments = (listing.segments || []).filter((range) => Number.isInteger(range.from) &&
      Number.isInteger(range.to) && range.from >= 0 && range.to > range.from && range.to <= c.frames &&
      Number.isSafeInteger(range.size) && range.size > 0 && (range.mode === "full" || range.mode === "manual"))
      .map((range) => ({ ...range, revision }));
    updatePreviewNavigation(c);
    vw.savedSegments = validSegments.filter((range) => range.mode === "full");
    vw.manualSegments = validSegments.filter((range) => range.mode === "manual");
    vw.cacheCheckedRevision = revision;
    show();
    return true;
  } catch {
    if (tl.projectVersion !== projectVersion || check()?.revision !== revision) return false;
    vw.savedSegments = [];
    vw.manualSegments = [];
    vw.cacheCheckedRevision = "";
    vw.coverageNotice = "Saved preview sections could not be checked.";
    show();
    return false;
  }
}

function loseJobStatus() {
  vw.jobsConnection++;
  vw.jobsLive = false;
  showJobs();
  show();
  showFinal();
}

function stopViewerRequests() {
  vw.requestsPaused = true;
  if (vw.progressive?.active) {
    vw.progressive.active = false;
    void cancelProgressiveRequest(vw.progressive.revision).catch(() => {});
  }
  clearProgressive();
  if (!vw.shown) vw.revision = "";
  vw.send.reset();
  vw.finalSend.reset();
  loseJobStatus();
}

// viewerSender is the one queue of preview requests; set gets the reason the latest one has not reached dalcy-ui.
function acknowledgeViewerRequest(request, seq, response) {
  if (response.status === 409) vw.previewRejected = seq;
  if (response.status !== 204) return false;
  if (request.progressive && vw.progressive?.requestSeq === seq) vw.progressive.token = tl.token;
  vw.previewAck = seq;
  void loadJobs();
  return true;
}

function viewerSender(set, preview = false) {
  const send = T.sender(async (body, seq, signal) => {
    if (tl.stale || tl.ended || vw.requestsPaused) return;
    const version = tl.projectVersion, request = JSON.parse(body);
    const response = await post("/api/view", { ...request, seq }, signal);
    signal.throwIfAborted();
    if (request.progressive && response.status !== 204 && vw.progressive?.requestSeq === seq) {
      if (response.status === 409) loadProject();
      failProgressive(vw.progressive, "the server rejected a preview segment (HTTP " + response.status + ")");
      return;
    }
    await answer(response);
    if (!preview || signal.aborted || tl.stale || tl.ended || vw.requestsPaused ||
        version !== tl.projectVersion || request.revision !== check()?.revision || seq !== vw.send.latest()) return;
    acknowledgeViewerRequest(request, seq, response);
  }, 250, setTimeout, clearTimeout, (err, seq) => {
    if (err && seq !== send.latest()) return; // a newer request replaced this one and is posted next
    if (err && preview && vw.progressive?.active && vw.progressive.requestSeq === vw.send.latest()) {
      failProgressive(vw.progressive, "the segment request failed: " + String(err).slice(0, 400));
    } else set(err ? "the request did not reach dalcy-ui; retrying. " + err : "");
  },
  WAIT_MS, ids.next);
  return send;
}

function requestPreview(kind, frame, progressive = false, seriesStart = false, segmentFrames = 0) {
  const c = check();
  if (!c || c.frames < 1 || tl.stale || tl.ended || vw.requestsPaused) return;
  if (!progressive && vw.progressive) {
    if (vw.progressive.active) stopFullPreview();
    clearProgressive();
  }
  vw.revision = c.revision;
  vw.agentID = null;
  vw.kind = kind;
  vw.requested = frame;
  vw.err = "";
  const request = { kind, revision: c.revision, frame };
  if (progressive) Object.assign(request, { progressive: true, reuse_saved: true });
  if (progressive && segmentFrames > 0) request.segment_frames = segmentFrames;
  if (progressive && vw.progressive?.ahead) request.ahead = vw.progressive.ahead;
  if (seriesStart) request.seriesStart = true;
  // The page sends preview sections one at a time, so each is posted at once. The first one waits, since more edits may
  // follow.
  vw.send(JSON.stringify(request), true, progressive && !!vw.progressive?.current);
  if (progressive && vw.progressive) vw.progressive.requestSeq = vw.send.latest();
  show();
}

// startFullPreview starts the preview: one video that grows from the frame at until the whole project is rendered. It
// does not start playback. Without at, a preview that failed starts again where the user watched.
function startFullPreview(c, at = null) {
  if (!c || check()?.revision !== c.revision || tl.stale || tl.ended || vw.requestsPaused || vw.progressive?.active) return;
  if (!C.source()) {
    vw.coverageNotice = "This browser cannot play the preview; use a current Chrome, Edge, Firefox or Safari.";
    show();
    return;
  }
  // After an error the sections are asked for again, since the project's files may have changed. The position stays.
  const old = vw.progressive;
  const watched = at ?? vw.seekTarget ?? (old?.error && old.current && old.revision === c.revision ?
    old.failedSeek ?? watchedFrame(old, c) : 0);
  const video = $("viewer-video");
  video.pause();
  if (!old || old.revision === c.revision) {
    video.removeAttribute("src");
    video.load?.();
    vw.videoSource = "";
    vw.clip?.close();
    vw.clip = null;
  }
  vw.resumeFrame = null;
  vw.coverage?.ranges.splice(0);
  vw.previous = null;
  vw.shown = null;
  vw.coverageNotice = "";
  // Playback that was asked for starts once its frame is here, so frame 0 is a frame to wait for too.
  newSeek(vw.playback?.requested ? watched : watched || null);
  const p = vw.progressive = { active: true, all: true, revision: c.revision, token: tl.token, sections: [], clip: null,
    current: null, pendingFrom: null, pendingTo: null, requestSeq: 0, handled: 0, message: "", error: "",
    complete: false, cacheWarning: "", ahead: null };
  requestProgressiveNext(p);
}

function stopFullPreview() {
  const p = vw.progressive, hadPlayback = vw.playback?.requested === true;
  if (vw.playback && !(p?.active && p.current)) { // the clip plays on: Stop ends the rendering
    vw.playback.requested = false;
    vw.playback.pendingFrame = null;
    if (vw.shown?.clip) $("viewer-video").pause();
  }
  if (!p?.active) {
    if (hadPlayback) {
      vw.coverageNotice = "Playback stopped.";
      show();
    }
    return;
  }
  const c = check();
  vw.resumeFrame = c ? firstMissing(p, c) : null;
  vw.coverageNotice = "";
  p.active = p.all = false;
  p.fetchController?.abort();
  p.fetchController = null;
  p.message = "Stopping…";
  p.pendingFrom = null;
  if (c) growClip(p, c);
  show();
  void cancelProgressiveRequest(p.revision).then(answer).then(() => {
    if (vw.progressive !== p) return;
    if (p.active) return; // it went on since
    p.message = ""; // the status says where it stopped
    show();
    void loadJobs();
  }).catch((err) => {
    if (vw.progressive !== p) return;
    p.error = "stop request failed: " + String(err).slice(0, 300);
    show();
  });
}

// previewLive checks saved ranges before requesting the section at the watched place, the start for a project just
// opened, and starts the preview there.
function previewLive() {
  const c = check();
  if (!c || vw.revision === c.revision || vw.restoreRevision === c.revision || tl.stale || tl.ended ||
      !tl.online || tl.link === "failed") return false;
  const revision = c.revision;
  const projectVersion = tl.projectVersion;
  vw.restoreRevision = revision;
  vw.coverageNotice = "Checking for saved preview sections before rendering.";
  show();
  void (async () => {
    let loaded = await loadProgressiveCache();
    const activeProjectVersion = projectVersion || tl.projectVersion;
    const moved = () => vw.restoreRevision !== revision || tl.projectVersion !== activeProjectVersion ||
      check()?.revision !== revision || tl.stale || tl.ended || vw.requestsPaused || vw.revision === revision;
    if (moved()) return;
    if (!loaded) {
      vw.coverageNotice = "Saved sections could not be checked. Retrying once before any render.";
      show();
      await new Promise((resolve) => setTimeout(resolve, 250));
      if (moved()) return;
      loaded = await loadProgressiveCache();
    }
    if (moved() || !tl.online || tl.link === "failed") return;
    if (!loaded) {
      vw.restoreRevision = "";
      vw.coverageNotice = "Saved sections could not be checked after retry. Press Play to try again.";
      show();
      return;
    }
    const playing = vw.playback?.requested && vw.playback.revision === revision;
    startFullPreview(c, Math.max(0, Math.min(vw.seekTarget ?? vw.watchedFrame, c.frames - 1)));
    if (playing) Object.assign(vw.playback, { pendingFrame: vw.seekTarget ?? 0 });
  })();
  return true;
}

function showApplied() {
  const c = check(), items = c ? V.mergeApplied(V.applied(c, tl.project.ops), tl.project.applied || [],
    tl.project.applied_ops || [], tl.project.applied_summaries || [], tl.project.applied_groups || []) : [];
  items.push(...V.transitions(c, tl.project.applied || []));
  const rows = typeof editRows === "function" ? editRows(items) : items;
  $("applied-count").textContent = rows.length ? "(" + rows.length + ")" : "";
  const unreadable = tl.project.applied_error;
  $("applied-empty").textContent = unreadable || "No changes are applied yet.";
  $("applied-empty").hidden = rows.length > 0 && !unreadable;
  $("applied-list").replaceChildren(...rows.map(({ title, detail, edit }) => {
    const li = document.createElement("li");
    const disclosure = document.createElement("details"), summary = document.createElement("summary");
    const chars = Array.from(title);
    const label = document.createElement("span");
    label.className = "applied-summary";
    label.textContent = chars.length > 80 ? chars.slice(0, 79).join("") + "…" : title;
    summary.append(label);
    disclosure.append(summary, Object.assign(document.createElement("span"), { className: "facts-line", textContent: detail }));
    li.append(disclosure);
    if (edit) editControls(li, edit, title);
    return li;
  }));
  if (typeof editRows === "function") controls();
}

function startViewer() {
  if (globalThis.matchMedia?.("(max-width: 760px)").matches) $("applied").open = false; // a phone opens it when asked
  document.addEventListener("project", showApplied);
  if (check()) showApplied();
  vw.send = viewerSender((e) => { vw.err = e; show(); }, true);
  vw.finalSend = viewerSender((e) => { vw.finalErr = e; showFinal(); });
  const video = $("viewer-video");
  video.disableRemotePlayback = true; // Safari on an iPhone plays a growing clip only like this
  video.addEventListener("error", () => {
    if (!isCurrentVideoError(video)) return;
    if (vw.progressive?.active) {
      if (!vw.progressive.current || vw.videoSource !== vw.progressive.current.url) return;
      vw.progressive.decodeError = true;
      failProgressive(vw.progressive, "the browser could not decode a preview segment");
    }
    else if (vw.shown?.kind === "draft") requestPreview("still", vw.requested);
  });
  video.addEventListener("loadedmetadata", () => {
    if (vw.shown?.clip && vw.progressive?.current) settleSeek(vw.progressive);
  });
  const rail = $("preview-position");
  rail.addEventListener("pointerdown", () => { vw.timelineScrubbing = true; });
  rail.addEventListener("input", () => { vw.timelineScrubbing = true; updatePreviewNavigation(check()); });
  rail.addEventListener("change", () => {
    vw.timelineScrubbing = false;
    navigatePreview(Number(rail.value));
  });
  video.addEventListener("ended", () => { // the clip ends after its last section, or where the user stopped it
    if (vw.playback) vw.playback.requested = false;
    controls();
  });
  video.addEventListener("seeking", () => {
    if (!vw.shown?.clip) return;
    if (vw.progressive) vw.progressive.failedSeek = null;
    if (vw.seekTarget !== null) newSeek(null); // the user moved on in the player's own bar
    followPlayback(true);
  });
  video.addEventListener("play", () => {
    const revision = check()?.revision;
    if (!revision) return;
    if (!vw.playback?.requested || vw.playback.revision !== revision)
      vw.playback = { requested: true, revision, pendingFrame: null };
    controls();
  });
  video.addEventListener("pause", () => {
    const resumes = vw.updatePause && vw.playback?.pendingFrame !== null;
    vw.updatePause = false;
    if (!resumes && !video.ended && vw.playback) Object.assign(vw.playback, { requested: false, pendingFrame: null });
    controls();
  });
  video.addEventListener("timeupdate", () => { showTime(); followPlayback(); });
  for (const type of ["waiting", "playing"]) video.addEventListener(type, () => { if (vw.progressive) show(); });
  document.addEventListener("project", () => {
    if (vw.playback?.revision !== check()?.revision) vw.playback = null;
    if (vw.progressive?.active && vw.progressive.revision !== check()?.revision) {
      failProgressive(vw.progressive, "the project changed");
      video.pause();
    }
    if (!previewLive()) show();
    showFinal();
  });
  events.addEventListener("open", previewLive); // a project may arrive before the event stream opens
  events.addEventListener("jobs", (e) => setJobs(JSON.parse(e.data), !vw.jobsLive));
  events.addEventListener("open", loadJobs);
  events.addEventListener("error", loseJobStatus);
  let checking = false;
  setInterval(() => {
    if (checking || !tl.online || tl.stale || tl.ended) return;
    checking = true;
    const jobs = !vw.jobsLive || vw.previewAck > vw.previewChecked || vw.jobs.some(pendingJob) ||
      pendingJob(vw.preview) || pendingJob(vw.render);
    Promise.all([loadProject().catch(() => {}), jobs && loadJobs()]).finally(() => { checking = false; });
  }, 2000);
  setInterval(() => { if (vw.jobsLive && vw.jobs.some((j) => j.state === "running")) { showJobs(true); show(); } }, 500);
  loadJobs();
  previewLive();
}

if (typeof module === "object") module.exports = { V };
else startViewer();
