package rss

// Mistral Batch API pipeline for the reader's two LLM passes
// (rss_classify / rss_summarize, see docs/RSSReader.md §Batch).
//
// When a usage is bound to the Mistral provider (and the reader's
// use_batch toggle is on), the drains do not call the LLM per article:
// every pending article is queued into ONE batch job (custom_id = item id),
// the items are marked classify_status/summary_status 'queued' (invisible
// to the pending selectors, so no job is ever submitted twice for them),
// and the job row lands in ct_rss_batch_jobs. Every refresh — and every
// cron tick, regardless of the reader's fetch interval — polls the active
// jobs; a finished job's results are downloaded, parsed, and stored through
// the exact same store functions as the direct path, with per-request token
// usage reported to the call-stats ledger by internal/llm.
//
// Failure semantics: items only leave 'queued' through an apply (guarded by
// the status), a requeue (job failed/expired → back to 'pending', the next
// drain re-attempts), or their own deletion. A submit failure leaves
// everything 'pending' — work is never lost. A crash between the remote
// submit and the local bookkeeping row orphans one remote job (a rare cost
// edge) but keeps the items pending — the functional state is always safe.
//
// Latency: batch jobs typically complete in ~15 minutes (SLA 24 h), so a
// freshly fetched article is ranked/summarized one or two cron ticks later
// instead of immediately. There is no per-article progress for batch — the
// view reports the job state and the queued counts instead.

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/i5heu/MentisEterna/internal/llm"
	"github.com/i5heu/MentisEterna/pkg/notetype/llminferencer"
)

const (
	batchKindClassify  = "classify"
	batchKindSummarize = "summarize"

	// batchMaxAge bounds how long a job may stay un-applied before the
	// poller gives up on it and requeues its items (Mistral's SLA is 24 h;
	// one hour of grace covers clock skew and a wedged provider status).
	batchMaxAge = 25 * time.Hour

	// batchSubmitLimit caps one submitted job's row count — a file-size
	// sanity bound, far above any realistic refresh backlog.
	batchSubmitLimit = 2000

	// batchOpTimeout bounds one whole remote batch operation (submit, poll,
	// or results download); each HTTP call is additionally capped by the
	// LLM request timeout.
	batchOpTimeout = 5 * time.Minute
)

// batchNoteMu serializes batch submit/apply per reader: the refresh job runs
// with MaxParallel 2, so a cron tick and a forced action may touch the same
// note concurrently (double submit = double charge).
var batchNoteMu sync.Map // int64 noteID → *sync.Mutex

