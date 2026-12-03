package normalize

import (
	"strings"
	"unicode"
)

// Normalize collapses whitespace and lowercases, so literals and translation
// values compare regardless of case and spacing.
func Normalize(value string) string {
	return strings.ToLower(CollapseWhitespace(value))
}

// CollapseWhitespace trims and collapses every whitespace run into one space.
// Already-collapsed input, the common case, is returned without allocating.
func CollapseWhitespace(value string) string {
	previousSpace := true // catches a leading space
	for _, r := range value {
		if r == ' ' && !previousSpace {
			previousSpace = true
		} else if unicode.IsSpace(r) {
			return strings.Join(strings.Fields(value), " ")
		} else {
			previousSpace = false
		}
	}
	if previousSpace && value != "" { // trailing space
		return strings.Join(strings.Fields(value), " ")
	}
	return value
}

// TrimmedLength is the collapsed length, counting each space twice so short
// multi-word phrases are not dropped by --min-length.
func TrimmedLength(value string) int {
	trimmed := CollapseWhitespace(value)
	return len(trimmed) + strings.Count(trimmed, " ")
}
