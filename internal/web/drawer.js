"use strict";

// Chat state is streamed by revision. The optional point is a program time from the shown preview.
// requestButtons is each button of a request in the chat: its key, its name and what it does. dalcy-ui reads the list as
// JSON and gives the names to the chat agent (web.Buttons).
const requestButtons = [
  ["plan", "Create review plan", "in the chat, lets the agent make a plan to review; the project does not change"],
  ["preview", "Prepare preview", "in the chat, allows what the agent asks for"],
  ["decline", "Decline", "in the chat, refuses what the agent asks for"],
  ["mosaic", "Prepare mosaic plan", "in the chat, asks the agent for the plan that a finished detection still lacks"]
];
const requestNames = Object.fromEntries(requestButtons);

// restartButtons is the restart button by the agent in use. The chat agent gets only the row of its own.
const restartButtons = [
  ["Claude", "Restart Claude", "stops the chat agent, which the next message starts again"],
  ["Codex", "Restart Codex", "stops the chat agent, which the next message starts again"]
];
const restartNames = Object.fromEntries(restartButtons);

const dw = { st: null, missing: false, point: null, unsure: null, cards: [], confirm: false, clearing: null,
  // json: the requests whose JSON is open; unsure: the message sent last, until an answer
  switching: null, json: new Set() };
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

// askedChange says what one op of a requested plan does. Its times are the agent's words: 84f is a program frame.
function askedChange(op, replace) {
  const time = (t) => /^\d+f$/.test(t) ? "frame " + t.slice(0, -1) : String(t);
  const has = (v) => v !== undefined && v !== null && v !== "";
  const range = [has(op?.from) && "from " + time(op.from), has(op?.to) && "to " + time(op.to)].filter(Boolean).join(" ");
  const name = has(op?.id) ? " " + op.id : "";
  if (op?.op === "range.cut") return "Cut the project " + range;
  if (op?.op === "clip.level" && has(op.rotate)) return "Rotate clip" + name + " by " + op.rotate + " degrees";
  if (op?.op !== "layer.add") return (op?.op || "Unknown change") + name + (range && " " + range);
  const r = op.rect;
  return (replace ? "Add or replace layer" : "Add layer") + name + ": " + (V.effects(op) || "no effect") + ", " +
    (range || "over the whole project") + (r ? ", inside " + r.w + "×" + r.h + " pixels at " + r.x + ", " + r.y : "");
}

// askedLines are the lines of a request's card, one for each change it asks for. A request that is not shaped as
// expected gets a line that points to its JSON.
function askedLines(q) {
  const input = q.input || {};
  try {
    if (/tighten/.test(q.tool) && input.clip) return ["Find filler words and long silences in clip " + input.clip + " and propose cuts"];
    const lines = (input.ops || []).map((op) => askedChange(op, input.replace));
    for (const o of input.omissions || []) {
      const frames = o.to_frame > 0 ? " in frames " + (o.from_frame || 0) + "–" + o.to_frame : "";
      lines.push("Leave " + (o.clip || o.source || "a clip") + frames + " without a mosaic: " +
        (o.reason || "no reason given"));
    }
    if (lines.length) return lines;
  } catch { /* shown as JSON */ }
  return ["This request cannot be shown as a list. Read its JSON."];
}

