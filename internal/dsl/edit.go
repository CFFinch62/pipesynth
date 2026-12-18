package dsl

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"pipesynth/internal/dag"
	"pipesynth/internal/registry"
)

// Edit is one change to a program, made by Apply.
type Edit struct {
	// Op is "set" to replace a stage's arguments, "insert" to add a stage on
	// the pipe from Node to To, or "delete" to remove a stage.
	Op string `json:"op"`
	// Node is the stage to change, or for insert the node the pipe leaves.
	Node string `json:"node"`
	// To is the node the pipe enters, for insert; "" means the output.
	To string `json:"to"`
	// Fn is the function to insert.
	Fn string `json:"fn"`
	// Streams are the stream arguments of a set, in order.
	Streams []string `json:"streams"`
	// Params are the parameter values of a set or insert, as Literal takes
	// them. Parameters left out, or equal to their default, are not written.
	Params map[string]any `json:"params"`
}

// Apply makes an edit to a program and returns the new source. It changes only
// the text of the stage concerned, so comments and layout stay, and it refuses
// an edit whose result does not compile.
func Apply(file, src string, reg *registry.Registry, e Edit) (string, error) {
	errs := &errorList{file: file}
	prog := parse(src, errs)
	if len(errs.errs) > 0 {
		return "", errors.New("fix the errors in the program first")
	}
	g, pos, err := CompileWithPositions(file, src, reg)
	if err != nil {
		return "", errors.New("fix the errors in the program first")
	}
	ed := &editor{src: src, prog: prog, g: g, pos: pos, reg: reg}

	var out string
	switch e.Op {
	case "set":
		out, err = ed.set(e)
	case "insert":
		out, err = ed.insert(e)
	case "delete":
		out, err = ed.delete(e)
	default:
		err = fmt.Errorf("unknown edit %q", e.Op)
	}
	if err != nil {
		return "", err
	}
	if _, err := Compile(file, out, reg); err != nil {
		msg := err.Error()
		var de *Error
		if errors.As(err, &de) {
			msg = de.Msg
		}
		return "", fmt.Errorf("the change would not compile: %s", strings.SplitN(msg, "\n", 2)[0])
	}
	return out, nil
}

type editor struct {
	src  string
	prog *program
	g    *dag.Graph
	pos  map[string]Pos
	reg  *registry.Registry
}

// where is a stage's place in the program.
type where struct {
	pl *pipeline
	i  int
}

func (w where) stage() *stage { return &w.pl.stages[w.i] }

// find returns the call that made a node.
func (ed *editor) find(id string) (where, error) {
	p, ok := ed.pos[id]
	if !ok {
		return where{}, fmt.Errorf("%s was added by the compiler and has no text of its own", id)
	}
	for _, pl := range ed.prog.pipelines {
		for i, st := range pl.stages {
			if st.call && st.pos == p {
				return where{pl, i}, nil
			}
		}
	}
	return where{}, fmt.Errorf("no stage in the program makes %s", id)
}

func (ed *editor) node(id string) (*dag.Node, error) {
	for _, n := range ed.g.Nodes {
		if n.ID == id {
			return n, nil
		}
	}
	return nil, fmt.Errorf("no node has id %q", id)
}

// offset turns a position into a byte offset in the source.
func (ed *editor) offset(p Pos) int {
	off := 0
	for line := 1; line < p.Line; line++ {
		i := strings.IndexByte(ed.src[off:], '\n')
		if i < 0 {
			return len(ed.src)
		}
		off += i + 1
	}
	for col := 1; col < p.Col && off < len(ed.src); col++ {
		_, size := utf8.DecodeRuneInString(ed.src[off:])
		off += size
	}
	return off
}

func (ed *editor) replace(from, to Pos, text string) string {
	return ed.src[:ed.offset(from)] + text + ed.src[ed.offset(to):]
}

// set replaces a stage's arguments.
func (ed *editor) set(e Edit) (string, error) {
	w, err := ed.find(e.Node)
	if err != nil {
		return "", err
	}
	st := w.stage()
	m := ed.reg.LookupDSL(st.name)
	streams := 0
	for _, a := range st.args {
		if a.value.kind == valStream {
			streams++
		}
	}
	if len(e.Streams) != streams {
		return "", fmt.Errorf("%s takes %d stream arguments here, not %d", st.name, streams, len(e.Streams))
	}
	args, err := ed.arguments(m, e.Params)
	if err != nil {
		return "", err
	}
	return ed.replace(st.open, st.end, "("+strings.Join(append(append([]string{}, e.Streams...), args...), ", ")+")"), nil
}

