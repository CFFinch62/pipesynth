package dsl

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"pipesynth/internal/dag"
	"pipesynth/internal/registry"
)

// Error is a problem at a source position.
type Error struct {
	File string
	Pos  Pos
	Msg  string
}

func (e *Error) Error() string { return fmt.Sprintf("%s:%s: %s", e.File, e.Pos, e.Msg) }

func (p Pos) String() string { return fmt.Sprintf("%d:%d", p.Line, p.Col) }

type errorList struct {
	file string
	errs []*Error
}

func (l *errorList) add(pos Pos, format string, a ...any) {
	l.errs = append(l.errs, &Error{l.file, pos, fmt.Sprintf(format, a...)})
}

// err joins the errors in source order.
func (l *errorList) err() error {
	sort.SliceStable(l.errs, func(i, j int) bool {
		a, b := l.errs[i].Pos, l.errs[j].Pos
		return a.Line < b.Line || a.Line == b.Line && a.Col < b.Col
	})
	joined := make([]error, len(l.errs))
	for i, e := range l.errs {
		joined[i] = e
	}
	return errors.Join(joined...)
}

// Compile parses and validates a program. file is used in messages and to name
// the pipeline. Every error in the result is an *Error.
func Compile(file, src string, reg *registry.Registry) (*dag.Graph, error) {
	g, _, err := CompileWithPositions(file, src, reg)
	return g, err
}

// CompileWithPositions is Compile that also gives the position of the call
// that made each node. Nodes the compiler inserted, such as framing
// conversions, have no position.
func CompileWithPositions(file, src string, reg *registry.Registry) (*dag.Graph, map[string]Pos, error) {
	errs := &errorList{file: file}
	prog := parse(src, errs)
	if len(errs.errs) > 0 { // later checks would only repeat what is wrong
		return nil, nil, errs.err()
	}
	g, l := lower(prog, errs, reg)
	if g == nil {
		return nil, nil, errs.err()
	}
	pos := map[string]Pos{}
	for _, n := range g.Nodes {
		if p, ok := l.pos[n.ID]; ok && p != (Pos{}) {
			pos[n.ID] = p
		}
	}
	return g, pos, nil
}

// lower translates and validates a program, returning a nil graph on errors.
func lower(prog *program, errs *errorList, reg *registry.Registry) (*dag.Graph, *lowerer) {
	l := &lowerer{reg: reg, errorList: errs, pos: map[string]Pos{}, declared: map[string]*declaration{}, streams: map[string]*stream{}}
	f := l.program(prog)
	f.Name, f.Description = pipelineName(errs.file), description(prog)
	if len(errs.errs) > 0 {
		return nil, l
	}
	g, err := dag.Build(f, reg)
	if err != nil {
		l.locate(err)
		return nil, l
	}
	return g, l
}

// description is the comment that opens a program, before its first
// statement: what the compiled script prints for --help.
func description(prog *program) string {
	first := 0
	for _, o := range prog.opts {
		if first == 0 || o.pos.Line < first {
			first = o.pos.Line
		}
	}
	for _, pl := range prog.pipelines {
		if first == 0 || pl.start.Line < first {
			first = pl.start.Line
		}
	}
	var lines []string
	for line := 1; line < first; line++ {
		c, ok := prog.indented[line]
		if ok {
			lines = append(lines, c)
		} else if len(lines) > 0 {
			break
		}
	}
	return strings.Join(lines, "\n")
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)

func pipelineName(file string) string {
	base := filepath.Base(file)
	base = strings.TrimSuffix(base, filepath.Ext(base))
	if name := strings.TrimLeft(unsafeName.ReplaceAllString(base, "_"), ".-"); name != "" {
		return name
	}
	return "pipeline"
}

// lowerer turns the syntax tree into graph nodes.
type lowerer struct {
	*errorList
	reg      *registry.Registry
	nodes    []dag.FileNode
	pos      map[string]Pos          // by node id; also the set of ids in use
	declared map[string]*declaration // every stream in the program
	streams  map[string]*stream      // those defined so far
}

type declaration struct {
	pos  Pos // of the first definition
	used bool
}

type stream struct {
	node string // "" if the definition had an error
}

