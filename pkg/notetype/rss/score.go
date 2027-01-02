package rss

import (
	"math"
	"strconv"
)

// --- Significance-evaluation points ---
//
// Classified articles carry the LLM's significance evaluation (see
// classify.go): global significance, negativity, personal relevance, and
// humans-affected counts. computePoints condenses that evaluation into one
// 0–10 "points" value that ranks the timeline; articles of an evaluated
// item scoring below the body's `min_points:` floor are rejected.
//
// The effective formula comes from the note body: a custom `formula:` rule
// (formula.go) wins, otherwise the default weighted sum
//
//	points = 10 × (wSig·significance + wRel·relevance
//	                + wPos·(1−negativity) + wHum·humansTerm) − penalty
//
// built from the `weights:` rules (rules.go); rule penalties subtract from
// the raw value.

const (
	// defaultMinPoints is the reject-below floor for evaluated items when
	// the body defines no `min_points:` rule. 0 disables points rejection.
	defaultMinPoints = 2.0

	// defaultSummarizeMinPoints is the relevance bar for the summarizer
	// pass when the body defines no `summarize_min_points:` rule: only
	// evaluated articles at/above it get an LLM digest (the upper half of
	// the scale). 0 disables the gate — every article is summarized.
	defaultSummarizeMinPoints = 5.0

	// humansTermScale is the humans-affected total (in millions) that maps
	// to humansTerm = 1.0 — roughly the living world population.
	humansTermScale = 8000

	// maxPoints is the top of the points scale (matches the legacy 0–10
	// quality rating scale).
	maxPoints = 10.0
)

// ScoreWeights are the components of the default points formula. Each weight
// is the share of the 0–10 scale its evaluation dimension contributes.
type ScoreWeights struct {
	Significance float64 `json:"significance"` // global significance 0..1
	Relevance    float64 `json:"relevance"`    // personal relevance 0..1
	Positivity   float64 `json:"positivity"`   // 1 − negativity
	Humans       float64 `json:"humans"`       // log-scaled affected-humans term
}

// defaultScoreWeights: significance carries the evaluation, personal
// relevance boosts local-interest stories, positivity rewards positive
// developments (the evaluation prompt already discounts casualty-heavy
// news inside significance — this adds a mild explicit tilt), and the
// humans-affected term adds reach.
func defaultScoreWeights() ScoreWeights {
	return ScoreWeights{Significance: 0.5, Relevance: 0.25, Positivity: 0.15, Humans: 0.10}
}

// normalize clamps every weight into [0, 1].
func (w ScoreWeights) normalize() ScoreWeights {
	w.Significance = clamp01(w.Significance)
	w.Relevance = clamp01(w.Relevance)
	w.Positivity = clamp01(w.Positivity)
	w.Humans = clamp01(w.Humans)
	return w
}

// evalMetrics is the stored evaluation of one article — the column mirror
// of the LLM output (see Classification.metrics).
type evalMetrics struct {
	Significance   float64
	Negativity     float64
	Relevance      float64
	NowDirect      float64 // millions of humans
	NowIndirect    float64
	FutureDirect   float64
	FutureIndirect float64
}

// totalAffectedHumans sums the four affected-humans dimensions.
func (m evalMetrics) totalAffectedHumans() float64 {
	return m.NowDirect + m.NowIndirect + m.FutureDirect + m.FutureIndirect
}

// humansTerm compresses millions of affected humans onto 0..1 with a log
// curve: 1M ≈ 0.10, 10M ≈ 0.23, 1000M ≈ 0.77, 8000M (world) ≈ 1.0.
func humansTerm(m evalMetrics) float64 {
	total := m.totalAffectedHumans()
	if total <= 0 {
		return 0
	}
	t := math.Log10(1+total) / math.Log10(1+humansTermScale)
	return clamp01(t)
}

// --- Scoring resolution & evaluation ---

// Scoring is the resolved scoring configuration of one reader: the effective
// formula (a custom `formula:` rule, or the default weighted sum built from
// `weights:`), whether it is custom, the weights behind the default, and the
// requested judge mode. It is built once per drain/view from the note body
// (scoringFromRules) so per-item scoring never re-parses or re-compiles.
type Scoring struct {
	Formula *Formula     // effective formula; nil only if the defensive fallback triggered
	Custom  bool         // true when the body defined a `formula:` rule
	Weights ScoreWeights // weights behind the default formula (display + fallback)
	Judge   JudgeMode    // requested judge (honored by the drain: auto/jev resolve Jev, else the LLM classifier)
}

