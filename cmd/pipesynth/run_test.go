package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestRun builds pipesynth and checks that "run" behaves like the script that
// "build" would write: same input, output and exit status, with custom tools
// found and nothing left behind.
func TestRun(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the program")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "pipesynth")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	write := func(name, text string, mode os.FileMode) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	tmp := filepath.Join(dir, "tmp")
	if err := os.Mkdir(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(stdin string, args ...string) (string, string, int) {
		t.Helper()
		cmd := exec.Command(bin, append([]string{"run"}, args...)...)
		cmd.Dir, cmd.Stdin = dir, strings.NewReader(stdin)
		cmd.Env = append(os.Environ(), "TMPDIR="+tmp)
		var out, errOut bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errOut
		if err := cmd.Run(); err != nil {
			if _, ok := err.(*exec.ExitError); !ok {
				t.Fatal(err)
			}
		}
		if left, _ := os.ReadDir(tmp); len(left) != 0 {
			t.Errorf("run %v left %s in the temporary directory", args, left[0].Name())
		}
		return out.String(), errOut.String(), cmd.ProcessState.ExitCode()
	}

	sorted := write("sorted.ps", "stdin() | sort() | take(2)\n", 0o644)
	if out, errOut, code := run("c\nb\na\n", sorted); out != "a\nb\n" || errOut != "" || code != 0 {
		t.Errorf("sort: %q %q %d", out, errOut, code)
	}
	// Options may follow the program, and a file the program names is relative
	// to the current directory.
	write("data.txt", "x\ny\n", 0o644)
	count := write("count.ps", `file("data.txt") | count()`+"\n", 0o644)
	if out, _, code := run("", count, "-mode", "none"); out != "2\n" || code != 0 {
		t.Errorf("count: %q %d", out, code)
	}

	// A failing stage: its message passes through and the exit status is the
	// script's, with nothing added by pipesynth.
	calc := write("calc.ps", "stdin() | calc()\n", 0o644)
	out, errOut, code := run("1+1\n1/0\n", calc)
	if code != 1 || !strings.Contains(errOut, "ivide by") || strings.Contains(errOut, "pipesynth:") {
		t.Errorf("calc: %q %q %d", out, errOut, code)
	}
	status := write("status.ps", `exec("exit 7") | sort()`+"\n", 0o644)
	if _, _, code := run("", status); code != 7 {
		t.Errorf("exit status %d, want 7", code)
	}
	// A program that does not compile is pipesynth's own error.
	bad := write("bad.ps", "stdin() | nosuch()\n", 0o644)
	if out, errOut, code := run("", bad); out != "" || code != 1 || !strings.HasPrefix(errOut, "pipesynth:") {
		t.Errorf("bad: %q %q %d", out, errOut, code)
	}

	// Files for arg() follow the program; after "--" a name may start with "-".
	write("-two", "b\nz\n", 0o644)
	both := write("both.ps", "stream other = arg(2) | sort()\narg(1) | sort() | intersect(other)\n", 0o644)
	if out, errOut, code := run("", both, "data.txt", "-mode", "none", "--", "-two"); out != "" || errOut != "" || code != 0 {
		t.Errorf("no lines in common: %q %q %d", out, errOut, code)
	}
	write("three", "y\nb\n", 0o644)
	if out, _, code := run("", "-mode", "none", both, "data.txt", "three"); out != "y\n" || code != 0 {
		t.Errorf("one line in common: %q %d", out, code)
	}
	for _, args := range [][]string{{both, "data.txt"}, {sorted, "data.txt"}} {
		if out, errOut, code := run("", args...); out != "" || code != 1 || !strings.Contains(errOut, "argument") {
			t.Errorf("%v: %q %q %d", args, out, errOut, code)
		}
	}

	// Values for $1, $2 and so on are arguments too, checked by the script.
	top := write("top.ps", "arg(1) | sort() | take($2)\n", 0o644)
	if out, errOut, code := run("", top, "data.txt", "1"); out != "x\n" || errOut != "" || code != 0 {
		t.Errorf("top: %q %q %d", out, errOut, code)
	}
	if out, errOut, code := run("", top, "data.txt", "x; id"); out != "" || code != 2 || !strings.Contains(errOut, "COUNT must be a whole number") {
		t.Errorf("bad count: %q %q %d", out, errOut, code)
	}

	// Arguments that may be left out, and standard input in place of a file.
	few := write("few.ps", "arg(1, stdin=true) | sort() | take($2 or 1)\n", 0o644)
	for _, tc := range []struct {
		stdin string
		args  []string
		want  string
	}{
		{"q\np\n", nil, "p\n"},
		{"", []string{"data.txt"}, "x\n"},
		{"q\np\n", []string{"-", "2"}, "p\nq\n"},
	} {
		if out, errOut, code := run(tc.stdin, append([]string{few}, tc.args...)...); out != tc.want || errOut != "" || code != 0 {
			t.Errorf("%q: %q %q %d", tc.args, out, errOut, code)
		}
	}
	if _, errOut, code := run("", few, "a", "1", "c"); code != 1 || !strings.Contains(errOut, "takes 0 to 2 arguments, got 3") {
		t.Errorf("too many: %q %d", errOut, code)
	}

	// A custom tool is found although its directory is not on PATH.
	write("tools/shout/ps_shout", "#!/bin/sh\ntr a-z A-Z\n", 0o755)
	write("tools/shout/manifest.json", `{"version": "2.0.0", "manifests": [{
  "id": "custom.shout", "binary": "ps_shout", "package": "custom", "category": "system",
  "algebraic_op": "custom.shout", "dsl_name": "shout", "description": "upper-case every line", "params": [],
  "io_contract": {"inputs": [{"name": "stream", "mode": "stdin", "delimiter": "newline"}],
    "output_delimiter": "newline", "output_order": "none", "stateless_row": false},
  "complexity": {"time": "O(N)", "memory": "O(1)", "spawn_cost_weight": 2},
  "ok_exit_codes": [0], "argv": []
}]}`, 0o644)
	shout := write("shout.ps", "stdin() | shout()\n", 0o644)
	if out, errOut, code := run("hi\n", shout, "-tools", "tools"); out != "HI\n" || code != 0 {
		t.Errorf("custom tool: %q %q %d", out, errOut, code)
	}
}
