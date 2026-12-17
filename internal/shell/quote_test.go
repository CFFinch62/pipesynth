package shell

import (
	"math/rand"
	"os/exec"
	"strings"
	"testing"
)

// Every quoted word must survive a round trip through bash unchanged.
func TestQuoteRoundTrip(t *testing.T) {
	words := []string{"", "plain", "it's", "a b", "$(id)", "`id`", "a\tb", "a\nb'\\", "~", "{a,b}", "a=b", "é", "\x01" + "7", "!x", "*", "-n"}
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 500; i++ {
		b := make([]byte, rng.Intn(12))
		for j := range b {
			b[j] = byte(1 + rng.Intn(255)) // NUL is excluded by contract
		}
		words = append(words, string(b))
	}
	var script strings.Builder
	script.WriteString(`printf '%s\0'`)
	for _, w := range words {
		script.WriteString(" " + Quote(w))
	}
	cmd := exec.Command("bash")
	cmd.Env = []string{"LC_ALL=C", "PATH=/usr/bin:/bin"}
	cmd.Stdin = strings.NewReader(script.String() + "\n")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if len(got) != len(words) {
		t.Fatalf("got %d words, want %d", len(got), len(words))
	}
	for i := range words {
		if got[i] != words[i] {
			t.Errorf("word %d: %q became %q via %s", i, words[i], got[i], Quote(words[i]))
		}
	}
}
