package dsl

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pipesynth/internal/dag"
)

const editable = `# Users and what they spent.
stream users = file("users.tsv") | sort(col=1)   # by id
stream tx    = file("tx.tsv")    | sort(col=1)

join(users, tx)
  | group_sum(key_cols="1,2", val_col=3)   # per user
  | take(10)
  | emit(stdout)
`

func TestApply(t *testing.T) {
	reg := core(t)
	for _, c := range []struct {
		name string
		src  string
		edit Edit
		want string // the lines that change, as they should read
	}{
		{"set parameters", editable,
			Edit{Op: "set", Node: "take", Params: map[string]any{"count": "3"}},
			"  | take(count=3)"},
		{"set keeps the comment", editable,
			Edit{Op: "set", Node: "group_sum", Params: map[string]any{"key_cols": "1,2", "val_col": 3.0, "decimals": "2"}},
			`  | group_sum(key_cols="1,2", val_col=3, decimals=2)   # per user`},
		{"set drops defaults", editable,
			Edit{Op: "set", Node: "users", Params: map[string]any{"col": "1", "numeric": false, "desc": false, "unique": true}},
			`stream users = file("users.tsv") | sort(col=1, unique=true)   # by id`},
		{"set rewires streams", editable,
			Edit{Op: "set", Node: "join", Streams: []string{"tx", "users"}},
			"join(tx, users)"},
		{"insert between stages copies the layout", editable,
			Edit{Op: "insert", Node: "group_sum", To: "take", Fn: "match", Params: map[string]any{"pattern": "a/b", "ignore_case": true}},
			"  | group_sum(key_cols=\"1,2\", val_col=3)   # per user\n  | match(pattern=/a\\/b/, ignore_case=true)\n  | take(10)"},
		{"insert before the output", editable,
			Edit{Op: "insert", Node: "take", Fn: "count"},
			"  | take(10)\n  | count()\n  | emit(stdout)"},
		{"insert at the end of a stream", editable,
			Edit{Op: "insert", Node: "tx", To: "join", Fn: "match", Params: map[string]any{"pattern": `\.`, "invert": true}},
			`stream tx    = file("tx.tsv")    | sort(col=1) | match(pattern=/\./, invert=true)`},
		{"insert on a single-stage stream", "stream s = stdin()\ns | take(1)\n",
			Edit{Op: "insert", Node: "s", To: "take", Fn: "sort"},
			"stream s = stdin() | sort()"},
		{"delete a stage", editable,
			Edit{Op: "delete", Node: "group_sum"},
			"join(users, tx)\n  | take(10)"},
		{"delete keeps the next stage's comment", editable,
			Edit{Op: "delete", Node: "take"},
			"  | group_sum(key_cols=\"1,2\", val_col=3)   # per user\n  | emit(stdout)"},
		{"delete after a stream name", "stream s = stdin()\ns | sort() | take(1)\n",
			Edit{Op: "delete", Node: "sort"},
			"s | take(1)"},
	} {
		got, err := Apply("t.ps", c.src, reg, c.edit)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if !strings.Contains(got, c.want+"\n") {
			t.Errorf("%s: got\n%s\nwant it to contain\n%s", c.name, got, c.want)
		}
		if got == c.src {
			t.Errorf("%s: nothing changed", c.name)
		}
		if _, err := Compile("t.ps", got, reg); err != nil {
			t.Errorf("%s: result does not compile: %v", c.name, err)
		}
	}
}

func TestApplyRefuses(t *testing.T) {
	reg := core(t)
	for _, c := range []struct {
		name, src string
		edit      Edit
		want      string
	}{
		{"broken program", "stdin() | srot()", Edit{Op: "delete", Node: "x"}, "fix the errors"},
		{"result does not compile", editable, Edit{Op: "set", Node: "users", Params: map[string]any{"col": "2"}}, "would not compile: input users must be sorted by column 1"},
		{"unknown parameter", editable, Edit{Op: "set", Node: "take", Params: map[string]any{"n": "1"}}, "take has no parameter n"},
		{"wrong number of streams", editable, Edit{Op: "set", Node: "join", Streams: []string{"tx"}}, "takes 2 stream arguments"},
		{"delete a source", editable, Edit{Op: "delete", Node: "users_file"}, "starts a pipeline"},
		{"delete a join", editable, Edit{Op: "delete", Node: "join"}, "reads 2 streams"},
		{"insert a join", editable, Edit{Op: "insert", Node: "take", Fn: "join"}, "only functions that read one stream"},
		{"insert without a required value", editable, Edit{Op: "insert", Node: "take", Fn: "match"}, "would not compile"},
		{"bad number", editable, Edit{Op: "set", Node: "take", Params: map[string]any{"count": "1e3"}}, "count: must be a number"},
	} {
		got, err := Apply("t.ps", c.src, reg, c.edit)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v and\n%s\nwant an error with %q", c.name, err, got, c.want)
		}
	}
}

