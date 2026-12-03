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
	l := &lexer{src: content, path: path, minLength: minLength, worth: worth, typeArgBudget: len(content)}
	if bytes.HasPrefix(content, []byte("\uFEFF")) {
		l.pos = 3 // byte order mark
	}
	if bytes.HasPrefix(content[l.pos:], []byte("#!")) {
		l.pos = lineEnd(content, l.pos) // hashbang line
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".ts", ".mts", ".cts":
		l.ts = true
	case ".tsx":
		l.ts, l.jsx = true, true
	default:
		l.jsx = true // .jsx and .js allow JSX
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
	params   uint8 // parens only: 1 function parameters, 2 maybe arrow parameters, 3 statement header
	binding  bool  // brackets only: an array binding pattern
	parenAt  int   // parens only: index of the '('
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

// angleKind classifies the outermost open '<...>' in code().
type angleKind uint8

const (
	angleNone   angleKind = iota // none open, or nested inside an existing type (e.g. Promise<T>)
	angleExpr                    // '<' after an expression ident (foo<T>() or a<b): '>' exits typeMode as tGt; '=' exits typeMode
	angleParams                  // '<' opening type params in a declaration (type/class/interface/function/method): '>' exits as tGt; '=' is a default
	angleAssert                  // '<' starting an expr in .ts (<T>expr or <T>(x) => ...): '>' exits typeMode as tOp; '=' is a default
	angleFnType                  // '<' after tTypeOp (: <T>(x) => R): '>' keeps typeMode and sets fnTypeParams; '=' is a default
)

type lexer struct {
	src                    []byte
	pos                    int
	jsx                    bool
	ts                     bool // TypeScript: identifiers can take type arguments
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
	typeArgBudget          int // extra bytes long type-argument and parameter scans may use
	arrowAt                int // cached arrowAfterParen: paren index + 1 and result
	arrowVal               bool
	assignAt, assignEnd    int // cached assignedAfter scan: bracket index + 1 and its end
	parenAt, parenEnd      int // cached parenClose scan: '(' index + 1 and its end
	ignore                 []bool
}

func (l *lexer) fail(msg string) {
	if l.err == "" {
		line, column := l.position(min(l.pos, len(l.src)))
		l.err = fmt.Sprintf("%d:%d: %s", line, column, msg)
	}
}

// code lexes one bracketed region until closer (0 for the whole file).
// When k == paren, it returns 2 for an unambiguous parameter list (empty (),
// or containing top-level ':', '...' or optional '?'), 1 if it contains a
// top-level ',', and 0 otherwise.
func (l *lexer) code(k kind, c ctx, requireArgs bool, closer byte) uint8 {
	if l.depth++; l.depth > 2000 {
		l.fail("nesting too deep")
		l.pos = len(l.src)
	}
	defer func() { l.depth-- }()

	src := l.src

	// Per-region state. Groups:
	// - Statement/scope: cur (region ctx plus statement-level export in block),
	//   last (previous token), pending (class/interface/enum body expected next),
	//   typeAlias/inInit/caseLabel/moduleDone (current statement flags), ternary.
	// - Type mode: typeMode is active inside ': T', 'as T', 'satisfies T', or
	//   '<...>'; angles counts open '<'; angle classifies the outermost '<...>'
	//   (expr args vs declaration params vs .ts type assertion vs generic fn type);
	//   retType marks ': T' after ')' so the outer '=>' stays a runtime arrow;
	//   extendsMask tracks 'extends' per angle depth for conditional types
	//   (matched by condType).
	// - Single-token carries (saved into was* at the top of each token): dot,
	//   require, control, specifier, asyncKw, fnKw (function/'*' before a name),
	//   declName (function/method name that may take '<T = ...>'), fnTypeParams
	//   (just closed angleFnType so '(' stays in typeMode), lineBreak.
	// - Paren/arrow disambiguation (properties of the just-closed ')'):
	//   arrowParams, arrowUnambig (unambiguous params or preceded by async),
	//   parenParamList (pk > 0 or preceded by fnTypeParams), and pKind (return
	//   value when k == paren).
	cur := c
	last := tStart
	typeMode := false
	angles := 0
	angle := angleNone
	angleDecl := false // the open <...> belongs to a function or method declaration
	fnTypeParams := false
	retType := false
	var extendsMask uint64
	condType := 0
	dot := false
	require := false
	requireTypeArgs := false // require<T>( keeps the require classification
	asyncKw := false
	fnKw := false
	declName := false
	arrowParams := false
	arrowUnambig := false
	parenParamList := false
	pKind := uint8(0)
	ternary := 0
	caseLabel := false
	typeAlias := false
	inInit := false
	fnExpr := false // a function or class expression's body is coming: it ends a value
	beforeAsync := tStart
	exportWord, asyncAfterExport := false, false // export/default just before: a declaration follows
	returnWord := false                          // return/yield just before: a line break ends it
	declList := false                            // inside const/let/var: a comma starts the next declarator
	fnBodyNext := false                          // after the function keyword: its body is the next block
	heritageEnd := false                         // previous token closed a function body in a class heritage clause
	innerClass := 0                              // class expressions open inside other classes' heritage clauses
	bracketEnd, catchKw := false, false          // previous token: a closing ] / the catch keyword
	bindingName := false                         // previous token: a declarator name with no initializer yet
	restOp := false                              // previous token: ... at the start of a list element
	exprGt := false                              // previous token: the > of expression type arguments, as in Array<string>
	lineBreak := false
	arrowEnd := false // previous token closed an arrow function's block body
	pending := block
	control := false
	specifier := false
	moduleDone := false
	importKw := false   // the statement began with import (for import x = N.x)
	fromClause := false // import ... / export { ... } / export * as ns: a from clause may still follow
	clearType := func() {
		typeMode, angles, angle, retType, extendsMask, condType = false, 0, angleNone, false, 0, 0
	}
	endStmt := func() {
		cur, typeAlias, pending, last, moduleDone, importKw, fromClause = c, false, block, tStmt, false, false, false
		inInit, caseLabel, fnExpr, declList = false, false, false, false
		clearType()
	}
	onNewline := func() {
		lineBreak = true
		if returnWord {
			last = tStmt // return/yield then a line break: the statement ends
		}
		if next := l.skipTrivia(); k == classBody && last.endsExpr() && !continuesLine(src, next) &&
			!(last == tCloseParen && byteAt(src, next) == '{') {
			inInit = false // ASI ends a class field, but not before a function body
		}
		if (typeMode || (k == block && (cur != c || typeAlias || inInit))) && (last.endsExpr() || last == tGt) &&
			(!continuesLine(src, l.skipTrivia()) ||
				// A line break ends a type before ( or [: let x: T\n[1].forEach(f)
				typeMode && angles == 0 && strings.IndexByte("([", byteAt(src, l.skipTrivia())) >= 0 ||
				// A bare declarator name continues only with = , : or !: let x\n[1].forEach(f)
				bindingName && strings.IndexByte("=,:!", byteAt(src, l.skipTrivia())) < 0 ||
				// A finished module statement, or import x = N.x / require("y"), ends before ( or [.
				moduleDone && (last == tValue || (last == tIdent || last == tCloseParen) && importKw && !require) &&
					strings.IndexByte("([", byteAt(src, l.skipTrivia())) >= 0 ||
				// After an arrow function's body only , or : continues the
				// expression, so anything else on the next line starts a new statement.
				arrowEnd && strings.IndexByte(",:", byteAt(src, l.skipTrivia())) < 0) {
			// Automatic semicolon insertion ends the statement and any type.
			if k == block && (cur != c || typeAlias || inInit) && pending == block && (last != tGt || typeAlias || exprGt) &&
				!(fromClause && !moduleDone && hasWord(src, l.skipTrivia(), "from")) { // import x\nfrom "y"
				endStmt()
			}
			if angles == 0 {
				clearType()
			}
		}
	}

	for l.pos < len(src) {
		ch := src[l.pos]
		if n := lineTerm(src, l.pos); n > 0 {
			onNewline()
			l.pos += n
			continue
		}
		if ch <= ' ' {
			l.pos++
			continue
		}
		if n := uniSpace(src, l.pos); n > 0 {
			l.pos += n
			continue
		}
		if ch == '/' && l.peek(1) == '/' || ch == '<' && !l.ts && l.peek(1) == '!' && l.peek(2) == '-' && l.peek(3) == '-' ||
			ch == '-' && !l.ts && l.peek(1) == '-' && l.peek(2) == '>' && (lineBreak || prevSig(src, l.pos) == 0) {
			l.pos = lineEnd(src, l.pos) // a // or legacy <!-- / line-leading --> comment; the line break itself may end a statement
			continue
		}
		if ch == '/' && l.peek(1) == '*' {
			end := bytes.Index(src[l.pos+2:], []byte("*/"))
			if end < 0 {
				l.fail("unterminated comment")
				l.pos = len(src)
				return 0
			}
			hasNewline := lineEnd(src[:l.pos+2+end], l.pos+2) < l.pos+2+end
			l.pos += end + 4
			if hasNewline {
				onNewline()
			}
			continue
		}
		wasDot, wasRequire, wasControl, wasSpecifier, wasAsync, wasFnKw, wasDeclName, wasFnTypeParams, afterNewline := dot, require, control, specifier, asyncKw, fnKw, declName, fnTypeParams, lineBreak
		dot, require, control, specifier, asyncKw, fnKw, declName, fnTypeParams, lineBreak = false, false, false, false, false, false, false, false, false
		arrowEnd = false
		wasExportWord, wasReturnWord, wasHeritageEnd, wasBracketEnd, wasCatch := exportWord, returnWord, heritageEnd, bracketEnd, catchKw
		wasRest := restOp
		exportWord, returnWord, heritageEnd, bracketEnd, catchKw, bindingName, restOp, exprGt = false, false, false, false, false, false, false, false
		// After a complete annotation or assertion type, '<' is a comparison
		// unless a valid type-argument list follows: x as number < y.
		if ch == '<' && k == classBody && !inInit && l.ts && (wasDeclName || last == tValue || wasBracketEnd) {
			// f<T extends "a">(x: T): void; is an erased overload signature too.
			if e := skipBalanced(src[:min(l.pos+512, len(src))], l.pos, '<', '>', 0); src[e-1] == '>' && byteAt(src, skipTrivia(src, e)) == '(' {
				if end, ok := signatureEnd(src, skipTrivia(src, e)); ok {
					l.pos, last = end, tValue
					continue
				}
			}
		}
		assertEnd := typeMode && angles == 0 && !typeAlias && !c.typeExpr && k != typeBody && last.endsExpr()
		switch {
		case ch == '\'' || ch == '"':
			start := l.pos
			if !l.skipQuoted() {
				last = tValue
				break
			}
			next := byteAt(src, l.skipTrivia())
			skip := cur.exported || cur.typed || cur.attr == hiddenAttr ||
				(k == object && (last == tStart || last == tComma) && next == ':') ||
				(requireArgs && (last == tStart || last == tComma) && (next == ',' || next == ')')) ||
				(k == enumBody && (inInit || (next == '=' && !isAssignOrArrow(src, l.skipTrivia()))))
			if !skip {
				l.emit(start, unquoteJS(string(src[start+1:l.pos-1]), ch), false)
			}
			moduleDone = moduleDone || wasSpecifier
			last = tValue
		case ch == '`':
			tc := cur
			tc.typed = cur.typed || k == enumBody // strings in ${...} of an enum value are filtered
			l.template(tc, typeMode || typeAlias || c.typeExpr || k == typeBody)
			last = tValue
		case ch == '/' && !last.endsExpr() && last != tGt: // after foo<T>, / divides
			l.regex()
			last = tValue
		case ch == '<' && l.peek(1) == '<' && last.endsExpr() && (!typeMode || assertEnd) && !typeAlias && !c.typeExpr:
			l.pos += 2 // left shift: never type arguments
			if byteAt(src, l.pos) == '=' {
				l.pos++
			}
			last = tOp
			clearType()
		case ch == '<' && l.jsx && !last.endsExpr() && !typeMode && !typeAlias && !c.typeExpr && !(wasFnKw && l.ts) && l.jsxElement(cur):
			last = tValue
		case ch == '<' && !last.endsExpr() && !typeMode && !typeAlias && !c.typeExpr && l.peek(1) != '=' && !wasFnKw:
			l.pos++ // type assertion in .ts, or a generic arrow (in .tsx once JSX is ruled out)
			last, typeMode, angle = tTypeOp, true, angleAssert
			angles++
		case ch == '<' && (typeMode && !(assertEnd && !l.typeArgList(l.pos)) || typeAlias || c.typeExpr || wasFnKw && l.ts || last == tIdent && l.ts &&
			(wasDeclName || pending == classBody || pending == typeBody || (src[l.pos-1] > ' ' && strings.IndexByte("(`", byteAt(src, skipTrivia(src, l.pos+1))) < 0 &&
				typeArgsBody(src[l.pos+1:skipBalanced(src[:min(l.pos+512, len(src))], l.pos, '<', '>', 0)])) || l.spacedTypeArgs(l.pos)) ||
			(last == tCloseParen || wasBracketEnd) && l.ts && l.spacedTypeArgs(l.pos) ||
			k == classBody && !inInit && l.ts && (last == tValue || wasBracketEnd) || // "name"<T>() or [key]<T>() method
			k == object && l.ts && (last == tValue || wasBracketEnd) && l.spacedTypeArgs(l.pos)):
			l.pos++ // generic type arguments or type parameter list
			if !typeMode {
				if typeAlias || pending == classBody || pending == typeBody || k == typeBody || c.typeExpr || wasDeclName || wasFnKw || k == classBody && !inInit ||
					k == object && (last == tValue || wasBracketEnd) {
					angle = angleParams
				} else {
					angle = angleExpr
				}
				angleDecl = wasDeclName || wasFnKw || (k == classBody && !inInit || k == object) && (last == tValue || wasBracketEnd)
			} else if angles == 0 && last == tTypeOp {
				angle = angleFnType
			}
			requireTypeArgs = requireTypeArgs || wasRequire && angles == 0
			last, typeMode = tTypeOp, true
			angles++
		case ch == '{':
			l.pos++
			child, childCtx := object, cur
			// A class/interface/enum body follows its name or heritage
			// clause, never a comma or operator inside a type argument.
			declBody := pending != block && !fnBodyNext && (last == tIdent || last == tGt || last == tCloseParen || last == tBlockKw || wasHeritageEnd)
			switch {
			case declBody:
				child = pending
			case last == tTypeOp || k == typeBody || (k == block && typeAlias) || c.typeExpr:
				child = typeBody
			case last == tDecl || k == pattern && !inInit || last == tComma && (k == block || k == paren) && declList: // nested and later declarator patterns, not default values
				child = pattern
			case k == paren && (last == tStart || last == tComma || wasRest) &&
				(c.params == 1 || c.params == 2 && l.arrowAfterParen(c.parenAt)),
				k == bracket && c.binding && !inInit && (last == tStart || last == tComma || wasRest),
				k == paren && last == tStart && l.assignedAfter(l.pos-1, c.params == 3),
				((k == paren || k == block || k == bracket) && last == tComma || last == tAssign || last == tOp || (k == subst || k == jsxExpr) && last == tStart) && l.assignedAfter(l.pos-1, false):
				child = pattern // a parameter or array-element pattern, as in f({ a }) or [{ a }]
			case last == tArrow || last == tCloseParen || last == tBlockKw || last == tGt || last == tIdent || last == tValue ||
				(k == block && (last == tStart || last == tStmt)) || (k == classBody && last != tAssign && last != tOp):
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
			arrowBody := child == block && last == tArrow
			exprBody := arrowBody || (k == block && (inInit || fnExpr || declBody && innerClass > 0))
			if child == block || declBody {
				fnExpr = false
			}
			if child == block {
				fnBodyNext = false
			}
			heritage := child == block && pending != block
			l.code(child, childCtx, false, '}')
			last, heritageEnd = tValue, heritage
			if wasExportWord && child == object && k == block && !hasWord(src, l.skipTrivia(), "from") {
				moduleDone = true // export { x } is complete; only from may follow
			}
			if child == block || declBody {
				clearType()
				if k == block {
					if exprBody {
						arrowEnd = arrowBody
						if declBody && innerClass > 0 {
							innerClass, heritageEnd = innerClass-1, true // the outer class body is next
						} else if declBody {
							pending = block
						} // else a heritage function body: the class body is still pending
					} else {
						endStmt()
					}
				} else if k == classBody && !inInit {
					last, pending = tStmt, block // a method ended: the next class member starts
				} else if declBody && innerClass > 0 {
					innerClass, heritageEnd = innerClass-1, true // the outer class body is next
				} else if declBody {
					pending = block // a class expression body ends a value
				} // a function body inside an expression ends a value
			}
		case ch == '(' || ch == '[':
			l.pos++
			childCtx := cur
			childCtx.typed = cur.typed || k == enumBody
			if typeMode && ch == '(' && last != tTypeOp && !(last == tGt && wasFnTypeParams) {
				clearType() // a call such as foo<T>(...)
			}
			childCtx.typeExpr = typeMode || (k == block && typeAlias) || c.typeExpr
			childCtx.binding = ch == '[' && (last == tDecl || k == pattern && !inInit || last == tComma && (k == block || k == paren) && declList ||
				k == bracket && c.binding && !inInit && (last == tStart || last == tComma || wasRest) ||
				k == paren && (last == tStart || last == tComma || wasRest) && (c.params == 1 || c.params == 2 && l.arrowAfterParen(c.parenAt)) ||
				(k == paren && last == tStart || k == block && (last == tStart || last == tStmt)) && l.assignedAfter(l.pos-1, k == paren && c.params == 3) ||
				((k == paren || k == block || k == bracket) && last == tComma || last == tAssign || last == tOp || (k == subst || k == jsxExpr) && last == tStart) && l.assignedAfter(l.pos-1, false))
			if ch == '(' && k == classBody && !inInit && l.ts && childCtx.params == 0 && (wasDeclName || last == tValue || wasBracketEnd) {
				if end, ok := signatureEnd(src, l.pos-1); ok {
					l.pos, last = end, tValue // f(x: "a"): void; is an erased overload signature
					break
				}
			}
			if ch == '(' {
				prevBeforeParen := last
				childCtx.params, childCtx.parenAt = 0, l.pos-1
				if wasControl {
					childCtx.params = 3 // a statement header such as for (...)
				} else if wasFnKw || wasDeclName || wasCatch ||
					(k == classBody && !inInit || k == object) && (last == tValue || wasBracketEnd) && l.bodyAfterParen(l.pos-1) {
					childCtx.params = 1 // function parameters, a catch binding, or a "quoted"/[computed] method's parameters
				} else if !last.endsExpr() || wasAsync {
					childCtx.params = 2
				}
				pk := l.code(paren, childCtx, wasRequire, ')')
				arrowParams = !prevBeforeParen.endsExpr() || wasAsync
				arrowUnambig = wasAsync || (prevBeforeParen != tGt && !prevBeforeParen.endsExpr() && pk == 2)
				parenParamList = pk > 0 || wasFnTypeParams
				last = tCloseParen
				if wasControl {
					last = tBlockKw // a statement follows, as in if (x) /re/.test(y)
				}
			} else {
				l.code(bracket, childCtx, false, ']')
				last, bracketEnd = tValue, true
			}
		case ch == ')' || ch == ']' || ch == '}':
			if ch == closer {
				l.pos++
				if k == paren && last == tStart {
					pKind = 2
				}
				return pKind
			}
			l.fail(fmt.Sprintf("unexpected %q", ch))
			if closer != 0 {
				return 0 // let an enclosing region claim it
			}
			l.pos++
		case isIdentStart(ch) || ch == '\\' && l.peek(1) == 'u':
			start := l.pos
			l.pos = identEnd(src, l.pos)
			prev := last
			last = tIdent
			bindingName = k == block && !typeMode && !wasDot && (prev == tDecl || prev == tComma && declList)
			if typeMode && !wasDot {
				word := src[start:l.pos]
				switch {
				case string(word) == "extends":
					if angles < 64 {
						extendsMask |= 1 << angles
					}
					last = tTypeOp
				case isTypeOpKeyword(word):
					last = tTypeOp // a type follows, as in (x): x is { ... }
				case (string(word) == "as" || string(word) == "satisfies") && (prev.endsExpr() || prev == tGt) && !afterNewline:
					last = tTypeOp // chained assertion: x as unknown as { ... }
				}
			}
			if wasDot || typeMode {
				break // property names and type names are never keywords
			}
			next := byteAt(src, l.skipTrivia())
			if k == object && next == ':' {
				break // object key
			}
			if k == block && next == ':' && ternary == 0 &&
				(prev == tStart || prev == tStmt || prev == tBlockKw || (afterNewline && (prev.endsExpr() || prev == tGt))) {
				caseLabel = true
				break // statement label, not a type annotation
			}
			declName = wasFnKw ||
				(k == classBody && (prev == tStart || prev == tStmt || prev == tIdent || (afterNewline && (prev.endsExpr() || prev == tGt)))) ||
				(k == object && (prev == tStart || prev == tComma || wasAsync || prev == tIdent && isMethodModifier(wordBefore(src, start))))
			if declName && (k == classBody || k == object) && (next == '(' || next == '<') {
				break // a method named like a keyword: delete<T>() {}, new() {}
			}
			switch word := src[start:l.pos]; string(word) {
			case "require":
				require = true
			case "catch":
				catchKw = true
			case "async":
				// async after export, or on the line after return: a declaration follows.
				asyncKw, beforeAsync, asyncAfterExport = !prev.endsExpr(), prev, wasExportWord || afterNewline && wasReturnWord
			case "function":
				fnKw, declName, fnBodyNext = true, true, true
				p, decl := prev, wasExportWord
				if wasAsync && afterNewline {
					decl = true // return async\nfunction g() {}: the line break ends the return
				} else if wasAsync {
					p, decl = beforeAsync, asyncAfterExport // return async function () {}
				}
				if afterNewline && wasReturnWord {
					decl = true // return\nfunction f() {}: the line break ends the return
				}
				fnExpr = fnExpr || k == block && (p == tOp || p == tAssign || p == tComma) && !decl
			case "return", "yield":
				last, returnWord = tOp, true
			case "typeof", "instanceof", "in", "new", "delete", "throw", "extends":
				last = tOp
			case "keyof":
				if typeAlias || c.typeExpr || k == typeBody {
					last = tOp // keyof T; elsewhere keyof is a plain name
				}
			case "of":
				if k == paren && (prev == tIdent || prev == tValue) {
					last = tOp // for (x of xs); elsewhere of is a plain name
				}
			case "void":
				if !typeAlias && !c.typeExpr {
					last = tOp // void x; as a type, void ends the type
				}
			case "await":
				last, control = tOp, wasControl && next == '(' // for await (...)
			case "const", "let", "var":
				if word[0] == 'l' && !(isIdentStart(next) || strings.IndexByte("[{\\", next) >= 0) ||
					word[0] == 'l' && isIdentStart(next) && isBinaryWord(src[l.skipTrivia():identEnd(src, l.skipTrivia())]) {
					break // sloppy-mode let as a plain name: let / 2, let in o
				}
				last, declList = tDecl, declList || k == block || k == paren && c.params == 3
			case "debugger", "break", "continue":
				if k == block {
					last = tStmt // a regex may start the next statement
				}
			case "as", "satisfies":
				if (prev.endsExpr() || prev == tGt) && !afterNewline && !wasFnKw && !(k == classBody && !inInit) &&
					!(k == object && (next == '(' || isMethodModifier(wordBefore(src, start)))) { // not a method name: static as() {}, { async as<T>() {} }
					last, typeMode = tTypeOp, true
				} // otherwise a plain identifier, as in as(x) or function as() {}
			case "else", "try", "finally", "do":
				last = tBlockKw
			case "case":
				last, caseLabel = tOp, k == block
			case "default":
				last, caseLabel, exportWord = tOp, k == block && next == ':', true
			case "import", "export":
				if next != '(' && next != '.' {
					last, exportWord = tOp, word[0] == 'e'
					if k == block {
						cur.exported = true
						specifier = word[0] == 'i'
						importKw = importKw || word[0] == 'i'
						fromClause = fromClause || word[0] == 'i' || next == '{' || next == '*'
					}
				}
			case "from":
				specifier = k == block && cur.exported
			case "if", "while", "for", "with":
				control = next == '(' || word[0] == 'f' && hasWord(src, l.skipTrivia(), "await")
				if word[0] == 'w' && word[1] == 'i' && !control {
					last = tOp // import attributes: with { type: "json" }
				}

			case "type":
				if l.ts && k == block && (!prev.endsExpr() || afterNewline || string(wordBefore(src, start)) == "declare") && (isIdentStart(next) || next == '\\') &&
					lineEnd(src[:l.skipTrivia()], l.pos) == l.skipTrivia() && aliasFollows(src, l.skipTrivia()) { // type Name = / type Name<
					last, typeAlias = tOp, true
				} else if cur.exported && (next == '{' || next == '*') {
					last = tOp // import type { ... } / export type * from
				}
			case "class":
				if next == '{' || isIdentStart(next) || next == '\\' {
					if pending == classBody {
						innerClass++
					}
					last, pending = tBlockKw, classBody
					fnExpr = fnExpr || k == block && (prev == tOp || prev == tAssign || prev == tComma) && !wasExportWord &&
						!(afterNewline && wasReturnWord)
				}
			case "interface", "enum":
				if isIdentStart(next) || next == '\\' {
					last, pending = tBlockKw, typeBody
					if word[0] == 'e' {
						pending = enumBody
					}
				}
			}
		case isDigit(ch) || (ch == '.' && isDigit(l.peek(1))):
			for l.pos < len(src) && (isIdentPart(src[l.pos]) || src[l.pos] == '.') && uniSpace(src, l.pos) == 0 && lineTerm(src, l.pos) == 0 {
				l.pos++
			}
			last = tValue
		case ch == '#':
			l.pos = identEnd(src, l.pos+1)
			declName = k == classBody && (wasFnKw || last == tStart || last == tStmt || last == tIdent || (afterNewline && (last.endsExpr() || last == tGt)))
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
				if k == enumBody || k == pattern || k == bracket && c.binding {
					inInit = false // next enum member or pattern element
				}
				if angles > 0 {
					if angles < 64 {
						extendsMask &^= 1 << angles
					}
					last, stayType = tTypeOp, true // next type argument
				} else if k == paren && pKind == 0 {
					pKind = 1
				}
			case ';':
				last, declList = tStmt, false // also ends a for header's declarations
				if k == block {
					endStmt()
				}
				if k == classBody {
					inInit = false
				}
			case '.':
				if next == '.' && l.peek(1) == '.' {
					l.pos += 2
					if k == paren && angles == 0 {
						pKind = 2
					}
					restOp = last == tStart || last == tComma // ...[a] keeps a binding position
					last = tOp
				} else {
					dot, last, stayType = true, tOp, true
				}
			case '=':
				switch next {
				case '>':
					l.pos++
					if last == tCloseParen && (k == typeBody || (k == block && typeAlias) || c.typeExpr || angles > 0 ||
						(typeMode && (!retType || parenParamList))) {
						last, stayType = tTypeOp, true
					} else {
						last = tArrow
					}
				case '=':
					for l.pos < len(src) && src[l.pos] == '=' {
						l.pos++
					}
					last = tOp
				default:
					if angles > 0 && angle >= angleParams {
						if angles < 64 {
							extendsMask &^= 1 << angles
						}
						last, stayType = tTypeOp, true // generic parameter default, as in <T = string>
					} else {
						if importKw && k == block && ternary == 0 {
							moduleDone = true // import x = N.x: only a name or require("y") follows
						}
						if (k == block && !typeAlias) || k == enumBody || k == pattern || k == classBody || k == bracket && c.binding {
							inInit = true // enumBody: the whole initializer only computes a value
						}
						last = tAssign
					}
				}
			case '?':
				sig := next // ?. and ?? are adjacent; otherwise look past trivia
				if next == '.' && isDigit(byteAt(src, l.pos+1)) {
					sig = 0 // a ternary with a decimal: c ? .5 : d
				} else if next != '.' && next != '?' {
					if sig = byteAt(src, l.skipTrivia()); sig == '.' || sig == '?' {
						sig = 0 // c ? .5 : d, not optional chaining
					}
				}
				switch sig {
				case '.':
					l.pos++
					dot, last = true, tOp
					require = wasRequire && strings.IndexByte("(<", byteAt(src, l.skipTrivia())) >= 0 // require?.("x"), require?.<T>("x")
					if l.ts && byteAt(src, l.skipTrivia()) == '<' {
						last = tIdent // f?.<T>(): type arguments follow, as after a name
					}
				case '?':
					l.pos++
					last = tOp
				case ':', ')', ',', '=', ']':
					if k == paren && angles == 0 {
						pKind = 2
					}
					last = tOp // an optional TypeScript member
				default:
					if k == classBody && !inInit && (wasDeclName || last == tValue || wasBracketEnd) && (sig == '(' || sig == '<') {
						declName, bracketEnd = wasDeclName, wasBracketEnd // an optional method: f?(x) {}, f?<T>(x) {}
						break
					}
					if typeMode && angles < 64 && extendsMask&(1<<angles) != 0 {
						extendsMask &^= 1 << angles
						condType++
						last, stayType = tTypeOp, true
					} else {
						ternary++
						last = tOp
					}
				}
			case ':':
				switch {
				case condType > 0 && typeMode:
					condType--
					last, stayType = tTypeOp, true
				case ternary > 0 && !(last == tCloseParen && arrowParams && hasReturnTypeArrow(src, l.pos, arrowUnambig)):
					ternary--
					last = tOp
				case caseLabel:
					caseLabel = false
					last = tStmt
				case last == tCloseParen || k == paren || k == classBody || k == block || k == typeBody:
					if k == paren && angles == 0 {
						pKind = 2
					}
					retType = last == tCloseParen
					last, stayType = tTypeOp, true // type annotation
				default:
					last = tOp
				}
			case '+', '-':
				if next == ch {
					l.pos++ // ++ and -- leave the expression state alone
					if afterNewline {
						last = tOp // postfix ++/-- cannot follow a line break, so this is prefix: foo()\n++/x/.lastIndex
					}
				} else {
					last = tOp
				}
			case '>':
				if angles == 0 && pending == block {
					last = tOp // greater-than or shift, not a type closer (or class heritage); ends an assertion type
					break
				}
				if angles < 64 {
					extendsMask &^= 1 << angles
				}
				angles = max(angles-1, 0)
				if angles == 0 {
					require, requireTypeArgs = requireTypeArgs, false
					a := angle
					angle = angleNone
					switch a {
					case angleAssert:
						last = tOp
					case angleExpr, angleParams:
						last = tGt
						declName = a == angleParams && angleDecl // f<T>(params): still a declaration's parameters
						exprGt = a == angleExpr
					case angleFnType:
						fnTypeParams = true
						last, stayType = tGt, true
					default:
						last, stayType = tGt, true
					}
				} else {
					last, stayType = tGt, true
				}
			case '*':
				fnKw = wasFnKw ||
					(k == classBody && (last == tStart || last == tStmt || last == tIdent || (afterNewline && (last.endsExpr() || last == tGt)))) ||
					(k == object && (last == tStart || last == tComma || wasAsync))
				last = tOp
			case '|', '&':
				last, stayType = tOp, typeMode
				if typeMode || typeAlias || c.typeExpr || k == typeBody {
					last = tTypeOp // union or intersection: a type follows
				}
				if next == ch || next == '=' {
					l.pos++
					last, stayType = tOp, false // && || &= |= end any type
				}
			case '!':
				if next == '=' {
					for l.pos < len(src) && src[l.pos] == '=' {
						l.pos++
					}
					last = tOp
				} else if !last.endsExpr() || !l.ts || afterNewline {
					last = tOp // prefix negation; JavaScript has no postfix !, and TypeScript's needs no line break before it
				} // else: TypeScript non-null assertion
			default:
				last = tOp
			}
			typeMode = typeMode && stayType || last == tTypeOp && stayType
			if !typeMode {
				clearType()
			}
		}
	}
	if closer != 0 {
		l.fail("unexpected end of file")
	}
	return 0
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
		i = identEnd(src, skipTrivia(src, i+1))
		for j := skipTrivia(src, i); byteAt(src, j) == '.'; j = skipTrivia(src, i) { // @a.b.c, @a . b
			i = identEnd(src, skipTrivia(src, j+1))
		}
		if i = skipTrivia(src, i); byteAt(src, i) == '<' { // @dec<T>(...)
			i = skipTrivia(src, skipBalanced(src, i, '<', '>', 0))
		}
		if byteAt(src, i) == '(' {
			i = skipBalanced(src, i, '(', ')', 0)
		}
		i = skipTrivia(src, i)
	}
	i = min(i, len(src))
	return i, bytes.HasPrefix(src[i:], []byte("export")) && !isIdentPart(byteAt(src, i+6))
}

