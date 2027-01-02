package rss

// Jev-judged evaluation (docs/RSSReader.md §15): the Jev decision model
// (TypeSafe AI "System One") judges articles with typed probabilistic
// questions instead of a free-generating chat LLM. One Decide call per
// article evaluates all questions in parallel against one read of the
// state; dimension values are EXPECTED VALUES computed in code over the
// returned calibrated distributions, and the item's confidence is the min
// confidence across the confidence-bearing answers.
//
// The question set is CODE-OWNED and versioned with the app (per TypeSafe's
// guidance): custom rss_prompt notes steer only the LLM fallback path. The
// reader's body `tag:` vocabulary adds one noul question per tag; the body
// `judge:` rule (auto|jev|llm) selects the backend per drain.
//
// Jev generates no text: the reflection paragraph stays empty on this path
// and tags come from the vocabulary (p ≥ 0.5 ⇒ applied). The summarizer
// pass is unchanged (chat LLM). Config lives in the llm_inferencer note's
// nested jev block; resolution goes through llminferencer.ResolveJevForNotes
// (privacy-guarded: high_private content never reaches the remote API).

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/i5heu/MentisEterna/internal/llm"
	"github.com/i5heu/MentisEterna/pkg/notetype/llminferencer"
)

// jevItemTimeout bounds one Decide call (including the client's internal
// 429/529 backoff retries) so a wedged endpoint cannot park the drain past
// its budget; the item lands in classify_status='error' and is retried on
// the next refresh.
const jevItemTimeout = 2 * time.Minute

// jevMaxDecisionsBytes caps the stored raw-distributions JSON (audit
// requirement: every raw distribution lands in decisions_json). The question
// set is bounded (7 fixed + ≤20 tag questions), so realistic payloads are a
// few KiB; the cap bounds a hostile endpoint's legend/probability maps.
const jevMaxDecisionsBytes = 64 << 10

// Question ids (code-owned).
const (
	jevQSignificance     = "significance"
	jevQNegativity       = "negativity"
	jevQRelevance        = "relevance"
	jevQNowDirect        = "affected_now_direct"
	jevQNowIndirect      = "affected_now_indirect"
	jevQFutureDirect     = "affected_future_direct"
	jevQFutureIndirect   = "affected_future_indirect"
	jevQTagPrefix        = "tag_"
	jevTagApplyThreshold = 0.5 // noul probability at/above which a vocabulary tag applies
)

// Significance: 8 ordered levels mapped to the legacy scale values
// [0, 0.1, 0.2, 0.3, 0.5, 0.7, 0.8, 1.0] (docs/RSSReader.md §15.3).
var jevSignificanceLevels = []string{"none", "minimal", "low", "moderate", "noticeable", "high", "very_high", "maximum"}
var jevSignificanceValues = []float64{0, 0.1, 0.2, 0.3, 0.5, 0.7, 0.8, 1.0}

// Personal relevance: 5 ordered levels mapped to [0, 0.3, 0.6, 0.8, 1.0].
var jevRelevanceLevels = []string{"none", "mild", "high", "very_high", "extreme"}
var jevRelevanceValues = []float64{0, 0.3, 0.6, 0.8, 1.0}

// Humans affected: 6 options mapped to millions
// [0, 0.001, 1, 100, 1000, 8000] (thousands = 0.001 million).
var jevAffectedOptions = map[string]string{
	"none":                 "No humans affected",
	"thousands":            "Thousands of humans (about 10^3)",
	"millions":             "Millions of humans (about 10^6)",
	"hundreds_of_millions": "Hundreds of millions of humans (about 10^8)",
	"billions":             "Billions of humans (about 10^9)",
	"everyone":             "Effectively everyone (about 8 billion)",
}
var jevAffectedValues = map[string]float64{
	"none":                 0,
	"thousands":            0.001,
	"millions":             1,
	"hundreds_of_millions": 100,
	"billions":             1000,
	"everyone":             8000,
}

