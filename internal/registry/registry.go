// Package registry loads the tool manifests that describe every operator.
package registry

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

//go:embed manifests.json
var coreManifests []byte

// Manifest describes one operator. tool_manifest.schema.json documents the format.
type Manifest struct {
	ID              string     `json:"id"`
	Binary          string     `json:"binary"`
	ExtraBinaries   []string   `json:"extra_binaries,omitempty"`
	Package         string     `json:"package"`
	Category        string     `json:"category"`
	Op              string     `json:"algebraic_op"`
	DSLName         string     `json:"dsl_name"`
	Description     string     `json:"description"`
	Params          []Param    `json:"params"`
	IO              IOContract `json:"io_contract"`
	Complexity      Complexity `json:"complexity"`
	OKExitCodes     []int      `json:"ok_exit_codes"`
	ClosesEarly     bool       `json:"closes_early,omitempty"`
	StderrIsFailure bool       `json:"stderr_is_failure,omitempty"`
	Argv            []Arg      `json:"argv"`

	// Dir is the directory a custom tool was loaded from; "" for system tools.
	Dir string `json:"-"`
}

// Param declares a typed operator parameter.
type Param struct {
	Name     string   `json:"name"`
	Type     string   `json:"type"`
	Required bool     `json:"required,omitempty"`
	Default  any      `json:"default,omitempty"`
	Min      *int     `json:"min,omitempty"`
	Enum     []string `json:"enum,omitempty"`
	Numeric  bool     `json:"numeric,omitempty"` // the column named must hold numbers

	// atRun is set when the value may be a ScriptArg. check works it out.
	atRun bool
}

// ScriptArg is a parameter value that is not known until the script runs: its
// argument number Index, written $1, $2 and so on in a program. Default, if
// not nil, is the value to use when the script is run without that argument,
// written "$2 or 10"; it is a string or an int, already checked.
type ScriptArg struct {
	Index   int
	Default any
}

func (a ScriptArg) String() string {
	if a.Default != nil {
		return fmt.Sprintf("$%d or %v", a.Index, a.Default)
	}
	return fmt.Sprintf("$%d", a.Index)
}

// MaxScriptArgs is the highest argument number a program may use.
const MaxScriptArgs = 99

// TakesScriptArg reports whether the parameter's value may be given when the
// script runs. A whole number may, wherever the command uses it, because the
// script checks that it is only digits. A pattern, text or path may if it is
// always a word of its own in the command, where no character is special.
// Other types decide what the compiler builds, so they are fixed in the program.
func (p *Param) TakesScriptArg() bool { return p.atRun }

func (m *Manifest) findScriptArgParams() {
	whole, part := map[string]bool{}, map[string]bool{}
	var walk func(texts []string)
	walk = func(texts []string) {
		for _, text := range texts {
			for _, match := range Placeholder.FindAllStringSubmatch(text, -1) {
				if match[0] == text && match[2] == "" {
					whole[match[1]] = true
				} else {
					part[match[1]] = true
				}
			}
		}
	}
	for _, a := range m.Argv {
		walk([]string{a.Text})
		walk(a.Args)
		walk(a.Else)
	}
	for i := range m.Params {
		p := &m.Params[i]
		switch p.Type {
		case "int":
			p.atRun = whole[p.Name] || part[p.Name]
		case "regex", "string", "path":
			p.atRun = whole[p.Name] && !part[p.Name]
		}
	}
}

// IOContract describes the streams an operator reads and writes.
type IOContract struct {
	Inputs       []Input `json:"inputs"`
	Output       string  `json:"output_delimiter"`
	OutputOrder  string  `json:"output_order"`
	StatelessRow bool    `json:"stateless_row"`
}

// Input is one upstream stream. Order, when set, is the sort order it must have.
type Input struct {
	Name      string `json:"name"`
	Mode      string `json:"mode"`
	Delimiter string `json:"delimiter"`
	Order     string `json:"requires_order,omitempty"`
}

// Complexity is used by the optimizer's cost model.
type Complexity struct {
	Time      string `json:"time"`
	Memory    string `json:"memory"`
	SpawnCost int    `json:"spawn_cost_weight"`
}

// Arg is one command word, or a group of words that depends on a parameter.
// In JSON it is either a string or {"if": param, "args": [...], "else": [...]}.
type Arg struct {
	Text string
	If   string
	Args []string
	Else []string
}

