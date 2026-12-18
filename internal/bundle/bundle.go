// Package bundle packs a compiled pipeline and its custom tools into an archive
// that runs on any machine with the standard tools.
package bundle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"pipesynth/internal/dag"
	"pipesynth/internal/emit"
	"pipesynth/internal/registry"
)

// Info is the content of bundle.json. It tells a host what the pipeline needs.
type Info struct {
	Format   int      `json:"format"`
	Name     string   `json:"name"`
	Entry    string   `json:"entry"`
	Stdin    bool     `json:"reads_stdin"`
	Files    []string `json:"reads_files"`    // relative to the working directory
	Args     int      `json:"arguments"`      // files to name when running it
	ArgNames []string `json:"argument_names"` // what the program calls each, or ""
	Output   string   `json:"output"`         // "stdout", a file, or "argument"
	// OutputArg is the number of the argument that names the output file.
	OutputArg int      `json:"output_argument,omitempty"`
	Requires  []string `json:"requires"` // system tools
	Tools     []Tool   `json:"tools"`

	// Warnings are for the person building the bundle.
	Warnings []string `json:"-"`
}

// Tool is a custom tool in the bundle.
type Tool struct {
	Function string `json:"function"`
	File     string `json:"file"`
	SHA256   string `json:"sha256"`
	Platform string `json:"platform"` // "any" for scripts
}

type file struct {
	name string
	mode int64
	data []byte
}

// Write creates a .tar.gz archive that holds one directory named after the
// pipeline. The same inputs always give the same bytes.
func Write(path string, g *dag.Graph) (*Info, error) {
	if !strings.HasSuffix(path, ".tar.gz") && !strings.HasSuffix(path, ".tgz") {
		return nil, fmt.Errorf("bundle %s: the name must end in .tar.gz or .tgz", path)
	}
	info, files, err := collect(g)
	if err != nil {
		return nil, err
	}
	var archive bytes.Buffer
	if err := pack(&archive, info.Name, files); err != nil {
		return nil, err
	}

	// Write beside the target and rename, so a failure leaves no partial file.
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".bundle-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(archive.Bytes())
	if err = errors.Join(err, tmp.Chmod(0o644), tmp.Close()); err != nil {
		return nil, err
	}
	return info, os.Rename(tmp.Name(), path)
}

func collect(g *dag.Graph) (*Info, []file, error) {
	info := &Info{Format: 1, Name: g.Name, Entry: "run.sh", Output: g.Output, Args: g.Args(), ArgNames: g.ArgNames(), Files: []string{}, Tools: []Tool{}}
	switch {
	case g.OutputArg != nil:
		info.Output, info.OutputArg = "argument", g.OutputArg.Index
	case info.Output == "":
		info.Output = "stdout"
	}
	var files []file
	var extraDeps []string
	seen := map[string]*registry.Manifest{}
	var errs []error
	for _, n := range g.Nodes {
		m := n.Manifest
		switch m.Op {
		case "SourceStdin":
			info.Stdin = true
		case "SourceFile":
			if p, ok := n.Params["path"].(string); ok && !slices.Contains(info.Files, p) {
				info.Files = append(info.Files, p)
			}
		case "SourceExec":
			info.warn("exec runs a shell command; the tools it uses are not checked")
		}
		if m.Dir == "" || seen[m.Binary] == m {
			continue
		}
		if other := seen[m.Binary]; other != nil {
			errs = append(errs, fmt.Errorf("%s and %s both use the file name %s", other.DSLName, m.DSLName, m.Binary))
			continue
		}
		seen[m.Binary] = m
		data, err := readTool(m)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		platform, needs, warnings, err := inspect(data)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", filepath.Join(m.Dir, m.Binary), err))
			continue
		}
		for _, w := range warnings {
			info.warn(m.Binary + " " + w)
		}
		extraDeps = append(extraDeps, needs...)
		name := "bin/" + m.Binary
		files = append(files, file{name, 0o755, data})
		info.Tools = append(info.Tools, Tool{m.DSLName, name, fmt.Sprintf("%x", sha256.Sum256(data)), platform})
	}
	if len(errs) > 0 {
		return nil, nil, errors.Join(errs...)
	}

	script := emit.Bundled(g, extraDeps)
	info.Requires = script.Deps
	if !slices.Contains(info.Requires, "bash") {
		info.Requires = append([]string{"bash"}, info.Requires...)
	}
	var infoJSON bytes.Buffer
	enc := json.NewEncoder(&infoJSON)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(info); err != nil {
		return nil, nil, err
	}
	files = append(files, file{"run.sh", 0o755, []byte(script.Text)}, file{"bundle.json", 0o644, infoJSON.Bytes()})
	slices.SortFunc(files, func(a, b file) int { return strings.Compare(a.name, b.name) })
	return info, files, nil
}

