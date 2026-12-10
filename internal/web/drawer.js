"use strict";

// The agent drawer. The server sends the whole chat state, numbered by rev, as a "chat" event each time it changes,
// streamed replies included; the drawer also loads it at start and on reconnect. A message goes with the selection
// chips the drawer shows, and each turn keeps the chips it was sent with.

// dw is the drawer's state: the chat state shown, whether Claude is missing, the chips the user removed for the next
// message, the one kind of chip (clip or range) "Ask about this" kept, the kind an open menu offers, the buttons of
// pending plan requests, the revision the chips were last shown for, and whether New conversation waits for its
// confirm (asked while Claude answers). A message being sent is tl.link "sending".
const dw = { st: null, missing: false, removed: new Set(), only: "", pick: "", cards: [], rev: "", confirm: false,
  chatEnd: true }; // chatEnd: the Chat pane was at its end when the narrow layout last hid it
const FOLLOW_PX = 48; // how near the end a scrolled chat counts as at the end

const chatStatus = {
  idle: "Ask Claude about this folder.",
  working: "Claude is answering…",
  ready: "Claude is waiting for your next message.",
  stopped: "Claude is stopped. The next message starts it again and resumes the conversation.",
  lost: "The saved conversation could not be continued. Start a New conversation to go on.",
};

function tag(name, cls, text) {
  const e = document.createElement(name);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

// selected is the one source of the chips a message carries, which the drawer and the command bar show: the
// timeline's selection at the loaded revision, without the chips the user removed, or only its chip of the kind
// "Ask about this" kept.
function selected() {
  const c = check();
  if (!c) return { revision: "", chips: [] };
  const all = T.chips(T.selection(tl.st, tl.selClip, c.revision), c, tl.project.media);
  return { revision: c.revision, chips: all.filter((ch) => (dw.only ? ch.kind === dw.only : !dw.removed.has(ch.text))) };
}

function showDrawerChips() {
  const { chips } = selected();
  for (const id of ["drawer-chips", "bar-chips"]) $(id).replaceChildren(...chips.map((ch) => {
    const li = tag("li", "chip", ch.text), x = tag("button", "", "×");
    x.type = "button"; // in the command bar's form, a click must not send the message
    x.setAttribute("aria-label", "Leave out of the next message");
    Object.assign(x.dataset, { action: "drop-chip", text: ch.text });
    li.append(x);
    return li;
  }));
}

// dropChip leaves a chip out of the next message (its ×).
function dropChip(text) {
  if (dw.only) dw.only = ""; else dw.removed.add(text);
  showDrawerChips();
}

function note(text) { $("drawer-note").textContent = text; }

// mayShow is the one check before a chat state is shown: it is newer than the one shown, and this page is still the
// session's newest page.
function mayShow(st) { return !!st && (!dw.st || st.rev > dw.st.rev) && !tl.stale; }

function showChat(st) {
  if (!mayShow(st)) return;
  // The log, or in the Chat pane the whole pane, follows the newest message only while it is scrolled to the end, so
  // a user who scrolled up to read keeps their place while Claude answers.
  const follow = [$("drawer-log"), $("drawer")].filter((e) => e.scrollHeight - e.scrollTop - e.clientHeight < FOLLOW_PX);
  dw.st = st;
  $("drawer-status").textContent = chatStatus[st.lost ? "lost" : st.status] || st.status;
  $("drawer-hidden").textContent = st.hidden ? st.hidden + " older messages are kept by Claude but not shown here." : "";
  if (st.status !== "working") dw.confirm = false;
  $("drawer-log").replaceChildren(...st.messages.map((m) => {
    const li = tag("li", "msg " + m.role + (m.partial ? " partial" : ""));
    if (m.chips) li.append(tag("span", "turn-chips", m.chips.join(" · ")));
    li.append(m.text);
    return li;
  }));
  dw.cards = [];
  $("drawer-requests").replaceChildren(...st.requests.map((q) => {
    const li = tag("li", "card why-scope " + q.state);
    li.append(tag("h2", "", "Claude proposes a plan"), tag("pre", "", JSON.stringify(q.input, null, 2)),
      tag("p", "why note-line"));
    if (q.state !== "pending") li.append(tag("p", "note", q.state));
    else for (const allow of [true, false]) {
      const b = tag("button", "", allow ? "Allow" : "Decline");
      b.type = "button";
      Object.assign(b.dataset, { action: "answer", id: q.id, allow: String(allow) });
      dw.cards.push(b);
      li.append(b);
    }
    return li;
  }));
  controls(); // first: it fills the drawer's reason lines, which the scroll must include
  for (const e of follow) e.scrollTop = 1e9;
}

async function loadChat() {
  const r = await fetch("/api/chat", { cache: "no-store" });
  dw.missing = r.status === 404;
  if (r.ok) showChat(await r.json());
  controls();
}

// chatWrite runs write, a write of the drawer, and shows dalcy-ui's refusal, if any.
async function chatWrite(write) {
  try {
    const r = await write();
    if (!refused(r) && !r.ok) note(await r.text());
  } catch (err) {
    note(err.message);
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
  const sel = selected(), body = { text, revision: sel.revision, chips: sel.chips.map((ch) => ch.text), seq: ids.next() };
  let [end, sent] = ["dalcy-ui did not take the message; send it again.", false];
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
        if (r.ok) [dw.only, dw.removed] = ["", new Set()];
        return;
      } catch (err) {
        end = err.message + (/did not answer/.test(err.message) ? " The message may not have been sent." : "");
      }
    }
  } finally {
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
  if (!dw.confirm) chatWrite(async () => {
    const r = await post("/api/chat/new", { confirm: confirmed });
    dw.confirm = r.status === 409;
    controls();
    return r;
  });
}