// Code-owned question instructions (versioned with the app). The relevance
// instructions carry the personal context moved from the default LLM prompt
// (Germany/EU, cloud/Go/distributed systems, medical breakthroughs).
const (
	jevSignificanceInstructions = `Rate the GLOBAL significance of the event described in the article for humanity (society, economy, politics, long-term trends) on the given ordered scale: none (no impact), minimal (local, negligible), low (small community), moderate (limited discussion, ≥10000 humans affected), noticeable (national attention, possible policy consideration), high (societal shifts, major advancements, direct implications for all humans), very_high (transformative change with long-lasting positive effects), maximum (profound far-reaching consequences reshaping society or species-level risk). Prioritize positive developments and scientific advancements; heavily negative or casualty-heavy news scores commensurately lower; ongoing wars without major new developments cap at moderate; localized events cap at low. Be conservative when uncertain.`
	jevNegativityInstructions = `Is the event described in the article net-negative or harmful for humanity overall (as opposed to neutral or net-positive)? Answer with the probability that it is net-negative.`
	jevRelevanceInstructions = `Rate how PERSONALLY relevant the event is to the user on the given ordered scale: none (no plausible effect), mild (interesting but unlikely to change her life or work), high (likely impacts her work, health, or EU/Germany context), very_high (strong near-term impact on health, safety, or core technical domain), extreme (major EU/Germany policy changes directly affecting her). Personal context: she lives in Germany (Europe/Berlin); EU context matters most. Work & interests: cloud engineering, Go, distributed systems, databases, DevOps/CI, LLM infrastructure and moderation tooling. Relevance boosters: medical/health breakthroughs with practical human impact; technical advances in software/cloud/distributed systems/AI tooling; EU/Germany laws, regulations, safety, healthcare, or major economic changes. Relevance reducers: US-only domestic politics/culture without a concrete impact pathway to Germany/EU (keep at mild or below). ADHD-related life-management topics count when actionable health/therapy/clinical advances or major healthcare-access policy changes are involved. Be conservative; if unclear, score lower.`
	jevAffectedNowDirectInstructions = `How many humans are ALREADY directly affected by the event (primary, first-order effects happening now or in the past: legal status changes, access/denial of a service, medical outcomes, job loss/gain, displacement, direct financial transfers, direct safety/health exposure)? Pick the order of magnitude.`
	jevAffectedNowIndirectInstructions = `How many humans are ALREADY indirectly affected by the event (secondary, downstream effects propagating through systems — prices, availability, public services, norms — happening now or in the past)? Pick the order of magnitude.`
	jevAffectedFutureDirectInstructions = `How many humans could POTENTIALLY be directly affected in the future (plausible but not yet realized, contingent on adoption, enforcement, or scaling)? Pick the order of magnitude.`
	jevAffectedFutureIndirectInstructions = `How many humans could POTENTIALLY be indirectly affected in the future (downstream effects not yet realized)? Pick the order of magnitude. Only count broad "everyone might be affected someday" claims when the article describes a concrete mechanism.`
)

// jevQuestionSet is the code-owned question set for one drain: the fixed
// dimension questions plus one noul question per body `tag:` vocabulary
// entry. TagIDs maps tag question id → tag phrase for extraction.
type jevQuestionSet struct {
	Questions map[string]llm.JevQuestion
	TagIDs    map[string]string
}

// jevTagSlug renders a tag phrase as a question-id suffix (lowercase
// alnum/underscore); collisions between distinct phrases are disambiguated
// by buildJevQuestionSet with a numeric suffix.
func jevTagSlug(tag string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(tag) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	s := strings.Trim(b.String(), "_")
	if s == "" {
		s = "tag"
	}
	return s
}

