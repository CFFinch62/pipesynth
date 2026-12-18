# PROJECT DEVELOPMENT PLAN: Stream-Oriented Tool-Composition Programming System (PipeSynth)

## 1. Executive Summary & Core Philosophy
This document defines the architecture, specifications, DSL grammar, optimization rules, integration APIs, and phased implementation roadmap for building a **Stream-Oriented Tool-Composition Programming System** (working codename: **PipeSynth**).

### Core Design Mandate
* **Paradigm:** Dataflow & Stream Composition grounded in the classic POSIX/Unix philosophy (*"do one thing and do it well"*).
* **Goal:** Eliminate monolithic application code by decomposing problems into atomic data transformations, matching those atoms against an indexed registry of small standalone binaries (POSIX/GNU coreutils + custom micro-tools), identifying missing tool gaps, and compiling an optimal, minimal-footprint execution pipeline.
* **Key Targets:**
  1. **Smallest End Script Size:** Emit clean bash scripts with no runtime bloat. Pure POSIX `sh` and `execline` targets come later. Correctness outranks size: error handling is never dropped to make a script shorter, in any mode.
  2. **Highest Throughput & Accuracy:** Leverage kernel ring-buffer pipes, `LC_ALL=C` byte-level processing, predicate pushdown, operator fusion, and multi-core `xargs -P` fan-out.
  3. **Strict Stream Contracts:** Enforce newline-delimited records (`\n`), unambiguous internal field delimiters (`\t` or `\x1f`), and null-byte path safety (`\0`).

---

## 2. System Boundaries (Capabilities & Non-Goals)
AI agents implementing or extending this system MUST enforce these architectural boundaries:

| Dimension | Supported Scope (In-Bounds) | Excluded Scope (Out-of-Bounds) |
| :--- | :--- | :--- |
| **Data Structures** | Line-delimited records, TSV/CSV streams, logs, raw binary/hex streams, filesystem trees, key-value telemetry. | Deeply nested recursive graphs, arbitrary DOM/AST trees, cyclic in-memory object graphs. |
| **State & Memory** | Stateless row-by-row filters, sliding windows, external-memory sorting/joining (GBs processed in MBs of RAM). | Low-latency random-access mutations (e.g., OLTP cell updates in a live database). |
| **Execution Model** | Batch ETL pipelines, log/sensor analytics, build/asset automation, CLI workers, modular data-crunching sub-tasks. | Interactive 60fps GUIs, complex bidirectional network state machines (WebSockets, game loops). |
| **Latency Profile** | Stream processing where throughput dominates; sub-second batch jobs; persistent Unix socket mode for micro-jobs. | Sub-millisecond synchronous function calls. Every run starts bash and the pipeline's tools, about 5 ms for a small pipeline, with or without the daemon. |

---

## 3. System Architecture (4-Stage Synthesis & Compilation Pipeline)

```text
[ Problem Spec / DSL Source + Sample Data ]
                    │
                    ▼
┌────────────────────────────────────────────────────────┐
│ STAGE 1: Decomposition & DAG Planner                   │
│ - Parses DSL or problem spec into a Directed Acyclic   │
│   Graph (DAG) of atomic relational/stream operators.   │
│ - Infers stream schemas, delimiters, and sort state.   │
└───────────────────┬────────────────────────────────────┘
                    │
                    ▼
┌────────────────────────────────────────────────────────┐
│ STAGE 2: Capability Registry & Gap Analyzer            │
│ - Queries JSON Tool Manifests for matching operators.  │
│ - Identifies unmatched DAG nodes ("Tool Gaps") and     │
│   emits formal Micro-Tool Scaffolding Specs.           │
└───────────────────┬────────────────────────────────────┘
                    │
                    ▼
┌────────────────────────────────────────────────────────┐
│ STAGE 3: Cost-Based Optimizer & Graph Rewriter         │
│ - Predicate Pushdown (move filters earliest).          │
│ - Operator Fusion (merge adjacent grep/cut/sed -> awk).│
│ - Sort Elision (skip redundant sorts via metadata).    │
│ - Locale (LC_ALL=C) & Parallelism (xargs -P) injection.│
└───────────────────┬────────────────────────────────────┘
                    │
                    ▼
┌────────────────────────────────────────────────────────┐
│ STAGE 4: Script Emitter & Runtime Harness              │
│ - Generates standalone POSIX script + dependency list. │
│ - Wraps streams with strict exit-code & delimiter checks│
└────────────────────────────────────────────────────────┘
```

