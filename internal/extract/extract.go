// Package extract finds the strings in JavaScript and TypeScript source that
// a user could see: string literals, substitution-free template literals and
// JSX text.
//
// It is a single-pass lexer, not a parser. It tracks just enough structure
// (brackets, statements and JSX elements) to skip strings that are never UI
// text: object keys, TypeScript type members, import/export statements,
// require() paths and non-visible JSX attributes.
package extract

import (
	"bytes"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/justasmonkev/i18n-string-check/internal/normalize"
)

type Literal struct {
	File              string `json:"file"`
	Line              int    `json:"line"`
	Column            int    `json:"column"`
	Literal           string `json:"literal"`
	NormalizedLiteral string `json:"normalizedLiteral"`
	// Raw is the decoded value before whitespace collapsing, used for exact
	// comparisons in test mode. For JSX text it equals Literal, because JSX
	// collapses whitespace when rendering.
	Raw string `json:"-"`
}

// MatchFunc reports whether a normalized literal is worth keeping.
type MatchFunc func(normalized string) bool

const ignoreMarker = "i18n-string-check-ignore"

func Bytes(path string, content []byte, minLength int) ([]Literal, error) {
	return BytesFiltered(path, content, minLength, nil)
}

// BytesFiltered returns the literals whose normalized form passes worth (nil
// keeps all), in document order. Malformed source is only an error when the
// file also yields a literal: a broken file with nothing to report is skipped.
func BytesFiltered(path string, content []byte, minLength int, worth MatchFunc) ([]Literal, error) {
	l := &lexer{src: content, path: path, minLength: minLength, worth: worth}
	if bytes.HasPrefix(content, []byte("\uFEFF")) {
		l.pos = 3 // byte order mark
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".ts", ".mts", ".cts":
	default:
		l.jsx = true // .tsx, .jsx and .js all allow JSX
	}
	l.code(block, ctx{}, false, 0)
	if l.err != "" && len(l.literals) > 0 {
		return nil, fmt.Errorf("parse error in %s:%s", path, l.err)
	}
	sort.SliceStable(l.literals, func(i, j int) bool {
		a, b := l.literals[i], l.literals[j]
		return a.Line < b.Line || (a.Line == b.Line && a.Column < b.Column)
	})
	return l.literals, nil
}

// kind is the bracket a code region sits in.
type kind uint8

const (
	block     kind = iota // program or statement block: a scope boundary
	object                // object literal or other expression braces
	pattern               // destructuring pattern: keys are kept
	classBody             // class body: not a scope boundary
	typeBody              // interface body or type literal
	enumBody
	paren
	bracket
	subst   // ${...} in a template literal
	jsxExpr // {...} in JSX
)

// ctx carries the filters that apply to every string inside a region.
type ctx struct {
	exported bool // inside an import or export statement
	typed    bool // inside a TypeScript type member or enum assignment
	typeExpr bool // inside parentheses or brackets of a type: braces are type literals
	attr     attr
}

type attr uint8

const (
	noAttr attr = iota
	visibleAttr
	hiddenAttr
)

// tok is the previous token, as far as the next token cares.
type tok uint8

const (
	tStart      tok = iota // region start
	tComma                 // ,
	tAssign                // =
	tArrow                 // =>
	tStmt                  // ; or block end: a statement starts next
	tBlockKw               // else, try, finally, do
	tGt                    // > closing a type argument list, as in Promise<T> {
	tTypeOp                // : < | & or as: a type follows
	tDecl                  // const, let or var: a binding pattern may follow
	tOp                    // operator or keyword that expects an expression
	tIdent                 // identifier
	tValue                 // literal, ], or a closed expression
	tCloseParen            // )
)

func (t tok) endsExpr() bool { return t >= tIdent }

type lexer struct {
	src                    []byte
	pos                    int
	jsx                    bool
	path                   string
	minLength              int
	worth                  MatchFunc
	literals               []Literal
	err                    string
	depth                  int
	lineStarts             []int
	triviaStart, triviaEnd int
	decoratorEnd           int
	decoratesExp           bool
	ignore                 []bool
}

