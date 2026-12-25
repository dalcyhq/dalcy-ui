"use strict";

// Plan cards (design section 3.4). The server sends the session's cards, numbered by rev, as a "plans" event each time
// they change; the page also loads them at start and on reconnect. A card shows dalcy's plan of a user action or of
// Claude's propose_plan: its steps with their coordinates, the YAML diff, a still before and after it, a draft on
// request, and where Apply stands. The user actions (Cut, Grade and the clip shortcuts) make plans through the server.

// pl is the cards shown, the buttons of the cards (controls() sets them), and the number of the newest card request,
// whose refusal, if any, the plans line shows.
const pl = { cards: [], rev: -1, buttons: [], last: 0, nodes: new Map(), applying: null, unconfirmed: null,
  refreshing: false };

// planButtons is each card button's action, its name and what it does. dalcy-ui reads the list as JSON and gives the names
// to the chat agent (web.Buttons).
const planButtons = [
  ["plan-apply", "Apply", "in a plan, changes the project as the plan says"],
  ["plan-draft", "Draft", "in a plan, renders a short playable video of the change"],
  ["plan-preview", "Preview again", "in a plan, makes the pictures before and after the change again"],
  ["plan-discard", "Discard", "removes the plan and leaves the project as it is"],
  ["plan-refresh", "Check apply status", "asks whether an Apply without an answer changed the project"],
  ["plan-rebuild", "Rebuild", "asks the chat agent for the plan again after the project changed"]
];

// reviewButtons is the button below the chat that opens the plans, by the state of the newest plan.
const reviewButtons = [
  ["ready", "Review plans", "opens the plans with their changes and pictures"],
  ["applying", "View apply progress", "opens the plans while a plan is being applied"],
  ["applied", "View applied plan", "opens the plans after the newest one was applied"],
  ["unconfirmed", "Review apply status", "opens the plans when it is not known whether Apply changed the project"]
];
const reviewNames = Object.fromEntries(reviewButtons);

const planStates = {
  making: "dalcy is making the plan…", previewing: "dalcy is making the preview…",
  ready: "Apply changes the project. Undo last change can take it back until the project changes again.",
  discarded: "This preview was thrown away; preview again.", changed: "Files changed since this preview; preview again.",
  applying: "Applying…", applied: "Applied.", stale: "The project changed; rebuild this plan.", failed: "dalcy failed.",
  unconfirmed: "Apply outcome is unknown. Check its status.",
};

function planState(c) {
  if (pl.unconfirmed && pl.unconfirmed.key === c.key) return "unconfirmed";
  return pl.applying && pl.applying.key === c.key ? "applying" : c.state;
}

function applyingPlan() {
  return pl.applying !== null || pl.unconfirmed !== null || pl.cards.some((c) => c.state === "applying");
}

function applyFinished(cards, attempt) {
  const c = cards.find((card) => card.key === attempt.key);
  return c?.apply_request === attempt.id && ["applied", "changed", "failed", "stale"].includes(c?.state);
}

// showPlans takes a card list from GET /api/plans or a plans event, unless the page already has a newer one.
function showPlans(list) {
  if (!list) return;
  const older = list.rev < pl.rev, cards = older ? pl.cards : list.cards, refusal = list.apply_refusal;
  const finished = [pl.applying, pl.unconfirmed].filter((attempt) => attempt &&
    (applyFinished(cards, attempt) || (refusal && refusal.request === attempt.id)));
  if (finished.length) {
    if (finished.includes(pl.applying)) pl.applying = null;
    if (finished.includes(pl.unconfirmed)) pl.unconfirmed = null;
    showPlanNote(refusal && finished.some((a) => a.id === refusal.request && !applyFinished(cards, a)) ? refusal.note : "");
  }
  if (older) {
    for (const { key } of finished) showApplyStatus(key);
    return;
  }
  if (list.rev === pl.rev && !finished.length) return;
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
  showProposal();
  pl.buttons = [...$("plans").querySelectorAll("button")];
  selectReviewCard();
}

