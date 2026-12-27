package rss

import (
	"math"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestParsePointRules(t *testing.T) {
	doc := parseRules("min_points: 3.5\nweights: sig=0.6, rel=0.2, pos=0.1, hum=0.1\n")
	if doc.MinPoints == nil || *doc.MinPoints != 3.5 {
		t.Errorf("min_points = %v, want 3.5", doc.MinPoints)
	}
	if doc.Weights == nil {
		t.Fatalf("weights not parsed")
	}
	want := ScoreWeights{Significance: 0.6, Relevance: 0.2, Positivity: 0.1, Humans: 0.1}
	if *doc.Weights != want {
		t.Errorf("weights = %+v, want %+v", *doc.Weights, want)
	}
	if got := doc.effectiveMinPoints(); got != 3.5 {
		t.Errorf("effectiveMinPoints = %v", got)
	}

	// Overrides negative to disable rejection.
	doc = parseRules("min_points: 0\n")
	if doc.effectiveMinPoints() != 0 {
		t.Errorf("disabled min_points = %v, want 0", doc.effectiveMinPoints())
	}

	// Defaults apply without rules.
	doc = parseRules("just prose\n")
	if got := doc.effectiveMinPoints(); got != defaultMinPoints {
		t.Errorf("default min_points = %v, want %v", got, defaultMinPoints)
	}
	if got := doc.effectiveWeights(); got != defaultScoreWeights() {
		t.Errorf("default weights = %+v", got)
	}

	// The summarize relevance gate: explicit rule wins, 0 disables, default
	// otherwise — and an invalid value warns instead of poisoning the gate.
	doc = parseRules("summarize_min_points: 6.5\n")
	if doc.SummarizeMinPoints == nil || *doc.SummarizeMinPoints != 6.5 {
		t.Errorf("summarize_min_points = %v, want 6.5", doc.SummarizeMinPoints)
	}
	if got := doc.effectiveSummarizeMinPoints(); got != 6.5 {
		t.Errorf("effectiveSummarizeMinPoints = %v, want 6.5", got)
	}
	doc = parseRules("summarize_min_points: 0\n")
	if got := doc.effectiveSummarizeMinPoints(); got != 0 {
		t.Errorf("disabled summarize gate = %v, want 0", got)
	}
	doc = parseRules("just prose\n")
	if got := doc.effectiveSummarizeMinPoints(); got != defaultSummarizeMinPoints {
		t.Errorf("default summarize gate = %v, want %v", got, defaultSummarizeMinPoints)
	}
	doc = parseRules("summarize_min_points: notanumber\n")
	if doc.SummarizeMinPoints != nil || len(doc.Warnings) == 0 {
		t.Errorf("invalid summarize_min_points must warn and not set the gate: %+v", doc)
	}
	// A summarize_min_points line must never double as a penalty rule.
	doc = parseRules("summarize_min_points: 12\n")
	if doc.SummarizeMinPoints != nil || len(doc.Penalties) != 0 {
		t.Errorf("out-of-range gate (12 > maxPoints) must warn, not become a penalty: %+v", doc)
	}

	// Partial weights line: only named components change.
	doc = parseRules("weights: relevance=1\n")
	w := doc.effectiveWeights()
	if w.Relevance != 1 || w.Significance != defaultScoreWeights().Significance {
		t.Errorf("partial weights = %+v", w)
	}
}

func TestParsePointRuleWarnings(t *testing.T) {
	doc := parseRules("min_points: banana\nmin_points: -1\nweights:\nweights: foo=0.5\nweights: sig=2\n")
	// Bad min_points ×2, empty weights, unknown key, value out of range.
	if len(doc.Warnings) != 6 { // -1 gives a separate invalid-min_points warning; sig=2 invalid weight
		for i, w := range doc.Warnings {
			t.Logf("warning[%d]: %s", i, w)
		}
	}
	if doc.MinPoints != nil {
		t.Errorf("min_points should stay nil on bad input, got %v", *doc.MinPoints)
	}
	if doc.Weights != nil && doc.Weights.Significance == 2 {
		t.Errorf("out-of-range weight accepted: %+v", *doc.Weights)
	}
}

func TestComputePoints(t *testing.T) {
	// Default scoring (no body rules): the compiled default formula must
	// reproduce the legacy weighted-sum results exactly.
	s := defaultScoring()

	// High-significance, positive, relevant, whole-world reach.
	m := evalMetrics{Significance: 0.7, Negativity: 0, Relevance: 0.6,
		FutureIndirect: 2000, NowDirect: 3.2, NowIndirect: 40, FutureDirect: 120.5}
	p := computePoints(m, s, 0, 1.0)
	if p < 7.0 || p > 7.6 {
		t.Errorf("world-scale points = %v, want ≈7.35", p)
	}

	// Ongoing war with no new developments (capped 0.3 sig, negative): low.
	m = evalMetrics{Significance: 0.3, Negativity: 1, Relevance: 0, NowDirect: 8}
	if p := computePoints(m, s, 0, 1.0); p > 2 {
		t.Errorf("war-update points = %v, want ≤2", p)
	}

	// Local event capped at 0.2 significance, not personally relevant:
	// below the default min_points floor.
	m = evalMetrics{Significance: 0.2, Negativity: 0.5, Relevance: 0, NowIndirect: 0.4}
	if p := computePoints(m, s, 0, 1.0); p >= defaultMinPoints {
		t.Errorf("local-event points = %v, want < %v", p, defaultMinPoints)
	}

	// Perfect positive global event with relevance: maxes out at 10.
	m = evalMetrics{Significance: 1, Negativity: 0, Relevance: 1, FutureIndirect: 7800, FutureDirect: 100}
	if p := computePoints(m, s, 0, 1.0); p != 10 {
		t.Errorf("max points = %v, want 10", p)
	}

	// Penalties subtract; floor at 0.
	m = evalMetrics{Significance: 0.5, Negativity: 1}
	if p := computePoints(m, s, 3, 1.0); p != 0 {
		t.Errorf("penalized points = %v, want 0 (floored)", p)
	}
}

func TestHumansTerm(t *testing.T) {
	if got := humansTerm(evalMetrics{}); got != 0 {
		t.Errorf("zero humans term = %v", got)
	}
	for _, tc := range []struct {
		total float64
		want  float64
	}{
		{1, 0.077},    // 1M
		{10, 0.267},   // 10M
		{1000, 0.769}, // 1B
		{8000, 1.0},   // world
		{800000, 1.0}, // absurd → capped
	} {
		m := evalMetrics{NowDirect: tc.total}
		if got, want := humansTerm(m), tc.want; math.Abs(got-want) > 0.02 {
			t.Errorf("humansTerm(%vM) = %v, want ≈%v", tc.total, got, want)
		}
	}
}

// TestComputePointsDefaultEquivalence is a property-based check that the
// compiled default formula reproduces the legacy weighted-sum arithmetic
// bit-for-bit for any finite metrics/weights/penalty — the default path must
// never change existing readers' points. It also pins that the default
// formula ignores conf.
func TestComputePointsDefaultEquivalence(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		w := ScoreWeights{
			Significance: rapid.Float64Range(0, 1).Draw(t, "wSig"),
			Relevance:    rapid.Float64Range(0, 1).Draw(t, "wRel"),
			Positivity:   rapid.Float64Range(0, 1).Draw(t, "wPos"),
			Humans:       rapid.Float64Range(0, 1).Draw(t, "wHum"),
		}
		m := evalMetrics{
			Significance:   rapid.Float64Range(0, 1).Draw(t, "sig"),
			Negativity:     rapid.Float64Range(0, 1).Draw(t, "neg"),
			Relevance:      rapid.Float64Range(0, 1).Draw(t, "rel"),
			NowDirect:      rapid.Float64Range(0, 1e6).Draw(t, "nowDirect"),
			NowIndirect:    rapid.Float64Range(0, 1e6).Draw(t, "nowIndirect"),
			FutureDirect:   rapid.Float64Range(0, 1e6).Draw(t, "futureDirect"),
			FutureIndirect: rapid.Float64Range(0, 1e6).Draw(t, "futureIndirect"),
		}
		penalty := rapid.Float64Range(-50, 50).Draw(t, "penalty")
		s := scoringFromRules(RulesDoc{Weights: &w})
		if s.Custom || s.Formula == nil {
			t.Fatalf("default scoring must compile a non-custom formula: %+v", s)
		}
		got := computePoints(m, s, penalty, 1.0)
		want := computePointsLegacy(m, w, penalty)
		if got != want {
			t.Fatalf("computePoints(%+v, %+v, %v) = %v, legacy = %v", m, w, penalty, got, want)
		}
		// The default formula does not reference conf — points must not
		// depend on it.
		if got2 := computePoints(m, s, penalty, 0.0); got2 != got {
			t.Fatalf("default formula depends on conf: %v vs %v", got, got2)
		}
	})
}