func (l *lexer) fail(msg string) {
	if l.err == "" {
		line, column := l.position(min(l.pos, len(l.src)))
		l.err = fmt.Sprintf("%d:%d: %s", line, column, msg)
	}
}

// code lexes one bracketed region until closer (0 for the whole file).
func (l *lexer) code(k kind, c ctx, requireArgs bool, closer byte) {
	if l.depth++; l.depth > 2000 {
		l.fail("nesting too deep")
		l.pos = len(l.src)
	}
	defer func() { l.depth-- }()

	src := l.src
	cur := c          // c plus statement-level filters (export) in a block
	last := tStart    // previous token
	typeMode := false // inside a type annotation, `as` or generic type arguments
	angles := 0       // open generic < in typeMode
	dot := false      // previous token was a member access dot
	require := false  // previous token was the identifier require
	ternary := 0      // unmatched ? in this region
	caseLabel := false
	typeAlias := false
	pending := block    // brace kind forced by class/interface/enum; block = none
	control := false    // previous token was if, while or for: a condition follows
	specifier := false  // previous token was import or from: a module name may follow
	moduleDone := false // this import/export statement has its module name
	endStmt := func() {
		cur, typeAlias, pending, last, typeMode, angles, moduleDone = c, false, block, tStmt, false, 0, false
	}

	for l.pos < len(src) {
		ch := src[l.pos]
		if ch == '\n' && (typeMode || (k == block && (cur != c || typeAlias))) && (last.endsExpr() || last == tGt) &&
			(!continuesLine(src, l.skipTrivia()) || moduleDone && last == tValue && strings.IndexByte("([", byteAt(src, l.skipTrivia())) >= 0) {
			// Automatic semicolon insertion ends the statement and any type.
			if k == block && (cur != c || typeAlias) && pending == block && (last != tGt || typeAlias) {
				endStmt()
			}
			if angles == 0 {
				typeMode = false
			}
		}
		if ch <= ' ' {
			l.pos++
			continue
		}
		if ch == '/' && l.peek(1) == '/' {
			if end := bytes.IndexByte(src[l.pos:], '\n'); end >= 0 {
				l.pos += end // the newline itself may end a statement
			} else {
				l.pos = len(src)
			}
			continue
		}
		if ch == '/' && l.peek(1) == '*' {
			end := bytes.Index(src[l.pos+2:], []byte("*/"))
			if end < 0 {
				l.fail("unterminated comment")
				l.pos = len(src)
				return
			}
			l.pos += end + 4
			continue
		}
		wasDot, wasRequire, wasControl, wasSpecifier := dot, require, control, specifier
		dot, require, control, specifier = false, false, false, false
		switch {
		case ch == '\'' || ch == '"':
			start := l.pos
			if !l.skipQuoted(ch) {
				last = tValue
				break
			}
			next := byteAt(src, l.skipTrivia())
			skip := cur.exported || cur.typed || cur.attr == hiddenAttr ||
				(k == object && (last == tStart || last == tComma) && next == ':') ||
				(requireArgs && (last == tStart || last == tComma) && (next == ',' || next == ')')) ||
				(k == enumBody && (last == tAssign || (next == '=' && !isAssignOrArrow(src, l.skipTrivia()))))
			if !skip {
				l.emit(start, unquoteJS(string(src[start+1:l.pos-1]), ch), false)
			}
			moduleDone = moduleDone || wasSpecifier
			last = tValue
		case ch == '`':
			l.template(cur)
			last = tValue
		case ch == '/' && !last.endsExpr():
			l.regex()
			last = tValue
		case ch == '<' && l.jsx && !last.endsExpr() && !typeMode && !typeAlias && !c.typeExpr && l.jsxElement(cur):
			last = tValue
		case ch == '<' && (typeMode || (last == tIdent && src[l.pos-1] > ' ')):
			l.pos++ // generic type arguments, as in Array<{ ... }>
			last, typeMode = tTypeOp, true
			angles++
		case ch == '{':
			l.pos++
			child, childCtx := object, cur
			// A class/interface/enum body follows its name or heritage
			// clause, never a comma or operator inside a type argument.
			declBody := pending != block && (last == tIdent || last == tGt || last == tCloseParen || last == tBlockKw)
			switch {
			case declBody:
				child = pending
			case last == tArrow:
				child = block
			case last == tTypeOp || k == typeBody || (k == block && typeAlias) || c.typeExpr:
				child = typeBody
			case last == tDecl:
				child = pattern
			case last == tArrow || last == tCloseParen || last == tBlockKw || last == tGt || last == tIdent || last == tValue ||
				(k == block && (last == tStart || last == tStmt)) || (k == classBody && last != tAssign):
				child = block
			}
			switch child {
			case block:
				childCtx = ctx{}
			case object, pattern:
				childCtx.typed = k == enumBody
			case typeBody:
				childCtx.typed = true
			}
			l.code(child, childCtx, false, '}')
			last = tValue
			if child == block || declBody {
				typeMode = false
				if k == block {
					endStmt()
				} else {
					last, pending = tStmt, block
				}
			}
		case ch == '(' || ch == '[':
			l.pos++
			childCtx := cur
			childCtx.typed = cur.typed || k == enumBody
			if typeMode && ch == '(' && last != tTypeOp {
				typeMode, angles = false, 0 // a call such as foo<T>(...)
			}
			childCtx.typeExpr = typeMode || (k == block && typeAlias) || c.typeExpr
			if ch == '(' {
				l.code(paren, childCtx, wasRequire, ')')
				last = tCloseParen
				if wasControl {
					last = tBlockKw // a statement follows, as in if (x) /re/.test(y)
				}
			} else {
				l.code(bracket, childCtx, false, ']')
				last = tValue
			}
		case ch == ')' || ch == ']' || ch == '}':
			if ch == closer {
				l.pos++
				return
			}
			l.fail(fmt.Sprintf("unexpected %q", ch))
			if closer != 0 {
				return // let an enclosing region claim it
			}
			l.pos++
		case isIdentStart(ch):
			start := l.pos
			for l.pos < len(src) && isIdentPart(src[l.pos]) {
				l.pos++
			}
			prev := last
			last = tIdent
			if typeMode && !wasDot {
				switch string(src[start:l.pos]) {
				case "is", "keyof", "typeof", "extends", "infer", "readonly", "unique":
					last = tTypeOp // a type follows, as in (x): x is { ... }
				}
			}
			if wasDot || typeMode {
				break // property names and type names are never keywords
			}
			next := byteAt(src, l.skipTrivia())
			if k == object && next == ':' {
				break // object key
			}
			switch word := src[start:l.pos]; string(word) {
			case "require":
				require = true
			case "return", "typeof", "instanceof", "in", "of", "new", "delete", "throw",
				"yield", "await", "extends", "keyof", "with":
				last = tOp
			case "const", "let", "var":
				last = tDecl
			case "as", "satisfies":
				last, typeMode = tTypeOp, true
			case "else", "try", "finally", "do":
				last = tBlockKw
			case "case":
				last, caseLabel = tOp, k == block
			case "default":
				last, caseLabel = tOp, k == block && next == ':'
			case "import", "export":
				if next != '(' && next != '.' {
					last = tOp
					if k == block {
						cur.exported = true
						specifier = word[0] == 'i'
					}
				}
			case "from":
				specifier = k == block && cur.exported
			case "if", "while", "for":
				control = next == '('

			case "type":
				if k == block && !prev.endsExpr() && isIdentStart(next) {
					last, typeAlias = tOp, true
				} else if cur.exported && (next == '{' || next == '*') {
					last = tOp // import type { ... } / export type * from
				}
			case "class":
				if next == '{' || isIdentStart(next) {
					last, pending = tBlockKw, classBody
				}
			case "interface", "enum":
				if isIdentStart(next) {
					last, pending = tBlockKw, typeBody
					if word[0] == 'e' {
						pending = enumBody
					}
				}
			}
		case isDigit(ch) || (ch == '.' && isDigit(l.peek(1))):
			for l.pos < len(src) && (isIdentPart(src[l.pos]) || src[l.pos] == '.') {
				l.pos++
			}
			last = tValue
		case ch == '#':
			l.pos++
			for l.pos < len(src) && isIdentPart(src[l.pos]) {
				l.pos++
			}
			last = tIdent
		case ch == '@' && k == block && l.decoratesExport():
			l.pos++
			cur.exported = true // decorators belong to the export statement
			last = tOp
		default:
			// Operators: consume the longest run that matters for state.
			l.pos++
			next := byteAt(src, l.pos)
			stayType := false
			switch ch {
			case ',':
				last = tComma
				if angles > 0 {
					last, stayType = tTypeOp, true // next type argument
				}
			case ';':
				last = tStmt
				if k == block {
					endStmt()
				}
			case '.':
				if next == '.' && l.peek(1) == '.' {
					l.pos += 2
					last = tOp
				} else {
					dot, last, stayType = true, tOp, true
				}
			case '=':
				switch next {
				case '>':
					l.pos++
					last = tArrow
				case '=':
					for l.pos < len(src) && src[l.pos] == '=' {
						l.pos++
					}
					last = tOp
				default:
					last = tAssign
				}
			case '?':
				switch next {
				case '.':
					l.pos++
					dot, last = true, tOp
				case '?':
					l.pos++
					last = tOp
				case ':', ')', ',', '=':
					last = tOp // an optional TypeScript member
				default:
					ternary++
					last = tOp
				}
			case ':':
				switch {
				case ternary > 0:
					ternary--
					last = tOp
				case caseLabel:
					caseLabel = false
					last = tStmt
				case last == tCloseParen || k == paren || k == classBody || k == block || k == typeBody:
					last, stayType = tTypeOp, true // type annotation
				default:
					last = tOp
				}
			case '+', '-':
				if next == ch {
					l.pos++ // ++ and -- leave the expression state alone
				} else {
					last = tOp
				}
			case '>':
				last, stayType = tGt, true
				angles = max(angles-1, 0)
			case '|', '&':
				last, stayType = tTypeOp, typeMode
				if next == ch || next == '=' {
					l.pos++
					last = tOp
				}
			case '!':
				if next == '=' {
					for l.pos < len(src) && src[l.pos] == '=' {
						l.pos++
					}
					last = tOp
				} else if !last.endsExpr() {
					last = tOp
				} // else: TypeScript non-null assertion
			default:
				last = tOp
			}
			typeMode = typeMode && stayType || last == tTypeOp && stayType
			if !typeMode {
				angles = 0
			}
		}
	}
	if closer != 0 {
		l.fail("unexpected end of file")
	}
}