function showProposal() {
  const latest = pl.cards.at(-1);
  $("chat-proposal").hidden = !latest;
  $("chat-proposal-title").textContent = latest?.name || "";
  const state = latest && planState(latest);
  $("chat-proposal").querySelector("button").textContent = reviewNames[state] || reviewNames.ready;
}

function makeCard(key) {
  const li = tag("li", "card plan why-scope"), title = tag("h3"), status = tag("p", "plan-status"), warning = tag("p", "plan-warning");
  status.setAttribute("role", "status");
  const steps = tag("ol", "steps"), diff = tag("details"), preview = split();
  const draft = Object.assign(tag("video"), { controls: true, muted: true, playsInline: true });
  diff.append(tag("summary", "", "Project file changes"), tag("pre", "diff"));
  const buttons = tag("div", "tools plan-actions");
  for (const [action, text] of planButtons) {
    const b = tag("button", "", text);
    b.type = "button";
    Object.assign(b.dataset, { action, key });
    buttons.append(b);
  }
  li.append(title, status, warning, preview, draft, steps, diff, buttons, tag("p", "why note-line"));
  $("plans").append(li);
  const parts = { li, title, status, warning, steps, diff, preview, draft, rebuild: buttons.lastChild,
    refresh: buttons.querySelector('[data-action="plan-refresh"]'), card: {} };
  pl.nodes.set(key, parts);
  return parts;
}

