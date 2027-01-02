package rss

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/i5heu/MentisEterna/pkg/notetype"
	"github.com/i5heu/MentisEterna/pkg/notetype/llminferencer"
)

// View item limit constants.
const (
	viewItemsLimit    = 200
	viewRejectedLimit = 50
)

// FeedStatus is one feed of the reader in the view.
type FeedStatus struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	URL         string `json:"url"`
	Enabled     bool   `json:"enabled"`
	LastFetchAt string `json:"last_fetch_at"`
	LastStatus  string `json:"last_status"`
	LastError   string `json:"last_error"`
	NewCount    int    `json:"new_count"`
}

// ItemView is one article in the view. The old summary column is
// deliberately absent — the telegraph digest from the summarizer pass
// (StructuredSummary) is the one and only summary the cards render.
// Judge/Confidence expose which backend judged the item (llm|jev) and the
// composite confidence (1.0 on the LLM path); the raw Jev distributions are
// deliberately NOT in the list payload (size) — get_item returns them.
type ItemView struct {
	ID                     int64              `json:"id"`
	FeedID                 int64              `json:"feed_id"`
	FeedName               string             `json:"feed_name"`
	Title                  string             `json:"title"`
	URL                    string             `json:"url"`
	Author                 string             `json:"author"`
	PublishedAt            string             `json:"published_at"`
	Category               string             `json:"category"`
	Tags                   []string           `json:"tags"`
	Quality                int                `json:"quality"`
	Significance           float64            `json:"significance"`
	Negativity             float64            `json:"negativity"`
	PersonalRelevance      float64            `json:"personal_relevance"`
	AffectedNowDirect      float64            `json:"affected_now_direct"`
	AffectedNowIndirect    float64            `json:"affected_now_indirect"`
	AffectedFutureDirect   float64            `json:"affected_future_direct"`
	AffectedFutureIndirect float64            `json:"affected_future_indirect"`
	Points                 float64            `json:"points"`
	Evaluated              bool               `json:"evaluated"`
	Judge                  string             `json:"judge"`
	Confidence             float64            `json:"confidence"`
	StructuredSummary      *StructuredSummary `json:"structured_summary,omitempty"`
	SummaryStatus          string             `json:"summary_status"`
	ClassifyStatus         string             `json:"classify_status"`
	PenaltyScore           float64            `json:"penalty_score"`
	Penalty                json.RawMessage    `json:"penalty"`
	Banned                 bool               `json:"banned"`
	State                  string             `json:"state"`
	FullStatus             string             `json:"full_status"`
	SavedNoteID            int64              `json:"saved_note_id"`
}

// ViewCounts holds the reader's light statistics.
type ViewCounts struct {
	Total            int `json:"total"`
	New              int `json:"new"`
	Read             int `json:"read"`
	Starred          int `json:"starred"`
	Rejected         int `json:"rejected"`
	PendingClassify  int `json:"pending_classify"`
	QueuedClassify   int `json:"queued_classify"`   // submitted to a Mistral batch job, awaiting results
	Evaluated        int `json:"evaluated"`         // classification carried an evaluation
	Unevaluated      int `json:"unevaluated"`       // done/pending/error rows without evaluation
	PendingSummarize int `json:"pending_summarize"` // awaiting the summarizer drain
	QueuedSummarize  int `json:"queued_summarize"`  // submitted to a Mistral batch job, awaiting results
	Summarized       int `json:"summarized"`        // summary_json landed (status done)
	Unsummarized     int `json:"unsummarized"`      // missing a summary (legacy ''/pending/error rows)
}

// ViewBatchJob is one in-flight Mistral batch job of the reader.
type ViewBatchJob struct {
	Kind      string `json:"kind"`   // classify | summarize
	Status    string `json:"status"` // last polled remote status ("submitted" until the first poll)
	Model     string `json:"model"`
	CreatedAt string `json:"created_at"` // submission time, "YYYY-MM-DD HH:MM:SS" UTC
	Queued    int    `json:"queued"`     // items awaiting this job's results
}

// ViewScoring is the reader's effective scoring configuration in the view:
// the requested judge (body rule), the effective judge the drain uses, the
// effective formula, and the Jev resolution status (docs/RSSReader.md §15.7).
type ViewScoring struct {
	Judge          string        `json:"judge"`           // effective judge the drain uses: jev | llm
	JudgeRequested string        `json:"judge_requested"` // body rule: auto | jev | llm
	Formula        string        `json:"formula"`         // effective formula source
	Custom         bool          `json:"custom"`          // a body formula: rule wins over weights
	Weights        ScoreWeights  `json:"weights"`         // weights behind the default formula
	Jev            ViewJevStatus `json:"jev"`             // Jev resolution status
}

