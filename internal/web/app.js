"use strict";

// The media page: one card per file with dalcy probe's facts and the file's dalcy sheet. The server sends the whole
// listing as a "media" event each time something changes; the page also loads it once on start and on reconnect.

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

function rate(v) {
  const fps = v.rate_num / v.rate_den;
  return (Number.isInteger(fps) ? fps : fps.toFixed(3)) + " fps";
}

function el(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

function facts(f) {
  const out = [size(f.size)];
  const p = f.probe;
  if (!p) return out;
  out.push(length(p.duration_s));
  if (p.video) out.push(p.video.width + "×" + p.video.height, rate(p.video), p.video.codec);
  if (p.audio) out.push(p.audio.codec + " " + p.audio.sample_rate / 1000 + " kHz " + p.audio.channels + " ch");
  return out;
}

function card(f) {
  const li = el("li", "file");
  const thumb = el("div", "thumb");
  if (f.sheet) {
    const img = el("img");
    img.src = f.sheet;
    img.alt = "Sheet of " + f.name;
    Object.assign(img.dataset, { action: "open-sheet", file: f.name });
    thumb.append(img);
  } else {
    const wait = f.probe ? "making sheet…" : "reading…";
    thumb.append(el("span", "note", f.error || f.sheet_error || (f.done ? "no picture" : wait)));
  }
  const info = el("div", "info");
  info.append(el("h2", "", f.name));
  const ul = el("ul", "facts");
  for (const x of facts(f)) ul.append(el("li", "", x));
  info.append(ul);
  if (f.error) info.append(el("p", "error", f.error));
  li.append(thumb, info);
  return li;
}

function openSheet(f) {
  document.getElementById("viewer-title").textContent = f.name;
  document.getElementById("viewer-img").src = f.sheet;
  document.getElementById("viewer").show(); // not modal: the drawer and the command bar stay usable
}

// The import block adds the picked files to the folder one at a time through upload(), each with its progress and
// outcome. dalcy-ui then lists, probes and sheets each file as it arrives. controls() turns the picker off while
// files go up.
const im = { busy: false };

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

function render(listing) {
  if (!listing || listing.rev <= rev) return; // an older listing arrived after a newer one
  rev = listing.rev;
  document.getElementById("folder").textContent = listing.folder;
  const files = listing.files;
  sheets.clear();
  for (const f of files) sheets.set(f.name, f);
  document.getElementById("files").replaceChildren(...files.map(card));
  const done = files.filter((f) => f.done).length;
  document.getElementById("status").textContent = files.length === 0 ? "No media files in this folder." :
    done === files.length ? files.length + " media files" : "Reading " + done + " of " + files.length + " files…";
}

async function load() {
  const r = await fetch("/api/media", { cache: "no-store" });
  if (r.ok) render(await r.json());
}

const events = new EventSource("/api/events?page=media");
events.addEventListener("media", (e) => render(JSON.parse(e.data)));
events.addEventListener("open", load);
// sessionEnded says the session ended: dalcy-ui said so on the stream, as it does when it stops, or refused the stream.
function sessionEnded() {
  events.close();
  const s = document.getElementById("status");
  s.textContent = "The dalcy-ui session ended. Start dalcy-ui again.";
  s.className = "ended"; // shown even in the one-line header of a phone on its side
  if (typeof tl === "object") {
    tl.ended = true;
    controls();
  }
}
events.addEventListener("ended", sessionEnded);
events.addEventListener("error", () => { if (events.readyState === EventSource.CLOSED) sessionEnded(); });
load();
