"use strict";

// Plan cards (design section 3.4). The server sends the session's cards, numbered by rev, as a "plans" event each time
// they change; the page also loads them at start and on reconnect. A card shows dalcy's plan of a user action or of
// Claude's propose_plan: its steps with their coordinates, the YAML diff, a still before and after it, a draft on
// request, and where Apply stands. The user actions (Cut, Grade and the clip shortcuts) make plans through the server.

// pl is the cards shown, the buttons of the cards (controls() sets them), and the number of the newest card request,
// whose refusal, if any, the plans line shows.
const pl = { cards: [], rev: -1, buttons: [], last: 0 };

const planStates = {
  making: "dalcy is making the plan…", previewing: "dalcy is making the preview…",
  ready: "Apply changes the project. It cannot be undone yet.",
  discarded: "This preview was thrown away; preview again.", changed: "Files changed since this preview; preview again.",
  applying: "Applying…", applied: "Applied.", stale: "The project changed; rebuild this plan.", failed: "dalcy failed.",
};

// showPlans takes a card list from GET /api/plans or a plans event, unless the page already has a newer one.
function showPlans(list) {
  if (!list || list.rev <= pl.rev) return;
  [pl.cards, pl.rev, pl.buttons] = [list.cards, list.rev, []];
  $("plans").replaceChildren(...pl.cards.map((c) => {
    const li = tag("li", "card plan why-scope " + c.state);
    li.append(tag("h2", "", c.name + (c.origin === "agent" ? " · from Claude" : "")),
      tag("p", "note", planStates[c.state] + (c.note ? " " + c.note : "")));
    const steps = tag("ol", "steps");
    steps.append(...(c.steps || []).map((s, i) => tag("li", "", T.stepLabel(s, i))));
    const diff = tag("details");
    diff.append(tag("summary", "", "Project file changes"), tag("pre", "diff"));
    const [was, now] = (c.project || ["", ""]).map((t) => t.split("\n"));
    diff.lastChild.append(...T.lineDiff(was, now).filter((l) => l[0] !== " ").map((l) =>
      tag("span", l[0] === "+" ? "add" : "del", l + "\n")));
    li.append(steps, diff);
    if (c.before && c.after) li.append(split(c));
    if (c.draft) li.append(Object.assign(tag("video"), { src: c.draft, controls: true, muted: true }));
    li.append(tag("p", "why note-line"));
    for (const [action, text] of [["plan-apply", "Apply"], ["plan-draft", "Draft"], ["plan-preview", "Preview again"],
      ["plan-discard", "Discard"], ["plan-rebuild", "Rebuild"]]) {
      if (action === "plan-rebuild" && !(c.state === "stale" && c.origin === "agent")) continue;
      const b = tag("button", "", text);
      b.type = "button";
      Object.assign(b.dataset, { action, key: c.key });
      pl.buttons.push(b);
      li.append(b);
    }
    return li;
  }));
  controls();
}

// split is the before and after stills of a card, stacked: the range moves the line between them.
function split(c) {
  const box = tag("div", "split"), range = tag("input");
  box.append(Object.assign(tag("img"), { src: c.before, alt: "Before the plan, program frame " + c.frame }),
    Object.assign(tag("img", "after"), { src: c.after, alt: "After the plan" }));
  Object.assign(range, { type: "range", min: 0, max: 100, value: 50, ariaLabel: "Before and after" });
  range.dataset.split = "";
  box.append(range);
  return box;
}

// planWhy is the reason a card button is off, or "" when it is on; Rebuild is a chat message, off when sending is.
function planWhy(b, ask, send) {
  const c = pl.cards.find((x) => String(x.key) === b.dataset.key) || {};
  const busy = c.state === "making" || c.state === "previewing" || c.state === "applying";
  return ask || {
    "plan-apply": c.state === "ready" || c.state === "changed" ? "" : planStates[c.state],
    "plan-draft": c.state === "ready" && !c.draft ? "" : c.draft ? "The draft is shown." : planStates[c.state],
    "plan-preview": busy || c.state === "applied" || c.state === "stale" || !c.plan ? planStates[c.state] : "",
    "plan-discard": busy ? planStates[c.state] : "", "plan-rebuild": send,
  }[b.dataset.action] || "";
}

