package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"pipesynth/internal/registry"
	"pipesynth/internal/workbench"
)

func runWorkbench(reg *registry.Registry, args []string) error {
	fs := flag.NewFlagSet("workbench", flag.ExitOnError)
	addr := fs.String("addr", "127.0.0.1:0", "loopback address to listen on; port 0 picks a free one")
	tools := fs.String("tools", "tools", "directory of custom tools, where the Gap Builder starts new ones")
	timeout := fs.Duration("timeout", 10*time.Second, "longest a probe may run")
	open := fs.Bool("open", false, "open the workbench in the default browser")
	var files []string
	for {
		fs.Parse(args) // exits on errors
		if fs.NArg() == 0 {
			break
		}
		files = append(files, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if len(files) > 1 {
		return fmt.Errorf("workbench takes at most one program, got %d", len(files))
	}
	path := ""
	if len(files) == 1 {
		path = files[0]
		if st, err := os.Stat(path); err == nil && st.IsDir() {
			return fmt.Errorf("%s is a directory", path)
		}
	}
	host, _, err := net.SplitHostPort(*addr)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return errors.New("-addr must be a loopback address such as 127.0.0.1:8080: the workbench runs commands")
	}
	srv, err := workbench.New(workbench.Options{Registry: reg, Tools: *tools, Path: path, Timeout: *timeout, Version: version})
	if err != nil {
		return err
	}
	l, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	hs := &http.Server{Handler: srv, ReadHeaderTimeout: 10 * time.Second}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	served := make(chan error, 1)
	go func() { served <- hs.Serve(l) }()
	url := fmt.Sprintf("http://%s/?token=%s", l.Addr(), srv.Token())
	fmt.Printf("PipeSynth workbench: %s\n", url)
	if *open {
		if err := openBrowser(url); err != nil {
			fmt.Printf("Could not open a browser (%v). Open that address yourself.\n", err)
		} else {
			fmt.Println("Opened in your browser. Press Ctrl-C to stop.")
		}
	} else {
		fmt.Println("Open that address in a browser. Press Ctrl-C to stop.")
	}
	select {
	case err = <-served:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return hs.Shutdown(shutdown)
}

// openBrowser asks the desktop to show url in the default browser, without
// waiting for the browser to exit.
func openBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait() // reap it
	return nil
}
