package rss

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"unicode/utf8"

	"github.com/i5heu/MentisEterna/internal/notebody"
	"github.com/i5heu/MentisEterna/pkg/notetype"
)

// actionReclassify synchronously re-runs the LLM evaluation for one article
// using the currently-scoped prompt.
func (p *Plugin) actionReclassify(ctx context.Context, db *sql.DB, noteID int64, params json.RawMessage) (any, error) {
	var pr struct {
		ItemID int64 `json:"item_id"`
	}
	if err := json.Unmarshal(params, &pr); err != nil {
		return nil, &notetype.BadRequestError{Message: fmt.Sprintf("rss: invalid params: %v", err)}
	}
	if pr.ItemID <= 0 {
		return nil, &notetype.BadRequestError{Message: "rss: item_id is required"}
	}

	var it itemForClassify
	var feedName string
	err := db.QueryRow(`
		SELECT i.id, i.title, i.url, COALESCE(NULLIF(i.full_content,''), i.feed_content, ''),
		       i.penalty_score, COALESCE(NULLIF(f.name,''), '')
		FROM ct_rss_items i
		JOIN ct_rss_feeds f ON f.id = i.feed_id
		WHERE i.id = ? AND f.note_id = ?
	`, pr.ItemID, noteID).Scan(&it.ID, &it.Title, &it.URL, &it.Content, &it.Penalty, &feedName)
	if err == sql.ErrNoRows {
		return nil, &notetype.BadRequestError{Message: fmt.Sprintf("rss: item %d not found in note %d", pr.ItemID, noteID)}
	} else if err != nil {
		return nil, fmt.Errorf("rss: load item: %w", err)
	}
	it.URL = safeURL(it.URL) // never embed a non-http(s) URL in the LLM prompt

	promptRef, prompt, err := promptText(db, noteID)
	if err != nil {
		return nil, err
	}
	scoring := classificationScoring(db, noteID)

	// Judge selection mirrors the drain (docs/RSSReader.md §15.4): the Jev
	// decision model when the reader's judge resolves to it, else the
	// chat-LLM classifier.
	jc, warn := jevDrainClient(db, noteID, promptRef.NoteID, scoring.Judge)
	if jc != nil {
		logJevDrainWarning(noteID, warn)
		if ctx.Err() != nil {
			return nil, &notetype.BadRequestError{Message: "rss: context cancelled"}
		}
		qs := buildJevQuestionSet(tagVocabulary(db, noteID))
		ev, jerr := decideJevItem(jc, qs, it)
		if jerr != nil {
			msg := jerr.Error()
			if len(msg) > 500 {
				msg = msg[:500]
			}
			_, _ = db.Exec(
				`UPDATE ct_rss_items SET classify_status = 'error', classify_error = ? WHERE id = ?`,
				msg, it.ID,
			)
			return nil, &notetype.BadRequestError{Message: fmt.Sprintf("rss: evaluation failed: %v", jerr)}
		}
		if err := storeJevClassification(db, it.ID, ev, scoring, it.Penalty); err != nil {
			return nil, err
		}
		points := computePoints(ev.Metrics, scoring, it.Penalty, ev.Confidence)
		return map[string]any{
			"item_id":            it.ID,
			"judge":              "jev",
			"confidence":         ev.Confidence,
			"decisions":          ev.Decisions,
			"significance":       ev.Metrics.Significance,
			"negativity":         ev.Metrics.Negativity,
			"personal_relevance": ev.Metrics.Relevance,
			"points":             points,
			"tags":               ev.Tags,
		}, nil
	}
	logJevDrainWarning(noteID, warn)

	cls := newClassifier(db, noteID, promptRef.NoteID)
	release := cls.BeginUse()
	defer release()

	if ctx.Err() != nil {
		return nil, &notetype.BadRequestError{Message: "rss: context cancelled"}
	}
	classification, _, err := classifyOnce(cls, prompt+classifyContract, classifyUserMessage(it.Title, feedName, it.URL, it.Content))
	if err != nil {
		msg := err.Error()
		if len(msg) > 500 {
			msg = msg[:500]
		}
		_, _ = db.Exec(
			`UPDATE ct_rss_items SET classify_status = 'error', classify_error = ? WHERE id = ?`,
			msg, it.ID,
		)
		return nil, &notetype.BadRequestError{Message: fmt.Sprintf("rss: evaluation failed: %v", err)}
	}
	if err := storeClassification(db, it.ID, promptRef.NoteID, classification, scoring, it.Penalty); err != nil {
		return nil, err
	}
	points := computePoints(classification.metrics(), scoring, it.Penalty, 1.0)
	return map[string]any{
		"item_id":            it.ID,
		"judge":              "llm",
		"confidence":         1.0,
		"reflection":         classification.EvaluationReflectionParagraph,
		"significance":       classification.Significance,
		"negativity":         classification.Negativity,
		"personal_relevance": classification.PersonalRelevance,
		"points":             points,
		"tags":               classification.Tags,
	}, nil
}