// ViewJevStatus is the Jev resolution status for the reader: whether a Jev
// client resolves for the evaluation usage (binding + block + key, privacy
// cleared), which model/endpoint it would use, and why not when it does not.
type ViewJevStatus struct {
	Configured bool   `json:"configured"`          // a Jev client resolves for rss_classify
	KeySet     bool   `json:"key_set"`             // the resolving binding carries a key
	Model      string `json:"model,omitempty"`     // effective model when configured
	BaseURL    string `json:"base_url,omitempty"`  // effective endpoint when configured
	Warning    string `json:"warning,omitempty"`   // why the Jev path is not active (or a privacy downgrade)
}

// View is the BuildView response for an rss note.
type View struct {
	Settings     Config         `json:"settings"`
	Feeds        []FeedStatus   `json:"feeds"`
	Prompt       *PromptRef     `json:"prompt"`
	RulesWarning string         `json:"rules_warning"`
	SummarizeMinPoints float64  `json:"summarize_min_points"` // effective relevance bar for the summarizer (0 = gate off)
	Scoring      ViewScoring    `json:"scoring"`              // effective judge/formula + Jev status
	Batch        []ViewBatchJob `json:"batch"`                 // in-flight Mistral batch jobs (empty outside batch mode)
	Items        []ItemView     `json:"items"`
	Rejected     []ItemView     `json:"rejected"`
	Counts       ViewCounts     `json:"counts"`
}

// BuildView implements notetype.ViewBuilder.
func (p *Plugin) BuildView(ctx context.Context, db *sql.DB, userID int, noteID int64) (any, error) {
	cfg, err := loadConfigRow(db, noteID)
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	feeds, err := loadFeedStatuses(db, noteID)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]int, len(feeds))
	for i, f := range feeds {
		byID[f.ID] = i
	}

	// Rules live in the note body; re-parse live so body edits surface
	// immediately and the effective thresholds reflect overrides.
	rulesWarning := ""
	threshold := cfg.RejectThreshold
	minPoints := defaultMinPoints
	summarizeMinPoints := defaultSummarizeMinPoints
	rulesDoc := RulesDoc{}
	rulesBody, err := noteBody(db, noteID)
	if err == nil {
		rulesDoc = parseRules(rulesBody)
		threshold = rulesDoc.effectiveThreshold(cfg.RejectThreshold)
		minPoints = rulesDoc.effectiveMinPoints()
		summarizeMinPoints = rulesDoc.effectiveSummarizeMinPoints()
		if len(rulesDoc.Warnings) > 0 {
			rulesWarning = strings.Join(rulesDoc.Warnings, "; ")
		}
	}

	items, rejected, counts, err := loadItems(db, noteID, threshold, minPoints, summarizeMinPoints, feeds, byID)
	if err != nil {
		return nil, err
	}

	batch, err := loadViewBatch(db, noteID)
	if err != nil {
		return nil, err
	}

	prompt, err := resolvePromptNote(db, noteID)
	if err != nil {
		prompt = PromptRef{Default: true, Title: "Built-in default prompt", Warning: "scope resolution failed"}
	}

	return &View{
		Settings:           cfg,
		Feeds:              feeds,
		Prompt:             &prompt,
		RulesWarning:        rulesWarning,
		SummarizeMinPoints: summarizeMinPoints,
		Scoring:            buildScoringView(db, noteID, prompt.NoteID, rulesDoc),
		Batch:              batch,
		Items:              items,
		Rejected:           rejected,
		Counts:             counts,
	}, nil
}

// buildScoringView renders the effective scoring configuration + Jev status
// for the view (docs/RSSReader.md §15.7). Resolution is SQL-only (no
// network): the effective judge is jev when the body requests auto/jev AND a
// privacy-cleared Jev client resolves for rss_classify, else llm — with a
// warning explaining why the Jev path is not active.
func buildScoringView(db *sql.DB, noteID, promptNoteID int64, doc RulesDoc) ViewScoring {
	scoring := scoringFromRules(doc)
	sv := ViewScoring{
		Judge:          "llm",
		JudgeRequested: string(scoring.Judge),
		Custom:         scoring.Custom,
		Weights:        scoring.Weights,
	}
	if scoring.Formula != nil {
		sv.Formula = scoring.Formula.String()
	}
	if scoring.Judge == JudgeLLM {
		return sv
	}
	jc, res, err := llminferencer.ResolveJevForNotes(db, "rss_classify", noteID, promptNoteID)
	if err == nil && jc != nil {
		sv.Judge = "jev"
		sv.Jev = ViewJevStatus{
			Configured: true,
			KeySet:     true,
			Model:      res.Model,
			BaseURL:    res.BaseURL,
			Warning:    res.Warning,
		}
		return sv
	}
	warn := res.Warning
	if scoring.Judge == JudgeJev && warn == "" {
		if err != nil {
			warn = fmt.Sprintf("judge: jev requested but no Jev client resolves: %v — the LLM classifier is used", err)
		} else {
			warn = "judge: jev requested but no {jev: true} binding with a stored key resolves on the llm_inferencer note — the LLM classifier is used"
		}
	}
	sv.Jev = ViewJevStatus{Warning: warn}
	return sv
}

