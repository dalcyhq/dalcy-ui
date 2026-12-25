"use strict";

// cancelButtons is the button that closes the question before a project is deleted, by whether the project can be deleted. The
// rows are JSON, which dalcy-ui reads to give the names to the chat agent (web.Buttons).
const cancelButtons = [
  ["ask", "Cancel", "in the question before a project is deleted, keeps the project"],
  ["refused", "Close", "closes the message that the open project cannot be deleted"]
];
const cancelNames = Object.fromEntries(cancelButtons);

// The server sends the media listing whenever it changes, and the page loads it on start and reconnect.

function size(n) {
  const units = ["B", "KB", "MB", "GB", "TB"];
  let i = 0;
  while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
  return (i === 0 ? n : n.toFixed(1)) + " " + units[i];
}

function length(s) {
  if (s === undefined) return "";
  const m = Math.floor(s / 60), sec = s - m * 60;
  return m + ":" + sec.toFixed(2).padStart(5, "0");
}

function el(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

function openSheet(f) {
  closeSourceVideo();
  document.getElementById("viewer-img").hidden = false;
  document.getElementById("viewer-title").textContent = f.name;
  document.getElementById("viewer-img").src = f.sheet;
  document.getElementById("viewer").showModal();
}

function openSourceVideo(url, name) {
  const video = document.getElementById("viewer-source-video");
  document.getElementById("viewer-img").hidden = true;
  document.getElementById("viewer-title").textContent = name;
  video.src = url;
  video.hidden = false;
  document.getElementById("viewer").showModal();
}

function closeSourceVideo() {
  const video = document.getElementById("viewer-source-video");
  video.pause();
  video.removeAttribute("src");
  video.load();
  video.hidden = true;
}

document.getElementById("viewer").addEventListener("close", closeSourceVideo);

// The import block adds the picked files to the folder one at a time through upload(), each with its progress and
// outcome. dalcy-ui then lists, probes and sheets each file as it arrives. controls() turns the picker off while
// files go up.
const im = { busy: false, started: false, starting: null, attempted: "" };

function startExistingSources() {
  if (im.busy || im.started || im.starting || typeof tl === "undefined" || tl.project?.state !== "none") return;
  const names = [...sheets.values()].filter((f) => f.done && f.probe?.video).map((f) => f.name).sort();
  const signature = JSON.stringify(names);
  if (names.length && signature !== im.attempted) {
    im.attempted = signature;
    startProject();
  }
}

async function importFiles(files) {
  im.busy = true;
  controls();
  const rows = files.map((f) => el("li", "", f.name + " · waiting"));
  document.getElementById("import-state").replaceChildren(...rows);
  for (const [i, file] of files.entries()) {
    const shown = (s) => { rows[i].textContent = file.name + " · " + s; };
    try {
      const r = await upload(file, shown);
      shown(r.ok ? "added" : "not added: " + (refused(r) ? "the page was setting itself up; try again" : r.text.trim()));
      if (r.ok && !im.started && tl.project?.state === "none") {
        await startProject();
      }
    } catch (err) {
      shown("not added: " + err.message);
    }
  }
  im.busy = false;
  controls();
}

document.getElementById("import-files").addEventListener("change", (e) => {
  const files = [...e.target.files];
  e.target.value = ""; // the same file can be picked again after a refusal
  if (files.length) importFiles(files);
});

let rev = 0;
const sheets = new Map(); // the files of the listing shown, by name, for open-sheet
let sourceProject = null;

// Only a normalized top-level path can match the top-level listing.
function sourcePath(path) {
  if (path.startsWith("/")) return path;
  const parts = [];
  for (const part of path.split("/")) {
    if (!part || part === ".") continue;
    if (part === ".." && parts.length && parts[parts.length - 1] !== "..") parts.pop();
    else parts.push(part);
  }
  return parts.join("/");
}

function showSources() {
  const project = sourceProject, clips = project?.state === "ready" ? project.check?.clips || [] : [];
  const items = [...new Set(clips.map((clip) => clip.media).filter(Boolean))], media = project?.media || {};
  const entries = items.map((key) => ({ key, source: media[key] || {} }));
  for (const name of sheets.keys()) {
    if (!entries.some(({ key, source }) => sourcePath(source.file || key) === name)) {
      entries.push({ key: name, source: { file: name } });
    }
  }
  document.getElementById("sources-count").textContent = entries.length ? "(" + entries.length + ")" : "";
  document.getElementById("sources-list").replaceChildren(...entries.map(({ key, source }) => {
    const name = source.file || key, f = sheets.get(sourcePath(name));
    const li = document.createElement("li"), pic = el("div", "source-pic"), info = document.createElement("div");
    const facts = el("span", "facts-line"), update = (duration) => {
      facts.textContent = [key !== name ? key : "", length(duration)].filter(Boolean).join(" · ");
    };
    update(f?.probe?.duration_s);
    if (f?.sheet) {
      const button = el("button");
      button.type = "button";
      Object.assign(button.dataset, { action: "open-sheet", file: f.name });
      button.append(Object.assign(document.createElement("img"), { src: f.sheet, alt: "Sheet of " + name }));
      pic.append(button);
    }
    else if (source.url && /\.(png|jpe?g)$/i.test(name)) {
      pic.append(Object.assign(document.createElement("img"), { src: source.url, alt: "Preview " + name }));
    }
    else if (source.url) {
      const button = el("button", "source-video-trigger");
      button.type = "button";
      button.setAttribute("aria-label", "Play preview of " + name);
      Object.assign(button.dataset, { action: "open-source-video", file: name, url: source.url });
      const sound = /\.(m4a|wav|mp3|aac|flac)$/i.test(name);
      button.append(el("span", "source-video-placeholder", "▶ Play " + (sound ? "sound" : "video")));
      pic.append(button);
      const metadata = Object.assign(document.createElement("video"), { src: source.url, preload: "metadata", hidden: true });
      metadata.addEventListener("loadedmetadata", () => {
        if (Number.isFinite(metadata.duration)) update(metadata.duration);
      });
      pic.append(metadata);
    } else pic.append(el("span", "note", source.note || "Preview unavailable"));
    info.append(el("strong", "", name), facts);
    li.append(pic, info);
    return li;
  }));
  startExistingSources();
}

document.addEventListener("project", (e) => { sourceProject = e.detail; showSources(); });

function render(listing) {
  if (!listing || listing.rev <= rev) return; // an older listing arrived after a newer one
  rev = listing.rev;
  document.getElementById("folder").textContent = listing.folder;
  const files = listing.files;
  sheets.clear();
  for (const f of files) sheets.set(f.name, f);
  const done = files.filter((f) => f.done).length;
  document.getElementById("status").textContent = files.length === 0 ? "No media files in this folder." :
    done === files.length ? files.length + (files.length === 1 ? " media file" : " media files") :
      "Reading " + done + " of " + files.length + " files…";
  showSources();
}

async function load() {
  const r = await fetch("/api/media", { cache: "no-store" });
  if (r.ok) render(await r.json());
}

// yt is the YouTube dialog: off says why Sign in is off (before dalcy-ui answers, when it runs without
// --youtube-client (404), or when it did not answer; the page asks again each time its event stream opens) and upOff
// why Upload is. Sign in asks dalcy-ui for Google's consent URL and goes there; Google sends the browser back. Upload
// sends the session's newest render; the page asks for its progress every 2 s while it runs. asked numbers the status
// requests: only the newest one's answer is shown. up is the last upload dalcy-ui reported.
const yt = { off: "The page is still loading.", upOff: "The page is still loading.", final: "", asked: 0 };
async function loadYouTube() {
  const n = ++yt.asked;
  const r = await fetch("/api/youtube", { cache: "no-store" }).catch(() => null);
  const got = r && r.ok ? await r.json().catch(() => null) : null;
  if (n !== yt.asked) return;
  if (got || (r && r.status === 404)) yt.starting = false;
  yt.off = got ? "" : r && r.status === 404 ? "dalcy-ui runs without --youtube-client." :
    "dalcy-ui did not say whether YouTube is set up; the page asks again when it reconnects.";
  // When dalcy-ui does not answer, the last upload seen stays, so the page keeps asking while it runs.
  const st = got || {}, up = yt.up = got ? st.upload : r && r.status === 404 ? null : yt.up;
  const line = document.getElementById("youtube-upload-state");
  yt.upOff = yt.off || (!st.signed_in ? "Sign in to YouTube first." : !st.final ? "Render the video first." :
    up && up.state === "uploading" ? "An upload is running." : "");
  const busy = up && up.state === "uploading";
  document.getElementById("youtube-signed-out").hidden = !!st.signed_in;
  document.getElementById("youtube-signed-in").hidden = !st.signed_in;
  document.getElementById("youtube-needs-render").hidden = !st.signed_in || !!st.final || !!busy;
  document.getElementById("youtube-form").hidden = !st.signed_in || !st.final || !!busy;
  document.getElementById("youtube-state").textContent = st.problem || (st.signed_in ?
    (st.identity ? "Signed in as " + st.identity : "Signed in (name unavailable)") : "");
  line.textContent = !up ? (yt.starting ? "Waiting for upload status." : st.final ? "Uploads " + st.final + "." : "") : up.state === "uploading" ?
    "Uploading " + up.name + ": " + size(up.sent) + " of " + size(up.total) + "." :
    up.state === "failed" ? "Upload of " + up.name + " failed: " + up.error : "Uploaded " + up.name + ": ";
  if (up && up.state === "done") line.append(Object.assign(el("a", "", up.url), { href: up.url }));
  clearTimeout(yt.poll); // one poll, whichever call started it
  if (yt.starting || (up && up.state === "uploading")) yt.poll = setTimeout(loadYouTube, 2000);
  if (typeof controls === "function") controls(); // timeline.js may not have loaded yet
}
async function youTubeUpload() {
  const r = await post("/api/youtube/upload", { title: $("youtube-title").value,
    description: $("youtube-description").value, privacy: $("youtube-privacy").value,
    made_for_kids: $("youtube-kids").checked, paid_placement: $("youtube-paid").checked }).catch(() => null);
  if (r && !r.ok) $("youtube-upload-state").textContent = "Upload refused: " + (await r.text()).trim();
  else if (!r) $("youtube-upload-state").textContent = "dalcy-ui did not answer; try again.";
  if (r && r.ok) { yt.starting = true; yt.up = null; loadYouTube(); }
}
async function youTubeSignOut() {
  const r = await post("/api/youtube/signout", {}).catch(() => null);
  if (!r || !r.ok) $("youtube-state").textContent = r ? (await r.text()).trim() : "Sign out failed; try again.";
  else loadYouTube();
}
document.getElementById("youtube-title").addEventListener("input", (e) => {
  document.getElementById("youtube-count").textContent = String(e.target.value.length);
});
async function youTubeSignIn() {
  const r = await post("/api/youtube/signin", {}).catch(() => null);
  const url = r && r.ok ? (await r.json()).url : "";
  if (url) location.assign(url);
  else if (!r || !r.ok) $("youtube-state").textContent = "dalcy-ui did not start the sign-in; try again.";
}

const projectPicker = { version: "", active: "", asked: 0, creating: false, changed: false, navigating: false, demo: false,
  managed: null,
  previousDemoVersion: "" };
const projectSelect = document.getElementById("project-select");
const deleteDialog = document.getElementById("project-delete-dialog");

let demoCopyWait = null;
async function ensureDemoCopy() {
  if (demoCopyWait) return demoCopyWait;
  demoCopyWait = (async () => {
    if (!tl.csrf || !tl.token) await renew();
    if (!tl.projectVersion) return;
    if (projectPicker.managed === false) return;
    const catalog = await fetch("/api/projects", { cache: "no-store" });
    const mode = catalog.headers.get("X-Dalcy-Project-Mode");
    if (mode === "fixed") { projectPicker.managed = false; return; }
    if (mode === "managed") projectPicker.managed = true;
    if (!catalog.ok) throw new Error("dalcy-ui could not list projects.");
    const state = await catalog.json();
    if (state.version !== tl.projectVersion) {
      projectVersionChanged();
      throw new Error("The active project changed.");
    }
    projectPicker.active = state.active;
    projectPicker.demo = !!state.projects.find((p) => p.id === state.active)?.demo;
    if (!projectPicker.demo) return;
    stopViewerRequests();
    events.close();
    let copied = false;
    try {
      const r = await post("/api/projects/copy-demo", {});
      if (!r.ok) throw new Error((await r.text()).trim());
      copied = true;
      const version = r.headers.get("X-Dalcy-Project");
      projectPicker.previousDemoVersion = tl.projectVersion;
      projectPicker.version = tl.projectVersion = version;
      projectPicker.demo = false;
      tl.csrf = ""; tl.token = 0; tl.tokenWait = null; tl.project = null; tl.rev = 0;
      rev = 0; dw.st = null; pl.rev = -1;
      Object.assign(vw, { jobs: [], jobsRev: 0, revision: "", preview: null, shown: null, previous: null,
        agentID: null, seenAgent: null, final: null, render: null, err: "", finalErr: "",
        jobsLive: false, previewAck: 0, previewChecked: 0, previewRejected: 0, progressive: null, coverage: null,
        resumeFrame: null, coverageNotice: "", seekTarget: null, restoreRevision: "", cacheCheckedRevision: "",
        savedSegments: [], timelineScrubbing: false, coverageLabelKey: "", videoSource: "" });
      await loadProjects();
      for (let i = 0; i < 100 && !tl.project; i++) {
        await loadProject();
        if (!tl.project) await new Promise((resolve) => setTimeout(resolve, 50));
      }
      if (!tl.project) throw new Error("The copied project did not finish opening.");
      document.getElementById("project-status").textContent = "Made " +
        projectSelect.selectedOptions[0].textContent + "; the demo stays original.";
    } finally {
      if (!tl.ended) {
        vw.requestsPaused = false;
        events.reopen();
        if (copied) {
          vw.restoreRevision = "";
          previewLive();
        }
      }
      if (!copied) loadProjects();
    }
  })();
  try { return await demoCopyWait; } finally { demoCopyWait = null; }
}

function reloadProject() {
  if (projectPicker.navigating) return;
  projectPicker.navigating = true;
  if (typeof stopViewerRequests === "function") stopViewerRequests();
  events.close();
  location.replace("/");
}

function projectVersionChanged() {
  projectPicker.changed = true;
  // The catalog can reach this page before Create answers.
  if (!projectPicker.creating) reloadProject();
}

function observeProject(version) {
  if (projectPicker.navigating) return false;
  if (version && version === projectPicker.previousDemoVersion) return false;
  if (version && projectPicker.version && version !== projectPicker.version) {
    projectVersionChanged();
    return false;
  }
  projectPicker.version ||= version || "";
  return true;
}

async function loadProjects() {
  if (projectPicker.managed === false) return;
  const asked = ++projectPicker.asked;
  try {
    const r = await fetch("/api/projects", { cache: "no-store" });
    const mode = r.headers.get("X-Dalcy-Project-Mode");
    if (mode === "fixed") { projectPicker.managed = false; return; }
    if (mode === "managed") projectPicker.managed = true;
    if (!r.ok) throw new Error("dalcy-ui could not list projects.");
    const state = await r.json();
    if (asked !== projectPicker.asked || !observeProject(state.version)) return;
    projectPicker.active = state.active;
    projectPicker.demo = !!state.projects.find((p) => p.id === state.active)?.demo;
    projectSelect.replaceChildren(...state.projects.map(({ id, name, demo, launch }) => {
      const option = el("option", "", name + (demo ? " (demo)" : ""));
      option.value = id;
      if (launch) option.dataset.launch = "true";
      return option;
    }));
    if (!state.active) {
      const message = state.projects.length ? "Choose a project" : "No projects";
      projectSelect.prepend(Object.assign(el("option", "", message), { value: "" }));
    }
    projectSelect.value = projectPicker.active;
    document.body.classList.toggle("no-active-project", !state.active);
    document.getElementById("project-picker").hidden = false;
    if (typeof controls === "function") controls();
  } catch (err) {
    if (asked === projectPicker.asked) document.getElementById("project-status").textContent = err.message;
  }
}

async function changeProject(send, action) {
  projectPicker.creating = action === "create";
  tl.projectChanging = true;
  controls();
  const status = document.getElementById("project-status");
  status.textContent = "";
  try {
    const r = await send();
    if (!r.ok) throw new Error((await r.text()).trim());
    if (action === "rename") await loadProjects();
    else reloadProject();
  } catch (err) {
    status.textContent = err.message;
  } finally {
    projectPicker.creating = false;
    if (projectPicker.changed) reloadProject();
    tl.projectChanging = false;
    projectSelect.value = projectPicker.active;
    controls();
  }
}

projectSelect.addEventListener("change", () => {
  const id = projectSelect.value;
  if (!projectSelect.disabled && id !== projectPicker.active) changeProject(() => post("/api/projects/switch", { id }), "switch");
});

function createProject() {
  const now = new Date();
  const today = new Date(now.getTime() - now.getTimezoneOffset() * 60000).toISOString().slice(0, 10);
  const name = prompt("New project name", today);
  if (name !== null) changeProject(() => post("/api/projects/create", { name }), "create");
}

function renameProject() {
  const id = projectPicker.active;
  const name = prompt("Rename project", projectSelect.selectedOptions[0]?.textContent.replace(/ \(demo\)$/, "") || "");
  if (name !== null) changeProject(async () => {
    await ensureDemoCopy();
    return post("/api/projects/rename", { id: projectPicker.active || id, name });
  }, "rename");
}

function showDeleteProject() {
  if (!projectPicker.active || projectPicker.active === "/" || projectPicker.demo) return;
  deleteDialog.dataset.project = projectPicker.active;
  const option = projectSelect.selectedOptions[0], name = "“" + option.textContent + "”";
  const launch = option.dataset.launch === "true";
  document.getElementById("project-delete-title").textContent = launch ? "Project cannot be deleted" : "Delete project?";
  document.getElementById("project-delete-message").textContent =
    name + (launch ? " is the project this server starts from." : " will go to the trash on this PC.");
  document.getElementById("project-delete-cancel").textContent = launch ? cancelNames.refused : cancelNames.ask;
  deleteDialog.showModal();
}

function confirmDeleteProject() {
  if (!deleteDialog.open) return;
  const id = deleteDialog.dataset.project;
  deleteDialog.close();
  if (id === projectPicker.active && projectSelect.selectedOptions[0]?.dataset.launch !== "true" &&
      !projectPicker.navigating && !tl.projectChanging) {
    changeProject(() => post("/api/projects/delete", { id }), "delete");
  }
}

const events = (() => {
  let stream = new EventSource("/api/events?page=media");
  const listeners = [];
  const listen = (source, name, fn) => source.addEventListener(name, (e) => {
    if (source === stream) return fn(e);
  });
  return {
    addEventListener: (name, fn) => { listeners.push([name, fn]); if (stream) listen(stream, name, fn); },
    close: () => { const previous = stream; stream = null; previous?.close(); },
    reopen: () => {
      stream = new EventSource("/api/events?page=media");
      for (const [n, f] of listeners) listen(stream, n, f);
    },
    get readyState() { return stream?.readyState ?? EventSource.CLOSED; },
  };
})();
events.addEventListener("project-open", (e) => { if (observeProject(JSON.parse(e.data))) loadProjects(); });
events.addEventListener("project-changed", (e) => reloadProject(JSON.parse(e.data)));
events.addEventListener("projects", loadProjects);
document.addEventListener("project-version-changed", projectVersionChanged);
events.addEventListener("media", (e) => render(JSON.parse(e.data)));
events.addEventListener("open", load);
events.addEventListener("open", loadYouTube);
// sessionEnded says the session ended: dalcy-ui said so on the stream, as it does when it stops, or refused the stream.
function sessionEnded() {
  events.close();
  const s = document.getElementById("status");
  s.textContent = "The dalcy-ui session ended. Start dalcy-ui again.";
  s.className = "ended"; // shown even in the one-line header of a phone on its side
  if (typeof tl === "object") {
    tl.ended = true;
    if (typeof stopViewerRequests === "function") stopViewerRequests();
    controls();
  }
}
events.addEventListener("ended", sessionEnded);
events.addEventListener("error", () => { if (events.readyState === EventSource.CLOSED) sessionEnded(); });
load();
