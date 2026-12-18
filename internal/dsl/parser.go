package dsl

import (
	"fmt"
	"strconv"

	"pipesynth/internal/registry"
)

type program struct {
	opts      []option
	pipelines []*pipeline    // in source order
	comments  map[int]string // by line
	indented  map[int]string // the same, with the indentation after the #
}

type option struct {
	pos   Pos
	name  string
	value value
}

type pipeline struct {
	pos    Pos
	start  Pos    // of the statement's first word
	stream string // name being defined, or "" for an output pipeline
	stages []stage
	sink   *sink
	emit   Pos // of the word emit, if there is a sink
}

// stage is a call, or a reference to a stream if call is false.
type stage struct {
	pos  Pos
	end  Pos // just after the name, or after the ")" of a call
	open Pos // of the "(" of a call
	name string
	call bool
	args []arg
}

type arg struct {
	pos   Pos
	name  string // "" if positional
	value value
}

type sink struct {
	pos  Pos
	path string              // "" for stdout
	arg  *registry.ScriptArg // the file, if an argument of the script names it
}

type valueKind int

const (
	valStream valueKind = iota // a stream name
	valString
	valRegex
	valNumber
	valBool
	valList
	valArg // given when the script runs: $1, $2, ...
)

type value struct {
	pos        Pos
	kind       valueKind
	data       any // as encoding/json would decode it
	ignoreCase bool
	def        *value // of a valArg: the value after "or", if any
}

type parser struct {
	toks []token
	i    int
	errs *errorList
}

type bailout struct{}

func parse(src string, errs *errorList) *program {
	p := &parser{toks: lex(src), errs: errs}
	prog := &program{comments: map[int]string{}, indented: map[int]string{}}
	for _, t := range p.toks {
		if (t.kind == tokNewline || t.kind == tokEOF) && t.text != "" {
			prog.comments[t.pos.Line], prog.indented[t.pos.Line] = t.text, t.raw
		}
	}
	for {
		p.newlines()
		if p.peek().kind == tokEOF {
			return prog
		}
		p.statement(prog)
	}
}

func (p *parser) peek() token { return p.toks[p.i] }

func (p *parser) next() token {
	t := p.toks[p.i]
	if t.kind != tokEOF {
		p.i++
	}
	return t
}

func (p *parser) fail(pos Pos, format string, a ...any) {
	p.errs.add(pos, format, a...)
	panic(bailout{})
}

// unexpected reports the next token, preferring a lexical error over "expected".
func (p *parser) unexpected(want string) {
	t := p.peek()
	if t.kind == tokError {
		p.fail(t.pos, "%s", t.text)
	}
	p.fail(t.pos, "expected %s, found %s", want, t.describe())
}

func (p *parser) isPunct(s string) bool {
	t := p.peek()
	return t.kind == tokPunct && t.text == s
}

func (p *parser) accept(s string) bool {
	if p.isPunct(s) {
		p.i++
		return true
	}
	return false
}

func (p *parser) expect(s, where string) {
	if !p.accept(s) {
		p.unexpected(`"` + s + `" ` + where)
	}
}

func (p *parser) ident(want string) token {
	if p.peek().kind != tokIdent {
		p.unexpected(want)
	}
	return p.next()
}

func (p *parser) newlines() {
	for p.peek().kind == tokNewline {
		p.i++
	}
}

// pipe consumes a "|", which may be at the end of a line or start a later one.
func (p *parser) pipe() bool {
	start := p.i
	p.newlines()
	if p.accept("|") {
		p.newlines()
		return true
	}
	p.i = start
	return false
}

// statement parses one statement. After a syntax error it skips to the next
// one, so that a single run can report several errors.
func (p *parser) statement(prog *program) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(bailout); !ok {
				panic(r)
			}
			for p.peek().kind != tokEOF && (p.peek().kind != tokNewline || p.pipe()) {
				p.next() // unlike p.i++, this stops at the end of the file
			}
		}
	}()

	first := p.peek()
	if p.accept("@") {
		if t := p.ident(`"opt" after "@"`); t.text != "opt" {
			p.fail(first.pos, "unknown directive @%s; only @opt is supported", t.text)
		}
		name := p.ident("an option name")
		p.expect("=", "after the option name")
		prog.opts = append(prog.opts, option{name.pos, name.text, p.value()})
	} else {
		pl := &pipeline{pos: first.pos, start: first.pos}
		if first.kind == tokIdent && first.text == "stream" {
			p.next()
			name := p.ident("a stream name")
			if reserved[name.text] {
				p.fail(name.pos, "%q is reserved and cannot name a stream", name.text)
			}
			pl.pos, pl.stream = name.pos, name.text
			p.expect("=", "after the stream name")
		}
		p.pipeline(pl)
		prog.pipelines = append(prog.pipelines, pl)
	}
	if k := p.peek().kind; k != tokNewline && k != tokEOF {
		if len(prog.pipelines) > 0 && prog.pipelines[len(prog.pipelines)-1].sink != nil {
			p.unexpected("end of line after emit")
		}
		p.unexpected(`"|" or end of line`)
	}
}

