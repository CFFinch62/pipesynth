package dag

import (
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
		"null into lines":  {`{"id":"d","op":"WalkDirectory","params":{"root":"."}},{"id":"r","op":"Sort","inputs":["d"]}`, `null-delimited`},
		"lines into null":  {a + `,{"id":"r","op":"HashFiles","inputs":["a"]}`, `needs null`},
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