// arguments writes parameter values in the manifest's order.
func (ed *editor) arguments(m *registry.Manifest, values map[string]any) ([]string, error) {
	for name := range values {
		if m.Param(name) == nil {
			return nil, fmt.Errorf("%s has no parameter %s", m.DSLName, name)
		}
	}
	var args []string
	for i := range m.Params {
		p := &m.Params[i]
		v, ok := values[p.Name]
		if !ok || v == nil || v == "" {
			continue
		}
		text, err := Literal(p, v)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p.Name, err)
		}
		if !p.Required && p.Default != nil && sameValue(p, v, p.Default) {
			continue
		}
		args = append(args, p.Name+"="+text)
	}
	return args, nil
}

func sameValue(p *registry.Param, a, b any) bool {
	if p.Type == "int" || p.Type == "column" || p.Type == "number" {
		if s, ok := a.(string); ok {
			if f, err := strconv.ParseFloat(s, 64); err == nil {
				a = f
			}
		}
	}
	pa, errA := p.Parse(a)
	pb, errB := p.Parse(b)
	return errA == nil && errB == nil && fmt.Sprint(pa) == fmt.Sprint(pb)
}

// real follows a node the compiler added to the stage it stands for: its input
// when the pipe leaves it, or its reader when the pipe enters it.
func (ed *editor) real(id string, leaving bool) (string, error) {
	for {
		n, err := ed.node(id)
		if err != nil || !n.Adapter {
			return id, err
		}
		if leaving {
			id = n.Inputs[0].ID
			continue
		}
		next := ""
		for _, c := range ed.g.Nodes {
			for _, in := range c.Inputs {
				if in == n {
					next = c.ID
				}
			}
		}
		if next == "" {
			return "", nil // the adapter is the root, so the pipe goes to the output
		}
		id = next
	}
}

// insert adds a stage on a pipe. A pipe that leaves the last stage of a named
// stream gets the new stage at the end of that stream, where every reader of
// the stream sees it.
func (ed *editor) insert(e Edit) (string, error) {
	m := ed.reg.LookupDSL(e.Fn)
	if m == nil {
		return "", fmt.Errorf("unknown function %s", e.Fn)
	}
	if len(m.IO.Inputs) != 1 {
		return "", fmt.Errorf("only functions that read one stream can go on a pipe; %s reads %d", e.Fn, len(m.IO.Inputs))
	}
	args, err := ed.arguments(m, e.Params)
	if err != nil {
		return "", err
	}
	text := e.Fn + "(" + strings.Join(args, ", ") + ")"

	from, err := ed.real(e.Node, true)
	if err != nil {
		return "", err
	}
	if e.To != "" {
		to, err := ed.real(e.To, false)
		if err != nil {
			return "", err
		}
		if to == from {
			return "", errors.New("that pipe has no stage on either side")
		}
	}
	w, err := ed.find(from)
	if err != nil {
		return "", err
	}
	st, pl := w.stage(), w.pl
	// Copy how this pipeline separates its stages: on one line, or one stage
	// per line. A new line goes after any comment that ends the stage's line.
	var gap string
	switch {
	case w.i+1 < len(pl.stages):
		gap = ed.between(st.end, pl.stages[w.i+1].pos)
	case pl.sink != nil:
		gap = ed.between(st.end, pl.emit)
	case w.i > 0:
		gap = ed.between(pl.stages[w.i-1].end, st.pos)
	}
	at := ed.offset(st.end)
	if nl := strings.LastIndexByte(gap, '\n'); nl >= 0 {
		end := strings.IndexByte(ed.src[at:], '\n')
		if end < 0 {
			end = len(ed.src) - at
		}
		at += end
		text = "\n" + gap[nl+1:] + text
	} else {
		text = " | " + text // spacing that lines up columns is not copied
	}
	return ed.src[:at] + text + ed.src[at:], nil
}

func (ed *editor) between(a, b Pos) string {
	return ed.src[ed.offset(a):ed.offset(b)]
}

