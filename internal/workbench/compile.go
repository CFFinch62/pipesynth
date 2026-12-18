package workbench

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"pipesynth/internal/dag"
	"pipesynth/internal/dsl"
	"pipesynth/internal/emit"
	"pipesynth/internal/gap"
	"pipesynth/internal/opt"
	"pipesynth/internal/registry"
	"pipesynth/internal/runner"
	"pipesynth/internal/shell"
)

type node struct {
	ID        string         `json:"id"`
	Fn        string         `json:"fn"`
	Params    []string       `json:"params"`   // name=value for values that differ from the default
	Values    map[string]any `json:"values"`   // every parameter's value, as the stage form shows it
	Streams   []string       `json:"streams"`  // streams named among the call's arguments
	Editable  bool           `json:"editable"` // the node has a call in the text
	Inputs    []string       `json:"inputs"`
	Adapter   bool           `json:"adapter"`
	Delimiter string         `json:"delimiter"`
	Order     string         `json:"order"`
	Line      int            `json:"line"` // 0 for nodes the compiler added
	Col       int            `json:"col"`
	Gap       bool           `json:"gap"`  // no tool provides the function yet
	Tool      string         `json:"tool"` // a custom tool's state, see toolState; "" for system tools
}

type diagnostic struct {
	Line    int    `json:"line"`
	Col     int    `json:"col"`
	Message string `json:"message"`
}

type compiled struct {
	OK     bool   `json:"ok"`
	Nodes  []node `json:"nodes"`
	Root   string `json:"root"`
	Output string `json:"output"` // a file name, or "" for standard output
	// OutputArg is how the program writes an output file that an argument
	// names, such as $2, or "" if none does.
	OutputArg string       `json:"output_arg"`
	Errors    []diagnostic `json:"errors"`
	Streams   []string     `json:"streams"`   // the streams the program defines
	Script    string       `json:"script"`    // optimized, as export writes it
	Changes   []string     `json:"changes"`   // what the optimizer did
	Gaps      []gapInfo    `json:"gaps"`      // functions no tool provides; the graph has placeholders for them
	Args      int          `json:"args"`      // files the script takes as arguments, which arg sources read
	ArgNames  []string     `json:"arg_names"` // what the program calls each, or ""
	ArgKinds  []string     `json:"arg_kinds"` // path, int, regex or string
	ArgHints  []string     `json:"arg_hints"` // what an argument is when left out, or ""
	graph     *dag.Graph   // as written, which probes run; set when OK or when the only errors are gaps
	reg       *registry.Registry
	gapOps    map[string]bool
}

// gapInfo is what the Gap Builder shows before a tool exists.
type gapInfo struct {
	Name    string              `json:"name"`
	Suggest string              `json:"suggest"` // a function the name may be a typo of
	Specs   map[string]gap.Spec `json:"specs"`   // gap_spec.json for each starter code language
}

func (s *Server) programName() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.path == "" {
		return "workbench.ps"
	}
	return s.path
}

func (s *Server) compile(req *request) (any, error) {
	return s.compileSource(req.Source, true), nil
}

