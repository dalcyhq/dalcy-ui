"use strict";

// Chat state is streamed by revision. The optional point is a program time from the shown preview.
const dw = { st: null, missing: false, point: null, cards: [], confirm: false, clearing: null, switching: null };
const FOLLOW_PX = 48; // how near the end a scrolled chat counts as at the end
const busy = { since: 0, output: 0, signature: "", sending: false, sendRev: 0, connected: true };

function busyTime(ms) {
  const seconds = Math.max(0, Math.floor(ms / 1000));
  return Math.floor(seconds / 60) + ":" + String(seconds % 60).padStart(2, "0");
}

function showBusy() {
  const row = $("drawer-busy");
  if (!row) return;
  const working = !tl.ended && (dw.st?.status === "working" || busy.sending);
  row.hidden = !working;
  if (!working) return;
  const now = Date.now(), agent = dw.st?.agent || "Claude";
  const lastUser = dw.st?.messages.map((m) => m.role).lastIndexOf("user") ?? -1;
  const latestTool = dw.st?.messages.slice(lastUser + 1).reverse().find((m) => m.role === "tool");
  let text = (latestTool ? agent + " is working: " + toolStep(latestTool.text) : agent + " is working…") +
    " " + busyTime(now - busy.since);
  if (!busy.connected) text = "Connection lost. Reconnecting; use Restart " + agent + " if needed.";
  else if (now - busy.output >= 15000) {
    const activity = latestTool ? agent + " is working: " + toolStep(latestTool.text).replace(/…$/, "") :
      "Still " + agent + " is working";
    text = activity + " " + busyTime(now - busy.since);
  }
  row.textContent = text;
}

function updateBusy(st) {
  const now = Date.now();
  if (busy.sending && st.status !== "working" && st.rev > busy.sendRev) busy.sending = false;
  if (st.status === "working") {
    if (!busy.since) busy.since = busy.output = now;
    const lastTurn = st.messages.map((m) => m.role).lastIndexOf("user");
    const signature = JSON.stringify(st.messages.slice(lastTurn + 1).filter((m) => m.role === "assistant" || m.role === "tool"));
    if (busy.signature && signature !== busy.signature) busy.output = now;
    busy.signature = signature;
    busy.sending = false;
  } else if (!busy.sending) {
    busy.since = busy.output = 0;
    busy.signature = "";
  }
  showBusy();
}

const chatStatus = {
  idle: "Ask Claude about this folder.",
  working: "Claude is answering…",
  ready: "Claude is waiting for your next message.",
  stopped: "Claude stopped. Send a message to start it again.",
  lost: "The saved conversation could not be continued. Start a New conversation to go on.",
};

