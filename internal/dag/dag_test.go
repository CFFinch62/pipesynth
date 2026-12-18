package dag

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"pipesynth/internal/registry"
)

func build(t *testing.T, nodes string) (*Graph, error) {
	t.Helper()
	reg, err := registry.Core()
	if err != nil {
		t.Fatal(err)
	}
	return Parse([]byte(`{"name":"t","root":"r","nodes":[`+nodes+`]}`), reg)
}

const (
	a = `{"id":"a","op":"SourceFile","params":{"path":"a"}}`
	b = `{"id":"b","op":"SourceFile","params":{"path":"b","sorted":true}}`
)

func TestBuildErrors(t *testing.T) {
	for name, c := range map[string]struct{ nodes, want string }{
		"unknown op":       {`{"id":"r","op":"Nope"}`, `unknown operator "Nope"`},
		"unknown input":    {`{"id":"r","op":"CountRecords","inputs":["x"]}`, `unknown input "x"`},
		"missing input":    {`{"id":"r","op":"CountRecords"}`, `takes 1 input(s), got 0`},
		"duplicate id":     {a + `,{"id":"r","op":"CountRecords","inputs":["a"]},` + a, `duplicate id`},
		"missing root":     {a, `root "r" is not a node`},
		"missing param":    {a + `,{"id":"r","op":"FilterMatch","inputs":["a"]}`, `missing parameter "pattern"`},
		"unknown param":    {a + `,{"id":"r","op":"Sort","inputs":["a"],"params":{"flags":"nr"}}`, `has no parameter "flags"`},
		"bad param":        {a + `,{"id":"r","op":"Sort","inputs":["a"],"params":{"col":"1"}}`, `must be an integer`},
		"bad id":           {a + `,{"id":"r","op":"Sort","inputs":["a"]},{"id":"x\ny","op":"SourceStdin"}`, `must use only`},
		"unused node":      {a + `,` + b + `,{"id":"r","op":"Sort","inputs":["a"]}`, `node b: output is never used`},
		"cycle":            {`{"id":"r","op":"Sort","inputs":["x"]},{"id":"x","op":"Sort","inputs":["r"]}`, `cycle: r <- x <- r`},
		"detached cycle":   {a + `,{"id":"r","op":"Sort","inputs":["a"]},{"id":"x","op":"Sort","inputs":["x"]}`, `cycle: x <- x`},
		"unsorted set op":  {a + `,` + b + `,{"id":"r","op":"SetIntersect","inputs":["a","b"]}`, `input a must be sorted by whole line`},
		"ungrouped count":  {a + `,{"id":"r","op":"CountAdjacent","inputs":["a"]}`, `must be sorted first`},
		"wrong sort key":   {b + `,{"id":"s","op":"Sort","inputs":["b"],"params":{"col":2}},{"id":"r","op":"RepeatedByKey","inputs":["s"]}`, `must be sorted by column 1, but is sorted by column 2`},
		"numeric join key": {b + `,{"id":"s","op":"Sort","inputs":["b"],"params":{"col":1,"numeric":true}},{"id":"r","op":"RepeatedByKey","inputs":["s"]}`, `numeric`},
		"order lost":       {b + `,{"id":"e","op":"ExtractMatches","inputs":["b"],"params":{"pattern":"x"}},{"id":"r","op":"CountAdjacent","inputs":["e"]}`, `must be sorted first`},
		"two stdins":       {`{"id":"x","op":"SourceStdin"},{"id":"y","op":"SourceStdin"},{"id":"r","op":"ZipStreams","inputs":["x","y"]}`, `node y: standard input is already read by x`},
		"unknown field":    {`{"id":"r","op":"SourceStdin","input":[]}`, `unknown field`},
	} {
		_, err := build(t, c.nodes)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", name, err, c.want)
		}
	}
}

