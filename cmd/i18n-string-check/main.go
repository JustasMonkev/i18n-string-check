package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/justasmonkev/i18n-string-check/internal/extract"
	i18nindex "github.com/justasmonkev/i18n-string-check/internal/index"
	"github.com/justasmonkev/i18n-string-check/internal/report"
	"github.com/justasmonkev/i18n-string-check/internal/scan"
)

const (
	exitOK       = 0
	exitFound    = 1
	exitUsageErr = 2

	modeSource = "source"
	modeTest   = "test"
)

type config struct {
	enJSON, sourceDir string
	minLength         int
	exts, excludes    []string
	json              bool
	mode              string
	similarityFlow    bool
	baseline          string
}

type configFile struct {
	MinLength      *int     `json:"minLength"`
	Ext            []string `json:"ext"`
	Exclude        []string `json:"exclude"`
	JSON           *bool    `json:"json"`
	Mode           string   `json:"mode"`
	SimilarityFlow *bool    `json:"similarityFlow"`
	Baseline       string   `json:"baseline"`
}

func main() {
	if os.Getenv("GOGC") == "" {
		// A short run that keeps most of what it allocates: collect less often.
		debug.SetGCPercent(400)
	}
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout io.Writer, stderr io.Writer) int {
	cfg, err := parseArgs(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return exitOK
	}
	var summary report.Summary
	if err == nil {
		summary, err = check(cfg)
	}
	if err == nil && cfg.json {
		err = report.WriteJSON(stdout, summary)
	} else if err == nil {
		err = report.WriteText(stdout, summary)
	}
	switch {
	case err != nil:
		fmt.Fprintln(stderr, err)
		return exitUsageErr
	case summary.Found:
		return exitFound
	default:
		return exitOK
	}
}

func check(cfg config) (report.Summary, error) {
	// Loading en.json is CPU work and listing files is I/O, so do both at once.
	var idx *i18nindex.Index
	var loadErr error
	var wg sync.WaitGroup
	wg.Go(func() { idx, loadErr = i18nindex.Load(cfg.enJSON, cfg.minLength) })
	files, err := scan.DiscoverFiles(cfg.sourceDir, scan.Options{Extensions: cfg.exts, Exclude: cfg.excludes})
	wg.Wait()
	if err = cmp.Or(loadErr, err); err != nil {
		return report.Summary{}, err
	}
	findings, err := scanAndMatch(files, cfg.minLength, idx, cfg.mode, cfg.similarityFlow)
	if err != nil {
		return report.Summary{}, err
	}
	for i := range findings {
		findings[i].File = displayPath(findings[i].File)
	}
	if cfg.baseline != "" {
		if findings, err = applyBaseline(findings, cfg.baseline); err != nil {
			return report.Summary{}, err
		}
	}
	return report.NewSummary(findings), nil
}

type repeatedFlag []string

func (f *repeatedFlag) String() string     { return strings.Join(*f, ",") }
func (f *repeatedFlag) Set(v string) error { *f = append(*f, v); return nil }