var reserved = map[string]bool{"stream": true, "emit": true, "stdout": true, "true": true, "false": true}

func (p *parser) pipeline(pl *pipeline) {
	for {
		name := p.ident("a stream or function name")
		if name.text == "emit" {
			if len(pl.stages) == 0 {
				p.fail(name.pos, "emit needs a stream piped into it")
			}
			if pl.stream != "" {
				p.fail(name.pos, "emit cannot be used inside a stream definition; pipe %s into emit in its own statement", pl.stream)
			}
			pl.sink, pl.emit = p.emit(name.pos), name.pos
			if p.pipe() {
				p.fail(p.peek().pos, "nothing can follow emit")
			}
			return
		}
		if reserved[name.text] {
			p.fail(name.pos, "%q is reserved and cannot be used here", name.text)
		}
		st := stage{pos: name.pos, end: name.end, name: name.text}
		if p.isPunct("(") {
			st.open = p.peek().pos
			st.call, st.args = true, p.args()
			st.end = p.toks[p.i-1].end
		} else if len(pl.stages) > 0 {
			p.unexpected(`"(" after function name ` + name.text)
		}
		pl.stages = append(pl.stages, st)
		if !p.pipe() {
			return
		}
	}
}

func (p *parser) emit(pos Pos) *sink {
	p.expect("(", "after emit")
	s := &sink{pos: p.peek().pos}
	switch t := p.peek(); {
	case t.kind == tokIdent && t.text == "stdout":
	case t.kind == tokString && t.text != "":
		s.path = t.text
	case t.kind == tokArg:
		// emit($2), or emit($2 or "out.txt"): the file is named when the
		// script runs.
		v := p.value()
		arg := v.data.(registry.ScriptArg)
		if v.def != nil && (v.def.kind != valString || v.def.data == "") {
			p.fail(v.def.pos, "the default after \"or\" must be a file name in quotes")
			arg.Default = nil
		}
		s.arg = &arg
		p.expect(")", "to close emit at "+pos.String())
		return s
	default:
		p.unexpected("stdout, a file name in quotes, or an argument such as $2")
	}
	p.next()
	p.expect(")", "to close emit at "+pos.String())
	return s
}

// args parses a parenthesized argument list, which may span lines.
func (p *parser) args() []arg {
	open := p.next().pos
	var args []arg
	p.newlines()
	for !p.accept(")") {
		a := arg{pos: p.peek().pos}
		if t := p.peek(); t.kind == tokIdent && p.toks[p.i+1].kind == tokPunct && p.toks[p.i+1].text == "=" {
			a.name = t.text
			p.i += 2
		}
		a.value = p.value()
		if a.name != "" && a.value.kind == valStream {
			p.fail(a.value.pos, "%s needs a quoted string, regex, number, list, true or false; streams are passed by position", a.name)
		}
		args = append(args, a)
		p.separator(")", open)
	}
	return args
}

// separator requires a comma unless the closing bracket follows.
func (p *parser) separator(closing string, open Pos) {
	p.newlines()
	if p.accept(",") {
		p.newlines()
	} else if !p.isPunct(closing) {
		p.unexpected(fmt.Sprintf(`"," or the "%s" for line %d, column %d`, closing, open.Line, open.Col))
	}
}

func (p *parser) value() value {
	t := p.peek()
	v := value{pos: t.pos, data: t.text}
	switch {
	case t.kind == tokString:
		v.kind = valString
	case t.kind == tokRegex:
		v.kind, v.ignoreCase = valRegex, t.ignoreCase
	case t.kind == tokNumber:
		f, err := strconv.ParseFloat(t.text, 64)
		if err != nil {
			p.fail(t.pos, "number is too large")
		}
		v.kind, v.data = valNumber, f
	case t.kind == tokArg:
		n, _ := strconv.Atoi(t.text)
		arg := registry.ScriptArg{Index: n}
		p.next()
		// "$2 or 10": the value to use when the script is run without it.
		if or := p.peek(); or.kind == tokIdent && or.text == "or" {
			p.next()
			def := p.value()
			if def.kind != valString && def.kind != valRegex && def.kind != valNumber {
				p.fail(def.pos, "the default after \"or\" must be a string, a regex or a number")
			} else {
				arg.Default, v.def, v.ignoreCase = def.data, &def, def.ignoreCase
			}
		}
		v.kind, v.data = valArg, arg
		return v
	case t.kind == tokIdent && (t.text == "true" || t.text == "false"):
		v.kind, v.data = valBool, t.text == "true"
	case t.kind == tokIdent:
		v.kind = valStream
	case p.accept("["):
		words := []any{}
		p.newlines()
		for !p.accept("]") {
			if p.peek().kind != tokString {
				p.unexpected("a string in the list")
			}
			words = append(words, p.next().text)
			p.separator("]", t.pos)
		}
		v.kind, v.data = valList, words
		return v
	default:
		p.unexpected("a value")
	}
	p.next()
	return v
}
