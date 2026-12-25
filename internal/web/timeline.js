"use strict";

// The names of two buttons change. Each row is a state, the button's name in it and what the button does. The rows are JSON,
// which dalcy-ui reads to give the names to the chat agent (web.Buttons).
const playButtons = [
  ["paused", "Play", "plays the preview"],
  ["playing", "Pause", "pauses the preview while it plays"]
];
const playNames = Object.fromEntries(playButtons);
const conversationButtons = [
  ["ready", "New conversation", "clears the conversation and starts a new one"],
  ["confirm", "Click again to stop the reply and start a new conversation", "shown after New conversation while the agent answers"]
];
const conversationNames = Object.fromEntries(conversationButtons);

// Shared page request and formatting functions.
const T = {};

// timecode is frame f as minutes, seconds and hundredths, the way a video player counts time: 0:03.54.
T.timecode = (f, fps) => {
  const c = Math.floor(f * 100 / fps + 1e-6), s = Math.floor(c / 100);
  return Math.floor(s / 60) + ":" + String(s % 60).padStart(2, "0") + "." + String(c % 100).padStart(2, "0");
};

T.lineDiff = (x, y) => {
  const l = Array.from({ length: x.length + 1 }, () => new Array(y.length + 1).fill(0)), out = [];
  for (let i = x.length - 1; i >= 0; i--) {
    for (let j = y.length - 1; j >= 0; j--) {
      l[i][j] = x[i] === y[j] ? l[i + 1][j + 1] + 1 : Math.max(l[i + 1][j], l[i][j + 1]);
    }
  }
  for (let i = 0, j = 0; i < x.length || j < y.length;) {
    if (i < x.length && j < y.length && x[i] === y[j]) out.push(" " + x[i++]), j++;
    else if (j < y.length && (i === x.length || l[i][j + 1] >= l[i + 1][j])) out.push("+" + y[j++]);
    else out.push("-" + x[i++]);
  }
  return out;
};

// stepLabel names a plan step with its coordinate: op times are program times at that step (dalcy docs/design.md#ops).
T.stepLabel = (s, i) => s.op + ": program frames " + s.from_frame + "–" + s.to_frame + (i ? ", after the " + i +
  " earlier op" + (i > 1 ? "s" : "") : "") + "; " + s.frames_before + " → " + s.frames_after + " frames";

T.counter = (n = 0) => ({ next: () => ++n });

// sender returns the one queue of posts of a kind: a function that takes the latest body the page wants on the
// server. Each new body gets the next number from next (the page's counter), so a return to an earlier body is newer
// than the one it replaces. The server keeps only the highest number of the kind and takes a lower or equal one as a
// no-op, so a post can be sent again, or arrive late, without moving the server back.
// A new body restarts the wait of delay ms. soon skips that wait, for a body that is not one of a quick series. One post
// runs at a time; post(body, seq, signal) resolves when the server answered and throws when it did not, and a post with
// no answer after limit ms is aborted. Every outcome ends the same way: while the server has not answered the latest
// number, the queue posts it again, at once after an answer and after a wait that doubles up to 8 s after a failure.
// report gets each failure's message, or null after an answer, and the number of the post it is about.
T.sender = (post, delay, timer = setTimeout, cancel = clearTimeout, report = () => {}, limit = 5000,
  next = T.counter().next) => {
  let want = null, seq = 0, acked = 0, inFlight = null, t = 0, wait = delay;
  const attempt = (w, ctl) => new Promise((done) => {
    const stop = timer(() => { done("no answer within " + limit / 1000 + " s"); ctl.abort(); }, limit);
    ctl.signal.addEventListener("abort", () => { cancel(stop); done("the post was canceled"); }, { once: true });
    Promise.resolve().then(() => { ctl.signal.throwIfAborted(); return post(w.body, w.seq, ctl.signal); })
      .then(() => done(null), (e) => done((e && e.message) || String(e) || "the post failed"))
      .finally(() => cancel(stop));
  });
  const flush = async () => {
    if (inFlight || !want || acked >= want.seq) return;
    const ctl = inFlight = new AbortController();
    const w = want;
    const err = await attempt(w, ctl);
    if (inFlight !== ctl) return;
    inFlight = null;
    report(err, w.seq);
    cancel(t);
    if (err === null) {
      acked = Math.max(acked, w.seq);
      wait = delay;
      flush();
      return;
    }
    t = timer(flush, wait);
    wait = Math.min(wait * 2, 8000);
  };
  const send = (body, again = false, soon = false) => {
    if (again || !want || body !== want.body) {
      seq = next();
      want = { body, seq };
    }
    cancel(t);
    t = timer(flush, soon ? 0 : delay);
  };
  send.latest = () => (want ? want.seq : 0);
  send.reset = () => {
    cancel(t);
    want = null;
    wait = delay;
    inFlight?.abort();
    inFlight = null;
  };
  return send;
};


