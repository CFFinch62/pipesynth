// Package program loads pipeline files in either of their two forms.
package program

import (
	"fmt"
	"os"
	"strings"

	"pipesynth/internal/dag"
	"pipesynth/internal/dsl"
	"pipesynth/internal/registry"
)

// IsJSON reports whether a path names a pipeline graph, not a program.
func IsJSON(path string) bool { return strings.HasSuffix(path, ".json") }

// Load reads and validates a program or a JSON graph. mode, if set, replaces
// the file's own optimization mode.
func Load(reg *registry.Registry, path, mode string) (*dag.Graph, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var g *dag.Graph
	if IsJSON(path) {
		if g, err = dag.Parse(data, reg); err != nil {
			return nil, fmt.Errorf("%s:\n%w", path, err)
		}
	} else if g, err = dsl.Compile(path, string(data), reg); err != nil {
		return nil, fmt.Errorf("compile failed\n%w", err)
	}
	if mode != "" {
		f := g.File()
		f.Mode = mode
		return dag.Build(f, reg)
	}
	return g, nil
}
