package extract

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestHardcodedStringIsExtracted(t *testing.T) {
	literals := extractSource(t, "component.tsx", `const label = "Sign in";`, 8)
	requireOneLiteral(t, literals, "Sign in")
}

func TestTestAssertionStringIsExtracted(t *testing.T) {
	literals := extractSource(t, "login.spec.ts", `await expect(button).toHaveText("Sign in");`, 8)
	requireOneLiteral(t, literals, "Sign in")
}

func TestProperTranslationKeyCanBeExtractedButWillNotMatchTranslationValues(t *testing.T) {
	literals := extractSource(t, "component.tsx", `const label = t("login.button");`, 8)
	requireOneLiteral(t, literals, "login.button")
}

func TestShortStringIgnored(t *testing.T) {
	literals := extractSource(t, "short.ts", `const label = "OK";`, 8)
	if len(literals) != 0 {
		t.Fatalf("expected no literals, got %#v", literals)
	}
}

func TestDynamicTemplateSkipped(t *testing.T) {
	literals := extractSource(t, "template.tsx", "const label = `Sign in ${name}`;", 8)
	if len(literals) != 0 {
		t.Fatalf("expected no literals, got %#v", literals)
	}
}

func TestStaticTemplateExtracted(t *testing.T) {
	literals := extractSource(t, "template.tsx", "const label = `Sign in`;", 8)
	requireOneLiteral(t, literals, "Sign in")
}

func TestCaseVariantExtractedWithNormalizedValue(t *testing.T) {
	literals := extractSource(t, "case.tsx", `const label = "SIGN IN";`, 8)
	requireOneLiteral(t, literals, "SIGN IN")
	if literals[0].NormalizedLiteral != "sign in" {
		t.Fatalf("NormalizedLiteral = %q, want sign in", literals[0].NormalizedLiteral)
	}
}

func TestImportPathIgnored(t *testing.T) {
	literals := extractSource(t, "import_path.ts", `import thing from "Sign in";`, 8)
	if len(literals) != 0 {
		t.Fatalf("expected no literals, got %#v", literals)
	}
}

func TestRequirePathIgnored(t *testing.T) {
	literals := extractSource(t, "require_path.js", `const thing = require("Sign in");`, 8)
	if len(literals) != 0 {
		t.Fatalf("expected no literals, got %#v", literals)
	}
}

func TestObjectKeyIgnored(t *testing.T) {
	literals := extractSource(t, "object_key.ts", `const labels = {"Sign in": true};`, 8)
	if len(literals) != 0 {
		t.Fatalf("expected no literals, got %#v", literals)
	}
}

func TestTypeLiteralKeyIgnored(t *testing.T) {
	literals := extractSource(t, "type_literal.ts", `type Labels = {"Sign in": string};`, 8)
	if len(literals) != 0 {
		t.Fatalf("expected no literals, got %#v", literals)
	}
}

func TestJSXTextExtracted(t *testing.T) {
	literals := extractSource(t, "component.tsx", `export function View() { return <button>Sign in</button>; }`, 8)
	requireOneLiteral(t, literals, "Sign in")
}

func TestJSXTextWhitespaceCollapsed(t *testing.T) {
	literals := extractSource(t, "component.tsx", "export function View() { return <p>Hello\n  world</p>; }", 8)
	requireOneLiteral(t, literals, "Hello world")
}

func TestJSXVisibleAttributeExtracted(t *testing.T) {
	literals := extractSource(t, "component.tsx", `export function View() { return <input placeholder="Sign in" />; }`, 8)
	requireOneLiteral(t, literals, "Sign in")
}

func TestJSXNonVisibleAttributeIgnored(t *testing.T) {
	literals := extractSource(t, "component.tsx", `export function View() { return <input data-testid="Sign in" />; }`, 8)
	if len(literals) != 0 {
		t.Fatalf("expected no literals, got %#v", literals)
	}
}

func TestJSXNonVisibleExpressionAttributeIgnored(t *testing.T) {
	literals := extractSource(t, "component.tsx", `export function View() { return <input data-testid={"Sign in"} />; }`, 8)
	if len(literals) != 0 {
		t.Fatalf("expected no literals, got %#v", literals)
	}
}

func extractSource(t *testing.T, name string, source string, minLength int) []Literal {
	t.Helper()
	literals, err := Bytes(name, []byte(source), minLength)
	if err != nil {
		t.Fatal(err)
	}
	return literals
}

func requireOneLiteral(t *testing.T, literals []Literal, value string) {
	t.Helper()
	if len(literals) != 1 {
		t.Fatalf("expected one literal, got %#v", literals)
	}
	if literals[0].Literal != value {
		t.Fatalf("Literal = %q, want %q", literals[0].Literal, value)
	}
}

func TestJavaScriptEscapesDecodeLikeJavaScript(t *testing.T) {
	for _, tt := range []struct {
		source string
		want   string
	}{
		{`const a = "Don\'t have an account?";`, "Don't have an account?"},
		{`const a = 'Say \"hello\" to everyone';`, `Say "hello" to everyone`},
		{"const a = `Use the \\` backtick key`;", "Use the ` backtick key"},
		{"const a = 'Line one \\\ncontinued here';", "Line one continued here"},
		{`const a = '\u{1F600} smiling face here';`, "\U0001F600 smiling face here"},
		{`const a = '😀 smiling face here';`, "\U0001F600 smiling face here"},
		{`const a = 'café au lait \x41BC';`, "café au lait ABC"},
		{`const a = 'Use \- dashes \d freely';`, "Use - dashes d freely"},
	} {
		literals := extractSource(t, "escapes.ts", tt.source, 1)
		requireOneLiteral(t, literals, tt.want)
	}
}

func TestUnquoteJSKeepsMalformedEscapesVerbatim(t *testing.T) {
	if got := unquoteJS(`Ab \x4 and \u12 and \u{} kept`, '\''); got != `Ab \x4 and \u12 and \u{} kept` {
		t.Fatalf("unquoteJS() = %q", got)
	}
}

func TestModuleTypeScriptExtensionsUseTypeScriptGrammar(t *testing.T) {
	for _, path := range []string{"module.mts", "common.cts"} {
		literals := extractSource(t, path, `const label: string = "Sign in now";`, 8)
		requireOneLiteral(t, literals, "Sign in now")
	}
}

func TestRawKeepsWhitespaceForStringsButNotJSXText(t *testing.T) {
	literals := extractSource(t, "raw.tsx", "const a = \"  Sign in  \";\nconst b = <p>\n  Sign   in\n</p>;", 1)
	if len(literals) != 2 {
		t.Fatalf("expected 2 literals, got %#v", literals)
	}
	if literals[0].Raw != "  Sign in  " || literals[0].Literal != "Sign in" {
		t.Fatalf("string literal = %#v", literals[0])
	}
	if literals[1].Raw != "Sign in" {
		t.Fatalf("JSX text Raw = %q, want collapsed", literals[1].Raw)
	}
}