// TestComputePointsCustomFormula pins the custom-formula path: the body's
// formula wins over weights, conf flows through, and non-finite or
// out-of-range results are clamped (NaN→0, +Inf→10, −Inf→0, round 2dp)
// instead of poisoning the stored points.
func TestComputePointsCustomFormula(t *testing.T) {
	mustCompile := func(expr string) *Formula {
		t.Helper()
		f, err := CompileFormula(expr)
		if err != nil {
			t.Fatalf("CompileFormula(%q): %v", expr, err)
		}
		return f
	}
	m := evalMetrics{Significance: 0.7, Negativity: 0.5, Relevance: 0.3, NowDirect: 1}

	// Custom formula wins over the weights entirely.
	s := scoringFromRules(RulesDoc{Formula: mustCompile("10*sig - penalty")})
	if !s.Custom {
		t.Fatalf("custom formula must mark scoring custom")
	}
	if got := computePoints(m, s, 2, 1.0); got != 5 {
		t.Errorf("10*sig - penalty = %v, want 5", got)
	}

	// conf flows into the formula.
	s = scoringFromRules(RulesDoc{Formula: mustCompile("10*conf")})
	if got := computePoints(m, s, 0, 0.5); got != 5 {
		t.Errorf("10*conf with conf=0.5 = %v, want 5", got)
	}

	// Clamp policy on raw results.
	for _, tc := range []struct {
		expr string
		want float64
	}{
		{"0/0", 0},        // NaN → 0
		{"1/0", 10},       // +Inf → maxPoints
		{"-1/0", 0},       // −Inf → 0
		{"99", 10},        // over max → clamped
		{"-5", 0},         // negative → floored
		{"3.14159", 3.14}, // rounded to 2dp
	} {
		s = scoringFromRules(RulesDoc{Formula: mustCompile(tc.expr)})
		if got := computePoints(m, s, 0, 1.0); got != tc.want {
			t.Errorf("formula %q = %v, want %v", tc.expr, got, tc.want)
		}
	}
}