// compileSource compiles a program. Errors go in the result, not err, since
// they are what the page shows while the user types.
//
// A program whose only errors are functions that no tool provides still gets a
// graph, compiled with a placeholder for each of them, so the page can show
// where the gaps are and probe the pipes that lead to them.
func (s *Server) compileSource(src string, optimize bool) *compiled {
	c := &compiled{Nodes: []node{}, Errors: []diagnostic{}, Changes: []string{}, Streams: []string{}, ArgNames: []string{}, ArgKinds: []string{}, ArgHints: []string{}, Gaps: []gapInfo{}, gapOps: map[string]bool{}}
	name := s.programName()
	reg := s.registry()
	g, pos, err := dsl.CompileWithPositions(name, src, reg)
	if err != nil {
		c.Errors = diagnostics(err)
		found, gerr := dsl.FindGaps(name, src, reg)
		if gerr != nil || len(found) == 0 {
			return c
		}
		greg := reg
		for _, f := range found {
			greg = greg.With(f.Manifest)
		}
		if g, pos, err = dsl.CompileWithPositions(name, src, greg); err != nil {
			return c
		}
		for _, f := range found {
			c.gapOps[f.Manifest.Op] = true
			c.Gaps = append(c.Gaps, describeGap(f, reg))
		}
		reg = greg
		for i := range g.Nodes {
			if n := g.Nodes[i]; c.gapOps[n.Manifest.Op] {
				for j := range c.Errors {
					if d := &c.Errors[j]; d.Line == pos[n.ID].Line && d.Col == pos[n.ID].Col && !strings.Contains(d.Message, "did you mean") {
						d.Message = fmt.Sprintf("no tool provides %s yet; click it in the graph to start one", n.Manifest.DSLName)
					}
				}
			}
		}
	} else {
		c.OK = true
	}
	c.graph, c.reg, c.Root, c.Output, c.Args, c.ArgNames = g, reg, g.Root.ID, g.Output, g.Args(), g.ArgNames()
	if g.OutputArg != nil {
		if c.OutputArg = fmt.Sprintf("$%d", g.OutputArg.Index); g.OutputArg.Default != nil {
			c.OutputArg += " or " + dsl.Quote(fmt.Sprint(g.OutputArg.Default))
		}
	}
	for _, a := range g.Arguments() {
		c.ArgKinds = append(c.ArgKinds, a.Kind)
		hint := ""
		switch {
		case a.Stdin:
			hint = "optional: the sample input if left empty"
		case a.Optional:
			hint = "optional: " + a.Default + " if left empty"
		}
		c.ArgHints = append(c.ArgHints, hint)
	}
	streams, args := dsl.Outline(src, pos)
	c.Streams = append(c.Streams, streams...)
	for _, n := range g.Nodes {
		out := node{
			ID:        n.ID,
			Fn:        n.Manifest.DSLName,
			Params:    shownParams(n),
			Inputs:    []string{},
			Adapter:   n.Adapter,
			Delimiter: n.Out.Delimiter,
			Values:    formValues(n),
			Streams:   args[n.ID],
			Line:      pos[n.ID].Line,
			Col:       pos[n.ID].Col,
			Gap:       c.gapOps[n.Manifest.Op],
			Tool:      toolState(n.Manifest),
		}
		_, out.Editable = args[n.ID]
		if out.Streams == nil {
			out.Streams = []string{}
		}
		if n.Out.Order.Known {
			out.Order = n.Out.Order.String()
		}
		for _, in := range n.Inputs {
			out.Inputs = append(out.Inputs, in.ID)
		}
		c.Nodes = append(c.Nodes, out)
	}
	if optimize && c.OK {
		og, changes, err := opt.Optimize(g, reg)
		if err != nil {
			c.OK, c.Errors = false, []diagnostic{{1, 1, "optimizer: " + err.Error()}}
			return c
		}
		c.Script = emit.Bash(og).Text
		c.Changes = append(c.Changes, changes...)
	}
	return c
}

func describeGap(f *dsl.Gap, reg *registry.Registry) gapInfo {
	info := gapInfo{Name: f.Manifest.DSLName, Suggest: dsl.Suggest(f.Manifest.DSLName, reg), Specs: map[string]gap.Spec{}}
	for lang := range gap.Languages {
		if spec, err := gap.Describe(f, lang); err == nil {
			info.Specs[lang] = spec
		}
	}
	return info
}

// formValues gives each parameter's value as the stage form edits it: a
// command as the language writes a list, everything else as JSON.
func formValues(n *dag.Node) map[string]any {
	values := map[string]any{}
	for i := range n.Manifest.Params {
		p := &n.Manifest.Params[i]
		v, ok := n.Params[p.Name]
		if !ok {
			continue
		}
		if words, isList := v.([]string); isList && p.Type == "command" {
			quoted := make([]string, len(words))
			for j, w := range words {
				quoted[j] = dsl.Quote(w)
			}
			v = "[" + strings.Join(quoted, ", ") + "]"
		}
		if arg, isArg := v.(registry.ScriptArg); isArg {
			if text, err := dsl.ArgText(p, arg); err == nil {
				v = text // as the program writes it
			}
		}
		values[p.Name] = v
	}
	return values
}

// diagnostics flattens a compile error into positioned messages.
func diagnostics(err error) []diagnostic {
	var out []diagnostic
	var walk func(error)
	walk = func(err error) {
		if joined, ok := err.(interface{ Unwrap() []error }); ok {
			for _, e := range joined.Unwrap() {
				walk(e)
			}
			return
		}
		var de *dsl.Error
		if errors.As(err, &de) {
			out = append(out, diagnostic{de.Pos.Line, de.Pos.Col, de.Msg})
			return
		}
		out = append(out, diagnostic{1, 1, err.Error()})
	}
	walk(err)
	return out
}

// shownParams lists the parameters that differ from their defaults, in the
// manifest's order.
func shownParams(n *dag.Node) []string {
	shown := []string{}
	for i := range n.Manifest.Params {
		p := &n.Manifest.Params[i]
		v, ok := n.Params[p.Name]
		if !ok {
			continue
		}
		if p.Default != nil {
			if def, err := p.Parse(p.Default); err == nil && fmt.Sprint(def) == fmt.Sprint(v) {
				continue
			}
		}
		var text string
		switch v := v.(type) {
		case string:
			if p.Type == "regex" {
				text = "/" + v + "/"
			} else {
				text = fmt.Sprintf("%q", v)
			}
		case []string:
			text = strings.Join(v, " ")
		default:
			text = fmt.Sprint(v)
		}
		shown = append(shown, p.Name+"="+text)
	}
	return shown
}