func TestBracedUnicodeEscapesAllowLeadingZeros(t *testing.T) {
	for _, tt := range []struct{ in, want string }{
		{`Sign in \u{00000041}`, "Sign in A"},
		{`max \u{0010FFFF}`, "max \U0010FFFF"},
		{`too big \u{110000} kept`, `too big \u{110000} kept`},
		{`overflow \u{FFFFFFFFFFFF} kept`, `overflow \u{FFFFFFFFFFFF} kept`},
		{`unterminated \u{0041 kept`, `unterminated \u{0041 kept`},
	} {
		if got := unquoteJS(tt.in, '"'); got != tt.want {
			t.Fatalf("unquoteJS(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// TestMalformedBracedEscapesScanLinearly guards against a DoS: a string full
// of "\u{" used to make every escape search the whole rest of the file for
// "}", which is quadratic in file size.
func TestMalformedBracedEscapesScanLinearly(t *testing.T) {
	src := []byte("x = \"" + strings.Repeat(`\u{`, 200000) + "\"\n")
	start := time.Now()
	BytesFiltered("dos.ts", src, 1, func(string) bool { return false })
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("scan of %d bytes took %v; want linear time", len(src), elapsed)
	}
}

// TestScanIsLinear feeds inputs that make naive lookahead quadratic.
func TestScanIsLinear(t *testing.T) {
	cases := map[string]string{
		"line comments":         "x\n" + strings.Repeat("// comment\n", 200000),
		"blank lines":           "x" + strings.Repeat("\n", 1000000),
		"open tags":             strings.Repeat("a = <b<c ", 50000),
		"decorators":            strings.Repeat("@d(\n", 50000),
		"brackets":              strings.Repeat("([{", 300) + strings.Repeat("x", 100000),
		"ternary colons":        strings.Repeat("?(x):a extends b?(x):", 5000),
		"nested ternary colons": strings.Repeat("c?(x):(", 1500) + strings.Repeat(")", 1500),
	}
	for _, path := range []string{"linear.tsx", "linear.ts"} {
		for name, src := range cases {
			start := time.Now()
			BytesFiltered(path, []byte(src), 1, func(string) bool { return false })
			if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
				t.Errorf("%s (%s): scan took %v; want linear time", name, path, elapsed)
			}
		}
	}
}

// FuzzBytes checks that arbitrary input never panics and every literal points
// inside the file.
func FuzzBytes(f *testing.F) {
	for _, seed := range []string{
		`const a = <p>Terms and conditions &amp; privacy</p>;`,
		`const a = <List<string> title="Hi there">{x}</List>;`,
		"const a = `x ${`inner ${'deep'}`} y`; const b = /re[/]x/g;",
		`@Component({ selector: "x" }) export class A { m(): Promise<{ a: "b" }> { return "c" } }`,
		`type T = { a: "x" } | Extract<U, { kind: "y" }>; enum E { A = "z", "B" }`,
		"const { 'k': v } = o; import x, { y } from \"z\"; export * from 'w'",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, source string) {
		for _, path := range []string{"fuzz.tsx", "fuzz.ts"} {
			literals, _ := Bytes(path, []byte(source), 1)
			lines := strings.Count(source, "\n") + 1
			for _, literal := range literals {
				if literal.Line < 1 || literal.Line > lines || literal.Column < 1 {
					t.Fatalf("%s: literal %#v outside the file", path, literal)
				}
			}
		}
	})
}

// Statement boundaries the scanner must get right, or a later literal is
// silently lost or the file fails to scan.
func TestStatementBoundaries(t *testing.T) {
	for _, tc := range []struct{ name, path, source, want string }{
		{"regex after if condition", "a.ts", `if (enabled) /}/.test(value); const label = "Sign in now";`, "Sign in now"},
		{"regex after while condition", "a.ts", "while (x) /}/.exec(y)\nconst label = \"Sign in now\";", "Sign in now"},
		{"generic constraint after newline", "a.tsx", "const f = <T extends\n Object>(x: T) => x; const label = \"Sign in now\";", "Sign in now"},
		{"generic constraint after tab", "a.tsx", "const f = <T extends\tObject>(x: T) => x; const label = \"Sign in now\";", "Sign in now"},
		{"JSX attribute named extends", "a.tsx", `const a = <Foo extends={1} title="Sign in now" />;`, "Sign in now"},
		{"bracket after side-effect import", "a.js", "import './setup'\n['Sign in now'].forEach(render)", "Sign in now"},
		{"paren after import from", "a.js", "import x from './setup'\n('Sign in now').trim()", "Sign in now"},
		{"bracket after export from", "a.js", "export { a } from './a'\n['Sign in now'].forEach(render)", "Sign in now"},
		{"multi-line import", "a.ts", "import {\n  a,\n} from './Sign in later'\nconst label = 'Sign in now'", "Sign in now"},
		{"import attributes on next line", "a.ts", "import data from './Sign in later.json'\n  with { type: 'json' }\nconst label = 'Sign in now'", "Sign in now"},
		{"regex after debugger", "a.js", "debugger\n/}/.test(value); const label = \"Sign in now\";", "Sign in now"},
		{"regex after break", "a.js", "for (;;) { break\n/}/.test(value) }\nconst label = \"Sign in now\";", "Sign in now"},
		{"regex after continue", "a.js", "for (;;) { continue\n/}/.test(value) }\nconst label = \"Sign in now\";", "Sign in now"},
		{"regex after for await header", "a.js", "async function f(){ for await (const x of xs) /}/.test(x); const label = \"Sign in now\"; }", "Sign in now"},
		{"as called as a function", "a.ts", `const as = (x) => x; as({ label: "Sign in now" });`, "Sign in now"},
		{"satisfies called as a function", "a.ts", `const satisfies = (x) => x; satisfies({ label: "Sign in now" });`, "Sign in now"},
		{"as call on next line", "a.ts", "const y = x\nas({ label: \"Sign in now\" });", "Sign in now"},
		{"regex after void", "a.js", `void /}/.test(value); const label = "Sign in now";`, "Sign in now"},
		{"JSX after void", "a.jsx", `void <p>Sign in now</p>;`, "Sign in now"},
		{"void type ends type alias", "a.ts", "type A = B extends C ? D :\n  void\n\nconst label = \"Sign in now\"", "Sign in now"},
		{"NBSP after return", "a.tsx", "function View() { return\u00a0<p>Sign in now</p>; }", "Sign in now"},
		{"NBSP after const", "a.ts", "const\u00a0label = \"Sign in now\";", "Sign in now"},
		{"comparison with spaces", "a.ts", "if (a < b) { x > (y) }\nconst label = \"Sign in now\";", "Sign in now"},
		{"division after function in parens", "a.js", `const n = (function(){} / 2); const label = "Sign in now";`, "Sign in now"},
		{"division after function in brackets", "a.js", `const n = [function(){} / 2]; const label = "Sign in now";`, "Sign in now"},
		{"division after object method", "a.js", `const n = ({ m() {} }.m / 2); const label = "Sign in now";`, "Sign in now"},
		{"TSX generic arrow constraint", "a.tsx", `const f = <T extends { label: "Sign in later" }>(x: T) => x; const label = "Sign in now";`, "Sign in now"},
		{"TSX generic arrow default", "a.tsx", `const f = <T = { label: "Sign in later" },>(x: T) => x; const label = "Sign in now";`, "Sign in now"},
		{"JS comparison before paren", "a.js", `const cmp = left<({ label: "Sign in now" });`, "Sign in now"},
		{"TS comparison before paren", "a.ts", `const cmp = left<({ label: "Sign in now" });`, "Sign in now"},
		{"TS function type argument", "a.ts", `const x = f<(a: { label: "Sign in later" }) => void>(); const label = "Sign in now";`, "Sign in now"},
		{"of as a variable", "a.js", `const of = 4; const n = of / 2; const label = "Sign in now";`, "Sign in now"},
		{"regex after for-of", "a.js", `for (const [a] of /a/.exec(s)) {} const label = "Sign in now";`, "Sign in now"},
		{"hashbang line", "a.js", "#!/usr/bin/env node\n/}/.test(value); const label = \"Sign in now\";", "Sign in now"},
		{"hashbang after BOM", "a.js", "\uFEFF#!/usr/bin/env node\n/}/.test(value); const label = \"Sign in now\";", "Sign in now"},
		{"object key after greater-than", "a.js", `const x = a > { "Sign in later": true }; const label = "Sign in now";`, "Sign in now"},
		{"object key after shift", "a.js", `const x = a >> { "Sign in later": 1 }.v; const label = "Sign in now";`, "Sign in now"},
		{"class heritage call with type args", "a.ts", "class A extends B(\"x\")<{ a: string }> {}\nconst REQUIRED = [\"Sign in now\"];", "Sign in now"},
		{"keyof as a variable", "a.ts", `const keyof = 4; const n = keyof / 2; const label = "Sign in now";`, "Sign in now"},
		{"keyof in type alias", "a.ts", `type K = keyof { "Sign in later": 1 }; const label = "Sign in now";`, "Sign in now"},
		{"division after function class field", "a.ts", `class A { x = function(){} / 2; y = "Sign in now"; }`, "Sign in now"},
		{"method after function class field", "a.ts", "class A {\n  x = () => {}\n  m() { return /}/.test(s) }\n  y = \"Sign in now\"\n}", "Sign in now"},
		{"methods on one line", "a.ts", `class A { m() {} n() { return /}/.test(s) } y = "Sign in now" }`, "Sign in now"},
		{"generic require call", "a.ts", `const dep = require<unknown>("Sign in later"); const label = "Sign in now";`, "Sign in now"},
		{"prefix increment after export", "a.js", "export const first = 1\n++counter && render(\"Sign in now\");", "Sign in now"},
		{"prefix decrement after export", "a.js", "export const first = 1\n--counter && render(\"Sign in now\");", "Sign in now"},
		{"division after returned function", "a.js", `function f(){ return function(){} / 2; } const label = "Sign in now";`, "Sign in now"},
		{"division after function operand", "a.js", "x = a || function(){} / 2\nconst label = \"Sign in now\";", "Sign in now"},
		{"division after returned class", "a.js", `function f(){ return class {} / 2; } const label = "Sign in now";`, "Sign in now"},
		{"division after returned named class", "a.ts", `function f(){ return class A extends B {} / 2; } const label = "Sign in now";`, "Sign in now"},
		{"regex after class declaration", "a.js", "class A {}\n/}/.test(s); const label = \"Sign in now\";", "Sign in now"},
		{"regex after export class", "a.js", "export class A {}\n/}/.test(s); const label = \"Sign in now\";", "Sign in now"},
		{"regex after export default class", "a.js", "export default class {}\n/}/.test(s); const label = \"Sign in now\";", "Sign in now"},
		{"division after returned async function", "a.js", `function f(){ return async function(){} / 2; } const label = "Sign in now";`, "Sign in now"},
		{"regex after async function declaration", "a.js", "async function f(){}\n/}/.test(s); const label = \"Sign in now\";", "Sign in now"},
		{"regex after export async function", "a.js", "export async function f() {}\n/}/.test(value); const label = \"Sign in now\";", "Sign in now"},
		{"regex after export default async function", "a.js", "export default async function () {}\n/}/.test(value); const label = \"Sign in now\";", "Sign in now"},
		{"regex after export with comment", "a.js", "export /* c */ function f() {}\n/}/.test(value); const label = \"Sign in now\";", "Sign in now"},
		{"function class field brace on next line", "a.ts", "class A { x = function()\n{} / 2; y = \"Sign in now\"; }", "Sign in now"},
		{"regex after export function", "a.js", "export function f(){}\n/}/.test(s); const label = \"Sign in now\";", "Sign in now"},
		{"regex after export default function", "a.js", "export default function(){}\n/}/.test(s); const label = \"Sign in now\";", "Sign in now"},
		{"type args after computed callee", "a.ts", `const x = foo["bar"]<{label: "Sign in later"}>(); const label = "Sign in now";`, "Sign in now"},
		{"type args after parenthesized callee", "a.ts", `const x = (foo)<{label: "Sign in later"}>(); const label = "Sign in now";`, "Sign in now"},
		{"comparison after paren", "a.ts", `const x = (a) < b; const label = "Sign in now";`, "Sign in now"},
		{"left shift before template", "a.js", "const mask = 1 << (`Sign in now`.length);", "Sign in now"},
		{"left shift before object", "a.ts", `const m = 1 << {label: "Sign in now"}.label.length;`, "Sign in now"},
		{"left shift assign", "a.js", `m <<= /}/.test(s) ? 1 : 2; const label = "Sign in now";`, "Sign in now"},
		{"function declaration after return line break", "a.js", "function f(){ return\nfunction g(){}\n/}/.test(value); } const label = \"Sign in now\";", "Sign in now"},
		{"type args with semicolon members", "a.ts", `const r = getFactory()["build"]<{ label: "Sign in later"; count: number }>(); const label = "Sign in now";`, "Sign in now"},
		{"U+2028 after return", "a.tsx", "function View() { return\u2028<p>Sign in now</p>; }", "Sign in now"},
		{"U+2029 after identifier", "a.ts", "const a = b\u2029const label = \"Sign in now\"", "Sign in now"},
		{"type as a JS identifier", "a.js", "const type = () => {}; type\nrender({label: \"Sign in now\"});", "Sign in now"},
		{"type then name on next line in TS", "a.ts", "type\nrender({label: \"Sign in now\"});", "Sign in now"},
		{"function after return and comment", "a.js", "function f(){ return /* note */\nfunction g(){}\n/}/.test(value); } const label = \"Sign in now\";", "Sign in now"},
		{"regex after with header", "a.js", `with (scope) /}/.test(value); const label = "Sign in now";`, "Sign in now"},
		{"class declaration after return line break", "a.js", "function f(){ return\nclass A {}\n/}/.test(value); } const label = \"Sign in now\";", "Sign in now"},
		{"function body in class heritage", "a.js", `export class A extends function() { alert("Sign in now"); } {}`, "Sign in now"},
		{"exported class body after function heritage", "a.js", `export class A extends function() {} { x = "Sign in later" } const label = "Sign in now";`, "Sign in now"},
		{"class superclass keeps export filter", "a.js", `export class A extends class {} { x = "Sign in later"; } const label = "Sign in now";`, "Sign in now"},
		{"class superclass method runs", "a.js", `class A extends class { m() { return "Sign in now" } } {}`, "Sign in now"},
		{"TS comparison before template", "a.ts", "const left = 1; const n = left<`Sign in now`.length;", "Sign in now"},
		{"TS template literal type argument", "a.ts", "const x = f<`Sign in later`>(); const label = \"Sign in now\";", "Sign in now"},
		{"nested class superclasses keep export filter", "a.js", `export class A extends class extends class {} {} { x = "Sign in later"; } const label = "Sign in now";`, "Sign in now"},
		{"optional generic require call", "a.ts", `const dep = require?.<unknown>("Sign in later"); const label = "Sign in now";`, "Sign in now"},
		{"async function declaration after return line break", "a.js", "function f(){ return\nasync function g(){}\n/}/.test(value); } const label = \"Sign in now\";", "Sign in now"},
		{"division after instantiation expression", "a.ts", `const n = foo<string> / 2; const label = "Sign in now";`, "Sign in now"},
		{"function declaration after return async line break", "a.js", "function f(){ return async\nfunction g(){}\n/}/.test(value); } const label = \"Sign in now\";", "Sign in now"},
		{"type args after computed callee and comment", "a.ts", `const x = foo["bar"] /* comment */ <{label: "Sign in later"}>(); const label = "Sign in now";`, "Sign in now"},
		{"block after return line break", "a.js", "function f(){ return\n{}\n/}/.test(x); } const label = \"Sign in now\";", "Sign in now"},
		{"type args before tagged template", "a.ts", "const t = (tag)<{tag: \"Sign in later\"}>`hello`; const label = \"Sign in now\";", "Sign in now"},
		{"optional parameter with comment before colon", "a.ts", `function f(value? /* optional */ : { label: "Sign in later" }) {} const label = "Sign in now";`, "Sign in now"},
		{"optional class field with space before colon", "a.ts", `class A { x? : { label: "Sign in later" } } const label = "Sign in now";`, "Sign in now"},
		{"ternary still works", "a.ts", `const x = a ? { label: "Sign in now" } : null;`, "Sign in now"},
		{"standalone instantiation after paren callee", "a.ts", `const factory = (foo)<{ label: "Sign in later" }>; const label = "Sign in now";`, "Sign in now"},
		{"comparison with comment before template", "a.ts", "const a = 1; const n = a</*comment*/`Sign in now`.length;", "Sign in now"},
		{"declare type alias", "a.ts", `declare type T = { label: "Sign in later" }; const label = "Sign in now";`, "Sign in now"},
		{"const type parameter in tsx", "a.tsx", `const f = <const T,>(x: T) => x; const label = "Sign in now";`, "Sign in now"},
		{"constrained const type parameter in tsx", "a.tsx", `const f = <const T extends string>(x: T) => x; const label = "Sign in now";`, "Sign in now"},
		{"defaulted const type parameter in tsx", "a.tsx", `const f = <const T = string,>(x: T) => x; const label = "Sign in now";`, "Sign in now"},
		{"object default const type parameter in tsx", "a.tsx", `const f = <const T = {label: string},>(x: T) => x; const label = "Sign in now";`, "Sign in now"},
		{"object default const type parameter without comma in tsx", "a.tsx", `const f = <const T = {label: string}>(x: T) => x; const label = "Sign in now";`, "Sign in now"},
		{"union default const type parameter in tsx", "a.tsx", `const f = <const T = "x" | "y",>(x: T) => x; const label = "Sign in now";`, "Sign in now"},
		{"quoted default const type parameter in tsx", "a.tsx", `const f = <const T = "x",>(x: T) => x; const label = "Sign in now";`, "Sign in now"},
		{"quoted default const type parameter without comma in tsx", "a.tsx", `const f = <const T = 'x'>(x: T) => x; const label = "Sign in now";`, "Sign in now"},
		{"instantiation expression at EOF", "a.ts", "const label = \"Sign in now\"; const factory = (foo)<{label: \"Sign in later\"}>", "Sign in now"},
		{"instantiation expression before line break", "a.ts", "const factory = (foo)<{label: \"Sign in later\"}>\nconst label = \"Sign in now\"", "Sign in now"},
		{"spaced class type parameters", "a.ts", `class C <T = { label: "Sign in later" }> {} const label = "Sign in now";`, "Sign in now"},
		{"spaced interface type parameters", "a.ts", `interface I <T = { label: "Sign in later" }> {} const label = "Sign in now";`, "Sign in now"},
		{"spaced heritage type arguments", "a.ts", `class C extends B <{ label: "Sign in later" }> {} const label = "Sign in now";`, "Sign in now"},
		{"logical and after as", "a.ts", "const x = true; const label = x as boolean && `Sign in now`;", "Sign in now"},
		{"logical or after satisfies", "a.ts", "const x = true; const label = x satisfies boolean || `Sign in now`;", "Sign in now"},
		{"quoted method type parameters", "a.ts", `class C { "foo"<T = {label: "Sign in later"}>() {} } const label = "Sign in now";`, "Sign in now"},
		{"computed method type parameters", "a.ts", `class C { ["foo"]<T = {label: "Sign in later"}>() {} } const label = "Sign in now";`, "Sign in now"},
		{"jsx attribute name before nbsp", "a.tsx", "const e = <input title\u00a0= \"Sign in now\" />;", "Sign in now"},
		{"jsx tag name before nbsp", "a.tsx", "const e = <div\u00a0>Sign in now</div>;", "Sign in now"},
		{"chained as assertion", "a.ts", `const o = value as unknown as { label: "Sign in later" }; const label = "Sign in now";`, "Sign in now"},
		{"chained satisfies assertion", "a.ts", `const o = value as unknown satisfies { label: "Sign in later" }; const label = "Sign in now";`, "Sign in now"},
		{"quoted object method type parameters", "a.ts", `const o = { "foo"<T = {label: "Sign in later"}>() {} }; const label = "Sign in now";`, "Sign in now"},
		{"computed object method type parameters", "a.ts", `const o = { ["foo"]<T = {label: "Sign in later"}>() {} }; const label = "Sign in now";`, "Sign in now"},
		{"generic arrow with nbsp after extends in tsx", "a.tsx", "const f = <T extends\u00a0string>(x: T) => x; const label = \"Sign in now\";", "Sign in now"},
		{"const generic arrow with nbsp after extends in tsx", "a.tsx", "const f = <const T extends\u00a0string>(x: T) => x; const label = \"Sign in now\";", "Sign in now"},
		{"comparison before tagged template", "a.ts", "const n = a<tag`Sign in now`;", "Sign in now"},
		{"escaped type alias name", "a.ts", `type \u{54} = { label: "Sign in later" }; const label = "Sign in now";`, "Sign in now"},
		{"escaped const name", "a.ts", `const \u0061 = { "Sign in later": 1 }; const label = "Sign in now";`, "Sign in now"},
		{"type args with quoted semicolon", "a.ts", `foo<";" | {label: "Sign in later"}>(); const label = "Sign in now";`, "Sign in now"},
		{"type args with quoted and-and", "a.ts", `foo<"&&" | {label: "Sign in later"}>(); const label = "Sign in now";`, "Sign in now"},
		{"object type in template literal type substitution", "a.ts", "type X = `${{label: \"Sign in later\"} extends object ? \"yes\" : \"no\"}`; const label = \"Sign in now\";", "Sign in now"},
		{"function named as", "a.ts", `function as(x = {label: "Sign in now"}) { return x; }`, "Sign in now"},
		{"function named satisfies", "a.ts", `function satisfies(x = {label: "Sign in now"}) { return x; }`, "Sign in now"},
		{"runtime template substitution object", "a.ts", "const t = `${ {a: 1}.a }`; const label = \"Sign in now\";", "Sign in now"},
		{"static method named as", "a.ts", `class C { static as(x = {label: "Sign in now"}) { return x; } }`, "Sign in now"},
		{"getter named satisfies in object", "a.ts", `const o = { get satisfies() { return {label: "Sign in now"}.label; } };`, "Sign in now"},
		{"as assertion in class field", "a.ts", `class C { x = y as { label: "Sign in later" }; } const label = "Sign in now";`, "Sign in now"},
		{"html close comment at file start", "a.js", "--> don't scan this comment\nconst label = \"Sign in now\";", "Sign in now"},
		{"html close comment after line break", "a.js", "const a = 1;\n  --> don't scan this\nconst label = \"Sign in now\";", "Sign in now"},
		{"decrement then greater-than stays code", "a.js", "let x = 2; while (x-->0) {} const label = \"Sign in now\";", "Sign in now"},
		{"html comment in script", "a.js", "<!-- don't scan this comment\nconst label = \"Sign in now\";", "Sign in now"},
		{"generic async object method named as", "a.ts", `const o = { async as<T>(x = {label: "Sign in now"}) { return x; } };`, "Sign in now"},
		{"escaped interface name", "a.ts", `interface \u{49} { label: "Sign in later" } const label = "Sign in now";`, "Sign in now"},
		{"escaped enum name", "a.ts", `enum \u{45} { Label = "Sign in later" } const label = "Sign in now";`, "Sign in now"},
		{"regex flags stop at nbsp", "a.ts", "const r = /x/\u00a0satisfies { source: \"Sign in later\" | string }; const label = \"Sign in now\";", "Sign in now"},
		{"greater-than after as", "a.ts", "const n = 1 as number > tag`Sign in now`;", "Sign in now"},
		{"shift after as", "a.ts", "const n = 1 as number >> tag`Sign in now`;", "Sign in now"},
		{"number stops at nbsp", "a.ts", "const r = 1\u00a0satisfies { toFixed: \"Sign in later\" | Function }; const label = \"Sign in now\";", "Sign in now"},
		{"identifier named type before in", "a.ts", `const type = "label"; const result = type in {label: "Sign in now"};`, "Sign in now"},
		{"generic type alias", "a.ts", `type T<X> = { label: "Sign in later" }; const label = "Sign in now";`, "Sign in now"},
		{"less-than after as", "a.ts", "const n = 1 as number < tag`Sign in now`;", "Sign in now"},
		{"left shift after as", "a.ts", "const n = 1 as number << tag`Sign in now`;", "Sign in now"},
		{"generic annotation still a type", "a.ts", `let m: Map<string, { label: "Sign in later" }> = new Map(); const label = "Sign in now";`, "Sign in now"},
		{"generic assertion still a type", "a.ts", `const m = x as Array<{ label: "Sign in later" }>; const label = "Sign in now";`, "Sign in now"},
		{"keyword-named generic method in tsx", "a.tsx", `class C { delete<T>() { return "Sign in now"; } }`, "Sign in now"},
		{"keyword-named object method in tsx", "a.tsx", `const o = { new<T>() { return "Sign in now"; } };`, "Sign in now"},
		{"decimal in ternary", "a.js", `const result = flag ? .5 : {label: "Sign in now"}.label;`, "Sign in now"},
		{"decimal in ternary before template", "a.ts", "const result = flag ? .5 : `Sign in now`;", "Sign in now"},
		{"optional chaining still works", "a.ts", "const result = a?.b ? \"Sign in now\" : null;", "Sign in now"},
		{"class overload parameter type", "a.ts", `class C { f(x: "Sign in later"): void; f(x: string) {} } const label = "Sign in now";`, "Sign in now"},
		{"class overload return type", "a.ts", `class C { f(): "Sign in later"; f() { return 1; } } const label = "Sign in now";`, "Sign in now"},
		{"class overload object return type", "a.ts", `class C { f(): { a: "Sign in later" }; f() { return 1; } } const label = "Sign in now";`, "Sign in now"},
		{"class overload without semicolon", "a.ts", "class C {\n  f(x: \"Sign in later\"): void\n  f(x: string) {}\n}\nconst label = \"Sign in now\";", "Sign in now"},
		{"ambient constructor signature", "a.ts", `declare class D { constructor(x: "Sign in later"); } const label = "Sign in now";`, "Sign in now"},
		{"method with return type still emits", "a.ts", `class C { f(): string { return "Sign in now"; } }`, "Sign in now"},
		{"method with object return type still emits", "a.ts", `class C { f(): { a: string } { return { a: "Sign in now" }.a; } }`, "Sign in now"},
		{"instantiation before satisfies", "a.ts", `const f = foo <{label: "Sign in later"}> satisfies Function; const label = "Sign in now";`, "Sign in now"},
		{"instantiation before as", "a.ts", `const f = foo <{label: "Sign in later"}> as unknown; const label = "Sign in now";`, "Sign in now"},
		{"instantiation before or", "a.ts", `const f = foo <{label: "Sign in later"}> || bar; const label = "Sign in now";`, "Sign in now"},
		{"instantiation before ternary", "a.ts", `const f = foo <{label: "Sign in later"}> ? a : b; const label = "Sign in now";`, "Sign in now"},
		{"comparison chain stays code", "a.ts", `const r = a < b > c ? "Sign in now" : "x";`, "Sign in now"},
		{"generic anonymous generator in tsx", "a.tsx", `const f = function* <T>() { yield "Sign in now"; };`, "Sign in now"},
		{"generic anonymous function in tsx", "a.tsx", `const f = function <T>() { return "Sign in now"; };`, "Sign in now"},
		{"sloppy let identifier division", "a.js", `var let = 4; const n = let / 2; const label = "Sign in now";`, "Sign in now"},
		{"sloppy let identifier in", "a.js", `var let = "a"; const n = let in o; const label = "Sign in now";`, "Sign in now"},
		{"let array declaration", "a.js", `let [a] = xs; const label = "Sign in now";`, "Sign in now"},
		{"private name stops at nbsp", "a.ts", "class C { #x = 1; m() { return this.#x\u00a0satisfies { toFixed: \"Sign in later\" | Function }; } } const label = \"Sign in now\";", "Sign in now"},
		{"generic class overload constraint", "a.ts", `class C { f<T extends "Sign in later">(x: T): void; f(x: string) {} } const label = "Sign in now";`, "Sign in now"},
		{"generic class overload default", "a.ts", `class C { f<T = "Sign in later">(x: T): void; f(x: string) {} } const label = "Sign in now";`, "Sign in now"},
		{"generic method with body still emits", "a.ts", `class C { f<T>(x: T) { return "Sign in now"; } }`, "Sign in now"},
		{"negation regex on next line", "a.js", "foo()\n!/don't/.test(s); const label = \"Sign in now\";", "Sign in now"},
		{"negation regex on next line in ts", "a.ts", "foo()\n!/don't/.test(s); const label = \"Sign in now\";", "Sign in now"},
		{"bracket after import equals", "a.ts", "declare namespace N { const x: number; } import x = N.x\n[\"Sign in now\"].forEach(console.log);", "Sign in now"},
		{"paren after import equals", "a.ts", "declare namespace N { const x: number; } import x = N.x\n(\"Sign in now\").trim();", "Sign in now"},
		{"paren after import equals require", "a.ts", "import x = require(\"./Sign in later\")\n(\"Sign in now\").trim();", "Sign in now"},
		{"import from on next line", "a.ts", "import value\nfrom \"Sign in later\";\nconst label = \"Sign in now\";", "Sign in now"},
		{"namespace import from on next line", "a.ts", "import * as ns\nfrom \"Sign in later\";\nconst label = \"Sign in now\";", "Sign in now"},
		{"named import from on next line", "a.ts", "import a, { b }\nfrom \"Sign in later\";\nconst label = \"Sign in now\";", "Sign in now"},
		{"export braces from on next line", "a.ts", "export { a }\nfrom \"Sign in later\";\nconst label = \"Sign in now\";", "Sign in now"},
		{"export star as from on next line", "a.ts", "export * as ns\nfrom \"Sign in later\";\nconst label = \"Sign in now\";", "Sign in now"},
		{"const generic with NBSP", "a.tsx", "const f = <const T\u00a0extends string>(x: T) => \"Sign in now\";", "Sign in now"},
		{"prefix increment regex on next line", "a.js", "foo()\n++/don't/.lastIndex;\nconst label = \"Sign in now\";", "Sign in now"},
		{"prefix decrement regex on next line", "a.ts", "foo()\n--/don't/.lastIndex;\nconst label = \"Sign in now\";", "Sign in now"},
		{"postfix increment then division", "a.js", "let n = a++ / 2; const label = \"Sign in now\";", "Sign in now"},
		{"generic call still closes", "a.ts", `const x = f<{ k: "Sign in later" }>({ "Sign in later": 1 }); const label = "Sign in now";`, "Sign in now"},
		{"object after bitwise or", "a.js", `const x = a | { label: "Sign in now" }.label.length;`, "Sign in now"},
		{"object after bitwise and", "a.ts", `const x = a & { label: "Sign in now" }.label.length;`, "Sign in now"},
		{"union type in alias", "a.ts", `type A = B | { label: "Sign in later" }; const label = "Sign in now";`, "Sign in now"},
		{"intersection in annotation", "a.ts", `let a: B & { label: "Sign in later" } = x; const label = "Sign in now";`, "Sign in now"},
		{"type alias after call", "a.ts", "f(() => {})\ntype A =\n  | { tag: \"Sign in later\" }\n  | { tag: \"Sign up later\" }\nconst label = \"Sign in now\"", "Sign in now"},
		{"leading union in alias", "a.ts", "type A =\n  | { label: \"Sign in later\" }\n  | B\nconst label = \"Sign in now\"", "Sign in now"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireOneLiteral(t, extractSource(t, tc.path, tc.source, 8), tc.want)
		})
	}
}