const ids = T.counter();
const tl = {
  project: null, rev: 0, csrf: "", token: 0, tokenAsk: 0, tokenWait: null, stale: false,
  online: false, busy: false, link: "idle", renewal: null, projectVersion: "", projectChanging: false,
};

// LINK is the page's one state machine for what it waits on from dalcy-ui, held in tl.link and changed only by move:
// idle; sending, a chat message on its way; renewing, the page getting its CSRF value or token; failed, that or a send
// ran out of time or tries. A step that waits always ends under the page's deadline, so sending and renewing always
// end, and failed leaves the controls on. Only the user's input leads out of failed (retry, see input), so every kind
// of request it starts renews and is sent with new tries. An event the table does not list for the state changes
// nothing.
const LINK = {
  idle: { send: "sending", renew: "renewing" },
  sending: { sent: "idle", sendFailed: "failed" },
  renewing: { send: "sending", renewed: "idle", renewalFailed: "failed" }, // a send shares the renewal
  failed: { retry: "idle" },
};
function move(event) {
  tl.link = LINK[tl.link][event] || tl.link;
  controls();
}

// The page uses the same event dispatcher for all actions, including input that retries a failed connection.
const ACTIONS = [
  { name: "project-create", run: () => createProject() },
  { name: "project-rename", run: () => renameProject() },
  { name: "project-delete", local: true, run: () => showDeleteProject() },
  { name: "project-delete-cancel", local: true, run: () => deleteDialog.close() },
  { name: "project-delete-confirm", run: () => confirmDeleteProject() },
  { name: "open-youtube", local: true, run: () => { $("youtube").showModal(); loadYouTube(); } },
  { name: "close-youtube", local: true, run: () => $("youtube").close() },
  { name: "youtube-upload", run: () => youTubeUpload() },
  { name: "add-clips", local: true, run: () => $("import-files").click() },
  { name: "youtube-signout", run: () => youTubeSignOut() },
  { name: "youtube-render", run: () => renderFinal() },
  { name: "play-pause", local: true, run: () => togglePlayback() },
  { name: "stop-full-preview", local: true, run: () => { newSeek(null); stopFullPreview(); } },
  { name: "ask-at-time", local: true, run: () => askAtTime() },
  { name: "open-sheet", run: (img) => openSheet(sheets.get(img.dataset.file)) },
  { name: "open-source-video", local: true, run: (button) => openSourceVideo(button.dataset.url, button.dataset.file) },
  { name: "review-plans", local: true, run: () => {
    $("review-card").value = String(pl.cards.at(-1)?.key ?? "");
    $("plan-review").showModal();
    selectReviewCard();
  } },
  { name: "review-plans-close", local: true, run: () => $("plan-review").close() },
  { name: "final-render", run: () => renderFinal() },
  { name: "youtube-signin", run: () => youTubeSignIn() },
  { name: "drawer-form", run: () => sendFrom($("drawer-text")) },
  { name: "bar key", keys: ["k", "K"], mod: true, field: true, run: () => focusComposer() },
  { name: "bar slash", keys: ["/"], run: () => focusComposer() },
  { name: "agent-claude", run: () => switchChatAgent("Claude") },
  { name: "agent-codex", run: () => switchChatAgent("Codex") },
  { name: "restart", run: () => chatWrite(() => post("/api/chat/restart", { agent: dw.st?.agent || "Claude" })) },
  { name: "new-conversation", run: () => newConversation(dw.confirm) },
  { name: "answer", run: (b) =>
    chatWrite(() => post("/api/chat/answer", { id: b.dataset.id, allow: b.dataset.allow === "true" })) },
  { name: "prepare-mosaic", run: () => sendChat(
    "Prepare the pixelated mosaic review plan using the detection mattes already created in this conversation. " +
      "Use the person detector class, not face boxes, and do not substitute blur. If a clip or interval cannot be " +
      "aligned safely, name it and leave it out; do not claim complete coverage.", $("drawer-text")) },
  { name: "drop-chip", run: () => { dw.point = null; showDrawerChips(); } },
  { name: "edit-toggle", run: (b) => editAction(b) },
  { name: "edit-delete", run: (b) => editAction(b) },
  { name: "edit-undo", run: () => stepAction("undo") },
  { name: "edit-redo", run: () => stepAction("redo") },
  { name: "plan-apply", run: (b) => planAction(b) },
  { name: "plan-refresh", local: true, run: (b) => planAction(b) },
  { name: "plan-draft", run: (b) => planAction(b) },
  { name: "plan-preview", run: (b) => planAction(b) },
  { name: "plan-discard", run: (b) => planAction(b) },
  { name: "plan-rebuild", run: (b) => planAction(b) },
];

