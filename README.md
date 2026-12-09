# dalcy-ui

dalcy-ui is a local browser editor for [dalcy](https://github.com/dalcyhq/dalcy), in its first stage. Today it
opens a folder and lists the media files at its top level with their size, picture size, frame rate, length and
codecs from `dalcy probe`, and each video's `dalcy sheet` (a labelled still for every second).

In a folder without a project, New edit runs `dalcy init`, which writes `edit.dalcy.yaml` with one clip per media
file. dalcy-ui refuses New edit when that file exists, and dalcy refuses too. The timeline shows the project's tracks
and clips from `dalcy check`, before cuts: clips stay at their base frames, and each op is a marker at the base frames
it covers. Clips show frames that the browser decodes from the media file, read through the clip's speed; a clip
whose file the browser cannot play, or is not sent, or that has a speed ramp, shows its name and why. The timeline
zooms from the whole project to single frames (Ctrl+wheel, `+` and `-`). Space plays and pauses the playhead, J, K
and L shuttle, the arrow keys step one frame, and I and O mark a range. The chips under the timeline show the
selected clip (by its ID, or by its place such as `tracks[0].clips[1]` when it has none), the marked range and the
playhead, each with the coordinate (`base`) and the revision it was made in. The page sends the latest selection to
dalcy-ui for `get_selection`. When a send fails or gets no answer within 5 seconds, the page says so under the chips
and sends the latest selection again until dalcy-ui takes it.

The viewer under the timeline follows the playhead. Clicking a clip shows its source file at the playhead. D (or
Draft here) asks dalcy for a draft of the program from 1 second before the playhead to 4 seconds after it (`dalcy
render --range --draft`), and the viewer plays it. While the viewer's video plays, it moves the playhead. A clip whose
file the browser cannot play shows a still from `dalcy still` instead. Until the draft or still asked for last is
ready, the viewer shows its state and no picture. The label says what the viewer shows and the
playhead's place in the program, after cuts. The progress strip lists dalcy's jobs (sheets, drafts, stills and scope
checks) with their state and running time. Jobs run one at a time; a new draft or still supersedes the one before it,
which stops first. Scopes shows a waveform, a vectorscope and a luma histogram of the viewer's frame, drawn by the
browser and marked approximate: with WebGL2 they use every pixel, or every fourth pixel when a frame takes over 8 ms,
and without WebGL2 they use canvas 2D at 480×270. Check with dalcy runs `dalcy scope` on the same program frame and
shows FFmpeg's waveform and vectorscope beside them. Only the page opened last can change the selection or ask for
jobs: an older tab, or the page before a reload, says it is out of date and asks for a reload. A control that cannot work
yet stays on the page, disabled, and its tooltip says why.

The chat page (`/chat.html`, linked from the media page) talks to the user's installed `claude`. Claude can read the
folder, ask for the timeline's selection and propose a plan; each plan shows as a card that the user allows or
declines. Plans are stubs: an allowed plan changes nothing.

## Run

```sh
go install github.com/dalcyhq/dalcy-ui/cmd/dalcy-ui@latest
dalcy-ui ~/videos/trip
```

`dalcy-ui` prints a one-time URL on `127.0.0.1` and opens it with `$BROWSER`, `wslview` or `xdg-open`.
`--no-open` only prints it. Ctrl-C stops the server.

Every `dalcy` command runs inside bubblewrap. It sees the opened folder, `/usr`, the `dalcy`, `ffmpeg` and `ffprobe`
programs and five `/etc` entries. Of the host's files it may write only `.dalcy/` inside the folder, except `dalcy
init` for New edit, which writes in the folder; its `/tmp` is an empty one of its own. The browser receives only the
sheets, drafts, stills and scope images that dalcy wrote under `.dalcy/preview/` for its own session and the media
files the project names, inside the folder.
dalcy-ui reads the project's `media:` map only to name each clip's file; when it cannot read the map, the timeline
shows the media keys. dalcy-ui refuses a folder path that holds a symlink and a `.dalcy`
that is a symlink or a file.

Claude runs inside bubblewrap too, launched with `--restricted --tools Read,Glob,Grep --strict-mcp-config`. It sees
the folder read-only, its own program under `~/.local/share/claude` and `~/.claude` read-only, and writes only its
token file, its session folder for this folder under `~/.claude/projects/` and a `~/.claude.json` that dalcy-ui makes
for each run. It has the host network. Its only other tools are dalcy-ui's `get_selection` and `propose_plan`, reached
through `dalcy-ui mcp`, a bridge that calls the server with a token of the browser session. dalcy-ui answers
`get_selection` at once, shows `propose_plan` to the user, and refuses any other tool. When Claude reports another
tool list than that, dalcy-ui stops it. Closing the chat tab stops Claude within about ten seconds; a plan
still waiting for an answer is then refused and can no longer be answered. A reload keeps it running. Sign in to Claude in a terminal
(`claude`, then `/login`); dalcy-ui never reads the token file.

## Requirements

Linux or WSL, Go 1.26, `dalcy`, FFmpeg 9.1 or newer with `ffprobe` beside `ffmpeg`, and bubblewrap (`bwrap`) with
unprivileged user namespaces. At start-up dalcy-ui names each missing program and exits 1. It warns when neither
`claude` nor `codex` is installed; the chat page needs `claude`. A Chromium-based browser (Edge, Chrome) is the one tested.

## License

PolyForm Noncommercial 1.0.0, the same as dalcy. See `LICENSE`.
