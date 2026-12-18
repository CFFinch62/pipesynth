package dsl

import (
	"reflect"
	"strings"
	"testing"

	"pipesynth/internal/dag"
	"pipesynth/internal/registry"
)

// emit($2) writes the file that an argument names.
func TestOutputArg(t *testing.T) {
	g := mustCompile(t, "arg(1) | sort()\n  | emit($2 or \"-out.txt\")")
	want := []dag.Argument{{Kind: "path"}, {Name: "output", Kind: "path", Optional: true, Default: "./-out.txt"}}
	if got := g.Arguments(); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
	if g.Output != "" || g.OutputArg == nil || *g.OutputArg != (registry.ScriptArg{Index: 2, Default: "./-out.txt"}) {
		t.Errorf("output %q, %v", g.Output, g.OutputArg)
	}
	again, err := dag.Build(g.File(), core(t))
	if err != nil || again.OutputArg == nil || *again.OutputArg != *g.OutputArg || !reflect.DeepEqual(again.Arguments(), want) {
		t.Errorf("rebuilt: %v, %+v", err, again)
	}
	// A part of the program writes to standard output, and still takes both.
	part, err := g.Upto(g.Nodes[0].ID, core(t))
	if err != nil || part.OutputArg != nil || part.Args() != 2 {
		t.Errorf("part: %v, %+v", err, part)
	}
	// A name given for the argument's number elsewhere does not clash.
	g = mustCompile(t, `arg(1) | match($3) | emit($2)`)
	if got := g.ArgNames(); !reflect.DeepEqual(got, []string{"", "output", "pattern"}) {
		t.Errorf("names %q", got)
	}
}

// $1, $2 and so on stand for values that the script takes as arguments.
func TestScriptArgs(t *testing.T) {
	g := mustCompile(t, `arg(1) | match($2) | sort() | skip(start_line=$4) | take($3)`)
	want := []dag.Argument{{Name: "", Kind: "path"}, {Name: "pattern", Kind: "regex"}, {Name: "count", Kind: "int", Min: 0}, {Name: "start_line", Kind: "int", Min: 1}}
	if got := g.Arguments(); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
	for _, n := range g.Nodes {
		if n.Manifest.DSLName == "take" && n.Params["count"] != (registry.ScriptArg{Index: 3}) {
			t.Errorf("take: %v", n.Params)
		}
	}
	// The graph goes to JSON and back unchanged.
	again, err := dag.Build(g.File(), core(t))
	if err != nil || shape(again.Root) != shape(g.Root) || !reflect.DeepEqual(again.Arguments(), want) {
		t.Errorf("rebuilt: %v\n%s\n%s", err, shape(again.Root), shape(g.Root))
	}

	// One argument may be used twice, and gets the stricter limit; two with
	// the same parameter name are told apart by number; a name given with
	// arg() wins.
	g = mustCompile(t, `stdin() | take($1) | skip($1) | match($2) | match($3)`)
	want = []dag.Argument{{Name: "count", Kind: "int", Min: 1}, {Name: "pattern2", Kind: "regex"}, {Name: "pattern3", Kind: "regex"}}
	if got := g.Arguments(); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
	g = mustCompile(t, "stream more = file($1)\narg(1, name=\"log\") | zip(more)")
	if got := g.ArgNames(); !reflect.DeepEqual(got, []string{"log"}) {
		t.Errorf("names %q", got)
	}

	for _, c := range []struct{ src, want string }{
		{`stdin() | take($)`, `1:16: $ must be followed by an argument's number, as in $1`},
		{`stdin() | take($0)`, `1:16: $ must be followed by an argument's number, as in $1`},
		{`stdin() | take($100)`, `1:16: $ must be followed by an argument's number, as in $1`},
		{`stdin() | take($x)`, `1:16: $ must be followed by an argument's number, as in $1`},
		{`stdin() | replace($1, "x")`, `1:19: pattern must be written in the program; it cannot be given when the script runs`},
		{`stdin() | select($1)`, `1:18: predicate must be written in the program; it cannot be given when the script runs`},
		{`exec($1)`, `1:6: command must be written in the program; it cannot be given when the script runs`},
		{`stdin() | sort(col=$1)`, `1:20: col must be written in the program; it cannot be given when the script runs`},
		{`stdin() | match($1, ignore_case=$2)`, `1:33: ignore_case must be written in the program; it cannot be given when the script runs`},
		{`stdin() | zip($1)`, `too many values for zip`},
		{`stdin() | take($2)`, `the script would take 2 arguments, but nothing uses argument 1`},
		{`stdin() | take($1) | match($1)`, `$1 is a pattern here and a whole number elsewhere`},
		{`arg(1) | take($1)`, `$1 is a whole number here and a file or folder elsewhere`},
		{`arg(1) | sort() | emit($1)`, `argument 1 is a file the program reads, so it cannot also be the file it writes`},
		{`arg(1) | sort() | emit($3)`, `the script would take 3 arguments, but nothing uses argument 2`},
		{`arg(1) | sort() | emit($2 or 5)`, `1:30: the default after "or" must be a file name in quotes`},
		{`arg(1) | sort() | emit($2 or "")`, `1:30: the default after "or" must be a file name in quotes`},
		{`arg(1) | sort() | emit($2 or "a.txt") | take($3)`, `1:41: nothing can follow emit`},
		{`stdin() | take($1 or 5) | emit($2)`, `argument 1 may be left out, so argument 2 after it needs a default too`},
		{`stdin() | emit(5)`, `stdout, a file name in quotes, or an argument such as $2`},
	} {
		_, err := Compile("t.ps", c.src, core(t))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s\n got %v\nwant %s", c.src, err, c.want)
		}
	}
}

