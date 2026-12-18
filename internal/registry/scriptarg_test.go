package registry

import (
	"strings"
	"testing"
)

// Only a value that cannot change what the compiler builds, and cannot be read
// as code where the command puts it, may be given when the script runs.
func TestTakesScriptArg(t *testing.T) {
	reg, err := Core()
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{
		"take.count":         true, // a number that is a word of its own
		"skip.start_line":    true, // a number inside a word: +N
		"group_sum.decimals": true, // a number inside an awk program
		"match.pattern":      true,
		"extract.pattern":    true,
		"tr.set1":            true,
		"dir.root":           true,
		"dir.glob":           true,
		"file.path":          true,
		"tee.tap_path":       true,

		"replace.pattern":     false, // inside a sed expression, where / ends it
		"replace.replacement": false,
		"select.predicate":    false, // awk code
		"exec.command":        false, // shell code
		"parallel.command":    false,
		"sort.col":            false, // decides the order the compiler tracks
		"cut.columns":         false,
		"cut.delimiter":       false,
		"match.ignore_case":   false,
		"file.delimiter":      false,
		"arg.index":           false, // not part of any command
		"arg.name":            false,
		"sha256.workers":      false,
	} {
		fn, param, _ := strings.Cut(name, ".")
		m := reg.LookupDSL(fn)
		if m == nil || m.Param(param) == nil {
			t.Fatalf("no parameter %s", name)
		}
		p := m.Param(param)
		if p.TakesScriptArg() != want {
			t.Errorf("%s: TakesScriptArg is %v", name, !want)
		}
		// Both forms of the value: from a program, and from a JSON graph.
		for _, v := range []any{ScriptArg{Index: 2}, map[string]any{"arg": 2.0}} {
			got, err := p.Parse(v)
			if want && (err != nil || got != ScriptArg{Index: 2}) {
				t.Errorf("%s: %v %v", name, got, err)
			}
			if !want && (err == nil || !strings.Contains(err.Error(), "cannot be given when the script runs")) {
				t.Errorf("%s: %v %v", name, got, err)
			}
		}
	}
	count := reg.LookupDSL("take").Param("count")
	for _, v := range []any{ScriptArg{Index: 0}, ScriptArg{Index: MaxScriptArgs + 1}, map[string]any{"arg": 1.5}, map[string]any{"arg": 1.0, "x": 1.0}, map[string]any{"arg": "1"}} {
		if got, err := count.Parse(v); err == nil {
			t.Errorf("accepted %v as %v", v, got)
		}
	}
}

func TestCommandWithScriptArgs(t *testing.T) {
	reg, err := Core()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		fn     string
		params map[string]any
		want   string
	}{
		{"take", map[string]any{"count": ScriptArg{Index: 3}}, `head -n "$arg3"`},
		{"skip", map[string]any{"start_line": ScriptArg{Index: 12}}, `tail -n +"$arg12"`},
		{"match", map[string]any{"pattern": ScriptArg{Index: 1}, "ignore_case": true}, `grep -aE -i -e "$arg1"`},
		{"tr", map[string]any{"set1": ScriptArg{Index: 1}, "set2": "it's"}, `tr -- "$arg1" 'it'\''s'`},
	} {
		m := reg.LookupDSL(c.fn)
		if got := strings.Join(m.Command(c.params, nil), " "); got != c.want {
			t.Errorf("%s: got %s, want %s", c.fn, got, c.want)
		}
	}
	// Inside an awk program the value is spliced between quoted pieces.
	sum := strings.Join(reg.LookupDSL("group_sum").Command(map[string]any{"key_cols": "1", "val_col": 2, "decimals": ScriptArg{Index: 1}}, nil), " ")
	if !strings.Contains(sum, `'"$arg1"'`) || strings.Count(sum, "$arg1") != 1 {
		t.Errorf("group_sum: %s", sum)
	}
}
