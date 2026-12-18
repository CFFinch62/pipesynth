package registry

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"pipesynth/internal/shell"
)

var (
	columnsRE    = regexp.MustCompile(`^([1-9]\d*(-([1-9]\d*)?)?|-[1-9]\d*)(,([1-9]\d*(-([1-9]\d*)?)?|-[1-9]\d*))*$`)
	columnListRE = regexp.MustCompile(`^[1-9]\d*(,[1-9]\d*)*$`)
)

// Parse checks a JSON value against the declared type and returns it as a
// string, int, bool or []string.
func (p *Param) Parse(v any) (any, error) {
	if arg, ok := AsScriptArg(v); ok {
		switch {
		case !p.atRun:
			return nil, errors.New("must be written in the program; it cannot be given when the script runs")
		case arg.Index < 1 || arg.Index > MaxScriptArgs:
			return nil, fmt.Errorf("names an argument that is not from 1 to %d", MaxScriptArgs)
		}
		if arg.Default != nil {
			if n, isInt := arg.Default.(int); isInt { // as Parse returned it before
				arg.Default = float64(n)
			}
			def, err := p.parseFixed(arg.Default)
			if err != nil {
				return nil, fmt.Errorf("has a default that %w", err)
			}
			arg.Default = def
		}
		return arg, nil
	}
	return p.parseFixed(v)
}

// parseFixed checks a value that is written in the program.
func (p *Param) parseFixed(v any) (any, error) {
	switch p.Type {
	case "bool":
		if b, ok := v.(bool); ok {
			return b, nil
		}
		return nil, errors.New("must be true or false")
	case "int", "column":
		return p.parseInt(v)
	case "number":
		if f, ok := v.(float64); ok {
			return f, nil
		}
		return nil, errors.New("must be a number")
	case "workers":
		if v == "auto" {
			return "auto", nil
		}
		n, err := p.parseInt(v)
		if err != nil {
			return nil, errors.New(`must be "auto" or a positive integer`)
		}
		return n, nil
	case "command":
		return parseCommand(v)
	}

	s, ok := v.(string)
	if !ok {
		return nil, errors.New("must be a string")
	}
	if strings.ContainsRune(s, 0) {
		return nil, errors.New("must not contain a NUL byte")
	}
	switch p.Type {
	case "regex":
		if s == "" || strings.Contains(s, "\n") {
			return nil, errors.New("must be a non-empty single-line pattern")
		}
		if trailingBackslash(s) {
			return nil, errors.New("must not end with an unpaired backslash")
		}
	case "string":
		if strings.Contains(s, "\n") || trailingBackslash(s) {
			return nil, errors.New("must be a single line without an unpaired trailing backslash")
		}
	case "awk":
		if strings.TrimSpace(s) == "" {
			return nil, errors.New("must not be empty")
		}
	case "char":
		if len(s) != 1 || s == "\n" {
			return nil, errors.New("must be a single byte other than newline")
		}
	case "path":
		if s == "" {
			return nil, errors.New("must not be empty")
		}
		if s[0] == '-' { // keep tools from reading it as an option or as stdin
			s = "./" + s
		}
	case "columns":
		if !columnsRE.MatchString(s) {
			return nil, errors.New(`must be a column selection such as "1,3-5" or "2-"`)
		}
	case "column_list":
		if !columnListRE.MatchString(s) {
			return nil, errors.New(`must be a list of columns such as "1,3"`)
		}
	case "enum":
		if !slices.Contains(p.Enum, s) {
			return nil, fmt.Errorf("must be one of %s", strings.Join(p.Enum, ", "))
		}
	}
	return s, nil
}

// AsScriptArg recognizes a ScriptArg, also in the form a JSON graph has it:
// {"arg": 2}, or {"arg": 2, "default": 10}.
func AsScriptArg(v any) (ScriptArg, bool) {
	switch v := v.(type) {
	case ScriptArg:
		return v, true
	case map[string]any:
		f, ok := v["arg"].(float64)
		def, hasDefault := v["default"]
		if n := len(v); ok && f == math.Trunc(f) && math.Abs(f) < 1<<31 && (n == 1 || n == 2 && hasDefault && def != nil) {
			return ScriptArg{Index: int(f), Default: def}, true
		}
	}
	return ScriptArg{}, false
}

// Var is the shell word for the value of a script argument, once the script
// has checked it.
func (a ScriptArg) Var() string { return fmt.Sprintf(`"$arg%d"`, a.Index) }

// JSON returns the argument as a JSON graph writes it.
func (a ScriptArg) JSON() map[string]any {
	m := map[string]any{"arg": float64(a.Index)}
	switch d := a.Default.(type) {
	case nil:
	case int:
		m["default"] = float64(d)
	default:
		m["default"] = d
	}
	return m
}

