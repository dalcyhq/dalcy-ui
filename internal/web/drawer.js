"use strict";

// The agent drawer. The server sends the whole chat state, numbered by rev, as a "chat" event each time it changes,
// streamed replies included; the drawer also loads it at start and on reconnect. A message goes with the selection
// chips the drawer shows, and each turn keeps the chips it was sent with.

// dw is the drawer's state: the chat state shown, whether Claude is missing, a message being sent, the chips the user
// removed for the next message, the one chip "Ask about this" picked, and the buttons of pending plan requests.
const dw = { st: null, missing: false, sending: false, removed: new Set(), only: null, cards: [], rev: "" };

const chatStatus = {
  idle: "Ask Claude about this folder.",
  working: "Claude is answering…",
  ready: "Claude is waiting for your next message.",
  stopped: "Claude is stopped. The next message starts it again and resumes the conversation.",
};

function tag(name, cls, text) {
  const e = document.createElement(name);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

// drawerChips are the chips the next message carries: the one "Ask about this" picked, or the timeline's selection
// without the chips the user removed.
function drawerChips() {
  const c = check();
  if (dw.only || !c) return dw.only ? [dw.only] : [];
  return T.chips(T.selection(tl.st, tl.selClip, c.revision), c, tl.project.media).filter((ch) => !dw.removed.has(ch.text));
}

function showDrawerChips() {
  $("drawer-chips").replaceChildren(...drawerChips().map((ch) => {
    const li = tag("li", "chip", ch.text), x = tag("button", "", "×");
    x.setAttribute("aria-label", "Leave out of the next message");
    x.addEventListener("click", () => {
      if (dw.only) dw.only = null; else dw.removed.add(ch.text);
      showDrawerChips();
    });
    li.append(x);
    return li;
  }));
}

function note(text) { $("drawer-note").textContent = text; }

// mayShow is the one check before a chat state is shown: it is newer than the one shown, and this page is still the
// session's newest page.
function mayShow(st) { return !!st && (!dw.st || st.rev > dw.st.rev) && !tl.stale; }

function showChat(st) {
  if (!mayShow(st)) return;
  dw.st = st;
  $("drawer-status").textContent = chatStatus[st.status] || st.status;
  $("drawer-log").replaceChildren(...st.messages.map((m) => {
    const li = tag("li", "msg " + m.role + (m.partial ? " partial" : ""));
    if (m.chips) li.append(tag("span", "turn-chips", m.chips.join(" · ")));
    li.append(m.text);
    return li;
  }));
  dw.cards = [];
  $("drawer-requests").replaceChildren(...st.requests.map((q) => {
    const li = tag("li", "card " + q.state);
    li.append(tag("h2", "", "Claude proposes a plan"), tag("pre", "", JSON.stringify(q.input, null, 2)));
    if (q.state !== "pending") li.append(tag("p", "note", q.state));
    else for (const allow of [true, false]) {
      const b = tag("button", "", allow ? "Allow" : "Decline");
      b.addEventListener("click", () => chatWrite(post("/api/chat/answer", { id: q.id, allow })));
      dw.cards.push(b);
      li.append(b);
    }
    return li;
  }));
  $("resume-offer").textContent = st.resume ?
    "A conversation saved at " + st.resume.time + " (" + st.resume.messages + " messages) can be resumed." : "";
  $("drawer-log").scrollTop = 1e9;
  controls();
}

async function loadChat() {
  const r = await fetch("/api/chat", { cache: "no-store" });
  dw.missing = r.status === 404;
  if (r.ok) showChat(await r.json());
  controls();
}

// chatWrite waits for a write of the drawer and shows dalcy-ui's refusal, if any.
async function chatWrite(request) {
  try {
    const r = await request;
    if (!refused(r) && !r.ok) note(await r.text());
  } catch (err) {
    note(err.message);
  }
}

// sendChat sends a message with the drawer's chips and the revision they were made at. A message lost on the way, or
// refused while the page sets itself up again, is sent again with the same number, so it starts one turn at most.
async function sendChat(text, field) {
  const c = check();
  const body = { text, revision: c ? c.revision : "", chips: drawerChips().map((ch) => ch.text), seq: ids.next() };
  dw.sending = true;
  controls();
  try {
    for (let i = 0; i < 3; i++) {
      if (i) await new Promise((wake) => setTimeout(wake, 500 * i)); // time for a new token or CSRF value
      let r;
      try { r = await post("/api/chat/send", body); } catch (err) { note(err.message); continue; }
      if (refused(r)) { if (tl.stale) return; continue; }
      if (!r.ok) { note(await r.text()); return; }
      [dw.only, field.value] = [null, ""];
      dw.removed.clear();
      note("");
      return;
    }
    note("dalcy-ui did not take the message; send it again.");
  } finally {
    dw.sending = false;
    controls();
    showDrawerChips();
  }
}

// askMenu offers "Ask about this" for the clip or the marked range under a right-click on the timeline.
function askMenu(e) {
  const c = check();
  if (!c || !tl.view) return;
  const r = e.target.getBoundingClientRect(), x = e.clientX - r.left, f = T.frameAt(tl.view, x);
  const clip = clipAt(x, e.clientY - r.top), [a, b] = tl.st.mark;
  const kind = clip ? "clip" : a !== null && b !== null && f >= Math.min(a, b) && f <= Math.max(a, b) ? "range" : "";
  if (!kind) return;
  e.preventDefault();
  dw.pick = T.chips(T.selection(tl.st, clip, c.revision), c, tl.project.media).find((ch) => ch.kind === kind);
  Object.assign($("ask-menu").style, { left: e.pageX + "px", top: e.pageY + "px" });
  $("ask-menu").hidden = false;
}

function startDrawer() {
  $("drawer-form").addEventListener("submit", (e) => {
    e.preventDefault();
    const text = $("drawer-text").value.trim();
    if (text) sendChat(text, $("drawer-text"));
  });
  $("bar").addEventListener("submit", (e) => {
    e.preventDefault();
    const text = $("bar-text").value.trim();
    $("bar").hidden = true;
    if (text) sendChat(text, $("bar-text"));
  });
  document.addEventListener("keydown", (e) => {
    const typing = e.target.closest?.("input, textarea, select");
    if (e.key === "Escape") $("bar").hidden = $("ask-menu").hidden = true;
    if (!((e.key === "k" || e.key === "K") && (e.ctrlKey || e.metaKey)) && (e.key !== "/" || typing)) return;
    e.preventDefault();
    $("bar").hidden = false;
    $("bar-text").focus();
  });
  $("timeline").addEventListener("contextmenu", askMenu);
  document.addEventListener("click", (e) => { if (!e.target.closest?.("#ask-menu")) $("ask-menu").hidden = true; });
  $("ask-this").addEventListener("click", () => {
    [dw.only, $("drawer-text").value, $("ask-menu").hidden] = [dw.pick, dw.pick.kind === "clip" ?
      "What's wrong here?" : "Suggest a cut point", true];
    showDrawerChips();
    $("drawer-text").focus();
  });
  $("restart").addEventListener("click", () => chatWrite(post("/api/chat/restart", {})));
  $("resume").addEventListener("click", () => chatWrite(post("/api/chat/resume", { resume: true })));
  $("start-new").addEventListener("click", () => chatWrite(post("/api/chat/resume", { resume: false })));
  document.addEventListener("timeline", showDrawerChips);
  document.addEventListener("project", (e) => {
    const rev = e.detail.check ? e.detail.check.revision : "";
    if (rev !== dw.rev && (dw.only || tl.selClip)) note("The project changed, so the chips made at the old revision " +
      "were dropped.");
    [dw.rev, dw.only] = [rev, null];
    dw.removed.clear();
    queueMicrotask(showDrawerChips); // after the timeline has reset its selection for the new project
  });
  events.addEventListener("chat", (e) => showChat(JSON.parse(e.data)));
  events.addEventListener("open", loadChat);
  loadChat();
}

if (typeof module === "object") module.exports = {};
else startDrawer();