func (i *Info) warn(msg string) {
	if !slices.Contains(i.Warnings, msg) {
		i.Warnings = append(i.Warnings, msg)
	}
}

func readTool(m *registry.Manifest) ([]byte, error) {
	path := filepath.Join(m.Dir, m.Binary)
	st, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("%s does not exist; compile %s first", path, m.DSLName)
	case err != nil:
		return nil, err
	case !st.Mode().IsRegular() || st.Mode()&0o111 == 0:
		return nil, fmt.Errorf("%s is not an executable file", path)
	}
	return os.ReadFile(path)
}

// inspect reports where a tool can run, which system programs it needs, and
// anything that could stop it from running elsewhere.
func inspect(data []byte) (platform string, needs, warnings []string, err error) {
	if bytes.HasPrefix(data, []byte("#!")) {
		line, _, _ := strings.Cut(string(data[2:]), "\n")
		words := strings.Fields(line)
		if len(words) == 0 {
			return "", nil, nil, errors.New("the first line names no interpreter")
		}
		needs = words[:1]
		if filepath.Base(words[0]) == "env" {
			for _, w := range words[1:] { // skip options and VAR=value
				if !strings.HasPrefix(w, "-") && !strings.Contains(w, "=") {
					needs = append(needs, w)
					break
				}
			}
		}
		return "any", needs, nil, nil
	}
	f, err := elf.NewFile(bytes.NewReader(data))
	if err != nil {
		return "", nil, nil, errors.New("neither a Linux program nor a script that starts with #!")
	}
	arch := strings.ToLower(strings.TrimPrefix(f.Machine.String(), "EM_"))
	libs, err := f.ImportedLibraries()
	if err != nil {
		return "", nil, nil, err
	}
	if len(libs) > 0 {
		warnings = append(warnings, "needs "+strings.Join(libs, ", ")+" on the target; compile it with -static to avoid that")
	}
	return "linux/" + arch, nil, warnings, nil
}

// pack writes the archive. Owners and times are fixed so that the result
// depends only on the content.
func pack(w *bytes.Buffer, dir string, files []file) error {
	gz, err := gzip.NewWriterLevel(w, gzip.BestCompression)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(gz)
	when := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	add := func(h tar.Header, data []byte) error {
		h.ModTime, h.Format = when, tar.FormatPAX
		if err := tw.WriteHeader(&h); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	if err := add(tar.Header{Typeflag: tar.TypeDir, Name: dir + "/", Mode: 0o755}, nil); err != nil {
		return err
	}
	bin := false
	for _, f := range files {
		if strings.HasPrefix(f.name, "bin/") && !bin {
			bin = true
			if err := add(tar.Header{Typeflag: tar.TypeDir, Name: dir + "/bin/", Mode: 0o755}, nil); err != nil {
				return err
			}
		}
		if err := add(tar.Header{Typeflag: tar.TypeReg, Name: dir + "/" + f.name, Mode: f.mode, Size: int64(len(f.data))}, f.data); err != nil {
			return err
		}
	}
	return errors.Join(tw.Close(), gz.Close())
}