// buildJevQuestionSet builds the code-owned question set for a drain,
// including one noul question per vocabulary tag (capped at maxTagRules by
// the rules parser).
func buildJevQuestionSet(tags []string) *jevQuestionSet {
	qs := &jevQuestionSet{
		Questions: map[string]llm.JevQuestion{
			jevQSignificance:   llm.JevScore(jevSignificanceInstructions, jevSignificanceLevels),
			jevQNegativity:     llm.JevNoul(jevNegativityInstructions),
			jevQRelevance:      llm.JevScore(jevRelevanceInstructions, jevRelevanceLevels),
			jevQNowDirect:      llm.JevChoice(jevAffectedNowDirectInstructions, jevAffectedOptions),
			jevQNowIndirect:    llm.JevChoice(jevAffectedNowIndirectInstructions, jevAffectedOptions),
			jevQFutureDirect:   llm.JevChoice(jevAffectedFutureDirectInstructions, jevAffectedOptions),
			jevQFutureIndirect: llm.JevChoice(jevAffectedFutureIndirectInstructions, jevAffectedOptions),
		},
		TagIDs: map[string]string{},
	}
	for _, tag := range tags {
		id := jevQTagPrefix + jevTagSlug(tag)
		for n := 2; ; n++ {
			if _, dup := qs.TagIDs[id]; !dup {
				break
			}
			id = fmt.Sprintf("%s%s_%d", jevQTagPrefix, jevTagSlug(tag), n)
		}
		qs.TagIDs[id] = tag
		qs.Questions[id] = llm.JevNoul(fmt.Sprintf("Is this article substantially about %q?", tag))
	}
	return qs
}

// tagVocabulary reads the reader's body `tag:` vocabulary (the Jev path's
// tag source; empty on a body read error — same degradation as the rules
// parsing elsewhere).
func tagVocabulary(db *sql.DB, noteID int64) []string {
	body, err := noteBody(db, noteID)
	if err != nil {
		return nil
	}
	return parseRules(body).Tags
}

// jevEvaluation is one article's extracted Jev judgment: the expected-value
// metrics, the composite confidence, the applied vocabulary tags, and the
// raw answer distributions for the audit column.
type jevEvaluation struct {
	Metrics    evalMetrics
	Confidence float64
	Tags       []string
	Decisions  json.RawMessage
}

// expectedScoreValue computes the expected value of a score answer over the
// level values: Σ pᵢ·vᵢ over the per-level probabilities (keyed by level
// index as strings), defensively normalized by the probability mass. When
// no probabilities are present, the answer's expected level index is
// interpolated over the values. Missing everything → 0.
func expectedScoreValue(ans llm.JevAnswer, values []float64) float64 {
	sum, mass := 0.0, 0.0
	for i, v := range values {
		p, ok := ans.Probabilities[strconv.Itoa(i)]
		if !ok || p <= 0 {
			continue
		}
		sum += p * v
		mass += p
	}
	if mass > 0 {
		return sum / mass
	}
	if ans.Score != nil {
		idx := *ans.Score
		if idx < 0 {
			idx = 0
		}
		if max := float64(len(values) - 1); idx > max {
			idx = max
		}
		lo := int(math.Floor(idx))
		hi := int(math.Ceil(idx))
		frac := idx - float64(lo)
		return values[lo]*(1-frac) + values[hi]*frac
	}
	return 0
}

// expectedChoiceValue computes the expected value of a choice answer over
// the option values (millions): Σ pₒ·vₒ over the per-option probabilities,
// defensively normalized. Fallback: the argmax choice's value. Missing
// everything → 0.
func expectedChoiceValue(ans llm.JevAnswer, values map[string]float64) float64 {
	sum, mass := 0.0, 0.0
	for opt, v := range values {
		p, ok := ans.Probabilities[opt]
		if !ok || p <= 0 {
			continue
		}
		sum += p * v
		mass += p
	}
	if mass > 0 {
		return sum / mass
	}
	if ans.Choice != "" {
		if v, ok := values[ans.Choice]; ok {
			return v
		}
	}
	return 0
}