// row finds the ACTIONS row of a user event and the element it acts on: the button or form, or none for a key. A key
// typed in a field (but a field row's), or with Ctrl, ⌘ or Alt held (but a mod row's Ctrl or ⌘), has no row. A form's
// own submit button (one with no row) is the form's row; buttons the page makes are type="button" and submit nothing.
function row(e) {
  if (e.type === "keydown") {
    const typing = e.target.closest?.("input, textarea, select, button"), mod = !!(e.ctrlKey || e.metaKey);
    return [ACTIONS.find((a) => a.keys?.includes(e.key) && !e.altKey && !!a.mod === mod && (a.field || !typing)), null];
  }
  const named = (x) => x && ACTIONS.find((a) => !a.keys && a.name === (x.dataset?.action || x.id));
  let el = e.type === "submit" ? e.target : e.target.closest?.("button, [data-action]");
  if (!named(el) && el?.type === "submit" && el.form) el = el.form;
  return [named(el), el];
}

// input is the page's one listener for the user's clicks, keys and form submits; start() adds it in the capture phase,
// so it runs before anything else sees the event. It runs the event's row once. It is also the only way out of failed:
// there a click or submit anywhere, or a shortcut key, is the retry. The page first gets what it lacks, so a control
// that needs the project comes back on too, and then runs the row once. Requests the page retries by itself never
// leave failed. A local row (a tab) needs nothing from dalcy-ui: it runs at once and still starts the retry.
function input(e) {
  const [a, el] = row(e);
  if (!a && e.type === "keydown") return; // only a shortcut is input
  if (a) e.preventDefault();
  const run = () => {
    if (a && !(el || $(a.control || "") || {}).disabled && (!a.when || a.when())) a.run(el, e);
  };
  if (tl.link !== "failed") return run();
  const pending = tl.renewal;
  move("retry");
  if (a?.local) run();
  const then = a?.local ? () => {} : run;
  // A failed send may leave its last renewal pending. If that renewal fails too, this click gets a fresh attempt.
  if (!tl.csrf || !tl.project || !tl.token) (pending ? pending.catch(() => renew()) : renew()).then(then, () => {});
  else then();
}

function $(id) { return document.getElementById(id); }

function check() { return tl.project?.state === "ready" ? tl.project.check : null; }

function showProject(p) {
  if (!p || p.rev <= tl.rev) return;
  tl.rev = p.rev;
  tl.project = p;
  const error = p.state === "error" ? "dalcy check failed: " + p.error : "";
  $("project-error").textContent = error;
  if (p.state === "ready") $("timeline-status").textContent = "";
  const hasClips = p.state === "ready" && !!p.check?.clips?.length;
  $("render-tools").hidden = $("result-controls").hidden = !hasClips;
  $("preview-navigation").hidden = !hasClips;
  $("empty-project").hidden = hasClips || p.state === "error";
  document.dispatchEvent(new CustomEvent("project", { detail: p }));
  controls();
}

