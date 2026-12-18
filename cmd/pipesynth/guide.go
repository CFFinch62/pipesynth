package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"pipesynth/internal/registry"
	"pipesynth/internal/workbench"
)

// writeGuide saves the user guide, the same page the workbench serves, so it
// can be read without the workbench.
func writeGuide(reg *registry.Registry, args []string) error {
	fs := flag.NewFlagSet("guide", flag.ExitOnError)
	out := fs.String("o", "pipesynth-guide.html", "file to write; - for standard output")
	tools := fs.String("tools", "", "directory of custom tools to include in the function reference")
	fs.Parse(args)
	if fs.NArg() > 0 {
		return fmt.Errorf("guide takes no arguments, got %q", fs.Arg(0))
	}
	if *tools != "" {
		if err := reg.AddTools(*tools); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	page, err := workbench.Guide(reg)
	if err != nil {
		return err
	}
	if *out == "-" {
		_, err := os.Stdout.Write(page)
		return err
	}
	if err := os.WriteFile(*out, page, 0o644); err != nil {
		return err
	}
	abs, err := filepath.Abs(*out)
	if err != nil {
		return err
	}
	fmt.Printf("Wrote the guide to %s\nOpen file://%s in a browser.\n", *out, abs)
	return nil
}
