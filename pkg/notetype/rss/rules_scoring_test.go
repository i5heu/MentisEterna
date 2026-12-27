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