// controls sets every control of the media page from the whole state: the page's CSRF value and token, whether a
// later page took over, the event stream, the project, a running New edit and the viewer's picture. It is the only
// code that enables or disables a control, and every change of that state calls it. A control that cannot work yet
// stays shown, disabled, with the reason as its title.
// tip is an element's hover tooltip. A screen that cannot hover shows none.
function tip(e) { return globalThis.matchMedia?.("(hover: hover)").matches && e.dataset?.tip || ""; }

function controls() {
  for (const e of document.querySelectorAll?.("[data-tip]") || []) e.title = tip(e); // a reason below replaces the tip
  const p = tl.project, ready = p && p.state === "ready";
  const loading = tl.link === "failed" ? "dalcy-ui did not answer; click anywhere on the page to try again." :
    "The page is still loading.";
  const ask = tl.ended ? "The dalcy-ui session ended. Start dalcy-ui again." :
    tl.stale ? "This page is out of date; reload it to work here." :
    !tl.online ? "dalcy-ui is not reachable; reconnecting." :
    tl.link === "renewing" && tl.csrf && p ? "The page is getting a new token from dalcy-ui." :
    tl.link === "renewing" || !p && tl.link !== "failed" ? "The page is still loading." : ""; // a click renews
  const noProject = ready ? "" : !p ? loading : p.state === "none" ? "Add clips to start." :
    "The folder has no project dalcy check accepts.";
  const shown = typeof vw === "object" && vw.shown;
  const rendering = typeof vw === "object" && vw.jobsLive && pendingJob(vw.render) ? "dalcy is rendering the video." : "";
  const projectAction = ask || (tl.projectChanging ? "Updating projects…" :
    typeof im === "object" && im.busy ? "Files are being added." : "");
  const picker = typeof projectPicker === "object" ? projectPicker : null;
  const launch = $("project-select").selectedOptions?.[0]?.dataset?.launch === "true";
  const step = ask || noProject || (typeof ed === "object" && ed.busy ? "Changing an edit." : "");
  const why = {
    "edit-undo": step,
    "edit-redo": step,
    "project-select": projectAction,
    "project-create": projectAction,
    "project-rename": projectAction || (picker && !picker.active ? "Choose a project first." : ""),
    "project-delete": projectAction || (!picker?.active || picker.active === "/" ? "Choose a project folder." :
      picker.demo ? "The demo project cannot be deleted." : ""),
    "project-delete-cancel": "",
    "project-delete-confirm": projectAction,
    // Pausing needs nothing from dalcy-ui, and playback may wait for a section while the page reconnects.
    "play-pause": typeof vw === "object" && vw.playback?.requested ? "" :
      ask || noProject,
    "stop-full-preview": typeof vw === "object" &&
      (vw.progressive?.active || vw.playback?.requested) ? "" :
      "No preview rendering is running.",
    "final-render": ask || noProject || rendering,
    "youtube-signin": ask || (typeof yt === "object" ? yt.off : "The page is still loading."),
    "youtube-signout": ask || (typeof yt === "object" && yt.up?.state === "uploading" ? "An upload is running." : ""),
    "youtube-render": ask || noProject || rendering,
    "youtube-upload": ask || (typeof yt === "object" ? yt.upOff : "The page is still loading."),
    "add-clips": ask || (typeof im === "object" && im.busy ? "Files are being added." : ""),
  };
  // The drawer: Claude must be installed and its chat loaded, and a conversation Claude could not resume replaced by a
  // new one. The reason a message cannot go is shown in the drawer, not only as a title.
  const d = typeof dw === "object" ? dw : { missing: false, st: null, cards: [] };
  const agent = d.st?.agent || "Claude", unavailable = d.st?.unavailable || {};
  const chat = ask || (d.missing ? "Claude is not installed; install Claude Code and sign in to it to use the drawer." :
    !d.st ? "The drawer is still loading." : d.switching ? "Switching agents…" : "");
  const talk = chat || unavailable[agent] ||
    (d.st.lost ? "The saved conversation could not be continued; start a New conversation." : "");
  const switchWhy = chat || (d.st.status === "working" ? agent + " is answering." :
    tl.link === "sending" ? "Sending…" : "");
  const send = talk || (d.st.status === "working" ? agent + " is answering." : tl.link === "sending" ? "Sending…" : "");
  Object.assign(why, { "drawer-send": send, "drawer-text": send,
    "ask-at-time": send || (!shown ? "Play a rendered preview to attach a time." : ""),
    "restart": talk || (d.st.status === "idle" || d.st.status === "stopped" ? agent + " is not running." : ""),
    "new-conversation": chat || unavailable[agent] || "",
    "agent-claude": unavailable.Claude || switchWhy,
    "agent-codex": unavailable.Codex || switchWhy });
  const agentNote = Object.values(unavailable).join(" ");
  $("drawer-agent-note").textContent = agentNote || (d.st?.status === "working" && switchWhy === agent + " is answering." ? "" : switchWhy);
  const cards = typeof pl === "object" ? pl.buttons.map((b) => [b, planWhy(b, ask, send)]) : [];
  const all = [...Object.entries(why).map(([id, reason]) => [$(id), reason]), ...d.cards.map((b) => [b, talk]),
    ...cards, ...(typeof ed === "object" ? ed.buttons.map((b) => [b, ask || (ed.busy ? "Changing an edit." : "")]) : [])];
  for (const [b, reason] of all) Object.assign(b, { disabled: !!reason, title: reason || tip(b) });
  $("play-pause").textContent = typeof vw === "object" && vw.playback?.requested ? playNames.playing : playNames.paused;
  $("project-delete-confirm").hidden = launch;
  $("drawer-why").textContent = d.st?.status === "working" && send === agent + " is answering." ? "" : send;
  $("new-conversation").textContent = d.confirm ? conversationNames.confirm : conversationNames.ready;
  // A touch screen never shows a title, so each part of the page (.why-scope) also lists the distinct reasons of its
  // shown controls in its .why line. No part repeats the reason #drawer-why shows.
  const lines = new Map();
  for (const [b, reason] of all) {
    const box = reason && b.getClientRects().length ? b.closest(".why-scope") : null;
    if (box && reason !== send && !(d.st?.status === "stopped" && reason === agent + " is not running.") &&
        b.parentElement?.id !== "drawer-agent")
      lines.set(box, (lines.get(box) || new Set()).add(reason));
  }
  for (const w of document.querySelectorAll(".why")) w.textContent = [...(lines.get(w.closest(".why-scope")) || [])].join(" ");

}

