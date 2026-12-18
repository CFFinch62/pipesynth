// Package dag parses pipeline graphs and checks them against the registry.
package dag

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"pipesynth/internal/registry"
)

// File is the JSON form of a pipeline.
type File struct {
	Name   string     `json:"name"`
	Root   string     `json:"root"`
	Output string     `json:"output,omitempty"` // file to write; stdout if empty
	Mode   string     `json:"mode,omitempty"`   // one of Modes; the first if empty
	Nodes  []FileNode `json:"nodes"`

	// Args is set in a part cut from a larger graph: the arguments the whole
	// program takes, which the part must take too.
	Args []string `json:"-"`
}

// Modes lists the optimization modes. "none" compiles a program as written.
var Modes = []string{"fastest", "smallest", "none"}

// FileNode is one operator as written in a pipeline file.
type FileNode struct {
	ID     string         `json:"id"`
	Op     string         `json:"op"`
	Inputs []string       `json:"inputs,omitempty"`
	Params map[string]any `json:"params,omitempty"`
}

// Graph is a validated pipeline.
type Graph struct {
	Name   string
	Root   *Node
	Output string  // file to write; stdout if empty
	Mode   string  // one of Modes
	Nodes  []*Node // topological order, inputs before consumers

	args []string
}

// NodeError is a problem with one node.
type NodeError struct {
	ID  string
	Err error
}

func (e *NodeError) Error() string { return "node " + e.ID + ": " + e.Err.Error() }
func (e *NodeError) Unwrap() error { return e.Err }

// Node is a validated operator with parsed parameters, including defaults.
type Node struct {
	ID        string
	Manifest  *registry.Manifest
	Params    map[string]any
	Inputs    []*Node
	Consumers int  // edges leaving this node
	Adapter   bool // inserted by Build to convert framing
	Out       Stream
}

// Stream is what is known about a node's output.
type Stream struct {
	Delimiter string
	Order     Order
}

// Order is a known sort order. Col 0 means the whole line.
type Order struct {
	Known   bool
	Col     int
	Numeric bool
	Desc    bool
	// Exact means the lines are just as sort would output them: ties are broken
	// on the whole line and the last line has its newline.
	Exact bool
}

// Same reports whether two orders use the same key and direction.
func (o Order) Same(p Order) bool {
	o.Exact, p.Exact = false, false
	return o == p
}

func (o Order) String() string {
	if !o.Known {
		return "not known to be sorted"
	}
	s := "sorted by whole line"
	if o.Col > 0 {
		s = fmt.Sprintf("sorted by column %d", o.Col)
	}
	if o.Numeric {
		s += ", numeric"
	}
	if o.Desc {
		s += ", descending"
	}
	return s
}

// Names end up in script comments and temporary file names.
var validName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

// Parse reads a pipeline file and validates it.
func Parse(data []byte, reg *registry.Registry) (*Graph, error) {
	var f File
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("invalid pipeline file: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("invalid pipeline file: unexpected data after the JSON object")
	}
	return Build(f, reg)
}