---

## 4. Atomic Stream Algebra & Tool Capability Registry

### 4.1 Canonical Pipeline Stages
Every problem decomposes into five canonical transformation categories:
1. **Ingest & Normalize:** Raw sources (`file`, `stdin`, `dir`, `binary`) $\rightarrow$ canonical newline-delimited stream.
2. **Select & Project:** Row filtering (`Filter`) and column/byte slicing (`Project`).
3. **Order & Align:** External merge sorting (`Sort`) and topological dependency ordering (`TopoSort`).
4. **Reduce, Join & Set-Op:** Aggregation (`GroupCount`, `Sum`), relational joins (`InnerJoin`, `LeftJoin`), and set operations (`Intersect`, `DiffLeft`, `Union`).
5. **Format & Fan-Out:** Alignment (`TableFormat`), stream splitting (`Tee`), and parallel worker dispatch (`ParallelMap`).

### 4.2 Baseline POSIX/GNU Tool Reference Matrix
The Capability Registry comes pre-populated with formal manifests for classic Unix utilities:

* **Filtering & Editing:** `grep` (regex line predicate), `sed` (stream regex substitution/line deletion), `awk` (field-aware pattern-action processor & associative reducer), `tr` (single-char transliteration/squeeze/delete), `strings` (printable text extraction from binary).
* **Field Projection & Reshaping:** `cut` (column/byte slicer), `paste` (horizontal line zipper), `join` (relational sorted-key join), `column` (aligned table formatter), `fold` / `fmt` (line/paragraph wrapping), `expand` / `unexpand` (tab/space conversion), `nl` / `pr` (numbering & pagination).
* **Sorting, Set Theory & Routing:** `sort` (external merge sort), `uniq` (adjacent deduplication & frequency count), `comm` (3-column sorted set comparison: `-23` for $A - B$, `-12` for $A \cap B$), `tsort` (topological sort), `wc` (line/word/byte counters), `cat` / `tac` (forward/reverse stream), `head` / `tail` (windowing & `tail -n +2` header stripping), `tee` (T-junction stream tap), `split` / `csplit` (stream chunking), `shuf` (reservoir sampling).
* **Comparison & Integrity:** `diff` / `patch` (unified delta generation & application), `cmp` (fast byte-level equivalence check), `sha256sum` / `cksum` (content hashing).
* **Filesystem & Execution Bridges:** `find` (predicate tree walker with `-print0`), `xargs` (stream-to-argument adapter with `-0` and `-P` concurrency), `tar` / `cpio` (stream archivers), `dd` (raw block copier), `basename` / `dirname` (path parsing), `stat` / `file` (inode metadata & magic-byte detection), `mktemp` (atomic scratch paths).
* **Math, Logic & Encoding:** `bc` / `dc` (arbitrary-precision infix & RPN calculators), `test` (`[`) / `expr` (predicate evaluation), `seq` (numeric sequence generator), `m4` (macro preprocessor), `od` / `hexdump` (binary-to-hex/octal dumpers), `base64` (binary-safe ASCII framing).
* **Process & Concurrency Control:** `timeout` (SLA watchdog), `flock` (advisory file locking), `envsubst` (safe environment variable templating), `ps` / `pgrep` / `kill` (process inspection & signaling).

### 4.3 Tool Capability Manifest Schema
The schema is [internal/registry/tool_manifest.schema.json](internal/registry/tool_manifest.schema.json) and the core manifests are in [internal/registry/manifests.json](internal/registry/manifests.json). Each manifest declares:

