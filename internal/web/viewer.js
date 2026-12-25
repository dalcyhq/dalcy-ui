"use strict";

// Rendered previews and the job activity. Only the latest request for the live revision can supply the picture.
const V = {};
V.draftFrame = (job, t, fps) => Math.min(Math.max(job.from + Math.floor(t * fps + 1e-6), job.from), job.to - 1);
V.previewWarnings = (picture, c) => {
  if (!picture || !c) return [];
  const warnings = [];
  if (picture.revision !== c.revision) warnings.push("Preview is out of date.");
  if (picture.kind === "draft" && (picture.from > 0 || picture.to < c.frames)) {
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

// nextSection is the next section to prepare from the frame cursor on: the first frames that no range covers, at most
// four seconds. It starts over at frame 0 once, since the preview may have opened past sections that are not ready, and
// returns null when every frame is covered.
V.nextSection = (ranges, cursor, wrapped, frames, fps) => {
  for (;;) {
    const covering = ranges.filter((range) => cursor >= range.from && cursor < range.to);
    if (covering.length) cursor = Math.max(...covering.map((range) => range.to));
    else if (cursor < frames) break;
    else if (wrapped) return null;
    else [cursor, wrapped] = [0, true];
  }
  const nextReady = Math.min(frames, ...ranges.filter((range) => range.from > cursor).map((range) => range.from));
  return { from: cursor, to: Math.min(cursor + 4 * Math.max(fps, 1), nextReady), wrapped };
};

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
  cacheCheckedRevision: "", fullPreviewRequested: false, requestRange: null, watchedFrame: 0,
  savedSegments: [], manualSegments: [], transientSegments: [], selectedTransient: null,
  requestContinuation: false, timelineScrubbing: false, backgroundPreview: null,
  backgroundSeenSeq: 0, backgroundBlockedRevision: "",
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
      stopBackgroundPreview("Automatic preview stopped because the project changed.");
      vw.backgroundPreview = null;
      vw.backgroundSeenSeq = 0;
      vw.backgroundBlockedRevision = "";
      vw.transientSegments = [];
      vw.selectedTransient = null;
      vw.cacheCheckedRevision = "";
      if (vw.restoreRevision !== c.revision) {
        vw.restoreRevision = "";
        vw.fullPreviewRequested = false;
      }
      vw.savedSegments = [];
      vw.manualSegments = [];
    }
    if (projectChanged) {
      vw.coverageNotice = invalidated ? "Saved sections were cleared because the project changed." : "";
    }
    vw.requestRange = null;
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
  available.push(...vw.transientSegments.filter((range) => range.revision === c.revision));
  const rendering = [];
  if (p?.active && Number.isInteger(p.pendingFrom))
    rendering.push({ from: p.pendingFrom, to: p.pendingTo ?? Math.min(p.pendingFrom + 4 * c.fps, c.frames) });
  else if (pendingJob(vw.preview) && Number.isInteger(vw.preview.from) && Number.isInteger(vw.preview.to))
    rendering.push({ from: vw.preview.from, to: vw.preview.to });
  else if (vw.send.latest() > vw.previewAck && vw.revision === c.revision && vw.kind === "draft" && !p?.active) {
    const from = vw.requestRange?.from ?? (vw.requestContinuation ? vw.requested : Math.max(vw.requested - c.fps, 0));
    const to = vw.requestRange?.to ?? Math.min(vw.requested + 4 * c.fps, c.frames);
    rendering.push({ from, to });
  }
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
  const status = statusFor(position), names = { available: "ready to play", rendered: "rendered earlier; prepare again",
    rendering: "rendering now", pending: "not rendered in this input snapshot" };
  const total = T.timecode(c.frames, c.fps), at = T.timecode(position, c.fps);
  rail.setAttribute("aria-valuetext", `${at} of ${total}; ${names[status]}`);
  const ranges = [...vw.coverage.ranges, ...available].sort((a, b) => a.from - b.from);
  let covered = 0, end = 0;
  for (const range of ranges) {
    covered += Math.max(0, range.to - Math.max(range.from, end));
    end = Math.max(end, range.to);
  }
  const renderedPercent = Math.min(100, Math.round(covered * 100 / c.frames));
  const readyRanges = available.slice().sort((a, b) => a.from - b.from || a.to - b.to);
  let readyEnd = position;
  for (const range of readyRanges) {
    if (range.from <= readyEnd && range.to > readyEnd) readyEnd = range.to;
  }
  const readyText = T.timecode(Math.max(0, readyEnd - position), c.fps);
  const notice = vw.coverageNotice || (vw.backgroundPreview?.message || (vw.resumeFrame !== null ?
    `Full preview can resume at ${T.timecode(vw.resumeFrame, c.fps)}.` : ""));
  const labelKey = `${position}|${readyText}|${status}|${renderedPercent}|${notice}`;
  if (vw.timelineScrubbing || labelKey !== vw.coverageLabelKey) {
    $("preview-coverage").textContent = `${at} of ${total}: ${names[status]}. Ready-to-play from here: ${readyText}. ` +
    `${renderedPercent}% rendered. ` +
    `Green sections are ready; gold sections need a fresh preview. Gray sections are not rendered in this input snapshot. ${notice}`;
    vw.coverageLabelKey = labelKey;
  }
}