// skipBalanced skips a delimited group starting at src[i] == open, ignoring
// strings, template literals, comments, and (for '<'..'>') '=>' arrows.
// It returns the index immediately after the matching close byte, or len(src).
func skipBalanced(src []byte, i int, open, close byte, nesting int) int {
	return skipBal(src, i, open, close, nesting, false)
}

// skipBal is skipBalanced that, when jsx is set, also skips JSX elements in
// operand position, so delimiters in their text do not count.
func skipBal(src []byte, i int, open, close byte, nesting int, jsx bool) int {
	if nesting > 2000 {
		return len(src)
	}
	// after is 1 just past an if/while/for/with header (a '/' starts a regex)
	// and 2 just past an object literal (a '/' divides).
	after, jsxFail := 0, 0
	for depth := 0; i < len(src); {
		ch, was := src[i], after
		after = 0
		switch {
		case ch <= ' ':
			after = was
			i++
		case ch == '(' && depth > 0 && open != '<' && isControlWord(wordBefore(src, i)):
			i = skipBal(src, i, '(', ')', nesting+1, jsx)
			after = 1
		case ch == '{' && depth > 0 && open != '<' && objectLiteralAt(src, i):
			i = skipBal(src, i, '{', '}', nesting+1, jsx)
			after = 2
		case jsx && ch == '<' && depth > 0 && open != '<' && i >= jsxFail &&
			(isIdentStart(byteAt(src, i+1)) || byteAt(src, i+1) == '>') && regexCanStart(src, i):
			end, ok := skipJSXBytes(src, i, nesting+1)
			if ok {
				i, after = end, 2
			} else {
				jsxFail, i = end, i+1 // later '<' before end would fail the same way
			}
		case ch == open:
			depth++
			i++
		case ch == close:
			i++
			if depth--; depth == 0 {
				return i
			}
		case open == '<' && ch == '=' && byteAt(src, i+1) == '>':
			i += 2
		case ch == '\'' || ch == '"':
			i, _ = skipQuotedBytes(src, i)
		case ch == '`':
			i = skipTemplateBytes(src, i, nesting+1)
		case ch == '/' && (byteAt(src, i+1) == '/' || byteAt(src, i+1) == '*'):
			i = skipTrivia(src, i)
			after = was
		case ch == '/' && open != '<' && was != 2 && (was == 1 || regexCanStart(src, i)):
			i = skipRegexBytes(src, i)
		default:
			i++
		}
	}
	return len(src)
}

