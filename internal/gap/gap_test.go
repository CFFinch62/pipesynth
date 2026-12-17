package gap

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"pipesynth/internal/dsl"
	"pipesynth/internal/emit"
	"pipesynth/internal/registry"
)

func core(t *testing.T) *registry.Registry {
	t.Helper()
	reg, err := registry.Core()
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

// generate writes the tools a program lacks and returns their parent directory.
func generate(t *testing.T, src, lang string) (string, []Tool) {
	t.Helper()
	gaps, err := dsl.FindGaps("t.ps", src, core(t))
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "tools")
	tools, err := Write(dir, lang, gaps)
	if err != nil {
		t.Fatal(err)
	}
	return dir, tools
}

// finish removes the "not implemented" guard, applies edits to the source and
// compiles it if needed. It returns the executable.
func finish(t *testing.T, tool Tool, edits ...string) string {
	t.Helper()
	path := filepath.Join(tool.Dir, tool.Files[0])
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, line := range strings.SplitAfter(string(data), "\n") {
		if strings.HasPrefix(line, "    not_implemented();") || strings.Contains(line, "sys.exit(") {
			continue
		}
		lines = append(lines, line)
	}
	src := strings.Join(lines, "")
	// The guard function goes too, as its TODO says.
	if i := strings.Index(src, "/* TODO: delete this function"); i >= 0 {
		end := strings.Index(src[i:], "}\n")
		src = src[:i] + src[i+end+3:]
	}
	for i := 0; i < len(edits); i += 2 {
		if strings.Count(src, edits[i]) != 1 {
			t.Fatalf("%q does not occur once in\n%s", edits[i], src)
		}
		src = strings.Replace(src, edits[i], edits[i+1], 1)
	}
	if err := os.WriteFile(path, []byte(src), 0o755); err != nil {
		t.Fatal(err)
	}
	return compile(t, tool)
}

func compile(t *testing.T, tool Tool) string {
	t.Helper()
	exe := filepath.Join(tool.Dir, strings.TrimSuffix(tool.Files[0], ".c"))
	if tool.Build == "" {
		return exe
	}
	// The documented command must work, and warnings count as errors here.
	cmd := exec.Command("sh", "-c", tool.Build+" -Wpedantic -Werror")
	cmd.Dir = tool.Dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", tool.Build, err, out)
	}
	return exe
}

func run(t *testing.T, stdin, exe string, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(exe, args...)
	cmd.Stdin = strings.NewReader(stdin)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		if _, ok := err.(*exec.ExitError); !ok {
			t.Fatal(err)
		}
	}
	return out.String(), errOut.String(), cmd.ProcessState.ExitCode()
}

func eachLanguage(t *testing.T, f func(t *testing.T, lang string)) {
	for lang := range Languages {
		t.Run(lang, func(t *testing.T) { f(t, lang) })
	}
}

// Starter code must compile for every shape of function, including names that
// mean something in C or Python, and must refuse to run until it is finished.
func TestScaffoldsCompileAndRefuse(t *testing.T) {
	for _, src := range []string{
		`stdin() | foo()`,
		`foo() | sort()`,
		`dir(".") | foo(on=true) | sha256()`,
		"stream b = stdin() | sort()\nstream c = b | cut(\"1\")\nfoo(b, c, b, 1, 2.5, \"s\", /r/i)",
		`stdin() | main(int=1, errno=2, NULL="x", lambda=0.5, class=true, _=1, stdin=/x/, EOF=3, help="h")`,
		"stream a = stdin() | foo(x=1, y=2.5, z=\"s\", r=/r/)\na | foo() # 'tis \"a\" */ /* ??/ % \\ {{.}} \xff",
	} {
		eachLanguage(t, func(t *testing.T, lang string) {
			_, tools := generate(t, src, lang)
			for _, tool := range tools {
				exe := compile(t, tool)
				args := requiredArgs(t, tool)
				_, errOut, code := run(t, "x\n", exe, args...)
				if code != 1 || !strings.Contains(errOut, "not implemented yet") {
					t.Errorf("%s\nunfinished tool %v: exit %d, stderr %q", src, args, code, errOut)
				}
				finish(t, tool)
				if _, errOut, code := run(t, "x\n", exe, args...); code != 0 {
					t.Errorf("%s\nfinished tool %v: exit %d, stderr %q", src, args, code, errOut)
				}
			}
		})
	}
}

// requiredArgs builds a valid command line from the generated manifest, the way
// a compiled script would.
func requiredArgs(t *testing.T, tool Tool) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(tool.Dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file registry.File
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	var args []string
	for _, a := range file.Manifests[0].Argv {
		for _, text := range append([]string{a.Text}, a.Args...) {
			if text == "" {
				continue
			}
			args = append(args, registry.Placeholder.ReplaceAllStringFunc(text, func(s string) string {
				if strings.HasPrefix(s, "{{in:") {
					return "/dev/null"
				}
				return "7"
			}))
		}
	}
	return args
}

