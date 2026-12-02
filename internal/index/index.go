// Package index holds the translation values from en.json and answers three
// questions about a normalized source literal: is it exactly a value, does it
// fit an interpolation or plural pattern, and is it similar to a longer value.
package index

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/justasmonkev/i18n-string-check/internal/normalize"
)

// Detail explains why a pattern or similarity lookup reported a match.
type Detail struct {
	Reason string  `json:"reason,omitempty"`
	Score  float64 `json:"score,omitempty"`
	Why    string  `json:"why,omitempty"`
}

type Match struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	// Variant is set when the match came from one placeholder-free branch of
	// an ICU plural value (for example "No items" in "=0 {No items}"); it is
	// the text an exact copy of that branch would contain.
	Variant         string `json:"variant,omitempty"`
	NormalizedValue string `json:"-"`
	Detail
}

type Index struct {
	entries  map[string][]Match
	patterns []pattern
	// Patterns by the first byte of their literal prefix, else by the last
	// byte of their literal suffix, else unbucketed, so a lookup only tries
	// patterns that can match.
	byFirst, byLast [256][]int
	unbucketed      []int
	// values are the indexed translation values in en.json order. The
	// similarity tables below are built from them on first use, since most
	// runs never look up a similar value.
	values      []Match
	similarOnce sync.Once
	similar     []similarEntry
	// postings maps a word to the similar entries that contain it.
	postings map[string][]int
	// counts holds reusable per-entry shared-word counters for similarity lookups.
	counts sync.Pool
}

type pattern struct {
	match  Match
	regexp *regexp.Regexp
	// parts is the literal text around the placeholders. Every match starts
	// with the first, ends with the last and contains the rest, which rules
	// out almost every literal before the regexp runs.
	parts []string
}

func (p *pattern) matches(s string) bool {
	last := len(p.parts) - 1
	if !strings.HasPrefix(s, p.parts[0]) || !strings.HasSuffix(s, p.parts[last]) {
		return false
	}
	for _, part := range p.parts[1:last] {
		if !strings.Contains(s, part) {
			return false
		}
	}
	return p.regexp.MatchString(s)
}

type similarEntry struct {
	match Match
	runes int
	words int
}

func Load(path string, minLength int) (*Index, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return FromBytes(content, minLength)
}

func FromBytes(content []byte, minLength int) (*Index, error) {
	var raw map[string]any
	if err := json.Unmarshal(content, &raw); err != nil {
		return nil, fmt.Errorf("malformed en.json: %w", err)
	}
	// Sorted, so match lists are in the same order on every run. A dotted key
	// and a nested path can flatten to the same key; both values are kept.
	var flat [][2]string
	flatten("", raw, &flat)
	slices.SortFunc(flat, func(a, b [2]string) int { return cmp.Or(strings.Compare(a[0], b[0]), strings.Compare(a[1], b[1])) })
	flat = slices.Compact(flat)

	idx := &Index{entries: make(map[string][]Match, len(flat)), values: make([]Match, 0, len(flat))}
	idx.counts.New = func() any { return new([]int32) }
	for _, kv := range flat {
		if normalize.TrimmedLength(kv[1]) >= minLength {
			idx.add(kv[0], kv[1])
		}
		idx.addPluralVariants(kv[0], kv[1], minLength)
	}
	return idx, nil
}

func flatten(prefix string, raw map[string]any, flat *[][2]string) {
	for key, value := range raw {
		if prefix != "" {
			key = prefix + "." + key
		}
		switch typed := value.(type) {
		case string:
			*flat = append(*flat, [2]string{key, typed})
		case map[string]any:
			flatten(key, typed, flat)
		}
	}
}

func (i *Index) add(key, value string) {
	match := Match{Key: key, Value: value, NormalizedValue: normalize.Normalize(value)}
	i.entries[match.NormalizedValue] = append(i.entries[match.NormalizedValue], match)
	i.values = append(i.values, match)
	templates := icuPluralTemplates(value)
	if templates == nil {
		templates = []string{value}
	}
	for _, template := range templates {
		if p, ok := compilePattern(template); ok {
			p.match = match
			first, last, n := p.parts[0], p.parts[len(p.parts)-1], len(i.patterns)
			switch {
			case first != "":
				i.byFirst[first[0]] = append(i.byFirst[first[0]], n)
			case last != "":
				i.byLast[last[len(last)-1]] = append(i.byLast[last[len(last)-1]], n)
			default:
				i.unbucketed = append(i.unbucketed, n)
			}
			i.patterns = append(i.patterns, p)
		}
	}
}

// addPluralVariants indexes placeholder-free ICU plural branches ("=0 {No
// items}", "one {One item}") for exact lookup. Branches with placeholders are
// already covered by patterns.
func (i *Index) addPluralVariants(key, value string, minLength int) {
	for _, variant := range icuPluralTemplates(value) {
		normalized := normalize.Normalize(variant)
		if strings.ContainsAny(variant, "{}#") || normalize.TrimmedLength(variant) < minLength || normalized == "" {
			continue
		}
		// Branches differing only in case or spacing share a bucket but stay
		// distinct exact values; only true duplicates are dropped.
		if !slices.ContainsFunc(i.entries[normalized], func(m Match) bool { return m.Key == key && m.Variant == variant }) {
			i.entries[normalized] = append(i.entries[normalized], Match{Key: key, Value: value, Variant: variant, NormalizedValue: normalized})
		}
	}
}

