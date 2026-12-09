"use strict";

// The chat page. The server sends the whole conversation as a "chat" event each time it changes; the page also loads
// it on start and on reconnect, which also gives it the CSRF token for its writes.

const $ = (id) => document.getElementById(id);
let csrf = "";
let rev = -1;

function el(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

const statusText = {
  idle: "Ask Claude about this folder.",
  working: "Claude is answering…",
  ready: "Claude is waiting for your next message.",
  stopped: "Claude is stopped. The next message starts it again and resumes the conversation.",
};

function card(q) {
  const li = el("li", "card " + q.state);
  li.append(el("h2", "", "Claude proposes a plan"), el("pre", "", JSON.stringify(q.input, null, 2)));
  if (q.state !== "pending") {
    li.append(el("p", "note", q.state));
    return li;
  }
  const allow = el("button", "", "Allow");
  const decline = el("button", "", "Decline");
  allow.addEventListener("click", () => post("/api/chat/answer", { id: q.id, allow: true }));
  decline.addEventListener("click", () => post("/api/chat/answer", { id: q.id, allow: false }));
  li.append(allow, decline);
  return li;
}

function render(st) {
  if (!st || st.rev <= rev) return; // an older state arrived after a newer one
  rev = st.rev;
  $("status").textContent = statusText[st.status] || st.status;
  $("log").replaceChildren(...st.messages.map((m) => el("li", "msg " + m.role, m.text)));
  $("requests").replaceChildren(...st.requests.map(card));
  $("send").disabled = st.status === "working";
}

async function post(path, body) {
  const r = await fetch(path, {
    method: "POST",
    headers: { "Content-Type": "application/json", "X-Dalcy-CSRF": csrf },
    body: JSON.stringify(body),
  });
  $("error").textContent = r.ok ? "" : await r.text();
}

async function load() {
  const r = await fetch("/api/chat", { cache: "no-store" });
  if (r.status === 404) {
    $("status").textContent = "claude is not installed. Install Claude Code and sign in to it to use the chat.";
    $("form").hidden = true;
    return;
  }
  if (!r.ok) return;
  csrf = r.headers.get("X-Dalcy-CSRF") || "";
  render(await r.json());
}

$("form").addEventListener("submit", (e) => {
  e.preventDefault();
  const text = $("text").value.trim();
  if (!text) return;
  $("text").value = "";
  post("/api/chat/send", { text });
});
$("restart").addEventListener("click", () => post("/api/chat/restart", {}));

const events = new EventSource("/api/events?page=chat");
events.addEventListener("chat", (e) => render(JSON.parse(e.data)));
events.addEventListener("open", load);
events.addEventListener("error", () => {
  if (events.readyState === EventSource.CLOSED) $("status").textContent = "The dalcy-ui session ended.";
});
load();
