// Command pipesynth compiles pipeline graphs into standalone bash scripts.
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"pipesynth/internal/dag"
	"pipesynth/internal/emit"
	"pipesynth/internal/registry"
)

const usage = `usage:
  pipesynth build [-o script.sh] pipeline.json   compile a pipeline
  pipesynth ops                                  list the available operators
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
	case "ops":
		for _, m := range reg.All() {
			labels := make([]string, len(m.Params))
			for i := range m.Params {
				labels[i] = m.Params[i].TypeLabel()
			}
			fmt.Printf("%s(%s)\n    %s\n", m.Op, strings.Join(labels, ", "), m.Description)
		}
		return nil
	case "help", "-h", "--help":
		fmt.Print(usage)
		return nil
	}
	return fmt.Errorf("unknown command %q\n%s", args[0], usage)
}

func build(reg *registry.Registry, args []string) error {
	fs := flag.NewFlagSet("build", flag.ExitOnError)
	out := fs.String("o", "", "write the script to this file instead of stdout")
	fs.Parse(args)
	if fs.NArg() != 1 {
		return fmt.Errorf("build takes one pipeline file; put options before it\n%s", usage)
	}
	data, err := os.ReadFile(fs.Arg(0))
	if err != nil {
		return err
	}
	g, err := dag.Parse(data, reg)
	if err != nil {
		return fmt.Errorf("%s:\n%w", fs.Arg(0), err)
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