// HandleAction implements notetype.ActionHandler.
func (p *Plugin) HandleAction(ctx context.Context, db *sql.DB, userID int, noteID int64, actionID string, params json.RawMessage) (any, error) {
	if db == nil {
		return nil, &notetype.BadRequestError{Message: "rss: database not available"}
	}
	switch actionID {
	case "refresh":
		return p.actionRefresh(noteID)
	case "save_as_note":
		return p.actionSaveAsNote(ctx, db, noteID, params)
	case "set_item_state":
		return actionSetItemState(db, noteID, params)
	case "get_item":
		return actionGetItem(db, noteID, params)
	case "reclassify":
		return p.actionReclassify(ctx, db, noteID, params)
	case "reclassify_all":
		return p.actionReclassifyAll(db, noteID)
	case "evaluate_missing":
		return p.actionEvaluateMissing(db, noteID)
	case "summarize_item":
		return p.actionSummarizeItem(ctx, db, noteID, params)
	case "summarize_missing":
		return p.actionSummarizeMissing(db, noteID)
	case "reapply_rules":
		return actionReapplyRules(db, noteID)
	default:
		return nil, notetype.ErrUnknownAction
	}
}

// queueEvaluationRun schedules the drain refresh for a reader after an
// evaluation/summary reset (reclassify_all / evaluate_missing /
// summarize_missing), best effort: the job is what actually runs the queue,
// a failed enqueue must not fail the action (the items stay pending; the
// next cron tick drains them).
func (p *Plugin) queueEvaluationRun(noteID int64, out map[string]any) {
	if p.enqueue == nil {
		return
	}
	payload, err := json.Marshal(map[string]any{"note_id": noteID, "force": true})
	if err != nil {
		return
	}
	runID, err := p.enqueue(PluginID, JobRefreshFeeds, payload)
	if err == nil {
		out["run_id"] = runID
	}
}

// actionReclassifyAll queues every article of the reader for a fresh LLM
// evaluation (classify_status → pending) and schedules a refresh job, whose
// classify stage drains the queue with the currently scoped prompt.
// Existing scores are overwritten.
func (p *Plugin) actionReclassifyAll(db *sql.DB, noteID int64) (any, error) {
	res, err := db.Exec(`
		UPDATE ct_rss_items SET classify_status = 'pending', classify_error = ''
		WHERE feed_id IN (SELECT id FROM ct_rss_feeds WHERE note_id = ?)`, noteID,
	)
	if err != nil {
		return nil, fmt.Errorf("rss: queue re-evaluation: %w", err)
	}
	reset, _ := res.RowsAffected()

	out := map[string]any{"reset": reset, "note_id": noteID}
	p.queueEvaluationRun(noteID, out)
	return out, nil
}

// actionEvaluateMissing queues ONLY the articles that have no evaluation
// (evaluated = 0 — e.g. the legacy rows classified before the significance
// evaluation, plus pending/errored ones) and schedules the drain refresh.
// Articles that already carry an evaluation keep their scores untouched.
func (p *Plugin) actionEvaluateMissing(db *sql.DB, noteID int64) (any, error) {
	res, err := db.Exec(`
		UPDATE ct_rss_items SET classify_status = 'pending', classify_error = ''
		WHERE feed_id IN (SELECT id FROM ct_rss_feeds WHERE note_id = ?)
		  AND evaluated = 0
		  AND classify_status != 'queued'`, noteID,
	)
	if err != nil {
		return nil, fmt.Errorf("rss: queue missing evaluation: %w", err)
	}
	reset, _ := res.RowsAffected()

	out := map[string]any{"reset": reset, "note_id": noteID}
	p.queueEvaluationRun(noteID, out)
	return out, nil
}

