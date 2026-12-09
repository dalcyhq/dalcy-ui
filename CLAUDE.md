# Instructions for agents

- Tests live in the private `dalcyhq/dalcy-ui-test` repository. NEVER add `*_test.go` or `testdata/` here; write them
  in dalcy-ui-test and pin them. Read `docs/testing.md` before running or changing tests.
- dalcy-ui runs `dalcy` as a subprocess and reads its `--json` output. NEVER import dalcy packages.
- Every `dalcy` command runs through the bubblewrap launcher in `internal/sandbox`. NEVER start dalcy another way.
- Docs describe the current code only: no history or change notes.