// decoratesExport reports whether the decorators starting at the '@' at
// l.pos are followed by export, which makes them part of the export
// statement. The answer covers the whole decorator run, so it is computed once.
func (l *lexer) decoratesExport() bool {
	if l.pos >= l.decoratorEnd {
		l.decoratorEnd, l.decoratesExp = decoratorRun(l.src, l.pos)
	}
	return l.decoratesExp
}

func decoratorRun(src []byte, i int) (int, bool) {
	for byteAt(src, i) == '@' {
		i = skipTrivia(src, i+1)
		for i < len(src) && (isIdentPart(src[i]) || src[i] == '.') {
			i++
		}
		if i = skipTrivia(src, i); byteAt(src, i) == '(' {
			for depth := 0; i < len(src); i++ {
				if src[i] == '(' {
					depth++
				} else if src[i] == ')' {
					if depth--; depth == 0 {
						break
					}
				}
			}
			i++
		}
		i = skipTrivia(src, i)
	}
	i = min(i, len(src))
	return i, bytes.HasPrefix(src[i:], []byte("export")) && !isIdentPart(byteAt(src, i+6))
}

func (l *lexer) peek(offset int) byte { return byteAt(l.src, l.pos+offset) }

func byteAt(src []byte, i int) byte {
	if i < len(src) {
		return src[i]
	}
	return 0
}

