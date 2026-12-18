package workbench

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"pipesynth/internal/dsl"
	"pipesynth/internal/registry"
)

func newServer(t *testing.T, path string) *Server {
	t.Helper()
	reg, err := registry.Core()
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(Options{Registry: reg, Path: path, Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// chdir runs the test in a new directory, where programs find their files.
func chdir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chdir(old) })
	return dir
}

// call posts a request with the token and decodes the answer into out.
func call(t *testing.T, s *Server, api string, req request, out any) int {
	t.Helper()
	body, _ := json.Marshal(req)
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:9/api/"+api, bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Workbench-Token", s.Token())
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if out != nil {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatalf("%s: %v: %s", api, err, w.Body.Bytes())
		}
	}
	return w.Code
}

func TestAccess(t *testing.T) {
	s := newServer(t, "")
	for _, c := range []struct {
		name, method, url, token, ctype string
		want                            int
	}{
		{"page", "GET", "http://127.0.0.1:9/?token=" + s.Token(), "", "", 200},
		{"page by name", "GET", "http://localhost:9/?token=" + s.Token(), "", "", 200},
		{"page without token", "GET", "http://127.0.0.1:9/", "", "", 403},
		{"page with wrong token", "GET", "http://127.0.0.1:9/?token=00", "", "", 403},
		{"rebound host", "GET", "http://evil.example:9/?token=" + s.Token(), "", "", 403},
		{"script", "GET", "http://127.0.0.1:9/static/app.js", "", "", 200},
		{"api", "GET", "http://127.0.0.1:9/api/state", s.Token(), "", 200},
		{"api without token", "GET", "http://127.0.0.1:9/api/state", "", "", 403},
		{"api from a form", "POST", "http://127.0.0.1:9/api/save", s.Token(), "text/plain", 415},
		{"api from another host", "GET", "http://evil.example:9/api/state", s.Token(), "", 403},
		{"guide", "GET", "http://127.0.0.1:9/guide", "", "", 200},
		{"guide from another host", "GET", "http://evil.example:9/guide", "", "", 403},
		{"guide's template", "GET", "http://127.0.0.1:9/static/guide.html", "", "", 404},
	} {
		r := httptest.NewRequest(c.method, c.url, strings.NewReader("{}"))
		if c.token != "" {
			r.Header.Set("X-Workbench-Token", c.token)
		}
		if c.ctype != "" {
			r.Header.Set("Content-Type", c.ctype)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("%s: status %d, want %d: %s", c.name, w.Code, c.want, w.Body.String())
		}
		if csp := w.Header().Get("Content-Security-Policy"); w.Code == 200 && !strings.Contains(csp, "default-src 'self'") && !strings.Contains(csp, "default-src 'none'") {
			t.Errorf("%s: no content security policy", c.name)
		}
	}
}

func TestCompile(t *testing.T) {
	s := newServer(t, "")
	var c compiled
	call(t, s, "compile", request{Source: "stdin()\n  | sort(col=2, numeric=true)\n  | take(3)\n"}, &c)
	if !c.OK || c.Root != "take" || len(c.Nodes) != 3 || !strings.HasPrefix(c.Script, "#!/usr/bin/env bash") {
		t.Fatalf("%+v", c)
	}
	sorted := c.Nodes[1]
	if sorted.Fn != "sort" || sorted.Line != 2 || sorted.Col != 5 || !reflect.DeepEqual(sorted.Params, []string{"col=2", "numeric=true"}) || sorted.Order == "" {
		t.Errorf("%+v", sorted)
	}

	call(t, s, "compile", request{Source: "stdin()\n  | srot()\n  | take(x=1)\n"}, &c)
	want := []diagnostic{{2, 5, "unknown function srot; did you mean sort?"}, {3, 10, "take has no parameter x; it takes count"}}
	if c.OK || !reflect.DeepEqual(c.Errors, want) {
		t.Errorf("%+v", c.Errors)
	}
}