func (l *lowerer) program(prog *program) dag.File {
	// The last node of a stream is named after it, so generated ids must not
	// take a name that is defined further down.
	for _, pl := range prog.pipelines {
		if pl.stream != "" && l.declared[pl.stream] == nil {
			l.pos[pl.stream] = pl.pos
			l.declared[pl.stream] = &declaration{pos: pl.pos}
		}
	}

	f := dag.File{Mode: l.options(prog.opts)}
	var output *pipeline
	for _, pl := range prog.pipelines {
		if pl.stream == "" {
			if output != nil {
				l.add(pl.pos, "only one pipeline can produce the output, and line %d already does; name this one with stream, or save a copy with tee", output.pos.Line)
				continue
			}
			output = pl
			f.Root = l.pipeline(pl)
			if pl.sink != nil {
				f.Output = pl.sink.path
				if pl.sink.arg != nil {
					f.OutputArg = pl.sink.arg.JSON()
				}
			}
			continue
		}
		if l.streams[pl.stream] != nil {
			l.add(pl.pos, "stream %s is already defined on line %d", pl.stream, l.declared[pl.stream].pos.Line)
			continue
		}
		node := l.pipeline(pl) // first, so that a stream cannot refer to itself
		l.streams[pl.stream] = &stream{node: node}
	}
	if output == nil {
		l.add(Pos{1, 1}, "the program has no output; end it with a pipeline such as: name | emit(stdout)")
	} else {
		for name, d := range l.declared {
			if !d.used {
				l.add(d.pos, "stream %s is never used", name)
			}
		}
	}
	f.Nodes = l.nodes
	return f
}

// options checks the @opt directives and returns the mode, if one is set.
func (l *lowerer) options(opts []option) (mode string) {
	allowed := map[string][]string{"mode": dag.Modes, "locale": {"C"}}
	seen := map[string]bool{}
	for _, o := range opts {
		values := allowed[o.name]
		ok := false
		for _, v := range values {
			ok = ok || o.value.kind == valString && o.value.data == v
		}
		switch {
		case values == nil:
			l.add(o.pos, "unknown option %s; the options are locale and mode", o.name)
		case seen[o.name]:
			l.add(o.pos, "option %s is set twice", o.name)
		case !ok:
			l.add(o.value.pos, `option %s must be "%s"`, o.name, strings.Join(values, `" or "`))
		case o.name == "mode":
			mode = o.value.data.(string)
		}
		seen[o.name] = true
	}
	return mode
}

// pipeline adds a pipeline's nodes and returns the id of the last one, or ""
// after an error.
func (l *lowerer) pipeline(pl *pipeline) string {
	piped, ok := "", true
	for i, st := range pl.stages {
		if !st.call {
			piped, ok = l.use(st.name, st.pos)
			continue
		}
		id := pl.stream
		if i < len(pl.stages)-1 || id == "" {
			id = l.newID(pl.stream, st.name)
		}
		// Keep checking later stages after an error; none of it is compiled.
		stageOK := l.call(st, id, piped, i > 0)
		ok = ok && stageOK
		piped = id
	}
	if !ok {
		return ""
	}
	return piped
}

func (l *lowerer) newID(stream, name string) string {
	base := name
	if stream != "" {
		base = stream + "_" + name
	}
	id := base
	for n := 2; ; n++ {
		if _, taken := l.pos[id]; !taken {
			l.pos[id] = Pos{}
			return id
		}
		id = fmt.Sprintf("%s_%d", base, n)
	}
}

// use resolves a stream name to a node. A stream whose own definition failed
// has been reported already.
func (l *lowerer) use(name string, pos Pos) (string, bool) {
	d, s := l.declared[name], l.streams[name]
	if d != nil {
		d.used = true
	}
	if s == nil {
		if d != nil {
			l.add(pos, "stream %s is not defined yet; its definition is on line %d", name, d.pos.Line)
		} else if l.reg.LookupDSL(name) != nil {
			l.add(pos, "unknown stream %s; to call the function, write %s(...)", name, name)
		} else {
			l.add(pos, "unknown stream %s", name)
		}
		return "", false
	}
	return s.node, s.node != ""
}