// askMenu offers "Ask about this" for the clip or the marked range under a right-click on the timeline. A clip
// becomes the timeline's selection, so the chip the menu keeps is the one selected() derives and the drawer shows.
function askMenu(e) {
  const c = check();
  if (!c || !tl.view) return;
  const r = e.target.getBoundingClientRect(), x = e.clientX - r.left, f = T.frameAt(tl.view, x);
  const clip = clipAt(x, e.clientY - r.top), [a, b] = tl.st.mark;
  const kind = clip ? "clip" : a !== null && b !== null && f >= Math.min(a, b) && f <= Math.max(a, b) ? "range" : "";
  if (!kind) return;
  e.preventDefault();
  if (clip) [tl.selClip, dw.pick] = [clip, kind];
  if (clip) update(); else dw.pick = kind;
  const menu = $("ask-menu");
  menu.hidden = false; // shown first, so its width keeps it inside the viewport
  Object.assign(menu.style, { left: Math.max(0, Math.min(e.pageX, innerWidth - menu.offsetWidth)) + "px",
    top: e.pageY + "px" });
}

// sendFrom sends the text of field, the drawer's or the command bar's, which closes once it sends.
function sendFrom(field) {
  const text = field.value.trim();
  if (!text) return;
  if (field.id === "bar-text") $("bar").hidden = true;
  sendChat(text, field);
}

function openBar() {
  $("edit-tools").close();
  $("plan-review").close();
  if (document.body.dataset.pane !== "edit") showPane("edit");
  $("bar").hidden = false;
  $("bar-text").focus();
  controls(); // its field's reason, if any, now shows in the viewer's why line
}

// askThis keeps the one chip the menu offered and starts the question in the drawer.
function askThis() {
  if (!dw.pick) return;
  [dw.only, dw.pick, $("drawer-text").value, $("ask-menu").hidden] = [dw.pick, "", dw.pick === "clip" ?
    "What's wrong here?" : "Suggest a cut point", true];
  showPane("chat");
  showDrawerChips();
  $("drawer-text").focus();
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
  window.visualViewport?.addEventListener("resize", keyboardInset);
  $("timeline").addEventListener("contextmenu", askMenu);
  document.addEventListener("click", (e) => { if (!e.target.closest?.("#ask-menu")) $("ask-menu").hidden = true; });
  document.addEventListener("timeline", showDrawerChips);
  document.addEventListener("project", (e) => {
    const rev = e.detail.check ? e.detail.check.revision : "";
    if (rev !== dw.rev && (dw.only || dw.pick || !$("bar").hidden || tl.selClip)) {
      note("The project changed, so the chips made at the old revision were dropped.");
    }
    [dw.rev, dw.only, dw.pick, $("ask-menu").hidden, $("bar").hidden] = [rev, "", "", true, true];
    dw.removed.clear();
    queueMicrotask(showDrawerChips); // after the timeline has reset its selection for the new project
  });
  events.addEventListener("chat", (e) => showChat(JSON.parse(e.data)));
  events.addEventListener("open", loadChat);
  loadChat();
}

if (typeof module === "object") module.exports = {};
else startDrawer();
