package emit

import (
	"strings"
	"testing"

	"pipesynth/internal/dag"
	"pipesynth/internal/registry"
)

func compileFile(t *testing.T, file string) string {
	t.Helper()
	reg, err := registry.Core()
	if err != nil {
		t.Fatal(err)
	}
	g, err := dag.Parse([]byte(file), reg)
	if err != nil {
		t.Fatal(err)
	}
	return Bash(g).Text
}

// The file to write can be an argument of the script.
func TestOutputArgument(t *testing.T) {
	const nodes = `"nodes":[{"id":"a","op":"SourceArg","params":{"index":1}},{"id":"r","op":"Sort","inputs":["a"]}]}`
	in := files{"fruit": "fig\napple\n"}
	script := compileFile(t, `{"name":"test","root":"r","output_arg":{"arg":2},`+nodes)
	for _, c := range []struct{ name, show string }{
		{"sorted", "sorted"},
		{"it's $(touch copy) *", "it's $(touch copy) *"},
		{"-n", "./-n"},     // not an option of anything
		{"fruit", "fruit"}, // the input: written only after it is read
	} {
		show := "printf 'file: '; cat " + "'" + strings.ReplaceAll(c.show, "'", `'\''`) + "'\n[ ! -e copy ]\n"
		out, errOut, code := run(t, script+show, "", in, "fruit", c.name)
		if code != 0 || out != "file: apple\nfig\n" || errOut != "" {
			t.Errorf("%q: exit %d, got %q, stderr %s\n%s", c.name, code, out, errOut, script)
		}
	}
	if out, errOut, code := run(t, script, "", in, "fruit"); code != 2 || out != "" || errOut != "usage: script.sh FILE1 OUTPUT\n" {
		t.Errorf("no output named: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	if _, errOut, code := run(t, script, "", in, "fruit", ""); code != 2 || errOut != "script.sh: OUTPUT must not be empty\n" {
		t.Errorf("empty name: exit %d, stderr %q", code, errOut)
	}
	// A failure leaves the file as it was.
	if out, _, code := run(t, script+"\n", "", files{"old": "kept\n"}, "missing", "old"); code == 0 || out != "" {
		t.Errorf("missing input: exit %d, stdout %q", code, out)
	}

	script = compileFile(t, `{"name":"test","root":"r","output_arg":{"arg":2,"default":"out put.txt"},`+nodes)
	if out, errOut, code := run(t, script+"cat 'out put.txt'\n", "", in, "fruit"); code != 0 || out != "apple\nfig\n" || errOut != "" {
		t.Errorf("default: exit %d, got %q, stderr %s", code, out, errOut)
	}
	if out, errOut, code := run(t, script+"cat other; [ ! -e 'out put.txt' ]\n", "", in, "fruit", "other"); code != 0 || out != "apple\nfig\n" || errOut != "" {
		t.Errorf("default not used: exit %d, got %q, stderr %s", code, out, errOut)
	}
	if out, _, code := run(t, script, "", in, "--help"); code != 0 || out != "usage: script.sh FILE1 [OUTPUT]\nOUTPUT: out put.txt if left out\n" {
		t.Errorf("--help: exit %d, got %q", code, out)
	}
}

func TestOutputArgumentErrors(t *testing.T) {
	reg, err := registry.Core()
	if err != nil {
		t.Fatal(err)
	}
	const nodes = `"nodes":[{"id":"a","op":"SourceArg","params":{"index":1}},{"id":"r","op":"TakeFirst","inputs":["a"],"params":{"count":{"arg":2}}}]}`
	for _, c := range []struct{ head, want string }{
		{`"output":"x","output_arg":{"arg":3}`, "output and output_arg cannot both be given"},
		{`"output_arg":{"arg":0}`, "not from 1 to 99"},
		{`"output_arg":{"file":3}`, "output_arg must be"},
		{`"output_arg":{"arg":3,"default":7}`, "output_arg must be"},
		{`"output_arg":{"arg":3,"default":""}`, "has a default that"},
		{`"output_arg":{"arg":1}`, "argument 1 is a file the program reads, so it cannot also be the file it writes"},
		{`"output_arg":{"arg":2}`, "the output: $2 is a file or folder here and a whole number elsewhere"},
		{`"output_arg":{"arg":4}`, "nothing uses argument 3"},
	} {
		_, err := dag.Parse([]byte(`{"name":"test","root":"r",`+c.head+`,`+nodes), reg)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", c.head, err, c.want)
		}
	}
}