// The optimizer takes graphs apart and rebuilds them, so nothing may be lost.
func TestFileRoundTrip(t *testing.T) {
	reg, err := registry.Core()
	if err != nil {
		t.Fatal(err)
	}
	g, err := Parse([]byte(`{"name":"t","root":"r","output":"-o","mode":"smallest","nodes":[
		{"id":"d","op":"WalkDirectory","params":{"root":"-x"}},
		{"id":"p","op":"ParallelMap","inputs":["d"],"params":{"command":["a","-b"],"workers":3}},
		{"id":"s","op":"Sort","inputs":["p"],"params":{"col":2,"desc":true}},
		{"id":"z","op":"ZipStreams","inputs":["s","d"]},
		{"id":"r","op":"HashFiles","inputs":["z"]}]}`), reg)
	if err != nil {
		t.Fatal(err)
	}
	again, err := Build(g.File(), reg)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(g.File(), again.File()) || len(g.Nodes) != 7 || again.Output != "./-o" || again.Mode != "smallest" {
		t.Errorf("graph changed\n%+v\n%+v", g.File(), again.File())
	}
	for i, n := range g.Nodes {
		if m := again.Nodes[i]; n.Out != m.Out || n.Consumers != m.Consumers || !reflect.DeepEqual(n.Params, m.Params) {
			t.Errorf("node %s changed: %+v %+v", n.ID, n, m)
		}
	}
}

func TestUpto(t *testing.T) {
	reg, err := registry.Core()
	if err != nil {
		t.Fatal(err)
	}
	const dir = `{"id":"d","op":"WalkDirectory","params":{"root":"."}}`
	g, err := Parse([]byte(`{"name":"t","root":"r","output":"out.txt","nodes":[`+dir+`,`+a+`,
		{"id":"h","op":"HashFiles","inputs":["d"]},
		{"id":"s","op":"Sort","inputs":["a"]},
		{"id":"r","op":"ZipStreams","inputs":["h","s"]}]}`), reg)
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"r": "d h a s r", "h": "d h", "s": "a s", "d": "d"} {
		cut, err := g.Upto(id, reg)
		if err != nil {
			t.Errorf("%s: %v", id, err)
			continue
		}
		var got []string
		for _, n := range cut.Nodes {
			got = append(got, n.ID)
		}
		if s := strings.Join(got, " "); s != want || cut.Root.ID != id || cut.Output != "" {
			t.Errorf("%s: got %s, root %s, output %q; want %s", id, s, cut.Root.ID, cut.Output, want)
		}
	}
	if _, err := g.Upto("nope", reg); err == nil {
		t.Error("unknown id accepted")
	}
}

func TestFramingIsConverted(t *testing.T) {
	const dir = `{"id":"d","op":"WalkDirectory","params":{"root":"."}}`
	for _, c := range []struct{ nodes, want string }{
		{dir + `,{"id":"r","op":"Sort","inputs":["d"]}`, "d:1 d_lines:1 r:0"},
		{a + `,{"id":"r","op":"HashFiles","inputs":["a"]}`, "a:1 a_nul:1 r:0"},
		{dir + `,{"id":"r","op":"HashFiles","inputs":["d"]}`, "d:1 r:0"},
		{dir + `,{"id":"r","op":"CountBytes","inputs":["d"]}`, "d:1 r:0"},
		// Two readers share one conversion, and an id already in use is avoided.
		{dir + `,{"id":"d_lines","op":"Sort","inputs":["d"]},{"id":"r","op":"ZipStreams","inputs":["d_lines","d"]}`, "d:1 d_lines_2:2 d_lines:1 r:0"},
		{dir + `,{"id":"h","op":"HashFiles","inputs":["d"]},{"id":"r","op":"ZipStreams","inputs":["h","d"]}`, "d:2 h:1 d_lines:1 r:0"},
		{dir + `,{"id":"r","op":"ZipStreams","inputs":["d","d"]}`, "d:1 d_lines:2 r:0"},
	} {
		g, err := build(t, c.nodes)
		if err != nil {
			t.Error(err)
			continue
		}
		var got []string
		for _, n := range g.Nodes {
			got = append(got, fmt.Sprintf("%s:%d", n.ID, n.Consumers))
		}
		if s := strings.Join(got, " "); s != c.want {
			t.Errorf("%s\n got %s\nwant %s", c.nodes, s, c.want)
		}
	}
}

