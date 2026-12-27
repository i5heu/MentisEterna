package rss

import (
	"fmt"
	"strings"
	"testing"
)

// TestParseFormulaRule pins the `formula:` body rule: valid expressions
// compile into the doc, invalid ones warn and fall back (never poison
// scoring), the last rule wins, and a formula line never doubles as a
// penalty rule.
func TestParseFormulaRule(t *testing.T) {
	doc := parseRules("formula: 10*(0.6*sig + 0.4*rel) - penalty\n")
	if doc.Formula == nil {
		t.Fatalf("valid formula not parsed: %+v", doc.Warnings)
	}
	if doc.Formula.String() != "10*(0.6*sig + 0.4*rel) - penalty" {
		t.Errorf("formula source = %q", doc.Formula.String())
	}
	if len(doc.Warnings) != 0 || len(doc.Penalties) != 0 {
		t.Errorf("formula line leaked into warnings/penalties: %+v", doc)
	}

	// Invalid formula: warning + nil (the default formula applies).
	doc = parseRules("formula: 10*(\n")
	if doc.Formula != nil || len(doc.Warnings) != 1 {
		t.Errorf("invalid formula must warn and stay nil: %+v", doc)
	}

	// Empty rule warns.
	doc = parseRules("formula:\n")
	if doc.Formula != nil || len(doc.Warnings) != 1 {
		t.Errorf("empty formula must warn and stay nil: %+v", doc)
	}

	// Last formula: rule wins.
	doc = parseRules("formula: 1\nformula: 2\n")
	if doc.Formula == nil || doc.Formula.String() != "2" {
		t.Errorf("last formula must win: %+v", doc.Formula)
	}
}

// TestParseJudgeRule pins the `judge:` body rule: auto/jev/llm in any case,
// invalid values warn and fall back to auto, the last rule wins, and a judge
// line never doubles as a penalty rule.
func TestParseJudgeRule(t *testing.T) {
	for _, tc := range []struct {
		line string
		want JudgeMode
	}{
		{"judge: auto", JudgeAuto},
		{"judge: jev", JudgeJev},
		{"judge: llm", JudgeLLM},
		{"JUDGE: JEV", JudgeJev}, // prefix and value are case-insensitive
		{"judge:   llm  ", JudgeLLM},
	} {
		doc := parseRules(tc.line + "\n")
		if got := doc.effectiveJudge(); got != tc.want {
			t.Errorf("%q → judge %q, want %q", tc.line, got, tc.want)
		}
		if len(doc.Warnings) != 0 {
			t.Errorf("%q produced warnings: %v", tc.line, doc.Warnings)
		}
	}
	// Absent → auto.
	if got := parseRules("prose\n").effectiveJudge(); got != JudgeAuto {
		t.Errorf("absent judge = %q, want auto", got)
	}
	// Invalid → warning + auto fallback.
	doc := parseRules("judge: magic\n")
	if len(doc.Warnings) != 1 || doc.effectiveJudge() != JudgeAuto {
		t.Errorf("invalid judge must warn and fall back to auto: %+v", doc)
	}
	// Last rule wins.
	doc = parseRules("judge: llm\njudge: jev\n")
	if doc.effectiveJudge() != JudgeJev {
		t.Errorf("last judge must win: %q", doc.effectiveJudge())
	}
	// A judge line never doubles as a penalty rule.
	if len(doc.Penalties) != 0 {
		t.Errorf("judge line leaked into penalties: %+v", doc.Penalties)
	}
}

// TestParseTagRule pins the `tag:` vocabulary rule: lowercased, deduplicated,
// capped at maxTagRules, empty phrases warn, and tag lines never double as
// penalty rules.
func TestParseTagRule(t *testing.T) {
	doc := parseRules("tag: Cloud Computing\ntag: AI\ntag: cloud computing\n")
	if len(doc.Tags) != 2 || doc.Tags[0] != "cloud computing" || doc.Tags[1] != "ai" {
		t.Errorf("tags = %v, want [cloud computing ai] (lowercased, deduped)", doc.Tags)
	}
	if len(doc.Warnings) != 0 || len(doc.Penalties) != 0 {
		t.Errorf("tag lines leaked into warnings/penalties: %+v", doc)
	}

	// Empty phrase warns and is skipped.
	doc = parseRules("tag:\n")
	if len(doc.Tags) != 0 || len(doc.Warnings) != 1 {
		t.Errorf("empty tag must warn and be skipped: %+v", doc)
	}

	// Cap: maxTagRules tags kept, each extra one warns.
	var b strings.Builder
	for i := 0; i < maxTagRules+3; i++ {
		fmt.Fprintf(&b, "tag: t%d\n", i)
	}
	doc = parseRules(b.String())
	if len(doc.Tags) != maxTagRules {
		t.Errorf("tags capped at %d, got %d", maxTagRules, len(doc.Tags))
	}
	if len(doc.Warnings) != 3 {
		t.Errorf("over-cap tags must warn each, got %d warnings", len(doc.Warnings))
	}
}

// TestParseRulePrefixCaseInsensitive pins that every rule keyword is matched
// case-insensitively: a user typing "Formula:" or "TAG:" must get the rule,
// not a silent penalty-rule misparse (which would warn or mis-score).
func TestParseRulePrefixCaseInsensitive(t *testing.T) {
	doc := parseRules("BAN: crypto\nFORMULA: 10*sig\nJUDGE: LLM\nTAG: AI\nWEIGHTS: sig=1\nThreshold: 4\nMIN_POINTS: 3\nSUMMARIZE_MIN_POINTS: 6\n")
	if len(doc.Bans) != 1 || doc.Bans[0] != "crypto" {
		t.Errorf("bans = %v, want [crypto]", doc.Bans)
	}
	if doc.Formula == nil || doc.Formula.String() != "10*sig" {
		t.Errorf("formula = %v, want 10*sig", doc.Formula)
	}
	if doc.effectiveJudge() != JudgeLLM {
		t.Errorf("judge = %q, want llm", doc.effectiveJudge())
	}
	if len(doc.Tags) != 1 || doc.Tags[0] != "ai" {
		t.Errorf("tags = %v, want [ai]", doc.Tags)
	}
	if doc.Weights == nil || doc.Weights.Significance != 1 {
		t.Errorf("weights = %+v, want sig=1", doc.Weights)
	}
	if doc.Threshold == nil || *doc.Threshold != 4 {
		t.Errorf("threshold = %v, want 4", doc.Threshold)
	}
	if doc.effectiveMinPoints() != 3 {
		t.Errorf("min_points = %v, want 3", doc.effectiveMinPoints())
	}
	if doc.effectiveSummarizeMinPoints() != 6 {
		t.Errorf("summarize_min_points = %v, want 6", doc.effectiveSummarizeMinPoints())
	}
	if len(doc.Warnings) != 0 || len(doc.Penalties) != 0 {
		t.Errorf("case-variant rule lines leaked into warnings/penalties: %+v", doc)
	}
}