// assignedAfter reports whether the braces or brackets at i are followed by '=' or 'of',
// making them a destructuring assignment target, as in ({ a } = obj); in a
// for header (forHead) 'in' counts too. The
// scan is bounded so the whole lexer stays linear.
func (l *lexer) assignedAfter(i int, forHead bool) bool {
	src := l.src
	if l.assignAt != i+1 { // scan 1024 bytes plus the per-file budget, once per bracket
		s := src[:min(i+1024+l.typeArgBudget, len(src))]
		end := skipBal(s, i, src[i], src[i]+2, 0, l.jsx) // { } or [ ], past JSX defaults like <p>]</p>
		l.typeArgBudget -= max(0, end-i-1024)
		if s[end-1] != src[i]+2 {
			end = -1
		}
		l.assignAt, l.assignEnd = i+1, end
	}
	end := l.assignEnd
	if end < 0 {
		return false
	}
	j := skipTrivia(src, end)
	if byteAt(src, j) == '=' {
		return byteAt(src, j+1) != '=' && byteAt(src, j+1) != '>'
	}
	return hasWord(src, j, "of") || forHead && hasWord(src, j, "in")
}

// prevSig steps back from i over whitespace and comments, returning the
// index just after the previous significant byte.
func prevSig(src []byte, i int) int {
	for {
		crossed := false
		for i > 0 {
			if src[i-1] <= ' ' {
				crossed = crossed || src[i-1] == '\n'
				i--
			} else if n := uniSpaceBefore(src, i); n > 0 {
				i -= n
			} else {
				break
			}
		}
		if crossed { // the previous line may end in a // comment
			ls := max(0, i-1024)
			if nl := bytes.LastIndexByte(src[ls:i], '\n'); nl >= 0 {
				ls += nl + 1
			}
			if c := lineCommentStart(src[ls:i]); c >= 0 {
				i = ls + c
				continue
			}
		}
		if i < 2 || src[i-1] != '/' || src[i-2] != '*' {
			break
		}
		// Step back over a block comment, searching a bounded window.
		lo := max(0, i-1024)
		open := bytes.LastIndex(src[lo:i-2], []byte("/*"))
		if open < 0 {
			break
		}
		i = lo + open
	}
	return i
}

