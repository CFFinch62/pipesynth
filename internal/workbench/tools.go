package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"pipesynth/internal/dag"
	"pipesynth/internal/dsl"
	"pipesynth/internal/gap"
	"pipesynth/internal/registry"
)

// buildTimeout limits a compiler run.
const buildTimeout = 2 * time.Minute

// maxToolFile is the largest tool file the page edits.
const maxToolFile = 1 << 20

// registry returns the tools as they were last loaded.
func (s *Server) registry() *registry.Registry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reg
}

// reloadTools reads the tools directory again. A directory that does not
// exist yet has no tools; the Gap Builder creates it.
func (s *Server) reloadTools() error {
	reg := s.base.With()
	if s.tools != "" {
		if err := reg.AddTools(s.tools); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	s.mu.Lock()
	s.reg = reg
	s.mu.Unlock()
	return nil
}

// toolState says whether a custom tool can run: "ready"; "stale", when its
// source is newer than its binary; or "unbuilt". System tools get "".
func toolState(m *registry.Manifest) string {
	if m.Dir == "" {
		return ""
	}
	bin, err := os.Stat(filepath.Join(m.Dir, m.Binary))
	if err != nil || !bin.Mode().IsRegular() || bin.Mode()&0o111 == 0 {
		return "unbuilt"
	}
	if src := sourceFile(m); src != "" && src != m.Binary {
		if st, err := os.Stat(filepath.Join(m.Dir, src)); err == nil && st.ModTime().After(bin.ModTime()) {
			return "stale"
		}
	}
	return "ready"
}

// sourceFile names the file a custom tool is written in, or "" if the
// workbench cannot tell: the one gap_spec.json names, else NAME.c, else the
// binary itself if it is a script.
func sourceFile(m *registry.Manifest) string {
	var spec struct {
		File string `json:"scaffold_file"`
	}
	if data, err := os.ReadFile(filepath.Join(m.Dir, "gap_spec.json")); err == nil && json.Unmarshal(data, &spec) == nil &&
		safeName(spec.File) && isFile(filepath.Join(m.Dir, spec.File)) {
		return spec.File
	}
	if isFile(filepath.Join(m.Dir, m.Binary+".c")) {
		return m.Binary + ".c"
	}
	if isScript(filepath.Join(m.Dir, m.Binary)) {
		return m.Binary
	}
	return ""
}

// safeName accepts a plain file name that a command cannot take for an option.
func safeName(name string) bool {
	return name != "" && filepath.Base(name) == name && !strings.HasPrefix(name, "-")
}

func isFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

func isScript(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 2)
	_, err = f.Read(head)
	return err == nil && string(head) == "#!"
}

// isPython reports whether a script runs with Python.
func isPython(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	line := make([]byte, 128)
	n, _ := f.Read(line)
	first, _, _ := bytes.Cut(line[:n], []byte("\n"))
	return bytes.HasPrefix(first, []byte("#!")) && bytes.Contains(first, []byte("python"))
}

type toolFile struct {
	Name     string `json:"name"`
	Text     string `json:"text"`
	ReadOnly bool   `json:"read_only"`
	Note     string `json:"note"` // why it is read-only, or what it is
}

type toolInfo struct {
	Name   string     `json:"name"`
	Dir    string     `json:"dir"`
	Binary string     `json:"binary"`
	State  string     `json:"state"`
	Build  string     `json:"build"` // what the Build button does, as a command; "" if it cannot
	Files  []toolFile `json:"files"`
}

// customTool finds a tool from the tools directory by its function name.
func (s *Server) customTool(name string) (*registry.Manifest, error) {
	m := s.registry().LookupDSL(name)
	if m == nil || m.Dir == "" {
		return nil, fmt.Errorf("no custom tool provides %q", name)
	}
	return m, nil
}

// editable lists the files of a tool that the page may change.
func editable(m *registry.Manifest) []string {
	files := []string{}
	if src := sourceFile(m); src != "" {
		files = append(files, src)
	}
	return append(files, "manifest.json")
}

// buildCommand returns what the Build button runs: the compiler for C, or a
// syntax check for Python.
func buildCommand(m *registry.Manifest) []string {
	src := sourceFile(m)
	if cmd := gap.BuildCommand(src, m.Binary); cmd != nil {
		return cmd
	}
	if src == m.Binary && isPython(filepath.Join(m.Dir, src)) {
		return []string{"python3", "-c", "import sys; compile(open(sys.argv[1], 'rb').read(), sys.argv[1], 'exec')", src}
	}
	return nil
}

func (s *Server) describeTool(m *registry.Manifest) (*toolInfo, error) {
	info := &toolInfo{Name: m.DSLName, Dir: m.Dir, Binary: m.Binary, State: toolState(m), Files: []toolFile{}}
	if cmd := buildCommand(m); cmd != nil {
		if cmd[0] == "python3" {
			info.Build = "check the Python syntax"
		} else {
			info.Build = strings.Join(cmd, " ")
		}
	}
	names := append(editable(m), "gap_spec.json")
	for i, name := range names {
		f := toolFile{Name: name, ReadOnly: i == len(names)-1}
		switch {
		case name == "manifest.json":
			f.Note = "How the compiler calls the tool. Saving it reloads the tools."
		case f.ReadOnly:
			f.Note = "What the program needs, as worked out when the tool was started. For reference; editing it changes nothing."
		default:
			f.Note = "The tool's code. It reads standard input and writes standard output."
		}
		data, err := os.ReadFile(filepath.Join(m.Dir, name))
		switch {
		case errors.Is(err, fs.ErrNotExist) && f.ReadOnly:
			continue
		case err != nil:
			return nil, err
		case len(data) > maxToolFile:
			f.Text, f.ReadOnly, f.Note = "", true, "Too large to edit here."
		default:
			f.Text = string(data)
		}
		info.Files = append(info.Files, f)
	}
	return info, nil
}

