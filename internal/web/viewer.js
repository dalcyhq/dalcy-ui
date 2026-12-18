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

// vw.preview is the job of the session's newest draft or still request, from the newest job list.
const vw = { jobs: [], jobsRev: 0, at: 0, send: null, revision: "", kind: "", requested: 0, preview: null,
  shown: null, previous: null, agentID: null, seenAgent: null, err: "", final: null, render: null, finalSend: null, finalErr: "",
  jobsLive: true, jobsConnection: 0, requestsPaused: false, previewAck: 0, previewChecked: 0, previewRejected: 0 };

function pendingJob(job) { return job?.state === "waiting" || job?.state === "running"; }

function program() {
  const c = check(), job = vw.shown;
  if (!c || !job || c.revision !== vw.revision) return null;
  return job.kind === "still" ? job.from : V.draftFrame(job, $("viewer-video").currentTime, c.fps);
}

function showTime() {
  const frame = program();
  $("point-time").textContent = frame === null ? "this time" : T.timecode(frame, check().fps);
}

function show() {
  const c = check(), video = $("viewer-video"), image = $("viewer-still");
  const seq = vw.send.latest();
  const currentRevision = !!c && vw.revision === c.revision;
  const active = currentRevision && seq > 0;
  // The Jobs list holds only the session's recent jobs; vw.preview is the session's newest preview job, in any state.
  const mine = (j) => !!j && j.token === tl.token && j.id === seq && j.kind === vw.kind;
  const retained = currentRevision && !seq && !vw.requestsPaused && vw.previous?.revision === c.revision ? vw.previous : null;
  const job = active ? (vw.agentID !== null && vw.preview?.id === vw.agentID ? vw.preview :
    ([vw.preview, ...vw.jobs].find(mine) || null)) : retained;
  vw.shown = job?.state === "done" && (job.files?.video || job.files?.image) ? job : null;
  if (vw.shown) vw.previous = vw.shown;
  const missing = active && !job && (vw.agentID !== null || vw.previewChecked >= seq);
  const rejected = active && !job && vw.previewRejected === seq;
  const updating = !!c && vw.jobsLive && ((active && !missing && !rejected && (!job || pendingJob(job))) || pendingJob(vw.render));
  const picture = vw.shown || ((updating || !vw.jobsLive || missing || rejected) && vw.previous);
  const out = picture?.files || {};
  if (out.video && video.getAttribute("src") !== out.video) video.src = out.video;
  if (out.image && image.getAttribute("src") !== out.image) image.src = out.image;
  video.hidden = !out.video;
  image.hidden = !out.image;
  if ((video.hidden || updating) && !video.paused) video.pause();
  $("viewer-updating").hidden = !updating;
  $("result-picture").classList.toggle("updating-empty", updating && !out.video && !out.image);
  const status = !vw.jobsLive ? "Preview status unavailable." :
    missing ? "Preview job is no longer available." :
    rejected ? "Preview request expired." :
    job ? V.jobName(job, c.fps) + " · " + V.jobState(job, elapsed(job, performance.now())) :
      active ? "Preview pending…" : "Render a preview of the current project.";
  const warnings = V.previewWarnings(picture, c);
  $("viewer-label").textContent = [status, ...warnings, active && vw.err ? vw.err : ""].filter(Boolean).join(" ");
  showTime();
  controls();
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
  vw.at = performance.now();
  showJobs();
  show();
  showFinal();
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
    vw.previewChecked = Math.max(vw.previewChecked, ack);
    if (list.rev > vw.jobsRev || !vw.jobsLive) setJobs(list, true);
    else show();
  } catch {
    // The next refresh can reconcile the jobs once the connection recovers.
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
  if (!vw.shown) vw.revision = "";
  vw.send.reset();
  vw.finalSend.reset();
  loseJobStatus();
}

// viewerSender is the one queue of preview requests; set gets the reason the latest one has not reached dalcy-ui.
function viewerSender(set, preview = false) {
  return T.sender(async (body, seq, signal) => {
    if (tl.stale || tl.ended || vw.requestsPaused) return;
    const version = tl.projectVersion, request = JSON.parse(body);
    const response = await post("/api/view", { ...request, seq }, signal);
    signal.throwIfAborted();
    await answer(response);
    if (!preview || signal.aborted || tl.stale || tl.ended || vw.requestsPaused ||
        version !== tl.projectVersion || request.revision !== check()?.revision || seq !== vw.send.latest()) return;
    if (response.status === 409) vw.previewRejected = seq;
    if (response.status !== 204) return;
    vw.previewAck = seq;
    void loadJobs();
  }, 250, setTimeout, clearTimeout, (err) => { set(err ? "the request did not reach dalcy-ui; retrying. " + err : ""); },
  WAIT_MS, ids.next);
}

function requestPreview(kind, frame) {
  const c = check();
  if (!c || c.frames < 1 || tl.stale || tl.ended || vw.requestsPaused) return;
  vw.revision = c.revision;
  vw.agentID = null;
  vw.kind = kind;
  vw.requested = frame;
  vw.err = "";
  vw.send(JSON.stringify({ kind, revision: c.revision, frame }), true);
  show();
}

function draft() { requestPreview("draft", program() ?? 0); }
function nextPreview() { requestPreview("draft", vw.shown.to); }

// previewLive asks for a draft when the page shows no preview of the live revision and can send one, so Result opens
// on a preview of each new revision, the first included. It runs when a project shows (once the page has its token)
// and when the event stream opens. It reports whether it asked.
function previewLive() {
  const c = check();
  if (!c || vw.revision === c.revision || tl.stale || tl.ended || !tl.online || tl.link === "failed") return false;
  draft();
  return true;
}

function showApplied() {
  const c = check(), items = c ? V.mergeApplied(V.applied(c, tl.project.ops), tl.project.applied || [],
    tl.project.applied_ops || [], tl.project.applied_summaries || [], tl.project.applied_groups || []) : [];
  items.push(...V.transitions(c, tl.project.applied || []));
  $("applied-count").textContent = items.length ? "(" + items.length + ")" : "";
  $("applied-empty").hidden = items.length > 0;
  $("applied-list").replaceChildren(...items.map(({ title, detail }) => {
    const li = document.createElement("li");
    const disclosure = document.createElement("details"), summary = document.createElement("summary");
    const chars = Array.from(title);
    const label = document.createElement("span");
    label.className = "applied-summary";
    label.textContent = chars.length > 80 ? chars.slice(0, 79).join("") + "…" : title;
    summary.append(label);
    disclosure.append(summary, Object.assign(document.createElement("span"), { className: "facts-line", textContent: detail }));
    li.append(disclosure);
    return li;
  }));
}

function startViewer() {
  if (globalThis.matchMedia?.("(max-width: 760px)").matches) $("applied").open = false; // a phone opens it when asked
  document.addEventListener("project", showApplied);
  if (check()) showApplied();
  vw.send = viewerSender((e) => { vw.err = e; show(); }, true);
  vw.finalSend = viewerSender((e) => { vw.finalErr = e; showFinal(); });
  const video = $("viewer-video");
  video.addEventListener("error", () => {
    if (vw.shown?.kind === "draft") requestPreview("still", vw.requested);
  });
  video.addEventListener("timeupdate", showTime);
  document.addEventListener("project", () => {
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
