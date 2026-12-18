package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"pipesynth/internal/dag"
	"pipesynth/internal/dsl"
	"pipesynth/internal/opt"
	"pipesynth/internal/program"
	"pipesynth/internal/registry"
)

// checked is what "check -json" prints: one JSON object on one line.
type checked struct {
	OK        bool         `json:"ok"`
	File      string       `json:"file"`
	Errors    []checkError `json:"errors"`
	Arguments []checkArg   `json:"arguments"`   // of the script, in order
	Stdin     bool         `json:"reads_stdin"` // always, not only when a file is left out
	Output    string       `json:"output"`      // "stdout", "file" or "argument"
}

// checkArg is one argument of the script. Kind is path, int, regex or string.
type checkArg struct {
	Name     string `json:"name"` // "" for a file the program does not name
	Kind     string `json:"kind"`
	Optional bool   `json:"optional"`
	Default  string `json:"default"` // used when an optional argument is left out
	Stdin    bool   `json:"stdin"`   // standard input is read when it is left out
}

// checkError is one problem. Line and Col count from 1, and Col counts bytes;
// a problem with no place in the program is at line 1, column 1.
type checkError struct {
	Line    int    `json:"line"`
	Col     int    `json:"col"`
	Message string `json:"message"`
}

// check compiles a program and writes nothing: it says whether the program is
// correct, for an editor or a script to read.
func check(reg *registry.Registry, args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flag.NewFlagSet("check", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "print the result as JSON on one line")
	tools := fs.String("tools", "", "directory of custom tools")
	name := fs.String("name", "", "with the file -, the name to give the program in messages")
	path, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if err := addTools(reg, *tools); err != nil {
		return err
	}
	shown := path
	var g *dag.Graph
	if path == "-" { // the program is on standard input, as an editor has it before it is saved
		if shown = *name; shown == "" {
			shown = "<stdin>"
		}
		src, err := io.ReadAll(stdin)
		if err != nil {
			return err
		}
		if program.IsJSON(shown) {
			g, err = dag.Parse(src, reg)
		} else {
			g, err = dsl.Compile(shown, string(src), reg)
		}
		if err != nil {
			err = fmt.Errorf("compile failed\n%w", err)
		}
		if g != nil {
			_, _, err = opt.Optimize(g, reg)
		}
		return report(stdout, *asJSON, shown, g, err)
	}
	if g, err = program.Load(reg, path, ""); err == nil {
		_, _, err = opt.Optimize(g, reg)
	} else if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
		return err
	}
	return report(stdout, *asJSON, shown, g, err)
}

func report(w io.Writer, asJSON bool, file string, g *dag.Graph, err error) error {
	if !asJSON {
		if err != nil {
			return err
		}
		fmt.Fprintf(w, "%s: ok%s\n", file, takes(g))
		return nil
	}
	c := checked{OK: err == nil, File: file, Errors: []checkError{}, Arguments: []checkArg{}, Output: "stdout"}
	if err != nil {
		c.Errors = problems(err)
	} else {
		for _, a := range g.Arguments() {
			c.Arguments = append(c.Arguments, checkArg{a.Name, a.Kind, a.Optional, a.Default, a.Stdin})
		}
		for _, n := range g.Nodes {
			c.Stdin = c.Stdin || n.Manifest.Op == "SourceStdin"
		}
		switch {
		case g.OutputArg != nil:
			c.Output = "argument"
		case g.Output != "":
			c.Output = "file"
		}
	}
	data, jsonErr := json.Marshal(c)
	if jsonErr != nil {
		return jsonErr
	}
	fmt.Fprintf(w, "%s\n", data)
	if err != nil {
		return exitError(1) // the problems are in the JSON
	}
	return nil
}

// takes says how to call the script, if it takes arguments.
func takes(g *dag.Graph) string {
	var words []string
	for i, a := range g.Arguments() {
		word := strings.ToUpper(a.Name)
		if word == "" {
			word = fmt.Sprintf("FILE%d", i+1)
		}
		if a.Optional {
			word = "[" + word + "]"
		}
		words = append(words, word)
	}
	if len(words) == 0 {
		return ""
	}
	return "; arguments: " + strings.Join(words, " ")
}

// problems lists every error of a failed compile, with its place if it has one.
func problems(err error) []checkError {
	var out []checkError
	var walk func(error)
	walk = func(err error) {
		switch e := err.(type) {
		case interface{ Unwrap() []error }:
			for _, each := range e.Unwrap() {
				walk(each)
			}
			return
		case *dsl.Error:
			out = append(out, checkError{e.Pos.Line, e.Pos.Col, e.Msg})
			return
		}
		// "compile failed" and the like only introduce a list; an error that
		// wraps a single plain one is said whole.
		inner := errors.Unwrap(err)
		var de *dsl.Error
		if _, isList := inner.(interface{ Unwrap() []error }); isList || errors.As(inner, &de) {
			walk(inner)
		} else {
			out = append(out, checkError{1, 1, err.Error()})
		}
	}
	walk(err)
	return out
}
