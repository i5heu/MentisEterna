package tags

import (
	"strings"
	"unicode/utf8"
)

// MaxNameRunes caps a stored tag name (M-13). An uncapped name bloats the
// FTS GROUP_CONCAT trigger, every future auto-tag prompt, the tag-chunk
// embedding, and /tags responses. 100 runes is far above any real tag.
// The cap lives in NormalizeName so every write path (manual tags, auto-tag
// echo, MCP add_todo) is covered at the single canonicalization choke point.
const MaxNameRunes = 100

// NormalizeName canonicalizes a tag name for storage and comparisons.
//
// Rules:
//   - trim surrounding whitespace
//   - strip any leading # prefix
//   - collapse internal whitespace to a single space
//   - lowercase the final result
//   - cap the length at MaxNameRunes (never splits a UTF-8 encoding)
func NormalizeName(name string) string {
	name = strings.TrimSpace(name)
	for strings.HasPrefix(name, "#") {
		name = strings.TrimSpace(strings.TrimPrefix(name, "#"))
	}
	if name == "" {
		return ""
	}
	name = strings.Join(strings.Fields(name), " ")
	name = strings.ToLower(name)
	name = strings.TrimSpace(name)
	if utf8.RuneCountInString(name) > MaxNameRunes {
		name = string([]rune(name)[:MaxNameRunes])
	}
	return name
}

// NormalizeNames normalizes, de-duplicates, and preserves the first-seen order.
func NormalizeNames(names []string) []string {
	if len(names) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(names))
	out := make([]string, 0, len(names))
	for _, name := range names {
		normalized := NormalizeName(name)
		if normalized == "" || seen[normalized] {
			continue
		}
		seen[normalized] = true
		out = append(out, normalized)
	}
	return out
}
