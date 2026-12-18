// Command pipesynth compiles pipeline graphs into standalone bash scripts.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"pipesynth/internal/bundle"
	"pipesynth/internal/dag"
	"pipesynth/internal/dsl"
	"pipesynth/internal/emit"
	"pipesynth/internal/gap"
	"pipesynth/internal/opt"
	"pipesynth/internal/program"
	"pipesynth/internal/registry"
	"pipesynth/internal/shell"
)

const usage = `usage:
  pipesynth build [-o script.sh] [options] pipeline.ps   compile a pipeline
  pipesynth build -bundle app.tar.gz pipeline.ps         pack it with its custom tools
  pipesynth run [options] pipeline.ps [argument...]      compile it and run it at once
  pipesynth check [-json] [options] pipeline.ps          say what is wrong with it, and write nothing
  pipesynth bench [options] pipeline.ps [argument...]    compare it with its unoptimized form
  pipesynth gaps [options] pipeline.ps                   start the tools a pipeline lacks
  pipesynth ops [-tools dir]                             list the available functions
  pipesynth workbench [options] [pipeline.ps]            edit and inspect a pipeline in a browser
  pipesynth guide [-o guide.html]                        write the user guide, to open in a browser
  pipesynth version                                      print the version

build, run and bench also accept a pipeline graph in a file ending in .json. -tools
names a directory of custom tools; gaps writes new ones there (default "tools").
The words after a pipeline are its arguments: the files that arg() reads and
the values of $1, $2 and so on.
"pipesynth build -h" and so on list the options.
`

// version is set when a release is built: -ldflags "-X main.version=v0.1.0".
var version = "dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		var status exitError
		if errors.As(err, &status) {
			os.Exit(int(status))
		}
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
	case "check":
		return check(reg, args[1:], os.Stdin, os.Stdout)
	case "run":
		return runProgram(reg, args[1:])
	case "bench":
		return bench(reg, args[1:])
	case "gaps":
		return gaps(reg, args[1:])
	case "workbench":
		return runWorkbench(reg, args[1:])
	case "guide":
		return writeGuide(reg, args[1:])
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
	case "version", "-version", "--version":
		fmt.Println("pipesynth", version)
		fmt.Println("Created by Charles Finch - Fragillidae Software")
		fmt.Println("MIT License. https://github.com/CFFinch62/pipesynth")
		return nil
	case "help", "-h", "--help":
		fmt.Print(usage)
		return nil
	}
	return fmt.Errorf("unknown command %q\n%s", args[0], usage)
}

// parseArgs parses options before or after the one pipeline file and returns
// the file.
func parseArgs(fs *flag.FlagSet, args []string) (string, error) {
	var files []string
	for {
		fs.Parse(args) // exits on errors
		if fs.NArg() == 0 {
			break
		}
		files = append(files, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if len(files) != 1 {
		return "", fmt.Errorf("%s takes one pipeline file, got %d\n%s", fs.Name(), len(files), usage)
	}
	return files[0], nil
}

// parseRunArgs parses a command that runs a program: the first word that is
// not an option is the pipeline file, and the rest are the script's arguments.
// Words after "--" are all arguments, even if they start with "-".
func parseRunArgs(fs *flag.FlagSet, args []string) (string, []string, error) {
	var words []string
	rest := args
	for len(rest) > 0 {
		fs.Parse(rest) // exits on errors
		if fs.NArg() == 0 {
			break
		}
		if n := len(rest) - fs.NArg(); n > 0 && rest[n-1] == "--" {
			words = append(words, fs.Args()...)
			break
		}
		words = append(words, fs.Arg(0))
		rest = fs.Args()[1:]
	}
	if len(words) == 0 {
		return "", nil, fmt.Errorf("%s takes a pipeline file\n%s", fs.Name(), usage)
	}
	return words[0], words[1:], nil
}

// checkArgs reports a wrong number of file arguments in the terms of the
// program, before anything runs.
func checkArgs(path string, g *dag.Graph, files []string) error {
	least, most := g.RequiredArgs(), g.Args()
	switch {
	case len(files) >= least && len(files) <= most:
		return nil
	case most == 0:
		return fmt.Errorf("%s takes no arguments, got %d", path, len(files))
	case least == most:
		return fmt.Errorf("%s takes %d argument(s), got %d", path, most, len(files))
	}
	return fmt.Errorf("%s takes %d to %d arguments, got %d", path, least, most, len(files))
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
	path, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if program.IsJSON(path) {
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
	mode := fs.String("mode", "", "fastest, smallest or none, overriding the program")
	explain := fs.Bool("explain", false, "print each optimization to stderr")
	tools := fs.String("tools", "", "directory of custom tools")
	archive := fs.String("bundle", "", "write the script and its custom tools to this .tar.gz file")
	path, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if err := addTools(reg, *tools); err != nil {
		return err
	}
	g, err := program.Load(reg, path, *mode)
	if err != nil {
		return err
	}
	g, notes, err := opt.Optimize(g, reg)
	if err != nil {
		return err
	}
	if *explain {
		for _, n := range notes {
			fmt.Fprintln(os.Stderr, n)
		}
	}
	if *archive != "" {
		info, err := bundle.Write(*archive, g)
		if err != nil {
			return err
		}
		for _, w := range info.Warnings {
			fmt.Fprintln(os.Stderr, "warning:", w)
		}
		fmt.Printf("%s: wrote %s/%s and %d custom tool(s)\nrequires: %s\n",
			*archive, info.Name, info.Entry, len(info.Tools), strings.Join(info.Requires, " "))
		if *out == "" {
			return nil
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