function tag(name, cls, text) {
  const e = document.createElement(name);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

function toolStep(text) {
  const name = text.split(/\s/)[0];
  if (/^dalcy check/.test(text)) return "Checking the project…";
  if (/^dalcy probe/.test(text)) return "Reading clip details…";
  if (/(^|__)preview$/.test(name)) return "Rendering preview…";
  if (/propose_plan/.test(name)) return "Waiting for your choice to prepare a plan preview…";
  if (/tighten/.test(name)) return "Finding pauses…";
  if (/get_selection/.test(name)) return "Checking the selected clips…";
  if (/detect_objects/.test(name)) return "Analyzing video frames for the requested objects…";
  if (/^(Edit|Write)$/.test(name)) return "Editing the project…";
  if (/^(Read|Glob|Grep)$/.test(name)) return "Reading the project…";
  return "Working on your request…";
}

function selected() {
  const revision = check()?.revision || "";
  return { revision, chips: revision && dw.point?.revision === revision ? [dw.point.text] : [] };
}

function showDrawerChips() {
  const { chips } = selected();
  $("drawer-chips").replaceChildren(...chips.map((text) => {
    const li = tag("li", "chip", text), button = tag("button", "", "×");
    button.type = "button";
    button.setAttribute("aria-label", "Leave time out of the next message");
    button.dataset.action = "drop-chip";
    li.append(button);
    return li;
  }));
}

function note(text) { $("drawer-note").textContent = text; }

// mayShow is the one check before a chat state is shown: it is newer than the one shown, and this page is still the
// session's newest page.
function mayShow(st) { return !!st && (!dw.st || st.rev > dw.st.rev) && !tl.stale; }

function showChat(st) {
  if (!mayShow(st)) return;
  // Whatever scrolls the transcript (the log on a desktop, main on a phone) follows the newest message only while it
  // is scrolled to the end, so a user who scrolled up to read keeps their place while Claude answers. An element that
  // does not scroll counts as at the end and does not move.
  const follow = [$("drawer-log"), $("drawer"), $("workspace"), document.scrollingElement]
    .filter((e) => e && e.scrollHeight - e.scrollTop - e.clientHeight < FOLLOW_PX);
  if (dw.st?.agent !== st.agent || st.status !== "working") {
    dw.confirm = false;
    dw.clearing = null;
  }
  dw.st = st;
  updateBusy(st);
  const agent = st.agent || "Claude";
  if (dw.switching?.target === agent) dw.switching = null;
  $("drawer-heading").textContent = agent;
  $("drawer-agent").hidden = $("drawer-agent-help").hidden = !st.unavailable;
  $("agent-claude").setAttribute("aria-pressed", String(agent === "Claude"));
  $("agent-codex").setAttribute("aria-pressed", String(agent === "Codex"));
  $("drawer").setAttribute("aria-label", agent);
  $("restart").textContent = "Restart " + agent;
  $("drawer-text").setAttribute("aria-label", "Message " + agent);
  $("drawer-text").placeholder = "Tell " + agent + " what to change";
  const stoppedNotice = st.status === "stopped" && st.messages.at(-1)?.role === "notice" ? st.messages.at(-1) : null;
  $("drawer-status").textContent = st.status === "working" ? "" : stoppedNotice && !st.lost ?
    stoppedNotice.text + " Send a message to start it again." :
    (chatStatus[st.lost ? "lost" : st.status] || st.status).replace("Claude", agent);
  $("drawer-hidden").textContent = st.hidden ? st.hidden + " older messages are kept by " + agent + " but not shown here." : "";
  $("drawer-log").replaceChildren(...st.messages.filter((m) => m.role !== "tool" && (m !== stoppedNotice || st.lost)).map((m) => {
    const li = tag("li", "msg " + m.role + (m.partial ? " partial" : ""));
    if (m.chips) li.append(tag("span", "turn-chips", m.chips.join(" · ")));
    li.append(m.text);
    return li;
  }));
  dw.cards = [];
  $("drawer-requests").replaceChildren(...st.requests.map((q) => {
    const li = tag("li", "card why-scope " + q.state);
    const plan = /propose_plan/.test(q.tool);
    li.append(tag("h2", "", plan ? "Prepare a review plan" : agent + " proposes a plan"),
      tag("pre", "", JSON.stringify(q.input, null, 2)), tag("p", "why note-line",
        plan ? "This checks the proposed edit and creates a review card. It does not change your project." : ""));
    if (q.state !== "pending") li.append(tag("p", "note", q.state));
    else for (const allow of [true, false]) {
      const b = tag("button", "", allow ? (plan ? "Create review plan" : "Prepare preview") : "Decline");
      b.type = "button";
      Object.assign(b.dataset, { action: "answer", id: q.id, allow: String(allow) });
      dw.cards.push(b);
      li.append(b);
    }
    return li;
  }));
  if (st.mosaic_needs_plan && st.status === "ready") {
    const li = tag("li", "card why-scope pending");
    li.append(tag("h2", "", "Prepare the mosaic review plan"),
      tag("p", "why note-line", "Detection finished, but no plan exists and the project is unchanged."));
    const button = tag("button", "", "Prepare mosaic plan");
    button.type = "button";
    button.dataset.action = "prepare-mosaic";
    li.append(button);
    $("drawer-requests").append(li);
    dw.cards.push(button);
  }
  controls(); // first: it fills the drawer's reason lines, which the scroll must include
  for (const e of follow) e.scrollTop = 1e9;
}

async function loadChat(signal) {
  const r = await fetch("/api/chat", { cache: "no-store", signal });
  dw.missing = r.status === 404;
  if (r.ok) showChat(await r.json());
  controls();
}

// chatWrite runs write, a write of the drawer, and shows dalcy-ui's refusal, if any.
async function chatWrite(write, current = () => true) {
  try {
    const r = await write();
    if (current() && !refused(r) && !r.ok) {
      const reason = await r.text();
      if (current()) note(reason);
    }
  } catch (err) {
    if (current()) note(err.message);
  }
}

async function switchChatAgent(target) {
  if (target === dw.st?.agent || dw.switching) return;
  const pending = dw.switching = { target };
  controls();
  note("");
  try {
    const [ok, reason] = await timed(async (signal) => {
      const r = await post("/api/chat/agent", { target }, signal);
      return [r.ok, r.ok || refused(r) ? "" : await r.text()];
    });
    if (dw.switching !== pending) return;
    if (reason) note(reason);
    if (ok) await timed(loadChat);
  } catch (err) {
    if (dw.switching === pending) note(err.message);
  } finally {
    if (dw.switching === pending) {
      dw.switching = null;
      controls();
    }
  }
}

// sendChat sends text with the chips shown at that moment (selected) and their revision; dalcy-ui refuses it when the
// project has another revision by then. Each attempt runs under the page's one deadline (timed), which covers the
// CSRF value, the page token, the request and its answer. A message lost on the way, refused while the page sets
// itself up again, or not answered in time is sent again with the same number, so it starts one turn at most. The
// send is the page's sending state (move): it starts from idle, with new tries, and one finally ends it, sent or
// failed, whatever step stalled.
async function sendChat(text, field) {
  move("send");
  if (tl.link !== "sending") return; // never two sends at once
  busy.sending = true;
  busy.sendRev = dw.st?.rev || 0;
  busy.since = busy.output = Date.now();
  busy.signature = "";
  showBusy();
  const sel = selected();
  const body = { text, revision: sel.revision, chips: sel.chips, seq: ids.next(), agent: dw.st?.agent || "Claude" };
  let [end, sent, accepted] = ["dalcy-ui did not take the message; send it again.", false, false];
  try {
    for (let i = 0; i < 3 && !tl.stale; i++) {
      if (i) await new Promise((wake) => setTimeout(wake, WAIT_MS / 20 * i));
      try {
        const [r, answer] = await timed(async (signal) => {
          const r = await post("/api/chat/send", body, signal);
          return [r, r.ok || refused(r) ? "" : await r.text()];
        });
        if (!r.ok && !answer) continue; // refused: the page sets itself up again
        [end, sent, field.value] = [answer, true, r.ok ? "" : field.value];
        accepted = r.ok;
        if (r.ok) dw.point = null;
        return;
      } catch (err) {
        end = err.message + (/did not answer/.test(err.message) ? " The message may not have been sent." : "");
      }
    }
  } finally {
    if (!accepted) { busy.sending = false; if (dw.st) updateBusy(dw.st); else showBusy(); }
    move(sent ? "sent" : "sendFailed");
    note(tl.stale ? "" : end);
    showDrawerChips();
  }
}

// newConversation clears the conversation. While Claude is answering, the first click only asks to confirm; dalcy-ui
// refuses an unconfirmed clear then (409), even before the page has heard Claude started, and that asks too.
function newConversation(confirmed) {
  dw.confirm = !confirmed && dw.st.status === "working";
  controls();
  if (dw.confirm) return;
  const agent = dw.st.agent || "Claude", pending = dw.clearing = {};
  const current = () => dw.clearing === pending;
  chatWrite(async () => {
    const r = await post("/api/chat/new", { agent, confirm: confirmed });
    if (current()) {
      dw.confirm = r.status === 409 && r.headers.get("X-Dalcy-Confirm-Agent") === agent;
      controls();
    }
    return r;
  }, current);
}

function sendFrom(field) {
  const text = field.value.trim();
  if (text) sendChat(text, field);
}

function focusComposer() {
  for (const id of ["viewer", "plan-review"]) $(id).close();
  $("drawer-text").focus();
}

function askAtTime() {
  const project = check(), frame = program();
  if (!project || frame === null) return;
  dw.point = { revision: project.revision, text: "Program " + T.timecode(frame, project.fps) + " · rev " +
    project.revision.slice(0, 8) };
  showDrawerChips();
  focusComposer();
}

// keyboardInset sets --kb to the height of a soft keyboard that covers the page without shrinking it (Safari on iOS),
// so the narrow layout ends above it. Chrome on Android shrinks the page itself (interactive-widget=resizes-content),
// and a pinch zoom is not a keyboard.
function keyboardInset() {
  const v = window.visualViewport;
  const kb = v && v.scale < 1.01 ? Math.max(0, Math.round(innerHeight - v.height - v.offsetTop)) : 0;
  document.documentElement.style.setProperty("--kb", kb + "px");
}

function startDrawer() {
  const row = tag("div", "busy");
  row.id = "drawer-busy";
  row.hidden = true;
  $("drawer-log").after(row);
  setInterval(showBusy, 1000);
  events.addEventListener("open", () => { busy.connected = true; showBusy(); });
  events.addEventListener("ended", showBusy);
  events.addEventListener("error", () => { busy.connected = false; showBusy(); });
  window.visualViewport?.addEventListener("resize", keyboardInset);
  document.addEventListener("project", () => {
    if (dw.point && dw.point.revision !== check()?.revision) {
      dw.point = null;
      note("The project changed, so the previous playback time was removed.");
      showDrawerChips();
    }
  });
  events.addEventListener("chat", (e) => showChat(JSON.parse(e.data)));
  events.addEventListener("open", () => loadChat());
  loadChat();
}

if (typeof module === "object") module.exports = {};
else startDrawer();
