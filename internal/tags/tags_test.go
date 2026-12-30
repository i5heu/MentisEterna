package tags

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestNormalizeName covers the canonicalization contract of NormalizeName:
// trim surrounding whitespace, strip any leading '#' prefixes, collapse
// internal whitespace runs to single spaces, then lowercase.
func TestNormalizeName(t *testing.T) {
	cases := map[string]struct {
		in   string
		want string
	}{
		// already-canonical name passes through unchanged (baseline case)
		"plain": {in: "go", want: "go"},
		// surrounding whitespace is trimmed before anything else happens
		"surrounding whitespace": {in: "  Go  ", want: "go"},
		// whitespace-only input normalizes to the empty tag (dropped by callers)
		"whitespace only": {in: "   ", want: ""},
		// empty input stays empty instead of returning garbage
		"empty": {in: "", want: ""},
		// a single leading hash prefix is stripped per the tag shorthand contract
		"single leading hash": {in: "#go", want: "go"},
		// every leading hash is stripped, not just the first
		"repeated hashes": {in: "##go", want: "go"},
		// hashes and spaces interleaved at the start all get stripped
		"hashes with spaces between": {in: "# # go", want: "go"},
		// a lone hash is a tag with the name stripped away, i.e. empty
		"hash only": {in: "#", want: ""},
		// leading space before the hash must not protect the hash prefix
		"space then hash": {in: " #tag", want: "tag"},
		// only LEADING hashes are stripped; internal ones are part of the name
		"internal hash kept": {in: "c#notes", want: "c#notes"},
		// internal whitespace runs collapse to a single space
		"collapsed inner spaces": {in: "Foo   Bar", want: "foo bar"},
		// tabs and newlines count as whitespace and collapse too
		"tabs and newlines collapse": {in: "Foo\tBar\nBaz", want: "foo bar baz"},
		// non-breaking space is unicode whitespace and collapses like a space
		"non breaking space collapses": {in: "Foo\u00a0Bar", want: "foo bar"},
		// accented uppercase lowercases via unicode rules
		"accented upper lowercases": {in: "ÉCOLE", want: "école"},
		// cyrillic uppercase lowercases via unicode rules
		"cyrillic lowercases": {in: "ПРОЕКТ", want: "проект"},
		// scripts without case are left untouched
		"cjk untouched": {in: "日本語", want: "日本語"},
		// already-lowercase unicode stays put (idempotence baseline)
		"already lowercase": {in: "straße", want: "straße"},
		// digits and symbols are not special-cased
		"symbols survive": {in: "C++ 2024", want: "c++ 2024"},
		// the full pipeline: trim, strip hashes, collapse spaces, lowercase
		"full pipeline": {in: "#  Project X  ", want: "project x"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := NormalizeName(tc.in); got != tc.want {
				t.Errorf("NormalizeName(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestNormalizeNames covers list normalization: every name is canonicalized,
// empty results are dropped, duplicates (after normalization) are removed, and
// the first-seen order is preserved.
func TestNormalizeNames(t *testing.T) {
	cases := map[string]struct {
		in   []string
		want []string
	}{
		// nil input returns nil (the len==0 fast path), not an empty slice
		"nil input returns nil": {in: nil, want: nil},
		// empty slice input returns nil (the len==0 fast path), not an empty slice
		"empty slice returns nil": {in: []string{}, want: nil},
		// inputs that all normalize to empty produce a non-nil empty slice
		// (callers must use len==0, not a nil check, to test for emptiness)
		"all invalid yields empty slice": {in: []string{"", "   ", "#"}, want: []string{}},
		// case variants collapse to one entry because names are lowercased first
		"case insensitive dedup": {in: []string{"Foo", "foo", " FOO "}, want: []string{"foo"}},
		// the hash shorthand and the plain form are the same tag
		"hash prefix dedups with plain": {in: []string{"#go", "go"}, want: []string{"go"}},
		// whitespace-only differences vanish before the dedup check
		"whitespace collapse dedups": {in: []string{"a  b", "a b"}, want: []string{"a b"}},
		// normalization is unicode-aware, so unicode case variants dedup too
		"unicode case dedup": {in: []string{"ПРОЕКТ", "проект"}, want: []string{"проект"}},
		// relative order of first occurrences is preserved (no sorting)
		"order preserved": {in: []string{"zebra", "apple"}, want: []string{"zebra", "apple"}},
		// invalid names are dropped without killing the valid ones around them
		"invalid dropped between valid": {in: []string{"", "go", "   ", "#go", "apple"}, want: []string{"go", "apple"}},
		// single-element input works without any dedup machinery engaging
		"single name": {in: []string{"Go"}, want: []string{"go"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := NormalizeNames(tc.in)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("NormalizeNames(%q) = %#v, want %#v", tc.in, got, tc.want)
			}
		})
	}
}

// TestNormalizeNameIdempotent checks the key invariant callers rely on:
// NormalizeName is a projection — normalizing an already-normalized name
// changes nothing. It also pins the three guarantees every output satisfies
// (no border whitespace, no leading '#', stable lowercasing).
func TestNormalizeNameIdempotent(t *testing.T) {
	corpus := []string{
		"", " ", "\t", "#", "##", "# #", "#x", " x ", "  X  Y  ",
		"Foo\tBar", "ÉCOLE", "日本語", "a\u00a0b", "straße", "C++/Go",
		"#Mixed Case#", "MULTI  SPACES", "ПРОЕКТ", "# #  spaced  out  #",
	}
	for _, in := range corpus {
		got := NormalizeName(in)
		if again := NormalizeName(got); again != got {
			t.Errorf("NormalizeName not idempotent: NormalizeName(%q) = %q, then %q", in, got, again)
		}
		// no surrounding whitespace may survive normalization
		if got != strings.TrimSpace(got) {
			t.Errorf("NormalizeName(%q) = %q still has border whitespace", in, got)
		}
		// no leading hash may survive normalization
		if strings.HasPrefix(got, "#") {
			t.Errorf("NormalizeName(%q) = %q still has a leading #", in, got)
		}
		// lowercasing must already be stable (further ToLower changes nothing)
		if strings.ToLower(got) != got {
			t.Errorf("NormalizeName(%q) = %q is not lowercase-stable", in, got)
		}
	}
}

// TestNormalizeNamesProperties checks list-level invariants over a corpus:
// the output is idempotent, duplicate-free, no longer than the input, and
// every output element is the normalized form of some input element (nothing
// is invented).
func TestNormalizeNamesProperties(t *testing.T) {
	corpus := [][]string{
		nil,
		{},
		{"", "  ", "#"},
		{"Go", "go", "#go", " GO "},
		{"A B", "a  b", "a\tb"},
		{"zebra", "apple", "zebra"},
		{"ÉCOLE", "école", "日本語", "#日本語"},
	}
	for _, in := range corpus {
		got := NormalizeNames(in)

		// re-normalizing a normalized list must be a semantic no-op. (The
		// only nil/empty asymmetry: a non-nil empty result re-normalizes
		// to nil — same length, same elements, so still idempotent here.)
		again := NormalizeNames(got)
		if len(again) != len(got) {
			t.Errorf("NormalizeNames not idempotent for %q: %d entries became %d", in, len(got), len(again))
		}
		for i := range again {
			if again[i] != got[i] {
				t.Errorf("NormalizeNames not idempotent for %q: element %d changed from %q to %q", in, i, got[i], again[i])
			}
		}
		// dedup: no element may appear twice
		seen := make(map[string]bool, len(got))
		for _, tag := range got {
			if seen[tag] {
				t.Errorf("NormalizeNames(%q) produced duplicate %q", in, tag)
			}
			seen[tag] = true
		}
		// the list can only shrink, never grow
		if len(got) > len(in) {
			t.Errorf("NormalizeNames(%q) grew the list: %d -> %d entries", in, len(in), len(got))
		}
		// every output element must be the normalization of some input element
		valid := make(map[string]bool, len(in))
		for _, name := range in {
			valid[NormalizeName(name)] = true
		}
		for _, tag := range got {
			if !valid[tag] {
				t.Errorf("NormalizeNames(%q) invented element %q", in, tag)
			}
		}
	}
}

// TestNormalizeNameLengthCap pins the M-13 cap: tag names are truncated at
// MaxNameRunes inside NormalizeName, the single canonicalization choke point
// every write path (manual, auto-tag echo, MCP) flows through.
func TestNormalizeNameLengthCap(t *testing.T) {
	long := strings.Repeat("a", MaxNameRunes+50)
	got := NormalizeName(long)
	if len([]rune(got)) != MaxNameRunes {
		t.Fatalf("ascii cap: len = %d, want %d", len([]rune(got)), MaxNameRunes)
	}

	// Multi-byte runes are counted as runes and never split.
	multi := strings.Repeat("é", MaxNameRunes+10)
	got = NormalizeName(multi)
	if len([]rune(got)) != MaxNameRunes || !utf8.ValidString(got) {
		t.Fatalf("multi-byte cap: runes=%d valid=%v", len([]rune(got)), utf8.ValidString(got))
	}

	// Within the cap the canonical form is unchanged.
	if got := NormalizeName("  #Foo Bar  "); got != "foo bar" {
		t.Fatalf("canonical form = %q, want %q", got, "foo bar")
	}
}
