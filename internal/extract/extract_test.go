package extract

import (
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
	for name, src := range map[string]string{
		"line comments": "x\n" + strings.Repeat("// comment\n", 200000),
		"blank lines":   "x" + strings.Repeat("\n", 1000000),
		"open tags":     strings.Repeat("a = <b<c ", 50000),
		"decorators":    strings.Repeat("@d(\n", 50000),
		"brackets":      strings.Repeat("([{", 300) + strings.Repeat("x", 100000),
	} {
		start := time.Now()
		BytesFiltered("linear.tsx", []byte(src), 1, func(string) bool { return false })
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Errorf("%s: scan took %v; want linear time", name, elapsed)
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireOneLiteral(t, extractSource(t, tc.path, tc.source, 8), tc.want)
		})
	}
}