* **Identity:** `id`, `binary`, `package`, `category`, `algebraic_op` (the name in DAG files) and `dsl_name` (the function name in the DSL).
* **Typed parameters:** `params`, with types, defaults and limits, checked before anything is emitted.
* **Arguments:** `argv`, a list of words rather than a command string. The emitter does all shell quoting, so a parameter can never become shell code.
* **Stream contract:** `io_contract`, including the sort order each input needs (`requires_order`) and the order of the output (`output_order`). Order is tracked per column and direction, because a join on column 2 is not satisfied by a sort on column 1.
* **Exit status:** `ok_exit_codes` (for example `[0, 1]` for `grep`, where 1 means no match), `closes_early` for tools such as `head` that cause SIGPIPE upstream, and `stderr_is_failure` for tools such as `bc` that exit 0 on errors.

### 4.4 Delimiter Conversion
The compiler inserts a conversion wherever a stage reads lines and its input is NUL-terminated, or the reverse. Stages that read the same stream share one conversion.

* **Lossless:** the conversion swaps the two bytes (`tr '\0\n' '\n\0'`). A newline inside a file name becomes a NUL byte within the line, so the name stays one record, and converting back restores it. Plain `tr '\0' '\n'` would split it into two records.
* **Explicit use:** the same conversions are available as `to_lines()` and `to_nul()`, for example to save a NUL-terminated list.
* **Sort order:** a conversion discards the known order, because swapping the bytes can change it.
* **Fields:** tab is the only field separator between stages. `select` and `cut` read other separators through their `delimiter` parameter and output tabs, so neighbouring stages never disagree about fields.
* **Raw streams:** nothing is converted next to a stage that reads or writes raw bytes, such as `tr`.

### 4.5 Gap Analyzer Specification
A function that no manifest provides is a gap. `pipesynth gaps program.ps` infers its contract from how the program uses it and writes a directory `tools/NAME` holding three files:

1. **`gap_spec.json`:** the missing tool's specification.
   * `gap_id`, `function` and `called_at` (source positions).
   * `functional_description`: the comment beside the call, or a TODO.
   * `params`: names, types and example values. Unnamed values become `arg1`, `arg2` and so on. A parameter that some calls leave out is optional.
   * `input_schema` and `output_schema`: framing taken from the neighbouring stages, and the output columns that later stages read.
   * `constraints`: O(1) memory unless the task needs state, no third-party dependencies, byte semantics, and the exit codes.
2. **`manifest.json`:** a normal manifest (Section 4.3), so `build -tools tools` treats the tool like any other. It starts from cautious assumptions, such as unsorted output. Edit it if the tool guarantees more.
3. **Starter code** in C99 or Python: argument parsing, a record loop without a length limit, NUL or newline framing, and error reporting.

Rules:

* Starter code exits with "not implemented yet" until its author removes that line. Copying input through unchanged would let a pipeline give wrong results without an error.
* Existing tool directories are never overwritten.
* Apart from its gaps, the program must be valid. A name close to an existing function is reported as a possible typo.
* Scripts find custom tools on `PATH`, except in a bundle (Section 8.4), which carries its own.

---

## 5. The PipeSynth DSL Specification

### 5.1 Design Goals
* Declarative, whitespace-clean syntax (no shell quoting/escaping nightmares).
* First-class support for branching DAGs (streams assigned to named variables and merged via multi-input operators like `join` or `diff_left`).
* Compiles directly to minimal POSIX `sh` / `bash` (with `<(...)` process substitution) or `execline`.

### 5.2 Formal EBNF Grammar

Lexical rules: `#` starts a comment that runs to the end of the line. A statement continues across a line break before or after `|`, and newlines inside parentheses and brackets are ignored. `\` escapes the next character in strings (`\"`, `\\`, `\n`, `\t`), and `\/` is a slash inside a regex. Stage names are the `dsl_name` values in the manifests.