// The workbench's form shows a script argument as $2 and sets one the same way.
func TestApplyScriptArg(t *testing.T) {
	reg := core(t)
	src := "stdin() | match(/a/) | take(3)\n"
	out, err := Apply("t.ps", src, reg, Edit{Op: "set", Node: "take", Params: map[string]any{"count": "$1"}})
	if err != nil || out != "stdin() | match(/a/) | take(count=$1)\n" {
		t.Fatalf("%v\n%s", err, out)
	}
	out, err = Apply("t.ps", out, reg, Edit{Op: "set", Node: "match", Params: map[string]any{"pattern": "$2", "ignore_case": true}})
	if err != nil || out != "stdin() | match(pattern=$2, ignore_case=true) | take(count=$1)\n" {
		t.Fatalf("%v\n%s", err, out)
	}
	if g := mustCompile(t, out); g.Args() != 2 {
		t.Errorf("%d arguments", g.Args())
	}
	// The forms a graph holds work too, and only where an argument may go.
	for _, v := range []any{registry.ScriptArg{Index: 7}, map[string]any{"arg": 7.0}} {
		if text, err := Literal(reg.LookupDSL("take").Param("count"), v); err != nil || text != "$7" {
			t.Errorf("%v: %q %v", v, text, err)
		}
		if text, err := Literal(reg.LookupDSL("sort").Param("col"), v); err == nil {
			t.Errorf("sort(col=%v) became %q", v, text)
		}
	}
	// Where a value must be fixed, $1 is just text, and the compiler says so.
	out, err = Apply("t.ps", src, reg, Edit{Op: "insert", Node: "match", To: "take", Fn: "replace", Params: map[string]any{"pattern": "$1", "replacement": "x"}})
	if err != nil || !strings.Contains(out, `replace(pattern=/$1/, replacement="x")`) {
		t.Errorf("%v\n%s", err, out)
	}
}