// defaultFormulaSource renders the legacy weighted-sum formula as an
// expression string, so the default path and custom formulas share one
// evaluation code path (computePoints). Weights are normalized first;
// FormatFloat's shortest round-trip form keeps the values bit-exact.
func defaultFormulaSource(w ScoreWeights) string {
	w = w.normalize()
	f := func(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }
	return "10*(" + f(w.Significance) + "*sig + " + f(w.Relevance) + "*rel + " +
		f(w.Positivity) + "*(1-neg) + " + f(w.Humans) + "*hum) - penalty"
}

// scoringFromRules builds the effective Scoring from parsed body rules. A
// valid `formula:` rule wins (Custom=true); otherwise the default formula is
// compiled from the effective weights. A `formula:` that failed to compile
// never reaches here — rules.go warns and leaves doc.Formula nil.
func scoringFromRules(doc RulesDoc) Scoring {
	w := doc.effectiveWeights()
	s := Scoring{Weights: w, Judge: doc.effectiveJudge()}
	if doc.Formula != nil {
		s.Formula = doc.Formula
		s.Custom = true
		return s
	}
	f, err := CompileFormula(defaultFormulaSource(w))
	if err != nil {
		// Unreachable: the template is fixed and weights are normalized to
		// [0,1] — but never panic a refresh over it. Formula stays nil and
		// computePoints falls back to the legacy arithmetic path.
		return s
	}
	s.Formula = f
	return s
}

// defaultScoring is the scoring of a reader with no body rules: default
// weights, the compiled default formula, judge auto.
func defaultScoring() Scoring { return scoringFromRules(RulesDoc{}) }

// formulaVars maps stored metrics + penalty + confidence onto the formula
// inputs. conf is the item's stored confidence (1.0 on the LLM path, the
// min answer confidence on the Jev path — docs/RSSReader.md §15); the
// default formula ignores it anyway.
func formulaVars(m evalMetrics, penalty, conf float64) FormulaVars {
	return FormulaVars{
		Sig:     m.Significance,
		Neg:     m.Negativity,
		Rel:     m.Relevance,
		Hum:     humansTerm(m),
		Humans:  clampHumans(m.totalAffectedHumans()),
		Penalty: penalty,
		Conf:    conf,
	}
}

// clampPoints maps a raw formula result onto the 0–10 points scale: NaN → 0,
// negative/−Inf → 0, over-max/+Inf → maxPoints, else rounded to 2dp (the
// legacy rounding). The non-finite warning from Formula.Eval is surfaced by
// the store paths (Jev stage), not here.
func clampPoints(raw float64) float64 {
	if math.IsNaN(raw) || raw < 0 {
		return 0
	}
	if raw > maxPoints {
		return maxPoints
	}
	return math.Round(raw*100) / 100
}

// computePoints condenses an evaluation (+ rule penalty + confidence) into
// the rounded 0–10 points value stored on the item and shown in the UI,
// evaluating the reader's effective formula (custom or default).
func computePoints(m evalMetrics, s Scoring, penalty, conf float64) float64 {
	if s.Formula == nil {
		// Defensive fallback (default-formula compile failure): the legacy
		// arithmetic path, bit-identical to pre-formula behavior.
		return computePointsLegacy(m, s.Weights, penalty)
	}
	raw, _ := s.Formula.Eval(formulaVars(m, penalty, conf))
	return clampPoints(raw)
}

// computePointsLegacy is the pre-formula weighted-sum arithmetic, kept as
// the defensive fallback and as the golden reference for the equivalence
// test (default formula ≡ legacy).
func computePointsLegacy(m evalMetrics, w ScoreWeights, penalty float64) float64 {
	w = w.normalize()
	raw := maxPoints*(w.Significance*m.Significance+
		w.Relevance*m.Relevance+
		w.Positivity*(1-m.Negativity)+
		w.Humans*humansTerm(m)) - penalty
	if raw < 0 {
		return 0
	}
	if raw > maxPoints {
		return maxPoints
	}
	return math.Round(raw*100) / 100
}

// clamp01 clamps v into [0, 1].
func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// clampHumans bounds a humans-affected (millions) value into [0, 1e6]
// (1e6 millions = one trillion humans — a sanity bound against model
// hallucinations, never a meaningful limit).
func clampHumans(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1_000_000 {
		return 1_000_000
	}
	return v
}
