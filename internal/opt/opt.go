// Package opt rewrites graphs so that they run faster with the same output.
//
// Every rule keeps the output byte-identical, including the order of ties. The
// rules rest on one fact: sort breaks ties on the whole line, so its output
// depends only on which lines it reads, not on their order. The exception is
// "sort -u" on a column or by number, which keeps whichever line came first.
package opt

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"pipesynth/internal/dag"
	"pipesynth/internal/registry"
)

// sortBuffer is the memory for a sort that reads a pipe. Given a file, sort
// sizes its buffer from the file; given a pipe it starts small, and spills to
// disk early. Memory is used only as it fills.
const sortBuffer = "256M"

// maxSteps guards against rules that undo each other.
const maxSteps = 1000

// Optimize returns an equivalent graph and a description of each change.
func Optimize(g *dag.Graph, reg *registry.Registry) (*dag.Graph, []string, error) {
	if g.Mode == "none" {
		return g, nil, nil
	}
	var notes []string
	for len(notes) < maxSteps {
		e := &editor{file: g.File()}
		note := e.step(g)
		if note == "" {
			return g, notes, nil
		}
		notes = append(notes, note)
		// Validating from scratch means a rule cannot break a stage's contract.
		next, err := dag.Build(e.file, reg)
		if err != nil {
			return nil, notes, fmt.Errorf("optimizer bug after %q; compile with -mode none to avoid it: %w", note, err)
		}
		g = next
	}
	return nil, notes, fmt.Errorf("optimizer bug: no end after %d steps; compile with -mode none to avoid it", maxSteps)
}

type rule func(e *editor, n *dag.Node) string

// rules are tried in order on each node until one applies.
var rules = []rule{filterBeforeSort, unseenOrder, sortOfSorted, dedupAfterSort, conversionPair}

func (e *editor) step(g *dag.Graph) string {
	for _, r := range rules {
		for _, n := range g.Nodes {
			if note := r(e, n); note != "" {
				return note
			}
		}
	}
	if g.Mode == "fastest" {
		for _, n := range g.Nodes {
			if note := bufferSort(e, n); note != "" {
				return note
			}
		}
	}
	return ""
}

// editor changes the file form of the graph.
type editor struct{ file dag.File }

func (e *editor) node(id string) *dag.FileNode {
	i := slices.IndexFunc(e.file.Nodes, func(n dag.FileNode) bool { return n.ID == id })
	return &e.file.Nodes[i]
}

// redirect makes every reader of one node read another instead.
func (e *editor) redirect(from, to string) {
	for _, n := range e.file.Nodes {
		for i, in := range n.Inputs {
			if in == from {
				n.Inputs[i] = to
			}
		}
	}
	if e.file.Root == from {
		e.file.Root = to
	}
}

// drop removes a one-input node, connecting its readers to its input.
func (e *editor) drop(n *dag.Node) {
	e.redirect(n.ID, n.Inputs[0].ID)
	e.file.Nodes = slices.DeleteFunc(e.file.Nodes, func(f dag.FileNode) bool { return f.ID == n.ID })
}

func is(n *dag.Node, op string) bool { return n.Manifest.Op == op }

// keepsFirst reports whether a sort's output depends on the order of its input.
func keepsFirst(s *dag.Node) bool {
	return s.Params["unique"] == true && (s.Params["col"] != nil || s.Params["numeric"] == true)
}

// dedupsLines reports whether a sort is a plain "sort -u" on whole lines.
func dedupsLines(s *dag.Node) bool { return s.Params["unique"] == true && !keepsFirst(s) }

// soleSort returns n's first input if it is a sort that nothing else reads.
func soleSort(n *dag.Node) *dag.Node {
	if len(n.Inputs) > 0 && is(n.Inputs[0], "Sort") && n.Inputs[0].Consumers == 1 {
		return n.Inputs[0]
	}
	return nil
}

// filterBeforeSort turns sort | filter into filter | sort.
func filterBeforeSort(e *editor, n *dag.Node) string {
	s := soleSort(n)
	if s == nil || keepsFirst(s) || !filtersLines(n) {
		return ""
	}
	e.redirect(n.ID, s.ID)
	e.node(n.ID).Inputs[0] = s.Inputs[0].ID
	e.node(s.ID).Inputs[0] = n.ID
	return fmt.Sprintf("%s: filter before sorting", n.ID)
}

// filtersLines reports whether n decides on each line by itself and passes on
// the lines it keeps unchanged.
func filtersLines(n *dag.Node) bool {
	switch n.Manifest.Op {
	case "FilterMatch", "FilterBySet":
		return true
	case "FilterAndProject":
		return n.Params["fields"] == nil && n.Params["delimiter"] == "\t" && pureAwk(n.Params["predicate"].(string))
	}
	return false
}