function tag(name, cls, text) {
  const e = document.createElement(name);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

// The agent's Markdown is shown as elements that hold its text as text nodes; none of it is ever read as HTML. It
// covers bold, inline code, code blocks, lists and simple tables. Anything else, such as a mark whose end has not
// arrived yet, stays as the agent wrote it.
const MD_INLINE = /(?<!`)(`+)(?!`)([^]*?[^`])\1(?!`)|\*\*(?!\s)([^]*?\S)\*\*/;
const MD_FENCE = /^\s*(`{3,}|~{3,})([^`]*)$/;
const MD_ITEM = /^(\s*)(?:[-*+]|(\d{1,9})[.)])\s+(\S.*)$/;
const MD_RULE = /^\s*\|?\s*:?-+:?\s*(\|\s*:?-+:?\s*)*\|?\s*$/;

function mdInline(parent, text) {
  for (let m; (m = MD_INLINE.exec(text)); text = text.slice(m.index + m[0].length)) {
    if (m.index) parent.append(text.slice(0, m.index));
    if (m[1]) parent.append(tag("code", "", m[2].replace(/^ (.*\S.*) $/, "$1")));
    else parent.append(mdInline(tag("strong"), m[3]));
  }
  if (text) parent.append(text);
  return parent;
}

function mdCells(line) {
  return line.trim().replace(/^\|/, "").replace(/(?<!\\)\|$/, "").split(/(?<!\\)\|/)
    .map((c) => c.trim().replaceAll("\\|", "|"));
}

function mdTableAt(lines, i) {
  return lines[i].includes("|") && MD_RULE.test(lines[i + 1] ?? "") &&
    mdCells(lines[i]).length === mdCells(lines[i + 1]).length;
}

function mdTable(rows) {
  const align = mdCells(rows[1]).map((c) => (c.endsWith(":") ? (c.startsWith(":") ? "center" : "right") : ""));
  const row = (line, name) => {
    const tr = tag("tr"), cells = mdCells(line);
    // Text beyond the last column stays in it, so a row with too many cells loses nothing.
    cells.push(cells.splice(align.length - 1).join(" | "));
    tr.append(...align.map((side, i) => {
      const cell = mdInline(tag(name), cells[i] ?? "");
      if (side) cell.style.textAlign = side;
      return cell;
    }));
    return tr;
  };
  const box = tag("div", "table"), table = tag("table"), head = tag("thead"), body = tag("tbody");
  head.append(row(rows[0], "th"));
  body.append(...rows.slice(2).map((line) => row(line, "td")));
  table.append(head, body);
  box.append(table);
  return box;
}

// mdList builds the lists of items, one inside another by their indent, and returns the outermost ones.
function mdList(items) {
  const top = [], open = []; // open: the lists the next item can join, the innermost last
  for (const { indent, number, text } of items) {
    while (open.length > 1 && indent < open.at(-1).indent && indent <= open.at(-2).indent + 1) open.pop();
    const kind = number === undefined ? "ul" : "ol", last = open.at(-1), inner = last && indent > last.indent + 1;
    if (!last || inner || last.kind !== kind) {
      const list = tag(kind), parent = inner ? last : open.at(-2);
      if (kind === "ol") list.start = Number(number);
      if (last && !inner) open.pop();
      if (parent) parent.item.append(list);
      else top.push(list);
      open.push({ list, kind, indent });
    }
    open.at(-1).item = mdInline(tag("li"), text.join("\n"));
    open.at(-1).list.append(open.at(-1).item);
  }
  return top;
}

function markdown(text) {
  const lines = text.split(/\r?\n/), out = [];
  const item = (line) => {
    const m = MD_ITEM.exec(line ?? "");
    return m && { indent: m[1].length, number: m[2], text: [m[3]] };
  };
  for (let i = 0; i < lines.length;) {
    const fence = MD_FENCE.exec(lines[i]), first = item(lines[i]), start = i;
    if (!lines[i].trim()) {
      i++;
    } else if (fence) {
      const end = lines.findIndex((l, n) => n > i && l.trim().startsWith(fence[1]) && !l.trim().replaceAll(fence[1][0], ""));
      const pre = tag("pre");
      pre.append(tag("code", "", lines.slice(i + 1, end < 0 ? undefined : end).join("\n")));
      out.push(pre);
      i = end < 0 ? lines.length : end + 1;
    } else if (mdTableAt(lines, i)) {
      for (i += 2; lines[i]?.includes("|");) i++;
      out.push(mdTable(lines.slice(start, i)));
    } else if (first) {
      const items = [first];
      for (i++; i < lines.length; i++) {
        const next = item(lines[i]);
        if (next) items.push(next);
        else if (MD_FENCE.test(lines[i])) break;
        else if (/^\s+\S/.test(lines[i])) items.at(-1).text.push(lines[i].trim());
        else if (lines[i].trim() || !item(lines[i + 1])) break;
      }
      out.push(...mdList(items));
    } else {
      // As in Markdown, a numbered line continues a paragraph unless its number is 1.
      const ends = (n) => !lines[n].trim() || MD_FENCE.test(lines[n]) || mdTableAt(lines, n) ||
        (item(lines[n]) && (item(lines[n]).number ?? "1") === "1");
      for (i++; i < lines.length && !ends(i);) i++;
      out.push(mdInline(tag("p"), lines.slice(start, i).join("\n")));
    }
  }
  return out;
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
  $("drawer-agent").hidden = !st.unavailable;
  $("agent-claude").setAttribute("aria-pressed", String(agent === "Claude"));
  $("agent-codex").setAttribute("aria-pressed", String(agent === "Codex"));
  $("drawer").setAttribute("aria-label", agent);
  $("restart").textContent = restartNames[agent];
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
    li.append(...(m.role === "assistant" ? markdown(m.text) : [m.text]));
    return li;
  }));
  dw.cards = [];
  $("drawer-requests").replaceChildren(...st.requests.map((q) => {
    const li = tag("li", "card why-scope " + q.state);
    const plan = /propose_plan/.test(q.tool);
    li.append(tag("h2", "", plan ? "Prepare a review plan" : agent + " proposes a plan"),
      tag("ul", "asked"), askedJSON(q), tag("p", "why note-line"));
    li.children[1].append(...askedLines(q).map((line) => tag("li", "", line)));
    if (q.state !== "pending") li.append(tag("p", "note", q.state));
    else for (const allow of [true, false]) {
      const b = tag("button", "", requestNames[!allow ? "decline" : plan ? "plan" : "preview"]);
      b.type = "button";
      Object.assign(b.dataset, { action: "answer", id: q.id, allow: String(allow) });
      if (allow && plan) b.dataset.tip = "Makes a review card. Your project does not change.";
      dw.cards.push(b);
      li.append(b);
    }
    return li;
  }));
  if (st.mosaic_needs_plan && st.status === "ready") {
    const li = tag("li", "card why-scope pending");
    li.append(tag("h2", "", "Prepare the mosaic review plan"),
      tag("p", "why note-line", "Detection finished, but no plan exists and the project is unchanged."));
    const button = tag("button", "", requestNames.mosaic);
    button.type = "button";
    button.dataset.action = "prepare-mosaic";
    li.append(button);
    $("drawer-requests").append(li);
    dw.cards.push(button);
  }
  controls(); // first: it fills the drawer's reason lines, which the scroll must include
  for (const e of follow) e.scrollTop = 1e9;
}

// askedJSON is the request as the agent sent it, closed until the user opens it. It stays open when the chat is drawn again.
function askedJSON(q) {
  const box = tag("details");
  box.append(tag("summary", "", "Show the request as JSON"), tag("pre", "", JSON.stringify(q.input, null, 2)));
  box.open = dw.json.has(q.id);
  box.addEventListener("toggle", () => { if (box.open) dw.json.add(q.id); else dw.json.delete(q.id); });
  return box;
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

// restartChat stops the agent. A turn that it stopped is over, so the same text sent after it is a new message.
async function restartChat() {
  const old = settled();
  const r = await post("/api/chat/restart", { agent: dw.st?.agent || "Claude" });
  if (r.ok) forget(old);
  return r;
}

// settled is the unanswered message whose send is over, if any. An answer to Restart or New conversation can come late,
// so forget drops only that message, not one that the user sent in the meantime.
function settled() { return tl.link === "sending" ? null : dw.unsure; }
function forget(message) { if (message && dw.unsure === message) dw.unsure = null; }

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
//
// After a send without an answer, dalcy-ui may have the message. dw.unsure keeps its number from the start of the send
// until an answer, and the next send of the same text and chips to the same agent uses it again, so dalcy-ui still
// starts one turn at most.
async function sendChat(text, field) {
  move("send");
  if (tl.link !== "sending") return; // never two sends at once
  busy.sending = true;
  busy.sendRev = dw.st?.rev || 0;
  busy.since = busy.output = Date.now();
  busy.signature = "";
  showBusy();
  const sel = selected();
  const agent = dw.st?.agent || "Claude", unsure = dw.unsure;
  const again = unsure?.text === text && unsure.agent === agent && unsure.chips.join("\n") === sel.chips.join("\n");
  const body = { text, revision: sel.revision, chips: sel.chips, seq: again ? unsure.seq : ids.next(), agent };
  dw.unsure = { text, agent, chips: sel.chips, seq: body.seq }; // before the first request, as a chip can go meanwhile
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
        const repeated = r.headers.get("X-Dalcy-Message") === "repeated";
        [end, sent, field.value] = [answer, true, r.ok ? "" : field.value];
        if (again && repeated) end = "dalcy-ui already had this message, so it was not sent again.";
        accepted = r.ok && !(again && repeated); // the turn of a repeated message may be over, with no state to come
        dw.unsure = null;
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
    const old = settled();
    const r = await post("/api/chat/new", { agent, confirm: confirmed });
    if (r.ok) forget(old); // its turn is gone, so the same text is a new message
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
      if (dw.unsure) dw.unsure.chips = []; // the page removed the chip, not the user: it is still the same message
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
