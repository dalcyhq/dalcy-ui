# dalcy-ui

dalcy-ui is a local browser editor for [dalcy](https://github.com/dalcyhq/dalcy). It will open a folder of media,
show the clips on a timeline, play previews, and put the user's own coding agent (Claude Code or Codex) beside them.
Every `dalcy` command and the agent run inside a bubblewrap sandbox that sees only the opened folder.

The command exists but does nothing yet.

## Requirements

Linux or WSL, Go 1.26, `dalcy`, FFmpeg 9.1 or newer, and bubblewrap (`bwrap`).

## License

PolyForm Noncommercial 1.0.0, the same as dalcy. See `LICENSE`.
