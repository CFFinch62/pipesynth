// Package gap writes a specification, a manifest and starter code for each
// function that a program needs and no tool provides.
package gap

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/template"

	"pipesynth/internal/dsl"
	"pipesynth/internal/registry"
)

// Spec is the content of gap_spec.json.
type Spec struct {
	ID           string      `json:"gap_id"`
	Function     string      `json:"function"`
	Description  string      `json:"functional_description"`
	CalledAt     []string    `json:"called_at"`
	Params       []Param     `json:"params"`
	Inputs       []Stream    `json:"input_schema"`
	Output       Stream      `json:"output_schema"`
	Constraints  Constraints `json:"constraints"`
	ScaffoldFile string      `json:"scaffold_file"`
	BuildCommand string      `json:"build_command,omitempty"`
}

// Param is a parameter with the values the program gives it.
type Param struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Required bool   `json:"required"`
	Examples []any  `json:"examples"`
}

// Stream describes one input or the output. Fields holds only the columns the
// program is known to use; the stream can have others.
type Stream struct {
	Name         string      `json:"name"`
	Delimiter    string      `json:"delimiter"`
	ProducedBy   []string    `json:"produced_by,omitempty"`
	FieldsInUse  []dsl.Field `json:"fields_in_use,omitempty"`
	ArgumentPath bool        `json:"passed_as_file_argument,omitempty"`
}

// Constraints are the rules every tool must follow.
type Constraints struct {
	Memory       string            `json:"memory"`
	Dependencies string            `json:"runtime_dependencies"`
	Locale       string            `json:"locale"`
	ExitCodes    map[string]string `json:"exit_codes"`
}

// Language is a scaffold language.
type Language struct {
	suffix       string
	mode         os.FileMode
	tmpl         *template.Template
	dependencies string
}

//go:embed scaffold.c.tmpl
var cTemplate string

//go:embed scaffold.py.tmpl
var pyTemplate string

var funcs = template.FuncMap{
	"framing": func(d string) string {
		return map[string]string{"null": "NUL-terminated records", "tab": "tab-separated lines", "newline": "lines"}[d]
	},
	"delim": func(d string) string {
		if d == "null" {
			return `\0`
		}
		return `\n`
	},
	"comment": commentText,
}

// Languages maps the names accepted by Write.
var Languages = map[string]Language{
	"c": {".c", 0o644, template.Must(template.New("c").Funcs(funcs).Parse(cTemplate)),
		"none beyond the C library"},
	"python": {"", 0o755, template.Must(template.New("python").Funcs(funcs).Parse(pyTemplate)),
		"Python 3.8 or later, standard library only"},
}

// BuildCommand returns the command, run in the tool's directory, that compiles
// a tool's source file into its binary, or nil if the source needs no build.
func BuildCommand(source, binary string) []string {
	if strings.HasSuffix(source, ".c") {
		return []string{"cc", "-std=c99", "-Wall", "-Wextra", "-O2", "-o", binary, source}
	}
	return nil
}

// Describe returns the specification that Write would put in gap_spec.json.
func Describe(g *dsl.Gap, language string) (Spec, error) {
	lang, ok := Languages[language]
	if !ok {
		return Spec{}, fmt.Errorf("unknown language %q; use c or python", language)
	}
	source := g.Manifest.Binary + lang.suffix
	return describe(g, lang, source, strings.Join(BuildCommand(source, g.Manifest.Binary), " ")), nil
}

// Tool is a generated tool directory.
type Tool struct {
	Dir   string
	Files []string
	Build string // command that compiles it, or ""
}

// Write creates dir/NAME for each gap. It never overwrites: if any of the
// directories exists, it writes nothing.
func Write(dir, language string, gaps []*dsl.Gap) ([]Tool, error) {
	lang, ok := Languages[language]
	if !ok {
		return nil, fmt.Errorf("unknown language %q; use c or python", language)
	}
	var errs []error
	for _, g := range gaps {
		path := filepath.Join(dir, g.Manifest.DSLName)
		if _, err := os.Lstat(path); err == nil {
			errs = append(errs, fmt.Errorf("%s already exists but has no usable manifest.json; move it away first", path))
		} else if !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}

	var tools []Tool
	for _, g := range gaps {
		t, err := lang.write(dir, g)
		if err != nil {
			return tools, err
		}
		tools = append(tools, t)
	}
	return tools, nil
}