func isAssignOrArrow(src []byte, i int) bool {
	next := byteAt(src, i+1)
	return next == '=' || next == '>'
}

// continuesLine reports whether the token at i continues the previous line's
// expression, so no semicolon is inserted before it.
func continuesLine(src []byte, i int) bool {
	return i < len(src) && strings.IndexByte(".?([+-*/%&|^=<>,:`", src[i]) >= 0
}

// skipTrivia returns the index of the next significant byte from l.pos. It
// remembers the last run it skipped, so peeking from every line of a long
// comment block stays linear.
func (l *lexer) skipTrivia() int {
	if l.pos < l.triviaStart || l.pos > l.triviaEnd {
		l.triviaStart, l.triviaEnd = l.pos, skipTrivia(l.src, l.pos)
	}
	return l.triviaEnd
}

// skipTrivia returns the index of the next byte that is not whitespace or a
// comment.
func skipTrivia(src []byte, i int) int {
	for i < len(src) {
		switch {
		case src[i] <= ' ':
			i++
		case src[i] == '/' && byteAt(src, i+1) == '/':
			for i < len(src) && src[i] != '\n' {
				i++
			}
		case src[i] == '/' && byteAt(src, i+1) == '*':
			end := bytes.Index(src[i+2:], []byte("*/"))
			if end < 0 {
				return len(src)
			}
			i += end + 4
		default:
			return i
		}
	}
	return i
}

