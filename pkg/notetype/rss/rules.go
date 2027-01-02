package rss

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// maxRuleOccurrences caps per-phrase occurrence counting so one pathological
// article cannot consume the entire score budget.
const maxRuleOccurrences = 10

// PenaltyEntry is one applied rule, for UI tooltips and auditability.
type PenaltyEntry struct {
	Phrase      string  `json:"phrase"`
	Points      float64 `json:"points"`
	Occurrences int     `json:"occurrences"`
}

// RulePenalty is one penalty-mapped phrase.
type RulePenalty struct {
	phrase string  // lower-cased match phrase
	points float64 // per occurrence (may be negative)
}

// JudgeMode selects which backend judges a reader's articles (body rule
// `judge:`, docs/RSSReader.md §15.4): auto = Jev when the llm_inferencer
// note yields a resolvable jev binding, else the LLM classifier; jev = Jev
// with an LLM fallback + view warning when unresolvable; llm = the chat-LLM
// classifier.
type JudgeMode string

const (
	JudgeAuto JudgeMode = "auto" // Jev when resolvable, else the LLM classifier
	JudgeJev  JudgeMode = "jev"  // the Jev decision model (fallback: LLM + warning)
	JudgeLLM  JudgeMode = "llm"  // the chat-LLM classifier
)

// maxTagRules caps the `tag:` vocabulary (one noul question per tag on the
// Jev path — bounded so one note cannot explode the question list).
const maxTagRules = 20

// RulesDoc is the parsed point rules body of a reader note.
type RulesDoc struct {
	Bans               []string
	Penalties          []RulePenalty
	Threshold          *float64      // explicit `threshold: N` override (nil when absent)
	MinPoints          *float64      // explicit `min_points: N` override (nil when absent)
	SummarizeMinPoints *float64      // explicit `summarize_min_points: N` override (nil when absent)
	Weights            *ScoreWeights // explicit `weights:` overrides (nil when absent)
	Formula            *Formula      // compiled `formula:` expression (nil = absent or invalid → default)
	Judge              *JudgeMode    // explicit `judge:` override (nil when absent → auto)
	Tags               []string      // `tag:` vocabulary (lowercased, deduplicated, capped)
	Warnings           []string      // rule-shaped lines that failed to parse
}