// delete removes a stage that reads one piped stream.
func (ed *editor) delete(e Edit) (string, error) {
	w, err := ed.find(e.Node)
	if err != nil {
		return "", err
	}
	st := w.stage()
	m := ed.reg.LookupDSL(st.name)
	switch {
	case len(m.IO.Inputs) == 0:
		return "", fmt.Errorf("%s starts a pipeline; delete it in the text", st.name)
	case len(m.IO.Inputs) > 1:
		return "", fmt.Errorf("%s reads %d streams; delete it in the text", st.name, len(m.IO.Inputs))
	case w.i == 0:
		return "", fmt.Errorf("%s starts its line; delete it in the text", st.name)
	}
	// A stage alone on its line goes with its line, comment and all.
	start, end := ed.offset(st.pos), ed.offset(st.end)
	lineStart := strings.LastIndexByte(ed.src[:start], '\n') + 1
	lineEnd := strings.IndexByte(ed.src[end:], '\n')
	if lineEnd < 0 {
		lineEnd = len(ed.src)
	} else {
		lineEnd += end + 1
	}
	before := strings.TrimSpace(ed.src[lineStart:start])
	after := strings.TrimSpace(ed.src[end:lineEnd])
	if before == "|" && (after == "" || strings.HasPrefix(after, "#")) {
		return ed.src[:lineStart] + ed.src[lineEnd:], nil
	}
	return ed.replace(w.pl.stages[w.i-1].end, st.end, ""), nil
}

// Literal writes a parameter value in the language's syntax. Text fields come
// as strings; numbers may come as strings or numbers; bools as bools. A command
// is written as the language's own list syntax, such as ["sha256sum", "-b"].
func Literal(p *registry.Param, v any) (string, error) {
	switch p.Type {
	case "bool":
		b, ok := v.(bool)
		if !ok {
			return "", errors.New("must be true or false")
		}
		return strconv.FormatBool(b), nil
	case "int", "column", "number":
		return number(v)
	case "workers":
		if v == "auto" {
			return `"auto"`, nil
		}
		return number(v)
	case "command":
		s, ok := v.(string)
		if !ok {
			return "", errors.New(`must be a list such as ["sha256sum", "-b"]`)
		}
		return strings.TrimSpace(s), nil
	}
	s, ok := v.(string)
	if !ok {
		return "", errors.New("must be text")
	}
	if strings.Contains(s, "\n") {
		return "", errors.New("must be one line")
	}
	if p.Type == "regex" {
		return regexLiteral(s), nil
	}
	return Quote(s), nil
}

// regexLiteral writes a regex between slashes. The lexer reads \/ as a slash
// and keeps every other escape as it is, so a slash is written \/ and other
// pairs are copied whole. (In an extended regex, \/ and / match the same.)
func regexLiteral(s string) string {
	var b strings.Builder
	b.WriteByte('/')
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\\' && i+1 < len(s):
			if s[i+1] == '/' {
				b.WriteString(`\/`)
			} else {
				b.WriteString(s[i : i+2])
			}
			i++
		case s[i] == '/':
			b.WriteString(`\/`)
		default:
			b.WriteByte(s[i])
		}
	}
	b.WriteByte('/')
	return b.String()
}

// Quote writes a string literal.
func Quote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\t", `\t`, "\n", `\n`)
	return `"` + r.Replace(s) + `"`
}

func number(v any) (string, error) {
	switch v := v.(type) {
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64), nil
	case int:
		return strconv.Itoa(v), nil
	case string:
		s := strings.TrimSpace(v)
		if _, err := strconv.ParseFloat(s, 64); err != nil || strings.ContainsAny(s, "eE+-") {
			return "", errors.New("must be a number")
		}
		return s, nil
	}
	return "", errors.New("must be a number")
}

// Outline lists the streams a program defines, in order, and for each node
// made by a call, the streams named among its arguments. pos is what
// CompileWithPositions returned for the same source.
func Outline(src string, pos map[string]Pos) (streams []string, args map[string][]string) {
	prog := parse(src, &errorList{})
	byPos := map[Pos][]string{}
	for _, pl := range prog.pipelines {
		if pl.stream != "" {
			streams = append(streams, pl.stream)
		}
		for _, st := range pl.stages {
			if !st.call {
				continue
			}
			names := []string{}
			for _, a := range st.args {
				if a.value.kind == valStream {
					names = append(names, a.value.data.(string))
				}
			}
			byPos[st.pos] = names
		}
	}
	args = map[string][]string{}
	for id, p := range pos {
		if names, ok := byPos[p]; ok {
			args[id] = names
		}
	}
	return streams, args
}
