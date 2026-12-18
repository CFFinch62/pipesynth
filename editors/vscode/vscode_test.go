// Package vscode holds the VS Code extension. Its only Go is this test, which
// runs the extension's own tests against a freshly built pipesynth.
package vscode

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestExtension(t *testing.T) {
	for _, name := range []string{"package.json", "language-configuration.json", "syntaxes/pipesynth.tmLanguage.json"} {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		var v map[string]any
		if err := json.Unmarshal(data, &v); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if testing.Short() {
		t.Skip("builds the program")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	bin := filepath.Join(t.TempDir(), "pipesynth")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/pipesynth").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	cmd := exec.Command(node, "--test")
	cmd.Env = append(os.Environ(), "PIPESYNTH="+bin)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
}