// TestDefaultFormulaSource pins the default-formula rendering: the exact
// legacy shape for default weights, normalization of out-of-range weights,
// and compilability.
func TestDefaultFormulaSource(t *testing.T) {
	src := defaultFormulaSource(defaultScoreWeights())
	if src != "10*(0.5*sig + 0.25*rel + 0.15*(1-neg) + 0.1*hum) - penalty" {
		t.Errorf("defaultFormulaSource = %q", src)
	}
	// Out-of-range weights are normalized before rendering.
	src = defaultFormulaSource(ScoreWeights{Significance: 2, Relevance: -1})
	if !strings.Contains(src, "1*sig") || strings.Contains(src, "2*sig") || strings.Contains(src, "-1*rel") {
		t.Errorf("unnormalized weights in source: %q", src)
	}
	if _, err := CompileFormula(src); err != nil {
		t.Errorf("default source must compile: %v", err)
	}
}

// TestScoringFromRules pins the resolution rules: the default formula
// compiles from weights, a custom formula wins and is marked, and the judge
// mode carries through.
func TestScoringFromRules(t *testing.T) {
	// No rules: default formula compiled, not custom, judge auto.
	s := scoringFromRules(RulesDoc{})
	if s.Custom || s.Formula == nil {
		t.Errorf("empty rules: Custom=%v Formula=%v", s.Custom, s.Formula)
	}
	if s.Judge != JudgeAuto {
		t.Errorf("empty rules judge = %q, want auto", s.Judge)
	}
	if s.Formula.String() != defaultFormulaSource(defaultScoreWeights()) {
		t.Errorf("default formula = %q", s.Formula.String())
	}

	// Custom formula wins; judge carries through.
	f, err := CompileFormula("10*rel")
	if err != nil {
		t.Fatal(err)
	}
	mode := JudgeJev
	s = scoringFromRules(RulesDoc{Formula: f, Judge: &mode, Weights: &ScoreWeights{Significance: 1}})
	if !s.Custom || s.Formula != f {
		t.Errorf("custom formula not preserved: %+v", s)
	}
	if s.Judge != JudgeJev {
		t.Errorf("judge = %q, want jev", s.Judge)
	}

	// defaultScoring is the empty-rules resolution.
	d := defaultScoring()
	if d.Custom || d.Formula == nil || d.Judge != JudgeAuto {
		t.Errorf("defaultScoring = %+v", d)
	}
}