func requireNoLiterals(t *testing.T, literals []Literal) {
	t.Helper()
	if len(literals) != 0 {
		t.Fatalf("expected no literals, got %#v", literals)
	}
}

func TestAngleBracketTypeAssertion(t *testing.T) {
	for _, tc := range []struct {
		name, source, want string
	}{
		{"type literal assertion", `const a = <{label: "Sign in now"}>value;`, ""},
		{"asserted object key", `const a = <Foo>{"Sign in now": true};`, ""},
		{"nested generic assertion", `const a = <Array<{label: "Sign in now"}>>value;`, ""},
		{"chained assertions", `const a = <Foo><Bar>{"Sign in now": true};`, ""},
		{"asserted object value", `const a = <Foo>{label: "Sign in now"};`, "Sign in now"},
		{"parenthesized asserted object value", `const a = <Foo>({label: "Sign in now"});`, "Sign in now"},
		{"generic arrow in ts", `const f = <T>(x: T) => { const label = "Sign in now"; };`, "Sign in now"},
		{"generic return type", `function f(): Promise<string> { return "Sign in now"; }`, "Sign in now"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			literals := extractSource(t, "a.ts", tc.source, 8)
			if tc.want == "" {
				requireNoLiterals(t, literals)
			} else {
				requireOneLiteral(t, literals, tc.want)
			}
		})
	}
}

