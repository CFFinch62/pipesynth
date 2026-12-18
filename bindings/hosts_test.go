// Package bindings holds the host-language bindings. This test checks that
// Python, through libpipesynth.so and pipesynthd, and Node, through pipesynthd,
// get exactly what the runner gives.
package bindings

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"pipesynth/internal/runner"
)

const maxInput = 4 << 20

type hostCase struct {
	ID    uint16   `json:"id"`
	Path  string   `json:"path"` // "" if the case is for the socket only
	Input []byte   `json:"input"`
	Args  []string `json:"args"`
	want  outcome
}

type outcome struct {
	Output []byte `json:"output"`
	Status int    `json:"status"`
	Error  string `json:"error"`
}

func (o outcome) String() string {
	if o.Error != "" {
		return fmt.Sprintf("status %d: %s", o.Status, o.Error)
	}
	if len(o.Output) > 60 {
		return fmt.Sprintf("%d bytes %q...", len(o.Output), o.Output[:60])
	}
	return fmt.Sprintf("%q", o.Output)
}

func (o outcome) equal(p outcome) bool {
	return bytes.Equal(o.Output, p.Output) && o.Status == p.Status && scriptName.ReplaceAllString(o.Error, "") == scriptName.ReplaceAllString(p.Error, "")
}

// scriptName matches the temporary script of a compiled program, which a
// message of the script may name, and which differs from run to run.
var scriptName = regexp.MustCompile(`pipesynth-[0-9]+\.sh`)