func (lang Language) write(dir string, g *dsl.Gap) (Tool, error) {
	m := *g.Manifest
	t := Tool{Dir: filepath.Join(dir, m.DSLName)}
	source := m.Binary + lang.suffix
	t.Build = strings.Join(BuildCommand(source, m.Binary), " ")
	spec := describe(g, lang, source, t.Build)
	m.Description = spec.Description

	var code bytes.Buffer
	if err := lang.tmpl.Execute(&code, struct {
		*registry.Manifest
		Build string
	}{&m, t.Build}); err != nil {
		return t, err
	}
	specJSON, err := encode(spec)
	if err != nil {
		return t, err
	}
	manifestJSON, err := encode(registry.File{Version: registry.Version, Manifests: []*registry.Manifest{&m}})
	if err != nil {
		return t, err
	}
	if _, err := registry.Load(manifestJSON); err != nil {
		return t, fmt.Errorf("internal error: generated manifest is invalid: %w", err)
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return t, err
	}
	if err := os.Mkdir(t.Dir, 0o755); err != nil {
		return t, err
	}
	for _, f := range []struct {
		name string
		data []byte
		mode os.FileMode
	}{{source, code.Bytes(), lang.mode}, {"gap_spec.json", specJSON, 0o644}, {"manifest.json", manifestJSON, 0o644}} {
		if err := os.WriteFile(filepath.Join(t.Dir, f.name), f.data, f.mode); err != nil {
			return t, err
		}
		t.Files = append(t.Files, f.name)
	}
	return t, nil
}

func describe(g *dsl.Gap, lang Language, source, build string) Spec {
	m := g.Manifest
	s := Spec{
		ID: m.ID, Function: m.DSLName, Description: g.Comment, Params: []Param{}, Inputs: []Stream{},
		Output:       Stream{Name: "stdout", Delimiter: m.IO.Output, FieldsInUse: g.Fields},
		ScaffoldFile: source, BuildCommand: build,
		Constraints: Constraints{
			Memory:       "O(1): hold one record at a time, unless the task needs more state",
			Dependencies: lang.dependencies,
			Locale:       "C: treat text as bytes",
			ExitCodes:    map[string]string{"0": "success", "1": "failure, with a message on stderr", "2": "bad arguments"},
		},
	}
	if s.Description == "" {
		s.Description = "TODO: describe what " + m.DSLName + " outputs for a given input."
	}
	for _, p := range m.Params {
		sp := Param{Name: p.Name, Type: p.Type, Required: p.Required, Examples: []any{}}
		for _, c := range g.Calls {
			if v, ok := c.Values[p.Name]; ok && v != false && !slices.Contains(sp.Examples, v) {
				sp.Examples = append(sp.Examples, v)
			}
		}
		s.Params = append(s.Params, sp)
	}
	for i, in := range m.IO.Inputs {
		st := Stream{Name: in.Name, Delimiter: in.Delimiter, ArgumentPath: in.Mode == "stream_arg"}
		for _, c := range g.Calls {
			if !slices.Contains(st.ProducedBy, c.From[i]) {
				st.ProducedBy = append(st.ProducedBy, c.From[i])
			}
		}
		s.Inputs = append(s.Inputs, st)
	}
	for _, c := range g.Calls {
		s.CalledAt = append(s.CalledAt, c.At)
	}
	return s
}

func encode(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	err := enc.Encode(v)
	return b.Bytes(), err
}

// commentText makes text from the program safe inside a C or Python comment.
func commentText(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f || r == '\u2028' || r == '\u2029' {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "?"))
	// "??/" is a C trigraph for a backslash, which could join lines.
	return strings.NewReplacer("*/", "* /", "/*", "/ *", "??", "? ?").Replace(s)
}
