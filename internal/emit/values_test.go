package emit

import (
	"strings"
	"testing"
)

// A parameter given as $1, $2 and so on takes its value from the script's
// arguments. The script checks each value before it runs anything, and no
// value can become shell code or an option.
func TestValueArguments(t *testing.T) {
	// The most common lines of a file that match a pattern: skip some, keep some.
	top := compileNodes(t, `{"id":"a","op":"SourceArg","params":{"index":1}},
		{"id":"m","op":"FilterMatch","inputs":["a"],"params":{"pattern":{"arg":2}}},
		{"id":"s","op":"Sort","inputs":["m"]},{"id":"c","op":"CountAdjacent","inputs":["s"]},
		{"id":"o","op":"Sort","inputs":["c"],"params":{"col":2,"numeric":true,"desc":true}},
		{"id":"k","op":"SkipFirst","inputs":["o"],"params":{"start_line":{"arg":4}}},
		{"id":"r","op":"TakeFirst","inputs":["k"],"params":{"count":{"arg":3}}}`)
	data := files{"fruit": "apple\nfig\napple\nbanana\nfig\napple\navocado\n$(id)\n-e\n", "copy": ""}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"fruit", "^a", "2", "1"}, "apple\t3\navocado\t1\n"},
		{[]string{"fruit", "^a", "007", "2"}, "avocado\t1\n"}, // leading zeros are not octal
		{[]string{"fruit", "a", "0", "1"}, ""},
		{[]string{"fruit", "i|n", "1", "1"}, "fig\t2\n"},
		{[]string{"fruit", `\$\(id\)`, "5", "1"}, "$(id)\t1\n"},
		{[]string{"fruit", "-e", "5", "1"}, "-e\t1\n"},        // a pattern that looks like an option
		{[]string{"fruit", "'; touch copy; '", "5", "1"}, ""}, // nothing matches, and nothing runs
		{[]string{"fruit", "x' \"$(touch copy)\" `id`", "5", "1"}, ""},
	} {
		out, errOut, code := run(t, top+"[ ! -s copy ]\n", "", data, c.args...)
		if code != 0 || out != c.want || errOut != "" {
			t.Errorf("%q: exit %d, got %q, want %q, stderr %s\n%s", c.args, code, out, c.want, errOut, top)
		}
	}
	// Each bad value is refused, by name, before any stage runs.
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"fruit", "a", "2"}, "usage: script.sh FILE1 PATTERN COUNT START_LINE\n"},
		{[]string{"fruit", "", "2", "1"}, "script.sh: PATTERN must be a pattern on one line\n"},
		{[]string{"fruit", "a\nb", "2", "1"}, "script.sh: PATTERN must be a pattern on one line\n"},
		{[]string{"fruit", `a\`, "2", "1"}, "script.sh: PATTERN must not end with an unpaired backslash\n"},
		{[]string{"fruit", "a", "two", "1"}, "script.sh: COUNT must be a whole number, at least 0\n"},
		{[]string{"fruit", "a", "2; touch copy", "1"}, "script.sh: COUNT must be a whole number, at least 0\n"},
		{[]string{"fruit", "a", "-1", "1"}, "script.sh: COUNT must be a whole number, at least 0\n"},
		{[]string{"fruit", "a", "1.5", "1"}, "script.sh: COUNT must be a whole number, at least 0\n"},
		{[]string{"fruit", "a", "", "1"}, "script.sh: COUNT must be a whole number, at least 0\n"},
		{[]string{"fruit", "a", "99999999999999999999", "1"}, "script.sh: COUNT must be a whole number, at least 0\n"},
		{[]string{"fruit", "a", "a[$(touch copy)]", "1"}, "script.sh: COUNT must be a whole number, at least 0\n"},
		{[]string{"fruit", "a", "2", "0"}, "script.sh: START_LINE must be a whole number, at least 1\n"},
		{[]string{"", "a", "2", "1"}, "script.sh: FILE1 must not be empty\n"},
	} {
		out, errOut, code := run(t, top+"touch copy\n", "", files{"fruit": "a\n"}, c.args...)
		if code != 2 || out != "" || errOut != c.want {
			t.Errorf("%q: exit %d, stdout %q, stderr %q, want %q", c.args, code, out, errOut, c.want)
		}
	}
	if strings.Contains(top, "eval") {
		t.Errorf("the script evaluates text\n%s", top)
	}

	// Text that is a word of its own, a folder, and a number inside an awk
	// program.
	tr := compileNodes(t, in+`{"id":"r","op":"CharMap","inputs":["in"],"params":{"set1":{"arg":1},"set2":{"arg":2}}}`)
	for _, c := range []struct{ set1, set2, stdin, want string }{
		{"a-c", "A-C", "abcd\n", "ABCd\n"},
		{" '", `"*`, "it's so\n", "it*s\"so\n"},
		{"-x", "+y", "-x-\n", "+y+\n"}, // a set that looks like an option
	} {
		if out, errOut, code := run(t, tr, c.stdin, nil, c.set1, c.set2); code != 0 || out != c.want || errOut != "" {
			t.Errorf("tr %q %q: exit %d, got %q, want %q, stderr %s\n%s", c.set1, c.set2, code, out, c.want, errOut, tr)
		}
	}
	if _, errOut, code := run(t, tr, "", nil, `a\`, "b"); code != 2 || errOut != "script.sh: SET1 must not end with an unpaired backslash\n" {
		t.Errorf("tr: exit %d, stderr %q", code, errOut)
	}
	walk := compileNodes(t, `{"id":"w","op":"WalkDirectory","params":{"root":{"arg":1}}},{"id":"n","op":"NulToLines","inputs":["w"]},{"id":"r","op":"Sort","inputs":["n"]}`)
	if out, errOut, code := run(t, walk, "", files{"-d/x": "", "-d/y z": ""}, "-d"); code != 0 || out != "./-d/x\n./-d/y z\n" || errOut != "" {
		t.Errorf("dir: exit %d, got %q, stderr %s\n%s", code, out, errOut, walk)
	}
	sum := compileNodes(t, in+`{"id":"r","op":"GroupSum","inputs":["in"],"params":{"key_cols":"1","val_col":2,"decimals":{"arg":1}}}`)
	if out, errOut, code := run(t, sum, "k\t1.005\nk\t2\n", nil, "2"); code != 0 || out != "k\t3.00\n" && out != "k\t3.01\n" || errOut != "" {
		t.Errorf("decimals: exit %d, got %q, stderr %s\n%s", code, out, errOut, sum)
	}
	if _, errOut, code := run(t, sum, "", nil, `2"; system("touch copy"); "`); code != 2 || errOut != "script.sh: DECIMALS must be a whole number, at least 0\n" {
		t.Errorf("decimals: exit %d, stderr %q", code, errOut)
	}
}