func lockBatchNote(noteID int64) func() {
	v, _ := batchNoteMu.LoadOrStore(noteID, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// --- eligibility (seams: tests replace them; nil = not eligible) ---

// batchEligible reports whether a resolved usage can run through Mistral's
// Batch API: a remote binding (Source note) on the Mistral provider. Local
// pins and config.toml fallbacks are never batched, and neither are other
// providers — the endpoints only exist on La Plateforme.
func batchEligible(res llminferencer.ResolvedChat) bool {
	return res.Source == llminferencer.SourceNote && res.Provider == llminferencer.ProviderMistral
}

// newBatchClassifyClient is the classify SUBMIT seam. It resolves through
// the privacy-guarded path (the classification prompt is built from note
// bodies): a high_private reader or prompt note downgrades to the local LLM
// (never batch-eligible) or is refused when no local endpoint exists, so
// private content never reaches the batch API. On resolver failure it
// returns nil (fail closed).
var newBatchClassifyClient = func(db *sql.DB, readerNoteID, promptNoteID int64) *llm.BatchClient {
	client, res, err := llminferencer.ResolveChatForNotes(db, "rss_classify", readerNoteID, promptNoteID)
	if err != nil || client == nil || !batchEligible(res) {
		return nil
	}
	return llm.NewBatchClientFromChat(client)
}

// newPollBatchClient builds the client used to POLL and APPLY an active job.
// Polling and downloading send no note content, so it resolves without the
// privacy guard — results of an already-paid job are applied even if the
// prompt note turned highly private after submission. When the binding
// moved away from Mistral entirely (or resolution fails), it returns nil:
// the job cannot be polled anymore and the age limit requeues its items.
var newPollBatchClient = func(db *sql.DB, usage string) *llm.BatchClient {
	client, res, err := llminferencer.ResolveChat(db, usage)
	if err != nil || client == nil || !batchEligible(res) {
		return nil
	}
	return llm.NewBatchClientFromChat(client)
}

// newBatchSummarizeClient is the summarize SUBMIT seam. Resolution goes
// through the privacy guard WITH the reader note id: a high_private
// reader's articles are never submitted to a remote batch API — the
// resolution downgrades to the local LLM (never batch-eligible) or is
// refused when no local endpoint exists. On resolver failure it returns nil
// (fail closed); the stage then falls back to the direct drain, which is
// itself privacy-guarded.
var newBatchSummarizeClient = func(db *sql.DB, noteID int64) *llm.BatchClient {
	client, res, err := llminferencer.ResolveChatForNotes(db, "rss_summarize", noteID)
	if err != nil || client == nil || !batchEligible(res) {
		return nil
	}
	return llm.NewBatchClientFromChat(client)
}

// --- job bookkeeping ---

// batchJobRow mirrors one ct_rss_batch_jobs row: an in-flight remote job.
type batchJobRow struct {
	JobID        string
	NoteID       int64
	Kind         string // batchKindClassify | batchKindSummarize
	Model        string
	Status       string // last polled remote status ("submitted" initially)
	PromptNoteID int64
	CreatedAt    time.Time
}

// loadBatchJobs returns the active job rows of one note (noteID 0 = all
// notes), oldest first.
func loadBatchJobs(db *sql.DB, noteID int64) ([]batchJobRow, error) {
	q := `SELECT job_id, note_id, kind, model, status, prompt_note_id, created_at
	      FROM ct_rss_batch_jobs`
	args := []any{}
	if noteID > 0 {
		q += ` WHERE note_id = ?`
		args = append(args, noteID)
	}
	q += ` ORDER BY created_at, id`
	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("rss: batch: load jobs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []batchJobRow
	for rows.Next() {
		var r batchJobRow
		var created string
		if err := rows.Scan(&r.JobID, &r.NoteID, &r.Kind, &r.Model, &r.Status, &r.PromptNoteID, &created); err != nil {
			return nil, err
		}
		r.CreatedAt = parseDBTime(created)
		out = append(out, r)
	}
	return out, rows.Err()
}

// hasActiveBatchJob reports whether a job of the kind is already in flight
// for the note — items waiting while one runs are picked up by its apply
// and the next submit after it, never a second concurrent job.
func hasActiveBatchJob(db *sql.DB, noteID int64, kind string) bool {
	var n int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM ct_rss_batch_jobs WHERE note_id = ? AND kind = ?`, noteID, kind,
	).Scan(&n); err != nil {
		return false
	}
	return n > 0
}

// statusColumn returns the item status/error columns of a batch kind.
func batchStatusColumns(kind string) (status, errCol string, ok bool) {
	switch kind {
	case batchKindClassify:
		return "classify_status", "classify_error", true
	case batchKindSummarize:
		return "summary_status", "summary_error", true
	}
	return "", "", false
}

// submitBatch performs the remote submit and, only once the job exists,
// the local bookkeeping in one transaction: items → 'queued', job row in.
// A submit failure leaves every item 'pending' — nothing is lost, the next
// drain retries.
func submitBatch(db *sql.DB, noteID int64, kind string, bc *llm.BatchClient, reqs []llm.BatchRequest, itemIDs []int64, promptNoteID int64) (int, error) {
	if len(reqs) == 0 || len(itemIDs) == 0 {
		return 0, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), batchOpTimeout)
	defer cancel()
	jobID, err := bc.Submit(ctx, reqs)
	if err != nil {
		return 0, fmt.Errorf("rss: batch submit: %w", err)
	}

	statusCol, errCol, ok := batchStatusColumns(kind)
	if !ok {
		return 0, fmt.Errorf("rss: batch: unknown kind %q", kind)
	}
	tx, err := db.Begin()
	if err != nil {
		return 0, fmt.Errorf("rss: batch: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, id := range itemIDs {
		if _, err := tx.Exec(
			`UPDATE ct_rss_items SET `+statusCol+` = 'queued', `+errCol+` = '' WHERE id = ?`, id,
		); err != nil {
			return 0, fmt.Errorf("rss: batch: mark item %d queued: %w", id, err)
		}
	}
	if _, err := tx.Exec(
		`INSERT INTO ct_rss_batch_jobs (job_id, note_id, kind, model, status, prompt_note_id, created_at)
		 VALUES (?, ?, ?, ?, 'submitted', ?, ?)`,
		jobID, noteID, kind, bc.Model, promptNoteID, nowStr(),
	); err != nil {
		return 0, fmt.Errorf("rss: batch: record job: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("rss: batch: commit: %w", err)
	}
	return len(itemIDs), nil
}

// submitClassifyBatch queues every pending article of the reader into one
// classify job. The system prompt is the reader's currently scoped
// classification prompt; its note id is persisted so the apply can stamp
// prompt_note_id exactly like the direct drain.
func submitClassifyBatch(db *sql.DB, noteID int64, promptRef PromptRef, prompt string, bc *llm.BatchClient) (int, error) {
	unlock := lockBatchNote(noteID)
	defer unlock()

	if hasActiveBatchJob(db, noteID, batchKindClassify) {
		return 0, nil // one job per kind: the apply drains the leftovers
	}
	items, err := loadPendingItemsLimit(db, noteID, batchSubmitLimit)
	if err != nil || len(items) == 0 {
		return 0, err
	}
	system := prompt + classifyContract
	reqs := make([]llm.BatchRequest, 0, len(items))
	ids := make([]int64, 0, len(items))
	for _, it := range items {
		reqs = append(reqs, llm.BatchRequest{
			CustomID: strconv.FormatInt(it.ID, 10),
			Messages: []llm.ChatMessage{
				{Role: "system", Content: system},
				{Role: "user", Content: classifyUserMessage(it.Title, "", it.URL, it.Content)},
			},
		})
		ids = append(ids, it.ID)
	}
	return submitBatch(db, noteID, batchKindClassify, bc, reqs, ids, promptRef.NoteID)
}

// submitSummarizeBatch queues every pending, summarize-eligible summary into
// one summarize job. The reader's relevance gate (`summarize_min_points:`
// body rule) applies exactly like in the direct drain — below-bar articles
// are not submitted (and not charged). Items without article text are
// finished instantly (empty summary, same as the direct drain) — no LLM
// call, no batch row.
func submitSummarizeBatch(db *sql.DB, noteID int64, bc *llm.BatchClient) (int, error) {
	unlock := lockBatchNote(noteID)
	defer unlock()

	if hasActiveBatchJob(db, noteID, batchKindSummarize) {
		return 0, nil
	}
	// Contentless items complete instantly at any relevance — same as the
	// direct drain, ungated: their digest is empty at any points value.
	completeContentlessPending(db, noteID)
	gate := summarizeGate(db, noteID)
	items, err := loadPendingSummariesLimit(db, noteID, gate, batchSubmitLimit)
	if err != nil {
		return 0, err
	}
	system := defaultSummarizerPrompt + summarizeContract
	reqs := make([]llm.BatchRequest, 0, len(items))
	ids := make([]int64, 0, len(items))
	for _, it := range items {
		if it.Content == "" {
			if err := storeSummary(db, it.ID, StructuredSummary{WhatChanged: []string{}, Why: []string{}, Implications: []string{}}); err != nil {
				return 0, err
			}
			continue
		}
		reqs = append(reqs, llm.BatchRequest{
			CustomID: strconv.FormatInt(it.ID, 10),
			Messages: []llm.ChatMessage{
				{Role: "system", Content: system},
				{Role: "user", Content: summarizeUserMessage(it.Title, "", it.URL, it.Content)},
			},
		})
		ids = append(ids, it.ID)
	}
	return submitBatch(db, noteID, batchKindSummarize, bc, reqs, ids, 0)
}

// classifyStage is what a refresh run executes for the evaluation pass:
// the Mistral batch submit when enabled and eligible, else the direct
// per-item drain. A batch submit failure leaves every item pending and
// returns the error for the refresh summary — it must NOT fall through to
// the direct drain (an unreachable batch API would then error-status the
// whole backlog per item) and must not fail the refresh either (the feeds
// were already fetched).
//
// The Jev path (docs/RSSReader.md §15.4) is direct and fast — it is NEVER
// batch-submitted: when the reader's judge resolves to Jev, the drain inside
// classifyPendingItems runs it and no batch job is created.
func classifyStage(db *sql.DB, noteID int64, cfg Config) (int, error) {
	if !cfg.AutoClassify || !cfg.UseBatch {
		return classifyPendingItems(db, noteID, cfg), nil
	}
	if readerJevActive(db, noteID) {
		return classifyPendingItems(db, noteID, cfg), nil
	}
	promptRef, prompt, err := promptText(db, noteID)
	if err != nil {
		// Same degradation as the direct drain (which re-resolves and
		// bails the same way): nothing to classify without a prompt.
		return 0, nil
	}
	bc := newBatchClassifyClient(db, noteID, promptRef.NoteID)
	if bc == nil {
		return classifyPendingItems(db, noteID, cfg), nil
	}
	return submitClassifyBatch(db, noteID, promptRef, prompt, bc)
}

// readerJevActive reports whether the reader's evaluation drain would run on
// the Jev path (judge auto/jev + a resolvable, privacy-cleared Jev binding)
// — used to keep the Mistral batch submit off the Jev path. Resolution is
// SQL-only (no network); the drain re-resolves when it runs.
func readerJevActive(db *sql.DB, noteID int64) bool {
	promptRef, _, err := promptText(db, noteID)
	if err != nil {
		return false
	}
	scoring := classificationScoring(db, noteID)
	jc, _ := jevDrainClient(db, noteID, promptRef.NoteID, scoring.Judge)
	return jc != nil
}

// summarizeStage mirrors classifyStage for the summary pass.
func summarizeStage(db *sql.DB, noteID int64, cfg Config) (int, error) {
	if !cfg.AutoClassify || !cfg.UseBatch {
		return summarizePendingItems(db, noteID, cfg), nil
	}
	bc := newBatchSummarizeClient(db, noteID)
	if bc == nil {
		return summarizePendingItems(db, noteID, cfg), nil
	}
	return submitSummarizeBatch(db, noteID, bc)
}

// --- poll & apply ---

// applyDueBatchJobs polls the active jobs of one note (noteID 0 = all
// notes' jobs) and applies everything that finished. Poll errors are
// swallowed per job (transient network trouble → the next tick retries);
// the returned count is the number of items whose results were applied.
func applyDueBatchJobs(db *sql.DB, noteID int64) int {
	rows, err := loadBatchJobs(db, noteID)
	if err != nil {
		return 0
	}
	applied := 0
	for _, row := range rows {
		bc := newPollBatchClient(db, "rss_"+row.Kind)
		if bc == nil {
			// The binding moved away from Mistral (or resolution fails):
			// the job cannot be polled. The age limit still requeues the
			// items so they are never stuck forever.
			if time.Since(row.CreatedAt) > batchMaxAge {
				requeueBatchItems(db, row)
				deleteBatchJobRow(db, row.JobID)
			}
			continue
		}
		n, err := pollOneBatchJob(db, row, bc)
		if err != nil {
			continue // transient: keep the row, retry next tick
		}
		applied += n
	}
	return applied
}

// pollOneBatchJob advances one job: apply finished results (or requeue on
// failure/expiry), keep in-flight jobs waiting.
func pollOneBatchJob(db *sql.DB, row batchJobRow, bc *llm.BatchClient) (int, error) {
	unlock := lockBatchNote(row.NoteID)
	defer unlock()

	ctx, cancel := context.WithTimeout(context.Background(), batchOpTimeout)
	defer cancel()
	job, err := bc.Job(ctx, row.JobID)
	if err != nil {
		return 0, err
	}
	if job.Status != row.Status {
		_, _ = db.Exec(`UPDATE ct_rss_batch_jobs SET status = ? WHERE job_id = ?`, job.Status, row.JobID)
	}

	switch {
	// Terminal with results — the normal path. Partial/unknown terminal
	// states with an output file apply the same way: each row carries its
	// own status, uncovered items are requeued below.
	case job.OutputFile != "":
		results, err := bc.Results(ctx, job.OutputFile)
		if err != nil {
			return 0, err
		}
		applied := applyBatchResults(db, row, results)
		// Items still queued without a row result (request dropped by the
		// provider): back to pending — the next drain re-attempts them.
		requeueBatchItems(db, row)
		cleanupBatchFiles(ctx, bc, job)
		deleteBatchJobRow(db, row.JobID)
		return applied, nil

	// Failed, cancelled, or past the age limit: requeue everything.
	case !job.InFlight() || time.Since(row.CreatedAt) > batchMaxAge:
		requeueBatchItems(db, row)
		cleanupBatchFiles(ctx, bc, job)
		deleteBatchJobRow(db, row.JobID)
		return 0, nil
	}
	return 0, nil
}

// applyBatchResults stores one job's result rows through the same parsers
// and store functions as the direct path. The batch has no corrective
// retry: a malformed reply becomes a per-item error the user can see (and
// re-evaluate) — never a silent skip.
func applyBatchResults(db *sql.DB, row batchJobRow, results []llm.BatchResult) int {
	switch row.Kind {
	case batchKindClassify:
		return applyClassifyBatchResults(db, row, results)
	case batchKindSummarize:
		return applySummarizeBatchResults(db, row, results)
	}
	return 0
}

// batchItemInNote reports whether itemID belongs to a feed of noteID. The
// batch provider controls custom_id, so every apply-path write is scoped to
// the job's own reader note: a hostile or compromised provider must not be
// able to write classification, summary, or error text into another
// reader's items.
func batchItemInNote(db *sql.DB, noteID, itemID int64) bool {
	var n int
	err := db.QueryRow(
		`SELECT COUNT(*) FROM ct_rss_items i
		 JOIN ct_rss_feeds f ON f.id = i.feed_id
		 WHERE i.id = ? AND f.note_id = ?`, itemID, noteID,
	).Scan(&n)
	return err == nil && n > 0
}

func applyClassifyBatchResults(db *sql.DB, row batchJobRow, results []llm.BatchResult) int {
	scoring := classificationScoring(db, row.NoteID)
	applied := 0
	for _, r := range results {
		itemID, err := strconv.ParseInt(r.CustomID, 10, 64)
		if err != nil {
			continue // not one of ours (should not happen) — ignore
		}
		if !batchItemInNote(db, row.NoteID, itemID) {
			continue // provider-controlled id outside the job's note
		}
		if r.Err != "" {
			setBatchItemError(db, batchKindClassify, itemID, r.Err)
			continue
		}
		c, perr := parseClassification(r.Content)
		if perr != nil {
			setBatchItemError(db, batchKindClassify, itemID, "invalid model output: "+perr.Error())
			continue
		}
		penalty := itemPenaltyScore(db, itemID)
		ok, serr := storeClassificationGuarded(db, itemID, row.PromptNoteID, c, scoring, penalty, "queued")
		if serr != nil {
			setBatchItemError(db, batchKindClassify, itemID, serr.Error())
			continue
		}
		if ok {
			applied++
		}
	}
	return applied
}

func applySummarizeBatchResults(db *sql.DB, row batchJobRow, results []llm.BatchResult) int {
	applied := 0
	for _, r := range results {
		itemID, err := strconv.ParseInt(r.CustomID, 10, 64)
		if err != nil {
			continue
		}
		if !batchItemInNote(db, row.NoteID, itemID) {
			continue // provider-controlled id outside the job's note
		}
		if r.Err != "" {
			setBatchItemError(db, batchKindSummarize, itemID, r.Err)
			continue
		}
		s, perr := parseSummary(r.Content)
		if perr != nil {
			setBatchItemError(db, batchKindSummarize, itemID, "invalid model output: "+perr.Error())
			continue
		}
		ok, serr := storeSummaryGuarded(db, itemID, s, "queued")
		if serr != nil {
			setBatchItemError(db, batchKindSummarize, itemID, serr.Error())
			continue
		}
		if ok {
			applied++
		}
	}
	return applied
}

// setBatchItemError marks one item errored with a bounded message — same
// shape the direct drains write, visible in the reader.
func setBatchItemError(db *sql.DB, kind string, itemID int64, msg string) {
	if len(msg) > 500 {
		msg = msg[:500]
	}
	statusCol, errCol, ok := batchStatusColumns(kind)
	if !ok {
		return
	}
	_, _ = db.Exec(`UPDATE ct_rss_items SET `+statusCol+` = 'error', `+errCol+` = ? WHERE id = ?`, msg, itemID)
}

// itemPenaltyScore reads an item's CURRENT rule penalty — rules may change
// while a job is in flight; the apply scores against what is in effect now,
// exactly like reapply_rules does.
func itemPenaltyScore(db *sql.DB, itemID int64) float64 {
	var p float64
	if err := db.QueryRow(`SELECT penalty_score FROM ct_rss_items WHERE id = ?`, itemID).Scan(&p); err != nil {
		return 0
	}
	return p
}

// requeueBatchItems resets every still-queued item of the note back to
// 'pending' (guarded by the note's feeds, so only this reader's items
// move). Leftover queued items with no job row can never wedge.
func requeueBatchItems(db *sql.DB, row batchJobRow) {
	statusCol, errCol, ok := batchStatusColumns(row.Kind)
	if !ok {
		return
	}
	_, _ = db.Exec(
		`UPDATE ct_rss_items SET `+statusCol+` = 'pending', `+errCol+` = ''
		 WHERE feed_id IN (SELECT id FROM ct_rss_feeds WHERE note_id = ?)
		   AND `+statusCol+` = 'queued'`, row.NoteID,
	)
}

func deleteBatchJobRow(db *sql.DB, jobID string) {
	_, _ = db.Exec(`DELETE FROM ct_rss_batch_jobs WHERE job_id = ?`, jobID)
}

// cleanupBatchFiles deletes the job's input/output/error files — they would
// otherwise linger in the provider workspace forever (best effort).
func cleanupBatchFiles(ctx context.Context, bc *llm.BatchClient, job llm.BatchJob) {
	for _, f := range append(append([]string{}, job.InputFiles...), job.OutputFile, job.ErrorFile) {
		if f == "" {
			continue
		}
		_ = bc.DeleteFile(ctx, f)
	}
}

// batchQueuedCounts returns how many items are queued in in-flight jobs,
// per kind, for the view.
func batchQueuedCounts(db *sql.DB, noteID int64) (classify, summarize int) {
	_ = db.QueryRow(
		`SELECT
		   COALESCE(SUM(CASE WHEN i.classify_status = 'queued' THEN 1 ELSE 0 END), 0),
		   COALESCE(SUM(CASE WHEN i.summary_status = 'queued' THEN 1 ELSE 0 END), 0)
		 FROM ct_rss_items i
		 JOIN ct_rss_feeds f ON f.id = i.feed_id
		 WHERE f.note_id = ?`, noteID,
	).Scan(&classify, &summarize)
	return classify, summarize
}