// actionSummarizeItem synchronously runs the built-in summarizer prompt on
// one article and stores the structured F/O/Q summary (manual refresh on
// demand or from the article modal).
func (p *Plugin) actionSummarizeItem(ctx context.Context, db *sql.DB, noteID int64, params json.RawMessage) (any, error) {
	var pr struct {
		ItemID int64 `json:"item_id"`
	}
	if err := json.Unmarshal(params, &pr); err != nil {
		return nil, &notetype.BadRequestError{Message: fmt.Sprintf("rss: invalid params: %v", err)}
	}
	if pr.ItemID <= 0 {
		return nil, &notetype.BadRequestError{Message: "rss: item_id is required"}
	}

	var it itemForSummarize
	err := db.QueryRow(`
		SELECT i.id, i.title, i.url, COALESCE(NULLIF(i.full_content,''), i.feed_content, '')
		FROM ct_rss_items i
		JOIN ct_rss_feeds f ON f.id = i.feed_id
		WHERE i.id = ? AND f.note_id = ?
	`, pr.ItemID, noteID).Scan(&it.ID, &it.Title, &it.URL, &it.Content)
	if err == sql.ErrNoRows {
		return nil, &notetype.BadRequestError{Message: fmt.Sprintf("rss: item %d not found in note %d", pr.ItemID, noteID)}
	} else if err != nil {
		return nil, fmt.Errorf("rss: load item: %w", err)
	}
	it.URL = safeURL(it.URL) // never embed a non-http(s) URL in the LLM prompt
	if strings.TrimSpace(it.Content) == "" {
		return nil, &notetype.BadRequestError{Message: "rss: this article has no stored content to summarize"}
	}
	if ctx.Err() != nil {
		return nil, &notetype.BadRequestError{Message: "rss: context cancelled"}
	}

	sum := newSummarizer(db, noteID)
	release := sum.BeginUse()
	defer release()

	s, _, err := summarizeOnce(sum, defaultSummarizerPrompt+summarizeContract, summarizeUserMessage(it.Title, "", it.URL, it.Content))
	if err != nil {
		msg := err.Error()
		if len(msg) > 500 {
			msg = msg[:500]
		}
		_, _ = db.Exec(
			`UPDATE ct_rss_items SET summary_status = 'error', summary_error = ? WHERE id = ?`,
			msg, it.ID,
		)
		return nil, &notetype.BadRequestError{Message: fmt.Sprintf("rss: summarization failed: %v", err)}
	}
	if err := storeSummary(db, it.ID, s); err != nil {
		return nil, err
	}
	return map[string]any{
		"item_id":            it.ID,
		"structured_summary": &s,
	}, nil
}

// actionSummarizeMissing queues every article that has no stored summary
// (summary_status != 'done' — status ” are the rows predating the
// summarizer, plus pending/errored ones) for LLM summarization and
// schedules the drain refresh. The reader's relevance gate applies
// (`summarize_min_points:` body rule, default 5.0): below-bar articles are
// not queued (and reported as skipped) — the per-article Summarize button
// in the modal remains the explicit, unconditional escape hatch. Existing
// summaries are kept.
func (p *Plugin) actionSummarizeMissing(db *sql.DB, noteID int64) (any, error) {
	gate := summarizeGate(db, noteID)
	res, err := db.Exec(`
		UPDATE ct_rss_items SET summary_status = 'pending', summary_error = ''
		WHERE feed_id IN (SELECT id FROM ct_rss_feeds WHERE note_id = ?)
		  AND summary_status NOT IN ('done', 'queued')`+summarizeEligibleSQL, noteID, gate, gate,
	)
	if err != nil {
		return nil, fmt.Errorf("rss: queue missing summaries: %w", err)
	}
	reset, _ := res.RowsAffected()

	// How many were skipped by the relevance gate (informational — the
	// user sees why not everything without a summary will get one).
	var skipped int64
	_ = db.QueryRow(`
		SELECT COUNT(*) FROM ct_rss_items i
		JOIN ct_rss_feeds f ON f.id = i.feed_id
		WHERE f.note_id = ? AND i.summary_status NOT IN ('done', 'queued')
		  AND NOT (? = 0 OR (i.classify_status = 'done'
		           AND (i.evaluated = 0 OR (i.points IS NOT NULL AND i.points >= ?))))`,
		noteID, gate, gate,
	).Scan(&skipped)

	out := map[string]any{
		"reset":                reset,
		"skipped_below_gate":   skipped,
		"summarize_min_points": gate,
		"note_id":              noteID,
	}
	p.queueEvaluationRun(noteID, out)
	return out, nil
}

