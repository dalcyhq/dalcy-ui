# dalcy-ui

dalcy-ui is a local browser editor for [dalcy](https://github.com/dalcyhq/dalcy), in its first stage. Today it
opens a folder and lists the media files at its top level with their size, picture size, frame rate, length and
codecs from `dalcy probe`, and each video's `dalcy sheet` (a labelled still for every second).

Add clips, on the Media pane, sends `.mp4`, `.mov` and `.m4v` files from the browser (a phone's camera roll, say)
into the folder, one at a time, each up to 8 GiB, with its progress. A file is written as `.<name>.part` and moved to
its name when it is whole, so a cut upload leaves no media file. dalcy-ui refuses a name that is already in the
folder, a name with a path or a leading dot, and a second upload while one runs. It then lists, probes and sheets the
new file. New edit waits until every picked file is in.

In a folder without a project, New edit in Media runs `dalcy init`, which writes `edit.dalcy.yaml` with one clip per media
file. dalcy-ui refuses New edit when that file exists, and dalcy refuses too. The timeline shows the project's tracks
and clips from `dalcy check`, before cuts: clips stay at their base frames, and each op is a marker at the base frames
it covers. Clips show frames that the browser decodes from the media file, read through the clip's speed; a clip
whose file the browser cannot play, or is not sent, or that has a speed ramp, shows its name and why. The timeline
zooms from the whole project to single frames (Ctrl+wheel, `+` and `-`). Space plays and pauses the playhead, J, K
and L shuttle, the arrow keys step one frame, and I and O mark a range. The chips under the timeline show the
selected clip (by its ID, or by its place such as `tracks[0].clips[1]` when it has none), the marked range and the
playhead, each with the coordinate (`base`) and the revision it was made in. The page sends the latest selection to
dalcy-ui for `get_selection`, with the playhead's program frame (`program`, left out when a cut removed it). When a send fails or gets no answer within 10 seconds, the page says so under the chips
and sends the latest selection again until dalcy-ui takes it.

The Preview panel above the timeline follows the playhead. Clicking a clip shows its source file at the playhead. D (or
Draft here) asks dalcy for a draft of the program from 1 second before the playhead to 4 seconds after it (`dalcy
render --range --draft`), and the viewer plays it. While the viewer's video plays, it moves the playhead. A clip whose
file the browser cannot play shows a still from `dalcy still` instead. Until the draft or still asked for last is
ready, the viewer shows its state and no picture. The label says what the viewer shows and the
playhead's place in the program, after cuts. Open Jobs to see dalcy's jobs (sheets, drafts, stills and scope
checks) with their state and running time. Jobs run one at a time; a new draft or still supersedes the one before it,
which stops first. Scopes shows a waveform, a vectorscope and a luma histogram of the viewer's frame, drawn by the
browser and marked approximate: with WebGL2 they use every pixel, or every fourth pixel when a frame takes over 8 ms,
and without WebGL2 they use canvas 2D at 480×270. Check with dalcy runs `dalcy scope` on the same program frame and
shows FFmpeg's waveform and vectorscope beside them. Only the page opened last can change the selection or ask for
jobs: an older tab, or the page before a reload, says it is out of date and asks for a reload. A control that cannot work
yet stays on the page, disabled, and its tooltip says why.

Render video renders the whole program (`dalcy render -o`) as a job that drafts and stills do not supersede. When it
is done, Save to phone downloads the file as `<folder>-<date>.mp4`; a newer render replaces the file only once it is
done. The button stays disabled while any page of the session renders, and a render made before the project's
last change is marked older. The browser saves the file to Downloads (Android) or Files (iOS).

The drawer on the right talks to the user's installed `claude`, and its replies stream in as Claude writes them. A
message carries the selection chips shown above the input (clip, range, playhead, each with the project revision),
sent to Claude as a short block before the words; × leaves a chip out of the next message. Each message in the
conversation keeps the chips it was sent with. When the project revision changes, the chips made at the old revision
are dropped and the drawer says so. Ctrl-K, or / outside a text field, opens a one-line bar over the viewer that sends the same
way. Right-clicking a clip or the marked range on the timeline offers "Ask about this", which leaves that item as the
only chip and starts the question. Claude can read the folder, ask for the timeline's selection and propose a plan;
the user allows or declines each `propose_plan` call. Notices from dalcy-ui (a refused tool, a hook that ran, a failed
start) show in the conversation.

On a wide screen, Media sits to the left of Preview and Claude to its right. The timeline spans Media and Preview.
In a window 899 px wide or less, such as a phone, the page shows one pane at a time, and a tab bar at the bottom
switches between them: Media (the file list), Edit (the viewer above the timeline, or beside it when the window is
under 500 px tall) and Chat (the drawer). The Chat tab shows how many plan requests and ready plan cards wait for the
user. On a touch screen every control is at least 44 by 44 CSS px, text fields use 16 px text, and the reasons that
disabled controls give in their tooltips also show as a line of text in their part of the page. On the timeline, a tap
selects, a one-finger drag moves the playhead, two fingers pinch to zoom and pan, and a long press offers "Ask about
this". The buttons under the zoom buttons step one frame back or forward, play, and set In and Out. While the soft
keyboard is up, the tab bar hides and the chat input stays above the keyboard.

A plan is a list of dalcy ops at one project revision. Claude's allowed `propose_plan` call makes one, and so do the
buttons under the timeline: Cut (or B) makes a `range.cut` of the marked range, and Grade the range makes a
`layer.add` with a `color` effect of the contrast, gamma and saturation typed beside it. Delete clip (or the Delete
key), Trim head and Trim tail act on the selected clip and trim by the frames typed beside them. Each one becomes a
`range.cut` of the clip's frames only when that cut gives the same picture as the clip edit: the project has no ops,
every clip is on one track, no clip has `at`, neither the clip nor the next one has a transition in, and a trim
leaves at least one frame. Otherwise the button reads Program cut, its tooltip gives the reason, and it makes the
plain program cut of the same frames. dalcy-ui refuses a plan at a revision that is no longer the project's, before
dalcy runs, and otherwise runs `dalcy edit plan`.

Review plans beside the conversation opens the plan cards. Choose a plan to see its steps and program frames
(after earlier ops), the frame counts before and after each step, and the lines it changes in the project
file. dalcy-ui then makes a still of the project and one of the plan at the playhead, which the card shows split, with
a slider that moves the line between them; Draft adds a draft of the plan around that frame. Every dalcy job, of a
card or of the viewer, writes into a folder of its own under `.dalcy/ui/jobs/`, mounted in the sandbox where dalcy
writes its previews, so no job writes over another's files. Preview again replaces the stills and the record of what
the preview read, and drops the draft; a draft that fails leaves the stills as they were. While dalcy makes the plan's
still or draft, dalcy-ui records with inotify every file in the folder that dalcy opens, and the folder's symlinks,
and keeps a SHA-256 digest of them. A preview is thrown away, and the card says why, when one of those files changes
during the job (also when a rename replaces it), when inotify's queue overflows, or when a directory cannot be watched
or read. Apply, which cannot be undone yet, runs `dalcy edit apply` only while the files and links give the same
digest, and refuses with "files changed since this preview" otherwise; Preview again makes a new preview. One Apply
has one outcome on the card: applied, files changed, stale (dalcy's `stale_base`: the project changed since the plan;
on Claude's card Rebuild asks Claude for a new plan) or failed. Discard, refused while dalcy works for the card,
removes the card with its preview files, and the plan's folder under `.dalcy/plans/` unless another card has the same
plan. The card states are making, previewing, ready, discarded, changed, applying, applied, stale and failed.

After each answer dalcy-ui saves the conversation (Claude's session ID, the shown messages, the count of older ones and
the time) to `$XDG_STATE_HOME/dalcy-ui/` (`~/.local/state/dalcy-ui/` by default), one file per folder, readable only by
the user. When that directory is, holds or is inside any path Claude's sandbox mounts (the folder, `~/.claude`, Claude's
program folder and the others), also through a symlink, a bind mount or another filesystem mounted inside the folder,
dalcy-ui neither saves nor resumes conversations and the drawer says why.

The conversation goes on until the user clicks New conversation. A reload, a second tab, a stopped Claude and the next
dalcy-ui on the same folder all show the same messages, and the next message runs `claude --resume` with the saved
session. New conversation deletes the saved file, stops Claude and clears the drawer; when the file cannot be deleted,
it changes nothing and says why. While Claude is answering, the first click only changes the button to a confirm, and
the second click clears; dalcy-ui refuses a clear without that confirm while Claude answers. When the saved file
cannot be read (also when dalcy-ui cannot look in its directory) or Claude cannot resume the saved session, the drawer
says so and refuses messages until the user clicks New conversation; only a file known to be absent starts fresh. The drawer shows at most the newest 200 messages and 256 KiB of message text, and a line counts the older
ones, which Claude keeps in its session; a newest message longer than 256 KiB shows only its end, under a line that
says so.

The drawer is shown in every state of the page, also while a sheet is open, and stays usable. When dalcy-ui stops,
the page says the session ended. When a message cannot go (the page is loading, renewing its token,
out of date, disconnected, or its session ended; Claude is answering or not installed), the drawer shows the reason
under the message field.

A message carries the chips of the timeline's selection at the moment it is sent, which are the chips the drawer and
the command bar show; a right-click on a clip selects it before "Ask about this" keeps its chip. The menu and the bar
close when the revision changes, and dalcy-ui refuses a message whose chips are from another revision. Each try of a
send, with the CSRF value and the page token it may need, waits up to 10 seconds for dalcy-ui's answer; it is sent
again, with the same number, at most twice, and the drawer then says whether dalcy-ui refused it or never answered. A
request that dalcy-ui refuses because the page's CSRF value or token is no longer valid is sent again once the page
has a new one. When the page cannot get them in time, or a send runs out of tries, the page stops asking by itself.
The next click or form submit anywhere on the page, or the next shortcut key, gets them again and then does what that
click, submit or key does, once. A key typed in a text field, or with Ctrl, ⌘ or Alt held (other than Ctrl-K), is not a
shortcut and does not count.

## Run

```sh
go install github.com/dalcyhq/dalcy-ui/cmd/dalcy-ui@latest
dalcy-ui ~/videos/trip
```

`dalcy-ui` prints a one-time URL on `127.0.0.1` and opens it with `$BROWSER`, `wslview` or `xdg-open`.
`--no-open` only prints it. Ctrl-C stops the server.

`--listen ip:port` sets the address, `127.0.0.1:0` (a random loopback port) by default; `0.0.0.0:8080` listens on
every interface. The server accepts only requests whose Host is `127.0.0.1` or `localhost` (when loopback reaches the
listener), the listen IP, or a name given with `--allow-host name` (repeatable, at most 16, without a port), each with
the bound port. Writes must also come from that same origin. dalcy-ui refuses to start on an address that is not
loopback without `--allow-host`, and the printed URL names the first `--allow-host`. It also refuses port 80, a port
not in plain decimal (`080`), an IPv6 zone and an IPv4-mapped IPv6 address, because a browser rewrites them in the
URL and its Host would not match. For the same reason an `--allow-host` must be an IP address in canonical form
(`100.64.0.7`, `fd7a:115c:a1e0::7`) or a lowercase DNS name whose labels are 1 to 63 of `a-z`, `0-9` and `-`, do not
start or end with `-`, and whose last label starts with a letter. A label starting with `xn--` is refused; give the
ASCII name or the IP address:

```sh
dalcy-ui --no-open --listen 0.0.0.0:8080 --allow-host box.example.ts.net ~/videos/trip
```

A listener that is not loopback exposes a server that runs dalcy on the folder and an agent that runs commands to
everyone who can reach the port. Only the one-time launch URL stands between them and it. Use it only on a trusted
network, such as a tailnet.

Behind `tailscale serve`, dalcy-ui can sign in a phone or another browser by its Tailscale login instead of the
launch URL. Listen on loopback, name the serve host and each login allowed in:

```sh
dalcy-ui --no-open --listen 127.0.0.1:8080 --allow-host box.example.ts.net --tailscale-user alice@example.com ~/videos/trip
tailscale serve --bg 8080
```

Serve proxies `https://box.example.ts.net/` to the port and adds the `Tailscale-User-Login` header after removing any
the browser sent. dalcy-ui trusts that header only on a request from loopback, where serve connects from, and only for
a listed login. Such a request gets that login's session, made on first use, so each request signs in again after
dalcy-ui restarts. Requests that are not from serve (another address, another login, no header, Funnel traffic or a
tagged device) still need the launch URL. Any program on this machine can send the header too, so use it only on a
machine whose local users you trust.

Every `dalcy` command runs inside bubblewrap. It sees the opened folder, `/usr`, the `dalcy`, `ffmpeg` and `ffprobe`
programs and five `/etc` entries. Of the host's files it may write only `.dalcy/` inside the folder, except `dalcy
init` for New edit, which writes in the folder; its `/tmp` is an empty one of its own. The browser receives only the
sheets, drafts, stills, scope images and renders that dalcy wrote in its own session's job folders, under `.dalcy/ui/jobs/`, and the media
files the project names, inside the folder.
dalcy-ui reads the project's `media:` map only to name each clip's file; when it cannot read the map, the timeline
shows the media keys. dalcy-ui refuses a folder path that holds a symlink and a `.dalcy`
that is a symlink or a file.

Claude runs inside bubblewrap too, launched with `--restricted --tools Read,Glob,Grep --strict-mcp-config`. It sees
the folder read-only, its own program under `~/.local/share/claude` and `~/.claude` read-only, and writes only its
token file, its session folder for this folder under `~/.claude/projects/` and a `~/.claude.json` that dalcy-ui makes
for each run. It has the host network. Its only other tools are dalcy-ui's `get_selection` and `propose_plan`, reached
through `dalcy-ui mcp`, a bridge that calls the server with a token of the browser session. dalcy-ui answers
`get_selection` at once, shows `propose_plan` to the user, makes an allowed one into a plan card, and refuses any
other tool. When Claude reports another
tool list than that, dalcy-ui stops it. Closing the dalcy-ui tab stops Claude within about ten seconds; a plan
still waiting for an answer is then refused and can no longer be answered. A reload keeps it running. Sign in to Claude in a terminal
(`claude`, then `/login`); dalcy-ui never reads the token file.

Uploading to YouTube needs a Google Cloud project and OAuth client, made once.
[docs/youtube-setup.md](docs/youtube-setup.md) gives the steps.

## Requirements

Linux or WSL, Go 1.26, `dalcy`, FFmpeg 9.1 or newer with `ffprobe` beside `ffmpeg`, and bubblewrap (`bwrap`) with
unprivileged user namespaces. At start-up dalcy-ui names each missing program and exits 1. It warns when `claude` is
not installed; the drawer needs it. A Chromium-based browser (Edge, Chrome) is the one tested.

## License

PolyForm Noncommercial 1.0.0, the same as dalcy. See `LICENSE`.
