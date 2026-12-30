package rss

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/i5heu/MentisEterna/internal/llm"
	"github.com/i5heu/MentisEterna/pkg/notetype/llminferencer"
)

// summarizeTimeBudget bounds how long one refresh's summarize stage spends
// draining the pending-summary queue (multiple batches). It runs after the
// 8-minute evaluation budget inside the same job, so this stays lean.
const summarizeTimeBudget = 6 * time.Minute

// Clamps for model output: prompt asks for ≤ 200 words, but a stray prompt
// override must not be able to bloat the stored summary_json.
const (
	summarizeMaxLinesPerSection = 15
	summarizeMaxRunesPerLine    = 300
)

// defaultSummarizerPrompt is the built-in article-summarization prompt (a
// sibling of the significance-evaluation defaultPrompt). It compresses an
// article into telegraph-style F/O/Q lines grouped under three questions.
// Unlike the evaluation prompt it is not note-resolvable (yet) — it lives
// here as the single constant every reader uses.
const defaultSummarizerPrompt = `Please summarize the provided article in no more than 200 words.

Instructions:

- First, write a factual headline for the article: one plain, complete declarative sentence that states the article's single most important concrete fact (who did what, with names, places, and numbers as the article reports them).
- The headline must be verifiably grounded in the article — never invent or extrapolate.
- Anti-clickbait rules for the headline (binding): no teasing, no withheld information, no curiosity gaps, no questions, no "you won't believe", no ALL-CAPS words, no exclamation marks. A reader must learn the core fact from the headline alone.
- Keep the headline under 100 characters when possible; no trailing period.
- Use very short, telegraph-style language for the summary.
- Label each line with:
- F: for facts.
- O: for opinions, followed by a dash and the source.
- Q: for quotes, followed by a dash and the source.
- Organize the content under these questions:
1. What has changed in reality?
2. Why has reality changed?
3. What are the new implications?
- Use separate lines for each F:, O:, or Q: entry.
- Translate all text to English, except for German text, which should remain untranslated.
- Exclude any source links from the output.

Output Format:

Provide the response in plain text JSON (no markdown), following this schema:

{
"title": "<factual anti-clickbait headline>",
"content": {
"What has changed in reality?": [ "string", "string", "..."],
"Why has reality changed?": [ "string", "string", "..."],
"What are the new implications?": [ "string", "string", "..."]
}
}`

// summarizeContract is appended to the prompt so the output stays
// machine-readable: the JSON object ends the reply, nothing may follow it.
const summarizeContract = `

Output contract (binding): Reply with exactly ONE JSON object in the shape below — plain text, no markdown fence, nothing before or after it:
{"title": "<factual anti-clickbait headline string>", "content": {"What has changed in reality?": ["..."], "Why has reality changed?": ["..."], "What are the new implications?": ["..."]}}`

// StructuredSummary is the summarizer's parsed output: a factual anti-clickbait
// headline plus telegraph-style F/O/Q lines grouped under the prompt's three
// questions. Stored as summary_json (canonical keys, never the raw question
// strings). The title is "" on summaries predating headline generation — the
// UI falls back to the feed's original title.
type StructuredSummary struct {
	Title        string   `json:"title"`
	WhatChanged  []string `json:"what_changed"`
	Why          []string `json:"why"`
	Implications []string `json:"implications"`
}

// Empty reports whether the summary carries no lines at all (e.g. stored
// empty for items without article text).
func (s *StructuredSummary) Empty() bool {
	return s == nil || (len(s.WhatChanged) == 0 && len(s.Why) == 0 && len(s.Implications) == 0)
}

// summarizer is the summarize-pipeline seam (mirrors classifier); tests
// replace newSummarizer with a stub.
type summarizer interface {
	Summarize(system, user string) (string, error)
	BeginUse() func()
}

type llmSummarizer struct {
	client *llm.ChatClient
}

func (l llmSummarizer) Summarize(system, user string) (string, error) {
	return l.client.Complete([]llm.ChatMessage{
		{Role: "system", Content: system},
		{Role: "user", Content: user},
	})
}

// BeginUse holds the backend lease so the model is not idle-stopped mid-run.
func (l llmSummarizer) BeginUse() func() {
	return llm.BeginBackendUse(l.client)
}

