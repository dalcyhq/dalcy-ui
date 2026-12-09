# dalcy-ui

dalcy-ui is a local browser editor for [dalcy](https://github.com/dalcyhq/dalcy), in its first stage. Today it
opens a folder and lists the media files at its top level with their size, picture size, frame rate, length and
codecs from `dalcy probe`, and each video's `dalcy sheet` (a labelled still for every second). The timeline,
previews and the coding agent beside them come later.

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

## Requirements

Linux or WSL, Go 1.26, `dalcy`, FFmpeg 9.1 or newer with `ffprobe` beside `ffmpeg`, and bubblewrap (`bwrap`) with
unprivileged user namespaces. At start-up dalcy-ui names each missing program and exits 1. It warns when neither
`claude` nor `codex` is installed. A Chromium-based browser (Edge, Chrome) is the one tested.

## License

PolyForm Noncommercial 1.0.0, the same as dalcy. See `LICENSE`.
