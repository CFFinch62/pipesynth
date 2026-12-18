package workbench

import (
	"bytes"
	_ "embed"
	"fmt"
	"html/template"
	"net/http"
	"sort"
	"strings"

	"pipesynth/internal/registry"
)

// The guide is one page with no script, so it can be saved and opened
// anywhere. Its styles are inline, which the page's usual policy forbids.
const guidePolicy = "default-src 'none'; style-src 'unsafe-inline'; img-src data:; frame-ancestors 'none'"

//go:embed guide.html
var guideSource string

var guideTemplate = template.Must(template.New("guide").Parse(guideSource))

// Guide renders the user guide. Its function reference lists the functions in
// reg, custom tools included.
func Guide(reg *registry.Registry) ([]byte, error) {
	var b bytes.Buffer
	if err := guideTemplate.Execute(&b, guideData(reg)); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func (s *Server) guide(w http.ResponseWriter, r *http.Request) {
	page, err := Guide(s.registry())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Security-Policy", guidePolicy)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(page)
}

type guideGroup struct {
	Title     string
	Intro     template.HTML
	Functions []guideFunction
}

type guideFunction struct {
	Name, Op, Signature, Description string
	Reads                            []string
	Writes                           string
	Params                           []guideParam
	Custom                           bool
	Tool                             string // what it runs
}

type guideParam struct {
	Name, Type, Default string
	Required            bool
}

// categories orders the reference; each manifest category goes in one group.
var categories = []struct {
	title string
	intro template.HTML
	names []string
}{
	{"Sources", "Start a pipeline. A source reads nothing from a pipe.", []string{"ingest"}},
	{"Filtering", "Keep some records and drop the rest, without changing them.", []string{"filter"}},
	{"Columns and matches", "Take parts of each record.", []string{"project"}},
	{"Sorting", "", []string{"order"}},
	{"Counting and totals", "", []string{"reduce"}},
	{"Combining streams", "Read two streams. The first can be piped in: <code>a | join(b)</code> is the same as <code>join(a, b)</code>.", []string{"join", "set_op"}},
	{"Changing text", "", []string{"format"}},
	{"Files, copies and workers", "", []string{"system"}},
}

func guideData(reg *registry.Registry) map[string]any {
	groups := make([]guideGroup, len(categories))
	index := map[string]int{}
	for i, c := range categories {
		groups[i] = guideGroup{Title: c.title, Intro: c.intro}
		for _, n := range c.names {
			index[n] = i
		}
	}
	custom := guideGroup{Title: "Custom tools", Intro: "Tools from the tools directory, made with the Gap Builder or pipesynth gaps."}
	for _, m := range reg.All() {
		f := describeFunction(m)
		switch i, ok := index[m.Category]; {
		case m.Dir != "":
			custom.Functions = append(custom.Functions, f)
		case ok:
			groups[i].Functions = append(groups[i].Functions, f)
		default:
			groups[len(groups)-1].Functions = append(groups[len(groups)-1].Functions, f)
		}
	}
	if len(custom.Functions) > 0 {
		groups = append(groups, custom)
	}
	for _, g := range groups {
		sort.Slice(g.Functions, func(a, b int) bool { return g.Functions[a].Name < g.Functions[b].Name })
	}
	return map[string]any{"Groups": groups, "Count": len(reg.All()), "Custom": len(custom.Functions) > 0}
}

func describeFunction(m *registry.Manifest) guideFunction {
	f := guideFunction{Name: m.DSLName, Op: m.Op, Description: m.Description, Custom: m.Dir != "", Tool: m.Binary}
	labels := make([]string, len(m.Params))
	for i := range m.Params {
		p := &m.Params[i]
		labels[i] = p.TypeLabel()
		gp := guideParam{Name: p.Name, Type: typeWords(p), Required: p.Required}
		if p.TakesScriptArg() {
			gp.Type += "; or $1, $2, ... to take it as an argument of the script"
		}
		if p.Default != nil {
			gp.Default = fmt.Sprint(p.Default)
			if s, ok := p.Default.(string); ok {
				gp.Default = fmt.Sprintf("%q", s)
			}
		}
		f.Params = append(f.Params, gp)
	}
	f.Signature = m.DSLName + "(" + strings.Join(labels, ", ") + ")"
	for i, in := range m.IO.Inputs {
		how := "from the pipe, or the first stream argument"
		if i > 0 {
			how = "a stream argument"
		}
		if len(m.IO.Inputs) == 1 {
			how = "from the pipe"
		}
		text := framing(in.Delimiter) + ", " + how
		if o := orderWords(in.Order, m); o != "" {
			text += "; " + o
		}
		f.Reads = append(f.Reads, text)
	}
	f.Writes = framing(m.IO.Output)
	switch m.IO.OutputOrder {
	case "preserve":
		f.Writes += ", in the order they came"
	case "line":
		f.Writes += ", sorted"
	case "first_column":
		f.Writes += ", sorted by the key"
	}
	return f
}

func framing(d string) string {
	switch d {
	case "newline":
		return "lines"
	case "tab":
		return "tab-separated lines"
	case "null":
		return "NUL-terminated records, such as file names"
	case "raw_bytes":
		return "any bytes"
	case "from_param":
		return "lines, or what its delimiter parameter says"
	case "from_input":
		return "what it reads, unchanged"
	}
	return d
}

func orderWords(order string, m *registry.Manifest) string {
	switch {
	case order == "":
		return ""
	case order == "grouped":
		return "must be sorted, so that identical lines are next to each other"
	case order == "line":
		return "must be sorted"
	case strings.HasPrefix(order, "param:"):
		return "must be sorted by the column given by " + strings.TrimPrefix(order, "param:")
	}
	return "must be in " + order + " order"
}

func typeWords(p *registry.Param) string {
	switch p.Type {
	case "string":
		return "text"
	case "regex":
		return "regex, written /like this/"
	case "awk":
		return "awk expression, as text"
	case "char":
		return "one character"
	case "path":
		return "file path"
	case "int":
		lowest := 1 // as registry.Param.Parse checks
		if p.Min != nil {
			lowest = *p.Min
		}
		return fmt.Sprintf("whole number, at least %d", lowest)
	case "number":
		return "number"
	case "column":
		if p.Numeric {
			return "column number, counted from 1; the column must hold numbers"
		}
		return "column number, counted from 1"
	case "columns":
		return `columns, such as "1,3-5"`
	case "column_list":
		return `column numbers, such as "1,2"`
	case "bool":
		return "true or false"
	case "enum":
		return "one of " + strings.Join(p.Enum, ", ")
	case "command":
		return `command, as a list such as ["wc", "-l"]`
	case "workers":
		return `number of workers, or "auto"`
	}
	return p.Type
}