func (i *Index) Lookup(value string) []Match { return i.LookupNormalized(normalize.Normalize(value)) }
func (i *Index) LookupPattern(value string) []Match {
	return i.LookupPatternNormalized(normalize.Normalize(value))
}
func (i *Index) LookupSimilar(value string) []Match {
	return i.LookupSimilarNormalized(normalize.Normalize(value))
}

// LookupNormalized returns the exact matches; callers must not modify them.
func (i *Index) LookupNormalized(normalized string) []Match { return i.entries[normalized] }

func (i *Index) LookupPatternNormalized(normalized string) []Match {
	if normalized == "" {
		return nil
	}
	candidates := slices.Concat(i.byFirst[normalized[0]], i.byLast[normalized[len(normalized)-1]], i.unbucketed)
	slices.Sort(candidates) // keep en.json order
	var matches []Match
	for _, n := range candidates {
		if p := &i.patterns[n]; p.matches(normalized) {
			match := p.match
			match.Detail = Detail{Reason: "translation-pattern", Score: 1, Why: "source string matches the current translation pattern"}
			matches = append(matches, match)
		}
	}
	return matches
}

// LookupSimilarNormalized returns up to three longer translation values that
// the literal likely is an older copy of. Candidates share at least one word
// of three or more bytes; word overlap counts every shared word.
func (i *Index) LookupSimilarNormalized(normalized string) []Match {
	runes, ok := similarityEligible(normalized)
	if !ok {
		return nil
	}
	i.similarOnce.Do(i.buildSimilar)
	words := wordSet(normalized)
	counts := i.counts.Get().(*[]int32)
	if len(*counts) < len(i.similar) {
		*counts = make([]int32, len(i.similar))
	}
	shared := (*counts)[:len(i.similar)]
	var touched []int
	for _, word := range words {
		if len(word) >= 3 {
			for _, entry := range i.postings[word] {
				if shared[entry] == 0 {
					touched = append(touched, entry)
				}
				shared[entry]++
			}
		}
	}
	for _, word := range words {
		if len(word) < 3 {
			for _, entry := range i.postings[word] {
				if shared[entry] > 0 {
					shared[entry]++
				}
			}
		}
	}
	var matches []Match
	for _, e := range touched {
		count := shared[e]
		shared[e] = 0
		entry := i.similar[e]
		if !likelySimilarLength(runes, entry.runes) || normalized == entry.match.NormalizedValue {
			continue
		}
		overlap := float64(count) / float64(max(entry.words, len(words)))
		if detail, ok := similarityDetails(normalized, runes, entry.match.NormalizedValue, entry.runes, overlap); ok {
			match := entry.match
			match.Detail = detail
			matches = append(matches, match)
		}
	}
	i.counts.Put(counts)
	sort.Slice(matches, func(a, b int) bool {
		x, y := matches[a], matches[b]
		if x.Score != y.Score {
			return x.Score > y.Score
		}
		return x.Key < y.Key || (x.Key == y.Key && x.Value < y.Value)
	})
	return matches[:min(len(matches), 3)]
}

func (i *Index) buildSimilar() {
	i.postings = map[string][]int{}
	for _, match := range i.values {
		if runes, ok := similarityEligible(match.NormalizedValue); ok {
			words := wordSet(match.NormalizedValue)
			for _, word := range words {
				i.postings[word] = append(i.postings[word], len(i.similar))
			}
			i.similar = append(i.similar, similarEntry{match: match, runes: runes, words: len(words)})
		}
	}
}

// HasExactValue reports whether value is exactly a matched translation, or
// exactly the plural branch a variant match came from.
func HasExactValue(matches []Match, value string) bool {
	return slices.ContainsFunc(matches, func(m Match) bool {
		return m.Value == value || (m.Variant != "" && m.Variant == value)
	})
}

// compilePattern turns an interpolation template into an anchored regexp:
// {name} matches any text and # any number.
func compilePattern(template string) (pattern, bool) {
	normalized := normalize.Normalize(template)
	if !strings.ContainsAny(normalized, "{#") {
		return pattern{}, false // no placeholder, so not a pattern
	}
	var out, part strings.Builder
	var parts []string
	literals := 0
	for i := 0; i < len(normalized); i++ {
		c, end := normalized[i], -1
		if c == '{' {
			end = strings.IndexByte(normalized[i+1:], '}')
		}
		switch {
		case end >= 0:
			name := normalized[i+1 : i+1+end]
			if name == "" || strings.ContainsAny(name, ",{}") {
				return pattern{}, false
			}
			out.WriteString(".+")
			parts = append(parts, part.String())
			part.Reset()
			i += end + 1
		case c == '#':
			out.WriteString(`\d+`)
			parts = append(parts, part.String())
			part.Reset()
		default:
			out.WriteString(regexp.QuoteMeta(normalized[i : i+1]))
			part.WriteByte(c)
			if c == '{' || ('a' <= c && c <= 'z') || ('0' <= c && c <= '9') {
				literals++
			}
		}
	}
	if len(parts) == 0 || literals < 3 {
		return pattern{}, false
	}
	re, err := regexp.Compile("^" + out.String() + "$")
	return pattern{regexp: re, parts: append(parts, part.String())}, err == nil
}