func TestStatementLabelVsTypeAnnotation(t *testing.T) {
	for _, tc := range []struct {
		name, source, want string
	}{
		{"labeled block", `outer: { const label = "Sign in now"; }`, "Sign in now"},
		{"labeled block after ASI", "const x = 1\nouter: { const label = \"Sign in now\"; }", "Sign in now"},
		{"nested labels", `outer: inner: { const label = "Sign in now"; }`, "Sign in now"},
		{"labeled block after if", `if (ok) outer: { const label = "Sign in now"; }`, "Sign in now"},
		{"parameter type annotation", `function f(a: { x: "Sign in now" }) {}`, ""},
		{"variable type annotation", `let a: { x: "Sign in now" };`, ""},
		{"multi-declarator type annotation", `let a = 1, b: { x: "Sign in now" } = v;`, ""},
		{"class field type annotation", `class C { x: { y: "Sign in now" }; }`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			literals := extractSource(t, "a.ts", tc.source, 8)
			if tc.want == "" {
				requireNoLiterals(t, literals)
			} else {
				requireOneLiteral(t, literals, tc.want)
			}
		})
	}
}

func TestExportFilterAfterFunctionExpressionBody(t *testing.T) {
	for _, tc := range []struct {
		name, source, want string
	}{
		{"arrow declarator followed by sibling", `export const first = () => {}, label = "Sign in now";`, ""},
		{"escaped export name", `export const \u{61} = "Sign in now";`, ""},
		{"instanceof on next line", "const obj = {}; export const result = obj\n instanceof Object ? \"Sign in now\" : \"other\";", ""},
		{"uninitialized export before array line", "export let value: unknown\n[\"Sign in now\"].forEach(render);", "Sign in now"},
		{"uninitialized export before paren line", "export let value: unknown\n(\"Sign in now\");", "Sign in now"},
		{"bare export before array line", "export let value\n[\"Sign in now\"].forEach(console.log);", "Sign in now"},
		{"second bare declarator before paren line", "export let a = 1, value\n(\"Sign in now\");", "Sign in now"},
		{"bare declarator then initializer on next line", "export let value\n  = \"Sign in now\";", ""},
		{"instantiation initializer then statement", "export const x = Array<string>\nconst label = \"Sign in now\";", "Sign in now"},
		{"local export clause then array line", "const x = 1; export { x }\n[\"Sign in now\"].forEach(console.log);", "Sign in now"},
		{"export clause with from", "export { x } from \"./Sign in now\";\n", ""},
		{"strict inequality on next line", "const foo = 1, bar = 2; export const x = foo\n !== bar ? \"Sign in now\" : \"other\";", ""},
		{"inequality on next line", "export const x = foo\n != bar ? \"Sign in now\" : \"other\";", ""},
		{"prefix not on next line starts a statement", "export const x = foo\n!\"Sign in now\".length;", "Sign in now"},
		{"in on next line", "export const result = \"a\"\n in obj ? \"Sign in now\" : \"other\";", ""},
		{"function expression followed by sibling", `export const first = function() {}, label = "Sign in now";`, ""},
		{"class expression followed by sibling", `export const first = class {}, label = "Sign in now";`, ""},
		{"multiline comma continuation", "export const first = () => {}\n, label = \"Sign in now\";", ""},
		{"export function ends on newline", "export function f() {}\nconst label = \"Sign in now\";", "Sign in now"},
		{"export function ends on same line", `export function f() {} const label = "Sign in now";`, "Sign in now"},
		{"export arrow ends on newline", "export const first = () => {}\nconst label = \"Sign in now\";", "Sign in now"},
		{"string inside exported arrow body", `export const first = () => { return "Sign in now"; }, label = "Filtered out";`, "Sign in now"},
		{"export class ends on same line", `export class C {} const label = "Sign in now";`, "Sign in now"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			literals := extractSource(t, "a.ts", tc.source, 8)
			if tc.want == "" {
				requireNoLiterals(t, literals)
			} else {
				requireOneLiteral(t, literals, tc.want)
			}
		})
	}
}

