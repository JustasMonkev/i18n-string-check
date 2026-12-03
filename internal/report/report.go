package report

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/justasmonkev/i18n-string-check/internal/index"
)

type Finding struct {
	File              string        `json:"file"`
	Line              int           `json:"line"`
	Column            int           `json:"column"`
	Type              string        `json:"type"`
	Literal           string        `json:"literal"`
	NormalizedLiteral string        `json:"normalizedLiteral"`
	Matches           []index.Match `json:"matches"`
}

type Summary struct {
	Found    bool      `json:"found"`
	Count    int       `json:"count"`
	Files    int       `json:"files"`
	Findings []Finding `json:"findings"`
}

func NewSummary(findings []Finding) Summary {
	SortFindings(findings)
	files := map[string]bool{}
	for _, finding := range findings {
		files[finding.File] = true
	}
	return Summary{Found: len(findings) > 0, Count: len(findings), Files: len(files), Findings: findings}
}

func SortFindings(findings []Finding) {
	slices.SortStableFunc(findings, func(a, b Finding) int {
		if c := strings.Compare(a.File, b.File); c != 0 {
			return c
		}
		if a.Line != b.Line {
			return a.Line - b.Line
		}
		return a.Column - b.Column
	})
}

// fixes holds, per finding type, the title and the fix text for a single
// match (%s is the key) and for several matches.
var fixes = map[string][3]string{
	"changed-translation-value": {"likely stale hardcoded translation", `replace with t("%s"), or mark this literal intentional`, `choose the correct t("...") key, or mark this literal intentional`},
	"test-value-mismatch":       {"translation value mismatch", "update the test literal to the current en.json value for %q", "update the test literal to the correct current en.json value for this context"},
	"hardcoded-translation":     {"hardcoded translation", `replace with t("%s") or your project's i18n helper`, `replace with the correct t("...") key for this context`},
}

func WriteText(w io.Writer, summary Summary) error {
	var b strings.Builder
	for _, f := range summary.Findings {
		text, ok := fixes[f.Type]
		if !ok {
			text = fixes["hardcoded-translation"]
		}
		fmt.Fprintf(&b, "%s: %s:%d\n", text[0], f.File, f.Line)
		stale := f.Type == "changed-translation-value"
		switch {
		case stale && len(f.Matches) == 1:
			m := f.Matches[0]
			why := m.Why
			if why == "" {
				why = "similar to the current en.json value"
			}
			fmt.Fprintf(&b, "  current code string:\n    %q\n\n  similar en.json value:\n    key: %q\n    value: %q\n\n  similarity: %d%%\n  why: %s\n",
				f.Literal, m.Key, m.Value, percent(m.Score), why)
		case stale:
			fmt.Fprintf(&b, "  current code string:\n    %q\n\n  similar en.json values:\n", f.Literal)
			for i, m := range f.Matches {
				fmt.Fprintf(&b, "    %d. key: %q value: %q similarity: %d%%\n", i+1, m.Key, m.Value, percent(m.Score))
				if m.Why != "" {
					fmt.Fprintf(&b, "       why: %s\n", m.Why)
				}
			}
		case len(f.Matches) == 1:
			fmt.Fprintf(&b, "  literal: %q\n  matches en.json key: %q value: %q\n", f.Literal, f.Matches[0].Key, f.Matches[0].Value)
		default:
			fmt.Fprintf(&b, "  literal: %q\n  matches multiple en.json keys:\n", f.Literal)
			for _, m := range f.Matches {
				fmt.Fprintf(&b, "    - %q value: %q\n", m.Key, m.Value)
			}
		}
		if len(f.Matches) == 1 {
			fmt.Fprintf(&b, "  fix: "+text[1]+"\n\n", f.Matches[0].Key)
		} else {
			b.WriteString("  fix: " + text[2] + "\n\n")
		}
	}
	if summary.Count > 0 {
		fmt.Fprintf(&b, "→ %d i18n issues found in %d files.\n", summary.Count, summary.Files)
	} else {
		b.WriteString("no i18n issues found.\n")
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func percent(score float64) int { return int(score*100 + 0.5) }

func WriteJSON(w io.Writer, summary Summary) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	return encoder.Encode(summary)
}