// Probes show at most this many records, each cut to recordBytes.
const (
	maxRecords  = 25
	recordBytes = 2000
)

type record struct {
	Text string `json:"text"`
	End  bool   `json:"end"` // ends with the delimiter
	Cut  bool   `json:"cut"` // longer than recordBytes
}

type probed struct {
	Node      string   `json:"node"`
	Delimiter string   `json:"delimiter"` // "nul" or "newline"
	Records   []record `json:"records"`
	Count     int64    `json:"count"`
	Bytes     int64    `json:"bytes"`
	Elapsed   float64  `json:"elapsed_ms"`
	ExitCode  int      `json:"exit_code"`
	Error     string   `json:"error"`
	Taps      []string `json:"taps"` // files of tee and split, which the probe redirected
}

// probe runs the program as written, without optimization, up to a node, and
// samples what comes out of it. Copies that tee would save go to a temporary
// directory instead, so a probe writes nothing.
func (s *Server) probe(req *request) (any, error) {
	c := s.compileSource(req.Source, false)
	if c.graph == nil {
		return nil, errors.New("fix the errors in the program first")
	}
	cut, err := c.graph.Upto(req.Node, c.reg)
	if err != nil {
		return nil, err
	}
	// Every argument is needed, even for a part that reads only some.
	if len(req.Args) != cut.Args() {
		return nil, fmt.Errorf("the program takes %d argument(s), and %d came with the request", cut.Args(), len(req.Args))
	}
	// An argument that may be left out, and has no example, gets what the
	// script would use: its default, or the sample as standard input.
	args := slices.Clone(req.Args)
	for i, a := range cut.Arguments() {
		switch {
		case args[i] != "" || !a.Optional:
		case a.Stdin:
			args[i] = "-"
		default:
			args[i] = a.Default
		}
	}
	req = &request{Source: req.Source, Node: req.Node, Sample: req.Sample, Args: args}
	for _, n := range cut.Nodes {
		used := []int{}
		if i, ok := n.Params["index"].(int); ok && n.Manifest.Op == "SourceArg" {
			used = append(used, i)
		}
		for _, v := range n.Params {
			if arg, ok := v.(registry.ScriptArg); ok {
				used = append(used, arg.Index)
			}
		}
		for _, i := range used {
			if req.Args[i-1] == "" {
				return nil, fmt.Errorf("give argument %d a value to try, in its box under the program", i)
			}
		}
	}
	var path []string // directories of the custom tools the probe runs
	for _, n := range cut.Nodes {
		m := n.Manifest
		switch {
		case c.gapOps[m.Op]:
			return nil, fmt.Errorf("this pipe comes after %s, which has no tool yet; click %s in the graph to start one", m.DSLName, m.DSLName)
		case m.Dir == "":
		case toolState(m) == "unbuilt":
			return nil, fmt.Errorf("this pipe comes after %s, whose tool is not built yet; click %s and build it", m.DSLName, m.DSLName)
		default:
			dir, err := filepath.Abs(m.Dir)
			if err != nil {
				return nil, err
			}
			if !slices.Contains(path, dir) {
				path = append(path, dir)
			}
		}
	}
	tmp, err := os.MkdirTemp("", "pipesynth-probe-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	f := cut.File()
	taps := []string{}
	for i := range f.Nodes {
		if fn := &f.Nodes[i]; fn.Op == "TapStream" {
			taps = append(taps, fmt.Sprint(fn.Params["tap_path"]))
			fn.Params["tap_path"] = filepath.Join(tmp, fn.ID)
		} else if fn.Op == "SplitByKey" {
			suffix, _ := fn.Params["suffix"].(string)
			taps = append(taps, fmt.Sprint(fn.Params["prefix"])+"*"+suffix)
			fn.Params["prefix"] = filepath.Join(tmp, fn.ID+"-")
		}
	}
	sort.Strings(taps)
	if cut, err = dag.Build(f, c.reg); err != nil {
		return nil, err
	}

	p, err := runner.New(emit.Bash(cut).Text)
	if err != nil {
		return nil, err
	}
	defer p.Close()
	p.Args = req.Args
	if len(path) > 0 {
		if old := os.Getenv("PATH"); old != "" { // an empty entry would mean the current directory
			path = append(path, old)
		}
		p.Env = []string{"PATH=" + strings.Join(path, string(os.PathListSeparator))}
	}
	out := &sampler{delim: '\n', records: []record{}}
	result := &probed{Node: req.Node, Delimiter: "newline", Taps: taps}
	if cut.Root.Out.Delimiter == "null" {
		out.delim, result.Delimiter = 0, "nul"
	}
	ctx, cancel := context.WithTimeout(context.Background(), s.timeout)
	defer cancel()
	r := p.Stream(ctx, bytes.NewReader([]byte(req.Sample)), out)
	out.finish()
	result.Records, result.Count, result.Bytes = out.records, out.count, out.bytes
	result.Elapsed = float64(r.Elapsed.Microseconds()) / 1000
	result.ExitCode = r.ExitCode
	if r.Err != nil {
		result.Error = r.Err.Error()
		if errors.Is(r.Err, context.DeadlineExceeded) {
			result.Error = fmt.Sprintf("stopped after %v; the counts cover what came out before then", s.timeout)
		}
	}
	return result, nil
}

// sampler counts records and keeps the first few, without holding the rest.
type sampler struct {
	delim   byte
	records []record
	cur     []byte // the start of the record being read, while records are kept
	cut     bool   // cur lost bytes to recordBytes
	open    bool   // a record has started and not ended
	count   int64
	bytes   int64
}

func (s *sampler) Write(p []byte) (int, error) {
	n := len(p)
	s.bytes += int64(n)
	for len(p) > 0 {
		part, rest, found := bytes.Cut(p, []byte{s.delim})
		s.open = true
		if len(s.records) < maxRecords {
			if room := recordBytes - len(s.cur); len(part) > room {
				s.cur, s.cut = append(s.cur, part[:room]...), true
			} else {
				s.cur = append(s.cur, part...)
			}
		}
		if !found {
			break
		}
		s.end(true)
		p = rest
	}
	return n, nil
}

func (s *sampler) end(delimited bool) {
	s.count++
	if len(s.records) < maxRecords {
		s.records = append(s.records, record{Text: displayText(s.cur), End: delimited, Cut: s.cut})
	}
	s.cur, s.cut, s.open = s.cur[:0], false, false
}

// finish counts a last record that has no delimiter.
func (s *sampler) finish() {
	if s.open {
		s.end(false)
	}
}

// displayText keeps the bytes as text, writing invalid UTF-8 as \xNN.
func displayText(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	var sb strings.Builder
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		if r == utf8.RuneError && size == 1 {
			fmt.Fprintf(&sb, `\x%02x`, b[0])
		} else {
			sb.Write(b[:size])
		}
		b = b[size:]
	}
	return sb.String()
}