// icuPluralHeader accepts named ({count, plural,), numbered ({0, plural,)
// and non-ASCII ({数量, plural,) arguments with any whitespace around the
// separators. The required ", plural," keeps prose from matching.
var icuPluralHeader = regexp.MustCompile(`\{\s*[^\s{},]+\s*,\s*(?:plural|selectordinal)\s*,`)

// icuPluralTemplates returns the branch bodies of an ICU plural value
// exactly as written: category branches (one {...}) and exact-value branches
// (=0 {...}). ICU keywords are case-sensitive, so "One {" is text.
func icuPluralTemplates(value string) []string {
	if !strings.Contains(value, "plural") && !strings.Contains(value, "selectordinal") {
		return nil // cheap check before the regexp
	}
	header := icuPluralHeader.FindStringIndex(value)
	if header == nil {
		return nil
	}
	var templates []string
	for i := header[1]; i < len(value); {
		for i < len(value) && !isASCIILetter(value[i]) && value[i] != '=' {
			i++
		}
		start := i
		if i < len(value) && value[i] == '=' {
			for i++; i < len(value) && '0' <= value[i] && value[i] <= '9'; i++ {
			}
			if i == start+1 {
				continue
			}
		} else {
			for i < len(value) && (isASCIILetter(value[i]) || value[i] == '_') {
				i++
			}
			switch value[start:i] {
			case "zero", "one", "two", "few", "many", "other":
			default:
				continue
			}
		}
		for i < len(value) && (value[i] == ' ' || ('\t' <= value[i] && value[i] <= '\r')) {
			i++
		}
		if i >= len(value) || value[i] != '{' {
			continue
		}
		for depth, j := 0, i; j < len(value); j++ {
			if value[j] == '{' {
				depth++
			} else if value[j] == '}' {
				if depth--; depth == 0 {
					templates = append(templates, value[i+1:j])
					i = j + 1
					break
				}
			}
		}
	}
	return templates
}

func isASCIILetter(c byte) bool { return ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') }

// similarityEligible reports whether a value is long enough for similarity
// matching (>= 24 runes and >= 5 words) and returns its rune count.
func similarityEligible(value string) (int, bool) {
	runes := utf8.RuneCountInString(value)
	return runes, runes >= 24 && len(strings.Fields(value)) >= 5
}

func likelySimilarLength(a, b int) bool {
	return a > 0 && b > 0 && 2*min(a, b) >= max(a, b)
}

// similarityDetails reports how similar query a is to candidate b. The
// Levenshtein distance only runs when its threshold is still reachable: edit
// similarity can never exceed shorter/longer.
func similarityDetails(a string, aRunes int, b string, bRunes int, wordOverlap float64) (Detail, bool) {
	shorter, longer := a, b
	ratio := float64(min(aRunes, bRunes)) / float64(max(aRunes, bRunes))
	where := "source string is contained in the current translation value; "
	if aRunes > bRunes {
		shorter, longer = b, a
		where = "current translation value is contained in the source string; "
	}
	if ratio >= 0.65 && strings.Contains(longer, shorter) {
		return Detail{Reason: "contained-substring", Score: max(wordOverlap, ratio), Why: fmt.Sprintf("%s%d%% word overlap", where, percent(wordOverlap))}, true
	}
	if wordOverlap >= 0.5 && ratio >= 0.78 {
		if edit := levenshteinRatio(a, b); edit >= 0.78 {
			return Detail{Reason: "edit-similarity", Score: edit, Why: fmt.Sprintf("%d%% edit similarity with %d%% word overlap", percent(edit), percent(wordOverlap))}, true
		}
	}
	if wordOverlap >= 0.7 {
		return Detail{Reason: "word-overlap", Score: wordOverlap, Why: fmt.Sprintf("%d%% word overlap", percent(wordOverlap))}, true
	}
	return Detail{}, false
}

// wordSet returns the distinct words of value.
func wordSet(value string) []string {
	words := strings.FieldsFunc(value, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	slices.Sort(words)
	return slices.Compact(words)
}

func levenshteinRatio(a, b string) float64 {
	ar, br := []rune(a), []rune(b)
	previous, current := make([]int, len(br)+1), make([]int, len(br)+1)
	for j := range previous {
		previous[j] = j
	}
	for i := 1; i <= len(ar); i++ {
		current[0] = i
		for j := 1; j <= len(br); j++ {
			cost := 1
			if ar[i-1] == br[j-1] {
				cost = 0
			}
			current[j] = min(previous[j]+1, current[j-1]+1, previous[j-1]+cost)
		}
		previous, current = current, previous
	}
	return 1 - float64(previous[len(br)])/float64(max(len(ar), len(br), 1))
}

func percent(score float64) int { return int(score*100 + 0.5) }
