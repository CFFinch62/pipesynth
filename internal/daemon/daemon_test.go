package daemon

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"pipesynth/internal/runner"
)

// start serves these pipelines, written as programs or, after "#!", scripts.
func start(t *testing.T, opt Options, sources map[uint16]string) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	pipelines := map[uint16]*runner.Pipeline{}
	for id, src := range sources {
		path, mode := filepath.Join(dir, fmt.Sprintf("p%d.ps", id)), os.FileMode(0o644)
		if strings.HasPrefix(src, "#!") {
			path, mode = strings.TrimSuffix(path, ".ps")+".sh", 0o755
		}
		if err := os.WriteFile(path, []byte(src), mode); err != nil {
			t.Fatal(err)
		}
		p, err := runner.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { p.Close() })
		pipelines[id] = p
	}
	s, err := New(pipelines, opt)
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "s.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Serve(l) }()
	t.Cleanup(func() {
		s.Shutdown()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return s, sock
}

func dial(t *testing.T, sock string) net.Conn {
	t.Helper()
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func send(c net.Conn, magic string, id uint16, payload []byte) error {
	head := make([]byte, 10)
	copy(head, magic)
	binary.BigEndian.PutUint16(head[4:], id)
	binary.BigEndian.PutUint32(head[6:], uint32(len(payload)))
	_, err := c.Write(append(head, payload...))
	return err
}

func receive(c net.Conn) (int32, string, error) {
	var head [8]byte
	if _, err := io.ReadFull(c, head[:]); err != nil {
		return 0, "", err
	}
	body := make([]byte, binary.BigEndian.Uint32(head[4:]))
	_, err := io.ReadFull(c, body)
	return int32(binary.BigEndian.Uint32(head[:4])), string(body), err
}

func call(t *testing.T, c net.Conn, id uint16, payload string) (int32, string) {
	t.Helper()
	if err := send(c, Magic, id, []byte(payload)); err != nil {
		t.Fatal(err)
	}
	status, body, err := receive(c)
	if err != nil {
		t.Fatal(err)
	}
	return status, body
}

var opt = Options{Jobs: 4, MaxInput: 1 << 20, MaxOutput: 1 << 20}

func TestRequests(t *testing.T) {
	_, sock := start(t, opt, map[uint16]string{
		1:     `stdin() | sort() | take(2)`,
		2:     `stdin() | calc()`,
		65535: `stdin() | count()`,
	})
	c := dial(t, sock)
	for _, tc := range []struct {
		id      uint16
		in      string
		status  int32
		body    string
		partial bool
	}{
		{1, "c\nb\na\n", 0, "a\nb\n", false},
		{1, "", 0, "", false},
		{65535, "x\ny\n", 0, "2\n", false},
		{2, "1/0\n", 1, "ivide by", true}, // bc: "Divide by zero" or "divide by 0"
		{7, "ignored", NotRun, "no pipeline has id 7", false},
		{1, strings.Repeat("z\n", 300_000), 0, "z\nz\n", false}, // the connection is still in step
	} {
		status, body := call(t, c, tc.id, tc.in)
		if status != tc.status || (tc.partial && !strings.Contains(body, tc.body)) || (!tc.partial && body != tc.body) {
			t.Errorf("pipeline %d on %.20q: got %d %.80q, want %d %q", tc.id, tc.in, status, body, tc.status, tc.body)
		}
	}
}

func TestConcurrent(t *testing.T) {
	_, sock := start(t, opt, map[uint16]string{1: `stdin() | sort()`})
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := dial(t, sock)
			for j := range 5 {
				in := strings.Repeat(string(rune('a'+i))+"\n", j+1)
				if status, body := call(t, c, 1, in); status != 0 || body != in {
					t.Errorf("client %d: %d %q", i, status, body)
				}
			}
		}()
	}
	wg.Wait()
}

func TestLimits(t *testing.T) {
	small := Options{Jobs: 1, MaxInput: 8, MaxOutput: 4}
	_, sock := start(t, small, map[uint16]string{1: `stdin() | sort()`, 2: "#!/bin/bash\nyes\n"})

	c := dial(t, sock)
	if status, body := call(t, c, 1, "b\na\n"); status != 0 || body != "a\nb\n" {
		t.Errorf("at the limits: %d %q", status, body)
	}
	if status, body := call(t, c, 1, "bb\naa\n"); status == 0 || !strings.Contains(body, "larger than 4 bytes") {
		t.Errorf("output: %d %q", status, body)
	}
	if status, body := call(t, c, 2, ""); status == 0 || !strings.Contains(body, "larger than 4 bytes") {
		t.Errorf("endless output: %d %q", status, body)
	}

	// An oversized payload is refused, and the connection goes on.
	if status, body := call(t, c, 1, "123456789"); status != NotRun || !strings.Contains(body, "9 bytes is larger than the limit of 8") {
		t.Errorf("input: %d %q", status, body)
	}
	if status, body := call(t, c, 1, "b\na\n"); status != 0 || body != "a\nb\n" {
		t.Errorf("after an oversized payload: %d %q", status, body)
	}

	c = dial(t, sock)
	if err := send(c, "HTTP", 1, nil); err != nil {
		t.Fatal(err)
	}
	if status, body, _ := receive(c); status != NotRun || !strings.Contains(body, "must start with PSYN") {
		t.Errorf("bad magic: %d %q", status, body)
	}
	if _, _, err := receive(c); !errors.Is(err, io.EOF) {
		t.Errorf("after bad magic: %v", err)
	}
}

