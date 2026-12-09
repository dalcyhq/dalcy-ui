# dalcy-ui

dalcy-ui is planned as a local browser editor for [dalcy](https://github.com/dalcyhq/dalcy). It is meant to open a
folder of media, show the clips on a timeline, play previews, and put the user's own coding agent (Claude Code or
Codex) beside them, with `dalcy` and the agent started inside a bubblewrap sandbox.

Today `dalcy-ui` prints its usage and exits with status 2. There is no server and no sandbox launcher yet.

## Requirements

Linux or WSL, Go 1.26, `dalcy`, FFmpeg 9.1 or newer, and bubblewrap (`bwrap`).

## License

PolyForm Noncommercial 1.0.0, the same as dalcy. See `LICENSE`.