// ArticleDetail is the get_item action response: one article with its
// content for inline reading. Content is deliberately NOT part of the view
// payload (200 articles × up to 200 KB would dwarf it) — the card fetches
// it on demand through this action.
type ArticleDetail struct {
	ID                     int64              `json:"item_id"`
	FeedID                 int64              `json:"feed_id"`
	FeedName               string             `json:"feed_name"`
	Title                  string             `json:"title"`
	URL                    string             `json:"url"`
	Author                 string             `json:"author"`
	PublishedAt            string             `json:"published_at"`
	FetchedAt              string             `json:"fetched_at"`
	Content                string             `json:"content"`
	ContentSource          string             `json:"content_source"` // extracted | feed | "" (none stored)
	FullStatus             string             `json:"full_status"`    // none|fetched|failed|too_big
	Category               string             `json:"category"`
	Summary                string             `json:"summary"`
	Tags                   []string           `json:"tags"`
	Quality                int                `json:"quality"`
	Significance           float64            `json:"significance"`
	Negativity             float64            `json:"negativity"`
	PersonalRelevance      float64            `json:"personal_relevance"`
	AffectedNowDirect      float64            `json:"affected_now_direct"`
	AffectedNowIndirect    float64            `json:"affected_now_indirect"`
	AffectedFutureDirect   float64            `json:"affected_future_direct"`
	AffectedFutureIndirect float64            `json:"affected_future_indirect"`
	Reflection             string             `json:"reflection"`
	Points                 float64            `json:"points"`
	Evaluated              bool               `json:"evaluated"`
	Judge                  string             `json:"judge"`                  // llm | jev
	Confidence             float64            `json:"confidence"`             // 1.0 LLM path, min-confidence Jev path
	Decisions              json.RawMessage    `json:"decisions,omitempty"`    // Jev raw answer distributions (audit)
	StructuredSummary      *StructuredSummary `json:"structured_summary"`
	SummaryStatus          string             `json:"summary_status"` // ""|pending|done|error|disabled
	SummaryError           string             `json:"summary_error"`
	ClassifyStatus         string             `json:"classify_status"`
	ClassifyError          string             `json:"classify_error"`
	PenaltyScore           float64            `json:"penalty_score"`
	Penalty                json.RawMessage    `json:"penalty"`
	Banned                 bool               `json:"banned"`
	State                  string             `json:"state"`
	SavedNoteID            int64              `json:"saved_note_id"`
}