func parseArgs(args []string, output io.Writer) (config, error) {
	cfg := config{minLength: 8, exts: []string{"ts", "tsx", "js", "jsx"}, mode: modeSource}
	var configPath, exts string
	var excludes repeatedFlag
	fs := flag.NewFlagSet("i18n-string-check", flag.ContinueOnError)
	fs.SetOutput(output)
	fs.Usage = func() { fmt.Fprint(output, usage) }
	fs.StringVar(&configPath, "config", ".i18n-string-check.json", "")
	fs.IntVar(&cfg.minLength, "min-length", cfg.minLength, "")
	fs.StringVar(&exts, "ext", "", "")
	fs.StringVar(&cfg.mode, "mode", cfg.mode, "")
	fs.Var(&excludes, "exclude", "")
	fs.BoolVar(&cfg.json, "json", false, "")
	fs.BoolVar(&cfg.similarityFlow, "similarity-flow", false, "")
	fs.StringVar(&cfg.baseline, "baseline", "", "")

	// Flags may come before, between or after the two positional arguments.
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return cfg, err
		}
		if args = fs.Args(); len(args) == 0 {
			break
		}
		positional, args = append(positional, args[0]), args[1:]
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if err := applyConfigFile(&cfg, configPath, set); err != nil {
		return cfg, err
	}
	if set["ext"] {
		cfg.exts = splitCSV(exts)
	}
	cfg.excludes = append(cfg.excludes, excludes...) // CLI excludes add to the config file's

	if len(positional) != 2 {
		fs.Usage()
		return cfg, fmt.Errorf("expected <path-to-en.json> and <source-dir>")
	}
	if cfg.minLength < 0 {
		return cfg, fmt.Errorf("--min-length must be >= 0")
	}
	if cfg.mode != modeSource && cfg.mode != modeTest {
		return cfg, fmt.Errorf("--mode must be %q or %q", modeSource, modeTest)
	}
	cfg.enJSON, cfg.sourceDir = positional[0], positional[1]
	return cfg, nil
}

// applyConfigFile fills the settings that no command-line flag set. The
// default config file is optional; an explicit --config must exist.
func applyConfigFile(cfg *config, path string, set map[string]bool) error {
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) && !set["config"] {
		return nil
	} else if err != nil {
		return err
	}
	var file configFile
	if err := json.Unmarshal(content, &file); err != nil {
		return fmt.Errorf("malformed config %s: %w", path, err)
	}
	if file.MinLength != nil && !set["min-length"] {
		cfg.minLength = *file.MinLength
	}
	if file.Ext != nil {
		cfg.exts = file.Ext
	}
	if file.JSON != nil && !set["json"] {
		cfg.json = *file.JSON
	}
	if file.Mode != "" && !set["mode"] {
		cfg.mode = file.Mode
	}
	if file.SimilarityFlow != nil && !set["similarity-flow"] {
		cfg.similarityFlow = *file.SimilarityFlow
	}
	if file.Baseline != "" && !set["baseline"] {
		cfg.baseline = file.Baseline
	}
	cfg.excludes = file.Exclude
	return nil
}

const usage = `i18n-string-check finds hardcoded strings that match current English translations.

Usage:
  i18n-string-check <path-to-en.json> <source-dir> [flags]

Examples:
  i18n-string-check ./locales/en.json ./src
  i18n-string-check ./locales/en.json ./src --similarity-flow
  i18n-string-check ./locales/en.json ./tests --mode=test
  i18n-string-check ./apps/web/locales/en.json ./apps/web --min-length=8
  i18n-string-check ./en.json ./tests --ext=ts,tsx

Flags:
  --mode=source|test
      source: flag hardcoded current translation values in components/source.
      test: allow direct strings, but flag case/spacing mismatches against current en.json values.
      Default: source

  --min-length=N
      Ignore literals shorter than N chars after trimming.
      Default: 8

  --ext=ts,tsx,js,jsx
      Comma-separated extensions to scan, matched case-insensitively.
      .mts/.cts are scanned as TypeScript without JSX; .mjs/.cjs as JavaScript.
      Default: ts,tsx,js,jsx

  --exclude=pattern
      Glob pattern to exclude.
      Can be passed multiple times.

  --config=path
      JSON config file.
      Default: .i18n-string-check.json when present in the current working directory.

  --baseline=path
      JSON baseline file generated from --json output.

  --json
      Output machine-readable JSON instead of text.

  --similarity-flow
      Also flag likely stale hardcoded translations using conservative similarity matching.

Exit codes:
  0  no hardcoded i18n strings found
  1  hardcoded i18n strings found, likely stale hardcoded translations found, or test translation value mismatches found
  2  IO error / parse error / bad args / malformed en.json

Limitation:
  Similarity matching is intentionally conservative and only applies to longer multi-word strings.
`