// failClosedSummarizer mirrors failClosedClassifier for the summarize pass:
// every Summarize call returns the resolution error so no request ever
// leaves the machine (fail closed).
type failClosedSummarizer struct{ err error }

func (f failClosedSummarizer) Summarize(_, _ string) (string, error) { return "", f.err }
func (f failClosedSummarizer) BeginUse() func()                      { return func() {} }

// newSummarizer is the production seam for tests. It resolves through the
// app's single llm_inferencer note exactly like newClassifier does, but for
// the "rss_summarize" usage — so summaries can run on a cheaper tier than
// the evaluation. Resolution goes through the privacy guard WITH the reader
// note id (the note whose articles are being summarized): a high_private
// reader's summarization is downgraded to the local LLM — or refused when
// no local endpoint exists — the same way classification is guarded.
// {local: true} pins or no binding fall back to the config.toml feature
// client (small tier by default). On resolver failure the config client is
// used only when its endpoint is verified local; otherwise the summarizer
// fails closed (failClosedSummarizer).
var newSummarizer = func(db *sql.DB, noteID int64) summarizer {
	client, _, err := llminferencer.ResolveChatForNotes(db, "rss_summarize", noteID)
	if err == nil && client != nil {
		return llmSummarizer{client: client}
	}
	// Guarded fallback: a verified-LOCAL config client stays inside the
	// operator's trust zone even when the privacy check could not run.
	if local := llminferencer.NewConfigChatClient(db, "rss_summarize"); local != nil && !llm.ClientEndpointIsRemote(local) {
		return llmSummarizer{client: local}
	}
	if err == nil {
		err = fmt.Errorf("rss: summarize: no client resolved")
	}
	return failClosedSummarizer{err: err}
}

// summarizeUserMessage builds the user message for one article (same shape as
// the evaluation pass; the prompt itself keeps F:/O:/Q: lines link-free).
func summarizeUserMessage(title, feedName, url, content string) string {
	return classifyUserMessage(title, feedName, url, content)
}

// summaryKey normalizes a question key for matching: lowercase, punctuation
// and whitespace collapsed.
func summaryKey(k string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(k) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == ' ' || r == '_' || r == '-':
			// skip separators
		default:
			// punctuation and everything else
		}
	}
	return b.String()
}

// bucketSummaryKey maps a raw reply key to a StructuredSummary section
// ("" = unrecognized, dropped). Matching is fuzzy because models
// occasionally rephrase or lose the trailing question mark.
func bucketSummaryKey(k string) string {
	n := summaryKey(k)
	switch {
	case strings.Contains(n, "whathaschanged"):
		return "what_changed"
	case strings.Contains(n, "why"):
		return "why"
	case strings.Contains(n, "implication") || strings.Contains(n, "whatare"):
		return "implications"
	default:
		return ""
	}
}

// clipSummaryLines trims, drops empties, and clamps line count/length.
func clipSummaryLines(in []string) []string {
	out := make([]string, 0, len(in))
	for _, line := range in {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if utf8.RuneCountInString(line) > summarizeMaxRunesPerLine {
			line = string([]rune(line)[:summarizeMaxRunesPerLine]) + "…"
		}
		out = append(out, line)
		if len(out) >= summarizeMaxLinesPerSection {
			break
		}
	}
	if out == nil {
		out = []string{}
	}
	return out
}

// summaryMaxTitleRunes caps the generated headline (the prompt asks for
// ≤100 characters; the cap only guards against prompt-ignoring output).
const summaryMaxTitleRunes = 160

// clipTitle normalizes a generated headline: trim, strip one symmetric
// wrapping quote pair (models quote headlines — a single layer only, so the
// clip stays idempotent: stored → re-parsed is stable), collapse inner
// whitespace/newlines, cap the length.
func clipTitle(t string) string {
	t = strings.TrimSpace(t)
	if r := []rune(t); len(r) >= 2 && r[0] == r[len(r)-1] && strings.ContainsRune(`"'“”‘’`, r[0]) {
		t = strings.TrimSpace(string(r[1 : len(r)-1]))
	}
	t = strings.Join(strings.Fields(t), " ")
	if utf8.RuneCountInString(t) > summaryMaxTitleRunes {
		t = strings.TrimSpace(string([]rune(t)[:summaryMaxTitleRunes])) + "…"
	}
	return t
}

