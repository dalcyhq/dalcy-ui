# Instructions for agents

- Tests live in the private `dalcyhq/dalcy-ui-test` repository. NEVER add `*_test.go` or `testdata/` here; write them
  in dalcy-ui-test and pin them. Read `docs/testing.md` before running or changing tests.
- dalcy-ui runs `dalcy` as a subprocess and reads its `--json` output. NEVER import dalcy packages.
- Every `dalcy` command runs through the bubblewrap launcher in `internal/sandbox`. NEVER start dalcy another way.
- Docs describe the current code only: no history or change notes.
- Tests and manual checks MUST make no audible sound, helper scripts included: start Chrome with `--mute-audio`, run
  players with a null audio output (`SDL_AUDIODRIVER=dummy` for ffplay), and run `dalcy-ui` with `--no-open` (the
  browser it opens is not muted).