// extractJevEvaluation converts one Decide response into the stored
// evaluation: expected values over the calibrated distributions, confidence
// = min across the confidence-bearing answers (score/choice carry
// confidence; noul does not; default 1.0 when none), and vocabulary tags
// applied at p ≥ 0.5. Every raw distribution is retained in Decisions.
func extractJevEvaluation(resp *llm.JevResponse, qs *jevQuestionSet) (*jevEvaluation, error) {
	if resp == nil {
		return nil, fmt.Errorf("rss: jev: empty response")
	}
	ev := &jevEvaluation{Confidence: 1.0, Tags: []string{}}
	answers := resp.Answers

	ev.Metrics.Significance = clamp01(expectedScoreValue(answers[jevQSignificance], jevSignificanceValues))
	if ans, ok := answers[jevQNegativity]; ok && ans.Noul != nil {
		ev.Metrics.Negativity = clamp01(*ans.Noul)
	}
	ev.Metrics.Relevance = clamp01(expectedScoreValue(answers[jevQRelevance], jevRelevanceValues))
	ev.Metrics.NowDirect = clampHumans(expectedChoiceValue(answers[jevQNowDirect], jevAffectedValues))
	ev.Metrics.NowIndirect = clampHumans(expectedChoiceValue(answers[jevQNowIndirect], jevAffectedValues))
	ev.Metrics.FutureDirect = clampHumans(expectedChoiceValue(answers[jevQFutureDirect], jevAffectedValues))
	ev.Metrics.FutureIndirect = clampHumans(expectedChoiceValue(answers[jevQFutureIndirect], jevAffectedValues))

	// Composite confidence: min across confidence-bearing answers.
	confSet := false
	for _, ans := range answers {
		if ans.Confidence == nil {
			continue
		}
		c := clamp01(*ans.Confidence)
		if !confSet || c < ev.Confidence {
			ev.Confidence = c
		}
		confSet = true
	}

	// Vocabulary tags: one noul question per tag, applied at p ≥ 0.5.
	for id, tag := range qs.TagIDs {
		ans, ok := answers[id]
		if !ok || ans.Noul == nil {
			continue
		}
		if *ans.Noul >= jevTagApplyThreshold {
			ev.Tags = append(ev.Tags, tag)
		}
	}

	// Raw distributions for the audit column (bounded).
	raw, err := json.Marshal(answers)
	if err != nil {
		return nil, fmt.Errorf("rss: jev: marshal decisions: %w", err)
	}
	if len(raw) > jevMaxDecisionsBytes {
		raw = []byte(`{"truncated":"decisions exceeded the size cap"}`)
	}
	ev.Decisions = json.RawMessage(raw)
	return ev, nil
}

// decideJevItem runs one article through the Jev decision model: the state
// is {title, url, content} (content capped at classifyMaxRunes like the LLM
// path; the URL was safeURL'd at load). The feed name is not selected by the
// pending-items query (the LLM drain passes it empty too).
func decideJevItem(jc *llm.JevClient, qs *jevQuestionSet, it itemForClassify) (*jevEvaluation, error) {
	content := it.Content
	if content == "" {
		content = "(no content available)"
	}
	if utf8.RuneCountInString(content) > classifyMaxRunes {
		content = string([]rune(content)[:classifyMaxRunes]) + "…"
	}
	state := map[string]any{
		"title":   it.Title,
		"feed":    "",
		"url":     it.URL,
		"content": content,
	}
	ctx, cancel := context.WithTimeout(context.Background(), jevItemTimeout)
	defer cancel()
	resp, err := jc.Decide(ctx, state, qs.Questions)
	if err != nil {
		return nil, err
	}
	return extractJevEvaluation(resp, qs)
}

// storeJevClassification persists one Jev judgment: the same evaluation
// columns the LLM path writes, with the expected values, points via the
// reader's effective formula (confidence included), evaluated=1, reflection
// CLEARED (Jev generates no text), tags_json from the vocabulary, and the
// Jev-specific columns (decisions_json, confidence, judge='jev',
// prompt_note_id=0 — the question set is code-owned, no prompt note
// involved). Re-evaluation overwrites the columns — the current judge owns
// them, same semantics as the LLM path.
func storeJevClassification(db *sql.DB, itemID int64, ev *jevEvaluation, s Scoring, penalty float64) error {
	tagsJSON, err := json.Marshal(ev.Tags)
	if err != nil || len(tagsJSON) == 0 {
		tagsJSON = []byte("[]")
	}
	points := computePoints(ev.Metrics, s, penalty, ev.Confidence)
	_, err = db.Exec(`UPDATE ct_rss_items
		 SET category = '', summary = '', tags_json = ?, quality = 0,
		     significance = ?, negativity = ?, personal_relevance = ?,
		     affected_now_direct = ?, affected_now_indirect = ?,
		     affected_future_direct = ?, affected_future_indirect = ?,
		     reflection = '', points = ?, evaluated = 1,
		     classify_status = 'done', classify_error = '', prompt_note_id = 0,
		     decisions_json = ?, confidence = ?, judge = 'jev'
		 WHERE id = ?`,
		string(tagsJSON),
		ev.Metrics.Significance, ev.Metrics.Negativity, ev.Metrics.Relevance,
		ev.Metrics.NowDirect, ev.Metrics.NowIndirect,
		ev.Metrics.FutureDirect, ev.Metrics.FutureIndirect,
		points, string(ev.Decisions), ev.Confidence, itemID,
	)
	if err != nil {
		return fmt.Errorf("rss: jev: store item %d: %w", itemID, err)
	}
	return nil
}