func TestBuildOrdersNodesAndTracksSort(t *testing.T) {
	g, err := build(t, `{"id":"r","op":"CountAdjacent","inputs":["f"]},
		{"id":"f","op":"FilterMatch","inputs":["s"],"params":{"pattern":"x"}},
		{"id":"s","op":"Sort","inputs":["a"],"params":{"col":2,"desc":true}},`+a)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, n := range g.Nodes {
		ids = append(ids, n.ID)
	}
	if got := strings.Join(ids, " "); got != "a s f r" {
		t.Errorf("order %q", got)
	}
	if got := g.Nodes[2].Out.Order.String(); got != "sorted by column 2, descending" {
		t.Errorf("filter output is %s", got)
	}
}

func TestArgs(t *testing.T) {
	reg, err := registry.Core()
	if err != nil {
		t.Fatal(err)
	}
	arg := func(id string, i int) string {
		return fmt.Sprintf(`{"id":%q,"op":"SourceArg","params":{"index":%d}}`, id, i)
	}
	g, err := build(t, arg("x", 2)+`,`+arg("y", 1)+`,`+arg("again", 2)+`,
		{"id":"z","op":"ZipStreams","inputs":["x","again"]},{"id":"r","op":"ZipStreams","inputs":["z","y"]}`)
	if err != nil || g.Args() != 2 {
		t.Fatalf("%v, %d arguments", err, g.Args())
	}
	// A part still takes every argument of the whole, as does a rebuilt graph.
	cut, err := g.Upto("x", reg)
	if err != nil || cut.Args() != 2 || len(cut.Nodes) != 1 {
		t.Errorf("part: %v, %+v", err, cut)
	}
	if again, err := Build(cut.File(), reg); err != nil || again.Args() != 2 {
		t.Errorf("rebuilt part: %v", err)
	}
	if g, err := build(t, a+`,{"id":"r","op":"Sort","inputs":["a"]}`); err != nil || g.Args() != 0 {
		t.Errorf("no arguments: %v", err)
	}

	// An argument that nothing reads would have to be given all the same.
	_, err = build(t, arg("x", 3)+`,`+arg("y", 1)+`,{"id":"r","op":"ZipStreams","inputs":["x","y"]}`)
	if err == nil || !strings.Contains(err.Error(), "3 arguments, but nothing uses argument 2") {
		t.Errorf("gap: %v", err)
	}
	// Names: one per argument, given at any of its uses.
	named := func(id string, i int, name string) string {
		return fmt.Sprintf(`{"id":%q,"op":"SourceArg","params":{"index":%d,"name":%q}}`, id, i, name)
	}
	const zip = `,{"id":"r","op":"ZipStreams","inputs":["x","y"]}`
	g, err = build(t, arg("x", 1)+`,`+named("y", 1, "log")+zip)
	if err != nil || !reflect.DeepEqual(g.ArgNames(), []string{"log"}) {
		t.Errorf("names: %v %q", err, g.ArgNames())
	}
	if cut, err := g.Upto("x", reg); err != nil || !reflect.DeepEqual(cut.ArgNames(), []string{"log"}) {
		t.Errorf("names of a part: %v", err)
	}
	for nodes, want := range map[string]string{
		named("x", 1, "a") + `,` + named("y", 1, "b") + zip:  `argument 1 is called "b" here and "a" elsewhere`,
		named("x", 1, "a") + `,` + named("y", 2, "a") + zip:  `arguments 1 and 2 are both called "a"`,
		named("x", 1, "2x") + `,` + named("y", 2, "a") + zip: `the name "2x" must be`,
	} {
		if _, err := build(t, nodes); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
	if _, err := build(t, arg("r", 0)); err == nil || !strings.Contains(err.Error(), "at least 1") {
		t.Errorf("arg(0): %v", err)
	}
}
