package scan

import (
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
)

var DefaultExcluded = []string{"node_modules", ".git", "dist", "build", "coverage", ".next", "playwright-report", "test-results"}

type Options struct {
	Extensions []string
	Exclude    []string
}

// DiscoverFiles returns the sorted files under root whose extension is in
// opts.Extensions (case-insensitive), skipping symlinks and excluded paths.
// An exclude pattern is a glob matched against the relative path and the
// base name, or a plain name matched against every path segment.
func DiscoverFiles(root string, opts Options) ([]string, error) {
	extensions := map[string]bool{}
	for _, ext := range cmpOr(opts.Extensions, []string{"ts", "tsx", "js", "jsx"}) {
		if ext = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(ext), ".")); ext != "" {
			extensions[ext] = true
		}
	}
	var excludes []string
	for _, pattern := range append(slices.Clone(DefaultExcluded), opts.Exclude...) {
		if pattern = strings.TrimSpace(pattern); pattern != "" {
			excludes = append(excludes, filepath.ToSlash(pattern))
		}
	}

	var files []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || rel == "." {
			return err
		}
		if excluded(filepath.ToSlash(rel), d.Name(), excludes) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() && extensions[strings.ToLower(strings.TrimPrefix(filepath.Ext(path), "."))] {
			files = append(files, path)
		}
		return nil
	})
	slices.Sort(files)
	return files, err
}

func excluded(rel, base string, patterns []string) bool {
	return slices.ContainsFunc(patterns, func(pattern string) bool {
		if !strings.ContainsAny(pattern, "*?[") {
			return rel == pattern || slices.Contains(strings.Split(rel, "/"), pattern)
		}
		relMatch, _ := filepath.Match(pattern, rel)
		baseMatch, _ := filepath.Match(pattern, base)
		return relMatch || baseMatch
	})
}

func cmpOr(values, fallback []string) []string {
	if len(values) == 0 {
		return fallback
	}
	return values
}
