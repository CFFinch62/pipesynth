package emit

import (
	"os/exec"
	"strings"
	"testing"
)

const stdinTab = `{"id":"in","op":"SourceStdin","params":{"delimiter":"tab"}},`

// split writes each row to the file of its key, and outputs the files' names.
func TestSplitByKey(t *testing.T) {
	script := compileNodes(t, stdinTab+`{"id":"r","op":"SplitByKey","inputs":["in"],"params":{"prefix":"-by $(touch copy)'","key_col":2,"suffix":".t\\sv"}}`)
	// Keys come back after other keys, hold characters a file name must not,
	// and one is empty.
	const rows = "1\tann\n2\tbob\n3\tann\n4\t../x y\n5\t\n6\tbob\n7\t-\n"
	show := `for f in ./-by*; do echo "$f:"; cat "$f"; done; [ ! -e copy ] && [ ! -e ../x ]` + "\n"
	want := strings.Join([]string{
		`./-by $(touch copy)'ann.t\sv`, `./-by $(touch copy)'bob.t\sv`, `./-by $(touch copy)'___x_y.t\sv`,
		`./-by $(touch copy)'_.t\sv`, `./-by $(touch copy)'-.t\sv`,
		`./-by $(touch copy)'-.t\sv:`, "7\t-",
		`./-by $(touch copy)'_.t\sv:`, "5\t",
		`./-by $(touch copy)'___x_y.t\sv:`, "4\t../x y",
		`./-by $(touch copy)'ann.t\sv:`, "1\tann", "3\tann",
		`./-by $(touch copy)'bob.t\sv:`, "2\tbob", "6\tbob", "",
	}, "\n")
	// A file left by an earlier run is replaced, not added to.
	old := files{`-by $(touch copy)'ann.t\sv`: "old\n"}
	wantOK(t, script+show, rows, old, want)

	// More keys than a process may have files open.
	var many strings.Builder
	for i := 0; i < 1500; i++ {
		many.WriteString("k" + strings.Repeat("x", i%7) + string(rune('a'+i%26)) + "\t" + strings.Repeat("y", i%3) + "\n")
	}
	script = compileNodes(t, stdinTab+`{"id":"s","op":"SplitByKey","inputs":["in"],"params":{"prefix":"p."}},{"id":"r","op":"CountRecords","inputs":["s"]}`)
	// 7 lengths of x and 26 letters, which 1500 rows go through in step.
	wantOK(t, script+"cat p.* | wc -l\n", many.String(), nil, "182\n1500\n")

	// A folder that is not there is a failure, not a silent loss.
	script = compileNodes(t, stdinTab+`{"id":"r","op":"SplitByKey","inputs":["in"],"params":{"prefix":"missing/"}}`)
	wantFail(t, script, "a\n", nil)

	// Every file is complete even when the next stage stops reading early.
	script = compileNodes(t, stdinTab+`{"id":"s","op":"SplitByKey","inputs":["in"],"params":{"prefix":"q."}},{"id":"r","op":"TakeFirst","inputs":["s"],"params":{"count":0}}`)
	wantOK(t, script+"cat q.* | wc -l\n", strings.Repeat(many.String(), 40), nil, "60000\n")
}

// json runs a jq filter. The test needs jq.
func TestQueryJSON(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq is not installed")
	}
	const in = `{"id":"in","op":"SourceStdin","params":{"delimiter":"raw_bytes"}},`
	const data = `{"user": {"name": "it's ann", "tags": ["a", "b"]}, "n": 1}` + "\n" + `{"user": {"name": "bob"},` + "\n" + ` "n": 2}`
	for _, c := range []struct{ filter, want string }{
		{`.user.name`, "it's ann\nbob\n"},
		{`-.n`, "-1\n-2\n"}, // not an option of jq
		{`.user | {name, tags}`, `{"name":"it's ann","tags":["a","b"]}` + "\n" + `{"name":"bob","tags":null}` + "\n"},
		{`[.n, .user.name] | @tsv`, "1\tit's ann\n2\tbob\n"},
		{`select(.user.name == \"it's ann\") | .n`, "1\n"},
	} {
		script := compileNodes(t, in+`{"id":"r","op":"QueryJSON","inputs":["in"],"params":{"filter":"`+c.filter+`"}}`)
		wantOK(t, script, data, nil, c.want)
	}
	script := compileNodes(t, in+`{"id":"r","op":"QueryJSON","inputs":["in"],"params":{"filter":".n"}}`)
	wantFail(t, script, `{"n": `, nil)
}
