package emit

import (
	"math/rand"
	"os/exec"
	"sort"
	"strings"
	"testing"
)

// faultyComm makes a script see a comm that calls sorted input unsorted, as
// the comm of uutils coreutils 0.10 does, and run awk as the named program.
func faultyComm(script, awk string) string {
	fake := "export LC_ALL=C\ncomm() { echo 'comm: file 1 is not in sorted order' >&2; return 1; }\n"
	if awk != "awk" {
		fake += "awk() { " + awk + " \"$@\"; }\n"
	}
	if !strings.Contains(script, "export LC_ALL=C\n") {
		panic("the script has no place for the fake")
	}
	return strings.Replace(script, "export LC_ALL=C\n", fake, 1)
}

func setScript(t *testing.T, op, file string) string {
	return compileNodes(t, `{"id":"in","op":"SourceStdin","params":{"sorted":true}},{"id":"f","op":"SourceFile","params":{"path":"`+file+`","sorted":true}},{"id":"r","op":"`+op+`","inputs":["in","f"]}`)
}

// Where comm compares lines wrongly, the set operations still give what a
// correct comm gives, with any awk.
func TestSetOperationsWithoutComm(t *testing.T) {
	awks := []string{"awk"}
	for _, name := range []string{"gawk", "mawk"} {
		if _, err := exec.LookPath(name); err == nil {
			awks = append(awks, name)
		}
	}
	type input struct{ a, b string }
	inputs := []input{
		{"a\na\tb\nb\n", "a\tb\nc\n"}, // what the faulty comm gets wrong
		{"a\na\x01b\n", "a\na\x01b\n"},
		{"a\na\x00b\na\x00c\n", "a\x00c\nb\n"}, // NUL, as in a file name that held a newline
		{"a\x00c\na\x00b\n", "a\n"},            // unsorted after a NUL
		{"", "a\n"},
		{"a\n", ""},
		{"\n\na\na\na\nb", "\na\na\nc"}, // repeats pair off; no newline at the end
		{"10\n9\n", "10\n9.0\n"},        // text, not numbers
		{"1e3\n1000\n", "1000\n"},       // unsorted for a comm, though equal as numbers
		{"a\\n\nb\\\n", "a\\n\n"},
		{"b\na\n", "a\n"},       // the first is unsorted
		{"a\n", "b\na\n"},       // the second is unsorted
		{"a\n", "a\nc\nb\n"},    // unsorted after the first has ended
		{"a\nz\n", "b\nc\na\n"}, // unsorted while lines are skipped
	}
	rng := rand.New(rand.NewSource(7))
	sorted := func() string {
		lines := make([]string, rng.Intn(12))
		for i := range lines {
			for n := rng.Intn(4); n >= 0; n-- {
				lines[i] += string("ab\t 1\x7f"[rng.Intn(6)])
			}
		}
		sort.Strings(lines)
		if len(lines) == 0 {
			return ""
		}
		return strings.Join(lines, "\n") + "\n"
	}
	for i := 0; i < 40; i++ {
		inputs = append(inputs, input{sorted(), sorted()})
	}
	for _, op := range []string{"SetIntersect", "SetDifferenceLeft"} {
		real := setScript(t, op, "b=1")
		if !strings.Contains(real, "\nsetop --check-order ") {
			t.Fatalf("the script does not use setop:\n%s", real)
		}
		for i, in := range inputs {
			want, wantErr, wantCode := run(t, real, in.a, files{"b=1": in.b})
			if i == 0 && (wantCode != 0 || strings.Contains(want, "a\tb") != (op == "SetIntersect")) {
				if commRejectsNUL(t) {
					t.Skip("this system's comm is the faulty one, so there is nothing to compare with")
				}
				t.Fatalf("%s with comm: exit %d, %q, %s", op, wantCode, want, wantErr)
			}
			for _, awk := range awks {
				got, gotErr, code := run(t, faultyComm(real, awk), in.a, files{"b=1": in.b})
				if got != want || code != wantCode || (gotErr == "") != (wantErr == "") {
					t.Errorf("%s with %s on %q and %q:\n got %q, exit %d, stderr %q\nwant %q, exit %d, stderr %q", op, awk, in.a, in.b, got, code, gotErr, want, wantCode, wantErr)
				}
				if wantCode != 0 && !strings.Contains(gotErr, "is not in sorted order") {
					t.Errorf("%s with %s: stderr %q", op, awk, gotErr)
				}
			}
		}
		// A second file that is not there is a failure.
		for _, awk := range awks {
			if _, errOut, code := run(t, faultyComm(real, awk), "a\n", nil); code == 0 || !strings.Contains(errOut, "cannot read") {
				t.Errorf("%s with %s, no file: exit %d, stderr %q", op, awk, code, errOut)
			}
		}
	}
	// Both inputs can be streams, and a file's name can be anything.
	both := compileNodes(t, `{"id":"in","op":"SourceStdin"},{"id":"s","op":"Sort","inputs":["in"]},{"id":"f","op":"SourceFile","params":{"path":"-odd 'name\\"}},{"id":"g","op":"Sort","inputs":["f"]},{"id":"r","op":"SetIntersect","inputs":["s","g"]}`)
	wantOK(t, faultyComm(both, "awk"), "b\na\tb\na\n", files{`-odd 'name\`: "c\na\tb\na\n"}, "a\na\tb\n")
}