// "$2 or 10" gives an argument a default, and the comment that opens a
// program describes it.
func TestOptionalScriptArgs(t *testing.T) {
	g := mustCompile(t, "# Top lines.\n#   Second line.\n\n# not part of it\n@opt mode = \"none\"\n"+
		`arg(1, stdin=true) | match($2 or /a b/i) | skip($3 or 2) | take($4 or 10) | tr($5 or "x\ty", "z")`)
	want := []dag.Argument{
		{Kind: "path", Optional: true, Stdin: true},
		{Name: "pattern", Kind: "regex", Optional: true, Default: "a b"},
		{Name: "start_line", Kind: "int", Min: 1, Optional: true, Default: "2"},
		{Name: "count", Kind: "int", Min: 0, Optional: true, Default: "10"},
		{Name: "set1", Kind: "string", Optional: true, Default: "x\ty"},
	}
	if got := g.Arguments(); !reflect.DeepEqual(got, want) || g.RequiredArgs() != 0 {
		t.Errorf("got %+v", got)
	}
	if g.Description != "Top lines.\n  Second line." {
		t.Errorf("description %q", g.Description)
	}
	for _, n := range g.Nodes {
		if n.Manifest.DSLName == "match" && n.Params["ignore_case"] != true {
			t.Errorf("the i flag of a default was dropped: %v", n.Params)
		}
	}
	again, err := dag.Build(g.File(), core(t))
	if err != nil || !reflect.DeepEqual(again.Arguments(), want) || again.Description != g.Description {
		t.Errorf("rebuilt: %v", err)
	}
	// A comment on the first statement's line, or after it, is not the description.
	if g := mustCompile(t, "stdin() # here\n  | sort() # there"); g.Description != "" {
		t.Errorf("description %q", g.Description)
	}

	reg := core(t)
	for _, c := range []struct{ src, want string }{
		{`stdin() | take($1 or "x")`, `1:16: count has a default that must be an integer`},
		{`stdin() | take($1 or -1)`, `unexpected character "-"`},
		{`stdin() | take($1 or 1.5)`, `count has a default that must be an integer`},
		{`stdin() | match($1 or "x")`, `pattern has a default that must be a regex written as /.../`},
		{`stdin() | tr($1 or /x/)`, `set1 has a default that must not be a regex`},
		{`stdin() | take($1 or true)`, `the default after "or" must be a string, a regex or a number`},
		{`stdin() | take($1 or $2)`, `the default after "or" must be a string, a regex or a number`},
		{`stdin() | take($1 or 5) | skip($1 or 6)`, `$1 has the default "6" here and "5" elsewhere`},
		{`stdin() | take($1 or 5) | match($2)`, `argument 1 may be left out, so argument 2 after it needs a default too`},
		{`arg(1, stdin=true) | take($2)`, `argument 1 may be left out, so argument 2 after it needs a default too`},
		{"stream s = stdin()\narg(1, stdin=true) | zip(s)", `arg(1, stdin=true) may read standard input, which s reads already`},
		{"stream s = arg(1, stdin=true)\ns | zip(s)", `with stdin=true this stream can have one reader; it has 2`},
		{"stream s = arg(1)\narg(1, stdin=true) | zip(s)", `with stdin=true only one arg(1) can read the file`},
		{"stream s = arg(2, stdin=true)\narg(1, stdin=true) | zip(s)", `arg(1) and arg(2) cannot both have stdin=true`},
		{"stream s = file($1 or \"x\")\narg(1, stdin=true) | zip(s)", `argument 1 is standard input when left out, so it cannot also have a default`},
	} {
		_, err := Compile("t.ps", c.src, reg)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s\n got %v\nwant %s", c.src, err, c.want)
		}
	}

	// The form shows "$1 or 5" and sets it the same way.
	take := reg.LookupDSL("take").Param("count")
	if text, err := ArgText(take, registry.ScriptArg{Index: 1, Default: 5}); err != nil || text != "$1 or 5" {
		t.Errorf("%q %v", text, err)
	}
	match := reg.LookupDSL("match").Param("pattern")
	if text, err := ArgText(match, registry.ScriptArg{Index: 2, Default: "a/b"}); err != nil || text != `$2 or /a\/b/` {
		t.Errorf("%q %v", text, err)
	}
	if text, err := Literal(take, map[string]any{"arg": 3.0, "default": 7.0}); err != nil || text != "$3 or 7" {
		t.Errorf("%q %v", text, err)
	}
	out, err := Apply("t.ps", "stdin() | take(3)\n", reg, Edit{Op: "set", Node: "take", Params: map[string]any{"count": "$1 or 20"}})
	if err != nil || out != "stdin() | take(count=$1 or 20)\n" {
		t.Errorf("%v\n%s", err, out)
	}
	if g := mustCompile(t, out); g.Args() != 1 || g.RequiredArgs() != 0 {
		t.Errorf("%+v", g.Arguments())
	}
}
