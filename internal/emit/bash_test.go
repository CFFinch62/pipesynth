package emit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"pipesynth/internal/dag"
	"pipesynth/internal/registry"
)

var update = flag.Bool("update", false, "rewrite the golden files")

type files map[string]string

func compile(t *testing.T, pipeline string) string {
	t.Helper()
	reg, err := registry.Core()
	if err != nil {
		t.Fatal(err)
	}
	g, err := dag.Parse([]byte(pipeline), reg)
	if err != nil {
		t.Fatal(err)
	}
	return Bash(g).Text
}

// compileNodes compiles a node list whose last operator has the id "r".
func compileNodes(t *testing.T, nodes string) string {
	t.Helper()
	return compile(t, `{"name":"test","root":"r","nodes":[`+nodes+`]}`)
}

func example(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("../../examples/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	return compile(t, string(data))
}

// run executes a script in a directory holding the given files. It also fails
// the test if the script hangs or leaves processes or temporary files behind.
func run(t *testing.T, script, stdin string, in files, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	dir, tmp := t.TempDir(), t.TempDir()
	for name, content := range in {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	scriptPath := filepath.Join(t.TempDir(), "script.sh")
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, scriptPath, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "TMPDIR="+tmp)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.WaitDelay = 2 * time.Second
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) || ctx.Err() != nil {
		t.Fatalf("script did not finish cleanly: %v\n%s\nstderr: %s", err, script, errOut.String())
	}
	// Signal 0 succeeds while the script's process group has any member.
	group := -cmd.Process.Pid
	for deadline := time.Now().Add(2 * time.Second); syscall.Kill(group, 0) == nil; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			syscall.Kill(group, syscall.SIGKILL)
			t.Errorf("left processes running\n%s", script)
			break
		}
	}
	if left, _ := os.ReadDir(tmp); len(left) > 0 {
		t.Errorf("left %d temporary file(s) behind", len(left))
	}
	return out.String(), errOut.String(), cmd.ProcessState.ExitCode()
}

func wantOK(t *testing.T, script, stdin string, in files, want string) {
	t.Helper()
	out, errOut, code := run(t, script, stdin, in)
	if code != 0 || out != want || errOut != "" {
		t.Errorf("exit %d\n got %q\nwant %q\nstderr %s\n%s", code, out, want, errOut, script)
	}
}

func wantFail(t *testing.T, script, stdin string, in files) string {
	t.Helper()
	_, errOut, code := run(t, script, stdin, in)
	if code == 0 || errOut == "" {
		t.Errorf("exit %d, stderr %q; want a reported failure\n%s", code, errOut, script)
	}
	return errOut
}

