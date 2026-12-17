// Package shell renders strings as bash words.
package shell

import (
	"fmt"
	"strings"
)

const safeChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-./,:+@%="

// Quote returns s as a single bash word that expands to exactly s. NUL bytes
// cannot be represented in a shell word; callers must reject them beforehand.
func Quote(s string) string {
	if s == "" {
		return "''"
	}
	safe, control := true, false
	for i := 0; i < len(s); i++ {
		if !strings.ContainsRune(safeChars, rune(s[i])) {
			safe = false
		}
		if s[i] < 0x20 || s[i] == 0x7f {
			control = true
		}
	}
	switch {
	case safe:
		return s
	case control:
		return ansiC(s)
	default:
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
}

// ansiC uses $'...' so that tabs and newlines stay visible in the script.
func ansiC(s string) string {
	var b strings.Builder
	b.WriteString("$'")
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\t':
			b.WriteString(`\t`)
		case c == '\n':
			b.WriteString(`\n`)
		case c == '\\' || c == '\'':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c < 0x20 || c == 0x7f:
			fmt.Fprintf(&b, `\%03o`, c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteString("'")
	return b.String()
}