function projectResponse(r) {
  const version = r.headers.get("X-Dalcy-Project");
  const mode = r.headers.get("X-Dalcy-Project-Mode");
  if (typeof projectPicker !== "undefined") {
    if (mode === "fixed") projectPicker.managed = false;
    else if (mode === "managed") projectPicker.managed = true;
  }
  if (version && typeof projectPicker !== "undefined" && version === projectPicker.previousDemoVersion) return false;
  if (version && tl.projectVersion && version !== tl.projectVersion) {
    tl.stale = true;
    document.dispatchEvent(new Event("project-version-changed"));
    return false;
  }
  tl.projectVersion ||= version || "";
  return true;
}

// refused handles dalcy-ui refusing the page itself, and reports whether r was such a refusal: a later page took
// over (the page is out of date), the token is unknown, or the CSRF value was refused. The page drops what was refused
// and renews it.
function refused(r) {
  if (!projectResponse(r)) return true;
  const page = r.headers.get("X-Dalcy-Page");
  if (page && r.headers.get("X-Dalcy-Token") !== String(tl.token)) return true; // about a token the page dropped
  if (page === "stale") outOfDate();
  else if (page === "unknown" || r.status === 403) {
    if (page) [tl.token, tl.tokenWait] = [0, null];
    else tl.csrf = "";
    renew().catch(() => {}); // a request waiting for it shares it; it ends renewed or failed
  } else return false;
  return true;
}

// renew gets the page's CSRF value and project, or its token, when it lacks one, one renewal at a time, and returns
// the token. Outside a send it is the renewing state, which ends renewed or failed. From failed it asks nothing:
// only a click, the retry, leads on.
function renew() {
  if (tl.link === "failed") return Promise.reject(new Error("dalcy-ui did not answer; try again."));
  return tl.renewal ??= (async () => {
    move("renew");
    try {
      if (tl.csrf && tl.project) await pageToken().catch((err) => { if (tl.csrf) throw err; }); // a 403 drops it
      if (!tl.csrf || !tl.project) await loadProject(); // the CSRF value and project, and then the token
      if (!tl.csrf || !tl.token) throw new Error("dalcy-ui did not give the page its CSRF value and token.");
      move("renewed");
      return tl.token;
    } catch (err) {
      move("renewalFailed");
      throw err;
    } finally {
      tl.renewal = null;
    }
  })();
}