// uniSpaceBefore returns the byte length of a Unicode space or line
// terminator ending just before i, or 0.
func uniSpaceBefore(src []byte, i int) int {
	if src[i-1] < 0x80 {
		return 0
	}
	r, n := utf8.DecodeLastRune(src[:i])
	if r == '\uFEFF' || r == '\u2028' || r == '\u2029' || unicode.Is(unicode.Zs, r) {
		return n
	}
	return 0
}

// objectLiteralAt reports whether the '{' at i opens an object literal (an
// expression operand) rather than a statement block.
func objectLiteralAt(src []byte, i int) bool {
	p := prevSig(src, i)
	if p == 0 || strings.IndexByte("{};", src[p-1]) >= 0 || src[p-1] == '>' && p >= 2 && src[p-2] == '=' {
		return false // statement start or arrow body
	}
	if w := wordBefore(src, p); len(w) > 0 {
		return exprKeyword(w) && string(w) != "do" && string(w) != "else" // return { } vs do { }
	}
	return regexCanStart(src, i)
}

// regexCanStart reports whether a '/' at i starts a regex literal, judged by
// the previous significant byte (an operator or opening bracket).
func regexCanStart(src []byte, i int) bool {
	i = prevSig(src, i)
	if i == 0 {
		return true
	}
	if i >= 2 && (src[i-1] == '+' || src[i-1] == '-') && src[i-2] == src[i-1] {
		return false // a++ / b: postfix update, then division
	}
	if src[i-1] == '!' { // prefix !/re/ vs postfix non-null n! / 2
		k := i - 1
		for k > 0 && src[k-1] <= ' ' {
			k--
		}
		if k > 0 && (src[k-1] == ')' || src[k-1] == ']' || isIdentPart(src[k-1]) && !exprKeyword(wordBefore(src, k))) {
			return false
		}
		return true
	}
	if strings.IndexByte("(,=:[&|?{};+-*%^~<>", src[i-1]) >= 0 {
		return true // after an operator (including => and relational/shift), an opening bracket or a block
	}
	j := i
	for j > 0 && isIdentPart(src[j-1]) {
		j--
	}
	return exprKeyword(src[j:i]) // after a keyword that expects an expression
}