// newSeek starts the one seek that counts, to frame, or to none, and returns its number. Everything that an earlier seek
// still waits for (a section to render, a source to load, a background section to show) no longer moves the picture; the
// renders go on. Code that acts on a seek later than in the same call checks its number against vw.seek.
function newSeek(frame) {
  vw.seekTarget = frame;
  if (vw.backgroundPreview) vw.backgroundPreview.promoteFrame = null;
  if (vw.playback) vw.playback.pendingFrame = null;
  return ++vw.seek;
}

// seekReadyFrame moves the video to a frame of the shown job. A source that is still loading keeps the frame in
// vw.seekTarget for the video's loadedmetadata listener.
function seekReadyFrame(job, frame, resume = true) {
  if (!job || frame < job.from || frame >= job.to) return false;
  const video = $("viewer-video");
  if (video.readyState < 1) {
    vw.seekTarget = frame;
    return true;
  }
  if (vw.shown !== job) return true;
  video.currentTime = Math.max(0, (frame - job.from) / Math.max(check()?.fps || 1, 1));
  vw.seekTarget = null;
  if (vw.playback?.pendingFrame === frame) vw.playback.pendingFrame = null;
  const seek = vw.seek;
  if (resume && vw.playback?.requested) video.play().catch((err) => {
      playbackRefused(err);
      if (seek !== vw.seek) return;
      vw.coverageNotice = `Preview ready at ${T.timecode(frame, check()?.fps || 1)}; press Play to start.`;
      updatePreviewNavigation(check());
    });
  vw.coverageNotice = "";
  showTime();
  return true;
}

function navigatePreview(frame) {
  const c = check();
  if (!c || !Number.isInteger(frame) || frame < 0 || frame >= c.frames || tl.stale || tl.ended ||
      vw.requestsPaused) return;
  if (vw.progressive?.revision === c.revision && (vw.progressive.active || vw.progressive.current)) {
    seekFullPreview(vw.progressive, frame);
    return;
  }
  const resume = vw.playback?.requested === true, seek = newSeek(frame);
  if (resume) vw.playback.pendingFrame = frame;
  if (seekReadyFrame(vw.shown, frame, resume)) {
    startBackgroundPreview(vw.shown.to);
    return;
  }
  stopBackgroundPreview("Automatic preview paused for your seek.", false);
  const saved = vw.savedSegments.find((range) => range.revision === c.revision && frame >= range.from && frame < range.to);
  const manual = vw.manualSegments.find((range) => range.revision === c.revision && frame >= range.from && frame < range.to);
  const cached = manual || saved;
  if (cached) {
    vw.coverageNotice = "Restoring the saved preview section.";
    requestPreview("draft", frame, false, false, false, 0, { from: cached.from, to: cached.to }, true);
    return;
  }
  const transient = vw.transientSegments.find((range) => range.revision === c.revision &&
    frame >= range.from && frame < range.to);
  if (transient) {
    vw.selectedTransient = transient;
    vw.revision = c.revision;
    vw.kind = "draft";
    show();
    if (resume) queueMicrotask(() => { if (seek === vw.seek) seekReadyFrame(transient.job, frame, true); });
    return;
  }
  const wasRendered = vw.coverage?.ranges.some((range) => frame >= range.from && frame < range.to) || false;
  vw.coverageNotice = wasRendered ? "This section was rendered before, but its playable segment was released." :
    "This section has not been rendered yet.";
  requestPreview("draft", frame);
}

