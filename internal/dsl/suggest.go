package dsl

import "pipesynth/internal/registry"

// Suggest returns the function a misspelled name most resembles, or "".
func Suggest(name string, reg *registry.Registry) string {
	if m := reg.Lookup(name); m != nil {
		return m.DSLName // an operator name from a JSON graph
	}
	best, limit := "", 2
	if len(name) < 5 {
		limit = 1
	}
	for _, m := range reg.All() {
		if len(m.DSLName) < 3 {
			continue // nearly any short name is close to "tr"
		}
		if d := distance(name, m.DSLName); d <= limit {
			best, limit = m.DSLName, d-1
		}
	}
	return best
}

// distance counts the insertions, deletions, substitutions and swaps of
// neighbours that turn a into b.
func distance(a, b string) int {
	var before, prev []int
	cur := make([]int, len(b)+1)
	for j := range cur {
		cur[j] = j
	}
	for i := 1; i <= len(a); i++ {
		before, prev, cur = prev, cur, make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				cur[j] = min(cur[j], before[j-2]+1)
			}
		}
	}
	return cur[len(b)]
}