```ebnf
program        = { [ statement ] NEWLINE } ;
statement      = assignment | pipeline_expr | directive ;
directive      = "@opt" IDENT "=" literal ;
assignment     = "stream" IDENT "=" pipeline_expr ;
pipeline_expr  = ( call | IDENT ) { "|" call } [ "|" sink_expr ] ;

call           = IDENT "(" [ arg_list ] ")" ;
sink_expr      = "emit" "(" ( "stdout" | STRING ) ")" ;

arg_list       = arg { "," arg } [ "," ] ;
arg            = named_arg | positional_arg ;
named_arg      = IDENT "=" ( literal | SCRIPT_ARG ) ;
positional_arg = literal | SCRIPT_ARG | IDENT ;

literal        = STRING | REGEX | NUMBER | BOOLEAN | LIST ;
LIST           = "[" [ STRING { "," STRING } [ "," ] ] "]" ;
IDENT          = [a-zA-Z_][a-zA-Z0-9_]* ;
STRING         = '"' { ESCAPE | ANY_CHAR_EXCEPT_QUOTE_OR_BACKSLASH } '"' ;
REGEX          = '/' { ESCAPE | ANY_CHAR_EXCEPT_SLASH_OR_BACKSLASH } '/' [ 'i' ] ;
ESCAPE         = '\' ANY_CHAR ;
NUMBER         = [0-9]+ ( '.' [0-9]+ )? ;
BOOLEAN        = "true" | "false" ;
SCRIPT_ARG     = '$' [1-9] [0-9]? [ "or" ( STRING | REGEX | NUMBER ) ] ;
(* in emit: stdout, a STRING, or a SCRIPT_ARG whose default, if any, is a STRING *)
```

Rules beyond the grammar:

* **Streams:** must be defined before use, defined once, and used at least once. A bare name in an argument list is a stream. Piping into a function supplies its first stream, so `a | join(b)` equals `join(a, b)`.
* **Arguments:** positional values fill parameters in the order `pipesynth ops` lists them and come before named ones. Regex parameters take only `/.../`; the `i` flag sets `ignore_case`.
* **Script arguments:** `arg(1)` is a source that reads the file named by the script's first argument, and `$2` in place of a value takes it from the second. A script takes exactly as many arguments as its program uses and checks each before it runs anything. Only a value that the compiler does not need, and that cannot be read as code where the command puts it, may be `$n`: a whole number anywhere, and a pattern, text or path that is a word of its own in the command. A JSON graph writes `$2` as `{"arg": 2}`. `$2 or 10` gives a default, and `arg(1, stdin=true)` reads standard input when the file is left out or is `-`; arguments that may be left out come last. A script that takes arguments answers `--help` with its usage line, the comment that opens the program, and the defaults.
* **Output:** exactly one pipeline is not a `stream` definition, and it produces the output. Without `emit` it writes to stdout. `emit("file")` writes the file only after every stage has succeeded, so the file may also be an input. `emit($2)` writes the file that the script's second argument names, and `emit($2 or "out.txt")` gives it a default.
* **Reserved words:** `stream`, `emit`, `stdout`, `true` and `false`.
* **Options:** `@opt mode` is `"fastest"` (the default), `"smallest"` or `"none"`; see Section 6.2. `@opt locale` can only be `"C"`.

### 5.3 Reference DSL Example & Compiled Target
`match` keeps whole lines and `extract` outputs only the matched text.

**Input DSL (`novel_errors.ps`):**
```text
@opt mode = "fastest"

stream today    = file("today.log")    | extract(/ERR_[0-9]+/) | sort(unique=true)
stream baseline = file("baseline.log") | extract(/ERR_[0-9]+/) | sort(unique=true)
stream novel    = diff_left(today, baseline)

file("today.log")
  | extract(/ERR_[0-9]+/)
  | filter_by_set(novel)
  | sort()
  | count_adjacent()
  | sort(col=2, numeric=true, desc=true)
  | emit(stdout)
```

Codes are extracted before they are filtered. Filtering whole lines first, as in Example A of the reference PDF, also counts baseline codes that share a line with a novel one, and lets `ERR_1` match `ERR_12`.