function show() {
  const c = check(), video = $("viewer-video"), image = $("viewer-still");
  const seq = vw.send.latest();
  const currentRevision = !!c && vw.revision === c.revision;
  const background = vw.backgroundPreview;
  const backgroundRequest = !!background && (background.seq === seq || background.active && background.seq === 0 ||
    background.finished && background.finishedSeq === seq);
  const active = currentRevision && seq > 0 && !backgroundRequest;
  // The Jobs list holds only the session's recent jobs; vw.preview is the session's newest preview job, in any state.
  const mine = (j) => !!j && j.token === tl.token && j.id === seq && j.kind === vw.kind;
  const retainedJob = backgroundRequest ? (background?.displayedJob || vw.previous) : vw.previous;
  const retained = currentRevision && (!seq || backgroundRequest) && !vw.requestsPaused &&
    retainedJob?.revision === c.revision ? retainedJob : null;
  const transient = vw.selectedTransient && vw.selectedTransient.revision === c?.revision ? vw.selectedTransient.job : null;
  const job = transient || (active ? (vw.agentID !== null && vw.preview?.id === vw.agentID ? vw.preview :
    ([vw.preview, ...vw.jobs].find(mine) || null)) : retained);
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
  video.hidden = !videoSource;
  image.hidden = !out.image;
  if ((video.hidden || updating && !progressiveCurrent) && !video.paused) {
    vw.updatePause = true; // the page pauses here, not the user: playback that waits for a frame goes on there
    video.pause();
  }
  // The overlay takes every click on the video, so it must not cover a Full preview, which plays on while it renders.
  $("viewer-updating").hidden = !updating || !!progressiveCurrent;
  $("result-picture").classList.toggle("updating-empty", updating && !out.video && !out.image);
  const status = backgroundRequest && background?.message ? background.message : progressive ? progressiveStatus(progressive, c) :
    !vw.jobsLive ? "Preview status unavailable." :
    missing ? "Preview job is no longer available." :
    rejected ? "Preview request expired." :
    job ? V.jobName(job, c.fps) + " · " + V.jobState(job, elapsed(job, performance.now())) :
      active ? "Preview pending…" : "Render a preview of the current project.";
  const warnings = V.previewWarnings(picture, c);
  $("viewer-label").textContent = [status, ...warnings, active && vw.err ? vw.err : ""].filter(Boolean).join(" ");
  showTime();
  const playback = vw.playback;
  if (playback?.requested && playback.pendingFrame !== null && !vw.shown?.clip && vw.shown?.revision === playback.revision &&
      playback.pendingFrame >= vw.shown.from && playback.pendingFrame < vw.shown.to) {
    const frame = playback.pendingFrame, job = vw.shown, seek = vw.seek;
    playback.pendingFrame = null;
    queueMicrotask(() => {
      if (seek === vw.seek && vw.playback === playback && playback.requested && playback.revision === check()?.revision)
        seekReadyFrame(job, frame);
    });
  }
  controls();
}

function progressiveStatus(p, c) {
  const fps = Math.max(c?.fps || 1, 1), segment = p.current?.job;
  const warning = p.cacheWarning ? " · " + p.cacheWarning : "";
  if (p.error) return "Full preview stopped: " + p.error + warning;
  if (p.complete) return "Full preview complete." + warning;
  if (p.active && !vw.jobsLive) return "Checking whether the Full preview is still running; retry is paused." + warning;
  if (p.message) return p.message + warning;
  if (!p.active) return (p.message || "Full preview stopped.") + warning;
  if (!segment) return p.pendingFrom === null ? "Starting the full preview…" : "Rendering the first preview segment…";
  const playing = "Full preview · " + T.timecode(segment.from, fps) + "–" + T.timecode(segment.to, fps);
  if (p.pendingFrom !== null) return playing + " · rendering the next segment" + warning;
  return playing + " · waiting for the next segment" + warning;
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
    vw.coverageNotice = `Preparing ${T.timecode(frame, c.fps)}; the video goes there when it is ready.`;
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
  if (p.nextAt !== nextStart()) {
    p.nextAt = nextStart();
    controls();
  }
}