// parseRules parses rule lines from a reader note's body. The body is user
// space: lines that don't look like rules (plain prose, comments, blanks)
// are ignored silently; rule-shaped lines that fail to parse are collected
// into Warnings and surfaced in the view.
func parseRules(body string) RulesDoc {
	var doc RulesDoc
	for lineNo, rawLine := range strings.Split(body, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		lower := strings.ToLower(line)

		switch {
		case strings.HasPrefix(lower, "ban:"):
			phrase := strings.TrimSpace(line[len("ban:"):])
			if phrase == "" {
				doc.Warnings = append(doc.Warnings, fmt.Sprintf("line %d: empty ban phrase", lineNo+1))
				continue
			}
			doc.Bans = append(doc.Bans, strings.ToLower(phrase))

		case strings.HasPrefix(lower, "threshold:"):
			raw := strings.TrimSpace(line[len("threshold:"):])
			v, err := strconv.ParseFloat(raw, 64)
			if err != nil || v < 0 {
				doc.Warnings = append(doc.Warnings, fmt.Sprintf("line %d: invalid threshold %q", lineNo+1, raw))
				continue
			}
			doc.Threshold = &v

		case strings.HasPrefix(lower, "min_points:"):
			raw := strings.TrimSpace(line[len("min_points:"):])
			v, err := strconv.ParseFloat(raw, 64)
			if err != nil || v < 0 || v > maxPoints {
				doc.Warnings = append(doc.Warnings, fmt.Sprintf("line %d: invalid min_points %q", lineNo+1, raw))
				continue
			}
			doc.MinPoints = &v

		case strings.HasPrefix(lower, "summarize_min_points:"):
			raw := strings.TrimSpace(line[len("summarize_min_points:"):])
			v, err := strconv.ParseFloat(raw, 64)
			if err != nil || v < 0 || v > maxPoints {
				doc.Warnings = append(doc.Warnings, fmt.Sprintf("line %d: invalid summarize_min_points %q", lineNo+1, raw))
				continue
			}
			doc.SummarizeMinPoints = &v

		case strings.HasPrefix(lower, "weights:"):
			doc.parseWeightsRule(lineNo+1, line[len("weights:"):])

		case strings.HasPrefix(lower, "formula:"):
			// Custom scoring expression (formula.go). Compiled immediately so
			// a malformed formula warns here and falls back to the default —
			// it must never poison scoring. Last formula: rule wins.
			raw := strings.TrimSpace(line[len("formula:"):])
			if raw == "" {
				doc.Warnings = append(doc.Warnings, fmt.Sprintf("line %d: empty formula rule", lineNo+1))
				continue
			}
			f, err := CompileFormula(raw)
			if err != nil {
				doc.Warnings = append(doc.Warnings, fmt.Sprintf("line %d: invalid formula: %v", lineNo+1, err))
				continue
			}
			doc.Formula = f

		case strings.HasPrefix(lower, "judge:"):
			// Which backend judges articles: auto | jev | llm (docs/RSSReader.md
			// §15). Invalid values warn and fall back to auto. Last wins.
			raw := strings.ToLower(strings.TrimSpace(line[len("judge:"):]))
			switch JudgeMode(raw) {
			case JudgeAuto, JudgeJev, JudgeLLM:
				mode := JudgeMode(raw)
				doc.Judge = &mode
			default:
				doc.Warnings = append(doc.Warnings, fmt.Sprintf("line %d: invalid judge %q (want auto, jev or llm)", lineNo+1, raw))
			}

		case strings.HasPrefix(lower, "tag:"):
			// Tag vocabulary for the Jev path: one noul question per tag.
			// Lowercased, deduplicated, capped at maxTagRules.
			phrase := strings.ToLower(strings.TrimSpace(line[len("tag:"):]))
			if phrase == "" {
				doc.Warnings = append(doc.Warnings, fmt.Sprintf("line %d: empty tag phrase", lineNo+1))
				continue
			}
			if len(doc.Tags) >= maxTagRules {
				doc.Warnings = append(doc.Warnings, fmt.Sprintf("line %d: too many tag rules (max %d), ignoring %q", lineNo+1, maxTagRules, phrase))
				continue
			}
			dup := false
			for _, t := range doc.Tags {
				if t == phrase {
					dup = true
					break
				}
			}
			if !dup {
				doc.Tags = append(doc.Tags, phrase)
			}

		default:
			// Penalty: "<phrase>: <number>" — split at the LAST colon so
			// phrases containing colons (URLs etc.) work.
			idx := strings.LastIndex(line, ":")
			if idx <= 0 || idx == len(line)-1 {
				continue // ordinary prose, not a rule
			}
			phrase := strings.TrimSpace(line[:idx])
			points, err := strconv.ParseFloat(strings.TrimSpace(line[idx+1:]), 64)
			if err != nil {
				// Looked like a rule but is not — warn, don't ignore.
				doc.Warnings = append(doc.Warnings, fmt.Sprintf("line %d: invalid points %q", lineNo+1, strings.TrimSpace(line[idx+1:])))
				continue
			}
			if phrase == "" {
				doc.Warnings = append(doc.Warnings, fmt.Sprintf("line %d: empty phrase", lineNo+1))
				continue
			}
			doc.Penalties = append(doc.Penalties, RulePenalty{phrase: strings.ToLower(phrase), points: points})
		}
	}
	return doc
}

// parseWeightsRule parses a `weights: significance=0.5, relevance=0.25,
// positivity=0.15, humans=0.10` line. Keys are matched leniently (sig / rel /
// pos / hum aliases) and each line only overrides the components it names —
// unspecified components keep the defaults. Unknown keys and malformed
// values collect into Warnings.
func (doc *RulesDoc) parseWeightsRule(lineNo int, raw string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		doc.Warnings = append(doc.Warnings, fmt.Sprintf("line %d: empty weights rule", lineNo))
		return
	}
	if doc.Weights == nil {
		w := defaultScoreWeights()
		doc.Weights = &w
	}
	for _, kv := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t'
	}) {
		idx := strings.Index(kv, "=")
		if idx <= 0 {
			doc.Warnings = append(doc.Warnings, fmt.Sprintf("line %d: invalid weights pair %q", lineNo, kv))
			continue
		}
		key := strings.ToLower(strings.TrimSpace(kv[:idx]))
		val, err := strconv.ParseFloat(strings.TrimSpace(kv[idx+1:]), 64)
		if err != nil || val < 0 || val > 1 {
			doc.Warnings = append(doc.Warnings, fmt.Sprintf("line %d: invalid weight for %q", lineNo, key))
			continue
		}
		switch key {
		case "significance", "sig":
			doc.Weights.Significance = val
		case "relevance", "rel":
			doc.Weights.Relevance = val
		case "positivity", "pos":
			doc.Weights.Positivity = val
		case "humans", "hum":
			doc.Weights.Humans = val
		default:
			doc.Warnings = append(doc.Warnings, fmt.Sprintf("line %d: unknown weight key %q", lineNo, key))
		}
	}
}

