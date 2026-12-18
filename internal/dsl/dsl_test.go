package dsl

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"pipesynth/internal/dag"
	"pipesynth/internal/emit"
	"pipesynth/internal/registry"
)

var update = flag.Bool("update", false, "rewrite the golden files")

func core(t testing.TB) *registry.Registry {
	t.Helper()
	reg, err := registry.Core()
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

func mustCompile(t *testing.T, src string) *dag.Graph {
	t.Helper()
	g, err := Compile("t.ps", src, core(t))
	if err != nil {
		t.Fatalf("%v\n%s", err, src)
	}
	return g
}

// shape renders a graph without node ids, so that graphs can be compared.
func shape(n *dag.Node) string {
	var in []string
	for _, i := range n.Inputs {
		in = append(in, shape(i))
	}
	return fmt.Sprintf("%s%v(%s)", n.Manifest.Op, n.Params, strings.Join(in, ", "))
}

// Each example exists as DSL and as JSON, and both must mean the same.
func TestExamples(t *testing.T) {
	for _, name := range []string{"novel_errors", "duplicate_files", "user_spending", "page_hits", "common_words"} {
		src, err := os.ReadFile("../../examples/" + name + ".ps")
		if err != nil {
			t.Fatal(err)
		}
		g, err := Compile("../../examples/"+name+".ps", string(src), core(t))
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile("../../examples/" + name + ".json")
		if err != nil {
			t.Fatal(err)
		}
		fromJSON, err := dag.Parse(data, core(t))
		if err != nil {
			t.Fatal(err)
		}
		if a, b := shape(g.Root), shape(fromJSON.Root); a != b || g.Name != fromJSON.Name {
			t.Errorf("%s differs\n dsl %s\njson %s", name, a, b)
		}

		golden := "testdata/" + name + ".sh"
		got := emit.Bash(g).Text
		if *update {
			if err := os.MkdirAll("testdata", 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(golden)
		if err != nil {
			t.Fatal(err)
		}
		if got != string(want) {
			t.Errorf("%s changed; run go test ./internal/dsl -update if that is intended\n%s", golden, got)
		}
	}
}

func TestSyntaxForms(t *testing.T) {
	want := shape(mustCompile(t, `file("a") | match(/x/) | sort()`).Root)
	for _, src := range []string{
		"file(\"a\") |\n match(/x/) |\n\n sort() | emit(stdout)\n",
		"file(\"a\")\n  # comment\n\n  | match(/x/)\r\n  | sort()",
		"file(\n  \"a\", # comment\n)\n| match(pattern=/x/)\n| sort(\n)",
		"stream s = file(\"a\")\nstream t = s\nt | match(/x/) | sort()",
		"@opt locale = \"C\"\nfile(\"a\")|match(/x/)|sort()",
	} {
		if got := shape(mustCompile(t, src).Root); got != want {
			t.Errorf("%q\n got %s\nwant %s", src, got, want)
		}
	}
}

func TestLiterals(t *testing.T) {
	for _, c := range []struct {
		src, param string
		want       any
	}{
		{`stdin() | match(/a\/b\.\\ "#|x/)`, "pattern", `a/b\.\\ "#|x`},
		{`stdin() | match(/a/i)`, "ignore_case", true},
		{`stdin() | match(/a/)`, "ignore_case", false},
		{`stdin() | replace(/a/, "q\"\\1\t#|é")`, "replacement", "q\"\\1\t#|é"},
		{`stdin() | take(0)`, "count", 0},
		{`stdin() | group_sum("1,2", 3, 2)`, "val_col", 3},
		{`dir(".") | parallel(["gzip", "-k"], workers=2)`, "command", []string{"gzip", "-k"}},
		{`exec("git log | head")`, "command", "git log | head"},
	} {
		if got := mustCompile(t, c.src).Root.Params[c.param]; !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %s is %#v, want %#v", c.src, c.param, got, c.want)
		}
	}
}

func TestStreams(t *testing.T) {
	// Piping into a two-input function supplies its left stream.
	a := mustCompile(t, "stream a = file(\"a\") | sort()\nstream b = file(\"b\") | sort()\na | diff_left(b)")
	b := mustCompile(t, "stream a = file(\"a\") | sort()\nstream b = file(\"b\") | sort()\ndiff_left(a, b)")
	if shape(a.Root) != shape(b.Root) || !strings.Contains(shape(a.Root), `path:a`) {
		t.Errorf("%s\n%s", shape(a.Root), shape(b.Root))
	}
	// A reused stream is one node, and generated ids avoid stream names.
	g := mustCompile(t, "stream s = stdin() | extract(/x/) | sort()\nstream s_extract = file(\"f\") | sort()\nstream u = intersect(s, s_extract)\nzip(s, u)")
	ids := map[string]string{}
	for _, n := range g.Nodes {
		ids[n.ID] = n.Manifest.Op
	}
	if ids["s"] != "Sort" || ids["s_extract"] != "Sort" || ids["s_extract_2"] != "ExtractMatches" || len(g.Nodes) != 7 {
		t.Errorf("nodes %v", ids)
	}
	if g := mustCompile(t, `stdin() | emit("-out")`); g.Output != "./-out" {
		t.Errorf("output %q", g.Output)
	}
}

func TestErrors(t *testing.T) {
	for _, c := range []struct{ src, want string }{
		// Lexical
		{`file("a`, `1:6: string is missing its closing "`},
		{`file("a\d")`, `1:6: unknown escape \d; write \\ for a backslash`},
		{`stdin() | match(/a)`, `1:17: regex is missing its closing /`},
		{`stdin() | match(/a/g)`, `1:17: unknown regex flag g; only i is supported`},
		{`file('a')`, `1:6: unexpected character '; strings use "`},
		{`file("é") ; x`, `1:11: unexpected character ";"`},
		// Syntax
		{"file(\"a\"\nstdin()", `2:1: expected "," or the ")" for line 1, column 5, found "stdin"`},
		{`stdin() sort()`, `1:9: expected "|" or end of line, found "sort"`},
		{`stdin() | sort`, `1:15: expected "(" after function name sort, found end of file`},
		{`stdin() |`, `1:10: expected a stream or function name, found end of file`},
		{`stream = stdin()`, `1:8: expected a stream name, found "="`},
		{`stream emit = stdin()`, `1:8: "emit" is reserved`},
		{`stream s = stdin() | emit(stdout)`, `1:22: emit cannot be used inside a stream definition`},
		{`emit(stdout)`, `1:1: emit needs a stream piped into it`},
		{`stdin() | emit(out)`, `1:16: expected stdout, a file name in quotes, or an argument such as $2, found "out"`},
		{`stdin() | emit(stdout) | sort()`, `1:26: nothing can follow emit`},
		{`stdin() | sort(col=x)`, `1:20: col needs a quoted string`},
		{`@set x = 1`, `1:1: unknown directive @set`},
		{"stdin() | sort(1x)\nfile(\"a) | x()\n\nstdin() |\n  | sort()", "1:17: expected \",\" or the \")\" for line 1, column 15, found \"x\"\n2:6: string is missing its closing \"\n5:3: expected a stream or function name, found \"|\""},
		// Names
		{``, `1:1: the program has no output`},
		{`stdin() | srot()`, `1:11: unknown function srot; did you mean sort?`},
		{`stdin() | InnerJoin()`, `1:11: unknown function InnerJoin; did you mean join?`},
		{`stdin() | true()`, `1:11: "true" is reserved`},
		{`nope | sort()`, `1:1: unknown stream nope`},
		{`stdin`, `1:1: unknown stream stdin; to call the function, write stdin(...)`},
		{"a | sort()\nstream a = stdin()", `1:1: stream a is not defined yet; its definition is on line 2`},
		{"stream a = a | sort()\na", `1:12: stream a is not defined yet`},
		{"stream a = stdin()\nstream a = file(\"x\")\na", `2:8: stream a is already defined on line 1`},
		{"stream a = file(\"x\")\nstdin()", `1:8: stream a is never used`},
		{"stdin()\nfile(\"a\")", `2:1: only one pipeline can produce the output, and line 1 already does`},
		{"stream a = nope()\na | sort()", `1:12: unknown function nope; list functions`},
		// Arguments
		{`stdin() | sort(column=1)`, `1:16: sort has no parameter column; it takes col, numeric, desc, unique, buffer`},
		{`stdin() | sort(1, col=2)`, `1:19: col is given twice`},
		{`stdin() | sort(col=1, true)`, `1:23: put positional values before named ones`},
		{`stdin() | count(1)`, `1:17: too many values for count; it takes none`},
		{`stdin() | sort(col="1")`, `1:20: col must be an integer`},
		{`stdin() | sort(col=1.5)`, `1:20: col must be an integer`},
		{`stdin() | match("a")`, `1:17: pattern must be a regex written as /.../`},
		{`file(/a/)`, `1:6: path must not be a regex`},
		{`stdin() | replace(/a/i, "b")`, `1:19: replace does not support the i flag`},
		{`stdin() | match()`, `1:11: missing parameter "pattern"`},
		{`dir(".") | parallel([])`, `1:21: command must be a non-empty list`},
		// Streams
		{`stdin() | file("a")`, `1:11: file starts a pipeline, so nothing can be piped into it`},
		{`sort()`, `1:1: sort needs a stream piped into it`},
		{"stream a = stdin()\na | sort(a)", `2:5: sort reads only one stream`},
		{`stdin() | join()`, `1:11: join needs 2 streams but has 1`},
		{`stdin() | zip(stdin)`, `1:15: unknown stream stdin`},
		{"stream a = stdin()\nstdin() | zip(a)", `standard input is already read`},
		// Contracts
		{"stdin()\n  | extract(/x/)\n  | uniq()", `3:5: input extract must be sorted first`},
		{`dir(".") | uniq()`, `1:12: input dir must be sorted first`},
		// Options
		{"@opt mode = \"fast\"\nstdin()", `1:13: option mode must be "fastest" or "smallest" or "none"`},
		{"@opt speed = 1\nstdin()", `1:6: unknown option speed`},
		{"@opt locale = \"C\"\n@opt locale = \"C\"\nstdin()", `2:6: option locale is set twice`},
	} {
		_, err := Compile("t.ps", c.src, core(t))
		if err == nil {
			t.Errorf("%q compiled; want %s", c.src, c.want)
			continue
		}
		got := strings.ReplaceAll(err.Error(), "t.ps:", "")
		if !strings.Contains(got, c.want) {
			t.Errorf("%q\n got %s\nwant %s", c.src, got, c.want)
		}
		// One mistake must not set off a string of follow-on errors.
		if g, w := strings.Count(got, "\n"), strings.Count(c.want, "\n"); g != w {
			t.Errorf("%q: got %d errors, want %d\n%s", c.src, g+1, w+1, got)
		}
	}
}

func TestMode(t *testing.T) {
	for src, want := range map[string]string{"stdin()": "fastest", "@opt mode = \"smallest\"\nstdin()": "smallest"} {
		if got := mustCompile(t, src).Mode; got != want {
			t.Errorf("%q: mode %q, want %q", src, got, want)
		}
	}
}

func TestReservedWordsAreNotFunctions(t *testing.T) {
	for word := range reserved {
		if core(t).LookupDSL(word) != nil {
			t.Errorf("manifest uses reserved word %s", word)
		}
	}
}

func FuzzCompile(f *testing.F) {
	for _, name := range []string{"novel_errors", "duplicate_files", "user_spending", "page_hits", "common_words"} {
		src, err := os.ReadFile("../../examples/" + name + ".ps")
		if err != nil {
			f.Fatal(err)
		}
		f.Add(string(src))
	}
	f.Add("arg(1, name=\"log\") | match($2) | skip($3) | take($3)")
	f.Add("@opt mode = \"fastest\"\nstream a = stdin() | parallel([\"x\",])\na | emit(\"o\")\n|")
	reg := core(f)
	f.Fuzz(func(t *testing.T, src string) {
		if _, err := FindGaps("f.ps", src, reg); err != nil && err.Error() == "" {
			t.Errorf("empty error for %q", src)
		}
		g, err := Compile("f.ps", src, reg)
		if err == nil {
			emit.Bash(g)
			return
		}
		// Every error must point into the source.
		lines := strings.Count(src, "\n") + 1
		for _, e := range err.(interface{ Unwrap() []error }).Unwrap() {
			var de *Error
			if !errors.As(e, &de) || de.Pos.Line < 1 || de.Pos.Line > lines || de.Pos.Col < 1 || strings.Contains(de.Msg, "\n") {
				t.Errorf("bad error %#v for %q", e, src)
			}
		}
	})
}

func TestPositions(t *testing.T) {
	src := "stream names = dir(\".\")\n  | sort()\n\nnames\n  | sha256()\n  | take(3)\n"
	g, pos, err := CompileWithPositions("t.ps", src, core(t))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, n := range g.Nodes {
		if p, ok := pos[n.ID]; ok {
			got[n.Manifest.DSLName] = p.String()
		} else {
			got[n.Manifest.DSLName] = "none"
		}
	}
	// The conversions the compiler adds, from dir to sort and from sort to
	// sha256, have no position.
	want := map[string]string{"dir": "1:16", "sort": "2:5", "sha256": "5:5", "take": "6:5", "to_lines": "none", "to_nul": "none"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
}