func (l *lowerer) call(st stage, id, pipedID string, piped bool) bool {
	before := len(l.errs)
	ok := true
	m := l.reg.LookupDSL(st.name)
	node := dag.FileNode{ID: id, Params: map[string]any{}}
	if piped {
		node.Inputs = append(node.Inputs, pipedID)
	}

	set := func(p *registry.Param, v value, pos Pos) {
		if _, dup := node.Params[p.Name]; dup {
			l.add(pos, "%s is given twice", p.Name)
			return
		}
		if msg := checkValue(p, v); msg != "" {
			l.add(v.pos, "%s %s", p.Name, msg)
		}
		node.Params[p.Name] = v.data
	}
	positional, named := 0, false
	for _, a := range st.args {
		if a.value.kind == valStream {
			in, found := l.use(a.value.data.(string), a.pos)
			ok = ok && found
			node.Inputs = append(node.Inputs, in)
			continue
		}
		if m == nil {
			continue // only resolve streams, so they count as used
		}
		var p *registry.Param
		if a.name != "" {
			named = true
			if p = m.Param(a.name); p == nil {
				l.add(a.pos, "%s has no parameter %s%s", st.name, a.name, paramHint(m))
				continue
			}
		} else {
			if named {
				l.add(a.pos, "put positional values before named ones")
				continue
			}
			if positional >= len(m.Params) {
				l.add(a.pos, "too many values for %s%s", st.name, paramHint(m))
				continue
			}
			p = &m.Params[positional]
			positional++
		}
		set(p, a.value, a.pos)
		if a.value.ignoreCase {
			if flag := m.Param("ignore_case"); flag != nil {
				set(flag, value{pos: a.value.pos, kind: valBool, data: true}, a.value.pos)
			} else {
				l.add(a.value.pos, "%s does not support the i flag", st.name)
			}
		}
	}

	if m == nil {
		if s := Suggest(st.name, l.reg); s != "" {
			l.add(st.pos, "unknown function %s; did you mean %s?", st.name, s)
		} else {
			l.add(st.pos, "unknown function %s; list functions with pipesynth ops, or write this one with pipesynth gaps", st.name)
		}
		return false
	}
	node.Op = m.Op
	if msg := arityError(m, len(node.Inputs), piped); msg != "" {
		l.add(st.pos, "%s %s", st.name, msg)
	}
	l.pos[id] = st.pos
	l.nodes = append(l.nodes, node)
	return ok && len(l.errs) == before
}

// checkValue returns what is wrong with a value, or "".
func checkValue(p *registry.Param, v value) string {
	if v.kind == valArg {
		if v.def != nil && p.TakesScriptArg() && (p.Type == "regex") != (v.def.kind == valRegex) {
			if p.Type == "regex" {
				return "has a default that must be a regex written as /.../"
			}
			return "has a default that must not be a regex"
		}
		if _, err := p.Parse(v.data); err != nil {
			return err.Error()
		}
		return ""
	}
	if p.Type == "regex" && v.kind != valRegex {
		return "must be a regex written as /.../"
	}
	if p.Type != "regex" && v.kind == valRegex {
		return "must not be a regex"
	}
	if _, err := p.Parse(v.data); err != nil {
		return err.Error()
	}
	return ""
}

func arityError(m *registry.Manifest, got int, piped bool) string {
	want := len(m.IO.Inputs)
	switch {
	case got == want:
		return ""
	case want == 0 && piped:
		return "starts a pipeline, so nothing can be piped into it"
	case want == 0:
		return "does not read other streams"
	case want == 1 && got == 0:
		return "needs a stream piped into it"
	case want == 1:
		return "reads only one stream"
	}
	return fmt.Sprintf("needs %d streams but has %d; for example left | %s(right) or %s(left, right)", want, got, m.DSLName, m.DSLName)
}

func paramHint(m *registry.Manifest) string {
	if len(m.Params) == 0 {
		return "; it takes none"
	}
	names := make([]string, len(m.Params))
	for i, p := range m.Params {
		names[i] = p.Name
	}
	return "; it takes " + strings.Join(names, ", ")
}

// locate adds graph errors at the position of the call they concern.
func (l *lowerer) locate(err error) {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, e := range joined.Unwrap() {
			l.locate(e)
		}
		return
	}
	var ne *dag.NodeError
	if errors.As(err, &ne) {
		for _, msg := range strings.Split(ne.Err.Error(), "\n") { // one line per problem
			l.add(l.pos[ne.ID], "%s", msg)
		}
		return
	}
	l.add(Pos{1, 1}, "%v", err)
}