// aliasFollows reports whether the name at i continues a type alias
// declaration: type Name = ... or type Name<T> = ...
func aliasFollows(src []byte, i int) bool {
	j := skipTrivia(src, identEnd(src, i))
	return byteAt(src, j) == '<' || byteAt(src, j) == '=' && byteAt(src, j+1) != '=' && byteAt(src, j+1) != '>'
}

// isBinaryWord reports whether word is a keyword binary operator.
func isBinaryWord(word []byte) bool {
	switch string(word) {
	case "in", "instanceof", "as", "satisfies", "of":
		return true
	}
	return false
}

// isMethodModifier reports whether word can precede an object method name.
func isMethodModifier(word []byte) bool {
	switch string(word) {
	case "async", "get", "set":
		return true
	}
	return false
}

// exprKeyword reports whether word is a keyword followed by an expression.
func exprKeyword(word []byte) bool {
	switch string(word) {
	case "return", "typeof", "case", "do", "else", "in", "of", "new", "delete", "void", "throw", "yield", "await", "instanceof":
		return true
	}
	return false
}

// lineCommentStart returns the offset of a // comment in one line of code,
// skipping strings and block comments, or -1.
func lineCommentStart(line []byte) int {
	for j := 0; j < len(line); j++ {
		switch line[j] {
		case '"', '\'', '`':
			q := line[j]
			for j++; j < len(line) && line[j] != q; j++ {
				if line[j] == '\\' {
					j++
				}
			}
		case '/':
			if j+1 < len(line) && line[j+1] == '/' {
				return j
			}
			if j+1 < len(line) && line[j+1] == '*' {
				end := bytes.Index(line[j+2:], []byte("*/"))
				if end < 0 {
					return -1
				}
				j += end + 3
			}
		}
	}
	return -1
}

