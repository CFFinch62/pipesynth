package bundle

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"pipesynth/internal/dag"
	"pipesynth/internal/dsl"
	"pipesynth/internal/gap"
	"pipesynth/internal/registry"
)

// makeTools generates the tools a program lacks, removes the guard that stops
// unfinished tools, and compiles C tools with the given flags.
func makeTools(t *testing.T, dir, src, lang, flags string) {
	t.Helper()
	reg, err := registry.Core()
	if err != nil {
		t.Fatal(err)
	}
	gaps, err := dsl.FindGaps("t.ps", src, reg)
	if err != nil {
		t.Fatal(err)
	}
	tools, err := gap.Write(dir, lang, gaps)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		path := filepath.Join(tool.Dir, tool.Files[0])
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var kept []string
		for _, line := range strings.SplitAfter(string(data), "\n") {
			if !strings.HasPrefix(line, "    not_implemented();") && !strings.Contains(line, "sys.exit(") {
				kept = append(kept, line)
			}
		}
		if err := os.WriteFile(path, []byte(strings.Join(kept, "")), 0o755); err != nil {
			t.Fatal(err)
		}
		if lang == "c" {
			out, err := exec.Command("cc", "-std=c99", "-w", flags, "-o", strings.TrimSuffix(path, ".c"), path).CombinedOutput()
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
		}
	}
}