// jevDrainClient resolves the Jev client for one reader drain per the
// requested judge mode (docs/RSSReader.md §15.4). It returns nil when the
// LLM path applies: judge: llm, or no resolvable Jev binding (auto falls
// back silently; jev falls back with a warning). The returned string is a
// warning worth logging — the view surfaces the same status to the user.
// Resolution is privacy-guarded: high_private reader/prompt notes refuse
// Jev (remote) and the drain falls back to the local LLM path.
func jevDrainClient(db *sql.DB, noteID, promptNoteID int64, requested JudgeMode) (*llm.JevClient, string) {
	if requested == JudgeLLM {
		return nil, ""
	}
	jc, res, err := llminferencer.ResolveJevForNotes(db, "rss_classify", noteID, promptNoteID)
	if err == nil && jc != nil {
		return jc, res.Warning
	}
	if requested == JudgeJev {
		reason := "no {jev: true} binding with a stored key on the llm_inferencer note"
		switch {
		case err != nil:
			reason = err.Error()
		case res.Warning != "":
			reason = res.Warning
		}
		return nil, fmt.Sprintf("judge: jev requested but no Jev client resolves (%s) — falling back to the LLM classifier", reason)
	}
	// auto: silent fallback, but surface a privacy downgrade warning.
	return nil, res.Warning
}

// classifyPendingItemsJev drains the pending evaluation queue on the Jev
// path: one Decide call per item, sequential, with the same progress stream
// and time budget as the LLM drain (70–500 ms/call fits the 8-minute
// budget). API errors land in classify_status='error' (retried on the next
// refresh; the client retries 429/529 internally with backoff).
func classifyPendingItemsJev(db *sql.DB, noteID int64, jc *llm.JevClient, scoring Scoring) int {
	qs := buildJevQuestionSet(tagVocabulary(db, noteID))

	total := classifyProgressCount(db, noteID)
	if total == 0 {
		return 0
	}
	reportEvaluationProgress(noteID, progressStageEvaluate, 0, total, false)

	processed := 0
	drained := false
	deadline := time.Now().Add(classifyTimeBudget)
	for {
		items, err := loadPendingItems(db, noteID)
		if err != nil || len(items) == 0 {
			drained = err == nil
			break
		}
		for _, it := range items {
			ev, err := decideJevItem(jc, qs, it)
			if err != nil {
				msg := err.Error()
				if len(msg) > 500 {
					msg = msg[:500]
				}
				_, _ = db.Exec(
					`UPDATE ct_rss_items SET classify_status = 'error', classify_error = ? WHERE id = ?`,
					msg, it.ID,
				)
			} else if err := storeJevClassification(db, it.ID, ev, scoring, it.Penalty); err != nil {
				_, _ = db.Exec(
					`UPDATE ct_rss_items SET classify_status = 'error', classify_error = ? WHERE id = ?`,
					err.Error(), it.ID,
				)
			}
			processed++
			reportEvaluationProgress(noteID, progressStageEvaluate, processed, total, false)
		}
		if len(items) < classifyBatchSize {
			drained = true
			break
		}
		if !time.Now().Before(deadline) {
			break
		}
	}
	reportEvaluationProgress(noteID, progressStageEvaluate, processed, total, drained)
	return processed
}

// logJevDrainWarning logs a drain-level judge warning (requested jev but
// unresolvable, or a privacy downgrade) — the view surfaces the same status.
func logJevDrainWarning(noteID int64, warn string) {
	if warn != "" {
		log.Printf("rss: classify: reader %d: %s", noteID, warn)
	}
}
