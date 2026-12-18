// Package workbench serves the PipeSynth workbench: a page for writing a
// program, seeing its graph and looking at the data on any edge.
//
// The server runs the user's pipelines, so it accepts only requests that come
// from the page it served: the host must be a loopback name, which stops DNS
// rebinding, and every API call must carry the token printed at startup, which
// stops other users and other sites.
package workbench

import (
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"pipesynth/internal/dsl"
	"pipesynth/internal/registry"
)

//go:embed static
var static embed.FS

// Options configure a Server.
type Options struct {
	Registry *registry.Registry // the system tools
	Tools    string             // directory of custom tools, which the Gap Builder adds to; "" for none
	Path     string             // the program file; "" until the user saves one
	Timeout  time.Duration      // longest a probe may run
	Version  string             // of the program, which the About dialog shows; "" if unknown
}

// Server is the workbench's HTTP handler.
type Server struct {
	base    *registry.Registry
	tools   string
	timeout time.Duration
	version string
	token   string
	mux     *http.ServeMux

	mu   sync.Mutex
	path string
	reg  *registry.Registry // base and the custom tools; replaced, never changed

	buildMu sync.Mutex // one build at a time
}

// maxBody limits a request, which carries the program and the sample data.
const maxBody = 32 << 20

// New returns a server with a fresh token.
func New(opt Options) (*Server, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	s := &Server{base: opt.Registry, tools: opt.Tools, timeout: opt.Timeout, version: opt.Version, token: hex.EncodeToString(b), path: opt.Path, mux: http.NewServeMux()}
	if err := s.reloadTools(); err != nil {
		return nil, err
	}
	assets, err := fs.Sub(static, "static")
	if err != nil {
		return nil, err
	}
	s.mux.Handle("/static/", http.StripPrefix("/static/", http.FileServer(http.FS(assets))))
	s.mux.HandleFunc("/", s.page)
	s.mux.HandleFunc("/guide", s.guide) // no token: it is documentation, and shows nothing of the user's
	s.mux.HandleFunc("/api/state", s.api(s.state))
	s.mux.HandleFunc("/api/compile", s.api(s.compile))
	s.mux.HandleFunc("/api/probe", s.api(s.probe))
	s.mux.HandleFunc("/api/command", s.api(s.command))
	s.mux.HandleFunc("/api/edit", s.api(s.edit))
	s.mux.HandleFunc("/api/save", s.api(s.save))
	s.mux.HandleFunc("/api/files", s.api(s.files))
	s.mux.HandleFunc("/api/open", s.api(s.open))
	s.mux.HandleFunc("/api/export", s.api(s.export))
	s.mux.HandleFunc("/api/tool", s.api(s.tool))
	s.mux.HandleFunc("/api/tool/create", s.api(s.createTool))
	s.mux.HandleFunc("/api/tool/save", s.api(s.saveTool))
	s.mux.HandleFunc("/api/tool/build", s.api(s.buildTool))
	return s, nil
}

// Token is the secret that the page's address carries.
func (s *Server) Token() string { return s.token }

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
	}
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		http.Error(w, "the workbench answers only on 127.0.0.1", http.StatusForbidden)
		return
	}
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self'; img-src 'self' data:; frame-ancestors 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer") // the page's address holds the token
	h.Set("Cache-Control", "no-store")
	s.mux.ServeHTTP(w, r)
}

func (s *Server) page(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if !s.validToken(r.URL.Query().Get("token")) {
		http.Error(w, "open the address that pipesynth workbench printed; it includes a token", http.StatusForbidden)
		return
	}
	page, err := static.ReadFile("static/index.html")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(page)
}

func (s *Server) validToken(t string) bool {
	return subtle.ConstantTimeCompare([]byte(t), []byte(s.token)) == 1
}

