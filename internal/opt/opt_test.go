package opt

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"pipesynth/internal/dag"
	"pipesynth/internal/dsl"
	"pipesynth/internal/emit"
	"pipesynth/internal/registry"
)

var programCount = flag.Int("programs", 400, "number of random programs to compare")

func core(t *testing.T) *registry.Registry {
	t.Helper()
	reg, err := registry.Core()
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

// chain renders a one-input graph as: file|sort(unique)|...
func chain(n *dag.Node) string {
	s := n.Manifest.DSLName
	var flags []string
	for _, p := range n.Manifest.Params {
		if v := n.Params[p.Name]; v == true {
			flags = append(flags, p.Name)
		} else if v != nil && p.Type == "column" || p.Name == "buffer" && v != nil {
			flags = append(flags, fmt.Sprint(v))
		}
	}
	if len(flags) > 0 {
		s += "(" + strings.Join(flags, ",") + ")"
	}
	switch len(n.Inputs) {
	case 0:
		return s
	case 1:
		return chain(n.Inputs[0]) + "|" + s
	}
	var in []string
	for _, i := range n.Inputs {
		in = append(in, chain(i))
	}
	return s + "[" + strings.Join(in, " ; ") + "]"
}

func TestRules(t *testing.T) {
	for _, c := range []struct{ src, want string }{
		// Filters move ahead of sorts, past several at once.
		{`file("a") | sort() | match(/x/)`, `file|match|sort`},
		{`file("a") | sort(col=1) | match(/x/) | match(/y/)`, `file|match|match|sort(1)`},
		{`file("a") | sort(unique=true) | match(/x/)`, `file|match|sort(unique)`},
		{`file("a") | sort() | select("$2 > 3 && length($1) < 4")`, `file|select|sort`},
		{"stream s = file(\"s\")\nfile(\"a\") | sort() | filter_by_set(s)", `filter_by_set(whole_line)[file ; file]|sort`},
		// They stay if the sort keeps the first of several lines, the filter
		// carries state or changes lines, or something else reads the sort.
		{`file("a") | sort(col=1, unique=true) | match(/x/)`, `file|sort(1,unique)|match`},
		{`file("a") | sort(numeric=true, unique=true) | match(/x/)`, `file|sort(numeric,unique)|match`},
		{`file("a") | sort() | select("NR > 1")`, `file|sort|select`},
		{`file("a") | sort() | select("!seen[$0]++")`, `file|sort|select`},
		{`file("a") | sort() | select("$1 = 5")`, `file|sort|select`},
		{`file("a") | sort() | select("$1 > 5", fields="1")`, `file|sort|select`},
		{`file("a") | sort() | select("$1 > 5", delimiter=" ")`, `file|sort|select`},
		{`file("a") | sort() | tee("t") | match(/x/)`, `file|sort|tee|match`},
		{`file("a") | sort() | take(5) | match(/x/)`, `file|sort|take|match`},
		{"stream s = file(\"a\") | sort()\nstream m = s | match(/x/)\nzip(s, m)", `zip[file|sort ; file|sort|match]`},
		// Sorting twice.
		{`file("a") | sort() | sort(col=2)`, `file|sort(2)`},
		{`file("a") | sort(unique=true) | sort(unique=true, desc=true)`, `file|sort(desc,unique)`},
		{`file("a") | sort(unique=true) | sort(col=2)`, `file|sort(unique)|sort(2)`},
		{`file("a") | sort(col=1) | sort(col=1, unique=true)`, `file|sort(1)|sort(1,unique)`},
		{`file("a") | sort(col=1, unique=true) | sort()`, `file|sort(1,unique)|sort`},
		// Sorting what is already sorted.
		{"stream a = file(\"a\") | sort()\nstream b = file(\"b\") | sort()\na | diff_left(b) | sort()", `diff_left[file|sort ; file|sort]`},
		{"stream a = file(\"a\") | sort()\nstream b = file(\"b\") | sort()\na | diff_left(b) | sort(unique=true)", `diff_left[file|sort ; file|sort]|uniq`},
		{`file("a") | sort(col=1) | repeated_by_key() | sort(col=1)`, `file|sort(1)|repeated_by_key(1)`},
		{`file("a") | sort(col=1) | repeated_by_key() | sort(col=1, desc=true)`, `file|sort(1)|repeated_by_key(1)|sort(1,desc)`},
		// join leaves ties unsorted, and a claim about a file may hide a missing newline.
		{"stream a = file(\"a\") | sort(col=1)\nstream b = file(\"b\") | sort(col=1)\na | join(b) | sort(col=1)", `join(1,1)[file|sort(1) ; file|sort(1)]|sort(1)`},
		{`file("a", sorted=true) | sort()`, `file(sorted)|sort`},
		// Duplicates.
		{`file("a") | sort() | uniq()`, `file|sort(unique)`},
		{`file("a") | sort() | match(/x/) | uniq()`, `file|match|sort(unique)`},
		{`file("a") | sort(unique=true) | uniq()`, `file|sort(unique)`},
		{`file("a") | sort() | uniq(repeated=true)`, `file|sort|uniq(repeated)`},
		{`file("a") | sort(col=1) | uniq()`, `file|sort(1)|uniq`},
		// Order that nobody sees.
		{`file("a") | sort() | count()`, `file|count`},
		{`file("a") | sort(unique=true) | count()`, `file|sort(unique)|count`},
		{"stream s = file(\"s\") | sort(unique=true)\nfile(\"a\") | filter_by_set(s)", `filter_by_set(whole_line)[file ; file]`},
		// The same, seen through stages that work line by line.
		{`file("a") | sort(col=1) | cut("1") | replace(/a/, "b") | sort(unique=true)`, `file|cut|replace|sort(unique)`},
		{`file("a") | sort(unique=true) | cut("1") | sort(unique=true)`, `file|cut|sort(unique)`},
		{`file("a") | sort(unique=true) | cut("1") | sort()`, `file|sort(unique)|cut|sort`},
		{`file("a") | sort() | extract(/x/) | count()`, `file|extract|count`},
		{`file("a") | sort() | select("NR < 9", fields="1") | sort()`, `file|sort|select|sort`},
		{`file("a") | sort() | skip() | cut("1") | sort()`, `file|sort|skip|cut|sort`},
		// Conversions.
		{`dir(".") | to_lines() | to_nul() | sha256()`, `dir|sha256`},
		{`dir(".") | sort() | count()`, `dir|to_lines|count`},
	} {
		g, err := dsl.Compile("t.ps", "@opt mode = \"smallest\"\n"+c.src, core(t))
		if err != nil {
			t.Errorf("%s: %v", c.src, err)
			continue
		}
		o, notes, err := Optimize(g, core(t))
		if err != nil {
			t.Errorf("%s: %v", c.src, err)
			continue
		}
		if got := chain(o.Root); got != c.want {
			t.Errorf("%s\n got %s\nwant %s\n%s", c.src, got, c.want, strings.Join(notes, "\n"))
		}
	}
}

func TestModes(t *testing.T) {
	const src = "stream a = file(\"a\") | sort()\nstream b = file(\"b\") | extract(/x/) | sort() | uniq()\na | diff_left(b) | sort(desc=true)"
	for mode, want := range map[string]string{
		"none":     `diff_left[file|sort ; file|extract|sort|uniq]|sort(desc)`,
		"smallest": `diff_left[file|sort ; file|extract|sort(unique)]|sort(desc)`,
		"fastest":  `diff_left[file|sort ; file|extract|sort(unique,256M)]|sort(desc,256M)`,
	} {
		g, err := dsl.Compile("t.ps", `@opt mode = "`+mode+"\"\n"+src, core(t))
		if err != nil {
			t.Fatal(err)
		}
		o, _, err := Optimize(g, core(t))
		if err != nil {
			t.Fatal(err)
		}
		if got := chain(o.Root); got != want {
			t.Errorf("%s\n got %s\nwant %s", mode, got, want)
		}
	}
}

func TestPureAwk(t *testing.T) {
	for src, want := range map[string]bool{
		`1`: true, `$3 > 10 && $1 != "a\"b"`: true, `length($0) % 2 == 0 || !($NF ~ "x")`: true, `substr($1, 1, 2) >= -1.5`: true,
		`NR > 1`: false, `x = 1`: false, `$1++`: false, `seen[$0]`: false, `getline`: false, `$1 > y`: false,
		`1 } { print`: false, `$x`: false, `NFx`: false, `lengthy`: false, `rand() < 1`: false, `"unclosed`: false, `/re/`: false,
	} {
		if got := pureAwk(src); got != want {
			t.Errorf("%s: got %v", src, got)
		}
	}
}

// randomGraph builds a valid program of sorts, filters and joins. Programs that
// break a contract are discarded by the caller.
func randomGraph(r *rand.Rand) dag.File {
	f := dag.File{Name: "random", Mode: "fastest"}
	add := func(op string, params map[string]any, inputs ...string) string {
		id := fmt.Sprintf("n%d", len(f.Nodes))
		f.Nodes = append(f.Nodes, dag.FileNode{ID: id, Op: op, Params: params, Inputs: inputs})
		return id
	}
	coin := func(n int) bool { return r.Intn(n) == 0 }
	sortParams := func() map[string]any {
		p := map[string]any{"unique": coin(3), "numeric": coin(4), "desc": coin(4)}
		if coin(2) {
			p["col"] = float64(1 + r.Intn(3))
		}
		return p
	}
	patterns := []string{"a", "^b", "1", "\t", "^$", "a$"}
	predicates := []string{"$1 > 1", `$2 == "a"`, "NF > 1", "NR % 2", "!seen[$1]++", "length($0) > 2"}
	var stage func(in string) string
	stage = func(in string) string {
		switch r.Intn(19) {
		case 16:
			return add("SliceColumns", map[string]any{"columns": []string{"1", "2-", "1,3"}[r.Intn(3)]}, in)
		case 17:
			return add("RegexReplace", map[string]any{"pattern": patterns[r.Intn(len(patterns))], "replacement": "b&"}, in)
		case 18:
			return add("ExtractMatches", map[string]any{"pattern": []string{"a", "[0-9]+", ".*"}[r.Intn(3)]}, in)
		case 0, 1, 2, 3:
			return add("Sort", sortParams(), in)
		case 4, 5:
			return add("FilterMatch", map[string]any{"pattern": patterns[r.Intn(len(patterns))], "invert": coin(3)}, in)
		case 6:
			return add("FilterAndProject", map[string]any{"predicate": predicates[r.Intn(len(predicates))]}, in)
		case 7, 8:
			return add("DedupAdjacent", map[string]any{"repeated": coin(4)}, in)
		case 9:
			return add("TakeFirst", map[string]any{"count": float64(r.Intn(8))}, in)
		case 10:
			return add("SkipFirst", nil, in)
		case 11:
			return add("CountAdjacent", nil, in)
		case 12:
			return add("CountRecords", nil, in)
		case 13:
			return add([]string{"LinesToNul", "NulToLines"}[r.Intn(2)], nil, in)
		case 14:
			return add("RepeatedByKey", nil, in)
		default:
			return add("TapStream", map[string]any{"tap_path": "tap" + fmt.Sprint(len(f.Nodes))}, in)
		}
	}
	pipeline := func(in string) string {
		for i := r.Intn(5); i > 0; i-- {
			in = stage(in)
		}
		return in
	}
	source := func() string { return add("SourceFile", map[string]any{"path": []string{"x", "y"}[r.Intn(2)]}) }
	cur := pipeline(source())
	for coin(2) {
		other := source()
		if coin(3) {
			other = f.Nodes[r.Intn(len(f.Nodes))].ID // share a stream
		}
		other = pipeline(other)
		switch r.Intn(5) {
		case 0:
			cur = add("FilterBySet", map[string]any{"whole_line": coin(2)}, cur, other)
		case 1:
			cur = add("ZipStreams", nil, cur, other)
		case 2:
			cur = add("InnerJoin", nil, add("Sort", map[string]any{"col": 1.0}, cur), add("Sort", map[string]any{"col": 1.0}, other))
			if coin(2) { // tempting to drop, but join leaves ties unsorted
				cur = add("Sort", map[string]any{"col": 1.0}, cur)
			}
		default:
			op := []string{"SetDifferenceLeft", "SetIntersect"}[r.Intn(2)]
			cur = add(op, nil, add("Sort", map[string]any{"unique": coin(2)}, cur), add("Sort", nil, other))
		}
		cur = pipeline(cur)
	}
	f.Root = cur
	return f
}

// randomData is full of near-duplicates, numeric ties, empty and short lines.
func randomData(r *rand.Rand) string {
	cells := []string{"a", "b", "1", "1.0", "01", "10", "", "a b", "-1", "\x00", "\x01", "\xff"}
	var b strings.Builder
	for i := r.Intn(25); i > 0; i-- {
		for c := r.Intn(4); c > 0; c-- {
			b.WriteString(cells[r.Intn(len(cells))] + "\t")
		}
		b.WriteString(cells[r.Intn(len(cells))] + "\n")
	}
	s := b.String()
	if r.Intn(3) == 0 {
		s = strings.TrimSuffix(s, "\n")
	}
	return s
}

// execute runs a graph and returns everything it writes, including tap files.
func execute(g *dag.Graph, dir string, data map[string]string) (string, error) {
	if err := os.Mkdir(dir, 0o755); err != nil {
		return "", err
	}
	for name, content := range data {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			return "", err
		}
	}
	cmd := exec.Command("bash", "-c", emit.Bash(g).Text)
	cmd.Dir = dir
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return "", err
	}
	result := fmt.Sprintf("exit %d\n%s", cmd.ProcessState.ExitCode(), out.String())
	taps, err := filepath.Glob(filepath.Join(dir, "tap*"))
	if err != nil {
		return "", err
	}
	for _, t := range taps {
		content, err := os.ReadFile(t)
		if err != nil {
			return "", err
		}
		result += fmt.Sprintf("\n%s: %s", filepath.Base(t), content)
	}
	return result, nil
}