func splitCSV(value string) []string {
	var out []string
	for part := range strings.SplitSeq(value, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// matcher runs the per-literal match pipeline for one scan. Similarity
// results are memoized because literals repeat across a codebase and a
// similarity lookup is the expensive one. Match slices are shared between
// findings and must not be modified.
type matcher struct {
	idx            *i18nindex.Index
	mode           string
	similarityFlow bool
	similar        sync.Map
}

// lookup returns the matches for a normalized literal and the finding type
// they carry, in exact -> pattern -> similarity precedence.
func (m *matcher) lookup(normalized string) ([]i18nindex.Match, string) {
	if matches := m.idx.LookupNormalized(normalized); len(matches) > 0 {
		return matches, "hardcoded-translation"
	}
	if m.mode != modeSource {
		return nil, ""
	}
	if matches := m.idx.LookupPatternNormalized(normalized); len(matches) > 0 {
		return matches, "hardcoded-translation"
	}
	if !m.similarityFlow {
		return nil, ""
	}
	cached, ok := m.similar.Load(normalized)
	if !ok {
		cached, _ = m.similar.LoadOrStore(normalized, m.idx.LookupSimilarNormalized(normalized))
	}
	return cached.([]i18nindex.Match), "changed-translation-value"
}

func (m *matcher) worth(normalized string) bool {
	matches, _ := m.lookup(normalized)
	return len(matches) > 0
}

func scanAndMatch(files []string, minLength int, idx *i18nindex.Index, mode string, similarityFlow bool) ([]report.Finding, error) {
	m := &matcher{idx: idx, mode: mode, similarityFlow: similarityFlow}
	results := make([][]report.Finding, len(files))
	errs := make([]error, len(files))
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(runtime.NumCPU(), len(files)) {
		wg.Go(func() {
			for i := int(next.Add(1)) - 1; i < len(files); i = int(next.Add(1)) - 1 {
				results[i], errs[i] = scanOne(files[i], minLength, m)
			}
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return slices.Concat(results...), nil
}

func scanOne(path string, minLength int, m *matcher) ([]report.Finding, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	literals, err := extract.BytesFiltered(path, content, minLength, m.worth)
	if err != nil {
		return nil, err
	}
	var findings []report.Finding
	for _, literal := range literals {
		matches, findingType := m.lookup(literal.NormalizedLiteral)
		if m.mode == modeTest {
			if i18nindex.HasExactValue(matches, literal.Raw) {
				continue
			}
			findingType = "test-value-mismatch"
		}
		findings = append(findings, report.Finding{
			File:              literal.File,
			Line:              literal.Line,
			Column:            literal.Column,
			Type:              findingType,
			Literal:           literal.Literal,
			NormalizedLiteral: literal.NormalizedLiteral,
			Matches:           matches,
		})
	}
	return findings, nil
}

func applyBaseline(findings []report.Finding, path string) ([]report.Finding, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var baseline report.Summary
	if err := json.Unmarshal(content, &baseline); err != nil {
		return nil, fmt.Errorf("malformed baseline %s: %w", path, err)
	}
	ignored := map[string]bool{}
	for _, finding := range baseline.Findings {
		ignored[findingSignature(finding)] = true
	}
	return slices.DeleteFunc(findings, func(f report.Finding) bool { return ignored[findingSignature(f)] }), nil
}

func findingSignature(finding report.Finding) string {
	keys := make([]string, 0, len(finding.Matches))
	for _, match := range finding.Matches {
		keys = append(keys, match.Key)
	}
	slices.Sort(keys)
	return finding.File + "\x00" + finding.Type + "\x00" + finding.Literal + "\x00" + strings.Join(keys, "\x00")
}

func displayPath(path string) string {
	if cwd, err := os.Getwd(); err == nil {
		if rel, err := filepath.Rel(cwd, path); err == nil && !strings.HasPrefix(rel, "..") {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(path)
}
