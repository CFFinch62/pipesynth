package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func write(t *testing.T, path, data string, mode os.FileMode) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func open(t *testing.T, path string) *Pipeline {
	t.Helper()
	p, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	return p
}

func TestBuffer(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	dir := t.TempDir()
	p := open(t, write(t, filepath.Join(dir, "a.ps"), `stdin() | sort() | take(2)`, 0o644))
	out, r := p.Buffer([]byte("c\nb\na\n"))
	if r.Err != nil || string(out) != "a\nb\n" || r.BytesIn != 6 || r.BytesOut != 4 || r.ExitCode != 0 || r.Elapsed <= 0 {
		t.Errorf("%q %+v", out, r)
	}
	if out, r := p.Buffer([]byte(strings.Repeat("a\n", 1<<20))); r.Err != nil || string(out) != "a\na\n" {
		t.Errorf("early close: %q %+v", out, r)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if out, r := p.Buffer([]byte("b\na\n")); string(out) != "a\nb\n" {
				t.Errorf("concurrent: %q %+v", out, r)
			}
		}()
	}
	wg.Wait()
	if err := p.Close(); err != nil {
		t.Error(err)
	}
	if left, _ := os.ReadDir(os.Getenv("TMPDIR")); len(left) > 0 {
		t.Errorf("left %v", left)
	}
}

func TestBufferMax(t *testing.T) {
	dir := t.TempDir()
	p := open(t, write(t, filepath.Join(dir, "a.ps"), `stdin() | sort()`, 0o644))
	if out, r := p.BufferMax([]byte("b\na\n"), 4); r.Err != nil || string(out) != "a\nb\n" {
		t.Errorf("at the limit: %q %+v", out, r)
	}
	if out, r := p.BufferMax([]byte("b\na\n"), 3); out != nil || r.Err == nil || !strings.Contains(r.Err.Error(), "larger than 3 bytes") {
		t.Errorf("over the limit: %q %+v", out, r)
	}
	// Endless output is stopped, not collected.
	endless := open(t, write(t, filepath.Join(dir, "yes.sh"), "#!/bin/bash\nyes\n", 0o755))
	if out, r := endless.BufferMax(nil, 1<<20); out != nil || r.Err == nil || !strings.Contains(r.Err.Error(), "larger than") {
		t.Errorf("endless: %d bytes %+v", len(out), r)
	}
}

func TestFailures(t *testing.T) {
	dir := t.TempDir()
	calc := open(t, write(t, filepath.Join(dir, "calc.ps"), `stdin() | calc()`, 0o644))
	if out, r := calc.Buffer([]byte("1+1\n1/0\n")); out != nil || r.ExitCode != 1 || r.Err == nil || !strings.Contains(r.Err.Error(), "ivide by") || r.BytesOut != 0 {
		t.Errorf("%q %+v", out, r)
	}
	script := func(body string) *Pipeline {
		return open(t, write(t, filepath.Join(dir, "s.sh"), "#!/bin/bash\n"+body, 0o755))
	}
	if _, r := script("kill -KILL $$").Buffer(nil); r.ExitCode != 137 || !strings.Contains(r.Err.Error(), "signal 9") {
		t.Errorf("%+v", r)
	}
	if _, r := script("exit 7").Buffer(nil); r.ExitCode != 7 || r.Err.Error() != "pipeline failed with exit status 7" {
		t.Errorf("%+v", r)
	}
	if _, r := script("yes | head -c 1000000 >&2; exit 1").Buffer(nil); r.Err == nil || len(r.Err.Error()) > maxStderr+100 {
		t.Error("stderr is not limited")
	}
	for path, want := range map[string]string{
		filepath.Join(dir, "gone.ps"):                                     "no such file",
		filepath.Join(dir, "gone"):                                        "no such file",
		write(t, filepath.Join(dir, "bad.ps"), `stdin() | srot()`, 0o644): "did you mean sort?",
		write(t, filepath.Join(dir, "plain"), "x", 0o644):                 "not an executable script",
		dir: "not an executable script",
	} {
		if _, err := Open(path); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", path, err, want)
		}
	}
}

func TestFiles(t *testing.T) {
	dir := t.TempDir()
	at := func(name string) string { return filepath.Join(dir, name) }
	read := func(name string) string {
		data, err := os.ReadFile(at(name))
		if err != nil {
			return err.Error()
		}
		return string(data)
	}
	sorted := open(t, write(t, at("sort.ps"), `stdin() | sort()`, 0o644))
	calc := open(t, write(t, at("calc.ps"), `stdin() | calc()`, 0o644))

	// The output can replace the input, through a link, and keeps its mode.
	write(t, at("data"), "b\na\n", 0o640)
	if err := os.Symlink("data", at("link")); err != nil {
		t.Fatal(err)
	}
	if r := sorted.Files(at("data"), at("link")); r.Err != nil || r.BytesIn != 4 || r.BytesOut != 4 || read("data") != "a\nb\n" {
		t.Errorf("%+v %q", r, read("data"))
	}
	if st, _ := os.Lstat(at("link")); st.Mode()&os.ModeSymlink == 0 {
		t.Error("replaced the link itself")
	}
	if st, _ := os.Stat(at("data")); st.Mode().Perm() != 0o640 {
		t.Errorf("mode %v", st.Mode())
	}
	// A failure leaves the old output alone.
	write(t, at("sums"), "1+1\n1/0\n", 0o644)
	write(t, at("out"), "old", 0o644)
	if r := calc.Files(at("sums"), at("out")); r.Err == nil || read("out") != "old" {
		t.Errorf("%+v %q", r, read("out"))
	}
	if r := sorted.Files("", at("empty")); r.Err != nil || read("empty") != "" {
		t.Errorf("no input: %+v", r)
	}
	for _, out := range []string{"", "/dev/null"} {
		if r := sorted.Files(at("data"), out); r.Err != nil {
			t.Errorf("output %q: %+v", out, r)
		}
	}
	for _, c := range [][2]string{{at("gone"), at("x")}, {dir, at("x")}, {at("data"), dir}, {at("data"), at("no/dir")}} {
		if r := sorted.Files(c[0], c[1]); r.Err == nil || r.ExitCode != NotRun {
			t.Errorf("%v: %+v", c, r)
		}
	}
	if left, _ := filepath.Glob(at("*.tmp")); len(left) > 0 || read("x") == "" {
		t.Errorf("left %v behind", left)
	}
}