// skipQuoted moves past a string literal that starts at l.pos.
func (l *lexer) skipQuoted(quote byte) bool {
	for i := l.pos + 1; i < len(l.src); i++ {
		switch l.src[i] {
		case '\\':
			if i++; byteAt(l.src, i) == '\r' && byteAt(l.src, i+1) == '\n' {
				i++ // \ CRLF line continuation
			}
		case '\n':
			l.fail("unterminated string")
			l.pos = i
			return false
		case quote:
			l.pos = i + 1
			return true
		}
	}
	l.fail("unterminated string")
	l.pos = len(l.src)
	return false
}

func (l *lexer) template(c ctx) {
	start := l.pos
	hasSubst := false
	for l.pos++; l.pos < len(l.src); l.pos++ {
		switch l.src[l.pos] {
		case '\\':
			l.pos++
		case '`':
			l.pos++
			if !hasSubst {
				l.emit(start, unquoteJS(string(l.src[start+1:l.pos-1]), '`'), false)
			}
			return
		case '$':
			if l.peek(1) == '{' {
				hasSubst = true
				l.pos += 2
				l.code(subst, c, false, '}')
				l.pos-- // the loop increment steps past the closing brace
			}
		}
	}
	l.fail("unterminated template")
}

func (l *lexer) regex() {
	inClass := false
	for l.pos++; l.pos < len(l.src); l.pos++ {
		switch l.src[l.pos] {
		case '\\':
			l.pos++
		case '\n':
			l.fail("unterminated regex")
			return
		case '[':
			inClass = true
		case ']':
			inClass = false
		case '/':
			if !inClass {
				for l.pos++; l.pos < len(l.src) && isIdentPart(l.src[l.pos]); l.pos++ {
				}
				return
			}
		}
	}
	l.fail("unterminated regex")
}

