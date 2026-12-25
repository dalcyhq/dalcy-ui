# dalcy-ui

dalcy-ui is a local browser editor for [dalcy](https://github.com/dalcyhq/dalcy). Open a folder, use chat to edit
the project, and review the rendered candidate in the browser. On a phone, Result sits above the conversation.
On a desktop, Result and the conversation sit beside each other.

Open Media to see the folder's top-level media files, their size, codecs, duration and frame rate, and the labelled
contact sheets from `dalcy sheet`. In a folder without a project, New edit runs `dalcy init`, which writes
`edit.dalcy.yaml` with one clip per media file. New edit refuses to replace an existing file. A failed project
check shows its diagnostic under Result and in Media.

dalcy-ui looks at `edit.dalcy.yaml` five times a second and shows a project that another program saved once `dalcy
check` passes. While the check fails, dalcy-ui runs it again at least every 30 seconds, so adding a missing media file
clears the error without a save. `edit.dalcy.yaml` must be a regular file of at most 16 MiB, or a relative link to one
inside the folder. When the opened folder is moved or another folder takes its place, the page reports that and shows
no project until the folder is back at its path or you open the project again.

Add clips, in Media, sends videos, sounds and still pictures from the browser (a phone's camera roll, say) into the
folder: `.mp4`, `.mov`, `.m4v`, `.mkv`, `.webm`, `.avi`, `.mxf`, `.m4a`, `.wav`, `.mp3`, `.aac`, `.flac`, `.png`, `.jpg`
and `.jpeg`. A new project needs at least one video. The files go one at a time, each up to 8 GiB, and the page shows
the progress of each. A file is written as `.<name>.part` and moved to its name when it is whole, so a cut upload leaves
no media file. dalcy-ui refuses a name that is already in the folder, a name with a path or a leading dot, and a second
upload while one runs. It then lists, probes and sheets the new file. A new project starts when the first video is in.

Result shows the preview as one video that grows while dalcy renders the whole project in sections of up to four
seconds. It starts by itself when a project loads, and after a change to the project it starts again at the frame you
were watching. Rendering does not start playback. Play it at any time; it waits where nothing is ready yet. A seek
renders that place first. Stop preview rendering keeps what is ready, and Play renders on. Sections are saved, up to
4 GiB per project, and are used again after a reload. A browser without Media Source cannot play the preview. The
label says what is ready. Open Jobs to see dalcy's recent sheets, drafts and stills with their state and running time.
Jobs run one at a time. A new draft or still supersedes the earlier viewer job. Only the newest page can start a job or
write to the project. An older page asks the user to reload.

While it renders one section of the preview, dalcy-ui renders the next one too, at the lowest priority, while at least
half of the processor time is free and 4 GiB of memory is available. The second render stops when other work leaves less
than a quarter of the processor time or 2 GiB, when anything else needs dalcy's renderer, and with Stop. Another one
starts no sooner than 10 seconds after a lack of room stopped one. A machine with fewer than four processors always
renders one at a time.

Render video renders the whole program (`dalcy render -o`) as a job that drafts and stills do not supersede. When it
is done, Save video downloads the file as `<folder>-<date>.mp4`; a newer render replaces the file only once it is
done. The button stays disabled while any page of the session renders, and a render made before the project's
last change is marked older. The browser saves the file on the device that shows the page: in its download folder on a
computer, in Downloads on Android, or in Files on iOS.

Applied edits lists the ops of the checked project, oldest first, followed by its clip transitions. A cut
reads as its program time range, measured after the earlier ops, and how many picture frames it removed, when it removed any. A layer reads as
its ID and range, with its effects when dalcy-ui read the project file at the same revision it checked. The list is
open beside the conversation on a desktop and closed under Result on a phone.

Each op, and each named track other than the first video track, has an on/off button and a Delete button. Turning an edit
off takes it out of the project file and keeps it in `.dalcy/ui/off-edits.json`, so previews and renders leave it out;
turning it on puts it back in its place. Delete asks first and cannot be undone. dalcy-ui changes the project only when
`dalcy check` accepts the result. A cut cannot be turned off or deleted while a later cut or layer exists, because
their times count from after it. Saved preview sections that an edit changes are kept, so turning it back shows them
without rendering again. To change an edit, use the chat.

Undo last change puts back the project file from before the last applied plan or direct edit by the chat agent, and Redo
brings the change back. dalcy-ui keeps up to 20 changes in `.dalcy/ui/history.json`, also after a restart. Both refuse
when the project file changed since, by hand or with an on/off button, so no newer change is lost. The on/off buttons are
not steps of undo. When the project changed after the agent's last answer, dalcy-ui says so with your next message.

The chat panel streams replies from the selected agent. Claude is the default. Use `--agent codex` to start with
the installed Codex CLI instead. Ask about the preview time attaches
the program position and project revision to the next message. Use × to remove that position before sending.
Ctrl-K or / focuses the composer. The page clears an attached position when the project revision changes. Each
message keeps the context it had when sent. Notices show when a tool is refused or the agent cannot start.
Replies show the agent's Markdown for bold, inline code, code blocks, lists and simple tables.

Either agent can edit the project YAML using the dalcy project guide. At the end of its turn, dalcy-ui checks the edit
and sends errors back for correction. If the check passes and the live revision still matches, dalcy-ui
publishes the edit and refreshes the preview and Applied edits.

Either agent can read the folder, ask for the current revision, and propose a plan of dalcy ops. Allowing the
tool call prepares the checked candidate and its preview. Review plans opens the proposal
named beside the conversation. Each plan shows its steps in program frames after earlier ops, its frame count
changes, the project file diff, and the before/after stills. Draft prepares a playable comparison around that
position. Preview again refreshes the stills and drops the earlier draft.

Apply commits the candidate only at its base project revision and while its preview's input files and links still
match their recorded digests. When the files changed, Preview again produces a new comparison. When the project
changed, Rebuild asks the agent for a new proposal. Discard removes the card and its preview files, and removes the
plan folder unless another card uses it. Discard is disabled while dalcy works for the card.

After each answer, dalcy-ui saves the conversation under `$XDG_STATE_HOME/dalcy-ui/` or
`~/.local/state/dalcy-ui/`, one file per folder and agent, readable only by the user. The next session with the same
agent continues the conversation. The drawer reports when the state directory overlaps paths visible to the agent
or when a saved conversation cannot be resumed. Use New conversation to start again.

The page retries failed sends with the same request number. It renews refused page credentials before retrying.
When retries run out, the next click, submit or shortcut starts a fresh renewal and runs the requested action once.

## Run

```sh
go install github.com/dalcyhq/dalcy-ui/cmd/dalcy-ui@latest
dalcy-ui ~/videos/trip
```

`dalcy-ui` prints a one-time URL on `127.0.0.1` and opens it with `$BROWSER`, `wslview` or `xdg-open`.
`--no-open` only prints it. Ctrl-C stops the server.

`--demo` marks the startup project as a demo. Its first change creates a sibling project named
`Demo copy` and applies the change there. The copy includes the demo's files, its applied-edit history
and the mattes its project uses, but leaves preview caches behind. The demo files may total at most 1 GiB.

`--whisper-models <dir>` supplies models for chat's clip tightening. English uses `ggml-base.en.bin`;
Japanese selects `ggml-large-v3-turbo-q5_0.bin`, `ggml-small.bin`, or `ggml-base.bin`, in that order.
The directory is read-only in dalcy's sandbox. Without the flag or for other languages, tightening finds silences only.

`--detect-model <model.xml>` enables a general detector. `--detect-format` selects `coco6` or `ssd7`, and
`--detect-classes` selects comma-separated model labels and IDs, such as `person:0,car:2`.
`--detect-person-model <model.xml>` and `--detect-face-model <model.xml>` configure dedicated models; Dalcy UI uses
them for every request for `person` or `face`. It matches classes by name and uses the ID that the model's class map
gives. When the dedicated model cannot look for the requested classes, or no model has them, the request is refused with
the reason, and no other model runs instead. Their formats default to `coco6`, and their class maps
default to `person:0` and `face:0`; the `--detect-person-format`, `--detect-face-format`, `--detect-person-classes`
and `--detect-face-classes` flags override those defaults. `--detect-runtime <dir>` optionally names a Python virtual
environment for inference. Each OpenVINO IR `.xml` model and its sibling `.bin` weights are mounted read-only in
dalcy's sandbox. The local Python 3 environment must provide OpenVINO,
OpenCV and NumPy. Detection samples at most 300 source frames per request and stops when the agent session or request
is cancelled. The agent can request `detect_objects` with selected model classes. It reports sampled timestamps where
none of the selected classes were detected; it cannot
prove that nobody appears between samples. The agent inspects candidate ranges and proposes a plan card. Only Apply
changes the project.

For mosaics, the agent can request a detector matte and propose a masked pixelated mosaic layer. The matte uses padded
detector boxes, not object silhouettes. Configure `--detect-classes` with the right class for the model. A face
detector only finds faces; it does not establish that every person was found. Detection samples frames and can miss
people between samples or during fast movement. The report names uncovered intervals, and the matte leaves long gaps
uncovered. A mosaic also covers its clip during a dissolve, a fade or a wipe. It cannot follow a slide, a zoom or a cover,
so the chat names the frames that stay without a mosaic. Dalcy reads a frame every 0.1 seconds for the matte, or less
often when the range is longer than about 290 seconds.

A mosaic follows a clip whose speed was changed to a constant value. It cannot follow a speed that varies or smooth slow
motion. It also needs a source with at least 20 frames per second, or one whose frames fit evenly into the program's,
such as 8 or 12 in 24.

A new mosaic over a clip that already has one takes the place of the old one, so that an edit does not add a second
mosaic by accident. In a project with a cut, a new mosaic goes before the first cut, so that the cut takes the same
frames from the mosaic as from the picture. Two people in one clip can each have their own mosaic; the agent then names
the mosaic that stays.

In the turn that runs a detection the agent changes the project only through a review plan. In later turns it can edit the
project directly again, but it can only remove a mosaic, not change one, and it cannot change the frame rate while there is
one. When such an edit leaves frames without the mosaic they had, dalcy-ui names these times in the chat. A plan that would
do this names them on its card, before you apply it.

A short or weak detection of a real face can stay uncovered. Dalcy UI passes `--matte-track-peak 0.8` and
`--matte-track-support 0.5`, which draw a tracked face only when one of its boxes scores 0.8 or three score 0.5, and
only within half a second of a box that scores 0.5. A weak stretch of up to about one second between two such parts of a
track is covered too, when the face stays near the same place and there is no cut. Without these rules the mosaic also
lands on water, hands and foliage. To make a matte that draws every detected box, run `dalcy detect` in the project's `.dalcy/ui` folder without
the two options, over the same range as the clip in the timeline. Then set the mosaic layer's `matte` `file` in the
project file to `.dalcy/ui/analysis/all-faces.mkv`:

```sh
dalcy detect --from 0 --to 30 --every 0.5 --confidence 0.2 --model face.xml --classes face:0 --format ssd7 \
  --matte-every 0.1 --matte-out analysis/all-faces.mkv ../../clip.mp4
```

Review the coverage and preview before applying the plan. The plan does not change the project until you
choose Apply.

The bundled face-detection model is configured as `face:0`. Renaming that label to `person:0` does not turn it into a
person detector. Whole-person mosaics require `--detect-person-model` with a model trained to detect people. Dalcy's
compatible COCO DETR ResNet-50 example uses `person:0` and the `coco6` format. Configure both model flags to keep
face mosaics available while enabling whole-person mosaics.

Mosaics require an installed Dalcy whose `dalcy guide project` lists the `mosaic` effect. For example, install the
current Dalcy main commit with `go install github.com/dalcyhq/dalcy/cmd/dalcy@4c55bd605cbd42f45cff5a728337a0177140710e`.
When the installed guide lacks `mosaic`, dalcy-ui explains that requirement and does not substitute blur.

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

YouTube, beside Render video in Result, opens a dialog with Sign in to YouTube and the upload form. Sign in works when
dalcy-ui runs with `--youtube-client file`; without it the button stays off and says so. The file is the JSON of a
Google Web application client whose first redirect URI is `https://<name>/oauth/youtube/callback`, where `<name>` is
an `--allow-host` name that `tailscale serve` answers on; dalcy-ui refuses to start with another redirect URI or
without `--tailscale-user`. The sign-in asks Google for the `youtube.upload` scope with PKCE, and dalcy-ui takes
Google's answer only once, within 10 minutes, in the dalcy-ui session that started the sign-in. It keeps the token in
`$XDG_STATE_HOME/dalcy-ui/youtube-token.json`, readable only by the user, and never sends it to the browser. When
Claude's sandbox can reach that directory, dalcy-ui keeps no token and the line beside Sign in says why.

Upload the rendered video sends the session's newest Render video with the title (1 to 100 characters), description
(up to 5000), privacy (private unless chosen otherwise) and the made-for-kids and paid product placement answers (no
unless ticked). YouTube refuses `<` and `>` in the title and description, so dalcy-ui does too. dalcy-ui sends the
file in 8 MiB parts in its own process, one upload at a time; after a failed part it asks YouTube how much arrived and
goes on from there, and gives up after 5 failed requests in a row that make no progress. The line beside the button
shows the bytes sent, then the video's link or YouTube's reason. When Google refuses the saved token, it asks to sign
in to YouTube again. An upload stops when dalcy-ui stops; the next upload starts from the first byte.

Every `dalcy` command runs inside bubblewrap. It sees the opened folder, `/usr`, the `dalcy`, `ffmpeg` and `ffprobe`
programs, the library files outside `/usr` that `ldd` names for `ffmpeg` and `ffprobe`, and five `/etc` entries. Of the host's files it may write only `.dalcy/` inside the folder, except `dalcy
init` for New edit, which writes in the folder; its `/tmp` is an empty one of its own. The browser receives only the
sheets, drafts, stills, scope images and renders that dalcy wrote in its own session's job folders, under `.dalcy/ui/jobs/`, and the media
files the project names, inside the folder. dalcy-ui refuses a folder path that holds a symlink and a `.dalcy`
that is a symlink or a file.

Claude runs inside bubblewrap with `--restricted --tools Read,Glob,Grep,Edit,Write --strict-mcp-config`. It sees the
project folder, its own program under `~/.local/share/claude` and `~/.claude` read-only. It can write to its token
file, its session folder, a temporary `~/.claude.json`, and a private project copy mounted under `.dalcy/agent-edit/`.
dalcy-ui grants Edit and Write only for the private project copy. Claude reaches `get_selection` and `propose_plan`
over the host network through `dalcy-ui mcp`, which calls the server with the browser session's agent token. dalcy-ui
answers `get_selection` at once and asks the user before making a proposed plan card. A turn that asks for a plan
card publishes no direct edit, also when the request fails or the user declines it. With `edited_file`, `propose_plan`
takes the agent's private project copy instead of ops, for a change that no op makes, such as a title. dalcy-ui then
makes the card without asking and lists what the copy changes. A mosaic in the copy must pass the checks of a plan with
ops, and the card names each mosaic that the copy moves or removes. If Claude reports a different tool list, dalcy-ui
stops it. Closing the dalcy-ui tab stops Claude within about ten seconds. A plan
still waiting for an answer is then refused and can no longer be answered. A reload keeps it running. Sign in to Claude in a terminal
(`claude`, then `/login`); dalcy-ui never reads the token file.

Codex runs through its app server inside bubblewrap and uses the same dalcy tools. Its commands can read the
project, write inside the private edit directory, and run with network access disabled. Codex keeps thread state in the
private `dalcy-ui-codex` directory beside `dalcy-ui` in the state directory. It borrows `~/.codex/auth.json`
read-only when available. If Codex needs to refresh that login, sign in with `codex login` on the host and restart
dalcy-ui. To let Codex refresh its own credentials, set `CODEX_HOME` to the private `dalcy-ui-codex` state
directory when running `codex login`.

Uploading to YouTube needs a Google Cloud project and OAuth client, made once.
[docs/youtube-setup.md](docs/youtube-setup.md) gives the steps.

## Requirements

Linux or WSL, Go 1.26, `dalcy`, FFmpeg 9.1 or newer with `ffprobe` beside `ffmpeg`, and bubblewrap (`bwrap`) with
unprivileged user namespaces. At start-up dalcy-ui names each missing required program and exits 1. It also runs
`ffmpeg -version` and `ffprobe -version` in the sandbox and exits 1 with the reason when one does not run there. The default
drawer needs `claude`. With `--agent codex`, put `codex` on PATH. A Chromium-based browser (Edge, Chrome) is the one tested.

## License

PolyForm Noncommercial 1.0.0, the same as dalcy. See `LICENSE`.
