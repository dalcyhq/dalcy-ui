"use strict";

// Plan cards (design section 3.4). The server sends the session's cards, numbered by rev, as a "plans" event each time
// they change; the page also loads them at start and on reconnect. A card shows dalcy's plan of a user action or of
// Claude's propose_plan: its steps with their coordinates, the YAML diff, a still before and after it, a draft on
// request, and where Apply stands. The user actions (Cut, Grade and the clip shortcuts) make plans through the server.

// pl is the cards shown, the buttons of the cards (controls() sets them), and the number of the newest card request,
// whose refusal, if any, the plans line shows.
const pl = { cards: [], rev: -1, buttons: [], last: 0, nodes: new Map() };

const planStates = {
  making: "dalcy is making the plan…", previewing: "dalcy is making the preview…",
  ready: "Apply changes the project. It cannot be undone yet.",
  discarded: "This preview was thrown away; preview again.", changed: "Files changed since this preview; preview again.",
  applying: "Applying…", applied: "Applied.", stale: "The project changed; rebuild this plan.", failed: "dalcy failed.",
};

// showPlans takes a card list from GET /api/plans or a plans event, unless the page already has a newer one.
function showPlans(list) {
  if (!list || list.rev <= pl.rev) return;
  const picker = $("review-card"), selected = picker.value;
  const changedKeys = pl.cards.map((c) => c.key).join() !== list.cards.map((c) => c.key).join();
  [pl.cards, pl.rev] = [list.cards, list.rev];
  const keys = new Set(pl.cards.map((c) => c.key));
  for (const [key, parts] of pl.nodes) {
    if (keys.has(key)) continue;
    parts.li.remove();
    pl.nodes.delete(key);
  }
  for (const c of pl.cards) {
    const parts = pl.nodes.get(c.key) || makeCard(c.key);
    updateCard(parts, c);
  }
  if (changedKeys) {
    picker.replaceChildren(...pl.cards.map((c) => Object.assign(tag("option", "", c.name), { value: c.key })));
    const keep = $("plan-review").open && pl.cards.some((c) => String(c.key) === selected);
    picker.value = keep ? selected : String(pl.cards.at(-1)?.key ?? "");
  }
  $("review-picker").hidden = pl.cards.length < 2;
  $("review-empty").hidden = pl.cards.length > 0;
  const latest = pl.cards.at(-1);
  $("chat-proposal").hidden = !latest;
  $("chat-proposal-title").textContent = latest?.name || "";
  pl.buttons = [...$("plans").querySelectorAll("button")];
  selectReviewCard();
}

function makeCard(key) {
  const li = tag("li", "card plan why-scope"), title = tag("h3"), status = tag("p", "plan-status");
  status.setAttribute("role", "status");
  const steps = tag("ol", "steps"), diff = tag("details"), preview = split();
  const draft = Object.assign(tag("video"), { controls: true, muted: true, playsInline: true });
  diff.append(tag("summary", "", "Project file changes"), tag("pre", "diff"));
  const buttons = tag("div", "tools plan-actions");
  for (const [action, text] of [["plan-apply", "Apply"], ["plan-draft", "Draft"], ["plan-preview", "Preview again"],
    ["plan-discard", "Discard"], ["plan-rebuild", "Rebuild"]]) {
    const b = tag("button", "", text);
    b.type = "button";
    Object.assign(b.dataset, { action, key });
    buttons.append(b);
  }
  li.append(title, status, preview, draft, steps, diff, buttons, tag("p", "why note-line"));
  $("plans").append(li);
  const parts = { li, title, status, steps, diff, preview, draft, rebuild: buttons.lastChild, card: {} };
  pl.nodes.set(key, parts);
  return parts;
}

// Keep the split input, draft and action buttons mounted while server updates change the card's state.
function updateCard(parts, c) {
  const { li, title, status, steps, diff, preview, draft, rebuild, card } = parts;
  li.className = "card plan why-scope " + c.state;
  title.textContent = c.name + (c.origin === "agent" ? " · from Claude" : "");
  const text = planStates[c.state] + (c.note ? " " + c.note : "");
  if (status.textContent !== text) status.textContent = text;
  if (JSON.stringify(card.steps) !== JSON.stringify(c.steps)) {
    steps.replaceChildren(...(c.steps || []).map((s, i) => tag("li", "", T.stepLabel(s, i))));
  }
  if (JSON.stringify(card.project) !== JSON.stringify(c.project)) {
    const [was, now] = (c.project || ["", ""]).map((t) => t.split("\n"));
    diff.lastChild.replaceChildren(...T.lineDiff(was, now).filter((l) => l[0] !== " ").map((l) =>
      tag("span", l[0] === "+" ? "add" : "del", l + "\n")));
  }
  preview.hidden = !(c.before && c.after);
  const [before, after] = preview.querySelectorAll("img");
  if (c.before && c.before !== card.before) before.src = c.before;
  if (c.after && c.after !== card.after) after.src = c.after;
  before.alt = "Before the plan, program frame " + c.frame;
  draft.hidden = !c.draft;
  if (c.draft && c.draft !== card.draft) draft.src = c.draft;
  if (!c.draft && card.draft) { draft.removeAttribute("src"); draft.load(); }
  rebuild.hidden = !(c.state === "stale" && c.origin === "agent");
  parts.card = c;
}

function selectReviewCard() {
  const selected = $("review-card").value;
  for (const [key, { li, draft }] of pl.nodes) {
    li.hidden = String(key) !== selected;
    if (li.hidden) draft.pause();
  }
  controls();
}

function openPlanReview() {
  const latest = pl.cards.at(-1);
  if (!latest) return;
  $("review-card").value = String(latest.key);
  $("plan-review").showModal();
  selectReviewCard();
}

function split() {
  const box = tag("div", "split"), range = tag("input");
  box.append(tag("img"), Object.assign(tag("img", "after"), { alt: "After the plan" }));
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
  if (seq === pl.last) $("plans-note").textContent = $("review-note").textContent = msg;
}

// planAction runs a card button: the request goes with the card's key, and Apply with the candidate the card shows.
function planAction(b) {
  const c = pl.cards.find((x) => String(x.key) === b.dataset.key);
  const act = b.dataset.action.slice(5);
  if (!c) return;
  if (act === "rebuild") {
    $("plan-review").close();
    showPane("chat");
    sendChat("Rebuild your plan \"" + c.name + "\" at the new revision; the project changed.",
      { value: "" }); // the drawer's own draft stays
  } else planWrite(act === "draft" ? "preview" : act, { key: c.key, candidate: c.candidate,
    what: act === "draft" ? "draft" : "still" });
}

async function loadPlans() {
  const r = await fetch("/api/plans", { cache: "no-store" });
  if (r.ok) showPlans(await r.json());
}

function startPlans() {
  $("review-card").addEventListener("change", selectReviewCard);
  $("plan-review").addEventListener("close", () => {
    for (const { draft } of pl.nodes.values()) draft.pause();
  });
  document.addEventListener("input", (e) => { // a split's line follows its range; the trim length sets the shortcuts
    if (e.target.dataset?.split !== undefined) e.target.parentNode.style.setProperty("--at", e.target.value + "%");
    if (e.target.id === "trim-n") controls();
  });
  events.addEventListener("plans", (e) => showPlans(JSON.parse(e.data)));
  events.addEventListener("open", loadPlans);
  loadPlans();
}

if (typeof module !== "object") startPlans();
