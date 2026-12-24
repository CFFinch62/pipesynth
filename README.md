# PipeSynth

PipeSynth compiles short stream programs into standalone bash scripts built from standard Unix tools. The design and roadmap are in [pipesynth-development-plan.md](pipesynth-development-plan.md), and all five of its phases are done: the compiler and optimizer, starter code for missing tools, bundles, the C library, Python and Node bindings, the socket server, and the workbench with its Gap Builder.

## Use

The full user guide is built into PipeSynth: open it with the **Guide** button in the workbench, or write it to a file with `./pipesynth guide` and open that in a browser. This README is a summary.

Each [release](https://github.com/CFFinch62/pipesynth/releases) has `pipesynth` and `pipesynthd` ready to run, for Linux and macOS. Building them needs Go 1.22 or later.

The scripts need bash and the GNU tools. Linux has them. On macOS, install them with Homebrew and put them first on `PATH`; the guide's "On macOS" section has the commands. The tests also need a C compiler and Python 3, and use Node 22.18 or later if it is installed.

```sh
go build -o pipesynth ./cmd/pipesynth
./pipesynth ops                                           # list functions and parameters
./pipesynth guide                                         # write the user guide to pipesynth-guide.html
./pipesynth check examples/novel_errors.ps                # say what is wrong with a program, if anything; -json for editors
cd examples/data                                          # sample files for the examples
../../pipesynth run ../novel_errors.ps                    # compile and run; reads today.log and baseline.log here
../../pipesynth build -o /tmp/novel.sh ../novel_errors.ps # or write the script, to run anywhere
/tmp/novel.sh
```

A program names streams and ends with one pipeline that produces the output:

```text
stream users = file("users.tsv") | sort(col=1)
stream tx    = file("tx.tsv")    | sort(col=1)

join(users, tx)
  | group_sum(key_cols="1,2", val_col=3, decimals=2)
  | emit("report.tsv")        # or emit(stdout)
```

Regexes are written `/like this/`, and everything after `#` is a comment. Section 5.2 of the plan has the full rules. Tools that generate pipelines can write them as JSON graphs instead; [examples/](examples/) has five programs in both forms, with sample data to run them on.

The compiler rejects unknown or badly typed parameters, unused streams, and inputs that are not sorted the way a tool needs. A script can take arguments: `arg(1)` reads the file named by the first, and `$2` in place of a value, as in `take($2)`, takes it from the second, so that `./words.sh essay.txt 10` works on any text. The script checks each value before it runs, and a value is never run as code. `take($2 or 10)` gives a value a default, `arg(1, stdin=true)` reads standard input when no file is named, `emit($3)` writes the file that an argument names, and `--help` prints how to call the script and the comment that opens the program. If a file is already sorted, say so with `file("x", sorted=true)`, adding `sorted_col` if it is sorted by a column.

File names travel as NUL-terminated records, and the compiler converts them to lines and back as stages need. A newline inside a name shows up as a NUL byte in line output, so the name stays one record.

A script exits non-zero if any stage fails, but it may have printed partial output by then, so check the exit status.

## Workbench

```sh
./pipesynth workbench program.ps        # prints an address to open in a browser
./pipesynth workbench -open program.ps  # opens it in the browser for you
scripts/workbench.sh program.ps         # rebuilds if needed, then opens it
```

To start it from anywhere with one word, link the script onto your `PATH`, for example `ln -s "$PWD/scripts/workbench.sh" ~/.local/bin/psw`, then run `psw program.ps` in the folder that holds your data.

The workbench shows the program beside its graph and checks it as you type. Click any pipe in the graph to run the program up to that point on the sample input and see the first 25 records, with tabs and record ends marked, and how many records and bytes came through. **Count every pipe** labels each pipe with its count. Probes run the program as written, before optimization, and save nothing: copies that `tee` would write go to a temporary directory. Files the program reads are found in the directory where the workbench started.

Click a stage to change its parameters or the streams it reads, or to delete it; click a pipe and choose **Insert a stage here** to add one. A stage that reads two streams, such as `join` or `filter_by_set`, takes the pipe as its first and a named stream as its second; pick one the program defines, or define a new one from a source such as `file`. **Name as a stream** splits the pipeline at a pipe, so other stages can read that data by name. The workbench rewrites only the text concerned, keeps comments, and refuses a change that would not compile. Ctrl+Z in the program undoes it.

A function that no tool provides shows in amber, and the rest of the graph still works, so you can see the records the missing tool would get. Click it to open the Gap Builder, which shows what the program needs from the tool and starts it in C or Python, as `gaps` does (below), in `tools/` or the directory `-tools` names. Click the stage again for its code: edit it, **Build** it with `cc` (Python is syntax-checked), and **Test with the sample** to run the program through it. Clicking a compiler message selects its line. A tool that is not built has a dashed border. An exported script finds custom tools on `PATH`, or use a bundle.

**New** starts a new program and **Open…** opens another, so `./pipesynth workbench` with no file is enough to begin. **Run** shows the whole program's output for the sample input and the arguments you give; **Copy command** copies the `pipesynth run` command with those arguments. **Save** writes the program; **Export script** writes the optimized script. The page is served on 127.0.0.1 only, and its address includes a secret token, because the workbench runs commands.

## In VS Code

`editors/vscode` is an extension that highlights `.ps` programs and marks their errors as you type, by running `pipesynth check`. Its README says how to install it.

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

## Call it from another program

Programs in other languages can run pipelines without writing scripts to disk, in two ways. Both take a `.ps` or `.json` program, or a compiled script such as a bundle's `run.sh`.

**The C library** runs pipelines inside the host process. The interface is in [cmd/libpipesynth/pipesynth.h](cmd/libpipesynth/pipesynth.h), and [bindings/python/pipesynth.py](bindings/python/pipesynth.py) wraps it for Python:

```sh
go build -buildmode=c-shared -o libpipesynth.so ./cmd/libpipesynth
```

```python
import pipesynth                                # with PIPESYNTH_LIB=./libpipesynth.so
top = pipesynth.run("top.ps", b"b\na\n")        # bytes in, bytes out
pipesynth.run_file("top.ps", "in.tsv", "out.tsv")
pipesynth.run("words.ps", args=["essay.txt", 10])  # a program that takes arguments
```

**`pipesynthd`** compiles pipelines once and serves them over a Unix socket that only you can use. Node and any other language with sockets can talk to it:

```sh
go build -o pipesynthd ./cmd/pipesynthd
./pipesynthd 1=top.ps 2=clean.ps                # socket: $XDG_RUNTIME_DIR/pipesynth.sock
```

```python
with pipesynth.Client() as client:
    top = client.run(1, b"b\na\n")
```

```ts
import { Client } from "./bindings/node/pipesynth.ts";
const client = await Client.connect();
const top = await client.run(1, "b\na\n");
const words = await client.run(2, "", ["essay.txt", 10]);  // arguments, as in Python: client.run(2, args=[...])
```

Each request still starts bash and the pipeline's tools, so a small pipeline takes a few milliseconds either way. Failures raise `PipelineError` with the exit status and the first part of stderr. `pipesynthd -h` lists its limits on parallel jobs and on input and output size. The framing is in section 8.3 of the plan.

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
| `internal/program` | Loading a program or a JSON graph |
| `internal/runner` | Running a pipeline for a host program |
| `internal/daemon` | The `pipesynthd` server and its framing |
| `internal/workbench` | The workbench server and its page |
| `cmd/libpipesynth` | The C library and its header |
| `cmd/pipesynthd` | The socket server |
| `bindings` | Python and Node bindings, and a test that they agree |
| `editors/vscode` | The VS Code extension: highlighting, and errors from `pipesynth check` |
| `examples` | Example programs with sample data; see its README |
| `bench` | Benchmark programs; `bench/run.sh` runs them on generated data |
| `scripts` | `release.sh` builds the release archives; `workbench.sh` starts the workbench |
| `prototype` | The original Python prototype, kept for reference |

## Test

```sh
go test ./...
go test ./internal/emit ./internal/dsl -update          # accept intended changes to the generated scripts
go test ./internal/opt -programs 6000                    # compare more random programs before and after optimization
go test ./internal/dsl -fuzz FuzzCompile -fuzztime 60s   # look for parser crashes
```

Every operator in the manifests must have a test that runs it.

GitHub Actions runs the tests on Linux and macOS for each pull request. To release, push a tag such as `v0.1.0`: the release workflow tests it, builds the archives with `scripts/release.sh` and publishes them.

## License

MIT; see [LICENSE](LICENSE).