func compile(t *testing.T, name, src string, toolDirs ...string) *dag.Graph {
	t.Helper()
	reg, err := registry.Core()
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range toolDirs {
		if err := reg.AddTools(dir); err != nil {
			t.Fatal(err)
		}
	}
	g, err := dsl.Compile(name+".ps", src, reg)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// unpack writes a bundle and extracts it with the system's tar.
func unpack(t *testing.T, g *dag.Graph, into string) *Info {
	t.Helper()
	archive := filepath.Join(t.TempDir(), "new", "b.tar.gz")
	info, err := Write(archive, g)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(into, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("tar", "-xzf", archive, "-C", into).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return info
}

func run(t *testing.T, dir, stdin, exe string, env ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(exe)
	cmd.Dir, cmd.Stdin, cmd.Env = dir, strings.NewReader(stdin), append(os.Environ(), env...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		if _, ok := err.(*exec.ExitError); !ok {
			t.Fatal(err)
		}
	}
	return out.String(), errOut.String(), cmd.ProcessState.ExitCode()
}

const twoTools = "stream f = file(\"data.txt\") | first()\nstdin() | second(n=3) | zip(f) | sort()"

func TestBundleRunsAnywhere(t *testing.T) {
	for _, lang := range []string{"c", "python"} {
		t.Run(lang, func(t *testing.T) {
			if lang == "c" && runtime.GOOS != "linux" {
				t.Skip("a bundle takes compiled tools only for Linux")
			}
			tools := t.TempDir()
			makeTools(t, tools, twoTools+" | unused()", lang, "-O2")
			g := compile(t, "app", twoTools, tools)
			// Characters that would break a PATH entry or an unquoted word.
			home := filepath.Join(t.TempDir(), "my apps: 'v1' $x")
			info := unpack(t, g, home)
			if err := os.RemoveAll(tools); err != nil { // the bundle must stand alone
				t.Fatal(err)
			}
			if len(info.Tools) != 2 {
				t.Errorf("bundled %+v, want first and second only", info.Tools)
			}

			work := t.TempDir()
			if err := os.WriteFile(filepath.Join(work, "data.txt"), []byte("d\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			exe := filepath.Join(home, "app", "run.sh")
			link := filepath.Join(t.TempDir(), "app")
			if err := os.Symlink(exe, link); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{exe, link} {
				if out, errOut, code := run(t, work, "b\na\n", path); code != 0 || out != "a\t\nb\td\n" || errOut != "" {
					t.Errorf("%s: exit %d, stdout %q, stderr %q", path, code, out, errOut)
				}
			}
		})
	}
}

func TestBundleWithoutTools(t *testing.T) {
	home := t.TempDir()
	info := unpack(t, compile(t, "bin", `stdin() | sort() | emit("out file")`), home)
	want := &Info{Format: 1, Name: "bin", Entry: "run.sh", Stdin: true, Files: []string{}, ArgNames: []string{}, Output: "out file",
		Requires: []string{"bash", "cat", "mktemp", "rm", "sort"}, Tools: []Tool{}}
	if !reflect.DeepEqual(info, want) {
		t.Errorf("got %+v", info)
	}
	data, err := os.ReadFile(filepath.Join(home, "bin", "bundle.json"))
	if err != nil {
		t.Fatal(err)
	}
	var onDisk Info
	if err := json.Unmarshal(data, &onDisk); err != nil || !reflect.DeepEqual(&onDisk, want) {
		t.Errorf("bundle.json: %v\n%s", err, data)
	}
	if _, errOut, code := run(t, home, "b\na\n", "./bin/run.sh"); code != 0 {
		t.Error(code, errOut)
	}
	if data, _ := os.ReadFile(filepath.Join(home, "out file")); string(data) != "a\nb\n" {
		t.Errorf("output %q", data)
	}
}

// A missing tool must be reported before anything runs.
func TestMissingToolsAreReportedFirst(t *testing.T) {
	home := t.TempDir()
	unpack(t, compile(t, "app", `stdin() | tee("copy") | sort() | cut("1")`), home)
	few := t.TempDir()
	for _, tool := range []string{"env", "bash", "tee"} {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, filepath.Join(few, tool)); err != nil {
			t.Fatal(err)
		}
	}
	out, errOut, code := run(t, home, "a\n", "./app/run.sh", "PATH="+few)
	if code != 127 || out != "" || errOut != "app: required tools not found: cut sort\n" {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(home, "copy")); err == nil {
		t.Error("the pipeline started although tools were missing")
	}
}

func TestToolRequirements(t *testing.T) {
	const src = `stdin() | foo()`
	tools := t.TempDir()
	makeTools(t, tools, src, "python", "")
	info := unpack(t, compile(t, "app", src, tools), t.TempDir())
	if got := strings.Join(info.Requires, " "); got != "bash /usr/bin/env python3 readlink" || info.Tools[0].Platform != "any" {
		t.Errorf("requires %q, tools %+v", got, info.Tools)
	}

	if runtime.GOOS != "linux" {
		return // a bundle takes compiled tools only for Linux
	}
	tools = t.TempDir()
	makeTools(t, tools, src, "c", "-O1")
	info = unpack(t, compile(t, "app", src, tools), t.TempDir())
	if len(info.Warnings) != 1 || !strings.Contains(info.Warnings[0], "libc") || !strings.HasPrefix(info.Tools[0].Platform, "linux/") {
		t.Errorf("%+v", info)
	}
	tools = t.TempDir()
	makeTools(t, tools, src, "c", "-static")
	if info = unpack(t, compile(t, "app", src, tools), t.TempDir()); len(info.Warnings) != 0 {
		t.Errorf("static tool: %+v", info)
	}
}

func TestWriteErrors(t *testing.T) {
	const src = `stdin() | foo()`
	tools := t.TempDir()
	makeTools(t, tools, src, "c", "-O1")
	g := compile(t, "app", src, tools)
	exe := filepath.Join(tools, "foo", "ps_foo")
	target := filepath.Join(t.TempDir(), "b.tgz")
	expect := func(path, want string) {
		t.Helper()
		if _, err := Write(path, g); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want %q", err, want)
		}
		if left, _ := os.ReadDir(filepath.Dir(target)); len(left) != 0 {
			t.Errorf("left %v behind", left)
		}
	}
	expect(target+".zip", "must end in")
	if err := os.WriteFile(exe, []byte("text"), 0o755); err != nil {
		t.Fatal(err)
	}
	expect(target, "neither a Linux program nor a script")
	if err := os.Chmod(exe, 0o644); err != nil {
		t.Fatal(err)
	}
	expect(target, "not an executable file")
	if err := os.Remove(exe); err != nil {
		t.Fatal(err)
	}
	expect(target, "compile foo first")
}

func TestBundleIsReproducible(t *testing.T) {
	tools := t.TempDir()
	makeTools(t, tools, twoTools, "python", "")
	var archives [2][]byte
	for i := range archives {
		path := filepath.Join(t.TempDir(), "b.tar.gz")
		if _, err := Write(path, compile(t, "app", twoTools, tools)); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		archives[i] = data
	}
	if !bytes.Equal(archives[0], archives[1]) {
		t.Error("two builds of the same program differ")
	}
}

func TestBundleTakesArguments(t *testing.T) {
	home := t.TempDir()
	info := unpack(t, compile(t, "app", `arg(1, name="in") | sort() | take(1)`), home)
	if info.Args != 1 || len(info.Files) != 0 || !reflect.DeepEqual(info.ArgNames, []string{"in"}) {
		t.Errorf("%+v", info)
	}
	if err := os.WriteFile(filepath.Join(home, "-in"), []byte("b\na\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("./app/run.sh", "-in")
	cmd.Dir = home
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "a\n" {
		t.Errorf("%v %q", err, out)
	}
}
