package dsl

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"

	"pipesynth/internal/dag"
	"pipesynth/internal/registry"
)

// Gap is a function that a program calls but no tool provides. Everything in it
// is inferred from how the program uses the function.
type Gap struct {
	Manifest *registry.Manifest
	Comment  string // text of the first comment beside a call
	Calls    []Call
	Fields   []Field // output columns that later stages read
}

// Call is one use of a gap.
type Call struct {
	At     string         // file:line:col
	Values map[string]any // arguments as written
	From   []string       // functions that produce its input streams
}

// Field is a column of a tab-separated stream, counted from 1.
type Field struct {
	Position int    `json:"position"`
	Type     string `json:"type"` // text or number
}

// FindGaps returns the functions a program needs that the registry lacks, in
// order of first use. Apart from those, the program must be valid.
func FindGaps(file, src string, reg *registry.Registry) ([]*Gap, error) {
	errs := &errorList{file: file}
	prog := parse(src, errs)
	if len(errs.errs) > 0 {
		return nil, errs.err()
	}
	f := &gapFinder{errorList: errs, reg: reg, byName: map[string]*usage{}}
	for _, pl := range prog.pipelines {
		for i, st := range pl.stages {
			if st.call && reg.LookupDSL(st.name) == nil {
				f.record(st, i > 0)
			}
		}
	}
	if len(errs.errs) > 0 {
		return nil, errs.err()
	}

	var manifests []*registry.Manifest
	gaps := map[*registry.Manifest]*Gap{}
	for _, u := range f.usages {
		m := u.manifest()
		manifests = append(manifests, m)
		gaps[m] = &Gap{Manifest: m}
	}
	// The placeholders accept and produce any framing. The finished graph then
	// shows what surrounds each call.
	g, l := lower(prog, errs, reg.With(manifests...))
	if g == nil {
		return nil, errs.err()
	}
	f.infer(g, l, gaps)
	if len(errs.errs) > 0 {
		return nil, errs.err()
	}

	out := make([]*Gap, len(manifests))
	for i, m := range manifests {
		out[i] = gaps[m]
		u := f.usages[i]
		sort.SliceStable(out[i].Fields, func(a, b int) bool { return out[i].Fields[a].Position < out[i].Fields[b].Position })
		for _, st := range u.calls {
			if c := prog.comments[st.pos.Line]; out[i].Comment == "" {
				out[i].Comment = c
			}
		}
	}
	return out, nil
}

// usage collects every call to one unknown function.
type usage struct {
	name       string
	streams    int
	positional int
	calls      []stage
	params     []*registry.Param
	seen       map[string]int // calls that give each parameter
}

type gapFinder struct {
	*errorList
	reg    *registry.Registry
	usages []*usage
	byName map[string]*usage
}

func (f *gapFinder) record(st stage, piped bool) {
	streams := 0
	if piped {
		streams = 1
	}
	u := f.byName[st.name]
	first := u == nil
	if first {
		u = &usage{name: st.name, seen: map[string]int{}}
		f.byName[st.name] = u
		f.usages = append(f.usages, u)
	}
	u.calls = append(u.calls, st)

	positional := 0
	given := map[string]bool{}
	for _, a := range st.args {
		if a.value.kind == valStream {
			streams++
			continue
		}
		name := a.name
		if name == "" {
			positional++
			name = "arg" + strconv.Itoa(positional)
		}
		f.param(u, name, a.value)
		if a.value.ignoreCase {
			f.param(u, "ignore_case", value{pos: a.value.pos, kind: valBool, data: true})
			given["ignore_case"] = true
		}
		given[name] = true
	}
	for name := range given {
		u.seen[name]++
	}
	u.positional = max(u.positional, positional)
	if first {
		u.streams = streams
	} else if streams != u.streams {
		f.add(st.pos, "%s has %d stream(s) here but %d on line %d; a function always reads the same number",
			st.name, streams, u.streams, u.calls[0].pos.Line)
	}
}