func (a *Arg) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		return json.Unmarshal(b, &a.Text)
	}
	var c struct {
		If   string   `json:"if"`
		Args []string `json:"args"`
		Else []string `json:"else"`
	}
	if err := decodeStrict(b, &c); err != nil {
		return err
	}
	if c.If == "" {
		return errors.New(`conditional argument needs "if"`)
	}
	a.If, a.Args, a.Else = c.If, c.Args, c.Else
	return nil
}

func (a Arg) MarshalJSON() ([]byte, error) {
	if a.If == "" {
		return json.Marshal(a.Text)
	}
	return json.Marshal(struct {
		If   string   `json:"if"`
		Args []string `json:"args"`
		Else []string `json:"else,omitempty"`
	}{a.If, a.Args, a.Else})
}

// Placeholder matches {{name}} and {{name|format}} in an argument. The name is
// a parameter, or in:NAME for the path of a stream_arg input.
var Placeholder = regexp.MustCompile(`\{\{((?:in:)?\w+)(?:\|(\w+))?\}\}`)

var (
	categories = []string{"ingest", "filter", "project", "order", "reduce", "join", "set_op", "format", "system"}
	delimiters = []string{"newline", "tab", "null", "raw_bytes"}
	inputModes = []string{"stdin", "stream_arg"}
	paramTypes = []string{"string", "regex", "awk", "char", "path", "int", "number", "column", "bool", "columns", "column_list", "enum", "command", "workers"}
	dslName    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	orderSpec  = regexp.MustCompile(`^(line|grouped|param:\w+)$`)
	outOrders  = []string{"none", "preserve", "line", "first_column", "sort_params", "asserted"}
	formats    = map[string][]string{"sed": {"regex", "string"}, "awk": {"column_list"}, "awkfs": {"char"}}
)

// Registry indexes manifests by operator name.
type Registry struct{ byOp, byDSL map[string]*Manifest }

// Core returns the built-in registry.
func Core() (*Registry, error) { return Load(coreManifests) }

// File is the JSON form of a set of manifests.
type File struct {
	Version   string      `json:"version"`
	Manifests []*Manifest `json:"manifests"`
}

// Version is the manifest format this package reads and writes.
const Version = "2.0.0"

// Load parses and checks a manifest file.
func Load(data []byte) (*Registry, error) {
	r := &Registry{byOp: map[string]*Manifest{}, byDSL: map[string]*Manifest{}}
	return r, r.add(data, "")
}

// AddTools adds the manifest of every tool in a directory, which holds one
// subdirectory per tool.
func (r *Registry) AddTools(dir string) error {
	if _, err := os.ReadDir(dir); err != nil {
		return err
	}
	paths, err := filepath.Glob(filepath.Join(globEscape(dir), "*", "manifest.json"))
	if err != nil {
		return err
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := r.add(data, filepath.Dir(path)); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	return nil
}

func globEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(s)
}

func (r *Registry) add(data []byte, dir string) error {
	var file File
	if err := decodeStrict(data, &file); err != nil {
		return fmt.Errorf("manifests: %w", err)
	}
	if file.Version != Version {
		return fmt.Errorf("manifests: version %q is not supported; want %q", file.Version, Version)
	}
	var errs []error
	for _, m := range file.Manifests {
		if err := m.check(); err != nil {
			errs = append(errs, fmt.Errorf("manifest %q: %w", m.ID, err))
		}
		if m.Dir = dir; dir != "" && (filepath.Base(m.Binary) != m.Binary || m.Binary == "." || m.Binary == "..") {
			errs = append(errs, fmt.Errorf("manifest %q: binary must be a file name without a directory", m.ID))
		}
		if r.hasID(m.ID) || r.byDSL[m.DSLName] != nil || r.byOp[m.Op] != nil {
			errs = append(errs, fmt.Errorf("manifest %q: duplicate id, dsl_name or algebraic_op", m.ID))
			continue
		}
		r.byDSL[m.DSLName], r.byOp[m.Op] = m, m
	}
	return errors.Join(errs...)
}

func (r *Registry) hasID(id string) bool {
	for _, m := range r.byOp {
		if m.ID == id {
			return true
		}
	}
	return false
}

// With returns a copy of the registry that also has the given manifests.
func (r *Registry) With(manifests ...*Manifest) *Registry {
	c := &Registry{byOp: maps.Clone(r.byOp), byDSL: maps.Clone(r.byDSL)}
	for _, m := range manifests {
		c.byOp[m.Op], c.byDSL[m.DSLName] = m, m
	}
	return c
}