// request is what the page sends; each call uses some of the fields.
type request struct {
	Source string   `json:"source"`
	Node   string   `json:"node"`
	Sample string   `json:"sample"`
	Args   []string `json:"args"` // files for the program's arg sources
	Path   string   `json:"path"`
	Edit   dsl.Edit `json:"edit"`
	Name   string   `json:"name"` // a function, for the Gap Builder
	Lang   string   `json:"lang"` // starter code language
	File   string   `json:"file"` // one of a custom tool's files
	Text   string   `json:"text"`
}

// api checks a call and writes the handler's result, or its error, as JSON.
func (s *Server) api(handle func(*request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.validToken(r.Header.Get("X-Workbench-Token")) {
			http.Error(w, "missing or wrong token", http.StatusForbidden)
			return
		}
		req := &request{}
		if r.Method == http.MethodPost {
			if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
				http.Error(w, "send JSON", http.StatusUnsupportedMediaType)
				return
			}
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(req); err != nil {
				http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
				return
			}
		} else if r.Method != http.MethodGet {
			http.Error(w, "use GET or POST", http.StatusMethodNotAllowed)
			return
		}
		result, err := handle(req)
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			w.WriteHeader(http.StatusUnprocessableEntity)
			result = map[string]string{"error": err.Error()}
		}
		json.NewEncoder(w).Encode(result)
	}
}

type function struct {
	Name        string  `json:"name"`
	Signature   string  `json:"signature"`
	Description string  `json:"description"`
	Streams     int     `json:"streams"`
	Params      []param `json:"params"`
	Custom      bool    `json:"custom"` // a tool in the tools directory
}

type param struct {
	Name     string   `json:"name"`
	Type     string   `json:"type"`
	Label    string   `json:"label"` // the type as people read it
	Required bool     `json:"required"`
	Default  any      `json:"default"`
	Enum     []string `json:"enum"`
	Min      *int     `json:"min"`
}

func (s *Server) state(*request) (any, error) {
	// Tools may have changed on disk since the last page load.
	if err := s.reloadTools(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	path := s.path
	s.mu.Unlock()
	source, exists := "", false
	if path != "" {
		data, err := os.ReadFile(path)
		switch {
		case err == nil:
			source, exists = string(data), true
		case !errors.Is(err, fs.ErrNotExist):
			return nil, err
		}
	}
	return map[string]any{
		"path":      path,
		"exists":    exists,
		"source":    source,
		"functions": functions(s.registry()),
		"tools":     s.tools,
		"timeout":   s.timeout.Seconds(),
		"version":   s.version,
	}, nil
}

// functions describes every function the page can complete and edit.
func functions(reg *registry.Registry) []function {
	fns := []function{}
	for _, m := range reg.All() {
		f := function{Name: m.DSLName, Description: m.Description, Streams: len(m.IO.Inputs), Params: []param{}, Custom: m.Dir != ""}
		labels := make([]string, len(m.Params))
		for i := range m.Params {
			p := &m.Params[i]
			labels[i] = p.TypeLabel()
			label := strings.TrimPrefix(labels[i], p.Name+":") // the form shows the name already
			if p.TakesScriptArg() {
				label += " · or $1, $2, … for an argument of the script"
			}
			f.Params = append(f.Params, param{p.Name, p.Type, label, p.Required, p.Default, p.Enum, p.Min})
		}
		f.Signature = m.DSLName + "(" + strings.Join(labels, ", ") + ")"
		fns = append(fns, f)
	}
	return fns
}

// edit changes the program as the graph asks and returns the new source. A
// program with gaps is edited with their placeholders, as the graph shows it.
func (s *Server) edit(req *request) (any, error) {
	reg := s.compileSource(req.Source, false).reg
	if reg == nil {
		reg = s.registry()
	}
	out, err := dsl.Apply(s.programName(), req.Source, reg, req.Edit)
	if err != nil {
		return nil, err
	}
	return map[string]string{"source": out}, nil
}

// save writes the program, to the path given if the server has none yet.
func (s *Server) save(req *request) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := s.path
	if path == "" {
		if req.Path == "" {
			return nil, errors.New("choose a file name for the program")
		}
		if !strings.HasSuffix(req.Path, ".ps") {
			return nil, errors.New("a program's file name ends in .ps")
		}
		path = req.Path
	}
	if err := writeFile(path, []byte(req.Source), 0o644); err != nil {
		return nil, err
	}
	s.path = path
	return map[string]string{"path": path}, nil
}