func TestJSXTypeArgumentFunctionArrow(t *testing.T) {
	for _, tc := range []struct {
		name, source, want string
	}{
		{"function type arg with children", `const x = <List<() => void>>Sign in now</List>;`, "Sign in now"},
		{"function type arg with attribute", `const x = <List<(x: string) => string> title="Sign in now" />;`, "Sign in now"},
		{"nested generic with function type arg", `const x = <List<Map<string, () => Promise<number>>>>Sign in now</List>;`, "Sign in now"},
		{"simple type arg", `const x = <List<string> title="Sign in now" />;`, "Sign in now"},
		{"generic arrow in tsx", `const f = <T,>(x: T) => { return "Sign in now"; };`, "Sign in now"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireOneLiteral(t, extractSource(t, "a.tsx", tc.source, 8), tc.want)
		})
	}
}

func TestBlockCommentNewlineASI(t *testing.T) {
	for _, tc := range []struct {
		name, source, want string
	}{
		{"newline inside block comment ends export", "export const first = 1 /*\n*/ const label = \"Sign in now\";", "Sign in now"},
		{"inline block comment does not end export", `export const first = 1 /* no newline */ , label = "Sign in now";`, ""},
		{"inline block comment before next token", `export const first = 1 /* no newline */ const label = "Sign in now";`, ""},
		{"block comment newline before continuation op", "export const first = 1 /*\n*/ + \"Sign in now\";", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			literals := extractSource(t, "a.ts", tc.source, 8)
			if tc.want == "" {
				requireNoLiterals(t, literals)
			} else {
				requireOneLiteral(t, literals, tc.want)
			}
		})
	}
}

func TestDecoratorArgsBalancing(t *testing.T) {
	for _, tc := range []struct {
		name, source, want string
	}{
		{"double-quoted open paren", `@annotate("(", "Sign in now") export class A {}`, ""},
		{"single-quoted close paren", `@annotate(')', "Sign in now") export class A {}`, ""},
		{"template with open paren", "@annotate(`(`, \"Sign in now\") export class A {}", ""},
		{"template substitution with quoted paren", "@annotate(`${fn(\")\")}`, \"Sign in now\") export class A {}", ""},
		{"block comment with paren", `@annotate(/* ) */ "Sign in now") export class A {}`, ""},
		{"line comment with paren", "@annotate( // (\n\"Sign in now\") export class A {}", ""},
		{"regex with open paren", `@annotate(/[(]/, "Sign in now") export class A {}`, ""},
		{"regex with escaped paren", `@annotate(/\)/, "Sign in now") export class A {}`, ""},
		{"division stays division", `@annotate(a / 2, "Sign in now") export class A {}`, ""},
		{"regex after arrow", "@annotate(() => /[(]/.test(x), \"Sign in now\") export class A {}", ""},
		{"regex after return in callback", "@annotate(function() { return /[(]/.test(x); }, \"Sign in now\") export class A {}", ""},
		{"division after identifier ending in a keyword", "@annotate(dreturn / 2, \"Sign in now\") export class A {}", ""},
		{"regex after return and comment", "@annotate(function() { return /* note */ /[(]/.test(x); }, \"Sign in now\") export class A {}", ""},
		{"regex after control header", "@annotate(function() { if (x) /[(]/.test(x); }, \"Sign in now\") export class A {}", ""},
		{"division after paren", "@annotate(function() { return (a) / (b); }, \"Sign in now\") export class A {}", ""},
		{"regex after unary plus", "@annotate(+/[(]/.test(\"x\"), \"Sign in now\") export class A {}", ""},
		{"division after postfix increment", "@annotate(function() { return a++ / (b); }, \"Sign in now\") export class A {}", ""},
		{"regex after control header with quoted paren", "@annotate(function(){ if (fn(\")\")) /[(]/.test(x); }, \"Sign in now\") export class A {}", ""},
		{"regex after control header with comment paren", "@annotate(function(){ if (fn(/* ) */ x)) /[(]/.test(x); }, \"Sign in now\") export class A {}", ""},
		{"regex after return and line comment", "@annotate(function(){ return // comment\n/[(]/.test(x); }, \"Sign in now\") export class A {}", ""},
		{"division after line with comment", "@annotate(function(){ return a // comment\n/ (b); }, \"Sign in now\") export class A {}", ""},
		{"regex after control header with regex paren", "@annotate(function(){ if (/[)]/.test(x)) /[(]/.test(x); }, \"Sign in now\") export class A {}", ""},
		{"regex after statement block", "@annotate(function(){ if(x) {} /[(]/.test(x); }, \"Sign in now\") export class A {}", ""},
		{"generic decorator before export", "@annotate<unknown>(\"Sign in now\") export class A {}", ""},
		{"regex after greater-than", "@annotate(a > /[(]/.source.length, \"Sign in now\") export class A {}", ""},
		{"regex after shift", "@annotate(a >> /[(]/.source.length, \"Sign in now\") export class A {}", ""},
		{"division after non-null assertion", "@annotate(n! / 2, \"Sign in now\") export class A {} // comment", ""},
		{"regex after prefix not", "@annotate(!/[(]/.test(x), \"Sign in now\") export class A {}", ""},
		{"regex after else block", "@annotate(function(){ if (x) {} else {} /[(]/.test(x); }, \"Sign in now\") export class A {}", ""},
		{"regex after nested block", "@annotate(function(){ { } /[(]/.test(x); }, \"Sign in now\") export class A {}", ""},
		{"division after object literal", "@annotate(+{} / 2, \"Sign in now\") export class A {} // comment", ""},
		{"escaped decorator name", "@\\u0061nnotate(\"Sign in now\") export class A {}", ""},
		{"spaced dotted decorator", "@a . b(\"Sign in now\") export class C {}", ""},
		{"commented dotted decorator", "@a./*comment*/b(\"Sign in now\") export class C {}", ""},
		{"non-exported class still emits", `@annotate("(", "Sign in now") class A {}`, "Sign in now"},
		{"exported class method still emits", `@annotate("(", "Filtered out") export class A { m() { return "Sign in now"; } }`, "Sign in now"},
		{"statement after exported class still emits", `@annotate("(", "Filtered out") export class A {} const label = "Sign in now";`, "Sign in now"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			literals := extractSource(t, "a.ts", tc.source, 8)
			if tc.want == "" {
				requireNoLiterals(t, literals)
			} else {
				requireOneLiteral(t, literals, tc.want)
			}
		})
	}
}