func (f *gapFinder) param(u *usage, name string, v value) {
	typ := ""
	switch v.kind {
	case valString:
		typ = "string"
	case valRegex:
		typ = "regex"
	case valBool:
		typ = "bool"
	case valNumber:
		typ = "int"
		if n := v.data.(float64); n != math.Trunc(n) {
			typ = "number"
		}
	case valList:
		f.add(v.pos, "a list cannot be passed to a new function; use a string")
		return
	}
	for _, p := range u.params {
		if p.Name != name {
			continue
		}
		switch {
		case p.Type == typ:
		case p.Type == "int" && typ == "number":
			p.Type, p.Min = "number", nil
		case p.Type == "number" && typ == "int":
		default:
			f.add(v.pos, "%s of %s is a %s here but a %s in an earlier call", name, u.name, typ, p.Type)
		}
		return
	}
	p := &registry.Param{Name: name, Type: typ}
	if typ == "int" {
		p.Min = new(int) // zero is a plausible value; the default minimum is 1
	}
	u.params = append(u.params, p)
}

// manifest describes the function as far as its calls reveal it.
func (u *usage) manifest() *registry.Manifest {
	id := "custom." + u.name
	m := &registry.Manifest{
		ID: id, Binary: "ps_" + u.name, Package: "custom", Category: "system", Op: id, DSLName: u.name,
		Params:      []registry.Param{},
		IO:          registry.IOContract{Inputs: []registry.Input{}, Output: "raw_bytes", OutputOrder: "none"},
		Complexity:  registry.Complexity{Time: "O(N)", Memory: "O(1)", SpawnCost: 2},
		OKExitCodes: []int{0},
		Argv:        []registry.Arg{},
	}
	for i := 0; i < u.streams; i++ {
		in := registry.Input{Name: "stream", Mode: "stdin", Delimiter: "raw_bytes"}
		if i > 0 {
			in.Name, in.Mode = fmt.Sprintf("stream%d", i+1), "stream_arg"
		}
		m.IO.Inputs = append(m.IO.Inputs, in)
	}
	// Positional values fill parameters in order, so those must come first.
	isPositional := func(p *registry.Param) bool {
		n, err := strconv.Atoi(strings.TrimPrefix(p.Name, "arg"))
		return err == nil && p.Name == "arg"+strconv.Itoa(n) && n >= 1 && n <= u.positional
	}
	for i := 1; i <= u.positional; i++ {
		for _, p := range u.params {
			if p.Name == "arg"+strconv.Itoa(i) {
				m.Params = append(m.Params, *p)
			}
		}
	}
	for _, p := range u.params {
		if !isPositional(p) {
			m.Params = append(m.Params, *p)
		}
	}
	for i := range m.Params {
		p := &m.Params[i]
		flag := "--" + p.Name
		switch {
		case p.Type == "bool":
			p.Default = false
			m.Argv = append(m.Argv, registry.Arg{If: p.Name, Args: []string{flag}})
		case u.seen[p.Name] == len(u.calls):
			p.Required = true
			m.Argv = append(m.Argv, registry.Arg{Text: flag + "={{" + p.Name + "}}"})
		default:
			m.Argv = append(m.Argv, registry.Arg{If: p.Name, Args: []string{flag + "={{" + p.Name + "}}"}})
		}
	}
	if u.streams > 1 {
		m.Argv = append(m.Argv, registry.Arg{Text: "--"})
		for _, in := range m.IO.Inputs[1:] {
			m.Argv = append(m.Argv, registry.Arg{Text: "{{in:" + in.Name + "}}"})
		}
	}
	return m
}

type edge struct {
	to    *dag.Node
	input int
}