// The command line carries the arguments in the boxes, quoted for a shell.
func TestCommand(t *testing.T) {
	chdir(t)
	s := newServer(t, "")
	src := "arg(1, name=\"text\", stdin=true) | match($2 or /a b/) | take($3 or 10) | emit($4 or \"out.txt\")\n"
	for _, c := range []struct {
		args  []string
		want  string
		stdin bool
	}{
		{[]string{"", "", "", ""}, "pipesynth run program.ps", true},
		{[]string{"essay.txt", "", "", ""}, "pipesynth run program.ps essay.txt", false},
		{[]string{"it's here.txt", "$(x)", "", ""}, `pipesynth run program.ps 'it'\''s here.txt' '$(x)'`, false},
		// One that is left out before one that is given gets its default, or - for standard input.
		{[]string{"", "", "3", ""}, "pipesynth run program.ps - 'a b' 3", true},
		{[]string{"-", "", "", ""}, "pipesynth run program.ps -", true},
		{[]string{"a.txt", "-v", "", "-o"}, "pipesynth run program.ps -- a.txt -v 10 -o", false},
	} {
		var got commandLine
		if code := call(t, s, "command", request{Source: src, Args: c.args}, &got); code != 200 || got.Command != c.want || got.Stdin != c.stdin {
			t.Errorf("%q: %d %+v, want %s", c.args, code, got, c.want)
		}
	}
	var got commandLine
	if call(t, s, "command", request{Source: "stdin() | take($1)", Args: []string{""}}, &got); got.Command != "" {
		t.Errorf("a missing value: %+v", got)
	}
	if call(t, s, "command", request{Source: "stdin() | sort()", Args: []string{}}, &got); got.Command != "pipesynth run program.ps" || !got.Stdin {
		t.Errorf("no arguments: %+v", got)
	}
}

// A probe does not write the files that split and emit($n) would.
func TestProbeWritesNothing(t *testing.T) {
	dir := chdir(t)
	s := newServer(t, "")
	src := "stdin() | split(\"by-\", suffix=\".txt\") | emit($1 or \"names.txt\")\n"
	var c compiled
	call(t, s, "compile", request{Source: src}, &c)
	if !c.OK || c.OutputArg != `$1 or "names.txt"` || c.Args != 1 {
		t.Fatalf("%+v", c)
	}
	var p probed
	call(t, s, "probe", request{Source: src, Node: c.Root, Sample: "b\na\nb", Args: []string{""}}, &p)
	if p.Error != "" || p.Count != 2 || !strings.HasSuffix(p.Records[0].Text, "-b.txt") || !reflect.DeepEqual(p.Taps, []string{"by-*.txt"}) {
		t.Errorf("%+v", p)
	}
	if left, _ := os.ReadDir(dir); len(left) > 0 {
		t.Errorf("the probe wrote %v", left)
	}
}

func TestProbe(t *testing.T) {
	dir := chdir(t)
	s := newServer(t, "")
	src := `stream data = stdin() | tee("copy.txt") | sort()
data | take(2) | emit("out.txt")
`
	var c compiled
	call(t, s, "compile", request{Source: src}, &c)
	if !c.OK {
		t.Fatal(c.Errors)
	}

	var p probed
	call(t, s, "probe", request{Source: src, Node: "data", Sample: "c\nb\na"}, &p)
	want := []record{{"a", true, false}, {"b", true, false}, {"c", true, false}}
	if p.Error != "" || p.Count != 3 || p.Bytes != 6 || !reflect.DeepEqual(p.Records, want) || p.Delimiter != "newline" {
		t.Errorf("sorted: %+v", p)
	}
	if !reflect.DeepEqual(p.Taps, []string{"copy.txt"}) {
		t.Errorf("taps %v", p.Taps)
	}
	call(t, s, "probe", request{Source: src, Node: c.Root, Sample: "c\nb\na"}, &p)
	if p.Count != 2 || p.Records[1].Text != "b" {
		t.Errorf("root: %+v", p)
	}
	if left, _ := os.ReadDir(dir); len(left) > 0 {
		t.Errorf("a probe wrote %v", left)
	}

	// NUL-separated output, and a program that does not finish.
	os.WriteFile(filepath.Join(dir, "f"), nil, 0o644)
	call(t, s, "probe", request{Source: `dir(".") | emit(stdout)`, Node: "dir"}, &p)
	if p.Delimiter != "nul" || p.Count != 1 || p.Records[0].Text != "./f" {
		t.Errorf("nul: %+v", p)
	}
	call(t, s, "probe", request{Source: `exec("yes; sleep 60") | emit(stdout)`, Node: "exec"}, &p)
	if !strings.Contains(p.Error, "stopped after 2s") || p.Count == 0 || len(p.Records) != maxRecords {
		t.Errorf("endless: %v, %d records", p.Error, p.Count)
	}

	var failed map[string]string
	if code := call(t, s, "probe", request{Source: "stdin() | srot()", Node: "x"}, &failed); code != 422 || failed["error"] == "" {
		t.Errorf("bad program: %d %v", code, failed)
	}
}