// actionGetItem returns one article with the stored content for inline
// reading: the extracted full content if present, else the feed-provided
// snippet.
func actionGetItem(db *sql.DB, noteID int64, params json.RawMessage) (any, error) {
	var pr struct {
		ItemID int64 `json:"item_id"`
	}
	if err := json.Unmarshal(params, &pr); err != nil {
		return nil, &notetype.BadRequestError{Message: fmt.Sprintf("rss: invalid params: %v", err)}
	}
	if pr.ItemID <= 0 {
		return nil, &notetype.BadRequestError{Message: "rss: item_id is required"}
	}

	var it ArticleDetail
	var fullContent, feedContent, tagsJSON, penaltyJSON, summaryJSON, decisionsJSON string
	var banned, evaluated int
	err := db.QueryRow(`
		SELECT i.id, i.feed_id, COALESCE(NULLIF(f.name,''), ''), i.title, i.url, i.author,
		       i.published_at, i.fetched_at, i.full_status,
		       i.full_content, i.feed_content,
		       i.category, i.summary, i.tags_json, i.quality,
		       i.significance, i.negativity, i.personal_relevance,
		       i.affected_now_direct, i.affected_now_indirect,
		       i.affected_future_direct, i.affected_future_indirect,
		       i.reflection, i.points, i.evaluated, i.judge, i.confidence, i.decisions_json,
		       i.summary_json, i.summary_status, i.summary_error,
		       i.classify_status, i.classify_error,
		       i.penalty_score, i.penalty_json, i.banned, i.state, i.saved_note_id
		FROM ct_rss_items i
		JOIN ct_rss_feeds f ON f.id = i.feed_id
		WHERE i.id = ? AND f.note_id = ?
	`, pr.ItemID, noteID).Scan(
		&it.ID, &it.FeedID, &it.FeedName, &it.Title, &it.URL, &it.Author,
		&it.PublishedAt, &it.FetchedAt, &it.FullStatus,
		&fullContent, &feedContent,
		&it.Category, &it.Summary, &tagsJSON, &it.Quality,
		&it.Significance, &it.Negativity, &it.PersonalRelevance,
		&it.AffectedNowDirect, &it.AffectedNowIndirect,
		&it.AffectedFutureDirect, &it.AffectedFutureIndirect,
		&it.Reflection, &it.Points, &evaluated, &it.Judge, &it.Confidence, &decisionsJSON,
		&summaryJSON, &it.SummaryStatus, &it.SummaryError,
		&it.ClassifyStatus, &it.ClassifyError,
		&it.PenaltyScore, &penaltyJSON, &banned, &it.State, &it.SavedNoteID,
	)
	if err == sql.ErrNoRows {
		return nil, &notetype.BadRequestError{Message: fmt.Sprintf("rss: item %d not found in note %d", pr.ItemID, noteID)}
	} else if err != nil {
		return nil, fmt.Errorf("rss: load item: %w", err)
	}
	// Legacy rows may predate the persist-time guard: only an http(s) URL
	// may reach the UI (the modal binds :href verbatim).
	it.URL = safeURL(it.URL)
	it.FeedName = clipFeedName(it.FeedName) // legacy rows may predate the name cap
	it.Tags = parseTagsJSON(tagsJSON)
	it.Penalty = json.RawMessage(penaltyJSON)
	it.Banned = banned != 0
	it.Evaluated = evaluated != 0
	if decisionsJSON != "" {
		it.Decisions = json.RawMessage(decisionsJSON)
	}
	it.StructuredSummary = parseSummaryJSON(summaryJSON)

	// Content preference matches classification: extracted full content,
	// falling back to the feed-provided snippet.
	switch {
	case fullContent != "":
		it.Content, it.ContentSource = fullContent, "extracted"
	case feedContent != "":
		it.Content, it.ContentSource = feedContent, "feed"
	}

	return &it, nil
}

// actionRefresh enqueues the refresh_feeds job for this reader (force),
// bypassing the per-feed interval check.
func (p *Plugin) actionRefresh(noteID int64) (any, error) {
	if p.enqueue == nil {
		return nil, &notetype.BadRequestError{Message: "rss: job system not available"}
	}
	payload, err := json.Marshal(map[string]any{"note_id": noteID, "force": true})
	if err != nil {
		return nil, fmt.Errorf("rss: marshal refresh payload: %w", err)
	}
	runID, err := p.enqueue(PluginID, JobRefreshFeeds, payload)
	if err != nil {
		return nil, fmt.Errorf("rss: enqueue refresh: %w", err)
	}
	return map[string]any{"run_id": runID}, nil
}

// itemStateActionParams is the body for set_item_state.
type itemStateActionParams struct {
	ItemID int64  `json:"item_id"`
	State  string `json:"state"`
}

func actionSetItemState(db *sql.DB, noteID int64, params json.RawMessage) (any, error) {
	var p itemStateActionParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &notetype.BadRequestError{Message: fmt.Sprintf("rss: invalid params: %v", err)}
	}
	if p.ItemID <= 0 {
		return nil, &notetype.BadRequestError{Message: "rss: item_id is required"}
	}
	switch p.State {
	case "new", "read", "starred", "rejected":
	default:
		return nil, &notetype.BadRequestError{Message: fmt.Sprintf("rss: invalid state %q", p.State)}
	}
	res, err := db.Exec(
		`UPDATE ct_rss_items SET state = ?
		 WHERE id = ? AND feed_id IN (SELECT id FROM ct_rss_feeds WHERE note_id = ?)`,
		p.State, p.ItemID, noteID,
	)
	if err != nil {
		return nil, fmt.Errorf("rss: set item state: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, &notetype.BadRequestError{Message: fmt.Sprintf("rss: item %d not found in note %d", p.ItemID, noteID)}
	}
	return map[string]any{"item_id": p.ItemID, "state": p.State}, nil
}

