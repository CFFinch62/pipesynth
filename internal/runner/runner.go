// Package runner runs pipelines on behalf of host programs.
package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"pipesynth/internal/emit"
	"pipesynth/internal/opt"
	"pipesynth/internal/program"
	"pipesynth/internal/registry"
)

// NotRun is the exit code of a pipeline that could not be started.
const NotRun = -1

// maxStderr limits how much of a failed pipeline's stderr is kept.
const maxStderr = 64 << 10

// Pipeline is a script that is ready to run. It can run several times, also
// concurrently.
type Pipeline struct {
	script string
	temp   bool

	// Args are the script's arguments: the files that arg sources read and
	// the values of $1, $2 and so on. Set them before a run, or use WithArgs.
	Args []string

	// counted is set for a compiled program, whose script takes from minArgs
	// to maxArgs arguments.
	counted          bool
	minArgs, maxArgs int

	// Env holds NAME=value settings added to the environment the script
	// inherits, such as a PATH that finds custom tools. Set it before a run.
	Env []string
}

// Result describes one run. Err is nil exactly when the pipeline succeeded.
type Result struct {
	ExitCode int
	BytesIn  int64 // size of the input, whether or not all of it was read
	BytesOut int64
	Elapsed  time.Duration
	Err      error
}

// Open prepares a pipeline. A .ps or .json file is compiled first; anything
// else must be a compiled script, such as the run.sh of a bundle.
func Open(path string) (*Pipeline, error) {
	switch filepath.Ext(path) {
	case ".ps", ".json":
	default:
		abs, err := filepath.Abs(path) // a bare name must not be looked up in PATH
		if err != nil {
			return nil, err
		}
		st, err := os.Stat(abs)
		if err != nil {
			return nil, err
		}
		if !st.Mode().IsRegular() || st.Mode()&0o111 == 0 {
			return nil, fmt.Errorf("%s is not an executable script", path)
		}
		return &Pipeline{script: abs}, nil
	}

	reg, err := registry.Core()
	if err != nil {
		return nil, err
	}
	g, err := program.Load(reg, path, "")
	if err != nil {
		return nil, err
	}
	required, most := g.RequiredArgs(), g.Args()
	if g, _, err = opt.Optimize(g, reg); err != nil {
		return nil, err
	}
	p, err := New(emit.Bash(g).Text)
	if err != nil {
		return nil, err
	}
	p.counted, p.minArgs, p.maxArgs = true, required, most
	return p, nil
}

// MaxArgs limits the arguments of one run, as a program can use no more.
const MaxArgs = registry.MaxScriptArgs

// WithArgs returns the pipeline with these arguments, for a run of its own:
// the pipeline itself is not changed, and stays the one to Close. A compiled
// program says here if the number of arguments is wrong; a script made some
// other way checks its arguments when it runs.
func (p *Pipeline) WithArgs(args []string) (*Pipeline, error) {
	switch n := len(args); {
	case n > MaxArgs:
		return nil, fmt.Errorf("%d arguments are more than the %d a pipeline can take", n, MaxArgs)
	case !p.counted:
	case p.maxArgs == 0 && n > 0:
		return nil, fmt.Errorf("the pipeline takes no arguments, and got %d", n)
	case n < p.minArgs || n > p.maxArgs:
		want := fmt.Sprint(p.minArgs)
		if p.maxArgs > p.minArgs {
			want = fmt.Sprintf("%d to %d", p.minArgs, p.maxArgs)
		}
		return nil, fmt.Errorf("the pipeline takes %s argument(s), and got %d", want, n)
	}
	for i, a := range args {
		if strings.IndexByte(a, 0) >= 0 {
			return nil, fmt.Errorf("argument %d contains a NUL byte", i+1)
		}
	}
	q := *p
	q.temp, q.Args = false, slices.Clone(args) // Close of the copy removes nothing
	return &q, nil
}

// New prepares a pipeline from the text of a compiled script.
func New(script string) (*Pipeline, error) {
	f, err := os.CreateTemp("", "pipesynth-*.sh")
	if err != nil {
		return nil, err
	}
	p := &Pipeline{script: f.Name(), temp: true}
	_, err = f.WriteString(script)
	err = errors.Join(err, f.Chmod(0o700), f.Close()) // CreateTemp makes it 0600
	if err != nil {
		p.Close()
		return nil, err
	}
	return p, nil
}

// Close releases the pipeline.
func (p *Pipeline) Close() error {
	if p.temp {
		return os.Remove(p.script)
	}
	return nil
}

// Buffer runs the pipeline on data in memory. The output is nil on failure.
func (p *Pipeline) Buffer(in []byte) ([]byte, Result) {
	return p.BufferMax(in, -1)
}

// BufferMax is Buffer with a limit on the output: a pipeline that writes more
// than max bytes is stopped and fails. A negative max means no limit.
func (p *Pipeline) BufferMax(in []byte, max int64) ([]byte, Result) {
	return p.BufferContext(context.Background(), in, max)
}

// BufferContext is BufferMax that also stops the pipeline, every stage of it,
// when ctx is done.
func (p *Pipeline) BufferContext(ctx context.Context, in []byte, max int64) ([]byte, Result) {
	out := capped{max: max}
	r := p.run(ctx, bytes.NewReader(in), &out)
	r.BytesIn = int64(len(in))
	if out.over {
		r.Err = fmt.Errorf("pipeline output is larger than %d bytes", max)
		if r.ExitCode == 0 { // a last stage that ignored the closed pipe
			r.ExitCode = 128 + int(syscall.SIGPIPE)
		}
	}
	if r.Err != nil {
		return nil, r
	}
	r.BytesOut = int64(out.buf.Len())
	return out.buf.Bytes(), r
}