func TestFunctionTypeArrowInTypeContext(t *testing.T) {
	for _, tc := range []struct {
		name, source, want string
	}{
		{"type literal member function type", `type T = { f: () => { label: "Sign in now" } };`, ""},
		{"variable function type annotation", `let f: () => { a: "Sign in now" };`, ""},
		{"type alias function type", `type T = () => { label: "Sign in now" };`, ""},
		{"class field function type", `class C { f: () => { label: "Sign in now" }; }`, ""},
		{"parameter function type", `function g(cb: () => { label: "Sign in now" }) {}`, ""},
		{"as function type", `const x = v as () => { label: "Sign in now" };`, ""},
		{"runtime arrow block", `const f = () => { const label = "Sign in now" };`, "Sign in now"},
		{"runtime arrow with return type", `const f = (): Foo => { return "Sign in now" };`, "Sign in now"},
		{"runtime arrow with type literal return type", `const f = (): { a: "Filtered out" } => { return { a: "Sign in now" }; };`, "Sign in now"},
		{"runtime arrow with generic function return type", `const f = (): Promise<() => { a: "Filtered out" }> => { return "Sign in now"; };`, "Sign in now"},
		{"variable function type with runtime initializer", `let f: () => { a: "Filtered out" } = () => { return { a: "Sign in now" }; };`, "Sign in now"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			literals := extractSource(t, "a.ts", tc.source, 8)
			if tc.want == "" {
				requireNoLiterals(t, literals)
			} else {
				requireOneLiteral(t, literals, tc.want)
			}
		})
	}
}

func TestArrowWithFunctionReturnType(t *testing.T) {
	for _, tc := range []struct {
		name, source, want string
	}{
		{
			"generic arrow returning function type",
			`export const f = <A>(h: H): (e: E) => Promise<A> => { throw new Error("Sign in now please") }`,
			"Sign in now please",
		},
		{
			"multiline arrow returning function type",
			"const makeResolve = (\n): (method: string) => Effect.Effect<R, E> => {\n  if (x) { g(\"Sign in now please\") }\n}",
			"Sign in now please",
		},
		{
			"curried generic arrow after generic instantiation",
			"export const Service = <Self>() => <Id extends string>(\n  id: Id\n) => ServiceClass<Self, Id, {\n}> =>\n(\n) => {\n  throw new Error(\"Sign in now please\")\n}",
			"Sign in now please",
		},
		{
			"curried arrow with generic function return type",
			"export const Service = <Self>(): <Id extends string, E = never>(\n  id: Id\n) => ServiceClass<Self, Id, { a: \"Filtered out\" }> =>\n(\n) => {\n  throw new Error(\"Sign in now please\")\n}",
			"Sign in now please",
		},
		{
			"generic function return type with block body",
			`export const cors = (opts?: { a: "Filtered out" }): <E, R>(app: Effect<E, R>) => Effect<E, R> => { return "Sign in now please" }`,
			"Sign in now please",
		},
		{
			"function return type with type literal return",
			`const f = (): (e: E) => { label: "Filtered out" } => { return { label: "Sign in now please" } }`,
			"Sign in now please",
		},
		{
			"parenthesized union return type",
			`const f = (): (string | number) => { return "Sign in now please" }`,
			"Sign in now please",
		},
		{
			"parenthesized function return type",
			`const f = (): ((e: E) => Promise<A>) => { return (e) => { throw new Error("Sign in now please") } }`,
			"Sign in now please",
		},
		{
			"conditional return type with function branches",
			`export const f = <R>(): [R] extends [never] ? (a: string) => Promise<void> : (a: number) => Promise<R> => { throw new Error("Sign in now please") }`,
			"Sign in now please",
		},
		{
			"conditional type inside generic return type",
			`export const make = <K>(): Policy<K extends Key ? K : View<K>> => { return { kind: "Sign in now please" } }`,
			"Sign in now please",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireOneLiteral(t, extractSource(t, "a.ts", tc.source, 8), tc.want)
		})
	}
}

func TestTypedArrowInTernaryBranch(t *testing.T) {
	for _, tc := range []struct {
		name, source, want string
	}{
		{
			"inline async typed arrow in ternary",
			`const g = x ? async (): Promise<R> => { return { reason: "Sign in now please" } } : y`,
			"Sign in now please",
		},
		{
			"multiline async typed arrow in ternary",
			"function m(o) {\n  const g = o\n    ? async (): Promise<R> => {\n        return { reason: \"Sign in now please\" };\n      }\n    : undefined;\n}",
			"Sign in now please",
		},
		{
			"call expression in ternary true branch",
			`const r = (c) => c === "" ? f("Sign in now please") : g()`,
			"Sign in now please",
		},
		{
			"call expression before object else branch",
			`const r = x ? f() : { label: "Sign in now please" }`,
			"Sign in now please",
		},
		{
			"grouped ident before object else branch",
			`const r = x ? (a) : { label: "Sign in now please" }`,
			"Sign in now please",
		},
		{
			"grouped ident before arrow else branch",
			`const r = x ? (a) : (b) => { return "Sign in now please" }`,
			"Sign in now please",
		},
		{
			"grouped ident before bare arrow else branch",
			`const r = x ? (a) : b => { return "Sign in now please" }`,
			"Sign in now please",
		},
		{
			"typed arrow with type literal return in ternary",
			`const g = x ? (a: number): { label: "Filtered out" } => { return { label: "Sign in now please" } } : y`,
			"Sign in now please",
		},
		{
			"async arrow with function return type in ternary",
			`const g = x ? async (): (e: E) => Promise<R> => { return (e) => { throw new Error("Sign in now please") } } : undefined`,
			"Sign in now please",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireOneLiteral(t, extractSource(t, "a.ts", tc.source, 8), tc.want)
		})
	}
}

func TestNoSpaceComparisonBeforeCommaAndArrow(t *testing.T) {
	for _, tc := range []struct {
		name, path, source, want string
	}{
		{"call arg comparison before unparenthesized arrow", "a.js", `f(a<b, x => { alert("Sign in now") })`, "Sign in now"},
		{"minified var comparison before object", "a.js", `var a=e<t,o={label:"Sign in now"};`, "Sign in now"},
		{"for-init comparison before array of objects", "a.js", `for(var n=0,r=e<t,o=[{label:"Sign in now"}];n<o.length;n++){}`, "Sign in now"},
		{"member comparison before object in ts", "a.ts", `const ok = a.length<b.length, y = { label: "Sign in now" };`, "Sign in now"},
		{"comparison before jsx arrow in tsx", "a.tsx", `const ok = x<y, show = () => <b>Sign in now</b>;`, "Sign in now"},
		{"type alias generic default filtered", "a.ts", `type A<T = string> = { k: "Sign in now" }`, ""},
		{"type alias generic default object type filtered", "a.ts", `type A<T = { k: "Sign in now" }> = T`, ""},
		{"function generic default emits body", "a.ts", `function f<T = X>() { g("Sign in now") }`, "Sign in now"},
		{"function generic default filters default type", "a.ts", `function f<T = { k: "Filtered out" }>() { g("Sign in now") }`, "Sign in now"},
		{"generator function generic default filters default type", "a.ts", `function* f<T = { k: "Filtered out" }>() { g("Sign in now") }`, "Sign in now"},
		{"class generic default filters default type", "a.ts", `class C<T = { k: "Filtered out" }> { m() { return "Sign in now" } }`, "Sign in now"},
		{"interface generic default filters default type", "a.ts", `interface I<T = { k: "Filtered out" }> { a: "Filtered out" }`, ""},
		{"class method generic default filters default type", "a.ts", `class C { m<T = { k: "Filtered out" }>() { return "Sign in now" } }`, "Sign in now"},
		{"object method generic default filters default type", "a.ts", `const o = { m<T = { k: "Filtered out" }>() { return "Sign in now" } }`, "Sign in now"},
		{"ts generic arrow default filters default type", "a.ts", `const f = <T = { k: "Filtered out" }>(x: T) => { return "Sign in now" }`, "Sign in now"},
		{"generic function type default filters default type", "a.ts", `let f: <T = { k: "Filtered out" }>(x: T) => { k: "Filtered out" } = () => ({ k: "Sign in now" })`, "Sign in now"},
		{"import type inside generic filters type literal", "a.ts", `const f = (x: Exclude<import("./mod").T, { k: "Filtered out" }>) => "Sign in now";`, "Sign in now"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			literals := extractSource(t, tc.path, tc.source, 8)
			if tc.want == "" {
				requireNoLiterals(t, literals)
			} else {
				requireOneLiteral(t, literals, tc.want)
			}
		})
	}
}