**Compiled Output** (without the header and helper function; the full script is [internal/emit/testdata/novel_errors.sh](internal/emit/testdata/novel_errors.sh)):
```sh
tmp=$(mktemp -d)
trap 'kill $(jobs -p) 2>/dev/null || :; rm -rf -- "$tmp"' EXIT

mkfifo "$tmp/novel" "$tmp/today_set" "$tmp/baseline_set"
{ comm --check-order -23 "$tmp/today_set" "$tmp/baseline_set"; } > "$tmp/novel" & p1=$!
{ allow 1 grep -aoE -e 'ERR_[0-9]+' < today.log | sort -u; } > "$tmp/today_set" & p2=$!
{ allow 1 grep -aoE -e 'ERR_[0-9]+' < baseline.log | sort -u; } > "$tmp/baseline_set" & p3=$!
allow 1 grep -aoE -e 'ERR_[0-9]+' < today.log | allow 1 grep -aF -x -f "$tmp/novel" | sort | awk '{ s = $0 "" } NR > 1 && s != p { print p "\t" n; n = 0 } { p = s; n++ } END { if (NR) print p "\t" n }' | sort -n -r -t $'\t' -k 2,2
wait "$p1"
wait "$p2"
wait "$p3"
```

Extra inputs use named pipes and `wait` instead of `<(...)`, because bash discards the exit status of process substitutions: a missing `baseline.log` would otherwise give wrong results with exit status 0.

---

## 6. Optimizer Rules
The optimizer ([internal/opt](internal/opt/opt.go)) rewrites the DAG before code emission. Every rule must keep the output byte-identical, including the order of ties, and the rewritten graph is validated from scratch after each step.

Most rules rest on one fact: `sort` breaks ties on the whole line, so its output depends on which lines it reads and not on their order. `sort -u` on a column or by number is the exception, because it keeps whichever line came first. Rules leave those sorts alone.

### 6.1 Rules
1. **Filter before sorting:** `match`, `filter_by_set` and `select` without `fields` move ahead of `sort`. A `select` predicate must depend only on the current line, so `NR`, variables and assignments prevent the move.
2. **Unseen order:** a sort is dropped if a later stage sorts again or ignores order (`count`, the set of `filter_by_set`), with only line-by-line stages in between.
3. **Already sorted:** a sort is dropped if its input is already in exactly that order, or becomes `uniq` if it also removes duplicates. The output of `join` does not qualify, because ties in it are unsorted. Neither does a file declared `sorted=true`, because it may lack a final newline.
4. **Duplicates:** `sort | uniq` becomes `sort -u`.
5. **Conversions:** `to_lines` and `to_nul` cancel out.
6. **Sort buffer (mode `fastest` only):** a sort that reads a pipe gets `-S 256M`. Without it, `sort` starts with a small buffer because it cannot see the input size.

### 6.2 Modes
`@opt mode` or `build -mode` selects `fastest` (the default, all rules), `smallest` (rules 1 to 5) or `none`. `build -explain` lists the changes made to a program.

### 6.3 Rejected Passes
The original plan had two more passes. Both were measured and left out:

* **Operator fusion (`grep` + `cut` + `sed` into one `awk`):** 4 to 10 times slower on a 99 MB file, with more CPU time as well. `awk` is slower than the dedicated tools, and pipe stages already run in parallel.
* **Parallel filters (`xargs -P` around `grep`):** corrupts output. Processes sharing a pipe cut into each other's lines, which broke 95,900 of 15 million lines. With `--line-buffered` the output is intact, but about 10 times slower than the serial pipeline. Hashing stays parallel, because `sha256sum` writes whole lines.

Moving filters ahead of `join` is not implemented. It needs predicates that name their columns, which `match` does not have and awk predicates would have to be parsed for.

### 6.4 Verification
* `go test ./internal/opt` compares random programs with their optimized form on awkward data. `-programs N` sets how many.
* `pipesynth bench program.ps` compares time, memory and script size on real data, and fails if the outputs differ.
* `bench/run.sh` does so for a set of programs on over 100 MB of generated data.

---

## 7. Developer Environment & Workbench Specification
The development environment for PipeSynth should be built around **stream observability** rather than traditional imperative variable watches:

1. **Dual-Pane Synchronized Editor:**
   * Left pane: Text DSL editor with syntax highlighting, autocomplete from `tool_manifest` registry, and inline error diagnostics.
   * Right pane: Interactive visual DAG node-and-pipe graph (editing either pane updates the AST/DAG in real time).
2. **Live Pipe Tap Inspector (Automated `tee` Injection):**
   * Clicking any edge (pipe `|`) between two nodes injects a non-destructive `tee` probe on sample input data, displaying:
     * First 25 output records formatted with visible delimiter markers (`[TAB]`, `[NL]`).
     * Record count, total byte volume, and stage execution latency (ms).
     * Exit status code (`0` or non-zero error output from `stderr`).
3. **Interactive Gap Builder Wizard:**
   * Highlights unresolved DAG nodes in amber, displays the generated `gap_spec.json`, scaffolds a minimal C99/Zig/Python `stdin -> stdout` filter template, compiles/tests it against sample stream data, and registers the resulting binary into the local Tool Registry.

---

## 8. Host Connectivity & Integration APIs
External applications (Python, TypeScript, C#, Go, C++) can invoke PipeSynth pipelines as lightweight, high-speed modules via four interfaces:

### 8.1 Interface 1: Standard POSIX Executable Mode (`stdin` / `stdout`)
Every compiled pipeline is emitted as an executable script (`chmod +x`) accepting data via `stdin` or positional file arguments, writing results to `stdout`, and reporting structured errors on `stderr`.

### 8.2 Interface 2: C ABI Shared Library (`libpipesynth.so` / `.dll`)
Exposes a minimal C header (`pipesynth.h`) for direct FFI binding from any language:
```c
typedef struct {
    int exit_code;
    size_t bytes_in;
    size_t bytes_out;
    double elapsed_ms;
    char* error_msg; // Caller frees via ps_free_str()
} ps_result_t;

// Execute a compiled script or DSL string against file paths or memory buffers
ps_result_t ps_run_file(const char* pipeline_path, const char* input_path, const char* output_path);
ps_result_t ps_run_buffer(const char* pipeline_path, const uint8_t* in_buf, size_t in_len, uint8_t** out_buf, size_t* out_len);
void ps_free_buffer(uint8_t* buf);
void ps_free_str(char* str);
```

Built by `go build -buildmode=c-shared ./cmd/libpipesynth`, with the header in `cmd/libpipesynth/pipesynth.h`. A `.ps` or `.json` path is compiled on each call, which took about 0.6 ms of a 5 ms run in testing; pass a compiled script to skip that. A process that inherited the library through `fork()` gets an error instead of hanging in the Go runtime. The Python binding is `bindings/python/pipesynth.py` (ctypes). Node has no built-in FFI, so its binding uses the daemon (8.3) instead.

### 8.3 Interface 3: Local Unix Domain Socket Daemon (`pipesynthd`)
`pipesynthd 1=top.ps 2=clean.ps` compiles each pipeline once and serves it under its id. It cannot avoid `fork()/exec()`, as first planned: a pipeline is made of programs, so every request still starts them. What it saves is compiling on each call and loading the Go runtime into the host. It also lets languages without a convenient C FFI, such as Node, run pipelines using only their standard library.
* **Transport:** a Unix domain socket at `$XDG_RUNTIME_DIR/pipesynth.sock` that only its owner can use. `/tmp/pipesynth.sock` was rejected because `/tmp` is shared, so another user could take the name first. Windows named pipes are not implemented.
* **Framing (big-endian):** request `[4-byte magic "PSYN"][2-byte pipeline_id][4-byte payload_len][payload_bytes]` $\rightarrow$ response `[4-byte signed status][4-byte out_len][out_bytes]`. A request that gives the pipeline arguments starts with `PSYA` instead, and its payload starts with them, before the input: `[2-byte count]`, then `[4-byte length][bytes]` for each. Status 0 means success. Otherwise the body is the error message, and the status is the pipeline's exit status, or -1 if it did not run, as for an unknown id or a payload over the limit. A connection carries any number of requests, answered in order. Only a request without the magic closes it.
* **Limits:** `-jobs` (default: the number of CPUs), `-max-input` and `-max-output` (16 MiB each) keep memory bounded. SIGINT or SIGTERM lets requests in progress finish, then removes the socket.
* **Clients:** `pipesynth.Client` in the Python binding, and `bindings/node/pipesynth.ts`, which needs only Node's own modules.

### 8.4 Interface 4: Bundle Exporter (`-bundle`)
`pipesynth build app.ps -tools tools -bundle dist/app.tar.gz` writes an archive with one directory, `app/`:

* **`run.sh`:** the compiled script. Before it starts, it checks that every system tool it needs is installed, and otherwise lists the missing ones and exits with status 127.
* **`bin/`:** only the custom tools that this program uses. The script runs them by full path, so `PATH` does not matter, a custom tool cannot shadow a system tool, and the directory can be moved or linked to.
* **`bundle.json`:** what a host needs to know: the entry point, whether the pipeline reads standard input, the files it reads, where the output goes, the system tools it requires, and each custom tool's checksum and platform.

Building the same program twice gives identical bytes. The build fails if a custom tool has not been compiled, and warns if one needs shared libraries on the target; compiling with `-static` avoids that.

**BusyBox was rejected.** The original plan had an optional BusyBox for hosts with no tools at all. BusyBox has no `bash`, `join`, `comm` or `column`, and its `cut` and `tee` lack options that the scripts use. Targets need bash and the GNU tools listed in `bundle.json`.

---

## 9. Phased Implementation Roadmap for AI Agents

### Phase 1: Core Data Structures, Registry & Script Emitter (MVP) (complete)
* **Deliverables:**
  * Define `tool_manifest.schema.json` and populate initial manifests for the core POSIX/GNU tools (`grep`, `sed`, `awk`, `cut`, `paste`, `join`, `sort`, `uniq`, `comm`, `tr`, `wc`, `head`, `tail`, `tee`, `find`, `xargs`, `bc`, `sha256sum`, `column`, `tsort`).
  * Implement internal DAG representation (`Node`, `Edge`, `StreamSchema`) and topological traversal.
  * Build the POSIX `sh`/`bash` Script Emitter supporting linear pipes (`|`) and multi-input tools through named pipes.
* **Acceptance Criteria:** Given a JSON DAG for the 3 reference pipelines (log diff, parallel hash dedup, TSV join-aggregate), emit valid shell scripts that pass automated test suites on Linux with `LC_ALL=C`. The hash dedup pipeline must handle any filename, including spaces, which Example B of the reference PDF does not.

### Phase 2: DSL Parser & Gap Analyzer (complete)
* **Deliverables:**
  * (Done) Implement lexer and recursive-descent parser for the PipeSynth DSL (Section 5.2), with positioned errors for syntax, arguments, delimiters and sort order.
  * (Done) Implement delimiter inference across DAG edges, automatically inserting `tr` adapters where adjacent tools disagree (Section 4.4).
  * (Done) Build the Gap Analyzer to detect unmapped operators and emit `gap_spec.json`, a manifest, and C99/Python `stdin -> stdout` starter code (Section 4.5).
* **Acceptance Criteria:** Parsing invalid delimiter chains either auto-inserts a converter or emits a clear line-numbered compile error; unknown operators produce valid, compilable micro-tool templates.

### Phase 3: Optimizer Passes (complete)
* **Deliverables:**
  * Implement predicate pushdown, sort and duplicate elision, and sort buffer tuning. Operator fusion and `xargs -P` parallelization were measured and rejected (Section 6.3).
  * Add benchmark harness comparing unoptimized vs. optimized pipeline execution time, memory RSS, and emitted script byte size.
* **Acceptance Criteria:** Optimized pipelines demonstrate measurable reduction in execution time or process count on 100MB+ test datasets while producing byte-identical output.

### Phase 4: Host Integration APIs & Bundle Exporter
* **Deliverables:**
  * (Done) Implement `libpipesynth.so` C ABI wrapper (`ps_run_file`, `ps_run_buffer`) with a Python `ctypes` binding. (Decided) Node does not call the library: that would need a third-party FFI package such as koffi, which gains no speed (each run starts bash either way) and puts the Go runtime inside Node's process. Node uses the daemon.
  * (Done) Implement `pipesynthd` Unix Domain Socket server with binary framing protocol (Section 8.3), with Python and Node clients.
  * (Done) Implement the `-bundle` dependency tracer and archive packager (Section 8.4).
* **Acceptance Criteria:** External Python and TypeScript host scripts can invoke a compiled PipeSynth pipeline via both `libpipesynth.so` and the daemon's socket and verify output parity. `bindings/hosts_test.go` checks Python through both and Node through the socket against the runner's output; TypeScript through the library was dropped, as above.

### Phase 5: Visual Workbench & Live Pipe Tap IDE
* **Deliverables:**
  * Build lightweight cross-platform workbench (web/desktop) with synchronized DSL editor and DAG node canvas.
    * (Done) `pipesynth workbench` serves a page on 127.0.0.1, written with Go's standard library and plain JavaScript, so it needs no build step. The editor highlights, completes function names and marks errors as you type; the graph follows the last version that compiled, and clicking a node shows its line.
    * (Done) Editing in the graph: changing a stage's parameters, choosing which defined streams it reads, inserting a one-stream stage on any pipe and deleting a stage. Instead of printing the whole program from the graph, which would lose comments and layout, `dsl.Apply` rewrites only the text of the stage concerned and refuses a result that does not compile.
    * (Done) Streams from the graph. A stage that reads several streams, such as `join`, can be inserted on a pipe: the pipe is its first input, and each other input is a stream the program defines or a new one that starts with a source such as `file`. A new stream's definition goes after the last stream defined before the statement, or just above it, because a stream must be defined before use and an unused stream is an error. **Name as a stream** splits a pipeline at a pipe into `stream NAME = ...` and a statement that reads `NAME`, so other stages can read the same data; a test checks that this changes no data in any example. Stages that read several streams can be deleted when the result still compiles.
  * Implement interactive edge-clicking `tee` probe inspection and Gap Builder Wizard UI.
    * (Done) Clicking a pipe runs the program, unoptimized, up to that pipe's source and shows what Section 7 lists. Instead of inserting `tee` into the whole pipeline, a probe cuts the graph at that node (`dag.Graph.Upto`), so a later stage that stops early does not hide records. Copies that `tee` stages would save go to a temporary directory, and probes stop after a time limit.
    * (Done) The Gap Builder. A program whose only errors are missing functions still gets a graph, compiled with a placeholder for each, shown in amber; pipes before a gap can be probed and other stages edited. Clicking a gap shows the contract `dsl.FindGaps` inferred and `gap_spec.json`, and writes the starter code with `gap.Write`. The tool's code and manifest are then edited in the page, built with `cc` (Python is syntax-checked), and tested by probing the program through the tool with its directory on `PATH`. Saving a manifest reloads the tools, and a manifest that does not load is put back. Zig starter code is left out for now: Zig has not reached 1.0, and its standard library changes between releases, so a template would need updating to keep building.
* **Acceptance Criteria:** User can load a sample dataset, wire/edit a 5-stage pipeline, inspect live intermediate rows at any pipe junction, scaffold a custom C99 filter for a gap, and export a standalone script.

---

## 10. Coding & Testing Standards for Implementing Agents
* **Language:** Go, standard library only. It gives a static binary, and `-buildmode=c-shared` can produce the Phase 4 C ABI library. The original Python prototype is kept in `prototype/` for reference.
* **Failure Detection:** Scripts set `set -euo pipefail`, which alone is not enough. They must also check the exit status of every background job, accept only the exit codes a manifest lists, and tolerate SIGPIPE only upstream of a tool that closes early. A failed script can already have written partial output, so callers must check the exit status.
* **Testing Mandate:** Every compiler pass, tool manifest, and optimization rule MUST include golden-file tests (DSL input $\rightarrow$ expected shell output) and property-based stream tests verifying byte-identical results before and after optimization.
