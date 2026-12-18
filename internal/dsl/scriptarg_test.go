package dsl

import (
	"reflect"
	"strings"
	"testing"

	"pipesynth/internal/dag"
	"pipesynth/internal/registry"
)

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