// Like the tree-sitter extractor on main, the export filter covers every
// field initializer of an exported class; method bodies are runtime scopes.
func TestExportedClassFields(t *testing.T) {
	for _, tc := range []struct {
		name, source, want string
	}{
		{"object field", `export class A { x = {label: "Sign in now"}; }`, ""},
		{"ternary object branch", `export class A { x = cond ? { label: "Sign in now" } : null; }`, ""},
		{"logical-or object", `export class A { x = a || { label: "Sign in now" }; }`, ""},
		{"type-asserted object value", `export class A { x = <Foo>{ label: "Sign in now" }; }`, ""},
		{"direct string field", `export class A { title = "Sign in now" }`, ""},
		{"method body", `export class A { m() { return { label: "Sign in now" } } }`, "Sign in now"},
		{"non-exported object field", `class A { x = { label: "Sign in now" }; }`, "Sign in now"},
		{"non-exported type-asserted object key filtered", `class A { x = <Foo>{"Sign in now": true}; }`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			literals := extractSource(t, "a.ts", tc.source, 8)
			if tc.want == "" {
				requireNoLiterals(t, literals)
			} else {
				requireOneLiteral(t, literals, tc.want)
			}
		})
	}
}

// An arrow function cannot be called, indexed or used as a template tag, so a
// line starting with ( [ or ` after an exported arrow's body is a new
// statement and its strings are not part of the export.
func TestExportedArrowBodyEndsBeforeNextLine(t *testing.T) {
	for _, tc := range []struct{ name, path, source, want string }{
		{"bracket after arrow", "a.js", "export const a = () => {}\n[1].map(() => alert(\"Sign in now\"))", "Sign in now"},
		{"paren after arrow", "a.js", "export let a = x => {}\n(() => alert(\"Sign in now\"))()", "Sign in now"},
		{"template after arrow", "a.js", "export const a = () => {}\n`${t(\"Sign in now\")}`.trim()", "Sign in now"},
		{"typed arrow", "a.ts", "export const a = (): void => {}\n[1].map(() => alert(\"Sign in now\"))", "Sign in now"},
		{"default export arrow", "a.js", "export default () => {}\n[1].map(() => alert(\"Sign in now\"))", "Sign in now"},
		{"comma continues the declaration", "a.js", "export const a = () => {}\n, b = \"Sign in now\"", ""},
		{"function expression call continues", "a.js", "export const a = function() {}\n(\"Sign in now\")", ""},
		{"unary minus after arrow", "a.js", "export const a = () => {}\n-alert(\"Sign in now\")", "Sign in now"},
		{"regex after arrow", "a.js", "export const a = () => {}\n/x/.test(alert(\"Sign in now\"))", "Sign in now"},
		{"JSX after arrow", "a.tsx", "export const a = () => {}\n<div>Sign in now</div>", "Sign in now"},
		{"ternary branch continues", "a.js", "export const a = c ? () => {}\n: \"Sign in now\"", ""},
		{"carry lasts one token", "a.js", "export const a = () => {}, b = f\n(\"Sign in now\")", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			literals := extractSource(t, tc.path, tc.source, 8)
			if tc.want == "" {
				requireNoLiterals(t, literals)
			} else {
				requireOneLiteral(t, literals, tc.want)
			}
		})
	}
}

// Pins the async, optional-parameter and conditional-type rules used to tell
// a typed arrow's return type from a ternary colon or a type.
func TestTypedArrowAndConditionalTypeRules(t *testing.T) {
	for _, tc := range []struct{ name, source, want string }{
		{"async typed arrow in ternary", `const g = c ? async (a): R => 1 : { label: "Sign in now" }`, "Sign in now"},
		{"optional parameter typed arrow in ternary", `const g = c ? (a?: T): R => 1 : { label: "Sign in now" }`, "Sign in now"},
		{"bare optional parameter typed arrow in ternary", `const g = c ? (a?): R => 1 : { label: "Sign in now" }`, "Sign in now"},
		{"conditional type annotation", `let v: T extends U ? { a: "Sign in now" } : Y = 1`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			literals := extractSource(t, "a.ts", tc.source, 8)
			if tc.want == "" {
				requireNoLiterals(t, literals)
			} else {
				requireOneLiteral(t, literals, tc.want)
			}
		})
	}
}

func TestLineTerminators(t *testing.T) {
	for _, tc := range []struct{ name, source string }{
		{"CR ends line comment", "// init\rconst label = \"Sign in now\";"},
		{"CRLF ends line comment", "// init\r\nconst label = \"Sign in now\";"},
		{"U+2028 ends line comment", "// init\u2028const label = \"Sign in now\";"},
		{"U+2029 ends line comment", "// init\u2029const label = \"Sign in now\";"},
		{"CR ends import statement", "import a from './Sign in later'\r['Sign in now'].map(f)"},
		{"CR in block comment ends import", "import a from './Sign in later' /*\r*/ ['Sign in now'].map(f)"},
		{"U+2028 ends import statement", "import a from './Sign in later'\u2028['Sign in now'].map(f)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireOneLiteral(t, extractSource(t, "a.ts", tc.source, 8), "Sign in now")
		})
	}
}

func TestEnumInitializerFiltered(t *testing.T) {
	for _, tc := range []struct{ name, source string }{
		{"string in template substitution", "enum E { A = `prefix ${\"Sign in later\"}` }"},
		{"string after operator", `enum E { A = 1 + "Sign in later".length }`},
		{"string in second member", `enum E { A = 1, B = 2 + "Sign in later".length, C }`},
		{"string member value", `enum E { A = "Sign in later" }`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireOneLiteral(t, extractSource(t, "a.ts", tc.source+"\nconst label = \"Sign in now\";", 8), "Sign in now")
		})
	}
}

func TestLongJSXTypeArguments(t *testing.T) {
	for pad := range 12 { // move the old 512-byte cut across every token kind
		var b strings.Builder
		for i := range 40 {
			fmt.Fprintf(&b, "%sprop%d: \"value number %d\"; ", strings.Repeat("x", pad), i, i)
		}
		src := `const a = <List<{ ` + b.String() + `}> title="Sign in now" />;`
		literals := extractSource(t, "a.tsx", src, 8)
		requireOneLiteral(t, slices.DeleteFunc(literals, func(l Literal) bool { return strings.HasPrefix(l.Literal, "value") }), "Sign in now")
	}
}

func TestLongSpacedTypeArguments(t *testing.T) {
	var b strings.Builder
	for i := range 50 {
		fmt.Fprintf(&b, "property%d: number; ", i)
	}
	src := `foo <{ ` + b.String() + `label: "Sign in later" }>(); const label = "Sign in now";`
	requireOneLiteral(t, extractSource(t, "a.ts", src, 8), "Sign in now")
}

func TestLongArrowParameters(t *testing.T) {
	var b strings.Builder
	for i := range 80 {
		fmt.Fprintf(&b, "property%d: number; ", i)
	}
	src := `const f = ({"Sign in now": x}: {` + b.String() + `}) => x;`
	requireOneLiteral(t, extractSource(t, "a.ts", src, 8), "Sign in now")
}

func TestLongAssignmentPattern(t *testing.T) {
	var b strings.Builder
	for i := range 100 {
		fmt.Fprintf(&b, ", prop%d: value", i)
	}
	src := `let value; ({"Sign in now": value` + b.String() + `} = obj);`
	requireOneLiteral(t, extractSource(t, "a.js", src, 8), "Sign in now")
}

func TestLongQuotedMethodParameters(t *testing.T) {
	var b strings.Builder
	for i := range 180 {
		fmt.Fprintf(&b, ", p%d=0", i)
	}
	src := `class C { "foo"({"Sign in now": label}` + b.String() + `) {} }`
	requireOneLiteral(t, extractSource(t, "a.ts", src, 8), "Sign in now")
}

func TestLongArrowReturnType(t *testing.T) {
	var b strings.Builder
	for i := range 100 {
		fmt.Fprintf(&b, "property%d?: number; ", i)
	}
	src := `const f = ({"Sign in now": x}: {y: string}): {` + b.String() + `} => ({});`
	requireOneLiteral(t, extractSource(t, "a.ts", src, 8), "Sign in now")
}

func TestTemplateLiteralTypesSkipped(t *testing.T) {
	for _, tc := range []struct{ name, source string }{
		{"type alias", "type T = `Sign in later`;"},
		{"parameter type", "function f(x: `Sign in later`) {}"},
		{"variable type", "let x: `Sign in later` = y;"},
		{"type member", "interface I { a: `Sign in later` }"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireOneLiteral(t, extractSource(t, "a.ts", tc.source+"\nconst label = `Sign in now`;", 8), "Sign in now")
		})
	}
}

func TestOptionalRequireCallSkipped(t *testing.T) {
	requireOneLiteral(t, extractSource(t, "a.js", `const d = require?.("Sign in later"); const label = "Sign in now";`, 8), "Sign in now")
}

func TestSpacedGenericCallArguments(t *testing.T) {
	requireOneLiteral(t, extractSource(t, "a.ts", `const x = foo <{ label: "Sign in later" }>(); const label = "Sign in now";`, 8), "Sign in now")
}