func TestSampler(t *testing.T) {
	s := &sampler{delim: '\n', records: []record{}}
	long := strings.Repeat("x", recordBytes+5)
	total := 0
	for _, chunk := range []string{"a", "b\n\n", long[:10], long[10:] + "\n", "\xff\tz"} {
		s.Write([]byte(chunk))
		total += len(chunk)
	}
	s.finish()
	want := []record{{"ab", true, false}, {"", true, false}, {long[:recordBytes], true, true}, {`\xff` + "\tz", false, false}}
	if !reflect.DeepEqual(s.records, want) || s.count != 4 || s.bytes != int64(total) {
		t.Errorf("%+v %d %d", s.records, s.count, s.bytes)
	}

	s = &sampler{delim: 0}
	s.Write(bytes.Repeat([]byte("r\x00"), 100))
	s.finish()
	if s.count != 100 || len(s.records) != maxRecords {
		t.Errorf("%d records, %d kept", s.count, len(s.records))
	}
}

func TestSaveAndExport(t *testing.T) {
	dir := chdir(t)
	s := newServer(t, "")
	src := "stdin() | sort()\n"
	var res map[string]any
	if code := call(t, s, "save", request{Source: src}, &res); code != 422 {
		t.Errorf("saved without a name: %v", res)
	}
	if code := call(t, s, "save", request{Source: src, Path: "p.txt"}, &res); code != 422 {
		t.Errorf("saved as .txt: %v", res)
	}
	if code := call(t, s, "save", request{Source: src, Path: "p.ps"}, &res); code != 200 {
		t.Fatalf("save: %v", res)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "p.ps")); string(data) != src {
		t.Errorf("saved %q", data)
	}

	var state map[string]any
	r := httptest.NewRequest("GET", "http://127.0.0.1:9/api/state", nil)
	r.Header.Set("X-Workbench-Token", s.Token())
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	json.Unmarshal(w.Body.Bytes(), &state)
	if state["path"] != "p.ps" || state["source"] != src || len(state["functions"].([]any)) < 20 {
		t.Errorf("state after saving: %v %v", state["path"], state["source"])
	}

	if code := call(t, s, "export", request{Source: src, Path: "p.ps"}, &res); code != 422 {
		t.Errorf("exported over the program: %v", res)
	}
	if code := call(t, s, "export", request{Source: "srot()", Path: "p.sh"}, &res); code != 422 {
		t.Errorf("exported a broken program: %v", res)
	}
	if code := call(t, s, "export", request{Source: src, Path: "p.sh"}, &res); code != 200 {
		t.Fatalf("export: %v", res)
	}
	st, err := os.Stat(filepath.Join(dir, "p.sh"))
	if err != nil || st.Mode().Perm()&0o111 == 0 {
		t.Errorf("script: %v %v", st, err)
	}
	if tmp, _ := filepath.Glob(filepath.Join(dir, ".*.tmp")); len(tmp) > 0 {
		t.Errorf("left %v", tmp)
	}
}

func TestEdit(t *testing.T) {
	s := newServer(t, "")
	src := "stream a = stdin() | sort(col=1)\nstream b = file(\"b\") | sort(col=1)\njoin(a, b)\n  | take(5)\n"
	var c compiled
	call(t, s, "compile", request{Source: src}, &c)
	if !reflect.DeepEqual(c.Streams, []string{"a", "b"}) {
		t.Errorf("streams %v", c.Streams)
	}
	for _, n := range c.Nodes {
		switch n.ID {
		case "join":
			if !reflect.DeepEqual(n.Streams, []string{"a", "b"}) || !n.Editable {
				t.Errorf("join: %+v", n)
			}
		case "take":
			if n.Values["count"] != 5.0 || !n.Editable {
				t.Errorf("take: %+v", n)
			}
		}
	}

	var res map[string]string
	edit := request{Source: src, Edit: dsl.Edit{Op: "insert", Node: "join", To: "take", Fn: "match", Params: map[string]any{"pattern": "x"}}}
	if code := call(t, s, "edit", edit, &res); code != 200 || !strings.Contains(res["source"], "join(a, b)\n  | match(pattern=/x/)\n  | take(5)\n") {
		t.Errorf("insert: %d %v", code, res)
	}
	edit = request{Source: src, Edit: dsl.Edit{Op: "delete", Node: "join"}}
	if code := call(t, s, "edit", edit, &res); code != 422 || !strings.Contains(res["error"], "starts its line") {
		t.Errorf("delete join: %d %v", code, res)
	}

	// The fields as the page sends them.
	for _, c := range []struct{ edit, want string }{
		{`{"op": "branch", "node": "join", "name": "joined"}`, "stream joined = join(a, b)\n\njoined\n  | take(5)\n"},
		{`{"op": "insert", "node": "join", "to": "take", "fn": "zip", "streams": ["c"],
		   "new_streams": [{"name": "c", "fn": "file", "params": {"path": "c.txt"}}]}`,
			"stream b = file(\"b\") | sort(col=1)\nstream c = file(path=\"c.txt\")\njoin(a, b)\n  | zip(c)\n  | take(5)\n"},
	} {
		body := `{"source": ` + strconv.Quote(src) + `, "edit": ` + c.edit + `}`
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:9/api/edit", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Workbench-Token", s.Token())
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		res = map[string]string{}
		json.Unmarshal(w.Body.Bytes(), &res)
		if w.Code != 200 || !strings.HasSuffix(res["source"], c.want) {
			t.Errorf("%s: %d %q", c.edit, w.Code, res)
		}
	}
}

