# Examples

Five programs, each as a `.ps` program and as the same pipeline in a `.json` graph. `data/` holds small sample files for them, and `expected/` holds what each prints on that data.

| Program | What it prints | Reads |
| --- | --- | --- |
| `common_words` | The most common words in a text | the file you name, such as `essay.txt`; it also takes how many words to list |
| `page_hits` | Pages a web server served, most requested first | `access.log` |
| `novel_errors` | Error codes in today's log that are not in last week's | `today.log`, `baseline.log` |
| `user_spending` | Total spending per user, from two tables joined on the user id | `users.tsv`, `tx.tsv` |
| `duplicate_files` | Files whose content already appeared under another path | every file under the current folder |

`common_words` is the simplest and a good one to read first. Its script takes arguments: `arg(1)` reads the file you name, or standard input, and `take($2 or 10)` lists as many words as you ask for, ten if you do not say. Run the script with `--help` to see this. The others name their files in the program.

## Run one

The programs name their files without a folder, so run them from `data/`:

```sh
go build -o pipesynth ./cmd/pipesynth      # in the top folder, unless you have a released pipesynth
cd examples/data
../../pipesynth run ../common_words.ps essay.txt 10
../../pipesynth run ../page_hits.ps
```

To keep the script instead, write it with `build`, outside `data/` so that `duplicate_files` does not list it:

```sh
../../pipesynth build -o /tmp/words.sh ../common_words.ps
/tmp/words.sh essay.txt 10
```

## Open one in the workbench

```sh
cd examples/data
../../pipesynth workbench ../page_hits.ps
```

Open the address it prints, then click any arrow in the graph to see the records that pass through it. For `common_words`, first type `essay.txt` in the first argument box under the program, or paste a text into the sample input.

`go test ./examples` runs every example, in both forms, and compares the output with `expected/`.