func TestDestructuringPatternKeys(t *testing.T) {
	for _, tc := range []struct{ name, path, source, want string }{
		{"nested pattern", "a.js", `const { nested: { "Sign in now": value } } = obj;`, "Sign in now"},
		{"function parameter", "a.js", `function f({ "Sign in now": value }) {}`, "Sign in now"},
		{"arrow parameter", "a.js", `const f = ({ "Sign in now": value }) => value;`, "Sign in now"},
		{"typed arrow parameter", "a.ts", `const f = ({ "Sign in now": value }): string => value;`, "Sign in now"},
		{"method parameter", "a.js", `class A { m({ "Sign in now": value }) {} }`, "Sign in now"},
		{"object in array pattern", "a.js", `const [{ "Sign in now": value }] = xs;`, "Sign in now"},
		{"object in array parameter", "a.js", `function f([{ "Sign in now": value }]) {}`, "Sign in now"},
		{"object in nested array pattern", "a.js", `const { a: [[{ "Sign in now": v }]] } = o;`, "Sign in now"},
		{"assignment pattern in parens", "a.js", `let value; ({"Sign in now": value} = obj);`, "Sign in now"},
		{"for-of assignment pattern", "a.js", `for ({"Sign in now": value} of xs) {}`, "Sign in now"},
		{"later declarator pattern", "a.js", `const first = 1, {"Sign in now": label} = obj;`, "Sign in now"},
		{"later declarator array pattern", "a.js", `const first = 1, [{"Sign in now": label}] = obj;`, "Sign in now"},
		{"array assignment pattern in parens", "a.js", `let value; ([{"Sign in now": value}] = xs);`, "Sign in now"},
		{"array assignment pattern statement", "a.js", `let value; [{"Sign in now": value}] = xs;`, "Sign in now"},
		{"catch binding pattern", "a.js", `try {} catch ({"Sign in now": message}) {}`, "Sign in now"},
		{"catch array binding pattern", "a.js", `try {} catch ([{"Sign in now": message}]) {}`, "Sign in now"},
		{"for-in assignment pattern", "a.js", `let value; for ({"Sign in now": value} in obj) {}`, "Sign in now"},
		{"later declarator in for header", "a.js", `for (const first = 1, {"Sign in now": label} = obj; false;) {}`, "Sign in now"},
		{"assignment pattern after comma", "a.js", `let value; (foo(), {"Sign in now": value} = obj);`, "Sign in now"},
		{"chained assignment pattern", "a.js", `const result = {"Sign in now": value} = obj;`, "Sign in now"},
		{"array assignment pattern after comma", "a.js", `let value; (foo(), [{"Sign in now": value}] = xs);`, "Sign in now"},
		{"chained array assignment pattern", "a.js", `const result = [{"Sign in now": value}] = xs;`, "Sign in now"},
		{"assignment pattern in return", "a.js", `let value; function f() { return {"Sign in now": value} = obj; }`, "Sign in now"},
		{"assignment pattern after throw", "a.js", `let value; function f() { throw {"Sign in now": value} = obj; }`, "Sign in now"},
		{"assignment pattern in ternary", "a.js", `const r = c ? {"Sign in now": value} = obj : null;`, "Sign in now"},
		{"array assignment pattern after throw", "a.js", `let value; function f() { throw [{"Sign in now": value}] = obj; }`, "Sign in now"},
		{"assignment pattern at substitution start", "a.ts", "let value: string; const label = `${ {\"Sign in now\": value} = obj }`;", "Sign in now"},
		{"array assignment pattern at substitution start", "a.ts", "let value: string; const label = `${ [{\"Sign in now\": value}] = obj }`;", "Sign in now"},
		{"generic function parameter pattern", "a.ts", `function f<T>({"Sign in now": label}: {x: string}) {}`, "Sign in now"},
		{"generic method parameter pattern", "a.ts", `class C { m<T>({"Sign in now": label}: {x: string}) {} }`, "Sign in now"},
		{"generic object method parameter pattern", "a.ts", `const o = { m<T>({"Sign in now": label}: {x: string}) {} };`, "Sign in now"},
		{"quoted method parameter pattern", "a.ts", `class C { "foo"({"Sign in now": x}: {y: string}) {} }`, "Sign in now"},
		{"computed method parameter pattern", "a.ts", `class C { ["foo"]({"Sign in now": x}: {y: string}) {} }`, "Sign in now"},
		{"quoted object method parameter pattern", "a.ts", `const o = { "foo"({"Sign in now": x}) {} };`, "Sign in now"},
		{"object setter parameter pattern", "a.js", `const o = { set value({"Sign in now": label}) {} };`, "Sign in now"},
		{"object getter then method", "a.js", `const o = { get value() { return 1; }, m({"Sign in now": label}) {} };`, "Sign in now"},
		{"computed generic method parameter pattern", "a.ts", `class C { ["foo"]<T>({"Sign in now": x}: {y: string}) {} }`, "Sign in now"},
		{"quoted generic method parameter pattern", "a.ts", `class C { "foo"<T>({"Sign in now": x}: {y: string}) {} }`, "Sign in now"},
		{"setter after comment parameter pattern", "a.ts", `const o = { set /* comment */ value({"Sign in now": label}: {y: string}) {} };`, "Sign in now"},
		{"rest array parameter pattern", "a.js", `function f(...[{"Sign in now": label}]) {}`, "Sign in now"},
		{"rest array arrow parameter pattern", "a.js", `const f = (a, ...[{"Sign in now": label}]) => a;`, "Sign in now"},
		{"nested rest array pattern", "a.js", `const [a, ...[{"Sign in now": label}]] = xs;`, "Sign in now"},
		{"arrow parameter default with jsx paren", "a.tsx", `const f = ({"Sign in now": x}: {y: string}, element = <div>)</div>) => x;`, "Sign in now"},
		{"arrow parameter default with jsx fragment", "a.jsx", `const f = ({"Sign in now": x}, element = <>)</>) => x;`, "Sign in now"},
		{"setter after nbsp parameter pattern", "a.ts", "const o = { set\u00a0value({\"Sign in now\": x}: {y: string}) {} };", "Sign in now"},
		{"optional class method", "a.ts", `class C { f?({"Sign in now": x}: {"Sign in now": string}) {} }`, "Sign in now"},
		{"optional generic class method", "a.tsx", `class C { f?<T>({"Sign in now": x}: {"Sign in now": T}) {} }`, "Sign in now"},
		{"assignment pattern with JSX default", "a.tsx", `let label, element; ([{"Sign in now": label}, element = <div>]</div>] = xs);`, "Sign in now"},
		{"arrow return type with escaped name", "a.ts", `type R = string; const f = ({"Sign in now": x}: {"Sign in now": string}): \u0052 => x;`, "Sign in now"},
		{"assignment pattern after statement comma", "a.js", `let label; 0, {"Sign in now": label} = obj;`, "Sign in now"},
		{"array assignment pattern after statement comma", "a.js", `let label; 0, [{"Sign in now": label}] = xs;`, "Sign in now"},
		{"assignment pattern after array comma", "a.js", `let label; [0, {"Sign in now": label} = obj];`, "Sign in now"},
		// Object literals stay filtered as keys.
		{"spread array argument", "a.js", `f(...[{"Sign in later": 1}]); const label = "Sign in now";`, "Sign in now"},
		{"computed call in object value", "a.ts", `const o = { a: fns["x"]({"Sign in later": 1}) }; const label = "Sign in now";`, "Sign in now"},
		{"generic call object argument", "a.ts", `f<T>({"Sign in later": 1}); const label = "Sign in now";`, "Sign in now"},
		{"object literal at substitution start", "a.ts", "const label = `${ {\"Sign in later\": 1}.x }` + \"Sign in now\";", "Sign in now"},
		{"thrown array of objects", "a.js", `function f() { throw [{ "Sign in later": 1 }]; } const label = "Sign in now";`, "Sign in now"},
		{"ternary object literal", "a.js", `const r = c ? { "Sign in later": 1 } : null; const label = "Sign in now";`, "Sign in now"},
		{"returned object literal", "a.js", `function f() { return { "Sign in later": 1 }; } const label = "Sign in now";`, "Sign in now"},
		{"array assigned", "a.js", `x = [{ "Sign in later": 1 }]; const label = "Sign in now";`, "Sign in now"},
		{"object after comma in call", "a.js", `f(a, { "Sign in later": 1 }); const label = "Sign in now";`, "Sign in now"},
		{"object assigned", "a.js", `x = { "Sign in later": 1 }; const label = "Sign in now";`, "Sign in now"},
		{"for header initializer object", "a.js", `for (let i = 0, j = { "Sign in later": 1 }; i < 1; i++) {} const label = "Sign in now";`, "Sign in now"},
		{"object in expression in parens", "a.js", `x = ({ "Sign in later": 1 } in y); const label = "Sign in now";`, "Sign in now"},
		{"array literal statement", "a.js", `[{ "Sign in later": 1 }].forEach(f); const label = "Sign in now";`, "Sign in now"},
		{"later declarator object value", "a.js", `const a = 1, b = { "Sign in later": 1 }; const label = "Sign in now";`, "Sign in now"},
		{"comma in expression statement", "a.js", `f(), { "Sign in later": 1 }; const label = "Sign in now";`, "Sign in now"},
		{"parenthesized object literal", "a.js", `const f = () => ({ "Sign in later": 1 }); const label = "Sign in now";`, "Sign in now"},
		{"object compared in parens", "a.js", `if ({ "Sign in later": 1 } == x) {} const label = "Sign in now";`, "Sign in now"},
		{"array literal", "a.js", `const xs = [{ "Sign in later": 1 }]; const label = "Sign in now";`, "Sign in now"},
		{"array pattern default value", "a.js", `const [a = { "Sign in later": 1 }] = xs; const label = "Sign in now";`, "Sign in now"},
		{"call argument", "a.js", `f({ "Sign in later": 1 }); const label = "Sign in now";`, "Sign in now"},
		{"pattern default value", "a.js", `const { a = { "Sign in later": 1 } } = o; const label = "Sign in now";`, "Sign in now"},
		{"parameter default value", "a.js", `function f(a = g({ "Sign in later": 1 })) {} const label = "Sign in now";`, "Sign in now"},
		{"arrow body object", "a.js", `const f = (x) => ({ "Sign in later": x }); const label = "Sign in now";`, "Sign in now"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireOneLiteral(t, extractSource(t, tc.path, tc.source, 8), tc.want)
		})
	}
}