// Lookup returns the manifest for an operator, or nil.
func (r *Registry) Lookup(op string) *Manifest { return r.byOp[op] }

// LookupDSL returns the manifest for a DSL function name, or nil.
func (r *Registry) LookupDSL(name string) *Manifest { return r.byDSL[name] }

// All returns every manifest sorted by DSL name.
func (r *Registry) All() []*Manifest {
	all := make([]*Manifest, 0, len(r.byOp))
	for _, m := range r.byOp {
		all = append(all, m)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].DSLName < all[j].DSLName })
	return all
}

// Param returns the named parameter declaration, or nil.
func (m *Manifest) Param(name string) *Param {
	for i := range m.Params {
		if m.Params[i].Name == name {
			return &m.Params[i]
		}
	}
	return nil
}

func (m *Manifest) check() error {
	var errs []error
	fail := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	if m.ID == "" || m.Binary == "" || m.Op == "" {
		fail("id, binary and algebraic_op are required")
	}
	if !dslName.MatchString(m.DSLName) {
		fail("dsl_name %q must be a name made of letters, digits and '_'", m.DSLName)
	}
	if !slices.Contains(categories, m.Category) {
		fail("unknown category %q", m.Category)
	}
	if !slices.Contains(m.OKExitCodes, 0) {
		fail("ok_exit_codes must include 0")
	}
	if !slices.Contains(outOrders, m.IO.OutputOrder) {
		fail("unknown output_order %q", m.IO.OutputOrder)
	}
	if m.IO.Output == "from_param" {
		if m.Param("delimiter") == nil {
			fail("output_delimiter from_param needs a delimiter parameter")
		}
	} else if m.IO.Output == "from_input" {
		if len(m.IO.Inputs) == 0 {
			fail("output_delimiter from_input needs an input")
		}
	} else if !slices.Contains(delimiters, m.IO.Output) {
		fail("unknown output_delimiter %q", m.IO.Output)
	}
	for _, p := range m.Params {
		if !slices.Contains(paramTypes, p.Type) {
			fail("parameter %q has unknown type %q", p.Name, p.Type)
			continue
		}
		if p.Default != nil {
			if _, err := p.Parse(p.Default); err != nil {
				fail("default of parameter %q: %v", p.Name, err)
			}
		}
	}

	m.findScriptArgParams()

	streamArgs := map[string]bool{}
	for i, in := range m.IO.Inputs {
		if !slices.Contains(inputModes, in.Mode) || !slices.Contains(delimiters, in.Delimiter) {
			fail("input %q has an unknown mode or delimiter", in.Name)
		}
		if in.Mode == "stdin" && i != 0 {
			fail("only the first input can be stdin")
		}
		if in.Mode == "stream_arg" {
			streamArgs["in:"+in.Name] = false
		}
		if in.Order != "" {
			if !orderSpec.MatchString(in.Order) {
				fail("input %q has invalid requires_order %q", in.Name, in.Order)
			} else if p, ok := strings.CutPrefix(in.Order, "param:"); ok && m.Param(p) == nil {
				fail("input %q is ordered by unknown parameter %q", in.Name, p)
			}
		}
	}
	for _, a := range m.Argv {
		if a.If != "" && m.Param(a.If) == nil {
			fail("argv condition on unknown parameter %q", a.If)
		}
		for _, text := range slices.Concat([]string{a.Text}, a.Args, a.Else) {
			for _, match := range Placeholder.FindAllStringSubmatch(text, -1) {
				name, format := match[1], match[2]
				if strings.HasPrefix(name, "in:") {
					if _, ok := streamArgs[name]; !ok {
						fail("argv uses unknown input %q", name)
					}
					streamArgs[name] = true
					continue
				}
				p := m.Param(name)
				if p == nil {
					fail("argv uses unknown parameter %q", name)
					continue
				}
				if !p.Required && p.Default == nil && a.If != name {
					fail("argv uses optional parameter %q without checking it is set", name)
				}
				if format != "" && !slices.Contains(formats[format], p.Type) {
					fail("format %q does not apply to parameter %q", format, name)
				}
				if (p.Type == "command" || p.Type == "workers") && text != match[0] {
					fail("parameter %q must be a whole argument", name)
				}
			}
		}
	}
	for name, used := range streamArgs {
		if !used {
			fail("argv never uses %q", name)
		}
	}
	return errors.Join(errs...)
}

func decodeStrict(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("unexpected data after JSON value")
	}
	return nil
}