// jsxElement lexes a JSX element starting at the '<' at l.pos. It returns
// false without consuming anything when the '<' does not open an element.
func (l *lexer) jsxElement(c ctx) bool {
	src := l.src
	i := skipTrivia(src, l.pos+1)
	if byteAt(src, i) == '>' { // fragment
		l.pos = i + 1
		l.jsxChildren(c, nil)
		return true
	}
	nameStart := i
	for i < len(src) && isJSXNamePart(src[i]) {
		i++
	}
	if i == nameStart || !isIdentStart(src[nameStart]) {
		return false
	}
	name := src[nameStart:i]
	if i = skipTrivia(src, i); byteAt(src, i) == '<' { // type arguments: <List<string> ...>
		for depth, end := 0, min(i+512, len(src)); i < end; i++ {
			if src[i] == '<' {
				depth++
			} else if src[i] == '>' {
				if depth--; depth == 0 {
					i++
					break
				}
			}
		}
	}
	if next := skipTrivia(src, i); !strings.ContainsRune(">/{", rune(byteAt(src, next))) && !isIdentStart(byteAt(src, next)) ||
		bytes.HasPrefix(src[next:], []byte("extends")) && byteAt(src, skipTrivia(src, next+7)) != '=' && next+7 < len(src) &&
			(src[next+7] <= ' ' || src[next+7] == '/') {
		return false // a generic arrow function such as <T,>(...) or <T extends U>(...)
	}
	l.pos = i
	c.attr = noAttr // attributes belong to the nearest element only
	for {
		l.pos = skipTrivia(src, l.pos)
		if l.pos >= len(src) {
			l.fail("unterminated JSX tag")
			return true
		}
		switch ch := src[l.pos]; {
		case ch == '/':
			l.pos = skipTrivia(src, l.pos+1)
			if byteAt(src, l.pos) != '>' {
				l.fail("malformed JSX tag")
				return true
			}
			l.pos++
			return true
		case ch == '>':
			l.pos++
			l.jsxChildren(c, name)
			return true
		case ch == '{': // spread attribute
			l.pos++
			l.code(jsxExpr, c, false, '}')
		case isJSXNamePart(ch):
			start := l.pos
			for l.pos < len(src) && isJSXNamePart(src[l.pos]) {
				l.pos++
			}
			ac := c
			ac.attr = hiddenAttr
			switch string(src[start:l.pos]) {
			case "aria-label", "title", "placeholder", "alt", "label":
				ac.attr = visibleAttr
			}
			if l.pos = skipTrivia(src, l.pos); byteAt(src, l.pos) != '=' {
				continue // boolean attribute
			}
			l.pos = skipTrivia(src, l.pos+1)
			switch q := byteAt(src, l.pos); q {
			case '"', '\'': // JSX strings have no escapes: the next quote ends them
				end := bytes.IndexByte(src[l.pos+1:], q)
				if end < 0 {
					l.fail("unterminated JSX attribute")
					l.pos = len(src)
					return true
				}
				start := l.pos
				l.pos += end + 2
				if !ac.exported && !ac.typed && ac.attr == visibleAttr {
					l.emit(start, unquoteJS(string(src[start+1:l.pos-1]), q), false)
				}
			case '{':
				l.pos++
				l.code(jsxExpr, ac, false, '}')
			case '<':
				if !l.jsxElement(c) {
					l.fail("malformed JSX attribute")
					l.pos++
				}
			default:
				l.fail("malformed JSX attribute")
			}
		default:
			l.fail("malformed JSX tag")
			l.pos++
		}
	}
}

// jsxChildren lexes element children up to and including the closing tag.
func (l *lexer) jsxChildren(c ctx, name []byte) {
	src := l.src
	c.attr = noAttr
	for l.pos < len(src) {
		start := l.pos
		for l.pos < len(src) && !isJSXTextEnd(src[l.pos]) {
			l.pos++
		}
		l.jsxText(start, l.pos)
		if l.pos >= len(src) {
			break
		}
		switch src[l.pos] {
		case '{':
			l.pos++
			l.code(jsxExpr, c, false, '}')
		case '<':
			if i := skipTrivia(src, l.pos+1); byteAt(src, i) == '/' {
				i = skipTrivia(src, i+1)
				end := i
				for end < len(src) && isJSXNamePart(src[end]) {
					end++
				}
				closing := src[i:end]
				end = skipTrivia(src, end)
				if byteAt(src, end) != '>' || !bytes.Equal(closing, name) {
					l.fail("mismatched JSX closing tag")
				}
				l.pos = min(end+1, len(src))
				return
			}
			if !l.jsxElement(c) {
				l.fail("unexpected < in JSX")
				l.pos++
			}
		default: // a bare > or } is not valid JSX text
			l.fail(fmt.Sprintf("unexpected %q in JSX", src[l.pos]))
			l.pos++
		}
	}
	l.fail("unterminated JSX element")
}

// jsxText emits a run of JSX text, split at HTML character references like
// the JSX grammar does.
func (l *lexer) jsxText(start, end int) {
	piece := start
	for i := start; i < end; i++ {
		if l.src[i] != '&' {
			continue
		}
		if refEnd := characterReferenceEnd(l.src[:end], i); refEnd > 0 {
			l.emit(piece, strings.TrimSpace(string(l.src[piece:i])), true)
			piece = refEnd
			i = refEnd - 1
		}
	}
	l.emit(piece, strings.TrimSpace(string(l.src[piece:end])), true)
}