// Build validates a pipeline. It reports every problem it finds, not just the
// first. Problems with one node are *NodeError values in the joined error.
func Build(f File, reg *registry.Registry) (*Graph, error) {
	var errs []error
	fail := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	failNode := func(id, format string, a ...any) {
		errs = append(errs, &NodeError{id, fmt.Errorf(format, a...)})
	}

	if !validName.MatchString(f.Name) {
		fail("pipeline name %q must use only letters, digits, '_', '.' and '-'", f.Name)
	}
	nodes := map[string]*Node{}
	for _, fn := range f.Nodes {
		if !validName.MatchString(fn.ID) {
			fail("node id %q must use only letters, digits, '_', '.' and '-'", fn.ID)
		}
		if nodes[fn.ID] != nil {
			failNode(fn.ID, "duplicate id")
			continue
		}
		n := &Node{ID: fn.ID, Manifest: reg.Lookup(fn.Op)}
		nodes[fn.ID] = n
		if n.Manifest == nil {
			failNode(fn.ID, "unknown operator %q", fn.Op)
			continue
		}
		params, err := parseParams(n.Manifest, fn.Params)
		if err != nil {
			failNode(fn.ID, "%w", err)
		}
		n.Params = params
		if want := len(n.Manifest.IO.Inputs); len(fn.Inputs) != want {
			failNode(fn.ID, "%s takes %d input(s), got %d", fn.Op, want, len(fn.Inputs))
		}
	}
	for _, fn := range f.Nodes {
		for _, id := range fn.Inputs {
			in := nodes[id]
			if in == nil {
				failNode(fn.ID, "unknown input %q", id)
				continue
			}
			nodes[fn.ID].Inputs = append(nodes[fn.ID].Inputs, in)
		}
	}
	root := nodes[f.Root]
	if root == nil {
		fail("root %q is not a node", f.Root)
	}
	output := f.Output
	if output != "" {
		path, err := (&registry.Param{Type: "path"}).Parse(output)
		if err != nil {
			fail("output %w", err)
		} else {
			output = path.(string)
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}

	mode := f.Mode
	if mode == "" {
		mode = Modes[0]
	}
	if !slices.Contains(Modes, mode) {
		return nil, fmt.Errorf("mode must be one of %s", strings.Join(Modes, ", "))
	}

	g := &Graph{Name: f.Name, Root: root, Output: output, Mode: mode}
	const visiting, done = 1, 2
	state := map[*Node]int{}
	var visit func(n *Node, path []string) error
	visit = func(n *Node, path []string) error {
		path = append(path, n.ID)
		switch state[n] {
		case done:
			return nil
		case visiting:
			return fmt.Errorf("cycle: %s", strings.Join(path, " <- "))
		}
		state[n] = visiting
		for _, in := range n.Inputs {
			in.Consumers++
			if err := visit(in, path); err != nil {
				return err
			}
		}
		state[n] = done
		g.Nodes = append(g.Nodes, n)
		return nil
	}
	// Start at the root, then cover the rest so cycles there are found too.
	if err := visit(root, nil); err != nil {
		return nil, err
	}
	reachable := len(g.Nodes)
	for _, fn := range f.Nodes {
		if err := visit(nodes[fn.ID], nil); err != nil {
			return nil, err
		}
	}
	for _, n := range g.Nodes[reachable:] {
		failNode(n.ID, "output is never used by root %q", f.Root)
	}
	if g.args = f.Args; g.args == nil {
		g.args = make([]string, highestArg(g.Nodes[:reachable]))
		used := make([]bool, len(g.args))
		for _, n := range g.Nodes[:reachable] {
			if n.Manifest.Op != "SourceArg" {
				continue
			}
			i := n.Params["index"].(int) - 1
			used[i] = true
			name, _ := n.Params["name"].(string)
			switch {
			case name == "":
			case !validArgName.MatchString(name):
				failNode(n.ID, "the name %q must be letters, digits and '_', starting with a letter", name)
			case g.args[i] != "" && g.args[i] != name:
				failNode(n.ID, "arg(%d) is called %q here and %q elsewhere", i+1, name, g.args[i])
			default:
				g.args[i] = name
			}
		}
		for i, name := range g.args {
			if !used[i] {
				fail("the script would take %d arguments, but nothing reads arg(%d)", len(g.args), i+1)
			} else if j := slices.Index(g.args, name); name != "" && j < i {
				fail("arg(%d) and arg(%d) are both called %q", j+1, i+1, name)
			}
		}
	}
	stdin := ""
	a := adapter{reg: reg, taken: nodes, made: map[*Node]*Node{}}
	ordered := g.Nodes
	g.Nodes = nil
	for _, n := range ordered {
		if n.Manifest.Op == "SourceStdin" {
			if stdin != "" {
				failNode(n.ID, "standard input is already read by %s; read it once and reuse that stream", stdin)
			}
			stdin = n.ID
		}
		// Inputs come first in the order, so their framing is known by now.
		g.Nodes = append(g.Nodes, a.adapt(n)...)
		if err := n.checkStreams(); err != nil {
			failNode(n.ID, "%w", err)
		}
		g.Nodes = append(g.Nodes, n)
	}
	return g, errors.Join(errs...)
}

var validArgName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)

