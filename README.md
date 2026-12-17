# PipeSynth

PipeSynth compiles a graph of stream operators into a standalone bash script built from standard Unix tools. The design and roadmap are in [pipesynth-development-plan.md](pipesynth-development-plan.md); Phase 1 is done.

## Use

Building needs Go 1.22 or later. The scripts need bash and GNU tools on Linux.

```sh
go build -o pipesynth ./cmd/pipesynth
./pipesynth ops                                             # list operators and parameters
./pipesynth build -o novel.sh examples/novel_errors.json    # compile
./novel.sh                                                  # reads today.log and baseline.log here
```

A pipeline file lists nodes, each with an operator, its inputs in order, and parameters. `root` names the node whose output goes to stdout. See [examples/](examples/).

The compiler rejects unknown or badly typed parameters, cycles, unused nodes, mixed NUL and newline streams, and inputs that are not sorted the way a tool needs. If a file is already sorted, set `"sorted": true` on its source (plus `sorted_col` if it is sorted by a column).

A script exits non-zero if any stage fails, but it may have printed partial output by then, so check the exit status.

## Layout

| Path | Purpose |
|---|---|
| `internal/registry` | Tool manifests, their schema, parameter checking and argument rendering |
| `internal/dag` | Pipeline parsing, validation, and delimiter and sort-order tracking |
| `internal/emit` | Bash script generation |
| `internal/shell` | Shell quoting |
| `prototype` | The original Python prototype, kept for reference |

## Test

```sh
go test ./...
go test ./internal/emit -update    # accept intended changes to the generated scripts
```

Every operator in the manifests must have a test that runs it.
