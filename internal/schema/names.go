package schema

import (
	"strings"
	"unicode"
)

// Kebab converts a PascalCase, camelCase or snake_case name to kebab-case:
// GetListContents -> get-list-contents, dryRun -> dry-run, getURLList -> get-url-list.
func Kebab(name string) string {
	runes := []rune(name)
	var b strings.Builder
	for i, r := range runes {
		if r == '_' || r == '-' || r == ' ' || r == '.' {
			if b.Len() > 0 && !strings.HasSuffix(b.String(), "-") {
				b.WriteRune('-')
			}
			continue
		}
		if unicode.IsUpper(r) && i > 0 && b.Len() > 0 && !strings.HasSuffix(b.String(), "-") {
			prev := runes[i-1]
			nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
			if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextLower) {
				b.WriteRune('-')
			}
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return strings.TrimSuffix(b.String(), "-")
}

// Aliases maps each original name to its kebab form, or to itself when the kebab form
// is shared with another name or equals a reserved word, so that every name stays reachable.
// An original name that is itself reserved gets a -tool suffix.
func Aliases(names []string, reserved map[string]bool) map[string]string {
	count := map[string]int{}
	for _, n := range names {
		count[Kebab(n)]++
	}
	out := make(map[string]string, len(names))
	for _, n := range names {
		k := Kebab(n)
		if k == "" || count[k] > 1 || reserved[k] {
			if reserved[n] {
				out[n] = n + "-tool"
				continue
			}
			out[n] = n
			continue
		}
		out[n] = k
	}
	return out
}