func TestShutdown(t *testing.T) {
	s, sock := start(t, opt, map[uint16]string{1: "#!/bin/bash\nsleep 0.3; cat\n"})
	idle, busy := dial(t, sock), dial(t, sock)
	if err := send(busy, Magic, 1, []byte("done")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond) // let the request start
	s.Shutdown()

	if status, body, err := receive(busy); err != nil || status != 0 || body != "done" {
		t.Errorf("request in progress: %d %q %v", status, body, err)
	}
	if _, _, err := receive(idle); err == nil {
		t.Error("idle connection still open")
	}
	if _, err := net.Dial("unix", sock); err == nil {
		t.Error("still accepting")
	}
}

func TestOptions(t *testing.T) {
	for _, o := range []Options{{Jobs: 0, MaxInput: 1, MaxOutput: 1}, {Jobs: 1, MaxInput: 1 << 32}, {Jobs: 1, MaxOutput: -1}} {
		if _, err := New(nil, o); err == nil {
			t.Errorf("%+v accepted", o)
		}
	}
	var buf bytes.Buffer
	reply(&buf, -1, []byte("x"))
	if got := buf.Bytes(); !bytes.Equal(got, []byte{0xff, 0xff, 0xff, 0xff, 0, 0, 0, 1, 'x'}) {
		t.Errorf("negative status encoded as % x", got)
	}
}

// frame puts arguments before the input, as a MagicArgs request carries them.
func frame(input string, args ...string) []byte {
	b := binary.BigEndian.AppendUint16(nil, uint16(len(args)))
	for _, a := range args {
		b = append(binary.BigEndian.AppendUint32(b, uint32(len(a))), a...)
	}
	return append(b, input...)
}

func TestArguments(t *testing.T) {
	_, sock := start(t, opt, map[uint16]string{
		1: `stdin() | match($1) | take($2 or 1)`,
		2: `stdin() | sort()`,
		3: "#!/bin/bash\nprintf '%s\\n' \"$#\" \"$@\"; cat\n",
	})
	c := dial(t, sock)
	ask := func(id uint16, payload []byte) (int32, string) {
		t.Helper()
		if err := send(c, MagicArgs, id, payload); err != nil {
			t.Fatal(err)
		}
		status, body, err := receive(c)
		if err != nil {
			t.Fatal(err)
		}
		return status, body
	}
	short := "the arguments at the start of the payload are cut short"
	for _, tc := range []struct {
		id      uint16
		payload []byte
		status  int32
		body    string
	}{
		{1, frame("b\nab\na\n", "a"), 0, "ab\n"},
		{1, frame("b\nab\na\n", "a", "2"), 0, "ab\na\n"},
		{1, frame("b\n", "it's $(x)|b"), 0, "b\n"},
		{3, frame("in\n", "", "two words", "-n"), 0, "3\n\ntwo words\n-n\nin\n"},
		{3, frame("in\n"), 0, "0\nin\n"},
		{2, frame("b\na\n"), 0, "a\nb\n"},
		{2, frame("b\n", "x"), NotRun, "the pipeline takes no arguments, and got 1"},
		{1, frame("b\n"), NotRun, "the pipeline takes 1 to 2 argument(s), and got 0"},
		{1, frame("b\n", "a", "1", "z"), NotRun, "the pipeline takes 1 to 2 argument(s), and got 3"},
		{1, frame("b\n", "a\x00b"), NotRun, "argument 1 contains a NUL byte"},
		{1, nil, NotRun, short},
		{1, []byte{0}, NotRun, short},
		{1, []byte{0, 1, 0, 0}, NotRun, short},
		{1, []byte{0, 1, 0, 0, 0, 9, 'a'}, NotRun, short},
		{1, []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, NotRun, "65535 arguments are more than the 99 a pipeline can take"},
		{1, frame("ab\n", "a"), 0, "ab\n"}, // the connection is still in step
	} {
		if status, body := ask(tc.id, tc.payload); status != tc.status || body != tc.body {
			t.Errorf("pipeline %d, payload %.30q: got %d %.90q, want %d %q", tc.id, tc.payload, status, body, tc.status, tc.body)
		}
	}
	// A value the script rejects is a failed run, and a request without
	// arguments for a program that needs one is refused.
	if status, body := ask(1, frame("b\n", "a", "x")); status != 2 || !strings.Contains(body, "COUNT must be a whole number") {
		t.Errorf("got %d %q", status, body)
	}
	if status, body := call(t, c, 1, "b\n"); status != NotRun || body != "the pipeline takes 1 to 2 argument(s), and got 0" {
		t.Errorf("got %d %q", status, body)
	}
}