func (p *Param) parseInt(v any) (any, error) {
	f, ok := v.(float64) // encoding/json decodes every number as float64
	if !ok || f != math.Trunc(f) || math.Abs(f) > 1<<53 {
		return nil, errors.New("must be an integer")
	}
	n, lowest := int(f), 1
	if p.Min != nil {
		lowest = *p.Min
	}
	if n < lowest {
		return nil, fmt.Errorf("must be at least %d", lowest)
	}
	return n, nil
}

func parseCommand(v any) (any, error) {
	list, ok := v.([]any)
	if !ok || len(list) == 0 {
		return nil, errors.New(`must be a non-empty list of words such as ["gzip", "-k"]`)
	}
	words := make([]string, len(list))
	for i, item := range list {
		s, ok := item.(string)
		if !ok || strings.ContainsRune(s, 0) || (i == 0 && s == "") {
			return nil, errors.New("must contain only strings without NUL bytes")
		}
		words[i] = s
	}
	return words, nil
}

// Command renders the manifest as shell words. params must already be parsed,
// and inputs maps each stream_arg input to a ready-quoted shell word.
func (m *Manifest) Command(params map[string]any, inputs map[string]string) []string {
	words := []string{shell.Quote(m.Binary)}
	for _, a := range m.Argv {
		texts := []string{a.Text}
		if a.If != "" {
			texts = a.Else
			if v, set := params[a.If]; set && v != false {
				texts = a.Args
			}
		}
		for _, text := range texts {
			words = append(words, m.word(text, params, inputs)...)
		}
	}
	return words
}

func (m *Manifest) word(text string, params map[string]any, inputs map[string]string) []string {
	if match := Placeholder.FindStringSubmatch(text); match != nil && match[0] == text {
		if in, ok := strings.CutPrefix(match[1], "in:"); ok {
			return []string{inputs[in]}
		}
		switch v := params[match[1]].(type) {
		case ScriptArg:
			if match[2] == "" {
				return []string{v.Var()}
			}
		case []string:
			quoted := make([]string, len(v))
			for i, w := range v {
				quoted[i] = shell.Quote(w)
			}
			return quoted
		case string:
			if v == "auto" && m.Param(match[1]).Type == "workers" {
				return []string{`"$(nproc)"`}
			}
		}
	}
	// Fixed text is quoted; a script argument is spliced in between as "$argN",
	// which the shell joins to its neighbours as one word.
	var word, fixed strings.Builder
	rest := text
	for _, loc := range Placeholder.FindAllStringSubmatchIndex(text, -1) {
		fixed.WriteString(text[len(text)-len(rest) : loc[0]])
		name, how := text[loc[2]:loc[3]], ""
		if loc[4] >= 0 {
			how = text[loc[4]:loc[5]]
		}
		if arg, ok := params[name].(ScriptArg); ok {
			if fixed.Len() > 0 {
				word.WriteString(shell.Quote(fixed.String()))
				fixed.Reset()
			}
			word.WriteString(arg.Var())
		} else {
			fixed.WriteString(format(params[name], how))
		}
		rest = text[loc[1]:]
	}
	fixed.WriteString(rest)
	if fixed.Len() > 0 || word.Len() == 0 {
		word.WriteString(shell.Quote(fixed.String()))
	}
	return []string{word.String()}
}

func format(v any, how string) string {
	if f, ok := v.(float64); ok { // Sprint would write large numbers as 1e+06
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	s, ok := v.(string)
	if !ok {
		return fmt.Sprint(v)
	}
	switch how {
	case "sed": // the s/// delimiter must not end the expression early
		return escapeSlashes(s)
	case "awk": // "1,3" becomes $1 OFS $3, usable both as output and as a key
		return "$" + strings.ReplaceAll(s, ",", " OFS $")
	case "awkfs": // a lone space or backslash is special to awk's FS
		switch s {
		case " ":
			return "[ ]"
		case `\`:
			return `[\\\\]`
		}
	}
	return s
}

func escapeSlashes(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\\' && i+1 < len(s):
			b.WriteByte(s[i])
			i++
		case s[i] == '/':
			b.WriteByte('\\')
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func trailingBackslash(s string) bool {
	n := len(s) - len(strings.TrimRight(s, `\`))
	return n%2 == 1
}

// TypeLabel describes the parameter for help output.
func (p *Param) TypeLabel() string {
	label := p.Name + ":" + p.Type
	switch d := p.Default.(type) {
	case nil:
		if !p.Required {
			label += "?"
		}
	case string:
		label += "=" + strconv.Quote(d)
	default:
		label += "=" + fmt.Sprint(d)
	}
	return label
}
