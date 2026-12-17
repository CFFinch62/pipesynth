package main

import (
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"pipesynth/internal/dag"
	"pipesynth/internal/emit"
	"pipesynth/internal/opt"
	"pipesynth/internal/registry"
)

// result holds the best time over all runs and the highest memory.
type result struct {
	wall, cpu time.Duration
	rss       int64 // of the largest process, in bytes
	output    string
}

func bench(reg *registry.Registry, args []string) error {
	fs := flag.NewFlagSet("bench", flag.ExitOnError)
	runs := fs.Int("runs", 3, "runs of each version; the best time counts")
	stdin := fs.String("stdin", "", "file to use as standard input")
	mode := fs.String("mode", "", "optimize for fastest or smallest, overriding the program")
	tools := fs.String("tools", "", "directory of custom tools")
	force := fs.Bool("force", false, "run programs that may have side effects")
	fs.Parse(args)
	if fs.NArg() != 1 || *runs < 1 {
		return fmt.Errorf("bench takes one pipeline file; put options before it\n%s", usage)
	}
	if err := addTools(reg, *tools); err != nil {
		return err
	}
	g, err := load(reg, fs.Arg(0), *mode)
	if err != nil {
		return err
	}
	for _, n := range g.Nodes {
		op := n.Manifest.Op
		if !*force && (op == "TapStream" || op == "ParallelMap" || op == "SourceExec" || n.Manifest.Package == "custom") {
			return fmt.Errorf("%s may have side effects, and bench runs the program %d times; add -force if that is safe", n.Manifest.DSLName, 2**runs)
		}
		if op == "SourceStdin" && *stdin == "" {
			return errors.New("the program reads standard input; name a file with -stdin")
		}
	}
	g.Output = "" // compare the output instead of writing the file
	better, notes, err := opt.Optimize(g, reg)
	if err != nil {
		return err
	}
	if len(notes) == 0 {
		fmt.Println("nothing to optimize")
		return nil
	}

	dir, err := os.MkdirTemp("", "pipesynth-bench-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	var res [2]result
	var scripts [2]string
	graphs := [2]*dag.Graph{g, better}
	for i, g := range graphs {
		scripts[i] = filepath.Join(dir, fmt.Sprintf("%d.sh", i))
		if err := os.WriteFile(scripts[i], []byte(emit.Bash(g).Text), 0o700); err != nil {
			return err
		}
	}
	// Alternate the versions so that caching and other load affect both.
	for run := 0; run < *runs; run++ {
		for i := range scripts {
			if err := measure(scripts[i], *stdin, &res[i]); err != nil {
				return fmt.Errorf("%s version: %w", [2]string{"original", "optimized"}[i], err)
			}
		}
	}

	for _, n := range notes {
		fmt.Println(" ", n)
	}
	a, b := res[0], res[1]
	row := func(name, x, y, change string) { fmt.Printf("%-16s %12s %12s   %s\n", name, x, y, change) }
	row("", "original", "optimized", "")
	row("time", seconds(a.wall), seconds(b.wall), ratio(a.wall.Seconds(), b.wall.Seconds()))
	row("CPU time", seconds(a.cpu), seconds(b.cpu), ratio(a.cpu.Seconds(), b.cpu.Seconds()))
	row("largest process", megabytes(a.rss), megabytes(b.rss), ratio(float64(a.rss), float64(b.rss)))
	row("stages", fmt.Sprint(stages(g)), fmt.Sprint(stages(better)), "")
	row("script bytes", fmt.Sprint(len(emit.Bash(g).Text)), fmt.Sprint(len(emit.Bash(better).Text)), "")
	if a.output != b.output {
		return errors.New("the outputs DIFFER: this is an optimizer bug, or the program's output varies between runs")
	}
	fmt.Println("output           identical")
	return nil
}

func measure(script, stdin string, r *result) error {
	cmd := exec.Command(script)
	if stdin != "" {
		f, err := os.Open(stdin)
		if err != nil {
			return err
		}
		defer f.Close()
		cmd.Stdin = f
	}
	hash := sha256.New()
	cmd.Stdout, cmd.Stderr = hash, os.Stderr
	start := time.Now()
	if err := cmd.Run(); err != nil {
		return err
	}
	wall := time.Since(start)
	output := string(hash.Sum(nil))
	if r.output != "" && r.output != output {
		return errors.New("output varies between runs, so the versions cannot be compared")
	}
	r.output = output
	cpu := cmd.ProcessState.UserTime() + cmd.ProcessState.SystemTime()
	if r.wall == 0 || wall < r.wall {
		r.wall = wall
	}
	if r.cpu == 0 || cpu < r.cpu {
		r.cpu = cpu
	}
	// On Linux this covers the children that the script waited for.
	if u, ok := cmd.ProcessState.SysUsage().(*syscall.Rusage); ok {
		r.rss = max(r.rss, u.Maxrss*1024)
	}
	return nil
}

// stages counts the tools a graph runs; source files are read by redirection.
func stages(g *dag.Graph) int {
	n := 0
	for _, node := range g.Nodes {
		if op := node.Manifest.Op; op != "SourceFile" && op != "SourceStdin" {
			n++
		}
	}
	return n
}

func seconds(d time.Duration) string { return fmt.Sprintf("%.2f s", d.Seconds()) }
func megabytes(n int64) string       { return fmt.Sprintf("%d MB", n>>20) }

func ratio(before, after float64) string {
	switch {
	case before <= 0 || after <= 0:
		return ""
	case before >= after*1.05:
		return fmt.Sprintf("%.1fx less", before/after)
	case after >= before*1.05:
		return fmt.Sprintf("%.1fx more", after/before)
	}
	return "about the same"
}

// load reads a program or a JSON graph. mode, if set, replaces the program's own.
func load(reg *registry.Registry, path, mode string) (*dag.Graph, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	g, err := parse(reg, path, data)
	if err != nil {
		return nil, err
	}
	if mode != "" {
		f := g.File()
		f.Mode = mode
		return dag.Build(f, reg)
	}
	return g, nil
}

func isJSON(path string) bool { return strings.HasSuffix(path, ".json") }