// awkToken matches the parts of awk that depend only on the current line. NR,
// variables and assignments are left out because they carry state.
var awkToken = regexp.MustCompile(`^(?:\s+|\$?NF\b|\$?\d+(?:\.\d+)?\b|"(?:[^"\\]|\\.)*"|[=!<>]=|[<>!~(),*%+-]|&&|\|\||(?:length|tolower|toupper|substr|index)\b)`)

func pureAwk(src string) bool {
	if strings.Contains(src, "++") || strings.Contains(src, "--") {
		return false
	}
	for src != "" {
		m := awkToken.FindString(src)
		if m == "" {
			return false
		}
		src = src[len(m):]
	}
	return true
}

// unseenOrder drops a sort whose order never reaches the output, because a later
// stage sorts again or ignores order, with only line-by-line stages in between.
func unseenOrder(e *editor, n *dag.Node) string {
	input, why := 0, "ignores order"
	dedups := false // duplicates reaching n make no difference
	switch n.Manifest.Op {
	case "Sort":
		if keepsFirst(n) {
			return ""
		}
		why, dedups = "sorts again", dedupsLines(n)
	case "CountRecords":
	case "FilterBySet":
		input, dedups = 1, true
	default:
		return ""
	}
	s := n.Inputs[input]
	for s.Consumers == 1 && perLine(s) {
		s = s.Inputs[0]
	}
	if !is(s, "Sort") || s.Consumers > 1 || keepsFirst(s) || dedupsLines(s) && !dedups {
		return ""
	}
	e.drop(s)
	return fmt.Sprintf("%s: dropped, because %s %s", s.ID, n.ID, why)
}

// perLine reports whether each output line of n depends on one input line only.
func perLine(n *dag.Node) bool {
	switch n.Manifest.Op {
	case "FilterMatch", "FilterBySet", "ExtractMatches", "RegexReplace", "SliceColumns":
		return true
	case "FilterAndProject":
		return pureAwk(n.Params["predicate"].(string))
	}
	return false
}

// sortOfSorted drops a sort whose input is already in that order, or reduces it
// to uniq if it also removes duplicates.
func sortOfSorted(e *editor, n *dag.Node) string {
	if !is(n, "Sort") {
		return ""
	}
	in := n.Inputs[0].Out.Order
	if !in.Exact || in != n.Out.Order {
		return ""
	}
	if n.Params["unique"] != true {
		e.drop(n)
		return fmt.Sprintf("%s: dropped, because %s is already sorted", n.ID, n.Inputs[0].ID)
	}
	if dedupsLines(n) {
		f := e.node(n.ID)
		f.Op, f.Params = "DedupAdjacent", nil
		return fmt.Sprintf("%s: uniq instead of sort, because %s is already sorted", n.ID, n.Inputs[0].ID)
	}
	return ""
}

// dedupAfterSort turns sort | uniq into sort -u.
func dedupAfterSort(e *editor, n *dag.Node) string {
	if !is(n, "DedupAdjacent") || n.Params["repeated"] == true || !is(n.Inputs[0], "Sort") {
		return ""
	}
	s := n.Inputs[0]
	if dedupsLines(s) {
		e.drop(n)
		return fmt.Sprintf("%s: dropped, because %s has no duplicates", n.ID, s.ID)
	}
	if s.Consumers > 1 || s.Params["unique"] == true || s.Params["col"] != nil || s.Params["numeric"] == true {
		return ""
	}
	e.node(s.ID).Params["unique"] = true
	e.drop(n)
	return fmt.Sprintf("%s: merged into %s", n.ID, s.ID)
}

// conversionPair removes a framing conversion that is reversed straight away.
func conversionPair(e *editor, n *dag.Node) string {
	if !is(n, "NulToLines") && !is(n, "LinesToNul") {
		return ""
	}
	in := n.Inputs[0]
	if in.Consumers > 1 || !(is(in, "NulToLines") || is(in, "LinesToNul")) || in.Manifest == n.Manifest {
		return ""
	}
	e.redirect(n.ID, in.Inputs[0].ID)
	e.file.Nodes = slices.DeleteFunc(e.file.Nodes, func(f dag.FileNode) bool { return f.ID == n.ID || f.ID == in.ID })
	return fmt.Sprintf("%s and %s: dropped, because they cancel out", in.ID, n.ID)
}

// bufferSort gives a sort that reads a pipe a larger buffer.
func bufferSort(e *editor, n *dag.Node) string {
	if !is(n, "Sort") || n.Params["buffer"] != nil {
		return ""
	}
	// Source files and shared streams are read from disk, where sort can see
	// the size for itself.
	if in := n.Inputs[0]; is(in, "SourceFile") || is(in, "SourceArg") || in.Consumers > 1 {
		return ""
	}
	e.node(n.ID).Params["buffer"] = sortBuffer
	return fmt.Sprintf("%s: %s buffer", n.ID, sortBuffer)
}
