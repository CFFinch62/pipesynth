package registry

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestCoreCoversPhase1Tools(t *testing.T) {
	r, err := Core()
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, m := range r.All() {
		have[m.Binary] = true
		for _, b := range m.ExtraBinaries {
			have[b] = true
		}
	}
	for _, tool := range strings.Fields("grep sed awk cut paste join sort uniq comm tr wc head tail tee find xargs bc sha256sum column tsort") {
		if !have[tool] {
			t.Errorf("no manifest uses %s", tool)
		}
	}
}

// The published schema must list the same values the loader accepts.
func TestSchemaMatchesLoader(t *testing.T) {
	data, err := os.ReadFile("tool_manifest.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Defs map[string]struct {
			Enum []string `json:"enum"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][]string{
		"category": categories, "delimiter": delimiters, "input_mode": inputModes,
		"param_type": paramTypes, "output_order": outOrders,
	} {
		if got := schema.Defs[name].Enum; !slices.Equal(got, want) {
			t.Errorf("%s: schema has %v, loader has %v", name, got, want)
		}
	}
}

func TestLoadRejectsBadManifests(t *testing.T) {
	const good = `{"id":"x","binary":"x","package":"","category":"filter","algebraic_op":"X","dsl_name":"x","description":"",
		"params":[{"name":"p","type":"string","required":true}],
		"io_contract":{"inputs":[{"name":"in","mode":"stdin","delimiter":"newline"}],"output_delimiter":"newline","output_order":"none","stateless_row":true},
		"complexity":{"time":"O(N)","memory":"O(1)","spawn_cost_weight":1},"ok_exit_codes":[0],"argv":["{{p}}"]}`
	wrap := func(s string) []byte { return []byte(`{"version":"2.0.0","manifests":[` + s + `]}`) }
	if _, err := Load(wrap(good)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ old, new, want string }{
		{`"{{p}}"`, `"{{q}}"`, "unknown parameter"},
		{`"{{p}}"`, `"{{in:in}}"`, "unknown input"},
		{`"{{p}}"`, `{"if":"q","args":[]}`, "unknown parameter"},
		{`,"required":true`, ``, "without checking"},
		{`"stdin"`, `"stream_arg"`, "never uses"},
		{`[0]`, `[1]`, "must include 0"},
		{`"filter"`, `"filtre"`, "unknown category"},
		{`"binary"`, `"binray"`, "unknown field"},
	} {
		_, err := Load(wrap(strings.Replace(good, c.old, c.new, 1)))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s -> %s: got error %v, want %q", c.old, c.new, err, c.want)
		}
	}
	if _, err := Load(wrap(good + "," + good)); err == nil {
		t.Error("duplicate manifest accepted")
	}
}

func TestParamParse(t *testing.T) {
	for _, c := range []struct {
		typ string
		in  any
		out any // nil means rejected
	}{
		{"int", 3.0, 3}, {"int", 0.0, nil}, {"int", 1.5, nil}, {"int", "3", nil},
		{"bool", true, true}, {"bool", "true", nil},
		{"regex", "a/b", "a/b"}, {"regex", "", nil}, {"regex", "a\nb", nil}, {"regex", `a\`, nil}, {"regex", `a\\`, `a\\`},
		{"path", "-rf", "./-rf"}, {"path", "-", "./-"}, {"path", "a\x00b", nil},
		{"columns", "1,3-5", "1,3-5"}, {"columns", "2-", "2-"}, {"columns", "0", nil}, {"columns", "1;id", nil},
		{"column_list", "1,2", "1,2"}, {"column_list", "1-2", nil},
		{"char", ":", ":"}, {"char", "::", nil},
		{"workers", "auto", "auto"}, {"workers", 4.0, 4}, {"workers", 0.0, nil},
		{"command", []any{"echo", "a b"}, []string{"echo", "a b"}}, {"command", "echo hi", nil}, {"command", []any{}, nil},
	} {
		p := Param{Name: "p", Type: c.typ}
		got, err := p.Parse(c.in)
		if c.out == nil && err == nil {
			t.Errorf("%s accepted %#v", c.typ, c.in)
		} else if c.out != nil && !reflect.DeepEqual(got, c.out) {
			t.Errorf("%s %#v: got %#v (%v), want %#v", c.typ, c.in, got, err, c.out)
		}
	}
}
