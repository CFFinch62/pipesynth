# PipeSynth handoff

Written 2026-12-18 at release v0.6.4, updated 2026-12-24 at v0.6.5. For an agent picking the project up with no earlier context.

## What this is

PipeSynth compiles a short pipeline program (`.ps`) or a JSON graph into a standalone bash script built from standard Unix tools. It also has a browser workbench for writing programs and inspecting the data on each pipe.

- Repository: https://github.com/CFFinch62/pipesynth (public, MIT)
- Language: Go 1.22, standard library only
- Owner: Charles Finch, credited in the app as "Charles Finch - Fragillidae Software"
- Start with `README.md`. The user guide is `internal/workbench/guide.html`; `./pipesynth guide` writes it to a file.

## How the owner works

- Commit straight to `main`. No branches, no pull requests.
- Push only when asked. The usual request is "push it and tag vX.Y.Z".
- Release steps after a push:
  1. Wait for CI: `gh run watch`.
  2. Tag: `git tag -a vX.Y.Z -m "PipeSynth vX.Y.Z"` and push the tag.
  3. Wait for the release workflow.
  4. Download the linux-amd64 archive, check it against `checksums.txt`, and run `pipesynth version`.
- Update the guide and README in the same commit as each feature.
- Never put an email address in commits, files or anything published. The repository's git config already uses a GitHub noreply address; leave it.
- The file `pipesynth-backup-before-rewrite.bundle`, one folder above the repository on the original machine, holds old history with a private email. Never publish it.

## Build and test

```sh
go build -o pipesynth ./cmd/pipesynth
gofmt -l . && go vet ./... && go test ./...
```

- Commit only if `go test ./...` exits 0. Check the exit status itself; do not pipe the output through something that hides it.
- On the original machine, tests ran under a memory cap, because VS Code had been killed for running out of memory there:
  `systemd-run --user --scope --quiet -p MemoryMax=2G -p MemorySwapMax=0 go test ./...`
- Tests need bash and the GNU tools. Some also use a C compiler, Python 3, Node 22.18 or later and `jq`, and skip what is missing.
- Golden scripts live in `internal/emit/testdata` and `internal/dsl/testdata`. After an intended change to generated scripts, run both packages' tests with `-update`.

To try the workbench on the examples:

```sh
cd examples/data && ../../pipesynth workbench -open ../novel_errors.ps
```

`-open` opens the page in the default browser. `scripts/workbench.sh` rebuilds the binary when the source is newer and then starts the workbench with `-open`. On the original machine it is linked as `~/.local/bin/psw`, which the owner uses to start the workbench from any folder. Keep that script's path stable.

## Where things are

| Path | Purpose |
|---|---|
| `cmd/pipesynth` | The command: `build`, `run`, `check`, `bench`, `gaps`, `ops`, `workbench`, `guide`, `version` |
| `internal/dsl` | Lexer, parser, translation to graphs, source edits |
| `internal/dag` | Graph validation and the script's arguments |
| `internal/registry` | `manifests.json`, one entry per function, and parameter checking |
| `internal/opt` | Optimizer |
| `internal/emit` | Bash script generation |
| `internal/workbench` | The server, its page in `static/`, and the guide |
| `internal/runner`, `internal/daemon`, `cmd/libpipesynth`, `cmd/pipesynthd`, `bindings` | Running pipelines from other programs |
| `editors/vscode` | VS Code extension |
| `examples` | Programs with sample data and expected output |

The workbench page is embedded in the binary. After changing anything under `internal/workbench/static`, rebuild and restart the workbench.

## Open work, most important first

### 1. A script sometimes hangs on macOS