// WAIT_MS is how long the page waits for an answer of dalcy-ui that holds a control off: the page token, the CSRF
// value, and a chat message with its answer.
const WAIT_MS = 10000;

// timed is the page's one deadline: it runs step(signal) and rejects once WAIT_MS has passed or outer aborts, and then
// aborts signal too, so the step's request ends with the wait.
async function timed(step, outer) {
  const stop = new AbortController(), timer = setTimeout(() => stop.abort(), WAIT_MS);
  outer?.addEventListener("abort", () => stop.abort());
  const late = new Promise((_, fail) => stop.signal.addEventListener("abort",
    () => fail(new Error("dalcy-ui did not answer within " + WAIT_MS / 1000 + " s."))));
  try {
    return await Promise.race([step(stop.signal), late]);
  } finally {
    clearTimeout(timer);
  }
}

async function loadProject() {
  const [r, p] = await timed(async (signal) => {
    const r = await fetch("/api/project", { cache: "no-store", signal });
    return [r, r.ok ? await r.json() : null];
  });
  if (!projectResponse(r) || !r.ok) return;
  tl.csrf = r.headers.get("X-Dalcy-CSRF") || tl.csrf;
  try { await pageToken(); } catch { return; } finally { controls(); } // the project shows once the page has its token
  showProject(p);
}

// pageToken returns the page's one token, the number dalcy-ui gives each page load. It is the only code that asks for
// one (POST /api/page). Callers at the same time share one request and its answer. renew, for when dalcy-ui does not
// know the held token, drops it and asks again. An answer becomes the held token only when it answers the newest
// request; a caller waiting on an older request gets the newest one's token. Every end of the newest request
// (a token, a refusal, a network error, an abort) clears it in one place and sets the controls again.
function pageToken() {
  if (tl.token) return Promise.resolve(tl.token);
  if (tl.tokenWait) return tl.tokenWait;
  if (!tl.csrf) return Promise.reject(new Error("The page is still loading.")); // never a request dalcy-ui refuses
  const ask = ++tl.tokenAsk;
  tl.tokenWait = (async () => {
    try {
      const [r, token] = await timed(async (signal) => {
        const r = await fetch("/api/page", { method: "POST", cache: "no-store", body: "{}", signal,
          headers: { "Content-Type": "application/json", "X-Dalcy-CSRF": tl.csrf, "X-Dalcy-Project": tl.projectVersion } });
        return [r, r.ok ? (await r.json()).token : 0];
      });
      if (!projectResponse(r)) throw new Error("The active project changed.");
      if (r.status === 403) tl.csrf = "";
      if (!r.ok) throw new Error("dalcy-ui answered " + r.status + " to the page token request");
      if (ask !== tl.tokenAsk) return pageToken();
      tl.token = token;
      return token;
    } catch (err) {
      if (ask !== tl.tokenAsk) return pageToken();
      throw err;
    } finally {
      if (ask === tl.tokenAsk) tl.tokenWait = null; // the next caller asks again
      controls();
    }
  })();
  controls(); // the controls wait with the request
  return tl.tokenWait;
}

// answer takes dalcy-ui's answer to a numbered request of this page. A refusal of the page (see refused) or an answer
// for another token counts as no answer, so the request is sent again, unless the page is out of date: then it stops
// asking. A 409 means the project changed under the page: it loads the project again, and the old request counts as
// answered. Any other refusal is retried.
async function answer(r) {
  if (refused(r)) {
    if (!tl.stale) throw new Error("dalcy-ui refused the page (" + r.status + "); the page is setting itself up again");
  } else if (r.headers.get("X-Dalcy-Token") !== String(tl.token)) throw new Error("the answer was for another page");
  else if (r.status === 409) loadProject();
  else if (!r.ok) throw new Error("dalcy-ui answered " + r.status + " " + (await r.text()).trim());
}

// outOfDate stops the page's requests and says why, once.
function outOfDate() {
  if (tl.stale) return;
  tl.stale = true;
  controls();
  $("stale").textContent = "This page is out of date: the folder was opened again in another tab or by a reload. " +
    "Reload this page to work here.";
}