// loadViewBatch renders the reader's in-flight batch jobs with their queued
// item counts for the reader UI.
func loadViewBatch(db *sql.DB, noteID int64) ([]ViewBatchJob, error) {
	rows, err := loadBatchJobs(db, noteID)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	queuedClassify, queuedSummarize := batchQueuedCounts(db, noteID)
	out := make([]ViewBatchJob, 0, len(rows))
	for _, r := range rows {
		v := ViewBatchJob{
			Kind:      r.Kind,
			Status:    r.Status,
			Model:     r.Model,
			CreatedAt: r.CreatedAt.UTC().Format(timeFormat),
		}
		if r.Kind == batchKindClassify {
			v.Queued = queuedClassify
		} else {
			v.Queued = queuedSummarize
		}
		out = append(out, v)
	}
	return out, nil
}

// loadFeedStatuses loads the reader's feeds with fetch status and new counts.
func loadFeedStatuses(db *sql.DB, noteID int64) ([]FeedStatus, error) {
	rows, err := db.Query(`
		SELECT f.id, COALESCE(NULLIF(f.name, ''), f.url), f.url, f.enabled,
		       COALESCE(f.last_fetch_at, ''), f.last_status, f.last_error,
		       (SELECT COUNT(*) FROM ct_rss_items i WHERE i.feed_id = f.id AND i.state = 'new')
		FROM ct_rss_feeds f WHERE f.note_id = ? ORDER BY f.id`, noteID,
	)
	if err != nil {
		return nil, fmt.Errorf("rss: view: load feeds: %w", err)
	}
	defer func() { _ = rows.Close() }()

	feeds := []FeedStatus{}
	for rows.Next() {
		var f FeedStatus
		var enabled int
		if err := rows.Scan(&f.ID, &f.Name, &f.URL, &enabled, &f.LastFetchAt, &f.LastStatus, &f.LastError, &f.NewCount); err != nil {
			return nil, fmt.Errorf("rss: view: scan feed: %w", err)
		}
		f.Enabled = enabled != 0
		f.Name = clipFeedName(f.Name) // legacy rows may predate the cap
		feeds = append(feeds, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rss: view: iterate feeds: %w", err)
	}
	return feeds, nil
}

// loadItems loads non-rejected items, rejected items, and counts for a
// reader. Rejection is computed: banned OR penalty >= threshold (0 disables
// the penalty check) OR state='rejected' OR evaluated item below min_points
// (0 disables the points check). summarizeMinPoints gates the two
// summarize-queue counts (pending/unsummarized) so they match what the
// drains and the Summarize missing action will actually process.
func loadItems(db *sql.DB, noteID int64, threshold, minPoints, summarizeMinPoints float64, feeds []FeedStatus, byID map[int64]int) ([]ItemView, []ItemView, ViewCounts, error) {
	var counts ViewCounts
	if len(feeds) == 0 {
		return []ItemView{}, []ItemView{}, counts, nil
	}

	items := make([]ItemView, 0, viewItemsLimit)
	rejected := make([]ItemView, 0, viewRejectedLimit)

	rows, err := db.Query(`
		SELECT i.id, i.feed_id, i.title, i.url, i.author, i.published_at,
		       i.category, i.tags_json, i.quality, i.classify_status,
		       i.significance, i.negativity, i.personal_relevance,
		       i.affected_now_direct, i.affected_now_indirect,
		       i.affected_future_direct, i.affected_future_indirect,
		       i.points, i.evaluated, i.judge, i.confidence,
		       i.summary_json, i.summary_status,
		       i.penalty_score, i.penalty_json, i.banned, i.state, i.full_status, i.saved_note_id
		FROM ct_rss_items i
		JOIN ct_rss_feeds f ON f.id = i.feed_id
		WHERE f.note_id = ?
		ORDER BY COALESCE(NULLIF(i.published_at, ''), i.fetched_at) DESC, i.id DESC
	`, noteID)
	if err != nil {
		return nil, nil, counts, fmt.Errorf("rss: view: load items: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var it ItemView
		var tagsJSON, penaltyJSON, summaryJSON string
		var banned, evaluated int
		if err := rows.Scan(&it.ID, &it.FeedID, &it.Title, &it.URL, &it.Author, &it.PublishedAt,
			&it.Category, &tagsJSON, &it.Quality, &it.ClassifyStatus,
			&it.Significance, &it.Negativity, &it.PersonalRelevance,
			&it.AffectedNowDirect, &it.AffectedNowIndirect,
			&it.AffectedFutureDirect, &it.AffectedFutureIndirect,
			&it.Points, &evaluated, &it.Judge, &it.Confidence,
			&summaryJSON, &it.SummaryStatus,
			&it.PenaltyScore, &penaltyJSON, &banned, &it.State, &it.FullStatus, &it.SavedNoteID); err != nil {
			return nil, nil, counts, fmt.Errorf("rss: view: scan item: %w", err)
		}
		// Legacy rows may predate the persist-time guard: only an
		// http(s) URL may ever reach the UI (it binds :href verbatim).
		it.URL = safeURL(it.URL)
		it.Tags = parseTagsJSON(tagsJSON)
		it.Penalty = json.RawMessage(penaltyJSON)
		it.Banned = banned != 0
		it.Evaluated = evaluated != 0
		it.StructuredSummary = parseSummaryJSON(summaryJSON)
		if idx, ok := byID[it.FeedID]; ok {
			it.FeedName = feeds[idx].Name
		}

		counts.Total++
		switch it.State {
		case "starred":
			counts.Starred++
		case "read":
			counts.Read++
		case "new":
			counts.New++
		}
		if it.ClassifyStatus == "pending" {
			counts.PendingClassify++
		}
		if it.ClassifyStatus == "queued" {
			counts.QueuedClassify++
		}
		if it.Evaluated {
			counts.Evaluated++
		} else if it.ClassifyStatus != "disabled" {
			// Missing evaluation: legacy keyword-classified rows, errored
			// runs, items still waiting for their first evaluation — the
			// "Evaluate missing" action targets exactly these.
			counts.Unevaluated++
		}
		switch it.SummaryStatus {
		case "done":
			counts.Summarized++
		case "pending":
			if summarizeEligible(it, summarizeMinPoints) {
				counts.PendingSummarize++
				counts.Unsummarized++
			}
		case "queued":
			counts.QueuedSummarize++
		case "disabled":
			// auto_classify is off: summarization opted out entirely
		default:
			// '' (rows predating the summarizer) or errored runs — the
			// "Summarize missing" action targets exactly these (the
			// relevance gate applies there too, so the count matches
			// what the action can queue).
			if summarizeEligible(it, summarizeMinPoints) {
				counts.Unsummarized++
			}
		}

		if rejectedItem(it, threshold, minPoints) {
			counts.Rejected++
			if len(rejected) < viewRejectedLimit {
				rejected = append(rejected, it)
			}
			continue
		}
		if len(items) < viewItemsLimit {
			items = append(items, it)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, counts, fmt.Errorf("rss: view: iterate items: %w", err)
	}
	return items, rejected, counts, nil
}

// rejectedItem reports whether an item lands in the rejected bucket:
// banned by a rule, manually rejected, over the penalty threshold, or an
// evaluated item below the min_points floor. Threshold/min_points of 0
// disable their respective checks (a zero threshold must not reject
// zero-penalty items).
func rejectedItem(it ItemView, threshold, minPoints float64) bool {
	if it.Banned || it.State == "rejected" {
		return true
	}
	if threshold > 0 && it.PenaltyScore >= threshold {
		return true
	}
	if minPoints > 0 && it.Evaluated && it.Points < minPoints {
		return true
	}
	return false
}

// summarizeEligible is the Go mirror of summarizeEligibleSQL: which articles
// the summarizer drains (and the Summarize missing action) consider work.
// Gate 0 = off (everything); otherwise the article needs a finished
// classification (its relevance is known) and must be a legacy
// non-evaluated row (exempt, like the min_points rejection exemption) or
// score at/above the gate. Items awaiting/failed classification wait — no
// relevance decision, no summary yet.
func summarizeEligible(it ItemView, gate float64) bool {
	if gate <= 0 {
		return true
	}
	if it.ClassifyStatus != "done" {
		return false
	}
	if !it.Evaluated {
		return true
	}
	return it.Points >= gate
}

// parseTagsJSON decodes an item's tags_json column ([]string), tolerating
// empty or malformed values.
func parseTagsJSON(raw string) []string {
	tags := []string{}
	if raw == "" {
		return tags
	}
	if err := json.Unmarshal([]byte(raw), &tags); err != nil {
		return []string{}
	}
	return tags
}

var _ notetype.ViewBuilder = (*Plugin)(nil)