// maxListed limits the programs that files lists, and listDepth how far below
// a folder it looks.
const (
	maxListed = 500
	listDepth = 4
)

// files lists the programs the page offers to open: those in the folder the
// workbench started in and below it, and those beside the open program.
func (s *Server) files(*request) (any, error) {
	s.mu.Lock()
	current := s.path
	s.mu.Unlock()
	found := []string{}
	more := false
	walk := func(root string, depth int) {
		filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil // a folder that cannot be read is left out
			}
			name := d.Name()
			if d.IsDir() {
				if path != root && (strings.HasPrefix(name, ".") || name == "node_modules" || strings.Count(filepath.Clean(path), string(filepath.Separator)) >= depth) {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(name, ".ps") && d.Type().IsRegular() && !slices.Contains(found, path) {
				if len(found) >= maxListed {
					more = true
					return filepath.SkipAll
				}
				found = append(found, path)
			}
			return nil
		})
	}
	walk(".", listDepth)
	if dir := filepath.Dir(current); current != "" && dir != "." {
		walk(dir, 0) // that folder only
	}
	for i, p := range found {
		found[i] = filepath.Clean(p)
	}
	sort.Strings(found)
	return map[string]any{"files": slices.Compact(found), "more": more, "current": current}, nil
}

// open makes another program the one the workbench edits; an empty path
// starts a new one, which has no file until it is saved. The page then loads
// its state again.
func (s *Server) open(req *request) (any, error) {
	if req.Path != "" {
		if !strings.HasSuffix(req.Path, ".ps") {
			return nil, errors.New("a program's file name ends in .ps")
		}
		st, err := os.Stat(req.Path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil, fmt.Errorf("there is no file %s", req.Path)
		case err != nil:
			return nil, err
		case !st.Mode().IsRegular():
			return nil, fmt.Errorf("%s is not a file", req.Path)
		case st.Size() > maxBody:
			return nil, fmt.Errorf("%s is too large to be a program", req.Path)
		}
		f, err := os.Open(req.Path) // so that a file that cannot be read is said now
		if err != nil {
			return nil, err
		}
		f.Close()
	}
	s.mu.Lock()
	s.path = req.Path
	s.mu.Unlock()
	return map[string]string{"path": req.Path}, nil
}

// export compiles the program, optimized, and writes the script.
func (s *Server) export(req *request) (any, error) {
	if req.Path == "" {
		return nil, errors.New("choose a file name for the script")
	}
	s.mu.Lock()
	program := s.path
	s.mu.Unlock()
	if program != "" && samePath(req.Path, program) {
		return nil, errors.New("that is the program's own file; choose another name for the script")
	}
	c := s.compileSource(req.Source, true)
	if !c.OK {
		return nil, errors.New("fix the errors in the program first")
	}
	if err := writeFile(req.Path, []byte(c.Script), 0o755); err != nil {
		return nil, err
	}
	return map[string]any{"path": req.Path, "bytes": len(c.Script), "tools": toolDirs(c.graph.Nodes)}, nil
}

func samePath(a, b string) bool {
	a, errA := filepath.Abs(a)
	b, errB := filepath.Abs(b)
	return errA == nil && errB == nil && a == b
}

// writeFile replaces a file only once the new content is complete. An existing
// file keeps its mode.
func writeFile(path string, data []byte, mode os.FileMode) error {
	if st, err := os.Stat(path); err == nil {
		if st.IsDir() {
			return errors.New(path + " is a directory")
		}
		mode = st.Mode().Perm()
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Chmod(mode), f.Close()); err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}