// parseSummary decodes the summarizer reply into the generated headline plus
// the three canonical sections. Tolerant of markdown fences and prose around
// the object (loose unmarshal), of a missing "content" wrapper (top-level
// question keys, with an optional top-level "title"), and of rephrased
// question keys — unknown keys are dropped, never fatal. A missing/empty
// title is tolerated (not a parse failure): the stored summary then carries
// no headline and the UI falls back to the feed title.
func parseSummary(raw string) (StructuredSummary, error) {
	var topLevel struct {
		Title   string                     `json:"title"`
		Content map[string]json.RawMessage `json:"content"`
	}
	if err := llm.UnmarshalLooseJSONObject(raw, &topLevel); err != nil {
		return StructuredSummary{}, fmt.Errorf("rss: summarize: parse: %w", err)
	}
	if len(topLevel.Content) == 0 {
		// Defensive: reply without the "content" wrapper — treat the whole
		// object as the question map (a top-level "title" included).
		var direct map[string]json.RawMessage
		if err := llm.UnmarshalLooseJSONObject(raw, &direct); err != nil {
			return StructuredSummary{}, fmt.Errorf("rss: summarize: parse: %w", err)
		}
		topLevel.Content = direct
	}

	var out StructuredSummary
	out.Title = clipTitle(topLevel.Title)
	for k, v := range topLevel.Content {
		var lines []string
		if json.Unmarshal(v, &lines) != nil {
			// Not a line array. The only non-array value worth recovering
			// is a headline the model nested inside "content" — unknown
			// shapes are dropped, never fatal.
			if out.Title == "" && strings.EqualFold(k, "title") {
				var t string
				if json.Unmarshal(v, &t) == nil {
					out.Title = clipTitle(t)
				}
			}
			continue
		}
		switch bucketSummaryKey(k) {
		case "what_changed":
			out.WhatChanged = clipSummaryLines(lines)
		case "why":
			out.Why = clipSummaryLines(lines)
		case "implications":
			out.Implications = clipSummaryLines(lines)
		}
	}
	if out.WhatChanged == nil {
		out.WhatChanged = []string{}
	}
	if out.Why == nil {
		out.Why = []string{}
	}
	if out.Implications == nil {
		out.Implications = []string{}
	}
	if out.Empty() {
		return StructuredSummary{}, fmt.Errorf("rss: summarize: reply carried no summary lines")
	}
	return out, nil
}

// storeSummary persists a successful summary. A summary_json of "" (empty
// struct — items without article text) is a valid "done" state.
func storeSummary(db *sql.DB, itemID int64, s StructuredSummary) error {
	_, err := storeSummaryGuarded(db, itemID, s, "")
	return err
}

