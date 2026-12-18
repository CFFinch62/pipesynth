// Command pipesynthd serves pipelines over a Unix domain socket. The protocol
// is described in package daemon.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"pipesynth/internal/daemon"
	"pipesynth/internal/runner"
)

const usage = `usage: pipesynthd [flags] ID=PIPELINE...

Serves each pipeline under its id, a number from 0 to 65535. A pipeline is a
program (.ps or .json), compiled once at startup, or a compiled script such as
the run.sh of a bundle. Paths inside pipelines are relative to the directory
pipesynthd starts in. Only the user running pipesynthd can connect. A program
that takes arguments gets them with each request.

flags:
`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "pipesynthd:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fl := flag.NewFlagSet("pipesynthd", flag.ExitOnError)
	fl.Usage = func() {
		fmt.Fprint(fl.Output(), usage)
		fl.PrintDefaults()
	}
	socket := fl.String("socket", defaultSocket(), "socket path")
	jobs := fl.Int("jobs", runtime.NumCPU(), "pipelines that run at once")
	maxIn := fl.Int64("max-input", 16<<20, "largest request payload, in bytes")
	maxOut := fl.Int64("max-output", 16<<20, "largest pipeline output, in bytes")
	fl.Parse(args)
	if fl.NArg() == 0 {
		fl.Usage()
		os.Exit(2)
	}
	if *socket == "" {
		return errors.New("XDG_RUNTIME_DIR is not set; choose a socket path with -socket")
	}

	pipelines := map[uint16]*runner.Pipeline{}
	defer func() {
		for _, p := range pipelines {
			p.Close()
		}
	}()
	for _, arg := range fl.Args() {
		ids, path, ok := strings.Cut(arg, "=")
		id, err := strconv.ParseUint(ids, 10, 16)
		if !ok || err != nil || path == "" {
			return fmt.Errorf("%q is not ID=PIPELINE with an id from 0 to 65535", arg)
		}
		if pipelines[uint16(id)] != nil {
			return fmt.Errorf("id %d is used twice", id)
		}
		p, err := runner.Open(path)
		if err != nil {
			return err
		}
		pipelines[uint16(id)] = p
	}
	srv, err := daemon.New(pipelines, daemon.Options{Jobs: *jobs, MaxInput: *maxIn, MaxOutput: *maxOut})
	if err != nil {
		return err
	}
	l, err := listen(*socket)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	served := make(chan error, 1)
	go func() { served <- srv.Serve(l) }()
	plural := "s"
	if len(pipelines) == 1 {
		plural = ""
	}
	fmt.Fprintf(os.Stderr, "pipesynthd: serving %d pipeline%s on %s\n", len(pipelines), plural, *socket)
	select {
	case err = <-served:
	case <-ctx.Done():
		fmt.Fprintln(os.Stderr, "pipesynthd: finishing requests in progress")
		srv.Shutdown()
		err = <-served
	}
	l.Close() // removes the socket file
	return err
}

func defaultSocket() string {
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		return filepath.Join(dir, "pipesynth.sock")
	}
	return "" // /tmp is shared, so another user could take the name first
}

// listen creates the socket, readable and writable only by its owner. A socket
// left behind by a server that did not stop cleanly is replaced.
func listen(path string) (net.Listener, error) {
	if st, err := os.Lstat(path); err == nil {
		if st.Mode().Type() != fs.ModeSocket {
			return nil, fmt.Errorf("%s exists and is not a socket", path)
		}
		if c, err := net.Dial("unix", path); err == nil {
			c.Close()
			return nil, fmt.Errorf("another server is already listening on %s", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	old := syscall.Umask(0o177)
	l, err := net.Listen("unix", path)
	syscall.Umask(old)
	return l, err
}