// effectiveMinPoints resolves the points floor for evaluated items: an
// explicit rules-body `min_points:` wins; otherwise the built-in default.
// 0 disables points-based rejection.
func (doc RulesDoc) effectiveMinPoints() float64 {
	if doc.MinPoints != nil {
		return *doc.MinPoints
	}
	return defaultMinPoints
}

// effectiveSummarizeMinPoints resolves the relevance bar for the summarizer
// pass: an explicit rules-body `summarize_min_points:` wins; otherwise the
// built-in default. 0 disables the gate (every article is summarized, the
// pre-gate behavior).
func (doc RulesDoc) effectiveSummarizeMinPoints() float64 {
	if doc.SummarizeMinPoints != nil {
		return *doc.SummarizeMinPoints
	}
	return defaultSummarizeMinPoints
}

// effectiveWeights resolves the points formula weights: rules-body
// `weights:` overrides win; otherwise the built-in defaults apply.
func (doc RulesDoc) effectiveWeights() ScoreWeights {
	if doc.Weights != nil {
		return doc.Weights.normalize()
	}
	return defaultScoreWeights()
}

// effectiveJudge resolves the judge mode: an explicit `judge:` rule wins;
// otherwise auto (Jev when resolvable, else the LLM classifier).
func (doc RulesDoc) effectiveJudge() JudgeMode {
	if doc.Judge != nil {
		return *doc.Judge
	}
	return JudgeAuto
}

// RulesResult is the scoring outcome for one article.
type RulesResult struct {
	Score   float64        `json:"score"`
	Banned  bool           `json:"banned"`
	Entries []PenaltyEntry `json:"entries"`
}

// effectiveThreshold resolves the rejection threshold: an explicit rules-body
// `threshold:` wins over the feed config; 0 disables score rejection.
func (doc RulesDoc) effectiveThreshold(configured float64) float64 {
	if doc.Threshold != nil {
		return *doc.Threshold
	}
	return configured
}

// applyRules scores an article's title + content against the rules.
func applyRules(doc RulesDoc, title, content string) RulesResult {
	text := strings.ToLower(title + "\n" + content)
	res := RulesResult{Entries: []PenaltyEntry{}}

	for _, ban := range doc.Bans {
		if strings.Contains(text, ban) {
			res.Banned = true
			break
		}
	}

	for _, pen := range doc.Penalties {
		occurrences := 0
		if strings.Contains(text, pen.phrase) {
			occurrences = countOccurrences(text, pen.phrase)
			if occurrences > maxRuleOccurrences {
				occurrences = maxRuleOccurrences
			}
		}
		if occurrences == 0 {
			continue
		}
		res.Entries = append(res.Entries, PenaltyEntry{
			Phrase:      pen.phrase,
			Points:      pen.points,
			Occurrences: occurrences,
		})
		res.Score += pen.points * float64(occurrences)
	}
	return res
}

// countOccurrences counts non-overlapping case-insensitive substring hits.
func countOccurrences(haystack, needle string) int {
	count := 0
	for from := 0; ; {
		idx := strings.Index(haystack[from:], needle)
		if idx < 0 {
			break
		}
		count++
		from += idx + len(needle)
	}
	return count
}

// penaltyJSONString serializes rule entries for the penalty_json column.
func penaltyJSONString(entries []PenaltyEntry) string {
	if entries == nil {
		entries = []PenaltyEntry{}
	}
	b, err := json.Marshal(entries)
	if err != nil {
		return "[]"
	}
	return string(b)
}