// tool describes a custom tool and its files.
func (s *Server) tool(req *request) (any, error) {
	m, err := s.customTool(req.Name)
	if err != nil {
		return nil, err
	}
	return s.describeTool(m)
}

// toolResult is the answer to a change to the tools: the tool as it now is,
// and the functions, which the change may have added to or altered.
func (s *Server) toolResult(m *registry.Manifest, extra map[string]any) (any, error) {
	info, err := s.describeTool(m)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"tool": info, "functions": functions(s.registry())}
	for k, v := range extra {
		out[k] = v
	}
	return out, nil
}

// createTool writes the starter code for one of the program's gaps.
func (s *Server) createTool(req *request) (any, error) {
	if s.tools == "" {
		return nil, errors.New("the workbench has no tools directory; start it with -tools DIR")
	}
	found, err := dsl.FindGaps(s.programName(), req.Source, s.registry())
	if err != nil {
		return nil, fmt.Errorf("fix the other errors in the program first:\n%w", err)
	}
	var g *dsl.Gap
	for _, f := range found {
		if f.Manifest.DSLName == req.Name {
			g = f
		}
	}
	if g == nil {
		return nil, fmt.Errorf("the program has no gap called %q", req.Name)
	}
	if _, err := gap.Write(s.tools, req.Lang, []*dsl.Gap{g}); err != nil {
		return nil, err
	}
	if err := s.reloadTools(); err != nil {
		return nil, err
	}
	m, err := s.customTool(req.Name)
	if err != nil {
		return nil, err
	}
	return s.toolResult(m, nil)
}

// saveTool replaces one of a tool's editable files. A manifest that does not
// load is put back as it was.
func (s *Server) saveTool(req *request) (any, error) {
	m, err := s.customTool(req.Name)
	if err != nil {
		return nil, err
	}
	allowed := false
	for _, name := range editable(m) {
		allowed = allowed || name == req.File
	}
	if !allowed {
		return nil, fmt.Errorf("%s is not one of the files of %s that the workbench edits", req.File, req.Name)
	}
	if len(req.Text) > maxToolFile {
		return nil, errors.New("the file is too large")
	}
	dir, path := m.Dir, filepath.Join(m.Dir, req.File)
	old, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if err := writeFile(path, []byte(req.Text), 0o644); err != nil {
		return nil, err
	}
	if req.File == "manifest.json" {
		if err := s.reloadTools(); err != nil {
			if rerr := writeFile(path, old, 0o644); rerr != nil {
				return nil, errors.Join(err, rerr)
			}
			if rerr := s.reloadTools(); rerr != nil {
				return nil, errors.Join(err, rerr)
			}
			return nil, fmt.Errorf("manifest.json not saved: %w", err)
		}
		// The function may have a new name.
		if m = s.toolIn(dir); m == nil {
			return nil, errors.New("the tools no longer include " + dir)
		}
	}
	return s.toolResult(m, nil)
}

// toolIn finds the tool loaded from a directory.
func (s *Server) toolIn(dir string) *registry.Manifest {
	for _, m := range s.registry().All() {
		if m.Dir == dir {
			return m
		}
	}
	return nil
}

// buildTool compiles a C tool, or checks a Python one, and reports what the
// compiler said.
func (s *Server) buildTool(req *request) (any, error) {
	m, err := s.customTool(req.Name)
	if err != nil {
		return nil, err
	}
	argv := buildCommand(m)
	if argv == nil {
		return nil, fmt.Errorf("the workbench builds tools written in C and checks Python ones; build %s yourself in %s", m.Binary, m.Dir)
	}
	s.buildMu.Lock()
	defer s.buildMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), buildTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = m.Dir
	cmd.WaitDelay = time.Second // a compiler's children may hold the output open
	out := &capped{max: 64 << 10}
	cmd.Stdout, cmd.Stderr = out, out
	err = cmd.Run()
	ok := err == nil
	output := strings.TrimRight(strings.ToValidUTF8(out.buf.String(), "?"), "\n")
	if err != nil {
		var exit *exec.ExitError
		if ctx.Err() != nil {
			output += fmt.Sprintf("\nstopped after %v", buildTimeout)
		} else if !errors.As(err, &exit) {
			output += "\n" + err.Error() // the compiler did not start
		}
		output = strings.TrimLeft(output, "\n")
	}
	if err := s.reloadTools(); err != nil {
		return nil, err
	}
	if m = s.toolIn(m.Dir); m == nil {
		return nil, errors.New("the tool's manifest no longer loads")
	}
	return s.toolResult(m, map[string]any{"ok": ok, "output": output, "command": strings.Join(argv, " ")})
}

// capped keeps the first max bytes written to it. The buffer is a named field:
// an embedded one would let io.Copy bypass Write through ReadFrom.
type capped struct {
	buf bytes.Buffer
	max int
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.max - c.buf.Len(); room > 0 {
		c.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// toolDirs lists the directories of the custom tools a graph runs.
func toolDirs(nodes []*dag.Node) []string {
	dirs := []string{}
	for _, n := range nodes {
		if d := n.Manifest.Dir; d != "" && !slices.Contains(dirs, d) {
			dirs = append(dirs, d)
		}
	}
	return dirs
}