// infer replaces the placeholder framing with what the neighbours need.
func (f *gapFinder) infer(g *dag.Graph, l *lowerer, gaps map[*registry.Manifest]*Gap) {
	consumers := map[*dag.Node][]edge{}
	for _, n := range g.Nodes {
		for i, in := range n.Inputs {
			consumers[in] = append(consumers[in], edge{n, i})
		}
	}

	// Outputs first: they depend only on stages whose contract is known.
	outputs := map[*registry.Manifest][]string{}
	for _, n := range g.Nodes {
		if gap := gaps[n.Manifest]; gap != nil {
			outputs[n.Manifest] = append(outputs[n.Manifest], wanted(n, consumers, gaps)...)
			gap.Fields = addFields(gap.Fields, fieldsRead(n, consumers))
		}
	}
	for _, n := range g.Nodes {
		if gap := gaps[n.Manifest]; gap != nil && n.Manifest.IO.Output == "raw_bytes" {
			d, ok := merge(outputs[n.Manifest])
			if !ok {
				f.add(l.pos[n.ID], "%s must produce both NUL-separated and line output for the stages that read it; use two functions", n.Manifest.DSLName)
			}
			if len(gap.Fields) > 0 && d == "newline" {
				d = "tab"
			}
			n.Manifest.IO.Output = d
		}
	}

	inputs := map[*registry.Manifest][][]string{}
	for _, n := range g.Nodes {
		gap := gaps[n.Manifest]
		if gap == nil {
			continue
		}
		call := Call{At: f.file + ":" + l.pos[n.ID].String(), Values: n.Params}
		if inputs[n.Manifest] == nil {
			inputs[n.Manifest] = make([][]string, len(n.Inputs))
		}
		for i, in := range n.Inputs {
			call.From = append(call.From, in.Manifest.DSLName)
			inputs[n.Manifest][i] = append(inputs[n.Manifest][i], produced(in, gaps))
			d, ok := merge(inputs[n.Manifest][i])
			if !ok {
				f.add(l.pos[n.ID], "%s reads NUL-separated input in one call and lines in another; use two functions", n.Manifest.DSLName)
			}
			n.Manifest.IO.Inputs[i].Delimiter = d
		}
		gap.Calls = append(gap.Calls, call)
	}
}

// merge combines the framings seen on one stream. Newline and tab streams are
// both line-framed, so they can be mixed; NUL cannot be mixed with either.
func merge(delimiters []string) (string, bool) {
	has := func(d string) bool { return slices.Contains(delimiters, d) }
	switch {
	case has("null"):
		return "null", !has("newline") && !has("tab")
	case has("tab"):
		return "tab", true
	}
	return "newline", true
}

// wanted lists the framings that the readers of n ask for.
func wanted(n *dag.Node, consumers map[*dag.Node][]edge, gaps map[*registry.Manifest]*Gap) []string {
	var all []string
	for _, e := range consumers[n] {
		switch d := e.to.Manifest.IO.Inputs[e.input].Delimiter; {
		case gaps[e.to.Manifest] != nil:
		case d != "raw_bytes":
			all = append(all, d)
		case e.to.Manifest.IO.Output == "from_input":
			all = append(all, wanted(e.to, consumers, gaps)...)
		}
	}
	return all
}

// produced returns the framing of n's output.
func produced(n *dag.Node, gaps map[*registry.Manifest]*Gap) string {
	switch {
	case gaps[n.Manifest] != nil:
		return n.Manifest.IO.Output
	case n.Manifest.IO.Output == "from_input":
		return produced(n.Inputs[0], gaps)
	}
	return n.Out.Delimiter
}

// fieldsRead lists the columns of n's output that later stages use, looking
// through stages that pass rows on unchanged.
func fieldsRead(n *dag.Node, consumers map[*dag.Node][]edge) []Field {
	var fields []Field
	for _, e := range consumers[n] {
		m, params := e.to.Manifest, e.to.Params
		if d, ok := params["delimiter"].(string); !ok || d == "\t" {
			for _, p := range m.Params {
				if len(m.IO.Inputs) > 1 && m.IO.Inputs[e.input].Order != "param:"+p.Name {
					continue // belongs to the other stream
				}
				typ := "text"
				if p.Numeric || params["numeric"] == true {
					typ = "number"
				}
				switch v := params[p.Name].(type) {
				case int:
					if p.Type == "column" {
						fields = addFields(fields, []Field{{v, typ}})
					}
				case string:
					if p.Type == "columns" || p.Type == "column_list" {
						for _, c := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == '-' }) {
							if pos, err := strconv.Atoi(c); err == nil { // a range adds its two ends
								fields = addFields(fields, []Field{{pos, typ}})
							}
						}
					}
				}
			}
		}
		if o := m.IO.OutputOrder; e.input == 0 && (o == "preserve" || o == "sort_params") {
			fields = addFields(fields, fieldsRead(e.to, consumers))
		}
	}
	return fields
}

func addFields(fields, more []Field) []Field {
	for _, f := range more {
		i := slices.IndexFunc(fields, func(x Field) bool { return x.Position == f.Position })
		if i < 0 {
			fields = append(fields, f)
		} else if f.Type == "number" {
			fields[i].Type = "number"
		}
	}
	return fields
}
