// Package dsl compiles the PipeSynth language into validated graphs.
package dsl

import (
	"strings"
	"unicode/utf8"
)

// Pos is a 1-based source position; Col counts characters.
type Pos struct{ Line, Col int }

type tokenKind int

const (
	tokEOF tokenKind = iota
	tokNewline
	tokIdent
	tokString
	tokRegex
	tokNumber
	tokArg   // text is the argument's number, as in $2
	tokPunct // text is one of = | ( ) [ ] , @
	tokError // text is the message
)

type token struct {
	kind       tokenKind
	text       string // decoded value
	raw        string // of the token that ends a line: its comment, indented as written
	ignoreCase bool   // regex had the i flag
	pos        Pos
	end        Pos // just after the token
}

func (t token) describe() string {
	switch t.kind {
	case tokEOF:
		return "end of file"
	case tokNewline:
		return "end of line"
	case tokString:
		return "a string"
	case tokRegex:
		return "a regex"
	case tokNumber:
		return "number " + t.text
	case tokArg:
		return "$" + t.text
	}
	return `"` + t.text + `"`
}

// lex splits source into tokens, ending with tokEOF. Lexical errors become
// tokError tokens so that the parser can report them and carry on. A comment
// becomes the text of the token that ends its line.
func lex(src string) []token {
	var toks []token
	for n, line := range strings.Split(src, "\n") {
		l := lineLexer{line: line, num: n + 1}
		for l.next() {
			l.tok.end = Pos{n + 1, utf8.RuneCountInString(line[:l.i]) + 1}
			toks = append(toks, l.tok)
		}
		end := Pos{n + 1, utf8.RuneCountInString(line) + 1}
		comment := strings.TrimSpace(strings.TrimLeft(line[l.i:], "#"))
		// The same comment with its indentation, for text that is shown as written.
		raw := strings.TrimRight(strings.TrimPrefix(strings.TrimLeft(line[l.i:], "#"), " "), " \t\r")
		toks = append(toks, token{kind: tokNewline, text: comment, raw: raw, pos: end, end: end})
	}
	// Splitting yields one more line than there are newlines.
	toks[len(toks)-1].kind = tokEOF
	return toks
}

type lineLexer struct {
	line string
	num  int
	i    int
	tok  token
}

func (l *lineLexer) next() bool {
	for l.i < len(l.line) && strings.IndexByte(" \t\r", l.line[l.i]) >= 0 {
		l.i++
	}
	if l.i >= len(l.line) || l.line[l.i] == '#' {
		return false
	}
	start := l.i
	l.tok = token{pos: Pos{l.num, utf8.RuneCountInString(l.line[:start]) + 1}}
	switch c := l.line[start]; {
	case isLetter(c):
		l.skip(func(c byte) bool { return isLetter(c) || isDigit(c) })
		l.tok.kind, l.tok.text = tokIdent, l.line[start:l.i]
	case isDigit(c):
		l.skip(isDigit)
		if rest := l.line[l.i:]; len(rest) > 1 && rest[0] == '.' && isDigit(rest[1]) {
			l.i++
			l.skip(isDigit)
		}
		l.tok.kind, l.tok.text = tokNumber, l.line[start:l.i]
	case c == '$':
		l.i++
		l.skip(isDigit)
		if l.tok.kind, l.tok.text = tokArg, l.line[start+1:l.i]; len(l.tok.text) == 0 || len(l.tok.text) > 2 || l.tok.text[0] == '0' {
			l.fail("$ must be followed by an argument's number, as in $1")
		}
	case c == '"':
		l.str()
	case c == '/':
		l.regex()
	case strings.IndexByte("=|()[],@", c) >= 0:
		l.i++
		l.tok.kind, l.tok.text = tokPunct, string(c)
	default:
		r, size := utf8.DecodeRuneInString(l.line[start:])
		l.i += size
		l.fail("unexpected character " + quoteRune(r))
	}
	return true
}

func (l *lineLexer) skip(ok func(byte) bool) {
	for l.i < len(l.line) && ok(l.line[l.i]) {
		l.i++
	}
}

func (l *lineLexer) fail(msg string) { l.tok.kind, l.tok.text = tokError, msg }

// scan reads up to the closing delimiter, passing each escaped character to
// escape. It reports whether the delimiter was found.
func (l *lineLexer) scan(delim byte, escape func(b *strings.Builder, c byte)) (string, bool) {
	var b strings.Builder
	for l.i++; l.i < len(l.line); l.i++ {
		switch c := l.line[l.i]; {
		case c == delim:
			l.i++
			return b.String(), true
		case c == '\\' && l.i+1 < len(l.line):
			l.i++
			escape(&b, l.line[l.i])
		default:
			b.WriteByte(c)
		}
	}
	return "", false
}

func (l *lineLexer) str() {
	bad := ""
	s, closed := l.scan('"', func(b *strings.Builder, c byte) {
		switch c {
		case '"', '\\':
			b.WriteByte(c)
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		default:
			if bad == "" {
				bad = `unknown escape \` + string(rune(c)) + `; write \\ for a backslash`
			}
		}
	})
	switch {
	case !closed:
		l.fail(`string is missing its closing "`)
	case bad != "":
		l.fail(bad)
	default:
		l.tok.kind, l.tok.text = tokString, s
	}
}

func (l *lineLexer) regex() {
	s, closed := l.scan('/', func(b *strings.Builder, c byte) {
		if c != '/' { // every other escape belongs to the regex itself
			b.WriteByte('\\')
		}
		b.WriteByte(c)
	})
	if !closed {
		l.fail("regex is missing its closing /")
		return
	}
	l.tok.kind, l.tok.text = tokRegex, s
	start := l.i
	l.skip(isLetter)
	switch flags := l.line[start:l.i]; flags {
	case "":
	case "i":
		l.tok.ignoreCase = true
	default:
		l.fail("unknown regex flag " + flags + "; only i is supported")
	}
}

func isLetter(c byte) bool { return c == '_' || c|0x20 >= 'a' && c|0x20 <= 'z' }
func isDigit(c byte) bool  { return c >= '0' && c <= '9' }

func quoteRune(r rune) string {
	if r == '\'' {
		return `'; strings use "`
	}
	return `"` + string(r) + `"`
}