func TestGolden(t *testing.T) {
	for _, name := range []string{"novel_errors", "duplicate_files", "user_spending", "page_hits", "common_words"} {
		path := "testdata/" + name + ".sh"
		got := example(t, name)
		if *update {
			if err := os.MkdirAll("testdata", 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if got != string(want) {
			t.Errorf("%s changed; run go test ./internal/emit -update if that is intended\n%s", name, got)
		}
	}
}

func TestNovelErrors(t *testing.T) {
	script := example(t, "novel_errors")
	// ERR_1 is in the baseline but shares a line with ERR_12, and is a prefix of it.
	today := "a ERR_1 x\nb ERR_12 x\nc ERR_12 ERR_1\nd ERR_7\ne ERR_12\nok\n"
	wantOK(t, script, "", files{"today.log": today, "baseline.log": "z ERR_1\n"}, "ERR_12\t3\nERR_7\t1\n")
	wantOK(t, script, "", files{"today.log": today, "baseline.log": today}, "")
	wantOK(t, script, "", files{"today.log": "", "baseline.log": ""}, "")
	wantOK(t, script, "", files{"today.log": today, "baseline.log": ""}, "ERR_12\t3\nERR_1\t2\nERR_7\t1\n")
	wantFail(t, script, "", files{"today.log": today})
	wantFail(t, script, "", files{"baseline.log": today})
}

func TestDuplicateFiles(t *testing.T) {
	script := example(t, "duplicate_files")
	wantOK(t, script, "", files{
		"a one": "x\n", "b two": "x\n", "sub/-c": "x\n", "tab\there": "x\n", "it's": "y\n", "$(id)": "y\n", "other": "z\n",
	}, "./it's\n./b two\n./sub/-c\n./tab\there\n")
	wantOK(t, script, "", files{"new\nline": "x", "z": "x"}, "./z\n")
	wantOK(t, script, "", files{"a": "x", `back\slash`: "x"}, "./back\\\\slash\n") // sha256sum's escaping
	wantOK(t, script, "", nil, "")
}

func TestUserSpending(t *testing.T) {
	script := example(t, "user_spending")
	// Two users are called Ann, and one name contains a space.
	users := "3\tBo Li\n1\tAnn\n2\tAnn\n4\tNobody\n"
	tx := "1\t1234567.89\n2\t5\n3\t7.255\n1\t0.01\n"
	wantOK(t, script, "", files{"users.tsv": users, "tx.tsv": tx},
		"1  Ann    1234567.90\n3  Bo Li  7.25\n2  Ann    5.00\n")
	wantOK(t, script, "", files{"users.tsv": users, "tx.tsv": ""}, "")
	wantFail(t, script, "", files{"tx.tsv": tx})
	wantFail(t, script, "", files{"users.tsv": users})
}

const in = `{"id":"in","op":"SourceStdin"},`

// Each operator must do what its manifest says when run for real.
func TestEveryOperator(t *testing.T) {
	cases := []struct{ op, nodes, stdin, want string }{
		{"SourceStdin", `{"id":"r","op":"SourceStdin"}`, "a\n", "a\n"},
		{"SourceFile", `{"id":"r","op":"SourceFile","params":{"path":"-f 1"}}`, "", "b\na\nb\n"},
		{"SourceExec", `{"id":"r","op":"SourceExec","params":{"command":"echo \"it's\"; cat"}}`, "must not be read\n", "it's\n"},
		{"WalkDirectory", `{"id":"w","op":"WalkDirectory","params":{"root":".","glob":"*1"}},{"id":"r","op":"CharMap","inputs":["w"],"params":{"set1":"\\0","set2":"\\n"}}`, "", "./-f 1\n"},
		{"ExtractPrintableStrings", in + `{"id":"r","op":"ExtractPrintableStrings","inputs":["in"]}`, "\x01abcd\x02ab\x00", "abcd\n"},
		{"FilterMatch", in + `{"id":"r","op":"FilterMatch","inputs":["in"],"params":{"pattern":"it's|-x","ignore_case":true}}`, "IT'S\n-X\nno\n", "IT'S\n-X\n"},
		{"FilterMatch", in + `{"id":"r","op":"FilterMatch","inputs":["in"],"params":{"pattern":"^$","invert":true}}`, "a\n\nb\x00\n", "a\nb\x00\n"},
		{"ExtractMatches", in + `{"id":"r","op":"ExtractMatches","inputs":["in"],"params":{"pattern":"[0-9]+"}}`, "a1b22\nc\n3\x00\n", "1\n22\n3\n"},
		{"FilterBySet", in + `{"id":"s","op":"SourceFile","params":{"path":"-f 1"}},{"id":"r","op":"FilterBySet","inputs":["in","s"]}`, "a\nab\nb\n", "a\nb\n"},
		{"FilterBySet", in + `{"id":"s","op":"SourceFile","params":{"path":"-f 1"}},{"id":"r","op":"FilterBySet","inputs":["in","s"],"params":{"invert":true}}`, "a\nab\nb\n", "ab\n"},
		{"TakeFirst", in + `{"id":"r","op":"TakeFirst","inputs":["in"],"params":{"count":1}}`, "a\nb\n", "a\n"},
		{"SkipFirst", in + `{"id":"r","op":"SkipFirst","inputs":["in"]}`, "h\na\nb\n", "a\nb\n"},
		{"TakeLast", in + `{"id":"r","op":"TakeLast","inputs":["in"],"params":{"count":2}}`, "a\nb\nc\n", "b\nc\n"},
		{"TakeLast", in + `{"id":"r","op":"TakeLast","inputs":["in"],"params":{"count":0}}`, "a\n", ""},
		{"TakeFirstBytes", in + `{"id":"r","op":"TakeFirstBytes","inputs":["in"],"params":{"count":3}}`, "ab\ncd\n", "ab\n"},
		{"TakeFirstBytes", in + `{"id":"t","op":"TakeFirstBytes","inputs":["in"],"params":{"count":4}},{"id":"r","op":"CountRecords","inputs":["t"]}`, "ab\ncd\n", "2\n"},
		{"TakeLastBytes", in + `{"id":"r","op":"TakeLastBytes","inputs":["in"],"params":{"count":2}}`, "ab\ncd\n", "d\n"},
		{"LeftJoin", `{"id":"in","op":"SourceStdin","params":{"sorted":true,"sorted_col":1}},{"id":"f","op":"SourceFile","params":{"path":"j","sorted":true,"sorted_col":2}},{"id":"r","op":"LeftJoin","inputs":["in","f"],"params":{"right_col":2,"fill":"-"}}`, "a b\tx\nc\ty\n", "a b\tx\t1\nc\ty\t-\n"},
		{"LeftJoin", `{"id":"in","op":"SourceStdin","params":{"sorted":true,"sorted_col":1}},{"id":"f","op":"SourceFile","params":{"path":"j","sorted":true,"sorted_col":2}},{"id":"r","op":"LeftJoin","inputs":["in","f"],"params":{"right_col":2}}`, "a b\tx\nc\ty\n", "a b\tx\t1\nc\ty\t\n"},
		{"FullJoin", `{"id":"in","op":"SourceStdin","params":{"sorted":true,"sorted_col":1}},{"id":"f","op":"SourceFile","params":{"path":"j","sorted":true,"sorted_col":2}},{"id":"r","op":"FullJoin","inputs":["in","f"],"params":{"right_col":2,"fill":"it's $(x)"}}`, "a b\tx\nc\ty\n", "a b\tx\t1\nb\tit's $(x)\t2\nc\ty\tit's $(x)\n"},
		{"RepeatedByKey", in + `{"id":"s","op":"Sort","inputs":["in"],"params":{"col":1}},{"id":"r","op":"RepeatedByKey","inputs":["s"]}`, "1\tb\n1.0\tx\n1\ta\n", "1\tb\n"},
		{"FilterAndProject", in + `{"id":"r","op":"FilterAndProject","inputs":["in"],"params":{"predicate":"$2 > 1 || $1 == \"x\"","fields":"3,1","delimiter":" "}}`, "a 2 c\nx 0 z\ny 0 q\n", "c\ta\nz\tx\n"},
		{"FilterAndProject", in + `{"id":"r","op":"FilterAndProject","inputs":["in"],"params":{"delimiter":"\\"}}`, "a\\b\n", "a\tb\n"},
		{"FilterAndProject", in + `{"id":"r","op":"FilterAndProject","inputs":["in"],"params":{"delimiter":"|"}}`, "a|b||c\n", "a\tb\t\tc\n"},
		{"SliceColumns", in + `{"id":"r","op":"SliceColumns","inputs":["in"],"params":{"columns":"1,3-","delimiter":":"}}`, "a:b:c:d\n", "a\tc\td\n"},
		{"Sort", in + `{"id":"r","op":"Sort","inputs":["in"],"params":{"col":2,"numeric":true,"desc":true}}`, "a b\t9\nc\t10\n", "c\t10\na b\t9\n"},
		{"Sort", in + `{"id":"r","op":"Sort","inputs":["in"],"params":{"unique":true}}`, "b\na\nb\n", "a\nb\n"},
		{"TopologicalSort", in + `{"id":"r","op":"TopologicalSort","inputs":["in"]}`, "a\tb\nb\tc\n", "a\nb\nc\n"},
		{"GroupSum", in + `{"id":"r","op":"GroupSum","inputs":["in"],"params":{"key_cols":"1","val_col":2}}`, "k\t1234567.89\nk\t0.01\n", "k\t1234567.9\n"},
		{"CountAdjacent", in + `{"id":"s","op":"Sort","inputs":["in"]},{"id":"r","op":"CountAdjacent","inputs":["s"]}`, "1.0\n1\na b\na b\n\n", "\t1\n1\t1\n1.0\t1\na b\t2\n"},
		{"DedupAdjacent", in + `{"id":"s","op":"Sort","inputs":["in"]},{"id":"r","op":"DedupAdjacent","inputs":["s"],"params":{"repeated":true}}`, "b\na\nb\n", "b\n"},
		{"CountRecords", in + `{"id":"r","op":"CountRecords","inputs":["in"]}`, "a\nb", "2\n"},
		{"CountRecords", in + `{"id":"r","op":"CountRecords","inputs":["in"]}`, "", "0\n"},
		{"CountBytes", in + `{"id":"r","op":"CountBytes","inputs":["in"]}`, "a\nb", "3\n"},
		{"InnerJoin", `{"id":"in","op":"SourceStdin","params":{"sorted":true,"sorted_col":1}},{"id":"f","op":"SourceFile","params":{"path":"j","sorted":true,"sorted_col":2}},{"id":"r","op":"InnerJoin","inputs":["in","f"],"params":{"right_col":2}}`, "a b\tx\nc\ty\n", "a b\tx\t1\n"},
		{"ZipStreams", in + `{"id":"f","op":"SourceFile","params":{"path":"-f 1"}},{"id":"r","op":"ZipStreams","inputs":["in","f"]}`, "x\n", "x\tb\n\ta\n\tb\n"},
		{"SetDifferenceLeft", `{"id":"in","op":"SourceStdin","params":{"sorted":true}},{"id":"f","op":"SourceFile","params":{"path":"s","sorted":true}},{"id":"r","op":"SetDifferenceLeft","inputs":["in","f"]}`, "a\nb\nc\n", "a\nc\n"},
		{"SetIntersect", `{"id":"in","op":"SourceStdin","params":{"sorted":true}},{"id":"f","op":"SourceFile","params":{"path":"s","sorted":true}},{"id":"r","op":"SetIntersect","inputs":["in","f"]}`, "a\nb\nc\n", "b\n"},
		{"RegexReplace", in + `{"id":"r","op":"RegexReplace","inputs":["in"],"params":{"pattern":"a/(b)","replacement":"\\1/e;'"}}`, "a/b a/b\n", "b/e;' b/e;'\n"},
		{"CharMap", in + `{"id":"r","op":"CharMap","inputs":["in"],"params":{"set1":"-\r","delete":true}}`, "a-b\r\n", "ab\n"},
		{"FormatTable", in + `{"id":"r","op":"FormatTable","inputs":["in"]}`, "é\tx\na\t\n", "é  x\na  \n"},
		{"FormatTable", in + `{"id":"r","op":"FormatTable","inputs":["in"]}`, "a\x00b\tx\n", "a?b  x\n"},
		{"NulToLines", `{"id":"in","op":"SourceStdin","params":{"delimiter":"null"}},{"id":"r","op":"NulToLines","inputs":["in"]}`, "a\nb\x00c\x00", "a\x00b\nc\n"},
		{"LinesToNul", in + `{"id":"r","op":"LinesToNul","inputs":["in"]}`, "a\x00b\nc\n", "a\nb\x00c\x00"},
		{"EvalMath", in + `{"id":"r","op":"EvalMath","inputs":["in"]}`, "1+1\n10^80\n", "2\n1" + strings.Repeat("0", 80) + "\n"},
		{"TapStream", in + `{"id":"r","op":"TapStream","inputs":["in"],"params":{"tap_path":"-tap"}}`, "a\n", "a\n"},
		{"ParallelMap", `{"id":"in","op":"SourceStdin","params":{"delimiter":"null"}},{"id":"p","op":"ParallelMap","inputs":["in"],"params":{"command":["printf","<%s>\\n"],"workers":2}},{"id":"r","op":"Sort","inputs":["p"]}`, "b c\x00a\x00", "<a>\n<b c>\n"},
		{"HashFiles", `{"id":"w","op":"WalkDirectory","params":{"root":".","glob":"s"}},{"id":"r","op":"HashFiles","inputs":["w"],"params":{"workers":1}}`, "", fmt.Sprintf("%x  ./s\n", sha256.Sum256([]byte("b\nd\n")))},
	}
	// TestArguments, TestQueryJSON and TestSplitByKey run these.
	tested := map[string]bool{"SourceArg": true, "QueryJSON": true, "SplitByKey": true}
	for _, c := range cases {
		tested[c.op] = true
		t.Run(c.op, func(t *testing.T) {
			wantOK(t, compileNodes(t, c.nodes), c.stdin, files{"-f 1": "b\na\nb\n", "s": "b\nd\n", "j": "1\ta b\n2\tb\n"}, c.want)
		})
	}
	reg, _ := registry.Core()
	for _, m := range reg.All() {
		if !tested[m.Op] {
			t.Errorf("operator %s has no test", m.Op)
		}
	}
}

func TestFailuresAreReported(t *testing.T) {
	for name, c := range map[string]struct{ nodes, stdin string }{
		"missing source":    {`{"id":"f","op":"SourceFile","params":{"path":"gone"}},{"id":"r","op":"FilterMatch","inputs":["f"],"params":{"pattern":"x"}}`, ""},
		"missing argument":  {in + `{"id":"f","op":"SourceFile","params":{"path":"gone"}},{"id":"r","op":"FilterBySet","inputs":["in","f"]}`, "a\n"},
		"exec fails":        {`{"id":"r","op":"SourceExec","params":{"command":"ls gone | cat"}}`, ""},
		"bad regex":         {in + `{"id":"r","op":"FilterMatch","inputs":["in"],"params":{"pattern":"("}}`, "a\n"},
		"mid-pipeline":      {in + `{"id":"m","op":"FilterMatch","inputs":["in"],"params":{"pattern":"("}},{"id":"r","op":"CountRecords","inputs":["m"]}`, "a\n"},
		"bc runtime error":  {in + `{"id":"r","op":"EvalMath","inputs":["in"]}`, "1/0\n"},
		"dependency cycle":  {in + `{"id":"r","op":"TopologicalSort","inputs":["in"]}`, "a b\nb a\n"},
		"false sort claim":  {`{"id":"in","op":"SourceStdin","params":{"sorted":true}},{"id":"f","op":"SourceFile","params":{"path":"f","sorted":true}},{"id":"r","op":"SetIntersect","inputs":["in","f"]}`, "c\nb\na\n"},
		"mapped command":    {`{"id":"in","op":"SourceStdin","params":{"delimiter":"null"}},{"id":"r","op":"ParallelMap","inputs":["in"],"params":{"command":["ls","--"]}}`, "gone\x00"},
		"tool never starts": {`{"id":"g","op":"SourceFile","params":{"path":"gone"}},{"id":"f","op":"SourceFile","params":{"path":"f"}},{"id":"s","op":"Sort","inputs":["f"]},{"id":"r","op":"FilterBySet","inputs":["g","s"]}`, ""},
		"in shared node":    {`{"id":"f","op":"SourceFile","params":{"path":"gone"}},{"id":"s","op":"Sort","inputs":["f"]},{"id":"r","op":"SetIntersect","inputs":["s","s"]}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			wantFail(t, compileNodes(t, c.nodes), c.stdin, files{"f": "a\nb\n"})
		})
	}
}

// A consumer that stops early must not turn into a failure, even through a
// named pipe, but real upstream errors must still count.
func TestEarlyClose(t *testing.T) {
	big := strings.Repeat("a\n", 500_000)
	wantOK(t, compileNodes(t, in+`{"id":"m","op":"FilterMatch","inputs":["in"],"params":{"pattern":"a"}},
		{"id":"f","op":"SourceFile","params":{"path":"big"}},{"id":"s","op":"Sort","inputs":["f"]},
		{"id":"z","op":"ZipStreams","inputs":["m","s"]},{"id":"r","op":"TakeFirst","inputs":["z"],"params":{"count":1}}`),
		big, files{"big": big}, "a\ta\n")
	wantFail(t, compileNodes(t, in+`{"id":"m","op":"FilterMatch","inputs":["in"],"params":{"pattern":"("}},
		{"id":"r","op":"TakeFirst","inputs":["m"],"params":{"count":1}}`), big, nil)
}

// Python and other hosts start programs with SIGPIPE ignored.
func TestEarlyCloseWithSigpipeIgnored(t *testing.T) {
	script := compileNodes(t, in+`{"id":"s","op":"Sort","inputs":["in"]},{"id":"r","op":"TakeFirst","inputs":["s"],"params":{"count":1}}`)
	path := filepath.Join(t.TempDir(), "it's a script.sh")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", `trap '' PIPE; "$0"`, path)
	cmd.Stdin = strings.NewReader(strings.Repeat("a\n", 500_000))
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "a\n" {
		t.Errorf("%v, output %q", err, out)
	}
}

// With an empty set, grep exits without reading its input.
func TestEmptySetIsNotAFailure(t *testing.T) {
	script := compileNodes(t, in+`{"id":"m","op":"CharMap","inputs":["in"],"params":{"set1":"a","set2":"b"}},
		{"id":"f","op":"SourceFile","params":{"path":"empty"}},{"id":"r","op":"FilterBySet","inputs":["m","f"]}`)
	wantOK(t, script, strings.Repeat("a\n", 500_000), files{"empty": ""}, "")
}

// A copy made by tee must be complete even if the reader stops early.
func TestTeeIsCompleteAfterEarlyClose(t *testing.T) {
	script := compileNodes(t, in+`{"id":"c","op":"TapStream","inputs":["in"],"params":{"tap_path":"copy"}},
		{"id":"r","op":"TakeFirst","inputs":["c"],"params":{"count":1}}`)
	wantOK(t, script+"wc -l < copy\n", strings.Repeat("a\n", 500_000), nil, "a\n500000\n")
}

func TestSharedAndBackgroundStdin(t *testing.T) {
	// Stdin feeds a background job, which bash would otherwise give /dev/null.
	wantOK(t, compileNodes(t, in+`{"id":"s","op":"Sort","inputs":["in"]},
		{"id":"f","op":"SourceFile","params":{"path":"f","sorted":true}},{"id":"r","op":"SetIntersect","inputs":["s","f"]}`),
		"c\nb\n", files{"f": "a\nb\n"}, "b\n")
	// One stream used twice is computed once.
	script := compileNodes(t, in+`{"id":"x","op":"ExtractMatches","inputs":["in"],"params":{"pattern":"[a-z]+"}},
		{"id":"s","op":"Sort","inputs":["x"],"params":{"unique":true}},{"id":"n","op":"CountRecords","inputs":["s"]},
		{"id":"r","op":"ZipStreams","inputs":["s","n"]}`)
	wantOK(t, script, "b 1\na 2\nb 3\n", nil, "a\t2\nb\t\n")
	if n := strings.Count(script, "grep -aoE"); n != 1 {
		t.Errorf("shared stream computed %d times\n%s", n, script)
	}
	// Stdin itself can be shared.
	wantOK(t, compileNodes(t, in+`{"id":"r","op":"ZipStreams","inputs":["in","in"]}`), "a\nb\n", nil, "a\ta\nb\tb\n")
}

// A file name that contains a newline must stay one record in every line tool
// and reach the next NUL-reading tool unchanged.
func TestConversionKeepsOddNames(t *testing.T) {
	odd := files{"a\nb": "1", "a": "2", "b": "3", "tab\there": "4", "-x 'q'": "5"}
	const dir = `{"id":"d","op":"WalkDirectory","params":{"root":"."}},`
	const end = `{"id":"p","op":"ParallelMap","inputs":["z"],"params":{"command":["cat","--"],"workers":1}},{"id":"n","op":"RegexReplace","inputs":["p"],"params":{"pattern":"(.)","replacement":"\\1\\n"}},{"id":"r","op":"Sort","inputs":["n"],"params":{"unique":true}}`
	for name, c := range map[string]struct{ nodes, want string }{
		"match":   {`{"id":"z","op":"FilterMatch","inputs":["d"],"params":{"pattern":"^\\./a"}}`, "12"},
		"invert":  {`{"id":"z","op":"FilterMatch","inputs":["d"],"params":{"pattern":"^\\./a$","invert":true}}`, "1345"},
		"sort":    {`{"id":"z","op":"Sort","inputs":["d"]}`, "12345"},
		"uniq":    {`{"id":"s","op":"Sort","inputs":["d"]},{"id":"z","op":"DedupAdjacent","inputs":["s"]}`, "12345"},
		"replace": {`{"id":"z","op":"RegexReplace","inputs":["d"],"params":{"pattern":"^\\./","replacement":"./"}}`, "12345"},
		"select":  {`{"id":"z","op":"FilterAndProject","inputs":["d"],"params":{"predicate":"length($0) > 3"}}`, "145"},
		"set":     {`{"id":"s","op":"Sort","inputs":["d"]},{"id":"z","op":"SetIntersect","inputs":["s","s"]}`, "12345"},
		"by_set":  {`{"id":"s","op":"Sort","inputs":["d"]},{"id":"z","op":"FilterBySet","inputs":["d","s"]}`, "12345"},
	} {
		t.Run(name, func(t *testing.T) {
			if name == "set" && commRejectsNUL(t) {
				t.Skip("this comm wrongly reports sorted lines that contain NUL as unsorted (uutils coreutils 0.10)")
			}
			out, errOut, code := run(t, compileNodes(t, dir+c.nodes+","+end), "", odd)
			if got := strings.ReplaceAll(out, "\n", ""); code != 0 || got != c.want || errOut != "" {
				t.Errorf("exit %d, read files %q, want %q, stderr %s", code, got, c.want, errOut)
			}
		})
	}
	wantOK(t, compileNodes(t, dir+`{"id":"r","op":"CountRecords","inputs":["d"]}`), "", odd, "5\n")
}

// commRejectsNUL reports whether comm --check-order fails on sorted lines
// where one is another followed by a NUL, as the comm of uutils coreutils 0.10
// does. A file name that contains a newline becomes such a line.
func commRejectsNUL(t *testing.T) bool {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sorted")
	if err := os.WriteFile(path, []byte("a\na\x00b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("comm", "--check-order", "-12", path, path)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	return cmd.Run() != nil
}

// Converting there and back must return exactly the same bytes.
func TestConversionRoundTrip(t *testing.T) {
	script := compileNodes(t, `{"id":"in","op":"SourceStdin","params":{"delimiter":"null"}},{"id":"l","op":"NulToLines","inputs":["in"]},{"id":"r","op":"LinesToNul","inputs":["l"]}`)
	rng := rand.New(rand.NewSource(1))
	data := make([]byte, 100_000)
	for i := range data {
		data[i] = []byte("\x00\n\tab\xff")[rng.Intn(6)]
	}
	wantOK(t, script, string(data), nil, string(data))
}

func TestOutputFile(t *testing.T) {
	script := compile(t, `{"name":"t","root":"s","output":"data file","nodes":[
		{"id":"f","op":"SourceFile","params":{"path":"data file"}},{"id":"s","op":"Sort","inputs":["f"]}]}`)
	// The output may replace its own input.
	wantOK(t, script+"cat 'data file'\n", "", files{"data file": "b\na\n"}, "a\nb\n")
	// A failed run leaves an existing output alone.
	script = compile(t, `{"name":"t","root":"c","output":"out","nodes":[
		{"id":"in","op":"SourceStdin"},{"id":"c","op":"EvalMath","inputs":["in"]}]}`)
	out, errOut, code := run(t, strings.Replace(script, "rm -rf", "cat out; rm -rf", 1), "1+1\n1/0\n", files{"out": "old\n"})
	if code == 0 || out != "old\n" {
		t.Errorf("exit %d, stdout %q, stderr %q\n%s", code, out, errOut, script)
	}
}

// Parameters must reach the tools as data, whatever they contain.
func TestNoInjection(t *testing.T) {
	for _, nodes := range []string{
		in + `{"id":"r","op":"FilterMatch","inputs":["in"],"params":{"pattern":"'; touch pwned; '$(touch pwned)` + "`touch pwned`" + `"}}`,
		in + `{"id":"r","op":"RegexReplace","inputs":["in"],"params":{"pattern":"x/touch pwned/e;s/x","replacement":"/e touch pwned"}}`,
		`{"id":"r","op":"WalkDirectory","params":{"root":".","glob":"' -exec touch pwned ; '"}}`,
		in + `{"id":"r","op":"TapStream","inputs":["in"],"params":{"tap_path":"$(touch pwned)"}}`,
	} {
		script := compileNodes(t, nodes) + "\n[ ! -e pwned ] || { echo PWNED; exit 99; }\n"
		out, errOut, code := run(t, script, "x\n", nil)
		if code != 0 || strings.Contains(out, "PWNED") {
			t.Errorf("exit %d, stdout %q, stderr %q\n%s", code, out, errOut, script)
		}
	}
}

// A script takes the files that arg sources read as its arguments.
func TestArguments(t *testing.T) {
	// One argument is read twice, by redirection and as a tool's own argument;
	// the other is a set that grep reads by name.
	script := compileNodes(t, `{"id":"a","op":"SourceArg","params":{"index":1}},{"id":"b","op":"SourceArg","params":{"index":2}},
		{"id":"f","op":"FilterBySet","inputs":["a","b"]},{"id":"n","op":"CountRecords","inputs":["a"]},
		{"id":"r","op":"ZipStreams","inputs":["f","n"]}`)
	odd := files{"-f 1": "b\na\nb\n", "it's $(id)": "b\n", "sub/plain": "a\nc\n"}
	for _, c := range []struct{ first, second, want string }{
		{"-f 1", "it's $(id)", "b\t3\nb\t\n"}, // a leading "-" is a name, not an option
		{"./-f 1", "sub/plain", "a\t3\n"},
		{"sub/plain", "-f 1", "a\t2\n"},
	} {
		out, errOut, code := run(t, script, "", odd, c.first, c.second)
		if code != 0 || out != c.want || errOut != "" {
			t.Errorf("%q %q: exit %d, got %q, want %q, stderr %s\n%s", c.first, c.second, code, out, c.want, errOut, script)
		}
	}

	// paste takes the file as a word of its own, where "-" would mean stdin.
	zip := compileNodes(t, `{"id":"a","op":"SourceArg","params":{"index":1}},{"id":"b","op":"SourceArg","params":{"index":2}},{"id":"r","op":"ZipStreams","inputs":["a","b"]}`)
	if out, errOut, code := run(t, zip, "", odd, "it's $(id)", "-f 1"); code != 0 || out != "b\tb\n\ta\n\tb\n" || errOut != "" {
		t.Errorf("zip: exit %d, got %q, stderr %s\n%s", code, out, errOut, zip)
	}

	// The wrong number of arguments is refused before anything runs.
	tap := compileNodes(t, `{"id":"a","op":"SourceArg","params":{"index":1}},{"id":"r","op":"TapStream","inputs":["a"],"params":{"tap_path":"copy"}}`)
	for _, args := range [][]string{nil, {"x", "x"}} {
		out, errOut, code := run(t, tap+"ls\n", "", files{"x": "1\n"}, args...)
		if code != 2 || out != "" || errOut != "usage: script.sh FILE1\n" {
			t.Errorf("%d argument(s): exit %d, stdout %q, stderr %q", len(args), code, out, errOut)
		}
	}
	// The usage line uses the names the program gives its arguments.
	named := compileNodes(t, `{"id":"a","op":"SourceArg","params":{"index":1,"name":"text"}},{"id":"b","op":"SourceArg","params":{"index":2}},{"id":"r","op":"ZipStreams","inputs":["a","b"]}`)
	if _, errOut, code := run(t, named, "", nil); code != 2 || errOut != "usage: script.sh TEXT FILE2\n" {
		t.Errorf("named: exit %d, stderr %q", code, errOut)
	}
	// A file that is the whole pipeline, and one that does not exist.
	whole := compileNodes(t, `{"id":"r","op":"SourceArg","params":{"index":1}}`)
	wantOKArgs := func(script, want string, args ...string) {
		t.Helper()
		if out, errOut, code := run(t, script, "", odd, args...); code != 0 || out != want || errOut != "" {
			t.Errorf("exit %d, got %q, want %q, stderr %s\n%s", code, out, want, errOut, script)
		}
	}
	wantOKArgs(whole, "b\n", "it's $(id)")
	if out, errOut, code := run(t, whole, "", odd, "missing"); code == 0 || out != "" || !strings.Contains(errOut, "missing") {
		t.Errorf("missing file: exit %d, stdout %q, stderr %q", code, out, errOut)
	}

	// More than nine arguments.
	nodes := `{"id":"a1","op":"SourceArg","params":{"index":1}}`
	last, args, want := "a1", []string{"sub/plain"}, "a"
	for i := 2; i <= 11; i++ {
		nodes += fmt.Sprintf(`,{"id":"a%d","op":"SourceArg","params":{"index":%d}},{"id":"z%d","op":"ZipStreams","inputs":["%s","a%d"]}`, i, i, i, last, i)
		last = fmt.Sprintf("z%d", i)
		if i == 10 {
			args, want = append(args, "it's $(id)"), want+"\tb"
		} else {
			args, want = append(args, "sub/plain"), want+"\ta"
		}
	}
	nodes += fmt.Sprintf(`,{"id":"r","op":"TakeFirst","inputs":["%s"],"params":{"count":1}}`, last)
	wantOKArgs(compileNodes(t, nodes), want+"\n", args...)
}

// TestCommOrderCheck fails nothing: with -v it reports which sorted inputs the
// comm of this system rejects, to tell how far the fault of uutils coreutils
// 0.10 goes. A line is followed by the same line with one more byte and "b".
func TestCommOrderCheck(t *testing.T) {
	if out, err := exec.Command("comm", "--version").Output(); err == nil {
		t.Logf("%s", strings.SplitN(string(out), "\n", 2)[0])
	}
	for _, b := range []byte{0x00, 0x01, 0x09, 0x0b, ' '} {
		path := filepath.Join(t.TempDir(), "sorted")
		if err := os.WriteFile(path, []byte("a\na"+string(rune(b))+"b\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("comm", "--check-order", "-12", path, path)
		cmd.Env = append(os.Environ(), "LC_ALL=C")
		out, err := cmd.CombinedOutput()
		t.Logf("byte %#02x after the shared prefix: accepted %v %q", b, err == nil, out)
	}
}