// shout is a function that no tool provides.
const shoutProgram = `stdin()
  | take(10)
  | shout(suffix="!") # Every line in capitals.
  | sort()
`

func toolServer(t *testing.T) (*Server, string) {
	t.Helper()
	dir := chdir(t)
	reg, err := registry.Core()
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(Options{Registry: reg, Tools: "tools", Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return s, dir
}

func nodeFor(t *testing.T, c compiled, fn string) node {
	t.Helper()
	for _, n := range c.Nodes {
		if n.Fn == fn {
			return n
		}
	}
	t.Fatalf("no %s node in %+v", fn, c.Nodes)
	return node{}
}

func TestGaps(t *testing.T) {
	s, _ := toolServer(t)
	var c compiled
	call(t, s, "compile", request{Source: shoutProgram}, &c)
	if c.OK || len(c.Gaps) != 1 || c.Gaps[0].Name != "shout" || c.Script != "" {
		t.Fatalf("%+v", c)
	}
	if len(c.Errors) != 1 || c.Errors[0].Line != 3 || !strings.Contains(c.Errors[0].Message, "no tool provides shout yet") {
		t.Errorf("errors: %+v", c.Errors)
	}
	spec := c.Gaps[0].Specs["c"]
	if spec.Function != "shout" || spec.Description != "Every line in capitals." || spec.ScaffoldFile != "ps_shout.c" ||
		len(spec.Params) != 1 || spec.Params[0].Name != "suffix" || c.Gaps[0].Specs["python"].ScaffoldFile != "ps_shout" {
		t.Errorf("spec: %+v", c.Gaps[0].Specs)
	}
	shout, take := nodeFor(t, c, "shout"), nodeFor(t, c, "take")
	if !shout.Gap || take.Gap || shout.Tool != "" || shout.Line != 3 {
		t.Errorf("%+v %+v", shout, take)
	}

	// The pipe into the gap can be probed, the one out of it cannot.
	var p probed
	if code := call(t, s, "probe", request{Source: shoutProgram, Node: take.ID, Sample: "a\nb\n"}, &p); code != 200 || p.Count != 2 {
		t.Errorf("%d %+v", code, p)
	}
	var e map[string]string
	if code := call(t, s, "probe", request{Source: shoutProgram, Node: shout.ID, Sample: "a\n"}, &e); code != 422 || !strings.Contains(e["error"], "has no tool yet") {
		t.Errorf("%d %v", code, e)
	}

	// Other stages can still be edited.
	var out map[string]string
	if code := call(t, s, "edit", request{Source: shoutProgram, Edit: dsl.Edit{Op: "set", Node: take.ID, Params: map[string]any{"count": "3"}}}, &out); code != 200 ||
		!strings.Contains(out["source"], "take(count=3)") {
		t.Errorf("%d %v", code, out)
	}

	// A misspelt name is not called a gap.
	call(t, s, "compile", request{Source: "stdin() | sorrt()\n"}, &c)
	if len(c.Gaps) != 1 || c.Gaps[0].Suggest != "sort" || !strings.Contains(c.Errors[0].Message, "did you mean sort") {
		t.Errorf("%+v", c)
	}
	// Other errors leave no graph.
	call(t, s, "compile", request{Source: "stdin() | shout() | take(count=\"x\")\n"}, &c)
	if len(c.Gaps) != 0 || len(c.Nodes) != 0 {
		t.Errorf("%+v", c)
	}
}

type toolAnswer struct {
	Tool      toolInfo   `json:"tool"`
	Functions []function `json:"functions"`
	OK        bool       `json:"ok"`
	Output    string     `json:"output"`
	Error     string     `json:"error"`
}

func (a toolAnswer) file(t *testing.T, name string) toolFile {
	t.Helper()
	for _, f := range a.Tool.Files {
		if f.Name == name {
			return f
		}
	}
	t.Fatalf("no %s in %+v", name, a.Tool.Files)
	return toolFile{}
}

// implement turns starter code into a tool that writes each line in capitals,
// followed by its suffix.
var implement = map[string][]string{
	"c": {
		"    not_implemented();\n", "",
		"#include <errno.h>", "#include <ctype.h>\n#include <errno.h>",
		"    write_record(rec, len);\n}", "    for (size_t i = 0; i < len; i++) rec[i] = (char)toupper((unsigned char)rec[i]);\n" +
			"    if (fwrite(rec, 1, len, stdout) != len || fputs(opt_suffix, stdout) == EOF || putchar(OUT_DELIM) == EOF) die(\"cannot write\");\n}",
	},
	"python": {
		"    sys.exit(\"ps_shout: not implemented yet\")  # TODO: delete this line once the tool works\n", "",
		"    write_record(rec)\n\n\ndef finish", "    write_record(rec.upper() + args.opt_suffix)\n\n\ndef finish",
	},
}

func TestToolLifecycle(t *testing.T) {
	for _, lang := range []string{"c", "python"} {
		t.Run(lang, func(t *testing.T) {
			need := map[string]string{"c": "cc", "python": "python3"}[lang]
			if _, err := exec.LookPath(need); err != nil {
				t.Skip(need + " is not installed")
			}
			s, dir := toolServer(t)
			var a toolAnswer
			if code := call(t, s, "tool/create", request{Source: shoutProgram, Name: "shout", Lang: lang}, &a); code != 200 {
				t.Fatalf("%d %+v", code, a)
			}
			source := map[string]string{"c": "ps_shout.c", "python": "ps_shout"}[lang]
			want := map[string]string{"c": "unbuilt", "python": "ready"}[lang]
			if a.Tool.Name != "shout" || a.Tool.Dir != filepath.Join("tools", "shout") || a.Tool.State != want || a.Tool.Build == "" {
				t.Errorf("%+v", a.Tool)
			}
			if f := a.file(t, "gap_spec.json"); !f.ReadOnly || !strings.Contains(f.Text, `"gap_id"`) {
				t.Errorf("%+v", f)
			}
			if !slices.ContainsFunc(a.Functions, func(f function) bool { return f.Name == "shout" && f.Custom }) {
				t.Error("shout is not among the functions")
			}
			// Creating it again would overwrite it.
			var e map[string]string
			if code := call(t, s, "tool/create", request{Source: shoutProgram, Name: "shout", Lang: lang}, &e); code != 422 {
				t.Errorf("created twice: %d %v", code, e)
			}

			var c compiled
			call(t, s, "compile", request{Source: shoutProgram}, &c)
			shout := nodeFor(t, c, "shout")
			if !c.OK || len(c.Gaps) != 0 || shout.Gap || shout.Tool != want {
				t.Fatalf("%+v", c)
			}
			if lang == "c" {
				if code := call(t, s, "probe", request{Source: shoutProgram, Node: shout.ID, Sample: "a\n"}, &e); code != 422 || !strings.Contains(e["error"], "not built") {
					t.Errorf("%d %v", code, e)
				}
				// A build failure is reported, not an error.
				broken := strings.Replace(a.file(t, source).Text, "static void die", "static void die(", 1)
				call(t, s, "tool/save", request{Name: "shout", File: source, Text: broken}, &a)
				call(t, s, "tool/build", request{Name: "shout"}, &a)
				if a.OK || !strings.Contains(a.Output, "error") || a.Tool.State != "unbuilt" {
					t.Errorf("broken build: %+v", a)
				}
				call(t, s, "tool/save", request{Name: "shout", File: source, Text: strings.Replace(broken, "die(", "die", 1)}, &a)
			}

			// The starter code refuses to run until it is finished.
			call(t, s, "tool/build", request{Name: "shout"}, &a)
			if !a.OK || a.Tool.State != "ready" {
				t.Fatalf("build: %+v", a)
			}
			var p probed
			call(t, s, "probe", request{Source: shoutProgram, Node: shout.ID, Sample: "b\na\n"}, &p)
			if p.ExitCode == 0 || !strings.Contains(p.Error, "not implemented yet") {
				t.Errorf("%+v", p)
			}

			text := a.file(t, source).Text
			edits := implement[lang]
			for i := 0; i < len(edits); i += 2 {
				if strings.Count(text, edits[i]) != 1 {
					t.Fatalf("%q does not occur once in\n%s", edits[i], text)
				}
				text = strings.Replace(text, edits[i], edits[i+1], 1)
			}
			call(t, s, "tool/save", request{Name: "shout", File: source, Text: text}, &a)
			if lang == "c" && a.Tool.State != "stale" {
				t.Errorf("after saving the source: %s", a.Tool.State)
			}
			call(t, s, "tool/build", request{Name: "shout"}, &a)
			if !a.OK || a.Tool.State != "ready" {
				t.Fatalf("build: %+v", a)
			}
			call(t, s, "compile", request{Source: shoutProgram}, &c)
			call(t, s, "probe", request{Source: shoutProgram, Node: c.Root, Sample: "b\na\n"}, &p)
			if p.ExitCode != 0 || len(p.Records) != 2 || p.Records[0].Text != "A!" || p.Records[1].Text != "B!" {
				t.Errorf("%+v", p)
			}

			// A manifest that does not load is put back.
			manifest := a.file(t, "manifest.json").Text
			if code := call(t, s, "tool/save", request{Name: "shout", File: "manifest.json", Text: "{}"}, &e); code != 422 || !strings.Contains(e["error"], "manifest.json not saved") {
				t.Errorf("%d %v", code, e)
			}
			if data, _ := os.ReadFile(filepath.Join(dir, "tools", "shout", "manifest.json")); string(data) != manifest {
				t.Errorf("manifest was not restored:\n%s", data)
			}
			// Renaming the function in the manifest renames the tool.
			call(t, s, "tool/save", request{Name: "shout", File: "manifest.json", Text: strings.Replace(manifest, `"dsl_name": "shout"`, `"dsl_name": "yell"`, 1)}, &a)
			if a.Tool.Name != "yell" {
				t.Errorf("%+v", a.Tool)
			}
			call(t, s, "compile", request{Source: shoutProgram}, &c)
			if len(c.Gaps) != 1 || c.Gaps[0].Name != "shout" {
				t.Errorf("%+v", c.Gaps)
			}

			// Only the tool's own files can be written, and only custom tools.
			for _, r := range []request{
				{Name: "yell", File: "gap_spec.json", Text: "x"},
				{Name: "yell", File: "../../evil", Text: "x"},
				{Name: "sort", File: "manifest.json", Text: "x"},
				{Name: "nothing", File: "manifest.json", Text: "x"},
			} {
				if code := call(t, s, "tool/save", r, &e); code != 422 {
					t.Errorf("%+v: %d %v", r, code, e)
				}
			}
			if code := call(t, s, "tool/build", request{Name: "sort"}, &e); code != 422 {
				t.Errorf("built sort: %d %v", code, e)
			}

			// A source named like an option is not used.
			spec := filepath.Join(dir, "tools", "shout", "gap_spec.json")
			data, _ := os.ReadFile(spec)
			bad := strings.Replace(string(data), `"scaffold_file": "`+source+`"`, `"scaffold_file": "-oops.c"`, 1)
			os.WriteFile(filepath.Join(dir, "tools", "shout", "-oops.c"), []byte("x"), 0o644)
			if err := os.WriteFile(spec, []byte(bad), 0o644); err != nil || bad == string(data) {
				t.Fatal(err)
			}
			call(t, s, "tool", request{Name: "yell"}, &a.Tool)
			if a.Tool.Files[0].Name != map[string]string{"c": "ps_shout.c", "python": "ps_shout"}[lang] {
				t.Errorf("%+v", a.Tool.Files[0])
			}
		})
	}
}

func TestNoToolsDirectory(t *testing.T) {
	chdir(t)
	s := newServer(t, "")
	var e map[string]string
	if code := call(t, s, "tool/create", request{Source: shoutProgram, Name: "shout", Lang: "c"}, &e); code != 422 || !strings.Contains(e["error"], "-tools") {
		t.Errorf("%d %v", code, e)
	}
}

func TestGuide(t *testing.T) {
	s, dir := toolServer(t)
	r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9/guide", nil)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	page := w.Body.String()
	if w.Code != 200 || w.Header().Get("Content-Security-Policy") != guidePolicy {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
	reg, _ := registry.Core()
	for _, m := range reg.All() {
		if !strings.Contains(page, `id="fn-`+m.DSLName+`"`) {
			t.Errorf("no entry for %s", m.DSLName)
		}
	}
	for _, want := range []string{
		`must be sorted by the column given by left_col`,
		`<code>a | join(b)</code>`, // group intros are markup
		`whole number, at least 0`, // take's count
		`<td><code>pattern</code></td><td>regex, written /like this/</td><td><span class="req">required</span></td>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the guide lacks %q", want)
		}
	}
	if strings.Contains(page, "{{") || strings.Contains(page, "custom tool</span>") {
		t.Error("template text or a custom tool in the guide")
	}
	// Every link inside the page has a target.
	for _, m := range regexp.MustCompile(`href="#([^"]+)"`).FindAllStringSubmatch(page, -1) {
		if !strings.Contains(page, `id="`+m[1]+`"`) {
			t.Errorf("link to #%s goes nowhere", m[1])
		}
	}

	// Custom tools are listed once they exist.
	var a toolAnswer
	call(t, s, "tool/create", request{Source: shoutProgram, Name: "shout", Lang: "python"}, &a)
	page2, err := Guide(s.registry())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(page2), `id="fn-shout"`) || !strings.Contains(string(page2), "custom tools included") {
		t.Errorf("custom tool missing from the guide (tools in %s)", dir)
	}
}

