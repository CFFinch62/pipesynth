package workbench

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"pipesynth/internal/dag"
	"pipesynth/internal/dsl"
	"pipesynth/internal/emit"
	"pipesynth/internal/opt"
	"pipesynth/internal/runner"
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
}

type diagnostic struct {
	Line    int    `json:"line"`
	Col     int    `json:"col"`
	Message string `json:"message"`
}

type compiled struct {
	OK      bool         `json:"ok"`
	Nodes   []node       `json:"nodes"`
	Root    string       `json:"root"`
	Output  string       `json:"output"` // a file name, or "" for standard output
	Errors  []diagnostic `json:"errors"`
	Streams []string     `json:"streams"` // the streams the program defines
	Script  string       `json:"script"`  // optimized, as export writes it
	Changes []string     `json:"changes"` // what the optimizer did
	graph   *dag.Graph   // as written, which probes run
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
func (s *Server) compileSource(src string, optimize bool) *compiled {
	c := &compiled{Nodes: []node{}, Errors: []diagnostic{}, Changes: []string{}, Streams: []string{}}
	g, pos, err := dsl.CompileWithPositions(s.programName(), src, s.reg)
	if err != nil {
		c.Errors = diagnostics(err)
		return c
	}
	c.OK, c.graph, c.Root, c.Output = true, g, g.Root.ID, g.Output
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
	if optimize {
		og, changes, err := opt.Optimize(g, s.reg)
		if err != nil {
			c.OK, c.Errors = false, []diagnostic{{1, 1, "optimizer: " + err.Error()}}
			return c
		}
		c.Script = emit.Bash(og).Text
		c.Changes = append(c.Changes, changes...)
	}
	return c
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
	Taps      []string `json:"taps"` // tee files the probe redirected
}

// probe runs the program as written, without optimization, up to a node, and
// samples what comes out of it. Copies that tee would save go to a temporary
// directory instead, so a probe writes nothing.
func (s *Server) probe(req *request) (any, error) {
	c := s.compileSource(req.Source, false)
	if !c.OK {
		return nil, errors.New("fix the errors in the program first")
	}
	cut, err := c.graph.Upto(req.Node, s.reg)
	if err != nil {
		return nil, err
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
		}
	}
	sort.Strings(taps)
	if cut, err = dag.Build(f, s.reg); err != nil {
		return nil, err
	}

	p, err := runner.New(emit.Bash(cut).Text)
	if err != nil {
		return nil, err
	}
	defer p.Close()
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