// identEnd returns the end of the identifier at i, including Unicode escapes
// such as \u0061 and \u{61}, and stopping at Unicode whitespace.
func identEnd(src []byte, i int) int {
	for i < len(src) {
		switch {
		case src[i] == '\\' && byteAt(src, i+1) == 'u':
			if byteAt(src, i+2) == '{' {
				end := bytes.IndexByte(src[i+2:min(i+16, len(src))], '}')
				if end < 0 {
					return i + 2
				}
				i += end + 3
			} else {
				i = min(i+6, len(src))
			}
		case isIdentPart(src[i]) && uniSpace(src, i) == 0 && lineTerm(src, i) == 0:
			i++
		default:
			return i
		}
	}
	return i
}

// wordBefore returns the identifier that ends just before i, skipping
// whitespace and comments, or nil.
func wordBefore(src []byte, i int) []byte {
	i = prevSig(src, i)
	j := i
	for j > 0 && isIdentPart(src[j-1]) {
		j--
	}
	return src[j:i]
}

// isControlWord reports whether word is a keyword followed by a parenthesized
// statement header.
func isControlWord(word []byte) bool {
	switch string(word) {
	case "if", "while", "for", "with":
		return true
	}
	return false
}

// skipJSXBytes skips the JSX element or fragment starting at src[i] == '<'.
// It returns the index after it and true, or how far it got and false.
func skipJSXBytes(src []byte, i, nesting int) (int, bool) {
	if nesting > 2000 {
		return len(src), false
	}
	j := i + 1
	name := []byte(nil)
	if byteAt(src, j) != '>' { // a fragment <>...</> has no name or attributes
		e := jsxNameEnd(src, j)
		name, j = src[j:e], e
		for {
			j = skipTrivia(src, j)
			if j >= len(src) {
				return j, false
			}
			switch c := src[j]; {
			case c == '/' && byteAt(src, j+1) == '>':
				return j + 2, true
			case c == '>':
			case c == '{':
				j = skipBalanced(src, j, '{', '}', nesting)
				continue
			case c == '<':
				j = skipBalanced(src, j, '<', '>', nesting) // type arguments
				continue
			case c == '"' || c == '\'':
				j, _ = skipQuotedBytes(src, j)
				continue
			case c == '=':
				j++
				continue
			case isIdentStart(c):
				j = jsxNameEnd(src, j)
				continue
			default:
				return j, false
			}
			break
		}
	}
	for j++; j < len(src); {
		switch src[j] {
		case '{':
			j = skipBalanced(src, j, '{', '}', nesting)
		case '<':
			if k := skipTrivia(src, j+1); byteAt(src, k) == '/' {
				k = skipTrivia(src, k+1)
				e := jsxNameEnd(src, k)
				e = skipTrivia(src, e)
				if byteAt(src, e) != '>' || !bytes.Equal(src[k:jsxNameEnd(src, k)], name) {
					return e, false
				}
				return e + 1, true
			}
			e, ok := skipJSXBytes(src, j, nesting+1)
			if !ok {
				return e, false
			}
			j = e
		default:
			j++
		}
	}
	return len(src), false
}

// skipRegexBytes skips a regex literal starting at src[i] == '/'. An
// unterminated one (a line break first) is treated as a lone '/'.
func skipRegexBytes(src []byte, i int) int {
	inClass := false
	for j := i + 1; j < len(src); j++ {
		switch src[j] {
		case '\\':
			j++
		case '\n', '\r':
			return i + 1
		case '[':
			inClass = true
		case ']':
			inClass = false
		case '/':
			if !inClass {
				return j + 1
			}
		}
	}
	return i + 1
}

// skipQuotedBytes scans past a string literal starting at src[i]. It returns
// the index after the closing quote (or the stopping newline / len(src)) and
// whether the literal was closed.
func skipQuotedBytes(src []byte, i int) (int, bool) {
	q := src[i]
	for i++; i < len(src); i++ {
		switch src[i] {
		case '\\':
			if i++; byteAt(src, i) == '\r' && byteAt(src, i+1) == '\n' {
				i++ // \ CRLF line continuation
			}
		case '\n':
			return i, false
		case q:
			return i + 1, true
		}
	}
	return len(src), false
}

// scanTemplate scans past a template literal starting at src[i] == '`'. For
// each "${", onSubst receives the index of '{' and returns the index after the
// matching '}'.
func scanTemplate(src []byte, i int, onSubst func(openBrace int) int) (end int, hasSubst bool, ok bool) {
	for i++; i < len(src); {
		switch src[i] {
		case '\\':
			i = min(i+2, len(src))
		case '`':
			return i + 1, hasSubst, true
		case '$':
			if byteAt(src, i+1) == '{' {
				hasSubst = true
				i = onSubst(i + 1)
			} else {
				i++
			}
		default:
			i++
		}
	}
	return len(src), hasSubst, false
}

func skipTemplateBytes(src []byte, i int, nesting int) int {
	if nesting > 2000 {
		return len(src)
	}
	end, _, _ := scanTemplate(src, i, func(open int) int {
		return skipBalanced(src, open, '{', '}', nesting+1)
	})
	return end
}

// isTypeOpKeyword reports whether word is a TypeScript type-position keyword
// that introduces a following type (excluding "extends", which also starts a
// conditional type).
func isTypeOpKeyword(word []byte) bool {
	switch string(word) {
	case "is", "keyof", "typeof", "infer", "readonly", "unique", "new", "abstract", "asserts", "import":
		return true
	}
	return false
}

// hasReturnTypeArrow reports whether the tokens starting at src[i] (just after
// a ':' inside a ternary) form a TypeScript arrow return type followed by '=>'.
// The scan is bounded so malformed or adversarial input stays linear.
func hasReturnTypeArrow(src []byte, i int, allowBareIdent bool) bool {
	ok, _ := returnTypeArrow(src, i, allowBareIdent, 1024)
	return ok
}

// returnTypeArrow is hasReturnTypeArrow scanning at most limit bytes; it
// also returns where the scan stopped, so callers can charge a budget.
func returnTypeArrow(src []byte, i int, allowBareIdent bool, limit int) (bool, int) {
	s := src[:min(i+limit, len(src))]
	cond := 0
	sawExtends := false
	lastWasTypeAtom := false
	lastWasParamParen := false
	lastWasGenericParams := false
	atoms := 0
	singleIdent := false
	for {
		i = skipTrivia(s, i)
		if i >= len(s) {
			return false, i
		}
		wasGenericParams := lastWasGenericParams
		lastWasGenericParams = false
		switch ch := s[i]; {
		case ch == '=':
			if byteAt(s, i+1) != '>' {
				return false, i
			}
			i += 2
			if !lastWasParamParen {
				return !singleIdent || allowBareIdent, i
			}
			// Function-type arrow inside the return type (or an else-branch arrow):
			// keep scanning for the outer runtime arrow.
			lastWasParamParen, lastWasTypeAtom, sawExtends, singleIdent = false, false, false, false
			atoms++
		case ch == ';' || ch == ')' || ch == ']' || ch == '}' || ch == ',':
			return false, i
		case ch == '?':
			if !sawExtends {
				return false, i
			}
			sawExtends = false
			cond++
			lastWasParamParen, lastWasTypeAtom, singleIdent = false, false, false
			atoms++
			i++
		case ch == ':':
			if cond == 0 {
				return false, i
			}
			cond--
			sawExtends = false
			lastWasParamParen, lastWasTypeAtom, singleIdent = false, false, false
			atoms++
			i++
		case ch == '(':
			if lastWasTypeAtom && !wasGenericParams {
				return false, i
			}
			open := i
			i = skipBalanced(s, i, '(', ')', 0)
			if i > len(s) || s[i-1] != ')' {
				return false, i
			}
			lastWasParamParen = wasGenericParams || looksLikeParamList(s, open, i)
			lastWasTypeAtom = true
			singleIdent = false
			atoms++
		case ch == '[':
			i = skipBalanced(s, i, '[', ']', 0)
			lastWasParamParen, lastWasTypeAtom, singleIdent = false, true, false
			atoms++
		case ch == '{':
			if lastWasTypeAtom {
				return false, i
			}
			i = skipBalanced(s, i, '{', '}', 0)
			lastWasParamParen, lastWasTypeAtom, singleIdent = false, true, false
			atoms++
		case ch == '<':
			lastWasGenericParams = !lastWasTypeAtom
			i = skipBalanced(s, i, '<', '>', 0)
			lastWasParamParen, lastWasTypeAtom, singleIdent = false, true, false
			atoms++
		case ch == '|' || ch == '&':
			if byteAt(s, i+1) == ch || byteAt(s, i+1) == '=' {
				return false, i
			}
			i++
			lastWasParamParen, lastWasTypeAtom, singleIdent = false, false, false
			atoms++
		case ch == '.':
			if byteAt(s, i+1) == '.' {
				return false, i
			}
			i++
			lastWasParamParen, lastWasTypeAtom, singleIdent = false, false, false
			atoms++
		case ch == '\'' || ch == '"':
			if lastWasTypeAtom {
				return false, i
			}
			i, _ = skipQuotedBytes(s, i)
			lastWasParamParen, lastWasTypeAtom, singleIdent = false, true, false
			atoms++
		case ch == '`':
			if lastWasTypeAtom {
				return false, i
			}
			i = skipTemplateBytes(s, i, 0)
			lastWasParamParen, lastWasTypeAtom, singleIdent = false, true, false
			atoms++
		case ch == '-':
			if lastWasTypeAtom || !isDigit(byteAt(s, i+1)) {
				return false, i
			}
			i++
			lastWasParamParen, lastWasTypeAtom, singleIdent = false, false, false
			atoms++
		case isDigit(ch):
			if lastWasTypeAtom {
				return false, i
			}
			for i < len(s) && (isIdentPart(s[i]) || s[i] == '.') {
				i++
			}
			lastWasParamParen, lastWasTypeAtom, singleIdent = false, true, false
			atoms++
		case isIdentStart(ch) || ch == '\\':
			start := i
			i = identEnd(s, i) // also \u0052 escapes
			word := s[start:i]
			switch {
			case string(word) == "extends":
				sawExtends = true
				lastWasParamParen, lastWasTypeAtom, singleIdent = false, false, false
				atoms++
			case isTypeOpKeyword(word):
				lastWasParamParen, lastWasTypeAtom, singleIdent = false, false, false
				atoms++
			default:
				if lastWasTypeAtom {
					return false, i
				}
				singleIdent = atoms == 0
				atoms++
				lastWasParamParen, lastWasTypeAtom = false, true
			}
		default:
			return false, i
		}
	}
}