// characterReferenceEnd returns the index after a &name; &#123; or &#x1F;
// reference starting at i, or 0.
func characterReferenceEnd(src []byte, i int) int {
	j := i + 1
	digits := isDigit
	if byteAt(src, j) == '#' {
		j++
		if c := byteAt(src, j); c == 'x' || c == 'X' {
			j++
			digits = isHexDigit
		}
	} else if !isASCIILetter(byteAt(src, j)) {
		return 0
	} else {
		digits = func(c byte) bool { return isASCIILetter(c) || isDigit(c) }
	}
	start := j
	for j < len(src) && digits(src[j]) {
		j++
	}
	if j == start || byteAt(src, j) != ';' {
		return 0
	}
	return j + 1
}

func (l *lexer) emit(offset int, value string, jsxText bool) {
	collapsed := normalize.CollapseWhitespace(value)
	if len(collapsed)+strings.Count(collapsed, " ") < l.minLength {
		return
	}
	normalized := strings.ToLower(collapsed)
	if normalized == "" || (l.worth != nil && !l.worth(normalized)) {
		return
	}
	line, column := l.position(offset)
	if l.ignored(line) || l.ignored(line-1) {
		return
	}
	raw := value
	if jsxText {
		raw = collapsed
	}
	l.literals = append(l.literals, Literal{
		File:              l.path,
		Line:              line,
		Column:            column,
		Literal:           collapsed,
		NormalizedLiteral: normalized,
		Raw:               raw,
	})
}

// position converts a byte offset to a 1-based line and byte column.
func (l *lexer) position(offset int) (int, int) {
	if l.lineStarts == nil {
		l.lineStarts = []int{0}
		for i, b := range l.src {
			if b == '\n' {
				l.lineStarts = append(l.lineStarts, i+1)
			}
		}
	}
	line := sort.SearchInts(l.lineStarts, offset+1)
	return line, offset - l.lineStarts[line-1] + 1
}

// ignored reports whether 1-based line holds the inline ignore marker.
func (l *lexer) ignored(line int) bool {
	if l.ignore == nil {
		l.ignore = []bool{}
		if bytes.Contains(l.src, []byte(ignoreMarker)) {
			for text := range bytes.SplitSeq(l.src, []byte("\n")) {
				l.ignore = append(l.ignore, bytes.Contains(text, []byte(ignoreMarker)))
			}
		}
	}
	return line >= 1 && line <= len(l.ignore) && l.ignore[line-1]
}

