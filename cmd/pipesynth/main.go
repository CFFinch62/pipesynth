// Command pipesynth compiles pipeline graphs into standalone bash scripts.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"pipesynth/internal/dag"
	"pipesynth/internal/dsl"
	"pipesynth/internal/emit"
	"pipesynth/internal/gap"
	"pipesynth/internal/registry"
	"pipesynth/internal/shell"
)

const usage = `usage:
  pipesynth build [-o script.sh] [-tools dir] pipeline.ps    compile a pipeline
  pipesynth gaps [-lang c|python] [-tools dir] pipeline.ps   start the tools a pipeline lacks
  pipesynth ops [-tools dir]                                 list the available functions

build also accepts a pipeline graph in a file ending in .json. -tools names a
directory of custom tools; gaps writes new ones there (default "tools").
`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "pipesynth:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	reg, err := registry.Core()
	if err != nil {
		return err
	}
	switch args[0] {
	case "build":
		return build(reg, args[1:])
	case "gaps":
		return gaps(reg, args[1:])
	case "ops":
		fs := flag.NewFlagSet("ops", flag.ExitOnError)
		tools := fs.String("tools", "", "directory of custom tools")
		fs.Parse(args[1:])
		if err := addTools(reg, *tools); err != nil {
			return err
		}
		for _, m := range reg.All() {
			labels := make([]string, len(m.Params))
			for i := range m.Params {
				labels[i] = m.Params[i].TypeLabel()
			}
			streams := ""
			switch n := len(m.IO.Inputs); n {
			case 0:
				streams = "source"
			case 1:
				streams = "1 stream"
			default:
				streams = fmt.Sprintf("%d streams", n)
			}
			fmt.Printf("%s(%s)  [%s, %s]\n    %s\n", m.DSLName, strings.Join(labels, ", "), m.Op, streams, m.Description)
		}
		return nil
	case "help", "-h", "--help":
		fmt.Print(usage)
		return nil
	}
	return fmt.Errorf("unknown command %q\n%s", args[0], usage)
}

func addTools(reg *registry.Registry, dir string) error {
	if dir == "" {
		return nil
	}
	return reg.AddTools(dir)
}

func gaps(reg *registry.Registry, args []string) error {
	fs := flag.NewFlagSet("gaps", flag.ExitOnError)
	lang := fs.String("lang", "c", "language of the starter code: c or python")
	tools := fs.String("tools", "tools", "directory to write to; tools already there are not gaps")
	fs.Parse(args)
	if fs.NArg() != 1 {
		return fmt.Errorf("gaps takes one pipeline file; put options before it\n%s", usage)
	}
	path := fs.Arg(0)
	if strings.HasSuffix(path, ".json") {
		return errors.New("gaps reads pipeline programs, not JSON graphs")
	}
	if err := reg.AddTools(*tools); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	src, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	found, err := dsl.FindGaps(path, string(src), reg)
	if err != nil {
		return fmt.Errorf("compile failed\n%w", err)
	}
	if len(found) == 0 {
		fmt.Println("no gaps: every function is available")
		return nil
	}
	written, err := gap.Write(*tools, *lang, found)
	for i, t := range written {
		name := found[i].Manifest.DSLName
		fmt.Printf("%s: wrote %s\n", t.Dir, strings.Join(t.Files, ", "))
		if s := dsl.Suggest(name, reg); s != "" {
			fmt.Fprintf(os.Stderr, "warning: %s looks like %s; if it is a typo, fix it and delete %s\n", name, s, t.Dir)
		}
	}
	if err != nil {
		return err
	}
	fmt.Println("\nNext, in each directory:\n  - finish the TODOs in the starter code\n  - check gap_spec.json and manifest.json against what you wrote")
	for _, t := range written {
		if t.Build != "" {
			fmt.Printf("  - (cd %s && %s)\n", shell.Quote(t.Dir), t.Build)
		}
	}
	fmt.Printf("\nThen build the pipeline and run it with the tools on PATH:\n  pipesynth build -tools %s -o script.sh %s\n  PATH=", shell.Quote(*tools), shell.Quote(path))
	for _, t := range written {
		abs, err := filepath.Abs(t.Dir)
		if err != nil {
			return err
		}
		fmt.Print(shell.Quote(abs), ":")
	}
	fmt.Println(`"$PATH" ./script.sh`)
	return nil
}

func build(reg *registry.Registry, args []string) error {
	fs := flag.NewFlagSet("build", flag.ExitOnError)
	out := fs.String("o", "", "write the script to this file instead of stdout")
	tools := fs.String("tools", "", "directory of custom tools")
	fs.Parse(args)
	if err := addTools(reg, *tools); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("build takes one pipeline file; put options before it\n%s", usage)
	}
	data, err := os.ReadFile(fs.Arg(0))
	if err != nil {
		return err
	}
	var g *dag.Graph
	if strings.HasSuffix(fs.Arg(0), ".json") {
		if g, err = dag.Parse(data, reg); err != nil {
			return fmt.Errorf("%s:\n%w", fs.Arg(0), err)
		}
	} else {
		var warnings []string
		if g, warnings, err = dsl.Compile(fs.Arg(0), string(data), reg); err != nil {
			return fmt.Errorf("compile failed\n%w", err)
		}
		for _, w := range warnings {
			fmt.Fprintln(os.Stderr, "warning:", w)
		}
	}
	script := emit.Bash(g)
	if *out == "" {
		_, err = os.Stdout.WriteString(script.Text)
		return err
	}
	if err := os.WriteFile(*out, []byte(script.Text), 0o755); err != nil {
		return err
	}
	return os.Chmod(*out, 0o755) // WriteFile keeps the mode of an existing file
}