// Keep the split input, draft and action buttons mounted while server updates change the card's state.
function updateCard(parts, c) {
  const { li, title, status, warning, steps, diff, preview, draft, rebuild, refresh, card } = parts;
  const state = planState(c);
  li.className = "card plan why-scope " + state;
  title.textContent = c.name + (c.origin === "agent" ? " · from chat" : "");
  const text = planStates[state] + (state === c.state && c.note ? " " + c.note : "");
  if (status.textContent !== text) status.textContent = text;
  warning.textContent = (c.warnings || []).join("\n");
  if (JSON.stringify([card.steps, card.changes]) !== JSON.stringify([c.steps, c.changes])) {
    steps.replaceChildren(...(c.changes || (c.steps || []).map((s, i) => T.stepLabel(s, i))).map((line) => tag("li", "", line)));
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
  refresh.hidden = state !== "applying" && state !== "unconfirmed";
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
  const state = planState(c);
  if (b.dataset.action === "plan-refresh") {
    if (pl.applying && !pl.applying.sent) return "Preparing the Apply request…";
    return pl.refreshing ? "Checking plan status…" : "";
  }
  const busy = state === "making" || state === "previewing" || state === "applying" || state === "unconfirmed";
  return ask || {
    "plan-apply": state === "ready" || state === "changed" ? (applyingPlan() ? "Check the other plan’s status first." : "") :
      planStates[state],
    "plan-draft": state === "ready" && !c.draft ? "" : c.draft ? "The draft is shown." : planStates[state],
    "plan-preview": busy || state === "applied" || state === "stale" || !c.plan ? planStates[state] : "",
    "plan-discard": busy ? planStates[state] : "", "plan-rebuild": send,
  }[b.dataset.action] || "";
}

// planWrite sends a card request (route "" makes a plan; preview, apply or discard acts on a card) with the next
// number and shows dalcy-ui's refusal of the newest one.
async function planWrite(route, body) {
  if (route === "apply" && applyingPlan()) return;
  const seq = pl.last = ids.next();
  let attempt = null;
  if (route === "apply") {
    const id = Array.from(crypto.getRandomValues(new Uint32Array(4)), (n) => n.toString(16).padStart(8, "0")).join("");
    attempt = { key: body.key, id, seq, sent: false };
    showApplyRequest(attempt);
  }
  let msg = "";
  try {
    const onSend = attempt && (() => { attempt.sent = true; controls(); });
    const r = await post("/api/plan" + (route && "/" + route), { ...body, seq, apply_request: attempt?.id },
      undefined, onSend);
    if (!r.ok && !refused(r)) msg = (await r.text()).trim();
  } catch (err) {
    msg = err.message;
  } finally {
    if (attempt && pl.applying !== attempt) {
      msg = null;
    } else if (attempt) {
      if (attempt.sent) {
        const status = await refreshApplyStatus(body.key);
        msg = status === null ? null : status || msg;
      }
      if (pl.applying === attempt) showApplyRequest(null);
    }
  }
  if (msg !== null && seq === pl.last) showPlanNote(msg);
}

function showPlanNote(msg) {
  $("plans-note").textContent = $("review-note").textContent = msg;
}

// planAction runs a card button: the request goes with the card's key, and Apply with the candidate the card shows.
function planAction(b) {
  const c = pl.cards.find((x) => String(x.key) === b.dataset.key);
  const act = b.dataset.action.slice(5);
  if (!c) return;
  if (act === "refresh") return checkApplyStatus(c.key);
  if (act === "rebuild") {
    $("plan-review").close();
    $("drawer-text").focus();
    sendChat("Rebuild your plan \"" + c.name + "\" at the new revision; the project changed.",
      { value: "" }); // the drawer's own draft stays
  } else planWrite(act === "draft" ? "preview" : act, { key: c.key, candidate: c.candidate,
    what: act === "draft" ? "draft" : "still" });
}

function showApplyRequest(attempt) {
  const key = (attempt || pl.applying).key;
  pl.applying = attempt;
  showApplyStatus(key);
}

function showApplyStatus(key) {
  const parts = pl.nodes.get(key);
  if (parts) updateCard(parts, parts.card);
  showProposal();
  controls();
}

async function refreshApplyStatus(key) {
  const active = () => [pl.applying, pl.unconfirmed].find((attempt) => attempt?.key === key);
  const attempt = active();
  const prior = pl.nodes.get(key)?.card;
  try {
    const note = await timed(async (signal) => {
      if (attempt?.sent) {
        const r = await post("/api/plan/apply-status", { key, seq: attempt.seq, apply_request: attempt.id }, signal);
        if (!r.ok) throw new Error((await r.text()).trim() || "dalcy-ui did not return the Apply status.");
        const list = await r.json();
        showPlans(list);
        return list.apply_refusal?.request === attempt.id ? list.apply_refusal.note : "";
      }
      if (!await loadPlans(signal)) throw new Error("dalcy-ui did not return the plan list.");
      return "";
    });
    if (attempt && active() !== attempt) return null;
    const c = pl.nodes.get(key)?.card;
    if (pl.unconfirmed === attempt && attempt && c?.state === "applying") {
      pl.unconfirmed = null;
    }
    return note;
  } catch (err) {
    const c = pl.nodes.get(key)?.card;
    if (active() !== attempt || !attempt && (prior?.state !== "applying" ||
        c?.state !== "applying" || c.apply_request !== prior.apply_request)) return null;
    if (!pl.unconfirmed || pl.unconfirmed.key === key) {
      pl.unconfirmed = attempt || { key, id: c.apply_request };
    }
    return "Could not refresh plan status. " + err.message;
  }
}

async function checkApplyStatus(key) {
  if (pl.refreshing) return;
  pl.refreshing = true;
  controls();
  const seq = pl.last = ids.next();
  const msg = await refreshApplyStatus(key);
  pl.refreshing = false;
  showApplyStatus(key);
  if (msg !== null && seq === pl.last) showPlanNote(msg);
}

async function loadPlans(signal) {
  const r = await fetch("/api/plans", { cache: "no-store", signal });
  if (!r.ok) return false;
  showPlans(await r.json());
  return true;
}

function startPlans() {
  $("review-card").addEventListener("change", selectReviewCard);
  $("plan-review").addEventListener("close", () => {
    for (const { draft } of pl.nodes.values()) draft.pause();
  });
  document.addEventListener("input", (e) => { // a split's line follows its range
    if (e.target.dataset?.split !== undefined) e.target.parentNode.style.setProperty("--at", e.target.value + "%");
  });
  events.addEventListener("plans", (e) => showPlans(JSON.parse(e.data)));
  events.addEventListener("open", () => loadPlans());
  loadPlans();
}

if (typeof module !== "object") startPlans();