func TestProbeWithArgs(t *testing.T) {
	dir := chdir(t)
	os.WriteFile(filepath.Join(dir, "-one"), []byte("b\na\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "two"), []byte("z\n"), 0o644)
	s := newServer(t, "")
	src := "stream other = arg(2, name=\"more\") | sort()\narg(1) | sort() | zip(other)\n"
	var c compiled
	call(t, s, "compile", request{Source: src}, &c)
	if !c.OK || c.Args != 2 || !reflect.DeepEqual(c.ArgNames, []string{"", "more"}) {
		t.Fatalf("%d arguments, %v", c.Args, c.Errors)
	}

	var p probed
	call(t, s, "probe", request{Source: src, Node: c.Root, Args: []string{"-one", "two"}}, &p)
	if p.Error != "" || p.Count != 2 || p.Records[0].Text != "a\tz" {
		t.Errorf("root: %+v", p)
	}
	// A part that reads only the second file needs no name for the first.
	call(t, s, "probe", request{Source: src, Node: "other", Args: []string{"", "two"}}, &p)
	if p.Error != "" || p.Count != 1 || p.Records[0].Text != "z" {
		t.Errorf("other: %+v", p)
	}
	for _, args := range [][]string{nil, {"-one"}, {"-one", ""}} {
		var e struct{ Error string }
		if code := call(t, s, "probe", request{Source: src, Node: c.Root, Args: args}, &e); code != http.StatusUnprocessableEntity || !strings.Contains(e.Error, "argument") {
			t.Errorf("%q: %d %q", args, code, e.Error)
		}
	}
}

func TestValueArgs(t *testing.T) {
	dir := chdir(t)
	os.WriteFile(filepath.Join(dir, "fruit"), []byte("fig\napple\navocado\n"), 0o644)
	s := newServer(t, "")
	src := "arg(1) | match($2) | sort() | take($3)\n"
	var c compiled
	call(t, s, "compile", request{Source: src}, &c)
	if !c.OK || !reflect.DeepEqual(c.ArgNames, []string{"", "pattern", "count"}) || !reflect.DeepEqual(c.ArgKinds, []string{"path", "regex", "int"}) {
		t.Fatalf("%q %q %v", c.ArgNames, c.ArgKinds, c.Errors)
	}
	// The form shows an argument as the program writes it, and sets it so.
	take := nodeFor(t, c, "take")
	if take.Values["count"] != "$3" || !reflect.DeepEqual(take.Params, []string{"count=$3"}) {
		t.Errorf("take: %+v", take)
	}
	var res map[string]string
	edit := request{Source: "stdin() | take(3)\n", Edit: dsl.Edit{Op: "set", Node: "take", Params: map[string]any{"count": "$1"}}}
	if code := call(t, s, "edit", edit, &res); code != 200 || res["source"] != "stdin() | take(count=$1)\n" {
		t.Errorf("%d %q", code, res)
	}

	var p probed
	call(t, s, "probe", request{Source: src, Node: c.Root, Args: []string{"fruit", "^a", "1"}}, &p)
	if p.Error != "" || p.Count != 1 || p.Records[0].Text != "apple" {
		t.Errorf("root: %+v", p)
	}
	// A pipe before take needs no count; a bad value is reported as the
	// script reports it.
	call(t, s, "probe", request{Source: src, Node: "match", Args: []string{"fruit", "^a", ""}}, &p)
	if p.Error != "" || p.Count != 2 {
		t.Errorf("match: %+v", p)
	}
	call(t, s, "probe", request{Source: src, Node: c.Root, Args: []string{"fruit", "^a", "many"}}, &p)
	if p.ExitCode != 2 || !strings.Contains(p.Error, "COUNT must be a whole number") {
		t.Errorf("bad count: %+v", p)
	}
}

func TestOptionalArgs(t *testing.T) {
	dir := chdir(t)
	os.WriteFile(filepath.Join(dir, "fruit"), []byte("fig\napple\navocado\n"), 0o644)
	s := newServer(t, "")
	src := "arg(1, stdin=true) | sort() | take($2 or 2)\n"
	var c compiled
	call(t, s, "compile", request{Source: src}, &c)
	want := []string{"optional: the sample input if left empty", "optional: 2 if left empty"}
	if !c.OK || !reflect.DeepEqual(c.ArgHints, want) {
		t.Fatalf("%q %v", c.ArgHints, c.Errors)
	}
	if take := nodeFor(t, c, "take"); take.Values["count"] != "$2 or 2" {
		t.Errorf("take: %+v", take)
	}
	// Empty boxes: the sample is the text, and the default is the count.
	var p probed
	call(t, s, "probe", request{Source: src, Node: c.Root, Sample: "c\nb\na\n", Args: []string{"", ""}}, &p)
	if p.Error != "" || p.Count != 2 || p.Records[0].Text != "a" {
		t.Errorf("empty: %+v", p)
	}
	call(t, s, "probe", request{Source: src, Node: c.Root, Sample: "c\nb\na\n", Args: []string{"fruit", "1"}}, &p)
	if p.Error != "" || p.Count != 1 || p.Records[0].Text != "apple" {
		t.Errorf("filled: %+v", p)
	}
}

// New and Open change the program the workbench edits.
func TestOpen(t *testing.T) {
	dir := chdir(t)
	for name, text := range map[string]string{
		"a.ps": "stdin() | sort()\n", "sub/b.ps": "stdin() | count()\n", ".hidden/c.ps": "x", "node_modules/d.ps": "x",
		"notes.txt": "x", "sub/deep/1/2/3/e.ps": "x",
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	other := t.TempDir()
	for _, name := range []string{"z.ps", "y.ps"} {
		os.WriteFile(filepath.Join(other, name), []byte("stdin()\n"), 0o644)
	}
	s := newServer(t, "a.ps")
	var listed struct {
		Files   []string `json:"files"`
		Current string   `json:"current"`
	}
	call(t, s, "files", request{}, &listed)
	if want := []string{"a.ps", "sub/b.ps"}; !reflect.DeepEqual(listed.Files, want) || listed.Current != "a.ps" {
		t.Errorf("listed %+v", listed)
	}

	var st struct {
		Path, Source string
		Exists       bool
	}
	if code := call(t, s, "open", request{Path: "sub/b.ps"}, nil); code != 200 {
		t.Fatalf("open: %d", code)
	}
	if call(t, s, "state", request{}, &st); st.Path != "sub/b.ps" || st.Source != "stdin() | count()\n" || !st.Exists {
		t.Errorf("after open: %+v", st)
	}
	// A save now goes to the opened program.
	call(t, s, "save", request{Source: "stdin() | take(1)\n"}, nil)
	if data, _ := os.ReadFile(filepath.Join(dir, "sub/b.ps")); string(data) != "stdin() | take(1)\n" {
		t.Errorf("saved %q", data)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "a.ps")); string(data) != "stdin() | sort()\n" {
		t.Errorf("the first program changed: %q", data)
	}

	// A program somewhere else can be opened by name, and its neighbours are then listed too.
	away := filepath.Join(other, "z.ps")
	call(t, s, "open", request{Path: away}, nil)
	call(t, s, "files", request{}, &listed)
	if want := []string{filepath.Join(other, "y.ps"), away, "a.ps", "sub/b.ps"}; !reflect.DeepEqual(listed.Files, want) {
		t.Errorf("listed %v, want %v", listed.Files, want)
	}

	// What cannot be opened leaves the program as it is.
	for _, bad := range []string{"notes.txt", "missing.ps", "sub"} {
		if code := call(t, s, "open", request{Path: bad}, nil); code == 200 {
			t.Errorf("opened %s", bad)
		}
	}
	os.Mkdir(filepath.Join(dir, "folder.ps"), 0o755)
	if code := call(t, s, "open", request{Path: "folder.ps"}, nil); code == 200 {
		t.Error("opened a folder")
	}
	if call(t, s, "state", request{}, &st); st.Path != away {
		t.Errorf("after refusals: %+v", st)
	}

	// New: no file until it is saved, and the save asks for a name.
	call(t, s, "open", request{Path: ""}, nil)
	if call(t, s, "state", request{}, &st); st.Path != "" || st.Exists || st.Source != "" {
		t.Errorf("after new: %+v", st)
	}
	if code := call(t, s, "save", request{Source: "stdin()\n"}, nil); code == 200 {
		t.Error("a new program was saved without a name")
	}
	if code := call(t, s, "save", request{Source: "stdin()\n", Path: "new.ps"}, nil); code != 200 {
		t.Errorf("save as: %d", code)
	}
}

// The page is told the version, and carries the credit.
func TestAbout(t *testing.T) {
	reg, err := registry.Core()
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(Options{Registry: reg, Timeout: time.Second, Version: "v9.8.7"})
	if err != nil {
		t.Fatal(err)
	}
	var st struct{ Version string }
	if call(t, s, "state", request{}, &st); st.Version != "v9.8.7" {
		t.Errorf("version %q", st.Version)
	}
	page, err := static.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	guide, err := Guide(reg)
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"page": string(page), "guide": string(guide)} {
		for _, want := range []string{"Created by Charles Finch - Fragillidae Software", "MIT License", "GNU core utilities"} {
			if !strings.Contains(text, want) {
				t.Errorf("the %s lacks %q", name, want)
			}
		}
	}
}
