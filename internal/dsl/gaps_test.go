package dsl

import (
	"fmt"
	"strings"
	"testing"
)

// summary renders a gap as: name(params) inputs -> output {fields}
func summary(g *Gap) string {
	m := g.Manifest
	var params, inputs, fields []string
	for _, p := range m.Params {
		opt := "?"
		if p.Required {
			opt = ""
		}
		params = append(params, p.Name+opt+":"+p.Type)
	}
	for _, in := range m.IO.Inputs {
		inputs = append(inputs, in.Mode+" "+in.Delimiter)
	}
	for _, f := range g.Fields {
		fields = append(fields, fmt.Sprintf("%d:%s", f.Position, f.Type))
	}
	return fmt.Sprintf("%s(%s) %s -> %s {%s}", m.DSLName, strings.Join(params, ", "), strings.Join(inputs, ", "), m.IO.Output, strings.Join(fields, ", "))
}

func TestFindGaps(t *testing.T) {
	for _, c := range []struct{ src, want string }{
		{`stdin() | sort()`, ``},
		{`stdin() | foo()`, `foo() stdin newline -> newline {}`},
		{`foo(1) | sort()`, `foo(arg1:int)  -> tab {}`},
		{`stdin() | foo(2.5, "x", on=true, re=/a/i)`, `foo(arg1:number, arg2:string, on?:bool, re:regex, ignore_case?:bool) stdin newline -> newline {}`},
		// Framing comes from both neighbours, even through tee.
		{`dir(".") | foo() | sha256()`, `foo() stdin null -> null {}`},
		{`dir(".") | foo() | tee("t") | sha256()`, `foo() stdin null -> null {}`},
		{`dir(".") | tee("t") | foo() | bar()`, "foo() stdin null -> newline {}\nbar() stdin newline -> newline {}"},
		{`stdin() | cut("1") | foo()`, `foo() stdin tab -> newline {}`},
		// When both framings meet, lines win and the compiler converts.
		{"stream a = dir(\".\") | foo()\na | foo()", `foo() stdin newline -> newline {}`},
		{"stream a = stdin() | foo()\nstream b = a | sha256()\nfilter_by_set(a, b)", `foo() stdin newline -> newline {}`},
		// Columns that later stages read, through stages that keep rows intact.
		{`stdin() | foo() | match(/x/) | sort(col=3, numeric=true) | cut("1,4-")`, `foo() stdin newline -> tab {1:text, 3:number, 4:text}`},
		{`stdin() | foo() | group_sum("1,2", 5)`, `foo() stdin newline -> tab {1:text, 2:text, 5:number}`},
		{`stdin() | foo() | cut("2", delimiter=":")`, `foo() stdin newline -> tab {}`},
		// Several inputs, with each join column on its own side.
		{"stream a = stdin()\nstream b = foo(a) | sort(col=1)\nstream c = bar(a) | sort(col=2)\njoin(b, c, right_col=2)",
			"foo() stdin newline -> tab {1:text}\nbar() stdin newline -> tab {2:text}"},
		{"stream b = file(\"b\")\nstdin() | foo(b, 3)", `foo(arg1:int) stdin newline, stream_arg newline -> newline {}`},
		// Several calls are merged: types widen, and parameters not always given are optional.
		{"stream a = stdin() | foo(1)\na | foo(2.5, x=\"q\")", `foo(arg1:number, x?:string) stdin newline -> newline {}`},
		{"stream a = stdin() | foo(x=1)\na | foo(3, x=1)", `foo(arg1?:int, x:int) stdin newline -> newline {}`},
	} {
		gaps, err := FindGaps("t.ps", c.src, core(t))
		if err != nil {
			t.Errorf("%q: %v", c.src, err)
			continue
		}
		var got []string
		for _, g := range gaps {
			got = append(got, summary(g))
		}
		if s := strings.Join(got, "\n"); s != c.want {
			t.Errorf("%q\n got %s\nwant %s", c.src, s, c.want)
		}
	}
}

func TestGapDetails(t *testing.T) {
	gaps, err := FindGaps("t.ps", "# not this\nstdin()\n  | foo(1)\n  | foo(2) ## Say what it does. \n", core(t))
	if err != nil || len(gaps) != 1 {
		t.Fatal(gaps, err)
	}
	g := gaps[0]
	if g.Comment != "Say what it does." || len(g.Calls) != 2 || g.Calls[1].At != "t.ps:4:5" || g.Calls[1].Values["arg1"] != 2 || g.Calls[1].From[0] != "foo" {
		t.Errorf("%+v", g)
	}
}

func TestFindGapsErrors(t *testing.T) {
	for _, c := range []struct{ src, want string }{
		{`stdin() | foo(`, `1:15: expected a value`},
		{`stdin() | foo() | sort(x=1)`, `1:24: sort has no parameter x`},
		{`stdin() | foo(["a"])`, `1:15: a list cannot be passed to a new function`},
		{"stream a = stdin() | foo(1)\na | foo(\"x\")", `2:9: arg1 of foo is a string here but a int in an earlier call`},
		{"stream a = stdin() | foo()\nfoo(a, a)", `2:1: foo has 2 stream(s) here but 1 on line 1`},
		{`stdin() | foo() | uniq()`, `1:19: input foo must be sorted first`},
	} {
		_, err := FindGaps("t.ps", c.src, core(t))
		if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "\n") {
			t.Errorf("%q\n got %v\nwant %s", c.src, err, c.want)
		}
	}
}

func TestSuggest(t *testing.T) {
	for name, want := range map[string]string{
		"srot": "sort", "group_summ": "group_sum", "filterbyset": "filter_by_set", "HashFiles": "sha256",
		"t": "", "foo": "", "shout": "", "sessionize": "",
	} {
		if got := Suggest(name, core(t)); got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
}
