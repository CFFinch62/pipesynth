package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"pipesynth/internal/registry"
)

func TestCheck(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	run := func(stdin string, args ...string) (string, error) {
		t.Helper()
		reg, err := registry.Core()
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err = check(reg, args, strings.NewReader(stdin), &out)
		return out.String(), err
	}
	result := func(stdin string, args ...string) checked {
		t.Helper()
		out, err := run(stdin, append([]string{"-json"}, args...)...)
		var c checked
		if jsonErr := json.Unmarshal([]byte(out), &c); jsonErr != nil || strings.Count(out, "\n") != 1 {
			t.Fatalf("%v: %q", jsonErr, out)
		}
		if failed := errors.Is(err, exitError(1)); failed == c.OK || err != nil && !failed {
			t.Errorf("ok is %v, but the error is %v", c.OK, err)
		}
		return c
	}

	good := write("good.ps", "arg(1, name=\"text\", stdin=true) | sort() | take($2 or 5) | emit($3 or \"out.txt\")\n")
	if out, err := run("", good); err != nil || out != good+": ok; arguments: [TEXT] [COUNT] [OUTPUT]\n" {
		t.Errorf("%q, %v", out, err)
	}
	c := result("", good)
	wantArgs := []checkArg{{"text", "path", true, "", true}, {"count", "int", true, "5", false}, {"output", "path", true, "out.txt", false}}
	if !c.OK || c.File != good || len(c.Errors) != 0 || !reflect.DeepEqual(c.Arguments, wantArgs) || c.Stdin || c.Output != "argument" {
		t.Errorf("%+v", c)
	}
	if out, err := run("", write("plain.ps", "stdin() | sort()\n")); err != nil || !strings.HasSuffix(out, "plain.ps: ok\n") {
		t.Errorf("%q, %v", out, err)
	}
	if c := result("", filepath.Join(dir, "plain.ps")); !c.Stdin || c.Output != "stdout" || len(c.Arguments) != 0 {
		t.Errorf("%+v", c)
	}

	// Every problem is listed, with its place.
	bad := write("bad.ps", "stdin() | srot()\n  | take(x=1)\n")
	want := []checkError{{1, 11, "unknown function srot; did you mean sort?"}, {2, 10, "take has no parameter x; it takes count"}}
	if c := result("", bad); c.OK || !reflect.DeepEqual(c.Errors, want) {
		t.Errorf("%+v", c)
	}
	if out, err := run("", bad); out != "" || err == nil || !strings.Contains(err.Error(), "bad.ps:2:10: take has no parameter x") {
		t.Errorf("%q, %v", out, err)
	}
	// A program that an editor has not saved yet comes on standard input.
	if c := result("stdin() | take(\n", "-name", "new.ps", "-"); c.OK || c.File != "new.ps" || len(c.Errors) != 1 || c.Errors[0].Line != 2 {
		t.Errorf("%+v", c)
	}
	if c := result("stdin() | take(1)\n", "-"); !c.OK || c.File != "<stdin>" {
		t.Errorf("%+v", c)
	}
	// A graph's problems have no place in a program.
	graph := write("g.json", `{"name":"t","root":"r","nodes":[{"id":"r","op":"Sort","inputs":["x"]},{"id":"q","op":"Nope"}]}`)
	want = []checkError{{1, 1, `node q: unknown operator "Nope"`}, {1, 1, `node r: unknown input "x"`}}
	if c := result("", graph); c.OK || !reflect.DeepEqual(c.Errors, want) {
		t.Errorf("%+v", c)
	}
	// A file that cannot be read is not a result.
	if out, err := run("", "-json", filepath.Join(dir, "none.ps")); out != "" || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%q, %v", out, err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 4 {
		t.Errorf("check wrote a file: %v", left)
	}
}