// post sends a request that changes dalcy-ui's state, with the page's token, renewing the token or CSRF value first
// when the page lacks one. A refusal of the page (see refused) renews what was refused, and the request is sent again,
// at most twice (the CSRF value, then the token), so a click of any kind reaches dalcy-ui once the page has what it
// needs. Every POST of the page but the token request itself goes through it.
async function post(path, body, signal, onSend) {
  if (typeof ensureDemoCopy === "function" &&
      ["/api/chat/send", "/api/edit/new", "/api/plan", "/api/plan/apply"].includes(path)) {
    const before = tl.projectVersion;
    await ensureDemoCopy();
    if (path === "/api/chat/send" && body.agent && before && tl.projectVersion !== before) {
      const r = await post("/api/chat/agent", { target: body.agent }, signal);
      if (!r.ok) return r;
    }
  }
  for (let n = 0; ; n++) {
    signal?.throwIfAborted();
    const token = tl.csrf && tl.token ? tl.token : await renew();
    signal?.throwIfAborted();
    onSend?.();
    const r = await fetch(path, {
      method: "POST", cache: "no-store", body: JSON.stringify({ ...body, token }), signal,
      headers: { "Content-Type": "application/json", "X-Dalcy-CSRF": tl.csrf, "X-Dalcy-Project": tl.projectVersion },
    });
    signal?.throwIfAborted();
    if (path === "/api/projects/copy-demo" && r.ok) return r;
    if (path === "/api/plan/apply") return r; // the status request can fence this delivery
    if (n === 2 || !refused(r) || tl.stale) return r; // a later page took over: never sent again
  }
}

// upload is post for a file: it sends the file itself as the body, with the token in the query, and reports the
// share sent so far to shown. It renews and resends as post does. The answer has ok, status, text and headers.
async function upload(file, shown) {
  if (typeof ensureDemoCopy === "function") await ensureDemoCopy();
  for (let n = 0; ; n++) {
    const token = tl.csrf && tl.token ? tl.token : await renew();
    const r = await new Promise((done, fail) => {
      const x = new XMLHttpRequest();
      x.open("POST", "/api/upload?name=" + encodeURIComponent(file.name) + "&token=" + token);
      x.setRequestHeader("Content-Type", "application/octet-stream");
      x.setRequestHeader("X-Dalcy-CSRF", tl.csrf);
      x.setRequestHeader("X-Dalcy-Project", tl.projectVersion);
      x.upload.onprogress = (e) => { if (e.lengthComputable) shown(Math.floor(100 * e.loaded / e.total) + "%"); };
      x.onload = () => done({ ok: x.status === 200, status: x.status, text: x.responseText,
        headers: { get: (h) => x.getResponseHeader(h) } });
      x.onerror = () => fail(new Error("the connection to dalcy-ui broke"));
      x.send(file);
    });
    if (n === 2 || !refused(r) || tl.stale) return r;
  }
}

// Start the project after its first uploaded clip arrives.
async function startProject() {
  if (im.started) return true;
  if (im.starting) return im.starting;
  im.starting = doStartProject();
  try { return await im.starting; } finally { im.starting = null; }
}

async function doStartProject() {
  tl.busy = true;
  controls();
  const status = $("timeline-status");
  status.textContent = "Starting project…";
  try {
    const r = await post("/api/edit/new", {});
    if (refused(r) && !tl.stale) status.textContent = "Could not start project: the page was setting itself up.";
    else if (!r.ok && !tl.stale) status.textContent = "Could not start project: " + (await r.text()).trim();
    else if (r.ok) { im.started = true; status.textContent = ""; return true; }
  } catch (err) {
    status.textContent = "Could not start project: " + err.message;
  } finally {
    tl.busy = false;
    controls();
  }
  return false;
}

function start() {
  for (const type of ["click", "keydown", "submit"]) document.addEventListener(type, input, true);
  events.addEventListener("project", (e) => showProject(JSON.parse(e.data)));
  events.addEventListener("open", () => { tl.online = true; loadProject(); });
  events.addEventListener("error", () => { tl.online = false; controls(); });
  tl.online = events.readyState === 1;
  renew().catch(() => {});
}

if (typeof module === "object") module.exports = { T };
else start();