func isDigit(c byte) bool       { return '0' <= c && c <= '9' }
func isHexDigit(c byte) bool    { return isDigit(c) || ('a' <= c && c <= 'f') || ('A' <= c && c <= 'F') }
func isASCIILetter(c byte) bool { return ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') }
func isIdentStart(c byte) bool  { return identByte[c] == 1 }
func isIdentPart(c byte) bool   { return identByte[c] != 0 }

// identByte is 1 for bytes that start an identifier, 2 for digits.
var identByte = func() (t [256]byte) {
	for c := range 256 {
		switch {
		case isASCIILetter(byte(c)) || c == '_' || c == '$' || c >= 0x80:
			t[c] = 1
		case isDigit(byte(c)):
			t[c] = 2
		}
	}
	return t
}()

func isJSXNamePart(c byte) bool { return isIdentPart(c) || c == '-' || c == '.' || c == ':' }
func isJSXTextEnd(c byte) bool  { return c == '<' || c == '>' || c == '{' || c == '}' }

// unquoteJS decodes the escape sequences of a JavaScript string or template
// body. It follows JavaScript rather than Go escape rules: any quote may be
// escaped in any literal (\' inside "..."), unknown escapes such as \- decode
// to the escaped character, \u{...} code points and UTF-16 surrogate pairs are
// supported, and a backslash before a line terminator is a line continuation.
// Malformed sequences (a truncated \x or \u) are kept verbatim.
func unquoteJS(value string, quote byte) string {
	if strings.IndexByte(value, '\\') < 0 {
		return value
	}
	var out strings.Builder
	out.Grow(len(value))
	for i := 0; i < len(value); {
		c := value[i]
		if c != '\\' || i+1 >= len(value) {
			out.WriteByte(c)
			i++
			continue
		}
		next := value[i+1]
		switch next {
		case 'n':
			out.WriteByte('\n')
		case 't':
			out.WriteByte('\t')
		case 'r':
			out.WriteByte('\r')
		case 'b':
			out.WriteByte('\b')
		case 'f':
			out.WriteByte('\f')
		case 'v':
			out.WriteByte('\v')
		case '\n':
			// Line continuation: the backslash and newline produce nothing.
		case '\r':
			if i+2 < len(value) && value[i+2] == '\n' {
				i++
			}
		case 'x':
			if r, ok := parseHex(value, i+2, 2); ok {
				out.WriteRune(r)
				i += 4
				continue
			}
			out.WriteString(value[i : i+2])
		case 'u':
			if r, width, ok := decodeUnicodeEscape(value, i); ok {
				if utf16.IsSurrogate(r) {
					if low, lowWidth, ok := decodeUnicodeEscape(value, i+width); ok {
						if pair := utf16.DecodeRune(r, low); pair != utf8.RuneError {
							out.WriteRune(pair)
							i += width + lowWidth
							continue
						}
					}
				}
				out.WriteRune(r)
				i += width
				continue
			}
			out.WriteString(value[i : i+2])
		case '0', '1', '2', '3', '4', '5', '6', '7':
			// \0 is NUL; other digits are legacy octal escapes (sloppy-mode
			// strings), at most three digits and at most 0o377.
			end := i + 1
			code := 0
			for end < len(value) && end-(i+1) < 3 && value[end] >= '0' && value[end] <= '7' {
				candidate := code*8 + int(value[end]-'0')
				if candidate > 0o377 {
					break
				}
				code = candidate
				end++
			}
			out.WriteRune(rune(code))
			i = end
			continue
		default:
			r, size := utf8.DecodeRuneInString(value[i+1:])
			if r != ' ' && r != ' ' {
				// Identity escape, including \' \" \` and \\.
				out.WriteString(value[i+1 : i+1+size])
			}
			i += 1 + size
			continue
		}
		i += 2
	}
	return out.String()
}

// decodeUnicodeEscape decodes a \uXXXX or \u{X...} escape starting at the
// backslash at value[start], returning the code point and the escape width.
func decodeUnicodeEscape(value string, start int) (rune, int, bool) {
	if start+1 >= len(value) || value[start] != '\\' || value[start+1] != 'u' {
		return 0, 0, false
	}
	if start+2 < len(value) && value[start+2] == '{' {
		// \u{...} takes any number of hex digits (leading zeros allowed) as
		// long as the value stays <= U+10FFFF. The scan stops at the first
		// non-hex byte, so malformed input is never searched past the digits.
		var r rune
		end := start + 3
		for ; end < len(value) && isHexDigit(value[end]); end++ {
			r = r<<4 | hexValue(value[end])
			if r > unicode.MaxRune {
				return 0, 0, false
			}
		}
		if end == start+3 || end >= len(value) || value[end] != '}' {
			return 0, 0, false
		}
		return r, end + 1 - start, true
	}
	r, ok := parseHex(value, start+2, 4)
	if !ok {
		return 0, 0, false
	}
	return r, 6, true
}

func parseHex(value string, start int, digits int) (rune, bool) {
	if start+digits > len(value) {
		return 0, false
	}
	var r rune
	for i := start; i < start+digits; i++ {
		if !isHexDigit(value[i]) {
			return 0, false
		}
		r = r<<4 | hexValue(value[i])
	}
	return r, true
}

func hexValue(c byte) rune {
	switch {
	case c <= '9':
		return rune(c - '0')
	case c >= 'a':
		return rune(c-'a') + 10
	default:
		return rune(c-'A') + 10
	}
}