// itemForSave is the data needed to render an article as a note body. The
// old summary column is deliberately absent: saved notes carry the telegraph
// digest only (summary_json).
type itemForSave struct {
	ID          int64
	FeedID      int64
	FeedName    string
	Title       string
	URL         string
	Author      string
	PublishedAt string
	Category    string
	Quality     int
	Tags        string
	FullContent string
	FeedContent string
	FullStatus  string
	SavedNoteID int64

	// StructuredSummary is the raw summary_json ("" when none stored).
	SummaryJSON string

	Significance      float64
	Negativity        float64
	PersonalRelevance float64
	Evaluated         bool
}

// summarySection renders the telegraph F/O/Q summary as markdown for the
// saved note.
func summarySection(raw string) string {
	s := parseSummaryJSON(raw)
	if s == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("**Summary**\n\n")
	for _, sec := range []struct {
		title string
		lines []string
	}{
		{"What has changed in reality?", s.WhatChanged},
		{"Why has reality changed?", s.Why},
		{"What are the new implications?", s.Implications},
	} {
		if len(sec.lines) == 0 {
			continue
		}
		fmt.Fprintf(&b, "*%s*\n", sec.title)
		for _, line := range sec.lines {
			fmt.Fprintf(&b, "- %s\n", line)
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n") + "\n\n"
}

// savedNoteTitle resolves the title for a saved article note: the
// summarizer's generated factual headline when one is stored, else the
// feed's original title.
func savedNoteTitle(it *itemForSave) string {
	if s := parseSummaryJSON(it.SummaryJSON); s != nil && s.Title != "" {
		return s.Title
	}
	return it.Title
}

// capBytesRuneSafe truncates s to at most maxBytes bytes without cutting a
// multi-byte rune — a plain byte-slice can persist invalid UTF-8 into the
// notes/updates tables.
func capBytesRuneSafe(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	s = s[:maxBytes]
	for !utf8.ValidString(s) {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	return s
}

// markdownText sanitizes feed-controlled text for embedding in generated
// markdown: newlines are flattened (a feed title must not inject document
// structure into the saved note) and label metacharacters are escaped.
func markdownText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `[`, `\[`)
	s = strings.ReplaceAll(s, `]`, `\]`)
	return s
}

// markdownLinkURL renders a feed-controlled URL as a markdown link
// destination: the angle-bracket form (which permits spaces and parentheses)
// with angle brackets percent-encoded so the destination cannot break out and
// splice attacker-controlled markdown after the link.
func markdownLinkURL(u string) string {
	u = strings.ReplaceAll(u, "<", "%3C")
	u = strings.ReplaceAll(u, ">", "%3E")
	return "<" + u + ">"
}

// saveAsNoteBody renders the article as markdown for the created note. The
// heading is the generated factual headline when present (the original feed
// title is kept as a meta line so provenance is never lost).
func saveAsNoteBody(it *itemForSave) string {
	var b strings.Builder
	content := it.FullContent
	if content == "" {
		content = it.FeedContent
	}
	if content == "" && it.URL != "" {
		content = "_(no content available — open the original article)_"
	}

	title := savedNoteTitle(it)
	fmt.Fprintf(&b, "# %s\n\n", markdownText(title))
	if it.URL != "" {
		fmt.Fprintf(&b, "[Open original](%s)\n\n", markdownLinkURL(it.URL))
	}
	meta := make([]string, 0, 5)
	if title != it.Title && it.Title != "" {
		meta = append(meta, fmt.Sprintf("**Original title:** %s", markdownText(it.Title)))
	}
	if it.FeedName != "" {
		meta = append(meta, fmt.Sprintf("**Feed:** %s", markdownText(it.FeedName)))
	}
	if it.Author != "" {
		meta = append(meta, fmt.Sprintf("**Author:** %s", markdownText(it.Author)))
	}
	if it.PublishedAt != "" {
		meta = append(meta, fmt.Sprintf("**Published:** %s", markdownText(it.PublishedAt)))
	}
	if it.Category != "" && it.Quality > 0 {
		meta = append(meta, fmt.Sprintf("**Classification:** %s (quality %d/10)", markdownText(it.Category), it.Quality))
	} else if it.Category != "" {
		meta = append(meta, fmt.Sprintf("**Classification:** %s", markdownText(it.Category)))
	}
	if it.Evaluated {
		meta = append(meta, fmt.Sprintf("**Evaluation:** significance %.2f · negativity %.2f · personal relevance %.2f",
			it.Significance, it.Negativity, it.PersonalRelevance))
	}
	if len(meta) > 0 {
		b.WriteString(strings.Join(meta, " · "))
		b.WriteString("\n\n")
	}
	// The telegraph digest is the only summary the saved note carries.
	b.WriteString(summarySection(it.SummaryJSON))
	if content != "" {
		b.WriteString(content)
		b.WriteString("\n")
	}
	return b.String()
}

// actionSaveAsNote creates a real standard-type child note under the reader
// holding the article, then queues embedding generation (_system/vss_index) —
// the same path the ingest pipelines use.
func (p *Plugin) actionSaveAsNote(ctx context.Context, db *sql.DB, noteID int64, params json.RawMessage) (any, error) {
	var pr struct {
		ItemID int64 `json:"item_id"`
	}
	if err := json.Unmarshal(params, &pr); err != nil {
		return nil, &notetype.BadRequestError{Message: fmt.Sprintf("rss: invalid params: %v", err)}
	}
	if pr.ItemID <= 0 {
		return nil, &notetype.BadRequestError{Message: "rss: item_id is required"}
	}

	it := &itemForSave{}
	var tagsJSON string
	var evaluated int
	err := db.QueryRow(`
		SELECT i.id, i.feed_id, COALESCE(NULLIF(f.name,''), f.url), i.title, i.url, i.author,
		       i.published_at, i.category, i.quality, i.tags_json,
		       i.significance, i.negativity, i.personal_relevance, i.evaluated,
		       i.summary_json,
		       i.full_content, i.feed_content, i.full_status, i.saved_note_id
		FROM ct_rss_items i
		JOIN ct_rss_feeds f ON f.id = i.feed_id
		WHERE i.id = ? AND f.note_id = ?
	`, pr.ItemID, noteID).Scan(
		&it.ID, &it.FeedID, &it.FeedName, &it.Title, &it.URL, &it.Author,
		&it.PublishedAt, &it.Category, &it.Quality, &tagsJSON,
		&it.Significance, &it.Negativity, &it.PersonalRelevance, &evaluated,
		&it.SummaryJSON,
		&it.FullContent, &it.FeedContent, &it.FullStatus, &it.SavedNoteID,
	)
	if err == sql.ErrNoRows {
		return nil, &notetype.BadRequestError{Message: fmt.Sprintf("rss: item %d not found in note %d", pr.ItemID, noteID)}
	} else if err != nil {
		return nil, fmt.Errorf("rss: load item: %w", err)
	}
	// The saved note's markdown link only ever carries an http(s) URL
	// (markdown-it's validateLink is the second boundary).
	it.URL = safeURL(it.URL)
	it.Tags = tagsJSON
	it.Evaluated = evaluated != 0

	// Idempotent: already saved → point at the existing note.
	if it.SavedNoteID > 0 {
		return map[string]any{"note_id": it.SavedNoteID, "item_id": it.ID}, nil
	}

	body := saveAsNoteBody(it)
	// Rune-safe byte cap: a plain byte-slice can cut mid-rune and persist
	// invalid UTF-8 into updates.body.
	body = capBytesRuneSafe(body, defaultFeedLength)
	// The note's title is the summarizer's factual headline when one is
	// stored (the anti-clickbait rewrite travels with the saved article);
	// the original feed title survives in the body's meta lines.
	title := savedNoteTitle(it)
	if title == "" {
		title = "RSS article"
	}
	// Rune-safe cap: guard on the rune count (a byte-length guard panics on
	// multi-byte titles and a byte-slice cuts mid-rune).
	if r := []rune(title); len(r) > 300 {
		title = string(r[:300]) + "…"
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("rss: begin save-as-note tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.Exec(
		`INSERT INTO notes (title, type, parent_id) VALUES (?, 'standard', ?)`,
		title, noteID,
	)
	if err != nil {
		return nil, fmt.Errorf("rss: create note: %w", err)
	}
	newNoteID, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("rss: note id: %w", err)
	}
	if err := notebody.Insert(ctx, tx, newNoteID, body); err != nil {
		return nil, fmt.Errorf("rss: create note body: %w", err)
	}
	if _, err := tx.Exec(
		`UPDATE ct_rss_items SET saved_note_id = ?, state = 'read' WHERE id = ?`,
		newNoteID, it.ID,
	); err != nil {
		return nil, fmt.Errorf("rss: mark item saved: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("rss: commit save-as-note: %w", err)
	}

	// Queue embedding generation, the same job the note-creation HTTP path
	// uses. Failure to enqueue must not fail the whole action — the note
	// exists; embeddings catch up on the next index pass.
	if p.enqueue != nil {
		payload, _ := json.Marshal(map[string]any{"note_id": newNoteID})
		if _, err := p.enqueue("_system", "vss_index", payload); err != nil {
			log.Printf("rss: enqueue vss_index for note %d: %v", newNoteID, err)
		}
	}

	return map[string]any{"note_id": newNoteID, "item_id": it.ID}, nil
}

// actionReapplyRules re-reads the note-body rules and re-scores all of the
// reader's items (no LLM involved): rule penalties AND the derived points
// (a `weights:` or `formula:` edit changes the points of already-evaluated
// items).
func actionReapplyRules(db *sql.DB, noteID int64) (any, error) {
	body, err := noteBody(db, noteID)
	if err != nil {
		return nil, err
	}
	rules := parseRules(body)

	cfg, err := loadConfigRow(db, noteID)
	if err != nil {
		return nil, err
	}
	threshold := rules.effectiveThreshold(cfg.RejectThreshold)
	minPoints := rules.effectiveMinPoints()
	scoring := scoringFromRules(rules)

	rows, err := db.Query(`
		SELECT i.id, i.title, COALESCE(NULLIF(i.full_content,''), i.feed_content, ''),
		       i.significance, i.negativity, i.personal_relevance,
		       i.affected_now_direct, i.affected_now_indirect,
		       i.affected_future_direct, i.affected_future_indirect,
		       i.evaluated, i.confidence
		FROM ct_rss_items i
		JOIN ct_rss_feeds f ON f.id = i.feed_id
		WHERE f.note_id = ?`, noteID,
	)
	if err != nil {
		return nil, fmt.Errorf("rss: reapply: load items: %w", err)
	}
	type itemRow struct {
		id        int64
		title     string
		content   string
		metrics   evalMetrics
		evaluated bool
		conf      float64
	}
	items := []itemRow{}
	for rows.Next() {
		var it itemRow
		if err := rows.Scan(&it.id, &it.title, &it.content,
			&it.metrics.Significance, &it.metrics.Negativity, &it.metrics.Relevance,
			&it.metrics.NowDirect, &it.metrics.NowIndirect,
			&it.metrics.FutureDirect, &it.metrics.FutureIndirect,
			&it.evaluated, &it.conf); err != nil {
			_ = rows.Close()
			return nil, err
		}
		items = append(items, it)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	applied, nowRejected := 0, 0
	for _, it := range items {
		res := applyRules(rules, it.title, it.content)
		// Points recompute from the STORED columns (LLM-free) — including
		// the stored confidence (1.0 LLM-judged, min-confidence Jev-judged).
		points := computePoints(it.metrics, scoring, res.Score, it.conf)
		isRejected := res.Banned || (threshold > 0 && res.Score >= threshold) ||
			(minPoints > 0 && it.evaluated && points < minPoints)
		if _, err := db.Exec(
			`UPDATE ct_rss_items SET penalty_score = ?, penalty_json = ?, banned = ?, points = ? WHERE id = ?`,
			res.Score, penaltyJSONString(res.Entries), boolToInt(res.Banned), points, it.id,
		); err != nil {
			return nil, fmt.Errorf("rss: reapply: update item %d: %w", it.id, err)
		}
		applied++
		if isRejected {
			nowRejected++
		}
	}
	return map[string]any{
		"applied":    applied,
		"rejected":   nowRejected,
		"threshold":  threshold,
		"min_points": minPoints,
		"warnings":   rules.Warnings,
	}, nil
}

var _ notetype.ActionHandler = (*Plugin)(nil)
var _ notetype.JobEnqueuer = (*Plugin)(nil)
