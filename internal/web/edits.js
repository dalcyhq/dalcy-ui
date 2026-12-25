"use strict";

// Each op and each added track in the applied list can be turned off and on, or deleted. A turned-off edit stays in
// the list; dalcy-ui keeps it out of the project file, so previews and renders leave it out. "Undo last change" and
// "Redo" step through the applied plans and the chat agent's direct edits.

// editButtons is each button of a row: its key, its name and what it does. dalcy-ui reads the list as JSON and gives the
// names to the chat agent (web.Buttons).
const editButtons = [
  ["on", "On", "on an applied change, says that the change is on; a click turns it off"],
  ["off", "Off", "on an applied change, says that the change is off; a click turns it on"],
  ["delete", "Delete", "on an applied change, deletes the change after a question; this cannot be undone"]
];
const editNames = Object.fromEntries(editButtons);

// ed is the buttons of the list's rows (controls() sets them) and the change that is running.
const ed = { buttons: [], busy: false, seq: 0 };

// addedTrack names the track a history row says was added.
function addedTrack(row) {
  return /^track \d+: added name ([^,]+)/.exec(row.detail)?.[1];
}

// editRows gives the applied rows their edits and adds the turned-off ones, each at its place.
function editRows(items) {
  const p = tl.project || {}, c = check(), off = p.off || [], tracks = new Set(p.tracks || []);
  ed.buttons = [];
  const rows = items.map((item) => ({ ...item }));
  const stepRows = V.applied(c || {}, p.ops);
  let next = 0;
  for (const row of rows) {
    const step = stepRows[next];
    if (step && row.title === step.title && row.detail === step.detail) {
      row.edit = { op: c.steps[next++].index };
      continue;
    }
    const name = addedTrack(row);
    if (tracks.has(name)) row.edit = { track: name };
  }
  // A track that no history row names, as one of a project the app did not make, gets a row of its own.
  const named = new Set([...rows.map(addedTrack), ...off.map((e) => e.name)]);
  if (c) rows.unshift(...[...tracks].filter((name) => !named.has(name))
    .map((name) => ({ title: "Track " + name, detail: "In the project file", edit: { track: name } })));
  for (const e of off) {
    const row = { title: e.title, detail: e.detail || "", edit: { key: e.key } };
    if (e.kind === "track") {
      const i = rows.findIndex((r) => addedTrack(r) === e.name);
      if (i >= 0) rows[i].edit = row.edit;
      else rows.push(row);
      continue;
    }
    const i = rows.findIndex((r) => r.edit?.op !== undefined && r.edit.op >= e.at);
    rows.splice(i < 0 ? rows.length : i, 0, row);
  }
  return rows;
}

function editControls(li, edit, title) {
  const off = edit.key !== undefined, box = el("div", "edit-buttons");
  li.classList.toggle("edit-off", off);
  for (const [action, text, label] of [
    ["edit-toggle", off ? editNames.off : editNames.on, (off ? "Turn on " : "Turn off ") + title],
    ["edit-delete", editNames.delete, "Delete " + title],
  ]) {
    const b = el("button", "", text);
    b.type = "button";
    Object.assign(b.dataset, { action, title, detail: li.querySelector(".facts-line").textContent });
    for (const [k, v] of Object.entries(edit)) b.dataset[k] = v;
    b.setAttribute("aria-label", label);
    if (action === "edit-toggle") b.setAttribute("aria-pressed", String(!off));
    ed.buttons.push(b);
    box.append(b);
  }
  li.append(box);
}

async function editAction(b) {
  const d = b.dataset, off = d.key !== undefined;
  const action = d.action === "edit-delete" ? "delete" : off ? "on" : "off";
  if (action === "delete" && !confirm("Delete \"" + d.title + "\"?")) return;
  const body = { action, revision: check()?.revision, seq: ++ed.seq, title: d.title, detail: d.detail };
  if (off) body.key = d.key;
  else if (d.op !== undefined) body.op = Number(d.op);
  else body.track = d.track;
  await sendEdit(body);
}

function stepAction(action) {
  return sendEdit({ action, revision: check()?.revision, seq: ++ed.seq });
}

async function sendEdit(body) {
  ed.busy = true;
  $("edits-note").textContent = "";
  controls();
  try {
    const r = await post("/api/edits", body);
    if (refused(r)) $("edits-note").textContent = "Not changed; try again.";
    else if (!r.ok) $("edits-note").textContent = (await r.text()).trim();
    if (r.ok || r.status === 409) await loadProject();
  } catch (err) {
    $("edits-note").textContent = err.message;
  } finally {
    ed.busy = false;
    controls();
  }
}