func TestScaffoldContract(t *testing.T) {
	eachLanguage(t, func(t *testing.T, lang string) {
		_, tools := generate(t, "stdin() | foo(n=1, s=\"x\")", lang)
		exe := finish(t, tools[0])
		big := strings.Repeat("x", 200_000) // the prototype split records at 64 KiB
		for _, c := range []struct{ in, want string }{
			{"", ""}, {"a\n\nb", "a\n\nb\n"}, {"a\x00b\xff\r\n", "a\x00b\xff\r\n"}, {big + "\n", big + "\n"},
		} {
			if out, errOut, code := run(t, c.in, exe, "--n=3", "--s=-x=y"); code != 0 || out != c.want {
				t.Errorf("input of %d bytes: exit %d, %d bytes out, stderr %q", len(c.in), code, len(out), errOut)
			}
		}
		for _, args := range [][]string{{}, {"--n=3"}, {"--n=x", "--s=a"}, {"--n=", "--s=a"}, {"--n=1", "--s=a", "--q"}, {"--n=1", "--s=a", "extra"}} {
			if _, errOut, code := run(t, "", exe, args...); code != 2 || errOut == "" {
				t.Errorf("args %q: exit %d, stderr %q; want 2 and a message", args, code, errOut)
			}
		}
		full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
		if err != nil {
			t.Skip(err)
		}
		defer full.Close()
		cmd := exec.Command(exe, "--n=1", "--s=a")
		cmd.Stdin, cmd.Stdout = strings.NewReader("a\n"), full
		if err := cmd.Run(); err == nil {
			t.Error("a failed write was not reported")
		}

		_, tools = generate(t, `dir(".") | foo() | sha256()`, lang)
		if out, _, _ := run(t, "a\nb\x00c\x00", finish(t, tools[0])); out != "a\nb\x00c\x00" {
			t.Errorf("NUL framing: got %q", out)
		}
	})
}

// The whole cycle: find a gap, fill it in, and use it in a pipeline.
func TestFilledGapWorksInPipeline(t *testing.T) {
	const src = `stream extra = file("extra.txt")
file("in.txt")
  | repeat_each(extra, times=2)   # output each line several times, then the extra lines
  | take(5)
  | sort()`
	edits := map[string][]string{
		"c": {
			"    write_record(rec, len);\n}", "    long i;\n    for (i = 0; i < opt_times; i++)\n        write_record(rec, len);\n}",
			"static void finish(void) {\n", "static void finish(void) {\n    char buf[100];\n    while (fgets(buf, sizeof buf, stream2))\n        write_record(buf, strcspn(buf, \"\\n\"));\n",
		},
		"python": {
			"    write_record(rec)\n\n", "    for _ in range(args.opt_times):\n        write_record(rec)\n\n",
			"    pass\n", "    for rec in records(args.stream2, b\"\\n\"):\n        write_record(rec)\n",
		},
	}
	eachLanguage(t, func(t *testing.T, lang string) {
		dir, tools := generate(t, src, lang)
		finish(t, tools[0], edits[lang]...)

		reg := core(t)
		if err := reg.AddTools(dir); err != nil {
			t.Fatal(err)
		}
		if left, err := dsl.FindGaps("t.ps", src, reg); err != nil || len(left) != 0 {
			t.Errorf("still a gap: %v %v", left, err)
		}
		g, _, err := dsl.Compile("t.ps", src, reg)
		if err != nil {
			t.Fatal(err)
		}
		work := t.TempDir()
		for name, data := range map[string]string{"in.txt": "b\na\n", "extra.txt": "z\ny\n", "run.sh": emit.Bash(g).Text} {
			if err := os.WriteFile(filepath.Join(work, name), []byte(data), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command("./run.sh")
		cmd.Dir = work
		cmd.Env = append(os.Environ(), "PATH="+tools[0].Dir+":"+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		if err != nil || string(out) != "a\na\nb\nb\nz\n" {
			t.Errorf("%v, output %q", err, out)
		}
		cmd = exec.Command("./run.sh") // without the tool on PATH
		cmd.Dir = work
		if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "not found") {
			t.Errorf("missing tool: %v, output %q", err, out)
		}
	})
}

// A reader that stops early must not look like a tool failure.
func TestScaffoldSurvivesEarlyClose(t *testing.T) {
	eachLanguage(t, func(t *testing.T, lang string) {
		const src = `stdin() | foo() | take(1)`
		dir, tools := generate(t, src, lang)
		finish(t, tools[0])
		reg := core(t)
		if err := reg.AddTools(dir); err != nil {
			t.Fatal(err)
		}
		g, _, err := dsl.Compile("t.ps", src, reg)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", "-c", emit.Bash(g).Text)
		cmd.Env = append(os.Environ(), "PATH="+tools[0].Dir+":"+os.Getenv("PATH"))
		cmd.Stdin = strings.NewReader(strings.Repeat("a\n", 500_000))
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != "a\n" {
			t.Errorf("%v, output %q", err, out)
		}
	})
}

func TestWriteNeverOverwrites(t *testing.T) {
	gaps, err := dsl.FindGaps("t.ps", `stdin() | foo() | bar()`, core(t))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	mine := filepath.Join(dir, "bar", "ps_bar.c")
	if err := os.Mkdir(filepath.Dir(mine), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mine, []byte("my work"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Write(dir, "c", gaps); err == nil {
		t.Error("existing directory accepted")
	}
	if data, _ := os.ReadFile(mine); string(data) != "my work" {
		t.Errorf("overwrote existing work with %q", data)
	}
	if _, err := os.Stat(filepath.Join(dir, "foo")); err == nil {
		t.Error("wrote some tools although another failed")
	}
	if _, err := Write(t.TempDir(), "cobol", gaps); err == nil {
		t.Error("unknown language accepted")
	}
}

func TestSpec(t *testing.T) {
	dir, _ := generate(t, "stdin() | cut(\"1,2\") | foo(3) | sort(col=2, numeric=true) # Explain <it>.", "c")
	data, err := os.ReadFile(filepath.Join(dir, "foo", "gap_spec.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"gap_id": "custom.foo"`, `"functional_description": "Explain <it>."`, `"t.ps:1:24"`,
		`"delimiter": "tab"`, `"position": 2`, `"type": "number"`, `"scaffold_file": "ps_foo.c"`,
	} {
		if !strings.Contains(string(data), want) {
			t.Errorf("no %s in\n%s", want, data)
		}
	}
}