- **Symptom.** The CI job `test (macos-latest)` failed on the first run of each of three pushes in a row and passed on a rerun. On the v0.6.5 push (2026-12-24) it passed on the first run, so the hang is intermittent. `TestSetOperationsWithoutComm` in `internal/emit/setop_test.go` reports "script did not finish cleanly: signal: killed", which is the test's 20-second timeout.
- **What is known.** All three hangs were in the variant that defines `awk() { gawk "$@"; }` in the script. It did not reproduce on Linux in 15 repeats of the test.
- **Two guesses, neither proven.**
  - A race in named pipes on macOS: the writer opens, writes little or nothing and closes before the blocked reader re-checks, so the reader waits forever. If so, it predates this test and affects any two-input stage with tiny input.
  - Something specific to redirecting a named pipe into a shell function, where the shell itself opens the pipe before running the function.
- **Where to look.** `internal/emit/bash.go`: the `mkfifo` wiring in `statement` and `pipeline`, and `setopFunc`.
- **Limit.** There is no Mac to test on. The only evidence comes from CI, so each experiment costs a push to `main`. Get the owner's agreement before pushing experiments.
- **Until it is fixed.** `gh run rerun <id> --failed` clears the failure.

### 2. Confirm one spelling

The credit reads "Fragillidae Software", exactly as the owner typed it. The finch family is spelled "Fringillidae". The owner was asked twice and has not answered. If it changes, the string is in:

- `cmd/pipesynth/main.go`
- `internal/workbench/static/index.html`
- `internal/workbench/guide.html`
- `internal/workbench/workbench_test.go`

### 3. Scripts on stock macOS and POSIX sh

- Generated scripts need bash 4 and the GNU tools. Stock macOS has bash 3.2 and BSD tools.
- The CI job `stock-macos` runs the script tests with what macOS ships. It is expected to fail and does not block CI. Its log lists the failing tests, which is the starting list for a portable emitter.
- This is a large job: in effect a second script backend. Nothing is started.

### 4. Smaller items

- **uutils `comm` bug.** Worked around in generated scripts since v0.6.1 and confirmed on Ubuntu's CI runner. It has not been reported upstream. A report would post publicly under the owner's GitHub account, so ask first. The cause: uutils coreutils 0.10.0 compares lines with their newline attached, so "a" sorts after "a<TAB>b".
- **VS Code extension.** Never loaded in a real VS Code. Only its checking code is tested, with Node. Packaging with `npx @vscode/vsce package` has not been run.
- **`json` function.** Needs `jq`, which was not installed on the original machine, so its test only ever ran in CI.
- **`split` function.** Slow on macOS when keys alternate, because it reopens a file on each key change.
- **Compile time.** It grows quadratically with the number of stages: 2,000 stages take 0.4 s, 20,000 take over 10 s. Not investigated.
- **Date parsing.** Left out on purpose: it needs `gawk`-only functions.
- **Changelog.** There is none, and the GitHub releases have no notes. The owner was offered one and has not answered.
- **Copy command button.** Clipboard writing was never seen working, because the headless test browser refused clipboard access. Only the fallback, showing the command in the status line, was confirmed.

## What recent releases added

| Version | Added |
|---|---|
| v0.6.0 | Optional arguments, standard input for a file argument, `--help` in scripts, `emit($2)`, seven new functions, `pipesynth check`, the VS Code extension, Run and Copy command in the workbench, arguments for the C library and `pipesynthd` |
| v0.6.1 | Workaround for the uutils `comm` fault |
| v0.6.2 | New and Open buttons in the workbench |
| v0.6.3 | About box, credit in the guide and in `pipesynth version` |
| v0.6.4 | About button beside Guide in the workbench |
| v0.6.5 | `workbench -open`, and the launcher `scripts/workbench.sh` |

## Decisions already made

Do not reopen these without the owner asking:

- No Zig starter code and no koffi binding for Node.
- Node talks to `pipesynthd` over a socket; Python uses the C library or the socket.
- The workbench listens on 127.0.0.1 only, with a token in its address, because it runs commands.
- A probe in the workbench never writes files: `tee`, `split` and `emit` are redirected to a temporary folder.
- A script argument is always checked by the script before use and is never run as code.