// Optimized programs must write exactly the same bytes as the originals.
func TestRandomProgramsAreUnchanged(t *testing.T) {
	programs := *programCount
	if testing.Short() {
		programs = 50
	}
	reg := core(t)
	type job struct {
		seed     int64
		plain, o *dag.Graph
		notes    []string
	}
	var jobs []job
	fired := map[string]int{}
	for seed := int64(0); len(jobs) < programs; seed++ {
		g, err := dag.Build(randomGraph(rand.New(rand.NewSource(seed))), reg)
		if err != nil {
			continue // not a valid program
		}
		o, notes, err := Optimize(g, reg)
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		if len(notes) == 0 {
			continue // nothing to compare
		}
		for _, n := range notes {
			for _, kind := range []string{"filter before", "sorts again", "already sorted", "uniq instead", "no duplicates", "merged", "ignores order", "cancel", "buffer"} {
				if strings.Contains(n, kind) {
					fired[kind]++
				}
			}
		}
		jobs = append(jobs, job{seed, g, o, notes})
	}
	for _, kind := range []string{"filter before", "sorts again", "already sorted", "uniq instead", "no duplicates", "merged", "ignores order", "cancel", "buffer"} {
		if fired[kind] == 0 && !testing.Short() {
			t.Errorf("no random program exercised %q", kind)
		}
	}
	t.Logf("rewrites tested: %v", fired)

	tmp := t.TempDir()
	queue := make(chan job)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range queue {
				r := rand.New(rand.NewSource(j.seed))
				for round := range 3 {
					data := map[string]string{"x": randomData(r), "y": randomData(r)}
					base := filepath.Join(tmp, fmt.Sprintf("%d-%d", j.seed, round))
					want, err := execute(j.plain, base+"a", data)
					if err != nil {
						t.Error(err)
						return
					}
					got, err := execute(j.o, base+"b", data)
					if err != nil {
						t.Error(err)
						return
					}
					if got != want {
						t.Errorf("seed %d, data %q\noriginal\n%s\noptimized\n%s\nrewrites\n%s\n got %q\nwant %q",
							j.seed, data, emit.Bash(j.plain).Text, emit.Bash(j.o).Text, strings.Join(j.notes, "\n"), got, want)
						break
					}
				}
			}
		}()
	}
	for _, j := range jobs {
		queue <- j
	}
	close(queue)
	wg.Wait()
}
