# Testing

dalcy-ui's tests live in the private `dalcyhq/dalcy-ui-test` repository.
This checkout holds no `*_test.go` files, and `.gitignore` ignores `*_test.go` and `testdata/`.
Without the tests, `go build ./...` passes and `go test ./...` reports no test files.

## Requirements

The sandbox and media tests run real programs: `bwrap` (bubblewrap), `ffmpeg` and `ffprobe` 9.1 or newer, and
`dalcy` on `PATH`. `.github/dalcy-ref` names the dalcy commit CI installs:

```sh
go install "github.com/dalcyhq/dalcy/cmd/dalcy@$(cat .github/dalcy-ref)"
```

The agent tests run a fake `claude` (the test binary itself) in the real sandbox, so they need `bwrap` but no
Claude login.

## Run the live acceptance run

Tests behind the `live` build tag drive the installed, signed-in `claude` in the sandbox with `--model haiku`. They
cost model calls, so CI does not run them. Run them on Linux or WSL after the overlay below:

```sh
go test -tags live -run Live -v ./internal/agent
```

## Run the tests locally

`.github/private-tests-ref` pins the dalcy-ui-test revision that CI uses.
From the dalcy-ui checkout, clone dalcy-ui-test, check out the pinned revision and extract its files over the checkout:

```sh
gh repo clone dalcyhq/dalcy-ui-test .tmp/dalcy-ui-test
git -C .tmp/dalcy-ui-test checkout --detach "$(cat .github/private-tests-ref)"
git -C .tmp/dalcy-ui-test archive HEAD | tar -x --exclude=README.md -C .
go test ./...
```

Extraction overwrites existing files at the same paths, except that the dalcy-ui-test `README.md` is skipped.

Do not run `go mod tidy` without the overlay. Nothing else imports testify, so tidy drops it from `go.mod`.

## Time an edit and Render video

Tests behind the `speed` build tag print how long a preview section takes before and after an edit, and how long Render
video takes, on a project they generate with FFmpeg. CI does not run them. Run them alone after the overlay above:

```sh
systemd-run --user --scope -p MemoryMax=8G -p MemorySwapMax=0 \
  go test -tags speed -run TestSpeed -count 1 -v ./internal/media
```

Set `DALCY_UI_SPEED_DIR` to a folder to keep the generated clips for the next run.

## Change a test

1. Edit the tests in a dalcy-ui-test worktree and push them to a branch there.
2. Fast-forward dalcy-ui-test `main` to that branch, so the revision survives the branch being deleted.
3. Put the new `main` revision in `.github/private-tests-ref` in the dalcy-ui change.

## CI

The `suite` and `lint` jobs overlay the pinned tests first, so the test code is linted too.
`suite` runs `internal/web`, whose tests start Chrome, in a step after every other package, so Chrome never starts
beside the sandbox tests' bubblewrap runs.
The `test` job passes only when `suite` passed; it is the check the main branch requires.
The `.github/actions/private-tests` action gets a token limited to dalcy-ui-test from the dalcy-testing-bot GitHub App.
It needs the `DALCY_TEST_APP_ID` variable and the `DALCY_TEST_APP_PRIVATE_KEY` secret.
Pull requests from forks cannot read private tests, so CI fails them with an error.
