package mention

import (
	"strings"
	"unicode"
)

// Mentions reports whether text contains "@name" as a whole mention: the
// match is case-insensitive and must not continue with a letter or digit,
// so "@Ann" does not match "@Anna". An empty name never matches.
func Mentions(text, name string) bool {
	if name == "" {
		return false
	}
	lowerText, lowerName := strings.ToLower(text), "@"+strings.ToLower(name)
	for start := 0; ; {
		i := strings.Index(lowerText[start:], lowerName)
		if i < 0 {
			return false
		}
		end := start + i + len(lowerName)
		if end >= len(lowerText) {
			return true
		}
		next := []rune(lowerText[end:])[0]
		if !unicode.IsLetter(next) && !unicode.IsDigit(next) {
			return true
		}
		start = end
	}
}

// Named returns the subset of names mentioned in text, in input order and
// without duplicates (case-insensitive). The result is never nil.
func Named(text string, names []string) []string {
	out := make([]string, 0, len(names))
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		key := strings.ToLower(name)
		if _, dup := seen[key]; dup || !Mentions(text, name) {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, name)
	}
	return out
}
