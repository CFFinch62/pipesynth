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
	Name string `json:"name"`
	// Description says what the pipeline does; the script prints it for --help.
	Description string `json:"description,omitempty"`
	Root        string `json:"root"`
	Output      string `json:"output,omitempty"` // file to write; stdout if empty
	// OutputArg names the file to write as an argument of the script instead:
	// {"arg": 3}, or {"arg": 3, "default": "out.txt"}.
	OutputArg map[string]any `json:"output_arg,omitempty"`
	Mode      string         `json:"mode,omitempty"` // one of Modes; the first if empty
	Nodes     []FileNode     `json:"nodes"`

	// Args is set in a part cut from a larger graph: the arguments the whole
	// program takes, which the part must take too.
	Args []Argument `json:"-"`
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
	Name        string
	Description string
	Root        *Node
	Output      string              // file to write; stdout if empty
	OutputArg   *registry.ScriptArg // the file to write, if an argument names it
	Mode        string              // one of Modes
	Nodes       []*Node             // topological order, inputs before consumers

	args []Argument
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

	var outputArg *registry.ScriptArg
	if f.OutputArg != nil {
		arg, ok := registry.AsScriptArg(map[string]any(f.OutputArg))
		def, isText := arg.Default.(string)
		switch {
		case output != "":
			fail("output and output_arg cannot both be given")
		case !ok || arg.Default != nil && !isText:
			fail(`output_arg must be {"arg": n}, or {"arg": n, "default": "a file name"}`)
		case arg.Index < 1 || arg.Index > registry.MaxScriptArgs:
			fail("output_arg names an argument that is not from 1 to %d", registry.MaxScriptArgs)
		default:
			if isText {
				path, err := (&registry.Param{Type: "path"}).Parse(def)
				if err != nil {
					fail("output_arg has a default that %w", err)
				} else {
					arg.Default = path
				}
			}
			outputArg = &arg
		}
	}

	g := &Graph{Name: f.Name, Description: f.Description, Root: root, Output: output, OutputArg: outputArg, Mode: mode}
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
		g.args = findArguments(g.Nodes[:reachable], outputArg, fail, failNode)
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

// Argument describes one argument of the compiled script.
type Argument struct {
	// Name is what the script calls it when it says how to run it: the name
	// the program gives, or else the parameter it is the value of. A file that
	// the program does not name has "".
	Name string
	// Kind is the type of the parameters it is given to: "path", "int",
	// "regex" or "string". A file that an arg source reads is a path.
	Kind string
	// Min is the lowest value an int may have.
	Min int
	// Optional arguments may be left out. Default is then the value, unless
	// Stdin is set: such a file is standard input when left out or given as -.
	Optional bool
	Default  string
	Stdin    bool
}

var kindWords = map[string]string{"path": "a file or folder", "int": "a whole number", "regex": "a pattern", "string": "text"}