// looksLikeParamList reports whether the parenthesized group src[open:closeAfter]
// can be a function/arrow parameter list (empty (), rest ..., typed param :,
// multiple params ',', optional param '?', or a single bare identifier).
func looksLikeParamList(src []byte, open, closeAfter int) bool {
	s := src[:closeAfter-1]
	i := skipTrivia(s, open+1)
	if i >= len(s) {
		return true // empty ()
	}
	identCount := 0
	other := false
	cond := 0
	for i < len(s) {
		switch ch := s[i]; {
		case ch == ':' && cond == 0:
			return true
		case ch == ':':
			cond--
			other = true
			i++
		case ch == ',':
			return true
		case ch == '.' && byteAt(s, i+1) == '.' && byteAt(s, i+2) == '.':
			return true
		case ch == '?':
			next := byteAt(s, skipTrivia(s, i+1))
			if next == 0 || next == ':' || next == ',' || next == '=' {
				return true
			}
			cond++
			other = true
			i++
		case ch == '(':
			i = skipBalanced(s, i, '(', ')', 0)
			other = true
		case ch == '[':
			i = skipBalanced(s, i, '[', ']', 0)
			other = true
		case ch == '{':
			i = skipBalanced(s, i, '{', '}', 0)
			other = true
		case ch == '<':
			i = skipBalanced(s, i, '<', '>', 0)
			other = true
		case ch == '\'' || ch == '"':
			i, _ = skipQuotedBytes(s, i)
			other = true
		case ch == '`':
			i = skipTemplateBytes(s, i, 0)
			other = true
		case isIdentStart(ch):
			for i < len(s) && isIdentPart(s[i]) {
				i++
			}
			identCount++
		default:
			other = true
			i++
		}
		i = skipTrivia(s, i)
	}
	return identCount == 1 && !other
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

// lineTerm returns the length of the JavaScript line terminator at i (LF,
// CR, CRLF, U+2028 or U+2029), or 0 if there is none.
func lineTerm(src []byte, i int) int {
	switch byteAt(src, i) {
	case '\n':
		return 1
	case '\r':
		if byteAt(src, i+1) == '\n' {
			return 2
		}
		return 1
	case 0xE2:
		if b := byteAt(src, i+2); byteAt(src, i+1) == 0x80 && (b == 0xA8 || b == 0xA9) {
			return 3
		}
	}
	return 0
}

// lineEnd returns the index of the first line terminator at or after i.
func lineEnd(src []byte, i int) int {
	for i < len(src) && lineTerm(src, i) == 0 {
		i++
	}
	return i
}

// uniSpace returns the length of the non-ASCII JavaScript whitespace (a
// Unicode space separator or U+FEFF) at i, or 0 if there is none.
func uniSpace(src []byte, i int) int {
	if byteAt(src, i) < 0x80 {
		return 0
	}
	r, n := utf8.DecodeRune(src[i:])
	if r == '\uFEFF' || unicode.Is(unicode.Zs, r) {
		return n
	}
	return 0
}

// spacedTypeArgs reports whether the '<' at i, after whitespace, opens the
// type arguments of a call, as in foo <T>(): a short balanced list followed
// by '('. Brackets that close early, ';', && or || mean a comparison.
func (l *lexer) spacedTypeArgs(i int) bool {
	// Scan 512 bytes plus a per-file budget, so long type arguments work and
	// unclosed '<' runs keep the whole scan linear.
	src := l.src
	s := src[:min(i+512+l.typeArgBudget, len(src))]
	end := skipBalanced(s, i, '<', '>', 0)
	l.typeArgBudget -= max(0, end-i-512)
	if s[end-1] != '>' {
		return false
	}
	if n := skipTrivia(src, end); n < len(src) && !bytes.ContainsAny(src[end:n], "\n\r") && !canFollowTypeArgs(src, n) {
		return false // a b > c comparison, not foo <T>(), foo <T>`x` or an instantiation expression
	}
	return typeArgsBody(src[i+1 : end-1])
}

// typeArgList reports whether the '<' at i opens a closed, plausible
// type-argument list, scanning with the same per-file budget.
func (l *lexer) typeArgList(i int) bool {
	if byteAt(l.src, i+1) == '<' {
		return false
	}
	s := l.src[:min(i+512+l.typeArgBudget, len(l.src))]
	end := skipBalanced(s, i, '<', '>', 0)
	l.typeArgBudget -= max(0, end-i-512)
	return s[end-1] == '>' && typeArgsBody(s[i+1:end-1])
}

// canFollowTypeArgs follows TypeScript's rule for what may come after the
// '>' of expression type arguments: a call or template, or any token that
// cannot start an expression or is a binary operator (as, ===, ?, ;, ...).
func canFollowTypeArgs(src []byte, n int) bool {
	switch c := src[n]; {
	case c == '(' || c == '`':
		return true
	case c == '<' || c == '>' || c == '+' || c == '-':
		return false
	case c == '!':
		return byteAt(src, n+1) == '='
	case isIdentStart(c) || c == '\\':
		switch string(src[n:identEnd(src, n)]) {
		case "as", "satisfies", "in", "instanceof":
			return true
		}
		return false
	case isDigit(c) || strings.IndexByte("\"'[{~#@", c) >= 0:
		return false // starts an operand
	}
	return true
}

// typeArgsBody reports whether the text inside <...> (or its first 512 bytes,
// when unclosed) can be a type-argument list: brackets that close early, ';'
// at the top level, && or || mean a comparison.
func typeArgsBody(inner []byte) bool {
	depth := 0
	for j := 0; j < len(inner); j++ {
		switch b := inner[j]; b {
		case '"', '\'':
			e, _ := skipQuotedBytes(inner, j)
			j = e - 1
		case '`':
			j = skipTemplateBytes(inner, j, 0) - 1
		case '/':
			if n := byteAt(inner, j+1); n == '/' || n == '*' {
				j = skipTrivia(inner, j) - 1
			}
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth--; depth < 0 {
				return false
			}
		case ';':
			if depth == 0 {
				return false // a statement end; inside { } it separates type members
			}
		case '&', '|':
			if byteAt(inner, j+1) == b {
				return false
			}
		}
	}
	return true
}

// arrowAfterParen reports whether the parenthesized list at i is followed by
// '=>' (or a return type and '=>'), making it arrow function parameters.
// It scans 1024 bytes plus the per-file budget and caches the last answer,
// so the whole lexer stays linear.
func (l *lexer) arrowAfterParen(i int) bool {
	if l.arrowAt == i+1 {
		return l.arrowVal
	}
	src := l.src
	end := l.parenClose(i)
	ok := false
	if end > 0 {
		j := skipTrivia(src, end)
		switch byteAt(src, j) {
		case '=':
			ok = byteAt(src, j+1) == '>'
		case ':':
			var stop int
			ok, stop = returnTypeArrow(src, j+1, true, 1024+l.typeArgBudget)
			l.typeArgBudget -= max(0, stop-j-1024)
		}
	}
	l.arrowAt, l.arrowVal = i+1, ok
	return ok
}

// signatureEnd reports whether the parameter list at i ends a bodyless
// method signature (an overload or ambient declaration), returning where the
// signature ends: at its ';' or '}', or before the line break that ends it.
func signatureEnd(src []byte, i int) (int, bool) {
	s := src[:min(i+1024, len(src))]
	j := skipBalanced(s, i, '(', ')', 0)
	if s[j-1] != ')' {
		return 0, false
	}
	atom, typed := true, false
	for j < len(s) {
		k := skipTrivia(s, j)
		if k >= len(s) {
			return 0, false
		}
		c := s[k]
		if atom && bytes.ContainsAny(s[j:k], "\n\r") && strings.IndexByte("|&.<{=?:", c) < 0 {
			return j, true // ASI ends the signature
		}
		j = k
		switch {
		case c == ';' || c == '}':
			return j, true
		case c == '{':
			if atom {
				return 0, false // a method body; after ':' or an operator it is an object type
			}
			j, atom = skipBalanced(s, j, '{', '}', 0), true
		case c == ':' && !typed:
			j, atom, typed = j+1, false, true
		case c == '(':
			j, atom = skipBalanced(s, j, '(', ')', 0), true
		case c == '[' || c == '<':
			j, atom = skipBalanced(s, j, c, c+2, 0), true // [ ] or < >
		case c == '"' || c == '\'':
			j, _ = skipQuotedBytes(s, j)
			atom = true
		case c == '`':
			j, atom = skipTemplateBytes(s, j, 0), true
		case c == '=' && byteAt(s, j+1) == '>':
			j, atom = j+2, false
		case strings.IndexByte("|&?:,.", c) >= 0:
			j, atom = j+1, false
		case isIdentStart(c) || c == '\\':
			j, atom = identEnd(s, j), true
		default:
			j, atom = j+1, true
		}
		if !typed && atom {
			return 0, false // only a return type may follow the parameters
		}
	}
	return 0, false
}

// parenClose returns the index after the ')' matching the '(' at i, or -1 if
// it is not closed within 1024 bytes plus the per-file budget. The last scan
// is cached, so repeated lookahead from one parenthesis stays linear.
func (l *lexer) parenClose(i int) int {
	if l.parenAt != i+1 {
		s := l.src[:min(i+1024+l.typeArgBudget, len(l.src))]
		end := skipBal(s, i, '(', ')', 0, l.jsx)
		l.typeArgBudget -= max(0, end-i-1024)
		if s[end-1] != ')' {
			end = -1
		}
		l.parenAt, l.parenEnd = i+1, end
	}
	return l.parenEnd
}

// bodyAfterParen reports whether the parenthesized list at i is followed by a
// function body, optionally after a return type: (...) { or (...): T {.
func (l *lexer) bodyAfterParen(i int) bool {
	src := l.src
	end := l.parenClose(i)
	if end < 0 {
		return false
	}
	j := skipTrivia(src, end)
	return byteAt(src, j) == '{' || byteAt(src, j) == ':'
}

// hasWord reports whether src[i:] starts with word as a whole identifier.
func hasWord(src []byte, i int, word string) bool {
	j := i + len(word)
	return bytes.HasPrefix(src[i:], []byte(word)) && (!isIdentPart(byteAt(src, j)) || uniSpace(src, j) > 0 || lineTerm(src, j) > 0)
}

// continuesLine reports whether the token at i continues the previous line's
// expression, so no semicolon is inserted before it.
func continuesLine(src []byte, i int) bool {
	if b := byteAt(src, i); (b == '+' || b == '-') && byteAt(src, i+1) == b {
		return false // a line break before ++ or -- ends the statement
	}
	return i < len(src) && strings.IndexByte(".?([+-*/%&|^=<>,:`", src[i]) >= 0 || byteAt(src, i) == '!' && byteAt(src, i+1) == '=' ||
		hasWord(src, i, "instanceof") || hasWord(src, i, "in")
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
		case lineTerm(src, i) == 3:
			i += 3
		case uniSpace(src, i) > 0:
			i += uniSpace(src, i)
		case src[i] == '/' && byteAt(src, i+1) == '/':
			i = lineEnd(src, i)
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
func (l *lexer) skipQuoted() bool {
	end, ok := skipQuotedBytes(l.src, l.pos)
	l.pos = end
	if !ok {
		l.fail("unterminated string")
	}
	return ok
}

// template lexes a template literal. A template literal type (inType) is
// scanned but never emitted.
func (l *lexer) template(c ctx, inType bool) {
	start := l.pos
	sc := c
	sc.typeExpr = sc.typeExpr || inType // ${...} of a template literal type holds types
	end, hasSubst, ok := scanTemplate(l.src, start, func(open int) int {
		l.pos = open + 1
		l.code(subst, sc, false, '}')
		return l.pos
	})
	l.pos = end
	if !ok {
		l.fail("unterminated template")
		return
	}
	if !hasSubst && !inType {
		l.emit(start, unquoteJS(string(l.src[start+1:end-1]), '`'), false)
	}
}

func (l *lexer) regex() {
	inClass := false
	for l.pos++; l.pos < len(l.src); l.pos++ {
		switch l.src[l.pos] {
		case '\\':
			l.pos++
		case '\n', '\r':
			l.fail("unterminated regex")
			return
		case '[':
			inClass = true
		case ']':
			inClass = false
		case '/':
			if !inClass {
				l.pos = identEnd(l.src, l.pos+1) // flags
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
	i = jsxNameEnd(src, i)
	if i == nameStart || !isIdentStart(src[nameStart]) {
		return false
	}
	name := src[nameStart:i]
	if i = skipTrivia(src, i); byteAt(src, i) == '<' { // type arguments: <List<string> ...>
		// Scan 512 bytes plus a per-file budget, so long inline types work
		// and unclosed '<' runs keep the whole scan linear.
		limit := min(i+512+l.typeArgBudget, len(src))
		end := skipBalanced(src[:limit], i, '<', '>', 0)
		l.typeArgBudget -= max(0, end-i-512)
		if src[end-1] != '>' {
			return false // not closed within the limit
		}
		i = end
	}
	if next := skipTrivia(src, i); !strings.ContainsRune(">/{", rune(byteAt(src, next))) && !isIdentStart(byteAt(src, next)) ||
		bytes.HasPrefix(src[next:], []byte("extends")) && byteAt(src, skipTrivia(src, next+7)) != '=' && next+7 < len(src) &&
			(src[next+7] <= ' ' || src[next+7] == '/' || uniSpace(src, next+7) > 0 || lineTerm(src, next+7) > 0) {
		return false // a generic arrow function such as <T,>(...) or <T extends U>(...)
	}
	if string(name) == "const" && isIdentStart(byteAt(src, skipTrivia(src, i))) {
		j := identEnd(src, skipTrivia(src, i)) // stops at escapes' end and Unicode spaces
		// TypeScript's own .tsx rule: <const T, / <const T = / <const T extends U
		// start a generic arrow, never a JSX tag.
		if j = skipTrivia(src, j); byteAt(src, j) == ',' || byteAt(src, j) == '=' ||
			hasWord(src, j, "extends") && strings.IndexByte("=>/", byteAt(src, skipTrivia(src, j+7))) < 0 {
			return false
		}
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
			l.pos = jsxNameEnd(src, l.pos)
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
				end := jsxNameEnd(src, i)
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

// jsxNameEnd returns the end of a JSX tag or attribute name starting at i,
// stopping at Unicode whitespace and line terminators.
func jsxNameEnd(src []byte, i int) int {
	for i < len(src) && isJSXNamePart(src[i]) && uniSpace(src, i) == 0 && lineTerm(src, i) == 0 {
		i++
	}
	return i
}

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
