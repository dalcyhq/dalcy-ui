# dalcy-ui

dalcy-ui is a local browser editor for [dalcy](https://github.com/dalcyhq/dalcy), in its first stage. Today it
opens a folder and lists the media files at its top level with their size, picture size, frame rate, length and
codecs from `dalcy probe`, and each video's `dalcy sheet` (a labelled still for every second). Its chat page
(`/chat.html`, linked from the media page) talks to the user's installed `claude`. Claude can read the folder, ask for
the selection and propose a plan; each plan shows as a card that the user allows or declines. The selection and plans
are stubs: no timeline exists yet, and an allowed plan changes nothing. The timeline and previews come later.

## Run

```sh
go install github.com/dalcyhq/dalcy-ui/cmd/dalcy-ui@latest
dalcy-ui ~/videos/trip
```

`dalcy-ui` prints a one-time URL on `127.0.0.1` and opens it with `$BROWSER`, `wslview` or `xdg-open`.
`--no-open` only prints it. Ctrl-C stops the server.

Every `dalcy` command runs inside bubblewrap. It sees the opened folder, `/usr`, the `dalcy`, `ffmpeg` and `ffprobe`
programs and five `/etc` entries. Of the host's files it may write only `.dalcy/` inside the folder; its `/tmp` is
an empty one of its own. The browser receives only the
sheet images that dalcy wrote for its own session. dalcy-ui refuses a folder path that holds a symlink and a `.dalcy`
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