// commandLine is how to run the program outside the workbench.
type commandLine struct {
	Command string `json:"command"`
	Stdin   bool   `json:"stdin"` // it reads standard input, which the command does not supply
}

// command gives the command that runs the program with the arguments in the
// boxes, quoted for a shell.
func (s *Server) command(req *request) (any, error) {
	c := s.compileSource(req.Source, false)
	if c.graph == nil {
		return nil, errors.New("fix the errors in the program first")
	}
	args := c.graph.Arguments()
	if len(req.Args) != len(args) {
		return nil, fmt.Errorf("the program takes %d argument(s), and %d came with the request", len(args), len(req.Args))
	}
	given := 0 // arguments up to the last one with a value
	for i, v := range req.Args {
		if v != "" {
			given = i + 1
		}
	}
	out := commandLine{}
	var values []string
	dash := false
	for i, a := range args {
		v := req.Args[i]
		switch {
		case v != "":
		case !a.Optional:
			return nil, fmt.Errorf("give argument %d a value, in its box under the program", i+1)
		case i >= given: // left out, with every argument after it
			out.Stdin = out.Stdin || a.Stdin
			continue
		case a.Stdin:
			v, out.Stdin = "-", true
		default:
			v = a.Default
		}
		out.Stdin = out.Stdin || a.Stdin && v == "-"
		dash = dash || len(v) > 1 && v[0] == '-' // a lone - is not an option
		values = append(values, shell.Quote(v))
	}
	custom := false // -tools is needed only by a program that runs a custom tool
	for _, n := range c.graph.Nodes {
		out.Stdin = out.Stdin || n.Manifest.Op == "SourceStdin"
		custom = custom || n.Manifest.Dir != ""
	}
	s.mu.Lock()
	path, tools := s.path, s.tools
	s.mu.Unlock()
	if !custom {
		tools = ""
	}
	if path == "" {
		path = "program.ps" // not saved yet
	}
	if strings.HasPrefix(path, "-") {
		path = "./" + path
	}
	words := []string{"pipesynth", "run"}
	if tools != "" {
		words = append(words, "-tools", shell.Quote(tools))
	}
	words = append(words, shell.Quote(path))
	if dash { // so that no value is read as an option of pipesynth
		words = append(words, "--")
	}
	out.Command = strings.Join(append(words, values...), " ")
	return out, nil
}
