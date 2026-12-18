// Package examples_test runs every example on the sample data in data/ and
// compares what it prints with expected/.
package examples_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"pipesynth/internal/emit"
	"pipesynth/internal/opt"
	"pipesynth/internal/program"
	"pipesynth/internal/registry"
)

// arguments are the files to name when running an example that reads arg().
var arguments = map[string][]string{"common_words": {"essay.txt", "10"}}

func TestExamplesRun(t *testing.T) {
	programs, _ := filepath.Glob("*.ps")
	if len(programs) == 0 {
		t.Fatal("no examples")
	}
	reg, err := registry.Core()
	if err != nil {
		t.Fatal(err)
	}
	data, err := filepath.Abs("data")
	if err != nil {
		t.Fatal(err)
	}
	for _, ps := range programs {
		name := strings.TrimSuffix(ps, ".ps")
		want, err := os.ReadFile(filepath.Join("expected", name+".txt"))
		if err != nil {
			t.Fatal(err)
		}
		// The program and its JSON graph, each as written and optimized.
		for _, file := range []string{ps, name + ".json"} {
			for _, mode := range []string{"", "none"} {
				t.Run(file+"/"+mode, func(t *testing.T) {
					g, err := program.Load(reg, file, mode)
					if err != nil {
						t.Fatal(err)
					}
					if g, _, err = opt.Optimize(g, reg); err != nil {
						t.Fatal(err)
					}
					script := filepath.Join(t.TempDir(), "run.sh")
					if err := os.WriteFile(script, []byte(emit.Bash(g).Text), 0o755); err != nil {
						t.Fatal(err)
					}
					if len(arguments[name]) != g.Args() {
						t.Fatalf("takes %d argument(s); list them in arguments", g.Args())
					}
					cmd := exec.Command(script, arguments[name]...)
					cmd.Dir = data
					var out, errOut bytes.Buffer
					cmd.Stdout, cmd.Stderr = &out, &errOut
					if err := cmd.Run(); err != nil || errOut.Len() > 0 {
						t.Fatalf("%v\n%s", err, errOut.String())
					}
					if out.String() != string(want) {
						t.Errorf("got\n%s\nwant\n%s", out.String(), want)
					}
				})
			}
		}
	}
}
