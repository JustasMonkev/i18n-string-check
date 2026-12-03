package scan

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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

	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() {
		return nil, err // like filepath.WalkDir, a non-directory root yields nothing
	}
	w := &walker{root: root, extensions: extensions, excludes: excludes, open: make(chan struct{}, 32)}
	w.wg.Go(func() { w.dir(root) })
	w.wg.Wait()
	slices.Sort(w.files)
	return w.files, w.err
}

// walker lists directories in parallel; the file system, not the CPU, is the
// limit, and it serves concurrent directory reads well.
type walker struct {
	root       string
	extensions map[string]bool
	excludes   []string
	wg         sync.WaitGroup
	mu         sync.Mutex
	files      []string
	err        error
	errPath    string
	open       chan struct{} // bounds open directories
}

func (w *walker) dir(path string) {
	w.open <- struct{}{}
	entries, err := readDir(path)
	<-w.open
	var files []string
	for _, entry := range entries {
		child := filepath.Join(path, entry.Name())
		rel, relErr := filepath.Rel(w.root, child)
		if relErr != nil {
			err = relErr
			break
		}
		if excluded(filepath.ToSlash(rel), entry.Name(), w.excludes) {
			continue
		}
		if entry.IsDir() {
			w.wg.Go(func() { w.dir(child) })
		} else if entry.Type().IsRegular() && w.extensions[strings.ToLower(strings.TrimPrefix(filepath.Ext(child), "."))] {
			files = append(files, child)
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.files = append(w.files, files...)
	// Report the error with the first path, so a run is deterministic.
	if err != nil && (w.err == nil || path < w.errPath) {
		w.err, w.errPath = err, path
	}
}

// readDir lists a directory without sorting it; the caller sorts the result.
func readDir(path string) ([]fs.DirEntry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.ReadDir(-1)
}

func excluded(rel, base string, patterns []string) bool {
	return slices.ContainsFunc(patterns, func(pattern string) bool {
		if !strings.ContainsAny(pattern, "*?[") {
			// Directories are pruned on the way down, so a plain name only
			// needs checking against the last path segment.
			return rel == pattern || base == pattern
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
