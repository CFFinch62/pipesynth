package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"pipesynth/internal/emit"
	"pipesynth/internal/opt"
	"pipesynth/internal/program"
	"pipesynth/internal/registry"
)

// exitError is the exit status of a program that ran and failed. The program
// has already said why, so main prints nothing more.
type exitError int

func (e exitError) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

// runProgram compiles a program and runs it at once, without leaving a script
// behind. The program reads this process's standard input and writes to its
// standard output; the exit status is the script's.
func runProgram(reg *registry.Registry, args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	mode := fs.String("mode", "", "fastest, smallest or none, overriding the program")
	tools := fs.String("tools", "", "directory of custom tools; they are found without being on PATH")
	path, files, err := parseRunArgs(fs, args)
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
	if err := checkArgs(path, g.Args(), files); err != nil {
		return err
	}
	if g, _, err = opt.Optimize(g, reg); err != nil {
		return err
	}

	dir, err := os.MkdirTemp("", "pipesynth-run-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	script := filepath.Join(dir, g.Name+".sh")
	if err := os.WriteFile(script, []byte(emit.Bash(g).Text), 0o700); err != nil {
		return err
	}
	cmd := exec.Command(script, files...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	var dirs []string
	for _, n := range g.Nodes {
		if d := n.Manifest.Dir; d != "" {
			if d, err = filepath.Abs(d); err != nil {
				return err
			}
			if !slices.Contains(dirs, d) {
				dirs = append(dirs, d)
			}
		}
	}
	if len(dirs) > 0 {
		if old := os.Getenv("PATH"); old != "" { // an empty entry would mean the current directory
			dirs = append(dirs, old)
		}
		cmd.Env = append(os.Environ(), "PATH="+strings.Join(dirs, string(os.PathListSeparator)))
	}

	// Pass signals on and wait, so that the script cleans up and so do we.
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for {
		select {
		case s := <-signals:
			cmd.Process.Signal(s)
		case err := <-done:
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				return err
			}
			if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
				return exitError(128 + int(status.Signal()))
			}
			return exitError(exit.ExitCode())
		}
	}
}