// highestArg returns the highest argument that nodes read.
func highestArg(nodes []*Node) int {
	highest := 0
	for _, n := range nodes {
		if n.Manifest.Op == "SourceArg" {
			i, _ := n.Params["index"].(int)
			highest = max(highest, i)
		}
	}
	return highest
}

// Args is the number of arguments the compiled script takes: the files that
// arg sources read.
func (g *Graph) Args() int { return len(g.args) }

// ArgNames returns the name the program gives each argument, or "" for one it
// does not name.
func (g *Graph) ArgNames() []string { return slices.Clone(g.args) }

// Upto returns the part of the graph that node id depends on, with that node as
// the root and the output on stdout. Running it shows what flows out of the node.
func (g *Graph) Upto(id string, reg *registry.Registry) (*Graph, error) {
	var root *Node
	for _, n := range g.Nodes {
		if n.ID == id {
			root = n
		}
	}
	if root == nil {
		return nil, fmt.Errorf("no node has id %q", id)
	}
	keep := map[string]bool{}
	var mark func(n *Node)
	mark = func(n *Node) {
		if !keep[n.ID] {
			keep[n.ID] = true
			for _, in := range n.Inputs {
				mark(in)
			}
		}
	}
	mark(root)
	f := g.File()
	f.Root, f.Output = id, ""
	nodes := f.Nodes[:0]
	for _, fn := range f.Nodes {
		if keep[fn.ID] {
			nodes = append(nodes, fn)
		}
	}
	f.Nodes = nodes
	return Build(f, reg)
}

// File returns the graph in the form that Build accepts. Building it again gives
// an equal graph.
func (g *Graph) File() File {
	f := File{Name: g.Name, Root: g.Root.ID, Output: g.Output, Mode: g.Mode, Args: g.args}
	for _, n := range g.Nodes {
		fn := FileNode{ID: n.ID, Op: n.Manifest.Op, Params: map[string]any{}}
		for _, in := range n.Inputs {
			fn.Inputs = append(fn.Inputs, in.ID)
		}
		for name, v := range n.Params { // back to the types encoding/json uses
			switch v := v.(type) {
			case int:
				fn.Params[name] = float64(v)
			case []string:
				words := make([]any, len(v))
				for i, w := range v {
					words[i] = w
				}
				fn.Params[name] = words
			default:
				fn.Params[name] = v
			}
		}
		f.Nodes = append(f.Nodes, fn)
	}
	return f
}

// adapter inserts conversions between NUL-separated and line streams.
type adapter struct {
	reg   *registry.Registry
	taken map[string]*Node
	made  map[*Node]*Node // conversion of each node's output, shared by its readers
}

// adapt rewires the inputs of n whose framing it cannot read, and returns the
// conversion nodes that had to be created.
func (a *adapter) adapt(n *Node) []*Node {
	var created []*Node
	for i, spec := range n.Manifest.IO.Inputs {
		in := n.Inputs[i]
		if compatible(in.Out.Delimiter, spec.Delimiter) {
			continue
		}
		conv := a.made[in]
		if conv == nil {
			op, suffix := "NulToLines", "_lines"
			if spec.Delimiter == "null" {
				op, suffix = "LinesToNul", "_nul"
			}
			m := a.reg.Lookup(op)
			if m == nil {
				continue // checkStreams reports the mismatch
			}
			conv = &Node{ID: a.newID(in.ID + suffix), Manifest: m, Params: map[string]any{}, Inputs: []*Node{in}, Adapter: true}
			conv.Out.Delimiter = m.IO.Output
			a.made[in] = conv
			created = append(created, conv)
		} else {
			in.Consumers-- // the existing conversion already reads it
		}
		conv.Consumers++
		n.Inputs[i] = conv
	}
	return created
}

