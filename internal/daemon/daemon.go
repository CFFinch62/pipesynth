// Package daemon serves pipelines over a local socket, for hosts that run many
// small tasks or have no easy way to call C.
//
// A connection carries any number of requests, answered in order. All numbers
// are big-endian.
//
//	request:  "PSYN"  pipeline id (uint16)  payload length (uint32)  payload
//	response: status (int32)  body length (uint32)  body
//
// A request that gives the pipeline arguments starts with "PSYA" instead, and
// its payload starts with them, before the input:
//
//	argument count (uint16)  then for each: length (uint32)  bytes
//
// Status 0 means success, and the body is the output. Otherwise the body is an
// error message, and the status is the pipeline's exit code, or -1 if the
// pipeline did not run. A request that does not start with Magic is answered,
// and then the server closes the connection.
package daemon

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"sync"

	"pipesynth/internal/runner"
)

// Magic starts a request without arguments, and MagicArgs one with them.
const (
	Magic     = "PSYN"
	MagicArgs = "PSYA"
)

// NotRun is the status of a request whose pipeline did not run.
const NotRun = runner.NotRun

// Options limit what one request may use.
type Options struct {
	Jobs      int   // pipelines running at once
	MaxInput  int64 // largest payload accepted, in bytes
	MaxOutput int64 // largest output returned, in bytes
}

// Server answers requests for a fixed set of pipelines.
type Server struct {
	pipelines map[uint16]*runner.Pipeline
	opt       Options
	slots     chan struct{}

	mu        sync.Mutex
	closing   bool
	listeners map[net.Listener]bool
	conns     map[net.Conn]bool // true while a request is being answered
	wg        sync.WaitGroup
}

// New returns a server for pipelines, keyed by their ids. The caller still
// owns the pipelines and closes them after Shutdown.
func New(pipelines map[uint16]*runner.Pipeline, opt Options) (*Server, error) {
	if opt.Jobs < 1 {
		return nil, errors.New("jobs must be at least 1")
	}
	if opt.MaxInput < 0 || opt.MaxInput > math.MaxUint32 || opt.MaxOutput < 0 || opt.MaxOutput > math.MaxUint32 {
		return nil, fmt.Errorf("size limits must be between 0 and %d bytes", uint32(math.MaxUint32))
	}
	return &Server{
		pipelines: pipelines,
		opt:       opt,
		slots:     make(chan struct{}, opt.Jobs),
		listeners: map[net.Listener]bool{},
		conns:     map[net.Conn]bool{},
	}, nil
}

// Serve accepts connections until Shutdown, then returns nil.
func (s *Server) Serve(l net.Listener) error {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		l.Close()
		return nil
	}
	s.listeners[l] = true
	s.mu.Unlock()
	for {
		conn, err := l.Accept()
		if err != nil {
			s.mu.Lock()
			closing := s.closing
			s.mu.Unlock()
			if closing {
				return nil
			}
			return err
		}
		s.mu.Lock()
		if s.closing {
			s.mu.Unlock()
			conn.Close()
			return nil
		}
		s.conns[conn] = false
		s.wg.Add(1)
		s.mu.Unlock()
		go s.handle(conn)
	}
}

// Shutdown stops accepting connections, closes idle ones, and waits for the
// requests being answered to finish.
func (s *Server) Shutdown() {
	s.mu.Lock()
	s.closing = true
	for l := range s.listeners {
		l.Close()
	}
	for conn, busy := range s.conns {
		if !busy {
			conn.Close()
		}
	}
	s.mu.Unlock()
	s.wg.Wait()
}

// setBusy marks a connection, and reports false if it should close instead.
func (s *Server) setBusy(conn net.Conn, busy bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return false
	}
	s.conns[conn] = busy
	return true
}

func (s *Server) handle(conn net.Conn) {
	defer s.wg.Done()
	defer func() {
		s.mu.Lock()
		delete(s.conns, conn)
		s.mu.Unlock()
		conn.Close()
	}()
	r := bufio.NewReader(conn)
	for {
		var head [10]byte
		if _, err := io.ReadFull(r, head[:]); err != nil {
			return // the client is done, or the server is closing
		}
		if !s.setBusy(conn, true) {
			return
		}
		keep := s.answer(r, conn, head)
		if !s.setBusy(conn, false) || !keep {
			return
		}
	}
}

// answer handles one request, and reports whether the connection can go on.
func (s *Server) answer(r io.Reader, w io.Writer, head [10]byte) bool {
	magic := string(head[:4])
	if magic != Magic && magic != MagicArgs {
		reply(w, NotRun, []byte("not a PipeSynth request: it must start with "+Magic+" or "+MagicArgs))
		return false
	}
	id := binary.BigEndian.Uint16(head[4:6])
	n := int64(binary.BigEndian.Uint32(head[6:10]))
	p := s.pipelines[id]
	var refusal []byte
	switch {
	case n > s.opt.MaxInput:
		refusal = fmt.Appendf(nil, "input of %d bytes is larger than the limit of %d", n, s.opt.MaxInput)
	case p == nil:
		refusal = fmt.Appendf(nil, "no pipeline has id %d", id)
	}
	if refusal != nil {
		// Reading the payload keeps the connection in step, and a client that
		// is still sending it does not find the connection closed.
		if _, err := io.CopyN(io.Discard, r, n); err != nil {
			return false
		}
		return reply(w, NotRun, refusal) == nil
	}

	s.slots <- struct{}{} // taken before reading, so memory use stays bounded
	defer func() { <-s.slots }()
	payload := make([]byte, n)
	if _, err := io.ReadFull(r, payload); err != nil {
		return false
	}
	var args []string
	var err error
	if magic == MagicArgs {
		args, payload, err = splitArgs(payload)
	}
	if err == nil {
		p, err = p.WithArgs(args) // also says if arguments are missing
	}
	if err != nil {
		return reply(w, NotRun, []byte(err.Error())) == nil
	}
	out, res := p.BufferMax(payload, s.opt.MaxOutput)
	if res.Err != nil {
		return reply(w, int32(res.ExitCode), []byte(res.Err.Error())) == nil
	}
	return reply(w, 0, out) == nil
}

// splitArgs takes the arguments off the front of a payload.
func splitArgs(payload []byte) (args []string, input []byte, err error) {
	bad := errors.New("the arguments at the start of the payload are cut short")
	if len(payload) < 2 {
		return nil, nil, bad
	}
	n := int(binary.BigEndian.Uint16(payload))
	if n > runner.MaxArgs {
		return nil, nil, fmt.Errorf("%d arguments are more than the %d a pipeline can take", n, runner.MaxArgs)
	}
	rest := payload[2:]
	for i := 0; i < n; i++ {
		if len(rest) < 4 {
			return nil, nil, bad
		}
		size := int64(binary.BigEndian.Uint32(rest))
		if rest = rest[4:]; size > int64(len(rest)) {
			return nil, nil, bad
		}
		args, rest = append(args, string(rest[:size])), rest[size:]
	}
	return args, rest, nil
}

func reply(w io.Writer, status int32, body []byte) error {
	var head [8]byte
	binary.BigEndian.PutUint32(head[:4], uint32(status))
	binary.BigEndian.PutUint32(head[4:], uint32(len(body)))
	bufs := net.Buffers{head[:], body}
	_, err := bufs.WriteTo(w)
	return err
}