// findArguments works out the arguments a script takes from the arg sources
// and from the parameters that are given $1, $2 and so on.
func findArguments(nodes []*Node, output *registry.ScriptArg, fail func(string, ...any), failNode func(string, string, ...any)) []Argument {
	// The output file has no node: what is wrong with it is said of the graph.
	failAt := func(n *Node, format string, a ...any) {
		if n == nil {
			fail("the output: "+format, a...)
		} else {
			failNode(n.ID, format, a...)
		}
	}
	var args []Argument
	var used, named []bool
	readers := map[int]int{} // arg sources for each argument
	use := func(n *Node, index int, kind string, min int, name string, explicit bool, def any) *Argument {
		for len(args) < index {
			args, used, named = append(args, Argument{}), append(used, false), append(named, false)
		}
		a, i := &args[index-1], index-1
		switch {
		case !used[i]:
			a.Kind = kind
		case a.Kind != kind:
			failAt(n, "$%d is %s here and %s elsewhere", index, kindWords[kind], kindWords[a.Kind])
		}
		if def != nil {
			switch text := fmt.Sprint(def); {
			case a.Optional && !a.Stdin && a.Default != text:
				failAt(n, "$%d has the default %q here and %q elsewhere", index, text, a.Default)
			default:
				a.Optional, a.Default = true, text
			}
		}
		used[i], a.Min = true, max(a.Min, min)
		switch {
		case name == "" || named[i] && !explicit:
		case !validArgName.MatchString(name):
			failAt(n, "the name %q must be letters, digits and '_', starting with a letter", name)
		case named[i] && a.Name != name:
			failAt(n, "argument %d is called %q here and %q elsewhere", index, name, a.Name)
		case explicit:
			a.Name, named[i] = name, true
		case a.Name == "":
			a.Name = name
		}
		return a
	}
	readsStdin := ""
	for _, n := range nodes {
		switch n.Manifest.Op {
		case "SourceStdin":
			readsStdin = n.ID
		case "SourceArg":
			name, _ := n.Params["name"].(string)
			index := n.Params["index"].(int)
			a := use(n, index, "path", 0, name, true, nil)
			readers[index]++
			if n.Params["stdin"] == true {
				a.Optional, a.Stdin = true, true
				if n.Consumers > 1 {
					failNode(n.ID, "standard input can be read only once, so with stdin=true this stream can have one reader; it has %d", n.Consumers)
				}
			}
		}
		for i := range n.Manifest.Params {
			p := &n.Manifest.Params[i]
			if arg, ok := n.Params[p.Name].(registry.ScriptArg); ok {
				min := 0
				if p.Type == "int" {
					if min = 1; p.Min != nil { // as registry.Param.Parse checks
						min = *p.Min
					}
				}
				use(n, arg.Index, p.Type, min, p.Name, false, arg.Default)
			}
		}
	}
	if output != nil {
		var def any
		if output.Default != nil {
			def = output.Default
		}
		use(nil, output.Index, "path", 0, "output", false, def)
		if readers[output.Index] > 0 {
			fail("argument %d is a file the program reads, so it cannot also be the file it writes", output.Index)
		}
	}
	stdinArg, optional := 0, 0
	for i, a := range args {
		if !used[i] {
			fail("the script would take %d arguments, but nothing uses argument %d", len(args), i+1)
			continue
		}
		switch {
		case a.Optional && optional == 0:
			optional = i + 1
		case !a.Optional && optional > 0:
			fail("argument %d may be left out, so argument %d after it needs a default too", optional, i+1)
		}
		if a.Stdin {
			switch {
			case a.Default != "":
				fail("argument %d is standard input when left out, so it cannot also have a default", i+1)
			case readers[i+1] > 1:
				fail("standard input can be read only once, so with stdin=true only one arg(%d) can read the file", i+1)
			case readsStdin != "":
				fail("arg(%d, stdin=true) may read standard input, which %s reads already", i+1, readsStdin)
			case stdinArg > 0:
				fail("arg(%d) and arg(%d) cannot both have stdin=true", stdinArg, i+1)
			}
			stdinArg = i + 1
		}
		for j, b := range args[:i] {
			if a.Name == "" || a.Name != b.Name {
				continue
			}
			if named[i] && named[j] {
				fail("arguments %d and %d are both called %q", j+1, i+1, a.Name)
			} else { // names taken from parameters: tell them apart by number
				if !named[j] {
					args[j].Name = fmt.Sprintf("%s%d", b.Name, j+1)
				}
				if !named[i] {
					args[i].Name = fmt.Sprintf("%s%d", a.Name, i+1)
				}
			}
			break
		}
	}
	return args
}

// Args is the number of arguments the compiled script takes at most: the
// files that arg sources read, and the values of parameters given as $1, $2
// and so on.
func (g *Graph) Args() int { return len(g.args) }

// RequiredArgs is the number of arguments that cannot be left out.
func (g *Graph) RequiredArgs() int {
	n := 0
	for _, a := range g.args {
		if !a.Optional {
			n++
		}
	}
	return n
}

// Arguments describes each argument of the compiled script.
func (g *Graph) Arguments() []Argument { return slices.Clone(g.args) }

// ArgNames returns the name of each argument, or "" for a file that the
// program does not name.
func (g *Graph) ArgNames() []string {
	names := make([]string, len(g.args))
	for i, a := range g.args {
		names[i] = a.Name
	}
	return names
}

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
	f.Root, f.Output, f.OutputArg = id, "", nil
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
	f := File{Name: g.Name, Description: g.Description, Root: g.Root.ID, Output: g.Output, Mode: g.Mode, Args: g.args}
	if g.OutputArg != nil {
		f.OutputArg = g.OutputArg.JSON()
	}
	for _, n := range g.Nodes {
		fn := FileNode{ID: n.ID, Op: n.Manifest.Op, Params: map[string]any{}}
		for _, in := range n.Inputs {
			fn.Inputs = append(fn.Inputs, in.ID)
		}
		for name, v := range n.Params { // back to the types encoding/json uses
			switch v := v.(type) {
			case int:
				fn.Params[name] = float64(v)
			case registry.ScriptArg:
				fn.Params[name] = v.JSON()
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