func (a *adapter) newID(base string) string {
	id := base
	for k := 2; a.taken[id] != nil; k++ {
		id = fmt.Sprintf("%s_%d", base, k)
	}
	a.taken[id] = &Node{}
	return id
}

func parseParams(m *registry.Manifest, given map[string]any) (map[string]any, error) {
	params := map[string]any{}
	var errs []error
	for name := range given {
		if m.Param(name) == nil {
			errs = append(errs, fmt.Errorf("%s has no parameter %q", m.Op, name))
		}
	}
	for i := range m.Params {
		p := &m.Params[i]
		v, ok := given[p.Name]
		if !ok {
			v = p.Default
		}
		if v == nil {
			if p.Required {
				errs = append(errs, fmt.Errorf("missing parameter %q", p.Name))
			}
			continue
		}
		parsed, err := p.Parse(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("parameter %q %w", p.Name, err))
			continue
		}
		params[p.Name] = parsed
	}
	return params, errors.Join(errs...)
}

// checkStreams verifies the input contracts and works out the output stream.
func (n *Node) checkStreams() error {
	var errs []error
	for i, spec := range n.Manifest.IO.Inputs {
		in := n.Inputs[i]
		if !compatible(in.Out.Delimiter, spec.Delimiter) {
			errs = append(errs, fmt.Errorf("input %s is %s-delimited, but %s needs %s",
				in.ID, in.Out.Delimiter, n.Manifest.Op, spec.Delimiter))
		}
		if err := n.checkOrder(spec.Order, in); err != nil {
			errs = append(errs, err)
		}
	}

	switch d := n.Manifest.IO.Output; d {
	case "from_param":
		n.Out.Delimiter = n.Params["delimiter"].(string)
	case "from_input":
		n.Out.Delimiter = n.Inputs[0].Out.Delimiter
	default:
		n.Out.Delimiter = d
	}
	col, _ := n.Params["col"].(int)
	switch n.Manifest.IO.OutputOrder {
	case "preserve":
		n.Out.Order = n.Inputs[0].Out.Order
	case "line":
		n.Out.Order = Order{Known: true, Exact: true}
	case "first_column":
		n.Out.Order = Order{Known: true, Col: 1}
	case "sort_params":
		n.Out.Order = Order{Known: true, Col: col, Numeric: n.Params["numeric"] == true, Desc: n.Params["desc"] == true, Exact: true}
	case "asserted":
		sortedCol, _ := n.Params["sorted_col"].(int)
		n.Out.Order = Order{Known: n.Params["sorted"] == true, Col: sortedCol}
	}
	return errors.Join(errs...)
}

func (n *Node) checkOrder(spec string, in *Node) error {
	got := in.Out.Order
	if in.Adapter {
		in = in.Inputs[0] // name the node the author knows
	}
	var want Order
	switch {
	case spec == "":
		return nil
	case spec == "grouped":
		// Any sort leaves identical lines adjacent, because sort breaks ties
		// on the whole line.
		if !got.Known {
			return fmt.Errorf("input %s must be sorted first so that identical lines are adjacent", in.ID)
		}
		return nil
	case spec == "line":
		want = Order{Known: true}
	default:
		want = Order{Known: true, Col: n.Params[strings.TrimPrefix(spec, "param:")].(int)}
	}
	if !got.Same(want) {
		return fmt.Errorf("input %s must be %s, but is %s", in.ID, want, got)
	}
	return nil
}

// compatible reports whether a stream can be read with the given framing.
// Newline and tab streams are both line-framed, and raw bytes fit anything.
func compatible(out, in string) bool {
	if out == "raw_bytes" || in == "raw_bytes" {
		return true
	}
	return (out == "null") == (in == "null")
}