func TestHostParity(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the library and server")
	}
	dir := t.TempDir()
	build(t, dir)

	programs := map[uint16]string{
		1: `stdin() | sort()`,
		2: `stdin() | sort() | take(2)`,
		3: `stdin() | calc()`,
		4: `stdin() | count()`,
		5: `arg(1, name="list") | match($2) | take($3 or 2)`,
	}
	list := filepath.Join(dir, "-list it's.txt")
	if err := os.WriteFile(list, []byte("b\nab\na\nit's $(x)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	paths := map[uint16]string{}
	args := []string{"-socket", filepath.Join(dir, "s.sock"), "-max-input", fmt.Sprint(maxInput)}
	for id, src := range programs {
		paths[id] = filepath.Join(dir, fmt.Sprintf("p%d.ps", id))
		if err := os.WriteFile(paths[id], []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		args = append(args, fmt.Sprintf("%d=%s", id, paths[id]))
	}

	rng := rand.New(rand.NewSource(1))
	var random bytes.Buffer
	for random.Len() < 3<<20 {
		fmt.Fprintf(&random, "%x\n", rng.Uint64())
	}
	cases := []hostCase{
		{ID: 1, Input: []byte("c\nb\na\n")},
		{ID: 1, Input: nil},
		{ID: 1, Input: []byte("\xff\x00z\nb\x00\na")},
		{ID: 1, Input: random.Bytes()},
		{ID: 2, Input: bytes.Repeat([]byte("q\n"), 1<<19)}, // the sort's input is cut short
		{ID: 3, Input: []byte("1+1\n1/0\n")},
		{ID: 4, Input: []byte("x\ny")},
		{ID: 99, want: outcome{Status: runner.NotRun, Error: "no pipeline has id 99"}},
		{ID: 1, Input: make([]byte, maxInput+1),
			want: outcome{Status: runner.NotRun, Error: fmt.Sprintf("input of %d bytes is larger than the limit of %d", maxInput+1, maxInput)}},
		{ID: 1, Input: []byte("z\ny\n")}, // the connection goes on after a refusal
		{ID: 5, Args: []string{list, "a"}},
		{ID: 5, Args: []string{list, "a|b", "3"}, Input: []byte("not read")},
		{ID: 5, Args: []string{list, "'s \\$\\(x\\)$"}},
		{ID: 5, Args: []string{list, "a", "three"}},     // the script refuses the value
		{ID: 5, Args: []string{list}},                   // too few
		{ID: 5, Args: []string{list, "a", "1", "more"}}, // too many
		{ID: 5},
		{ID: 1, Args: []string{"x"}, Input: []byte("b\na\n")}, // takes none
		{ID: 5, Args: []string{filepath.Join(dir, "missing"), "a"}},
		{ID: 5, Args: []string{list, "é ü"}, Input: []byte{}},
	}
	for i := range cases {
		c := &cases[i]
		if c.Input == nil {
			c.Input = []byte{} // json writes nil as null, not ""
		}
		if paths[c.ID] == "" || len(c.Input) > maxInput {
			continue // the expected outcome is written above
		}
		c.Path = paths[c.ID]
		p, err := runner.Open(c.Path)
		if err != nil {
			t.Fatal(err)
		}
		run, err := p.WithArgs(c.Args)
		if err != nil {
			c.want = outcome{Status: runner.NotRun, Error: err.Error()}
			p.Close()
			continue
		}
		out, r := run.Buffer(c.Input)
		p.Close()
		if r.Err != nil {
			c.want = outcome{Status: r.ExitCode, Error: r.Err.Error()}
		} else {
			c.want = outcome{Output: out}
		}
	}
	if cases[5].want.Error == "" || len(cases[3].want.Output) != random.Len() {
		t.Fatalf("the cases do not test what they should: %v, %v", cases[5].want, cases[3].want)
	}
	for i, want := range map[int]string{10: "ab\na\n", 11: "b\nab\na\n", 12: "it's $(x)\n"} {
		if got := string(cases[i].want.Output); got != want || cases[i].want.Error != "" {
			t.Fatalf("case %d: the runner gave %v, want %q", i, cases[i].want, want)
		}
	}
	for i := 13; i <= 18; i++ {
		if cases[i].want.Error == "" {
			t.Fatalf("case %d: the runner gave %v, want an error", i, cases[i].want)
		}
	}
	input, err := json.Marshal(cases)
	if err != nil {
		t.Fatal(err)
	}

	sock := serve(t, filepath.Join(dir, "pipesynthd"), args)
	hosts := []struct {
		name, program string
		args          []string
	}{
		{"python", "python3", []string{"testdata/parity.py", sock}},
		{"node", "node", []string{"testdata/parity.ts", sock}},
	}
	for _, h := range hosts {
		t.Run(h.name, func(t *testing.T) {
			if _, err := exec.LookPath(h.program); err != nil {
				t.Skipf("%s is not installed", h.program)
			}
			cmd := exec.Command(h.program, h.args...)
			cmd.Env = append(os.Environ(), "PIPESYNTH_LIB="+filepath.Join(dir, "libpipesynth.so"), "PYTHONPATH=python")
			cmd.Stdin = bytes.NewReader(input)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("%v\n%s", err, stderr.Bytes())
			}
			var results []map[string]outcome
			if err := json.Unmarshal(out, &results); err != nil {
				t.Fatalf("%v: %.200s", err, out)
			}
			if len(results) != len(cases) {
				t.Fatalf("%d results for %d cases", len(results), len(cases))
			}
			for i, c := range cases {
				for via, got := range results[i] {
					if !got.equal(c.want) {
						t.Errorf("case %d through the %s: got %v, want %v", i, via, got, c.want)
					}
				}
				if _, ok := results[i]["socket"]; !ok {
					t.Errorf("case %d: no socket result", i)
				}
			}
		})
	}
}

// build compiles the library and the server into dir.
func build(t *testing.T, dir string) {
	t.Helper()
	for _, b := range [][]string{
		{"build", "-buildmode=c-shared", "-o", filepath.Join(dir, "libpipesynth.so"), "pipesynth/cmd/libpipesynth"},
		{"build", "-o", filepath.Join(dir, "pipesynthd"), "pipesynth/cmd/pipesynthd"},
	} {
		if out, err := exec.Command("go", b...).CombinedOutput(); err != nil {
			if strings.Contains(string(out), "C compiler") {
				t.Skipf("no C compiler: %s", out)
			}
			t.Fatalf("go %s: %v\n%s", strings.Join(b, " "), err, out)
		}
	}
}

// serve starts pipesynthd and returns its socket once it accepts connections.
func serve(t *testing.T, bin string, args []string) string {
	t.Helper()
	sock := args[1]
	cmd := exec.Command(bin, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Signal(syscall.SIGTERM)
		if err := cmd.Wait(); err != nil {
			t.Errorf("pipesynthd: %v\n%s", err, stderr.Bytes())
		}
		if _, err := os.Stat(sock); err == nil {
			t.Error("pipesynthd left its socket behind")
		}
	})
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if c, err := net.Dial("unix", sock); err == nil {
			c.Close()
			return sock
		}
	}
	t.Fatalf("pipesynthd did not start\n%s", stderr.Bytes())
	return ""
}