// A pipe that touches a conversion the compiler added edits the stage beside it.
func TestApplyAcrossConversions(t *testing.T) {
	reg := core(t)
	src := "dir(\".\")\n  | sort()\n  | take(1)\n"
	g := mustCompile(t, src)
	var conv string
	for _, n := range g.Nodes {
		if n.Adapter {
			conv = n.ID
		}
	}
	if conv == "" {
		t.Fatal("no conversion in the graph")
	}
	got, err := Apply("t.ps", src, reg, Edit{Op: "insert", Node: conv, To: "sort", Fn: "match", Params: map[string]any{"pattern": "x"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := "dir(\".\")\n  | match(pattern=/x/)\n  | sort()\n"; !strings.Contains(got, want) {
		t.Errorf("got\n%s", got)
	}
	if _, err := Apply("t.ps", src, reg, Edit{Op: "set", Node: conv}); err == nil || !strings.Contains(err.Error(), "added by the compiler") {
		t.Errorf("edited a conversion: %v", err)
	}
}

func TestLiteralRoundTrip(t *testing.T) {
	reg := core(t)
	m := reg.LookupDSL("replace")
	for _, c := range []struct{ pattern, replacement, wantPattern string }{
		{`a/b`, `x`, `a/b`},
		{`\d+\.`, `tab\there`, `\d+\.`},
		{`a\/b`, `q"uote`, `a/b`}, // \/ and / match the same
		{`c:\\/d`, `back\slash`, `c:\\/d`},
		{`ünï/cödé`, `ok`, `ünï/cödé`},
	} {
		pat, err := Literal(m.Param("pattern"), c.pattern)
		if err != nil {
			t.Fatal(err)
		}
		rep, err := Literal(m.Param("replacement"), c.replacement)
		if err != nil {
			t.Fatal(err)
		}
		g, err := Compile("t.ps", "stdin() | replace("+pat+", "+rep+")", reg)
		if err != nil {
			t.Errorf("%s %s: %v", pat, rep, err)
			continue
		}
		n := g.Root
		if n.Params["pattern"] != c.wantPattern || n.Params["replacement"] != c.replacement {
			t.Errorf("%q %q came back as %q %q", c.pattern, c.replacement, n.Params["pattern"], n.Params["replacement"])
		}
	}
}

// Every edit at every place in the examples either works or is refused with a
// reason, and setting a stage to its own values changes nothing.
func TestApplyEverywhere(t *testing.T) {
	reg := core(t)
	files, _ := filepath.Glob("../../examples/*.ps")
	if len(files) == 0 {
		t.Fatal("no examples")
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		src := string(data)
		g, pos, err := CompileWithPositions("t.ps", src, reg)
		if err != nil {
			t.Fatal(err)
		}
		before, _ := json.Marshal(g.File())
		for _, n := range g.Nodes {
			if _, ok := pos[n.ID]; !ok {
				continue
			}
			values := map[string]any{}
			for name, v := range n.Params {
				if p := n.Manifest.Param(name); p.Type != "command" {
					values[name] = v
				}
			}
			var streams []string
			ed := &editor{src: src, prog: parse(src, &errorList{}), g: g, pos: pos, reg: reg}
			w, _ := ed.find(n.ID)
			for _, a := range w.stage().args {
				if a.value.kind == valStream {
					streams = append(streams, a.value.data.(string))
				}
			}
			if hasCommand(n) {
				continue
			}
			out, err := Apply("t.ps", src, reg, Edit{Op: "set", Node: n.ID, Streams: streams, Params: values})
			if err != nil {
				t.Errorf("%s: set %s to its own values: %v", file, n.ID, err)
				continue
			}
			g2, err := Compile("t.ps", out, reg)
			if err != nil {
				t.Fatal(err)
			}
			if after, _ := json.Marshal(g2.File()); string(after) != string(before) {
				t.Errorf("%s: setting %s to its own values changed the graph:\n%s", file, n.ID, out)
			}
			if _, err := Apply("t.ps", src, reg, Edit{Op: "delete", Node: n.ID}); err != nil && !strings.Contains(err.Error(), "text") && !strings.Contains(err.Error(), "would not compile") {
				t.Errorf("%s: delete %s: %v", file, n.ID, err)
			}
		}
		for _, n := range g.Nodes {
			for _, in := range n.Inputs {
				if _, err := Apply("t.ps", src, reg, Edit{Op: "insert", Node: in.ID, To: n.ID, Fn: "match", Params: map[string]any{"pattern": "x", "invert": true}}); err != nil {
					t.Errorf("%s: insert on %s -> %s: %v", file, in.ID, n.ID, err)
				}
			}
		}
		if _, err := Apply("t.ps", src, reg, Edit{Op: "insert", Node: g.Root.ID, Fn: "match", Params: map[string]any{"pattern": "x"}}); err != nil {
			t.Errorf("%s: insert before the output: %v", file, err)
		}
	}
}

func hasCommand(n *dag.Node) bool {
	for _, p := range n.Manifest.Params {
		if p.Type == "command" {
			return true
		}
	}
	return false
}

func TestOutline(t *testing.T) {
	src := "stream a = stdin() | sort(col=1)\nstream b = file(\"b\") | sort(col=1)\na | join(b) | take(1)\n"
	_, pos, err := CompileWithPositions("t.ps", src, core(t))
	if err != nil {
		t.Fatal(err)
	}
	streams, args := Outline(src, pos)
	if strings.Join(streams, " ") != "a b" || strings.Join(args["join"], " ") != "b" || len(args["take"]) != 0 || args["take"] == nil {
		t.Errorf("%v %v", streams, args)
	}
}