// nextStart is where the section after the watched one starts.
function nextStart() {
  const c = check(), p = vw.progressive;
  if (!vw.shown?.clip || !p?.current || !c) return vw.shown?.to;
  const at = watchedFrame(p, c);
  return p.sections.find((section) => at >= section.from && at < section.to)?.to ?? vw.shown.to;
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

function rememberTransientPreview(job) {
  if (!job?.files?.video || !Number.isInteger(job.from) || !Number.isInteger(job.to) || job.to <= job.from) return;
  vw.transientSegments = vw.transientSegments.filter((range) => range.revision !== job.revision ||
    range.from !== job.from || range.to !== job.to);
  vw.transientSegments.push({ from: job.from, to: job.to, revision: job.revision, job });
}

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
  const preview = vw.preview;
  if (preview?.kind === "draft" && preview.state === "done" && preview.cache_stored && !preview.progressive &&
      preview.revision === check()?.revision && Number.isInteger(preview.from) && Number.isInteger(preview.to) &&
      preview.to > preview.from) {
    const ranges = preview.cache_mode === "full" ? vw.savedSegments : vw.manualSegments;
    ranges.splice(0, ranges.length, ...ranges.filter((range) => range.revision !== preview.revision ||
      range.from !== preview.from || range.to !== preview.to));
    ranges.push({ from: preview.from, to: preview.to, size: 0,
      mode: preview.cache_mode === "full" ? "full" : "manual", revision: preview.revision });
    ranges.sort((a, b) => a.from - b.from || a.to - b.to);
    if (!preview.cache_warning) vw.coverageNotice = "";
  }
  if (preview?.cache_warning) vw.coverageNotice = preview.cache_warning;
  else if (preview?.kind === "draft" && preview.state === "done" && !preview.progressive &&
      !preview.cache_stored && preview.token === tl.token && preview.revision === check()?.revision) {
    vw.coverageNotice = "This section is ready for this session but could not be saved; automatic preparation paused.";
  }
  const background = vw.backgroundPreview;
  if (background?.active && background.seq === preview?.id && preview.revision === background.revision &&
      preview.token === tl.token && !pendingJob(preview)) {
    vw.backgroundSeenSeq = preview.id;
    if (preview.state === "done" && preview.files?.video && Number.isInteger(background.promoteFrame)) {
      const frame = background.promoteFrame;
      vw.backgroundPreview = null;
      vw.selectedTransient = preview.cache_stored ? null :
        { from: preview.from, to: preview.to, revision: preview.revision, job: preview };
      vw.revision = preview.revision;
      vw.kind = "draft";
      vw.seekTarget = frame;
      vw.coverageNotice = preview.cache_warning || "";
      vw.previous = preview;
      vw.shown = preview;
      if (preview.cache_stored) startBackgroundPreview(preview.to, preview);
      else {
        rememberTransientPreview(preview);
        vw.backgroundBlockedRevision = preview.revision;
      }
    } else if (preview.state === "done" && preview.cache_stored) {
      background.cursor = preview.to;
      background.seq = 0;
      background.pendingRange = null;
      background.message = "Preview ready for " + T.timecode(preview.from, check()?.fps || 24) + "–" +
        T.timecode(preview.to, check()?.fps || 24) + "; preparing the next section.";
      show();
      queueMicrotask(() => requestBackgroundPreview(background));
    } else if (preview.state === "done" && preview.files?.video) {
      rememberTransientPreview(preview);
      background.active = false;
      background.message = preview.cache_warning || "This section is ready for this session but could not be saved.";
      vw.backgroundBlockedRevision = preview.revision;
      show();
    } else {
      background.active = false;
      background.message = preview.cache_warning || (preview.state === "failed" || preview.state === "discarded" ?
        "Automatic preview stopped: " + (preview.error || preview.state) :
        "Automatic preview paused because this section was not saved.");
      show();
    }
  } else if (preview?.kind === "draft" && preview.state === "done" && !preview.progressive &&
      // A list from before the newest request still shows the preview before it, which must not replace that request.
      preview.id === vw.send.latest() &&
      preview.cache_stored && preview.token === tl.token && preview.revision === check()?.revision &&
      !background?.active && vw.cacheCheckedRevision === preview.revision && vw.backgroundSeenSeq !== preview.id) {
    vw.backgroundSeenSeq = preview.id;
    startBackgroundPreview(preview.to, preview);
  }
  vw.at = performance.now();
  showJobs();
  show();
  showFinal();
}

function startBackgroundPreview(cursor, preserveJob = vw.shown, promoteFrame = null) {
  const c = check();
  if (!c || !preserveJob?.files?.video || preserveJob.state !== "done" || preserveJob.revision !== c.revision ||
      !Number.isInteger(cursor) || cursor < 0 || cursor > c.frames || tl.stale || tl.ended ||
      !tl.online || tl.link === "failed" || vw.requestsPaused || vw.progressive?.active ||
      vw.cacheCheckedRevision !== c.revision || vw.backgroundPreview?.active ||
      vw.backgroundBlockedRevision === c.revision) return;
  vw.backgroundPreview = { active: true, revision: c.revision, cursor, seq: 0, displayedJob: preserveJob, promoteFrame,
    message: "Automatically preparing the next playable section." };
  if (preserveJob?.revision === c.revision && preserveJob.state === "done" && preserveJob.files?.video) {
    vw.previous = preserveJob;
    vw.shown = preserveJob;
  }
  show();
  void requestBackgroundPreview(vw.backgroundPreview);
}