// Stream runs the pipeline with input from in and output to out, and stops it,
// every stage of it, when ctx is done. A nil in means no input. If out returns
// an error, the pipeline's last stage stops on SIGPIPE.
func (p *Pipeline) Stream(ctx context.Context, in io.Reader, out io.Writer) Result {
	return p.run(ctx, in, out)
}

// capped collects output up to a limit. Its Write error makes os/exec close
// the pipe, so the pipeline's last stage stops on SIGPIPE. Like limited, it
// must not embed the buffer.
type capped struct {
	buf  bytes.Buffer
	max  int64
	over bool
}

var errTooLarge = errors.New("output limit reached")

func (c *capped) Write(p []byte) (int, error) {
	if c.max >= 0 && int64(c.buf.Len())+int64(len(p)) > c.max {
		c.over = true
		return 0, errTooLarge
	}
	return c.buf.Write(p)
}

// Files runs the pipeline on files. An empty input path means no input, and an
// empty output path discards the output. The output file is written only if the
// pipeline succeeds, so it can be the same as the input.
func (p *Pipeline) Files(input, output string) Result {
	fail := func(err error) Result { return Result{ExitCode: NotRun, Err: err} }
	var in io.Reader // nil means /dev/null
	var size int64
	if input != "" {
		f, err := os.Open(input)
		if err != nil {
			return fail(err)
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return fail(err)
		}
		if st.IsDir() {
			return fail(fmt.Errorf("%s is a directory", input))
		}
		in, size = f, st.Size()
	}
	if output == "" {
		r := p.run(context.Background(), in, nil)
		r.BytesIn = size
		return r
	}

	target, err := newTarget(output)
	if err != nil {
		return fail(err)
	}
	defer target.discard()
	r := p.run(context.Background(), in, target.file)
	r.BytesIn = size
	if r.Err != nil {
		return r
	}
	if r.BytesOut, err = target.commit(); err != nil {
		r.ExitCode, r.Err = NotRun, err
	}
	return r
}

// target is an output file that appears under its name only when complete.
type target struct {
	file *os.File
	path string // where to move the file, or "" if it is written directly
}

func newTarget(path string) (*target, error) {
	mode := fs.FileMode(0o666) // reduced by the umask, like any new file
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real // replace what a link points to, not the link
	}
	st, err := os.Stat(path)
	switch {
	case err == nil && st.IsDir():
		return nil, fmt.Errorf("%s is a directory", path)
	case err == nil && !st.Mode().IsRegular(): // a device or named pipe
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		return &target{file: f}, err
	case err == nil:
		mode = st.Mode().Perm()
	case !errors.Is(err, fs.ErrNotExist):
		return nil, err
	}
	for i := 0; ; i++ {
		temp := fmt.Sprintf("%s.%d-%d.tmp", path, os.Getpid(), i)
		f, ferr := os.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if errors.Is(ferr, fs.ErrExist) {
			continue // another thread is writing the same output
		}
		if ferr != nil {
			return nil, ferr
		}
		t := &target{f, path}
		if err == nil { // keep the exact mode of a file being replaced
			if cerr := f.Chmod(mode); cerr != nil {
				t.discard()
				return nil, cerr
			}
		}
		return t, nil
	}
}

func (t *target) commit() (int64, error) {
	if t.path == "" {
		return 0, t.file.Close() // a device has no size to report
	}
	st, err := t.file.Stat()
	if err = errors.Join(err, t.file.Close()); err != nil {
		return 0, err
	}
	if err := os.Rename(t.file.Name(), t.path); err != nil {
		return 0, err
	}
	t.path = "" // nothing left to discard
	return st.Size(), nil
}

func (t *target) discard() {
	t.file.Close()
	if t.path != "" {
		os.Remove(t.file.Name())
	}
}

func (p *Pipeline) run(ctx context.Context, in io.Reader, out io.Writer) Result {
	cmd := exec.CommandContext(ctx, p.script, p.Args...)
	if len(p.Env) > 0 {
		cmd.Env = append(os.Environ(), p.Env...) // later settings win
	}
	if ctx.Done() != nil {
		// A group of its own lets every stage be stopped. Pipelines that
		// cannot be stopped stay in the caller's group, so that Ctrl-C at a
		// terminal still reaches them.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		cmd.WaitDelay = time.Second // in case a stage left the group holding a pipe
	}
	var stderr limited
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, &stderr
	start := time.Now()
	err := cmd.Run()
	r := Result{Elapsed: time.Since(start)}
	if err == nil {
		return r
	}
	if ctx.Err() != nil {
		r.ExitCode, r.Err = 128+int(syscall.SIGKILL), fmt.Errorf("pipeline stopped: %w", ctx.Err())
		return r
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		r.ExitCode, r.Err = NotRun, err
		return r
	}
	r.ExitCode = exit.ExitCode()
	status := fmt.Sprintf("pipeline failed with exit status %d", r.ExitCode)
	if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		r.ExitCode = 128 + int(ws.Signal())
		status = fmt.Sprintf("pipeline killed by signal %d", ws.Signal())
	}
	if msg := strings.TrimSpace(strings.ToValidUTF8(stderr.String(), "?")); msg != "" {
		status += ": " + msg
	}
	r.Err = errors.New(status)
	return r
}

// limited keeps the first maxStderr bytes and discards the rest. The buffer is
// a named field, not embedded: an embedded bytes.Buffer would bring its
// ReadFrom method, which io.Copy prefers to Write, bypassing the limit.
type limited struct{ buf bytes.Buffer }

func (l *limited) Write(p []byte) (int, error) {
	l.buf.Write(p[:min(len(p), maxStderr-l.buf.Len())])
	return len(p), nil
}

func (l *limited) String() string { return l.buf.String() }