// storeSummaryGuarded stores a summary only while the item is in
// expectStatus ("" disables the guard — the direct path). The batch apply
// passes "queued" so a stale in-flight result cannot overwrite an item that
// was re-pended or re-summarized meanwhile. Returns whether the row updated.
func storeSummaryGuarded(db *sql.DB, itemID int64, s StructuredSummary, expectStatus string) (bool, error) {
	js, err := json.Marshal(s)
	if err != nil {
		return false, fmt.Errorf("rss: summarize: encode item %d: %w", itemID, err)
	}
	q := `UPDATE ct_rss_items
		 SET summary_json = ?, summary_status = 'done', summary_error = ''
		 WHERE id = ?`
	args := []any{string(js), itemID}
	if expectStatus != "" {
		q += ` AND summary_status = ?`
		args = append(args, expectStatus)
	}
	res, err := db.Exec(q, args...)
	if err != nil {
		return false, fmt.Errorf("rss: summarize: store item %d: %w", itemID, err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// parseSummaryJSON decodes a stored summary_json column into a
// StructuredSummary (nil when absent or malformed).
func parseSummaryJSON(raw string) *StructuredSummary {
	if raw == "" {
		return nil
	}
	var s StructuredSummary
	if err := json.Unmarshal([]byte(raw), &s); err != nil || s.Empty() {
		return nil
	}
	return &s
}

// summarizeOnce runs one summarization attempt; invalid output is retried
// once with the parse error appended (mirrors classifyOnce).
func summarizeOnce(s summarizer, system, user string) (StructuredSummary, string, error) {
	raw, err := s.Summarize(system, user)
	if err != nil {
		return StructuredSummary{}, "", err
	}
	out, perr := parseSummary(raw)
	if perr != nil {
		retrySystem := system + fmt.Sprintf("\n\nYour previous reply was invalid: %v. Reply again correctly.", perr)
		raw2, err := s.Summarize(retrySystem, user)
		if err != nil {
			return StructuredSummary{}, raw, err
		}
		out, perr = parseSummary(raw2)
		if perr != nil {
			return StructuredSummary{}, raw2, fmt.Errorf("invalid model output: %w", perr)
		}
		return out, raw2, nil
	}
	return out, raw, nil
}

// itemForSummarize is a pending summary work row.
type itemForSummarize struct {
	ID      int64
	Title   string
	URL     string
	Content string
}

// emptySummaryJSON is the stored shape for items without article text:
// a valid "done" state carrying no lines (and no headline).
const emptySummaryJSON = `{"title":"","what_changed":[],"why":[],"implications":[]}`

// completeContentlessPending finishes every pending item of the reader that
// has no stored article text — instantly, without an LLM call and REGARDLESS
// of the relevance gate (its digest would be empty at any relevance, so
// letting it linger would only pollute the queue). Returns how many.
func completeContentlessPending(db *sql.DB, noteID int64) int {
	res, err := db.Exec(`
		UPDATE ct_rss_items
		SET summary_json = ?, summary_status = 'done', summary_error = ''
		WHERE feed_id IN (SELECT id FROM ct_rss_feeds WHERE note_id = ?)
		  AND summary_status = 'pending'
		  AND COALESCE(NULLIF(full_content, ''), feed_content, '') = ''`,
		emptySummaryJSON, noteID,
	)
	if err != nil {
		return 0
	}
	n, _ := res.RowsAffected()
	return int(n)
}

// summarizeGate resolves the reader's summarize relevance bar from the note
// body (`summarize_min_points:` rule; default defaultSummarizeMinPoints).
// Body read failure → the default, never a blocked drain.
func summarizeGate(db *sql.DB, noteID int64) float64 {
	body, err := noteBody(db, noteID)
	if err != nil {
		return defaultSummarizeMinPoints
	}
	return parseRules(body).effectiveSummarizeMinPoints()
}

// summarizeEligibleSQL is the relevance-gate WHERE fragment for summarize
// selectors (the same predicate as summarizeEligible in view.go): gate 0
// disables it (every article, the pre-gate behavior); otherwise an article
// must have a finished classification (its relevance is KNOWN) and be either
// a legacy non-evaluated row (exempt, mirroring the min_points rejection
// exemption) or score at/above the gate. A still-pending/errored/queued
// classification means no decision yet — the article waits for its
// evaluation and is summarized after it lands. Deliberately alias-free so
// it fits the aliased SELECTs and the plain UPDATE alike.
const summarizeEligibleSQL = ` AND (? = 0 OR (classify_status = 'done'
	     AND (evaluated = 0 OR (points IS NOT NULL AND points >= ?))))`

// loadPendingSummaries selects up to classifyBatchSize items awaiting
// summarization for a note, oldest first.
func loadPendingSummaries(db *sql.DB, noteID int64, gate float64) ([]itemForSummarize, error) {
	return loadPendingSummariesLimit(db, noteID, gate, classifyBatchSize)
}

// loadPendingSummariesLimit is loadPendingSummaries with a caller-supplied
// row cap (the batch submit queues the whole backlog).
func loadPendingSummariesLimit(db *sql.DB, noteID int64, gate float64, limit int) ([]itemForSummarize, error) {
	rows, err := db.Query(`
		SELECT i.id, i.title, i.url, COALESCE(NULLIF(i.full_content,''), i.feed_content, '')
		FROM ct_rss_items i
		JOIN ct_rss_feeds f ON f.id = i.feed_id
		WHERE f.note_id = ? AND i.summary_status = 'pending'`+summarizeEligibleSQL+`
		ORDER BY i.id
		LIMIT ?`, noteID, gate, gate, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("rss: summarize: load pending: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var items []itemForSummarize
	for rows.Next() {
		var it itemForSummarize
		if err := rows.Scan(&it.ID, &it.Title, &it.URL, &it.Content); err != nil {
			return nil, err
		}
		it.URL = safeURL(it.URL) // legacy rows: never embed a non-http(s) URL in the prompt
		items = append(items, it)
	}
	return items, rows.Err()
}

// summarizeProgressCount returns how many items are pending AND
// summarize-eligible for a reader (the progress total at drain start —
// it must match what the gated loaders can actually drain).
func summarizeProgressCount(db *sql.DB, noteID int64, gate float64) int {
	var n int
	_ = db.QueryRow(`
		SELECT COUNT(*) FROM ct_rss_items i
		JOIN ct_rss_feeds f ON f.id = i.feed_id
		WHERE f.note_id = ? AND i.summary_status = 'pending'`+summarizeEligibleSQL, noteID, gate, gate,
	).Scan(&n)
	return n
}

// summarizePendingItems drains the pending-summary queue for a reader, one
// LLM call per article, in batches with its own time budget. Only articles
// above the reader's summarize relevance bar (`summarize_min_points:` body
// rule, default 5.0) are summarized — below-bar articles keep waiting
// invisibly until their points change (re-evaluation / weights edit).
// Items without any stored content complete instantly with an empty summary
// (status done) so they cannot block the queue. Per-item progress streams to
// the UI under the "summarize" stage. Returns the number processed.
func summarizePendingItems(db *sql.DB, noteID int64, cfg Config) int {
	if !cfg.AutoClassify {
		return 0
	}
	// Contentless items complete instantly at any relevance — get them out
	// of the queue before counting so the progress total matches the work.
	contentless := completeContentlessPending(db, noteID)
	gate := summarizeGate(db, noteID)
	total := summarizeProgressCount(db, noteID, gate)
	if total == 0 {
		return contentless
	}

	sum := newSummarizer(db, noteID)
	if fc, ok := sum.(failClosedSummarizer); ok {
		// Fail closed: resolution failed and no verified-local fallback
		// exists — skip the drain (items stay pending) with a logged
		// warning rather than sending article content to a remote endpoint.
		log.Printf("rss: summarize: skipping reader %d: %v", noteID, fc.err)
		return contentless
	}
	release := sum.BeginUse()
	defer release()

	system := defaultSummarizerPrompt + summarizeContract
	reportEvaluationProgress(noteID, progressStageSummarize, 0, total, false)

	processed := 0
	drained := false
	deadline := time.Now().Add(summarizeTimeBudget)
	for {
		items, err := loadPendingSummaries(db, noteID, gate)
		if err != nil || len(items) == 0 {
			drained = err == nil
			break
		}
		for _, it := range items {
			var serr error
			if strings.TrimSpace(it.Content) == "" {
				// Nothing to summarize — finish instantly instead of
				// burning an LLM call (and blocking the queue forever).
				serr = storeSummary(db, it.ID, StructuredSummary{WhatChanged: []string{}, Why: []string{}, Implications: []string{}})
			} else {
				var s StructuredSummary
				s, _, serr = summarizeOnce(sum, system, summarizeUserMessage(it.Title, "", it.URL, it.Content))
				if serr == nil {
					serr = storeSummary(db, it.ID, s)
				}
			}
			if serr != nil {
				msg := serr.Error()
				if len(msg) > 500 {
					msg = msg[:500]
				}
				_, _ = db.Exec(
					`UPDATE ct_rss_items SET summary_status = 'error', summary_error = ? WHERE id = ?`,
					msg, it.ID,
				)
			}
			processed++
			reportEvaluationProgress(noteID, progressStageSummarize, processed, total, false)
		}
		if len(items) < classifyBatchSize {
			drained = true
			break
		}
		if !time.Now().Before(deadline) {
			break
		}
	}
	reportEvaluationProgress(noteID, progressStageSummarize, processed, total, drained)
	return processed + contentless
}