async function requestBackgroundPreview(background) {
  if (vw.backgroundPreview === background && background.active) {
    const c = check();
    if (!c || c.revision !== background.revision || tl.stale || tl.ended || vw.requestsPaused ||
        vw.progressive?.active || !tl.online || tl.link === "failed") {
      background.active = false;
      background.message = "Automatic preview paused because the project or connection changed.";
      show();
      return;
    }
    const ranges = [...vw.savedSegments, ...vw.manualSegments]
      .filter((range) => range.revision === background.revision);
    const section = V.nextSection(ranges, background.cursor, background.wrapped, c.frames, c.fps);
    if (!section) {
      background.active = false;
      background.finished = true;
      background.finishedSeq = vw.send.latest();
      background.message = "All sections have a checked saved preview.";
      show();
      return;
    }
    background.cursor = section.from;
    background.wrapped = section.wrapped;
    const to = section.to;
    background.message = "Rendering " + T.timecode(background.cursor, c.fps) + "–" + T.timecode(to, c.fps) +
      " in the background. Completed sections stay available.";
    background.pendingRange = { from: background.cursor, to };
    // dalcy-ui renders this one too while the machine has room, unless the user waits for the section before it.
    background.aheadRange = Number.isInteger(background.promoteFrame) ? null :
      V.nextSection([...ranges, background.pendingRange], to, section.wrapped, c.frames, c.fps);
    requestPreview("draft", background.cursor, false, false, false, 0,
      { from: background.cursor, to }, true, true);
    background.seq = vw.send.latest();
    show();
    return;
  }
}

// awaitBackgroundPreview opens the background section that is rendering at frame once it is ready. The user now waits
// for it, so dalcy-ui stops the render beside it.
function awaitBackgroundPreview(background, frame) {
  background.promoteFrame = frame;
  if (!background.aheadRange) return;
  background.aheadRange = null;
  void post("/api/view", { alone: true }).catch(() => {}); // it is ready a little later without this
}

function stopBackgroundPreview(message = "Automatic preview stopped.", cancelServer = true, block = false) {
  const background = vw.backgroundPreview;
  if (!background?.active) return false;
  background.promoteFrame = null;
  background.active = false;
  background.message = message;
  if (block) vw.backgroundBlockedRevision = background.revision;
  if (background.seq) vw.backgroundSeenSeq = background.seq;
  if (cancelServer && background.seq) {
    const revision = background.revision;
    vw.send.reset();
    void cancelProgressiveRequest(revision).then(answer).then(() => loadJobs()).catch(() => {});
  }
  show();
  updatePreviewNavigation(check());
  return true;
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
  p.message = "Full preview status could not be confirmed; retry is paused.";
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
  p.message = p.complete ? "Full preview complete." : "Full preview stopped.";
  growClip(p, c);
  show();
}

// requestProgressiveSection asks for a section. dalcy-ui continues its series only from the last section it rendered
// (p.seriesTo), so any other section, and any request that replaces an unfinished one, starts a new series.
function requestProgressiveSection(p, { from, to }) {
  const c = check(), seriesStart = p.seriesTo !== from && !(from === 0 && p.seriesTo === undefined);
  p.seriesTo = null;
  p.pendingFrom = from;
  p.pendingTo = to;
  const saved = [...vw.savedSegments, ...vw.manualSegments]
    .some((range) => range.revision === p.revision && range.from === from);
  const usual = Math.min(from + 4 * Math.max(c.fps, 1), c.frames);
  const frames = !saved && to === usual ? 0 : to - from; // dalcy-ui takes 0 as the usual length
  requestPreview("draft", from, true, false, seriesStart, frames, null, true);
}

// playbackRefused records that the browser did not start the video, unless a later source replaced this one.
function playbackRefused(err) {
  if (err?.name === "NotAllowedError" && vw.playback) vw.playback.requested = false;
}

// togglePlayback pauses or plays the result. A pause also holds while playback waits for a section.
function togglePlayback() {
  const c = check(), video = $("viewer-video");
  if (vw.playback?.requested) {
    vw.playback.requested = false;
    vw.playback.pendingFrame = null;
    video.pause();
    show();
    return;
  }
  if (!c || !vw.shown) return;
  vw.playback = { requested: true, revision: c.revision, pendingFrame: vw.seekTarget };
  if (vw.seekTarget !== null) { /* playback starts at the sought frame, once it is here */ }
  else if (video.ended && !vw.shown.clip && vw.shown.to < c.frames) continuePlaybackAtBoundary();
  else video.play().catch(playbackRefused);
  show();
}

