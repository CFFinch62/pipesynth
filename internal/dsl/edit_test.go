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
		{"insert a stage that reads another stream", editable,
			Edit{Op: "insert", Node: "group_sum", To: "take", Fn: "zip", Streams: []string{"users"}},
			"  | group_sum(key_cols=\"1,2\", val_col=3)   # per user\n  | zip(users)\n  | take(10)"},
		{"insert with a new stream", "# Known names.\nstdin()\n  | sort()\n  | take(5)\n",
			Edit{Op: "insert", Node: "sort", To: "take", Fn: "filter_by_set", Streams: []string{"names"},
				NewStreams: []NewStream{{Name: "names", Fn: "file", Params: map[string]any{"path": "names.txt"}}}},
			"# Known names.\nstream names = file(path=\"names.txt\")\n\nstdin()\n  | sort()\n  | filter_by_set(names)\n  | take(5)"},
		{"a new stream goes after the others", editable,
			Edit{Op: "insert", Node: "take", Fn: "zip", Streams: []string{"extra"},
				NewStreams: []NewStream{{Name: "extra", Fn: "stdin"}}},
			"stream tx    = file(\"tx.tsv\")    | sort(col=1)\nstream extra = stdin()\n\njoin(users, tx)"},
		{"branch a pipeline", "stdin()\n  | sort()   # all\n  | uniq()\n  | emit(stdout)\n",
			Edit{Op: "branch", Node: "sort", Name: "sorted"},
			"stream sorted = stdin()\n  | sort()   # all\n\nsorted\n  | uniq()\n  | emit(stdout)"},
		{"branch a line", "stdin() | sort() | uniq() # done\n",
			Edit{Op: "branch", Node: "sort", Name: "sorted"},
			"stream sorted = stdin() | sort()\nsorted | uniq() # done"},
		{"branch inside a stream", editable,
			Edit{Op: "branch", Node: "users_file", Name: "raw"},
			"stream raw = file(\"users.tsv\")\nstream users = raw | sort(col=1)   # by id"},
		{"branch where a line ends with a pipe", "stdin() | # all of it\n  sort()\n",
			Edit{Op: "branch", Node: "stdin", Name: "input"},
			"stream input = stdin() # all of it\n\ninput |\n  sort()"},
		{"branch before emit", "stdin()\n  | sort()\n  | emit(stdout)\n",
			Edit{Op: "branch", Node: "sort", Name: "sorted"},
			"stream sorted = stdin()\n  | sort()\n\nsorted\n  | emit(stdout)"},
		{"branch at the output", "stdin() | sort()\n",
			Edit{Op: "branch", Node: "sort", Name: "sorted"},
			"stream sorted = stdin() | sort()\n\nsorted"},
		{"delete a stage that reads another stream", "stream s = stdin()\nfile(\"a\") | filter_by_set(s) | zip(s) | take(1)\n",
			Edit{Op: "delete", Node: "filter_by_set"},
			"file(\"a\") | zip(s) | take(1)"},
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
		{"delete a join", editable, Edit{Op: "delete", Node: "join"}, "starts its line"},
		{"delete the last reader of a stream", "stream s = stdin()\nfile(\"a\") | filter_by_set(s)\n", Edit{Op: "delete", Node: "filter_by_set"}, "stream s is never used"},
		{"insert a join without its stream", editable, Edit{Op: "insert", Node: "take", Fn: "join"}, "reads the pipe and 1 more stream(s), not 0"},
		{"insert a source", editable, Edit{Op: "insert", Node: "take", Fn: "file"}, "starts a pipeline"},
		{"new stream not read", editable, Edit{Op: "insert", Node: "take", Fn: "zip", Streams: []string{"users"},
			NewStreams: []NewStream{{Name: "x", Fn: "stdin"}}}, "x is not read by zip"},
		{"new stream without a source", editable, Edit{Op: "insert", Node: "take", Fn: "zip", Streams: []string{"x"},
			NewStreams: []NewStream{{Name: "x", Fn: "sort"}}}, "starts with a source"},
		{"new stream named twice", editable, Edit{Op: "insert", Node: "take", Fn: "zip", Streams: []string{"x"},
			NewStreams: []NewStream{{Name: "x", Fn: "stdin"}, {Name: "x", Fn: "stdin"}}}, "two new streams are called x"},
		{"stream defined later", "stream a = stdin() | take(1)\nstream s = file(\"x\")\nzip(a, s)\n",
			Edit{Op: "insert", Node: "a", To: "zip", Fn: "zip", Streams: []string{"s"}}, "not defined yet"},
		{"branch to a used name", editable, Edit{Op: "branch", Node: "group_sum", Name: "users"}, "already defined on line 2"},
		{"branch to a function's name", editable, Edit{Op: "branch", Node: "group_sum", Name: "sort"}, "sort is a function"},
		{"branch to a bad name", editable, Edit{Op: "branch", Node: "group_sum", Name: "2x"}, "cannot name a stream"},
		{"branch to a reserved name", editable, Edit{Op: "branch", Node: "group_sum", Name: "emit"}, "reserved"},
		{"branch a stream's end", editable, Edit{Op: "branch", Node: "users", Name: "u"}, "already the stream users"},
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
		// Naming a pipe changes no data.
		for _, n := range g.Nodes {
			if _, ok := pos[n.ID]; !ok {
				continue
			}
			out, err := Apply("t.ps", src, reg, Edit{Op: "branch", Node: n.ID, Name: "branched"})
			if err != nil {
				if !strings.Contains(err.Error(), "already the stream") {
					t.Errorf("%s: branch after %s: %v", file, n.ID, err)
				}
				continue
			}
			g2, err := Compile("t.ps", out, reg)
			if err != nil {
				t.Fatal(err)
			}
			if a, b := dataflow(g.Root), dataflow(g2.Root); a != b || g.Output != g2.Output {
				t.Errorf("%s: branch after %s changed the graph:\n%s\n%s\n%s", file, n.ID, out, a, b)
			}
		}
	}
}

// dataflow describes what a node computes, without node ids.
func dataflow(n *dag.Node) string {
	params, _ := json.Marshal(n.Params)
	s := n.Manifest.Op + string(params) + "("
	for i, in := range n.Inputs {
		if i > 0 {
			s += ", "
		}
		s += dataflow(in)
	}
	return s + ")"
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
