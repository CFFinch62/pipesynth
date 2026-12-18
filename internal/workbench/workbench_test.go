package workbench

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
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
		if w.Code == 200 && !strings.Contains(w.Header().Get("Content-Security-Policy"), "default-src 'self'") {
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
	if code := call(t, s, "edit", edit, &res); code != 422 || !strings.Contains(res["error"], "reads 2 streams") {
		t.Errorf("delete join: %d %v", code, res)
	}
}
