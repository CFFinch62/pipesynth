# PipeSynth

PipeSynth compiles short stream programs into standalone bash scripts built from standard Unix tools. The design and roadmap are in [pipesynth-development-plan.md](pipesynth-development-plan.md); Phases 1 to 3 are done, and so is the Phase 4 bundle.

## Use

Building needs Go 1.22 or later. The scripts need bash and GNU tools on Linux. The tests also need a C compiler and Python 3.

```sh
go build -o pipesynth ./cmd/pipesynth
./pipesynth ops                                           # list functions and parameters
./pipesynth build -o novel.sh examples/novel_errors.ps    # compile
./novel.sh                                                # reads today.log and baseline.log here
```

A program names streams and ends with one pipeline that produces the output:

```text
stream users = file("users.tsv") | sort(col=1)
stream tx    = file("tx.tsv")    | sort(col=1)

join(users, tx)
  | group_sum(key_cols="1,2", val_col=3, decimals=2)
  | emit("report.tsv")        # or emit(stdout)
```

Regexes are written `/like this/`, and everything after `#` is a comment. Section 5.2 of the plan has the full rules. Tools that generate pipelines can write them as JSON graphs instead; [examples/](examples/) has each program in both forms.

The compiler rejects unknown or badly typed parameters, unused streams, and inputs that are not sorted the way a tool needs. If a file is already sorted, say so with `file("x", sorted=true)`, adding `sorted_col` if it is sorted by a column.

File names travel as NUL-terminated records, and the compiler converts them to lines and back as stages need. A newline inside a name shows up as a NUL byte in line output, so the name stays one record.

A script exits non-zero if any stage fails, but it may have printed partial output by then, so check the exit status.

## Optimization

The compiler moves filters ahead of sorts, drops sorts that make no difference and gives the rest more memory. The output stays byte-identical.

```sh
./pipesynth build -explain program.ps     # show what changed
./pipesynth build -mode none program.ps   # compile exactly as written
./pipesynth bench program.ps              # compare both on your data, in the current directory
```

The default mode, `fastest`, lets each sort that reads a pipe use up to 256 MB of memory. Use `-mode smallest`, or `@opt mode = "smallest"` in the program, where memory is tight.

## Add a missing tool

If a program calls a function that does not exist, `gaps` starts it for you:

```sh
./pipesynth gaps visits.ps                 # writes tools/NAME/ for each missing function; -lang python for Python
./pipesynth build -tools tools -o visits.sh visits.ps
PATH="$PWD/tools/NAME:$PATH" ./visits.sh
```

Each directory holds starter code, a specification (`gap_spec.json`) and the manifest that tells the compiler about the tool. Put a comment beside the call and it becomes the tool's description. Finish the TODOs, compile the C version with the command at the top of its source, and check that the manifest matches what you wrote. Until then the tool exits with an error.

## Run it elsewhere

```sh
./pipesynth build -tools tools -bundle visits.tar.gz visits.ps
tar -xzf visits.tar.gz && ./visits/run.sh
```

The archive holds the script, the custom tools it uses and `bundle.json`, which describes the inputs and requirements. It needs no `PATH` setup. The target still needs bash and the GNU tools, and the script names any that are missing before it starts. Compile C tools with `-static` if the target may have different libraries.

## Layout

| Path | Purpose |
|---|---|
| `internal/registry` | Tool manifests, their schema, parameter checking and argument rendering |
| `internal/dsl` | Language lexer, parser and translation to graphs |
| `internal/dag` | Graph validation, and delimiter and sort-order tracking |
| `internal/gap` | Specifications and starter code for missing tools |
| `internal/opt` | Optimizer |
| `internal/emit` | Bash script generation |
| `internal/shell` | Shell quoting |
| `internal/bundle` | Archives that carry a script and its custom tools |
| `bench` | Benchmark programs; `bench/run.sh` runs them on generated data |
| `prototype` | The original Python prototype, kept for reference |

## Test

```sh
go test ./...
go test ./internal/emit ./internal/dsl -update          # accept intended changes to the generated scripts
go test ./internal/opt -programs 6000                    # compare more random programs before and after optimization
go test ./internal/dsl -fuzz FuzzCompile -fuzztime 60s   # look for parser crashes
```

Every operator in the manifests must have a test that runs it.