func TestNew(t *testing.T) {
	p, err := New("#!/bin/bash\ntr a-z A-Z\n")
	if err != nil {
		t.Fatal(err)
	}
	if out, r := p.Buffer([]byte("hi\n")); r.Err != nil || string(out) != "HI\n" {
		t.Errorf("%q %+v", out, r)
	}
	if err := p.Close(); err != nil {
		t.Error(err)
	}
}

func TestEnv(t *testing.T) {
	t.Setenv("PS_TEST_KEPT", "kept")
	t.Setenv("PS_TEST_SET", "old")
	p, err := New("#!/bin/bash\necho \"$PS_TEST_KEPT $PS_TEST_SET\"\n")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	p.Env = []string{"PS_TEST_SET=new"}
	if out, r := p.Buffer(nil); r.Err != nil || string(out) != "kept new\n" {
		t.Errorf("%q %+v", out, r)
	}
}

func TestStop(t *testing.T) {
	// The marker finds any stage left running after the stop.
	const marker = "31.4159"
	p, err := New("#!/bin/bash\nsleep " + marker + " | cat\n")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	out, r := p.BufferContext(ctx, nil, -1)
	if out != nil || r.Err == nil || !strings.Contains(r.Err.Error(), "pipeline stopped") || r.ExitCode != 137 {
		t.Errorf("%q %+v", out, r)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("took %v to stop", took)
	}
	time.Sleep(100 * time.Millisecond)
	if left, _ := exec.Command("pgrep", "-f", "sleep "+marker).Output(); len(left) > 0 {
		exec.Command("pkill", "-f", "sleep "+marker).Run()
		t.Errorf("stage still running after the stop: pid %s", left)
	}
}

func TestArgs(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "-data"), "b\na\n", 0o644)
	// A program is given its arguments for each run, and says if their number is wrong.
	prog := open(t, write(t, filepath.Join(dir, "p.ps"), "arg(1) | match($2) | take($3 or 1)", 0o644))
	data := filepath.Join(dir, "-data")
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{data, "a|b"}, "b\n"},
		{[]string{data, "a|b", "2"}, "b\na\n"},
		{[]string{data, "$(touch " + filepath.Join(dir, "made") + ")", "2"}, ""},
	} {
		p, err := prog.WithArgs(c.args)
		if err != nil {
			t.Fatal(err)
		}
		if out, r := p.Buffer(nil); r.Err != nil && c.want != "" || string(out) != c.want {
			t.Errorf("%q: %q %+v", c.args, out, r)
		}
		if err := p.Close(); err != nil { // closing the copy keeps the pipeline
			t.Error(err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "made")); err == nil {
		t.Error("an argument was run as code")
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{nil, "the pipeline takes 2 to 3 argument(s), and got 0"},
		{[]string{"a", "b", "c", "d"}, "the pipeline takes 2 to 3 argument(s), and got 4"},
		{[]string{data, "a\x00b"}, "argument 2 contains a NUL byte"},
		{make([]string, 100), "100 arguments are more than the 99 a pipeline can take"},
	} {
		if _, err := prog.WithArgs(c.args); err == nil || err.Error() != c.want {
			t.Errorf("%d arguments: %v", len(c.args), err)
		}
	}
	// A value the script rejects is a failed run.
	if p, _ := prog.WithArgs([]string{data, "a", "x"}); p != nil {
		if _, r := p.Buffer(nil); r.ExitCode != 2 || !strings.Contains(r.Err.Error(), "COUNT must be a whole number") {
			t.Errorf("%+v", r)
		}
	}
	plain := open(t, write(t, filepath.Join(dir, "q.ps"), "stdin() | sort()", 0o644))
	if _, err := plain.WithArgs([]string{"x"}); err == nil || err.Error() != "the pipeline takes no arguments, and got 1" {
		t.Errorf("%v", err)
	}
	// A script made some other way is given them through Args.
	script := write(t, filepath.Join(dir, "s.sh"), "#!/bin/bash\nprintf '%s\\n' \"$#\" \"$@\"\n", 0o755)
	p := open(t, script)
	p.Args = []string{"-data", "two words"}
	if out, r := p.Buffer(nil); r.Err != nil || string(out) != "2\n-data\ntwo words\n" {
		t.Errorf("%q %+v", out, r)
	}
}
