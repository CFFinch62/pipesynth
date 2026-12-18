package emit

import (
	"strings"
	"testing"

	"pipesynth/internal/dag"
	"pipesynth/internal/registry"
)

func compileDescribed(t *testing.T, description, nodes string) string {
	t.Helper()
	reg, err := registry.Core()
	if err != nil {
		t.Fatal(err)
	}
	g, err := dag.Parse([]byte(`{"name":"test","description":`+description+`,"root":"r","nodes":[`+nodes+`]}`), reg)
	if err != nil {
		t.Fatal(err)
	}
	return Bash(g).Text
}

// An argument with a default may be left out, a file with stdin=true is then
// standard input, and --help says so.
func TestOptionalArguments(t *testing.T) {
	// The file is read by a background job here, which bash would give
	// /dev/null as standard input.
	script := compileDescribed(t, `"Lines of a text that match.\nIt's \"quoted\" $(touch copy)."`,
		`{"id":"a","op":"SourceArg","params":{"index":1,"name":"text","stdin":true}},
		{"id":"m","op":"FilterMatch","inputs":["a"],"params":{"pattern":{"arg":2,"default":"^a|'"}}},
		{"id":"s","op":"Sort","inputs":["m"]},
		{"id":"f","op":"SourceFile","params":{"path":"keep","sorted":true}},
		{"id":"i","op":"SetIntersect","inputs":["f","s"]},
		{"id":"r","op":"TakeFirst","inputs":["i"],"params":{"count":{"arg":3,"default":2}}}`)
	in := files{"fruit": "fig\navocado\napple\nit's\n", "keep": "apple\navocado\nfig\nit's\n", "-": "fig\n"}
	const text = "apricot\nit's\navocado\napple\n"
	for _, c := range []struct {
		args        []string
		stdin, want string
	}{
		{[]string{"fruit"}, "", "apple\navocado\n"},
		{[]string{"fruit", "i"}, "", "fig\nit's\n"},
		{[]string{"fruit", "^", "3"}, "", "apple\navocado\nfig\n"},
		{nil, text, "apple\navocado\n"},           // standard input, and both defaults
		{[]string{"-"}, text, "apple\navocado\n"}, // - is standard input, not the file called -
		{[]string{"-", "'", "5"}, text, "it's\n"},
		{[]string{"./-", "f"}, text, "fig\n"}, // the file called -
	} {
		out, errOut, code := run(t, script+"[ ! -e copy ]\n", c.stdin, in, c.args...)
		if code != 0 || out != c.want || errOut != "" {
			t.Errorf("%q: exit %d, got %q, want %q, stderr %s\n%s", c.args, code, out, c.want, errOut, script)
		}
	}
	const usage = "usage: script.sh [TEXT] [PATTERN] [COUNT]\n"
	if out, errOut, code := run(t, script, "", in, "a", "b", "3", "d"); code != 2 || out != "" || errOut != usage {
		t.Errorf("four arguments: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	if _, errOut, code := run(t, script, "", in, "fruit", "a", "x"); code != 2 || errOut != "script.sh: COUNT must be a whole number, at least 0\n" {
		t.Errorf("bad count: exit %d, stderr %q", code, errOut)
	}
	// --help goes to standard output, runs nothing, and prints the
	// description as it is.
	help := usage + "Lines of a text that match.\nIt's \"quoted\" $(touch copy).\n" +
		"TEXT: standard input if left out or -\nPATTERN: ^a|' if left out\nCOUNT: 2 if left out\n"
	if out, errOut, code := run(t, script+"touch copy\n", text, in, "--help"); code != 0 || out != help || errOut != "" {
		t.Errorf("--help: exit %d, stderr %q, got\n%s\nwant\n%s", code, errOut, out, help)
	}

	// Required arguments come first; the count is checked against both ends.
	mixed := compileNodes(t, `{"id":"a","op":"SourceArg","params":{"index":1}},{"id":"r","op":"TakeFirst","inputs":["a"],"params":{"count":{"arg":2,"default":1}}}`)
	if out, errOut, code := run(t, mixed, "", in, "fruit"); code != 0 || out != "fig\n" || errOut != "" {
		t.Errorf("mixed: exit %d, got %q, stderr %s", code, out, errOut)
	}
	for _, args := range [][]string{nil, {"fruit", "1", "x"}} {
		if _, errOut, code := run(t, mixed, "", in, args...); code != 2 || errOut != "usage: script.sh FILE1 [COUNT]\n" {
			t.Errorf("%q: exit %d, stderr %q", args, code, errOut)
		}
	}
	if out, _, code := run(t, mixed, "", in, "--help"); code != 0 || out != "usage: script.sh FILE1 [COUNT]\nCOUNT: 1 if left out\n" {
		t.Errorf("--help without a description: exit %d, got %q", code, out)
	}
	// A script without arguments has none of this.
	if plain := compileNodes(t, in0); strings.Contains(plain, "usage") || strings.Contains(plain, "--help") {
		t.Errorf("a script without arguments mentions them\n%s", plain)
	}
}

const in0 = `{"id":"r","op":"SourceStdin"}`