function continuePlaybackAtBoundary() {
  const c = check(), playback = vw.playback, frame = vw.shown?.to;
  if (vw.shown?.clip) { // a Full preview's clip ends only after its last section
    if (playback) playback.requested = false;
    controls();
    return;
  }
  if (!playback?.requested || !c || playback.revision !== c.revision || !Number.isInteger(frame)) return;
  if (frame >= c.frames) {
    playback.requested = false;
    return;
  }
  newSeek(frame);
  playback.pendingFrame = frame;
  const transient = vw.transientSegments.find((range) => range.revision === c.revision &&
    frame >= range.from && frame < range.to);
  if (transient) {
    vw.selectedTransient = transient;
    vw.revision = c.revision;
    vw.kind = "draft";
    show();
    return;
  }
  const cached = [...vw.savedSegments, ...vw.manualSegments]
    .find((range) => range.revision === c.revision && frame >= range.from && frame < range.to);
  if (cached) {
    vw.coverageNotice = `Preparing the ready section at ${T.timecode(frame, c.fps)} for playback.`;
    requestPreview("draft", frame, false, false, false, 0, { from: cached.from, to: cached.to }, true);
    return;
  }
  const background = vw.backgroundPreview;
  if (background?.active && background.pendingRange && frame >= background.pendingRange.from &&
      frame < background.pendingRange.to) {
    awaitBackgroundPreview(background, frame);
    background.message = `Preparing playback at ${T.timecode(frame, c.fps)}.`;
    show();
    return;
  }
  stopBackgroundPreview("Automatic preview moved to the playback position.", false);
  vw.coverageNotice = `Preparing the next section at ${T.timecode(frame, c.fps)}. Playback will resume when it is ready.`;
  startBackgroundPreview(frame, vw.shown, frame);
  if (vw.backgroundPreview?.active) {
    show();
  } else {
    newSeek(null);
    playback.requested = false;
    vw.coverageNotice = "Playback stopped because the next section could not be prepared.";
    show();
  }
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
  newSeek(null);
  // A video that plays goes on to the end of the clip.
  if (vw.playback?.revision === p.revision && (!p.current || $("viewer-video").paused)) vw.playback.requested = false;
  p.error = String(message).slice(0, 500);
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
  failProgressive(p, "the server no longer lists this segment; press Full preview to retry", false);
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
  $("final-state").textContent = vw.finalErr || [st.busy ? "Rendering the video; this takes minutes." : st.failed,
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
  if (vw.backgroundPreview) vw.backgroundPreview.active = false;
  vw.backgroundPreview = null;
  vw.selectedTransient = null;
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

function requestPreview(kind, frame, progressive = false, continuation = false, seriesStart = false, segmentFrames = 0,
  exactRange = null, reuseSavedRange = false, background = false) {
  const c = check();
  if (!c || c.frames < 1 || tl.stale || tl.ended || vw.requestsPaused) return;
  if (!background) {
    stopBackgroundPreview("Automatic preview paused for your request.", false);
    vw.backgroundBlockedRevision = "";
    if (vw.selectedTransient) vw.previous = vw.selectedTransient.job;
    vw.selectedTransient = null;
  }
  if (!progressive && vw.progressive) {
    if (vw.progressive.active) stopFullPreview();
    vw.backgroundBlockedRevision = ""; // only the user's Stop ends rendering; here it goes on in the background
    clearProgressive();
  }
  vw.revision = c.revision;
  vw.agentID = null;
  vw.kind = kind;
  vw.requested = frame;
  vw.requestContinuation = continuation;
  vw.requestRange = exactRange ? { from: exactRange.from, to: exactRange.to } : null;
  if (exactRange) {
    vw.manualSegments = vw.manualSegments.filter((range) => range.revision !== c.revision ||
      range.from !== exactRange.from || range.to !== exactRange.to);
    updatePreviewNavigation(c);
  }
  vw.err = "";
  const request = { kind, revision: c.revision, frame };
  if (progressive) request.progressive = true;
  if (progressive && segmentFrames > 0) request.segment_frames = segmentFrames;
  if (continuation) request.continuation = true;
  if (seriesStart) request.seriesStart = true;
  if (background) {
    const displayed = vw.backgroundPreview?.displayedJob;
    if (displayed) request.displayed = { token: displayed.token, id: displayed.id, revision: displayed.revision };
    request.background = true;
    const ahead = vw.backgroundPreview?.aheadRange;
    if (ahead) request.ahead = { from: ahead.from, to: ahead.to };
  }
  if (exactRange) request.range = { from: exactRange.from, to: exactRange.to };
  if (reuseSavedRange) request.reuse_saved = true;
  // The page sends background and Full preview sections one at a time. The others wait, since a control may still be
  // moving or more edits may follow.
  vw.send(JSON.stringify(request), true, background || progressive);
  if (progressive && vw.progressive) vw.progressive.requestSeq = vw.send.latest();
  if (background && vw.backgroundPreview) vw.backgroundPreview.seq = vw.send.latest();
  show();
}

function draft() {
  newSeek(null);
  requestPreview("draft", program() ?? 0);
}

function nextPreview() {
  const c = check(), frame = nextStart();
  if (!c || !Number.isInteger(frame) || frame >= c.frames) return;
  if (vw.shown.clip && vw.progressive?.current) {
    navigatePreview(frame);
    return;
  }
  const background = vw.backgroundPreview;
  const runningRange = background?.pendingRange;
  if (background?.active && runningRange && frame >= runningRange.from && frame < runningRange.to) {
    newSeek(frame);
    awaitBackgroundPreview(background, frame);
    background.message = "Rendering the next section for playback at " + T.timecode(frame, c.fps) + ".";
    show();
    return;
  }
  const saved = [...vw.savedSegments, ...vw.manualSegments].some((range) => range.revision === c.revision &&
    frame >= range.from && frame < range.to);
  if (saved) {
    navigatePreview(frame);
    return;
  }
  const transient = vw.transientSegments.find((range) => range.revision === c.revision &&
    frame >= range.from && frame < range.to);
  if (transient) {
    stopBackgroundPreview("Automatic preview paused for your seek.", false);
    vw.selectedTransient = transient;
    vw.revision = c.revision;
    vw.kind = "draft";
    newSeek(frame);
    show();
    return;
  }
  newSeek(null);
  requestPreview("draft", frame, false, true);
}

function fullPreview() {
  const c = check();
  if (!c || c.frames < 1 || tl.stale || tl.ended || vw.requestsPaused || vw.progressive?.active) return;
  stopBackgroundPreview("Automatic preview paused for Full preview.", false);
  vw.backgroundBlockedRevision = "";
  const stopped = vw.progressive;
  if (stopped?.current && stopped.revision === c.revision && !stopped.error && !stopped.complete) { // go on after Stop
    stopped.all = true;
    vw.resumeFrame = null;
    vw.coverageNotice = "";
    stopped.message = "";
    requestProgressiveNext(stopped);
    growClip(stopped, c);
    return;
  }
  if (vw.selectedTransient) vw.previous = vw.selectedTransient.job;
  vw.selectedTransient = null;
  if (vw.cacheCheckedRevision !== c.revision) {
    vw.fullPreviewRequested = true;
    if (vw.restoreRevision !== c.revision) previewLive();
    else {
      vw.coverageNotice = "Checking saved Full preview sections before rendering.";
      show();
    }
    return;
  }
  vw.fullPreviewRequested = false;
  startFullPreview(c);
}

function startFullPreview(c) {
  if (!c || check()?.revision !== c.revision || tl.stale || tl.ended || vw.requestsPaused || vw.progressive?.active) return;
  if (!C.source()) {
    vw.coverageNotice = "This browser cannot play a Full preview; use a current Chrome, Edge, Firefox or Safari.";
    show();
    return;
  }
  // After an error the sections are asked for again, since the project's files may have changed. The position stays.
  const old = vw.progressive;
  const watched = old?.error && old.current && old.revision === c.revision ? watchedFrame(old, c) : 0;
  const savedCount = vw.savedSegments.filter((range) => range.revision === c.revision).length;
  const video = $("viewer-video");
  video.pause();
  video.removeAttribute("src");
  video.load?.();
  vw.videoSource = "";
  vw.clip?.close();
  vw.clip = null;
  vw.resumeFrame = null;
  vw.coverage?.ranges.splice(0);
  vw.previous = null;
  vw.shown = null;
  vw.coverageNotice = "Starting a checked Full preview; " +
    (savedCount ? `${savedCount} saved section${savedCount === 1 ? "" : "s"} will be reused when inputs match.` :
      "matching saved sections will be reused.");
  newSeek(watched || null);
  const p = vw.progressive = { active: true, all: true, revision: c.revision, token: tl.token, sections: [], clip: null,
    current: null, pendingFrom: null, pendingTo: null, requestSeq: 0, handled: 0, message: "", error: "",
    complete: false, cacheWarning: "" };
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
    const stopped = stopBackgroundPreview("Automatic preview stopped. Completed sections remain available.", true, true);
    if (hadPlayback && !stopped) {
      vw.coverageNotice = "Playback stopped. It will not resume automatically.";
      show();
    }
    return;
  }
  vw.backgroundBlockedRevision = p.revision;
  const c = check();
  vw.resumeFrame = c ? firstMissing(p, c) : null;
  vw.coverageNotice = "";
  p.active = p.all = false;
  p.fetchController?.abort();
  p.fetchController = null;
  p.message = "Stopping the full preview…";
  p.pendingFrom = null;
  if (c) growClip(p, c);
  show();
  void cancelProgressiveRequest(p.revision).then(answer).then(() => {
    if (vw.progressive !== p) return;
    if (p.active) return; // it went on since
    p.message = p.current ? "Full preview stopped at " + T.timecode(p.current.job.to, check()?.fps || 24) + "." :
      "Full preview stopped before the first segment was ready.";
    show();
    void loadJobs();
  }).catch((err) => {
    if (vw.progressive !== p) return;
    p.error = "stop request failed: " + String(err).slice(0, 300);
    show();
  });
}

// previewLive checks saved ranges before requesting the section at the watched place, the start for a project just
// opened, then starts background preparation.
function previewLive() {
  const c = check();
  if (!c || vw.revision === c.revision && !vw.fullPreviewRequested ||
      vw.restoreRevision === c.revision || tl.stale || tl.ended ||
      !tl.online || tl.link === "failed") return false;
  const revision = c.revision;
  const projectVersion = tl.projectVersion;
  vw.restoreRevision = revision;
  vw.coverageNotice = "Checking for saved Full preview sections before rendering.";
  show();
  void (async () => {
    let loaded = await loadProgressiveCache();
    const activeProjectVersion = projectVersion || tl.projectVersion;
    if (vw.restoreRevision !== revision || tl.projectVersion !== activeProjectVersion || check()?.revision !== revision ||
        tl.stale || tl.ended ||
        vw.requestsPaused || vw.revision === revision && !vw.fullPreviewRequested) return;
    if (!loaded) {
      vw.coverageNotice = "Saved sections could not be checked. Retrying once before any automatic render.";
      show();
      await new Promise((resolve) => setTimeout(resolve, 250));
      if (vw.restoreRevision !== revision || tl.projectVersion !== activeProjectVersion || check()?.revision !== revision ||
          tl.stale || tl.ended ||
          vw.requestsPaused || vw.revision === revision && !vw.fullPreviewRequested) return;
      loaded = await loadProgressiveCache();
    }
    if (vw.restoreRevision !== revision || tl.projectVersion !== activeProjectVersion || check()?.revision !== revision ||
        tl.stale || tl.ended ||
        !tl.online || tl.link === "failed" || vw.requestsPaused ||
        vw.revision === revision && !vw.fullPreviewRequested) return;
    if (!loaded) {
      vw.restoreRevision = "";
      vw.coverageNotice = "Saved sections could not be checked after retry. Full preview can retry before rendering.";
      show();
      return;
    }
    if (vw.fullPreviewRequested) {
      vw.fullPreviewRequested = false;
      startFullPreview(c);
      return;
    }
    const target = Math.max(0, Math.min(vw.watchedFrame, c.frames - 1));
    const ranges = [...vw.savedSegments, ...vw.manualSegments]
      .filter((range) => range.revision === revision).sort((a, b) => a.from - b.from || b.to - a.to);
    let range = ranges.find((range) => target >= range.from && target < range.to);
    if (!range) {
      const step = 4 * Math.max(c.fps, 1);
      const from = Math.max(target - target % step, ...ranges.filter((r) => r.to <= target).map((r) => r.to));
      const nextSaved = ranges.find((r) => r.from > target)?.from ?? c.frames;
      range = { from, to: Math.min(from + step, c.frames, nextSaved) };
      vw.coverageNotice = "";
    }
    if (target > range.from) vw.seekTarget = target;
    requestPreview("draft", target, false, false, false, 0, { from: range.from, to: range.to }, true);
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
    if (vw.shown?.clip) {
      if (vw.progressive?.current) settleSeek(vw.progressive);
      return;
    }
    if (vw.seekTarget !== null) seekReadyFrame(vw.shown, vw.seekTarget, vw.playback?.requested === true);
  });
  const rail = $("preview-position");
  rail.addEventListener("pointerdown", () => { vw.timelineScrubbing = true; });
  rail.addEventListener("input", () => { vw.timelineScrubbing = true; updatePreviewNavigation(check()); });
  rail.addEventListener("change", () => {
    vw.timelineScrubbing = false;
    navigatePreview(Number(rail.value));
  });
  video.addEventListener("ended", () => {
    continuePlaybackAtBoundary();
  });
  video.addEventListener("seeking", () => {
    if (!vw.shown?.clip) return;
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
  document.addEventListener("project", () => {
    if (vw.playback?.revision !== check()?.revision) vw.playback = null;
    if (vw.progressive?.active && vw.progressive.revision !== check()?.revision) {
      failProgressive(vw.progressive, "the project changed; the full preview stopped");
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
