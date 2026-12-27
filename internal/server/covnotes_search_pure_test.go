package server

import (
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// Pure-function tests for search.go: the fuzzy scorer, text normalization,
// FTS query building, type-filter parsing, and the literal-match boost.
// These functions are the ranking heart of search — a silent regression
// here degrades every search result without any error surfacing.

// covnotesAlmostEqual compares floats with a tight epsilon: the scorer
// composes fractional penalties, so exact bit equality is too strict for
// hand-computed expectations while still catching real regressions.
func covnotesAlmostEqual(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestCovnotesNoteSearchScoreAverage(t *testing.T) {
	// Why: Average() feeds candidate ranking; the nil/empty default of 2
	// must stay larger than any real distance so un-scored notes sink.
	cases := map[string]struct {
		score *noteSearchScore
		want  float64
	}{
		"nil receiver defaults to 2":  {nil, 2},
		"no hits defaults to 2":       {&noteSearchScore{}, 2},
		"single hit is the distance":  {&noteSearchScore{sum: 0.5, count: 1}, 0.5},
		"two hits average":            {&noteSearchScore{sum: 0.6, count: 2}, 0.3},
		"zero distance stays zero":    {&noteSearchScore{sum: 0, count: 3}, 0},
		"many hits average correctly": {&noteSearchScore{sum: 3.0, count: 4}, 0.75},
	}
	for name, tc := range cases {
		// Why: each row pins one branch (nil, empty, single, multiple)
		// so a changed default or division bug fails loudly.
		t.Run(name, func(t *testing.T) {
			if got := tc.score.Average(); !covnotesAlmostEqual(got, tc.want) {
				t.Fatalf("Average() = %v, want %v", got, tc.want)
			}
		})
	}

	// AddHit must accumulate sum and count (the mutation Average reads).
	s := &noteSearchScore{}
	s.AddHit(0.25)
	s.AddHit(0.75)
	if s.count != 2 || !covnotesAlmostEqual(s.Average(), 0.5) {
		t.Fatalf("after two AddHit: count=%d avg=%v, want count=2 avg=0.5", s.count, s.Average())
	}
}

func TestCovnotesNormalizeSearchText(t *testing.T) {
	// Why: every fuzzy comparison runs on normalized text; if
	// normalization stopped lowercasing or stripping punctuation, exact
	// matches would silently stop matching.
	cases := map[string]struct {
		in   string
		want string
	}{
		"lowercases and trims":       {"  Hello, World!  ", "hello world"},
		"empty stays empty":          {"", ""},
		"whitespace only is empty":   {"   ", ""},
		"punctuation becomes space":  {"foo-bar_baz", "foo bar baz"},
		"keeps digits":               {"ABC123", "abc123"},
		"keeps unicode letters":      {"héllo wörld", "héllo wörld"},
		"collapses inner whitespace": {"a  b", "a b"},
		"keeps number groups":        {"123 456", "123 456"},
		"all punctuation is empty":   {"!!!---", ""},
		"mixed scripts kept":         {"Recipe recipe2", "recipe recipe2"},
	}
	for name, tc := range cases {
		// Why: each row pins one normalization rule so a regression in
		// the FieldsFunc predicate changes results detectably.
		t.Run(name, func(t *testing.T) {
			if got := normalizeSearchText(tc.in); got != tc.want {
				t.Fatalf("normalizeSearchText(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestCovnotesFuzzySearchScore(t *testing.T) {
	// Why: fuzzySearchScore decides which literal candidates surface and
	// in what order. Each row pins one scoring tier (exact < prefix <
	// contains < token < subsequence) plus the rejection paths.
	cases := map[string]struct {
		query, target string
		wantOK        bool
		wantScore     float64
	}{
		"identical strings score zero":       {"recipe", "recipe", true, 0},
		"exact after normalization":          {"  Recipe! ", "recipe", true, 0},
		"case-insensitive exact":             {"RECIPE", "recipe", true, 0},
		"prefix match":                       {"recip", "recipe", true, 0.06 + 0.08/6},
		"contains match":                     {"ecip", "recipe", true, 0.14 + 2.0/6*0.12},
		"token reorder matches":              {"recipe big", "big recipe", true, 0.22 + 0.04/2},
		"compact subsequence matches":        {"acdf", "abc def", true, 0.38 + 2.0/6*0.18},
		"unrelated strings rejected":         {"zzz", "recipe", false, 0},
		"empty query rejected":               {"", "recipe", false, 0},
		"punctuation-only query rejected":    {"!!!", "recipe", false, 0},
		"empty target rejected":              {"recipe", "", false, 0},
		"punctuation-only target rejected":   {"recipe", "!!!", false, 0},
		"one missing token rejects":          {"recipe zzz", "recipe", false, 0},
		"token miss falls through to none":   {"recip pie", "recipe cake", false, 0},
		"substring of multiword target":      {"cip", "my recipe", true, 0.14 + 6.0/9*0.12},
		"unicode exact match":                {"héllo", "héllo", true, 0},
		"single char prefix":                 {"r", "recipe", true, 0.06 + 5.0/6*0.08},
		"query token extending target token": {"recipes", "recipe", true, 0.22 + 0.08 + 1.0/7*0.08},
	}
	for name, tc := range cases {
		// Why: each row is one tier or rejection path of the scorer; a
		// tier-boundary regression reorders search results silently.
		t.Run(name, func(t *testing.T) {
			score, ok := fuzzySearchScore(tc.query, tc.target)
			if ok != tc.wantOK {
				t.Fatalf("fuzzySearchScore(%q, %q) ok = %v, want %v (score %v)", tc.query, tc.target, ok, tc.wantOK, score)
			}
			if ok && !covnotesAlmostEqual(score, tc.wantScore) {
				t.Fatalf("fuzzySearchScore(%q, %q) = %v, want ~%v", tc.query, tc.target, score, tc.wantScore)
			}
		})
	}
}

func TestCovnotesFuzzySearchScoreTierOrdering(t *testing.T) {
	// Why: the tiers must stay strictly ordered — exact beats prefix
	// beats contains beats token beats subsequence — otherwise the best
	// literal match can rank below a weaker one.
	q := "recipe"
	tiers := []struct {
		name   string
		target string
	}{
		{"exact", "recipe"},
		{"prefix", "recipes"},
		{"contains", "my recipe book"},
		{"subsequence", "r_e_c_i_p_e notes"},
	}
	prev := -1.0
	for _, tier := range tiers {
		score, ok := fuzzySearchScore(q, tier.target)
		if !ok {
			t.Fatalf("tier %q (%q) unexpectedly rejected", tier.name, tier.target)
		}
		if score < prev {
			t.Fatalf("tier %q score %v ranks below previous tier %v — ordering inverted", tier.name, score, prev)
		}
		prev = score
	}
}

func TestCovnotesBestTokenScore(t *testing.T) {
	// Why: bestTokenScore grades one query token against the target's
	// tokens; every relation branch (exact/prefix/contains/subsequence,
	// both directions) must keep its distinct penalty.
	cases := map[string]struct {
		token   string
		targets []string
		wantOK  bool
		want    float64
	}{
		"exact token":                {"recipe", []string{"recipe"}, true, 0.02},
		"exact among many wins min":  {"recipe", []string{"zzz", "recipe", "yyy"}, true, 0.02},
		"target has query prefix":    {"recip", []string{"recipe"}, true, 0.06 + 0.08/6},
		"query has target prefix":    {"recipe", []string{"recip"}, true, 0.08 + 0.08/6},
		"target contains query":      {"ecip", []string{"recipe"}, true, 0.12 + 2.0/6*0.1},
		"query contains target":      {"recipe", []string{"ecip"}, true, 0.16 + 2.0/6*0.1},
		"subsequence relation":       {"rce", []string{"recipe"}, true, 0.22 + 3.0/6*0.14},
		"no relation rejected":       {"zzz", []string{"recipe"}, false, 0},
		"empty target list rejected": {"recipe", nil, false, 0},
		"best of several targets":    {"cip", []string{"recipe", "cip"}, true, 0.02},
	}
	for name, tc := range cases {
		// Why: each row pins one relation branch so a swapped penalty
		// constant reorders token-level matches.
		t.Run(name, func(t *testing.T) {
			got, ok := bestTokenScore(tc.token, tc.targets)
			if ok != tc.wantOK {
				t.Fatalf("bestTokenScore(%q, %v) ok = %v, want %v", tc.token, tc.targets, ok, tc.wantOK)
			}
			if ok && !covnotesAlmostEqual(got, tc.want) {
				t.Fatalf("bestTokenScore(%q, %v) = %v, want ~%v", tc.token, tc.targets, got, tc.want)
			}
		})
	}
}

func TestCovnotesRelativeLengthPenalty(t *testing.T) {
	// Why: the penalty dampens long-target matches; zero-length inputs
	// must not divide by zero, and the result must never exceed scale.
	cases := map[string]struct {
		target, query string
		scale         float64
		want          float64
	}{
		"empty target is zero":     {"", "q", 0.5, 0},
		"empty query is zero":      {"target", "", 0.5, 0},
		"equal lengths are zero":   {"abc", "abc", 0.5, 0},
		"longer target":            {"abcdef", "abc", 0.08, 3.0 / 6 * 0.08},
		"longer query symmetric":   {"abc", "abcdef", 0.08, 3.0 / 6 * 0.08},
		"unicode counted in runes": {"héllo", "hé", 0.5, 3.0 / 5 * 0.5},
		"one char vs ten":          {"abcdefghij", "a", 0.08, 9.0 / 10 * 0.08},
	}
	for name, tc := range cases {
		// Why: each row pins one boundary (empty, equal, asymmetric,
		// unicode) of the penalty computation.
		t.Run(name, func(t *testing.T) {
			got := relativeLengthPenalty(tc.target, tc.query, tc.scale)
			if !covnotesAlmostEqual(got, tc.want) {
				t.Fatalf("relativeLengthPenalty(%q, %q, %v) = %v, want ~%v", tc.target, tc.query, tc.scale, got, tc.want)
			}
			if got < 0 || got > tc.scale {
				t.Fatalf("penalty %v outside [0, scale=%v]", got, tc.scale)
			}
		})
	}
}

func TestCovnotesIsSubsequence(t *testing.T) {
	// Why: isSubsequence is the loosest fuzzy tier; an off-by-one here
	// either floods results with noise or drops legitimate typos.
	cases := map[string]struct {
		query, target string
		want          bool
	}{
		"empty query is false":        {"", "abc", false},
		"identical is true":           {"abc", "abc", true},
		"scattered chars match":       {"abc", "a1b2c3", true},
		"wrong order rejected":        {"abc", "acb", false},
		"longer query rejected":       {"abcd", "abc", false},
		"unicode runes match":         {"héllo", "héllo world", true},
		"empty target rejected":       {"a", "", false},
		"single char present":         {"b", "abc", true},
		"single char absent":          {"z", "abc", false},
		"repeated chars need repeats": {"aa", "abc", false},
	}
	for name, tc := range cases {
		// Why: each row pins one subsequence edge so a greedy-match bug
		// (e.g. reusing a target rune) fails deterministically.
		t.Run(name, func(t *testing.T) {
			if got := isSubsequence(tc.query, tc.target); got != tc.want {
				t.Fatalf("isSubsequence(%q, %q) = %v, want %v", tc.query, tc.target, got, tc.want)
			}
		})
	}
}

func TestCovnotesMaxIntMinFloat(t *testing.T) {
	// Why: these tiny helpers pick extremum values inside the scorer; a
	// swapped comparison would invert every penalty comparison.
	cases := map[string]struct {
		a, b    int
		wantMax int
		fa, fb  float64
		wantMin float64
	}{
		"a greater":  {5, 3, 5, 1.5, 0.5, 0.5},
		"b greater":  {2, 7, 7, 0.25, 4.0, 0.25},
		"equal":      {4, 4, 4, 2.0, 2.0, 2.0},
		"negatives":  {-3, -9, -3, -1.5, -0.5, -1.5},
		"zero mixed": {0, 1, 1, 0, -1, -1},
	}
	for name, tc := range cases {
		// Why: both branches (a wins / b wins) plus ties must behave.
		t.Run(name, func(t *testing.T) {
			if got := maxInt(tc.a, tc.b); got != tc.wantMax {
				t.Fatalf("maxInt(%d, %d) = %d, want %d", tc.a, tc.b, got, tc.wantMax)
			}
			if got := minFloat(tc.fa, tc.fb); !covnotesAlmostEqual(got, tc.wantMin) {
				t.Fatalf("minFloat(%v, %v) = %v, want %v", tc.fa, tc.fb, got, tc.wantMin)
			}
		})
	}
}

func TestCovnotesFtsColumnQuery(t *testing.T) {
	// Why: ftsColumnQuery builds the FTS4 MATCH expression; a malformed
	// expression makes SQLite error on every literal search.
	cases := map[string]struct {
		query, column string
		want          string
	}{
		"empty query":                     {"", "tags", ""},
		"punctuation only":                {"!!!", "tags", ""},
		"single token":                    {"recipe", "tags", "tags:recipe*"},
		"two tokens OR-ed":                {"big recipe", "title", "title:big* OR title:recipe*"},
		"normalizes case and punctuation": {"Recipe!", "tags", "tags:recipe*"},
		"collapses whitespace":            {"  spaced   out  ", "tags", "tags:spaced* OR tags:out*"},
		"column name is honored":          {"soup", "title", "title:soup*"},
		"digits kept":                     {"b2", "tags", "tags:b2*"},
	}
	for name, tc := range cases {
		// Why: each row pins one construction rule (empty, single,
		// multi-token, normalization) of the MATCH expression.
		t.Run(name, func(t *testing.T) {
			if got := ftsColumnQuery(tc.query, tc.column); got != tc.want {
				t.Fatalf("ftsColumnQuery(%q, %q) = %q, want %q", tc.query, tc.column, got, tc.want)
			}
		})
	}
}

func TestCovnotesLiteralSearchBoost(t *testing.T) {
	// Why: literalSearchBoost pulls exact title/path/tag matches to the
	// top of semantic results; each boost component must keep its weight.
	cases := map[string]struct {
		query, title, path string
		tags               []string
		want               float64
	}{
		"empty query gives nothing":           {"", "T", "P", []string{"x"}, 0},
		"whitespace query gives nothing":      {"   ", "T", "P", []string{"x"}, 0},
		"exact title":                         {"recipe", "recipe", "", nil, 0.35},
		"exact title case-insensitive":        {"RECIPE", "recipe", "", nil, 0.35},
		"title contains":                      {"cip", "recipe", "", nil, 0.18},
		"exact path":                          {"recipe", "other", "recipe", nil, 0.25},
		"path contains":                       {"cip", "other", "my recipes", nil, 0.12},
		"empty path gives nothing":            {"xyz", "other", "", nil, 0},
		"exact tag early-returns":             {"tag", "other", "", []string{"tag"}, 0.25},
		"all three components stack":          {"tag", "tag", "tag", []string{"tag"}, 0.85},
		"title and tag contains":              {"cip", "recipe", "", []string{"recipe"}, 0.30},
		"first exact tag stops accumulation":  {"a", "a", "", []string{"a", "a"}, 0.60},
		"multiple containing tags accumulate": {"q", "q", "", []string{"xq", "qy"}, 0.59},
		"no relation gives nothing":           {"zzz", "other", "nothing", []string{"nope"}, 0},
	}
	for name, tc := range cases {
		// Why: each row pins one boost component or the early-return
		// semantics so a weight change shifts rankings detectably.
		t.Run(name, func(t *testing.T) {
			if got := literalSearchBoost(tc.query, tc.title, tc.path, tc.tags); !covnotesAlmostEqual(got, tc.want) {
				t.Fatalf("literalSearchBoost(%q, %q, %q, %v) = %v, want ~%v", tc.query, tc.title, tc.path, tc.tags, got, tc.want)
			}
		})
	}
}

func TestCovnotesParseSearchTypeFilter(t *testing.T) {
	// Why: the types filter restricts search to note types; duplicates
	// must collapse and output must be sorted so SQL args are stable.
	cases := map[string]struct {
		target string
		want   []string
	}{
		"no params returns nil":       {"/notes/search?q=x", nil},
		"single types value":          {"/notes/search?types=standard", []string{"standard"}},
		"comma separated sorted":      {"/notes/search?types=standard,recipe", []string{"recipe", "standard"}},
		"type and types keys merge":   {"/notes/search?type=standard&types=recipe", []string{"recipe", "standard"}},
		"duplicates collapse":         {"/notes/search?types=standard&types=standard", []string{"standard"}},
		"empty parts skipped":         {"/notes/search?types=,,", nil},
		"whitespace trimmed":          {"/notes/search?types=%20standard%20", []string{"standard"}},
		"blank after trim dropped":    {"/notes/search?types=%20", nil},
		"repeated comma values merge": {"/notes/search?types=a,b&types=b,c", []string{"a", "b", "c"}},
		"type key alone works":        {"/notes/search?type=recipe", []string{"recipe"}},
	}
	for name, tc := range cases {
		// Why: each row pins one parsing rule so a filter regression
		// (e.g. unsorted args) breaks SQL placeholder matching.
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, tc.target, nil)
			got := parseSearchTypeFilter(r)
			if len(got) != len(tc.want) {
				t.Fatalf("parseSearchTypeFilter(%q) = %v, want %v", tc.target, got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("parseSearchTypeFilter(%q) = %v, want %v", tc.target, got, tc.want)
				}
			}
		})
	}
}

func TestCovnotesBuildTypeFilterClause(t *testing.T) {
	// Why: the clause builder feeds every filtered search query; wrong
	// placeholder counts would mismatch args and error at runtime.
	cases := map[string]struct {
		alias      string
		types      []string
		wantClause string
		wantArgs   int
	}{
		"no types yields empty clause":   {"n", nil, "", 0},
		"empty slice yields empty":       {"n", []string{}, "", 0},
		"single type":                    {"n", []string{"standard"}, " AND n.type IN (?)", 1},
		"two types":                      {"n", []string{"a", "b"}, " AND n.type IN (?,?)", 2},
		"alias is honored":               {"f", []string{"a"}, " AND f.type IN (?)", 1},
		"three types three placeholders": {"n", []string{"a", "b", "c"}, " AND n.type IN (?,?,?)", 3},
	}
	for name, tc := range cases {
		// Why: each row pins placeholder count and alias substitution.
		t.Run(name, func(t *testing.T) {
			clause, args := buildTypeFilterClause(tc.alias, tc.types)
			if clause != tc.wantClause {
				t.Fatalf("clause = %q, want %q", clause, tc.wantClause)
			}
			if len(args) != tc.wantArgs {
				t.Fatalf("args = %v (len %d), want %d args", args, len(args), tc.wantArgs)
			}
			for i, a := range args {
				if a != tc.types[i] {
					t.Fatalf("args[%d] = %v, want %v", i, a, tc.types[i])
				}
			}
		})
	}
}

func TestCovnotesWantsStreamedSearch(t *testing.T) {
	// Why: streamed search is opt-in via query param or Accept header;
	// misreading either would stream (or not stream) unexpectedly.
	cases := map[string]struct {
		target string
		accept string
		want   bool
	}{
		"stream=1":              {"/notes/search?q=x&stream=1", "", true},
		"stream=true":           {"/notes/search?q=x&stream=true", "", true},
		"stream=yes":            {"/notes/search?q=x&stream=yes", "", true},
		"stream=TRUE uppercase": {"/notes/search?q=x&stream=TRUE", "", true},
		"stream=0 is off":       {"/notes/search?q=x&stream=0", "", false},
		"stream absent is off":  {"/notes/search?q=x", "", false},
		"stream=yes please no":  {"/notes/search?q=x&stream=yep", "", false},
		"ndjson accept header":  {"/notes/search?q=x", "application/x-ndjson", true},
		"accept among others":   {"/notes/search?q=x", "text/html, application/x-ndjson", true},
		"plain accept is off":   {"/notes/search?q=x", "application/json", false},
		"ndjson accept applies when stream param off": {"/notes/search?q=x&stream=0", "application/x-ndjson", true},
	}
	for name, tc := range cases {
		// Why: each row pins one opt-in signal so the streaming contract
		// with the frontend cannot silently flip.
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, tc.target, nil)
			if tc.accept != "" {
				r.Header.Set("Accept", tc.accept)
			}
			if got := wantsStreamedSearch(r); got != tc.want {
				t.Fatalf("wantsStreamedSearch(%q, accept=%q) = %v, want %v", tc.target, tc.accept, got, tc.want)
			}
		})
	}
}

func TestCovnotesUpdateSeenSearchResults(t *testing.T) {
	// Why: the seen-set dedupes streamed sections; a missed insert would
	// let the same note appear in two sections of one stream.
	seen := map[int64]bool{99: true}
	updateSeenSearchResults(seen, []SearchResult{
		{NoteSummary: NoteSummary{ID: 1}},
		{NoteSummary: NoteSummary{ID: 2}},
	})
	for _, id := range []int64{1, 2, 99} {
		if !seen[id] {
			t.Fatalf("seen set missing id %d: %v", id, seen)
		}
	}
	if len(seen) != 3 {
		t.Fatalf("seen set has %d entries, want 3", len(seen))
	}
	// Empty input must be a no-op.
	updateSeenSearchResults(seen, nil)
	if len(seen) != 3 {
		t.Fatalf("empty update changed seen set: %v", seen)
	}
}

// --- Property-based invariants (pgregory.net/rapid) ---

func TestCovnotesPropNormalizeSearchTextIdempotent(t *testing.T) {
	// Why: normalization is applied at every comparison layer; if it were
	// not idempotent, double-normalized text would compare unequal and
	// exact matches would silently break.
	rapid.Check(t, func(rt *rapid.T) {
		s := rapid.String().Draw(rt, "s")
		once := normalizeSearchText(s)
		if twice := normalizeSearchText(once); once != twice {
			rt.Fatalf("not idempotent: normalize(%q)=%q but normalize(%q)=%q", s, once, once, twice)
		}
		if once != strings.ToLower(once) {
			rt.Fatalf("output not lowercased: %q", once)
		}
		if strings.HasPrefix(once, " ") || strings.HasSuffix(once, " ") || strings.Contains(once, "  ") {
			rt.Fatalf("output has irregular spacing: %q", once)
		}
	})
}

func TestCovnotesPropFuzzyExactMatchScoresZero(t *testing.T) {
	// Why: an exact (post-normalization) match must always score 0 and be
	// accepted — the strongest possible signal; a regression here demotes
	// perfect matches below fuzzy ones.
	rapid.Check(t, func(rt *rapid.T) {
		s := rapid.String().Draw(rt, "s")
		if normalizeSearchText(s) == "" {
			return // empty normalized forms are rejected by contract
		}
		score, ok := fuzzySearchScore(s, s)
		if !ok {
			rt.Fatalf("identical input %q rejected", s)
		}
		if score != 0 {
			rt.Fatalf("identical input %q scored %v, want 0", s, score)
		}
	})
}

func TestCovnotesPropFuzzyPrefixAlwaysMatches(t *testing.T) {
	// Why: prefix containment is the second-strongest tier; if a
	// normalized prefix ever failed to match, prefix search would drop
	// legitimate partial-word queries.
	rapid.Check(t, func(rt *rapid.T) {
		q := rapid.String().Draw(rt, "q")
		suffix := rapid.String().Draw(rt, "suffix")
		target := q + suffix
		nq, nt := normalizeSearchText(q), normalizeSearchText(target)
		if nq == "" || nt == nq || !strings.HasPrefix(nt, nq) {
			return // antecedent does not hold for this draw
		}
		if _, ok := fuzzySearchScore(q, target); !ok {
			rt.Fatalf("normalized prefix %q of %q was rejected", nq, nt)
		}
	})
}

func TestCovnotesPropFuzzyAcceptedScoresAreOrdered(t *testing.T) {
	// Why: any accepted score must be non-negative and below the
	// rejection threshold semantics — a negative or huge score would
	// corrupt candidate sorting.
	rapid.Check(t, func(rt *rapid.T) {
		q := rapid.String().Draw(rt, "q")
		target := rapid.String().Draw(rt, "target")
		score, ok := fuzzySearchScore(q, target)
		if !ok {
			return
		}
		if score < 0 || score >= 1 {
			rt.Fatalf("score %v for (%q, %q) outside [0,1)", score, q, target)
		}
	})
}

func TestCovnotesPropIsSubsequenceReflexiveAndMonotonic(t *testing.T) {
	// Why: a string is always a subsequence of itself and of any
	// extension; violating either breaks the loosest fuzzy tier.
	rapid.Check(t, func(rt *rapid.T) {
		s := rapid.String().Draw(rt, "s")
		if len([]rune(s)) == 0 {
			return // empty query is false by contract
		}
		if !isSubsequence(s, s) {
			rt.Fatalf("isSubsequence(%q, %q) = false, want true (reflexive)", s, s)
		}
		extra := rapid.String().Draw(rt, "extra")
		if !isSubsequence(s, s+extra) {
			rt.Fatalf("isSubsequence(%q, %q) = false, want true (prefix extension)", s, s+extra)
		}
	})
}

func TestCovnotesPropIsSubsequenceExtensionMonotonic(t *testing.T) {
	// Why: appending characters to the target can never destroy an
	// existing subsequence match — a violation means the scan is not
	// greedy-left-to-right and misses valid typos.
	rapid.Check(t, func(rt *rapid.T) {
		q := rapid.String().Draw(rt, "q")
		target := rapid.String().Draw(rt, "target")
		if !isSubsequence(q, target) {
			return // antecedent does not hold for this draw
		}
		extra := rapid.String().Draw(rt, "extra")
		if !isSubsequence(q, target+extra) {
			rt.Fatalf("match destroyed by extension: isSubsequence(%q, %q) was true but (%q) is false", q, target, target+extra)
		}
	})
}

func TestCovnotesPropRelativeLengthPenaltySymmetricBounded(t *testing.T) {
	// Why: the penalty must treat query/target symmetrically and stay
	// within [0, scale]; asymmetry would make scoring depend on argument
	// order and corrupt rankings.
	rapid.Check(t, func(rt *rapid.T) {
		a := rapid.String().Draw(rt, "a")
		b := rapid.String().Draw(rt, "b")
		scale := rapid.Float64Range(0.001, 1).Draw(rt, "scale")
		p1 := relativeLengthPenalty(a, b, scale)
		p2 := relativeLengthPenalty(b, a, scale)
		if p1 != p2 {
			rt.Fatalf("asymmetric: penalty(%q,%q)=%v but penalty(%q,%q)=%v", a, b, p1, b, a, p2)
		}
		if p1 < 0 || p1 > scale {
			rt.Fatalf("penalty %v outside [0, %v]", p1, scale)
		}
	})
}

func TestCovnotesPropLiteralSearchBoostNonNegative(t *testing.T) {
	// Why: the boost is subtracted from distances; a negative boost would
	// inflate distances and bury exact matches.
	rapid.Check(t, func(rt *rapid.T) {
		q := rapid.String().Draw(rt, "q")
		title := rapid.String().Draw(rt, "title")
		path := rapid.String().Draw(rt, "path")
		tags := rapid.SliceOf(rapid.String()).Draw(rt, "tags")
		if b := literalSearchBoost(q, title, path, tags); b < 0 {
			rt.Fatalf("negative boost %v for query %q", b, q)
		}
		if strings.TrimSpace(q) == "" {
			if b := literalSearchBoost(q, title, path, tags); b != 0 {
				rt.Fatalf("empty query %q produced boost %v, want 0", q, b)
			}
		}
	})
}

func TestCovnotesPropFtsColumnQueryWellFormed(t *testing.T) {
	// Why: every non-empty normalized query must produce a column-scoped
	// prefix expression; a malformed expression errors the whole FTS query.
	rapid.Check(t, func(rt *rapid.T) {
		q := rapid.String().Draw(rt, "q")
		col := rapid.StringMatching(`[a-z]{1,12}`).Draw(rt, "col")
		out := ftsColumnQuery(q, col)
		if normalizeSearchText(q) == "" {
			if out != "" {
				rt.Fatalf("empty-normalizing query %q produced %q, want empty", q, out)
			}
			return
		}
		if !strings.Contains(out, col+":") {
			rt.Fatalf("query %q produced %q without column scope %q", q, out, col)
		}
		for _, tok := range strings.Fields(normalizeSearchText(q)) {
			if !strings.Contains(out, col+":"+tok+"*") {
				rt.Fatalf("token %q of query %q missing from %q", tok, q, out)
			}
		}
	})
}

func TestCovnotesPropBestTokenScoreBounded(t *testing.T) {
	// Why: accepted token scores feed averages; a score outside (0,1)
	// would break the tier ordering the scorer relies on.
	rapid.Check(t, func(rt *rapid.T) {
		token := rapid.String().Draw(rt, "token")
		targets := rapid.SliceOf(rapid.String()).Draw(rt, "targets")
		score, ok := bestTokenScore(token, targets)
		if !ok {
			return
		}
		if score <= 0 || score >= 1 {
			rt.Fatalf("score %v for token %q against %v outside (0,1)", score, token, targets)
		}
	})
}