// userPlans are the reasons and plans of the user actions, from the timeline's selection: Cut and Grade act on the
// marked range in program frames, and the clip shortcuts on the selected clip by the shortcut rule.
function userPlans() {
  const c = check(), m = tl.st.mark, n = Number($("trim-n").value);
  const a = c && m[0] !== null && m[1] !== null ? T.toProgram(c.steps, m[0]) : null;
  const b = a !== null ? T.toProgram(c.steps, m[1] - 1) : null;
  const range = !c ? "There is no project." : a === null || b === null ?
    "Mark a range with I and O that no op has cut." : "";
  const out = { "plan-cut": { why: range, name: "cut program frames " + a + "–" + (b + 1) + " from every track",
    ops: [{ op: "range.cut", from: a + "f", to: b + 1 + "f" }] }, "grade-form": { why: range,
    name: "grade program frames " + a + "–" + (b + 1), ops: [{ op: "layer.add", id: "grade-" + ids.next(),
      from: a + "f", to: b + 1 + "f", effects: [{ color: Object.fromEntries(["contrast", "gamma", "saturation"]
        .map((k) => [k, Number($("grade-" + k).value)])) }] }] } };
  for (const kind of ["delete", "head", "tail"]) {
    const clip = c && tl.selClip && c.clips.find((x) => T.sameClip(x, tl.selClip));
    const r = clip ? T.shortcut(c, tl.project.pinned, clip, kind, n) : {};
    out["shortcut-" + kind] = { offer: r.why, name: r.name, ops: [{ op: "range.cut", from: r.from + "f",
      to: r.to + "f" }], why: !clip ? "Select a clip." : kind !== "delete" && !(n > 0) ? "Trim by at least 1 frame." : "" };
  }
  return out;
}

// makePlan asks the server for the plan of a user action, at the loaded revision and the playhead's program frame.
function makePlan(action) {
  const u = userPlans()[action], c = check();
  if (!u || u.why || !c) return;
  $("edit-tools").close();
  planWrite("", { name: u.name, revision: c.revision, frame: program() || 0, ops: u.ops });
}

// planWrite sends a card request (route "" makes a plan; preview, apply or discard acts on a card) with the next
// number and shows dalcy-ui's refusal of the newest one.
async function planWrite(route, body) {
  const seq = pl.last = ids.next();
  let msg = "";
  try {
    const r = await post("/api/plan" + (route && "/" + route), { ...body, seq });
    if (!r.ok && !refused(r)) msg = (await r.text()).trim();
  } catch (err) {
    msg = err.message;
  }
  if (seq === pl.last) $("plans-note").textContent = msg;
}

// planAction runs a card button: the request goes with the card's key, and Apply with the candidate the card shows.
function planAction(b) {
  const c = pl.cards.find((x) => String(x.key) === b.dataset.key);
  const act = b.dataset.action.slice(5);
  if (!c) return;
  if (act === "rebuild") sendChat("Rebuild your plan \"" + c.name + "\" at the new revision; the project changed.",
    { value: "" }); // the drawer's own draft stays
  else planWrite(act === "draft" ? "preview" : act, { key: c.key, candidate: c.candidate,
    what: act === "draft" ? "draft" : "still" });
}

async function loadPlans() {
  const r = await fetch("/api/plans", { cache: "no-store" });
  if (r.ok) showPlans(await r.json());
}

function startPlans() {
  document.addEventListener("input", (e) => { // a split's line follows its range; the trim length sets the shortcuts
    if (e.target.dataset?.split !== undefined) e.target.parentNode.style.setProperty("--at", e.target.value + "%");
    if (e.target.id === "trim-n") controls();
  });
  events.addEventListener("plans", (e) => showPlans(JSON.parse(e.data)));
  events.addEventListener("open", loadPlans);
  loadPlans();
}

if (typeof module !== "object") startPlans();
