package rss

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/internal/llm"
	"github.com/i5heu/MentisEterna/pkg/notetype"
	"github.com/i5heu/MentisEterna/pkg/notetype/llminferencer"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
)

// TestCovrssBatchStatusColumnsUnknownKind covers the unknown-kind branch of
// the status-column mapper and its callers' early returns.
func TestCovrssBatchStatusColumnsUnknownKind(t *testing.T) {
	if status, errCol, ok := batchStatusColumns("bogus"); ok || status != "" || errCol != "" {
		t.Errorf("batchStatusColumns(bogus) = (%q, %q, %v), want empty/not-ok", status, errCol, ok)
	}
	// setBatchItemError with an unknown kind is a silent no-op.
	p, d, noteID, feedID := summarizeFixture(t)
	itemID := covrssInsertItem(t, d, feedID, "k1", "Item", "content")
	setBatchItemError(d.DB, "bogus", itemID, "msg")
	var status string
	if err := d.QueryRow(`SELECT classify_status FROM ct_rss_items WHERE id = ?`, itemID).Scan(&status); err != nil {
		t.Fatalf("load item: %v", err)
	}
	if status != "pending" {
		t.Errorf("classify_status = %q, want untouched pending", status)
	}
	// requeueBatchItems with an unknown kind is a silent no-op too.
	requeueBatchItems(d.DB, batchJobRow{Kind: "bogus", NoteID: noteID})
	_ = p
}

// TestCovrssSetBatchItemErrorTruncation covers the 500-char cap on batch
// item error messages.
func TestCovrssSetBatchItemErrorTruncation(t *testing.T) {
	_, d, _, feedID := summarizeFixture(t)
	itemID := covrssInsertItem(t, d, feedID, "k1", "Item", "content")
	setBatchItemError(d.DB, batchKindClassify, itemID, strings.Repeat("e", 600))
	var msg string
	if err := d.QueryRow(`SELECT classify_error FROM ct_rss_items WHERE id = ?`, itemID).Scan(&msg); err != nil {
		t.Fatalf("load error: %v", err)
	}
	if len(msg) != 500 {
		t.Errorf("classify_error len = %d, want 500", len(msg))
	}
}

// TestCovrssItemPenaltyScoreMissingRow covers the penalty reader's
// missing-row degradation: an unknown item id scores zero penalty.
func TestCovrssItemPenaltyScoreMissingRow(t *testing.T) {
	_, d, _, _ := summarizeFixture(t)
	if p := itemPenaltyScore(d.DB, 999999); p != 0 {
		t.Errorf("penalty = %v, want 0 for a missing row", p)
	}
}

// TestCovrssHasActiveBatchJobQueryError covers the active-job check's
// error degradation: a schema-less database reports no active job.
func TestCovrssHasActiveBatchJobQueryError(t *testing.T) {
	bare := covrssBareDB(t)
	if hasActiveBatchJob(bare, 1, batchKindClassify) {
		t.Error("bare DB must report no active job")
	}
}

// TestCovrssLoadBatchJobsQueryError covers the job loader's query error
// branch with a schema-less database.
func TestCovrssLoadBatchJobsQueryError(t *testing.T) {
	bare := covrssBareDB(t)
	if _, err := loadBatchJobs(bare, 0); err == nil ||
		!strings.Contains(err.Error(), "load jobs") {
		t.Errorf("err = %v, want a load-jobs error", err)
	}
}

// TestCovrssLoadBatchJobsScanError covers the job loader's scan error
// branch: prompt_note_id holds TEXT that cannot scan into an int64.
func TestCovrssLoadBatchJobsScanError(t *testing.T) {
	_, d, noteID, _ := summarizeFixture(t)
	seedBatchJob(t, d, noteID, batchKindClassify, "job-1", 0)
	if _, err := d.Exec(`UPDATE ct_rss_batch_jobs SET prompt_note_id = 'abc' WHERE job_id = 'job-1'`); err != nil {
		t.Fatalf("poison prompt_note_id: %v", err)
	}
	if _, err := loadBatchJobs(d.DB, noteID); err == nil {
		t.Error("expected a scan error for the poisoned prompt_note_id")
	}
}

// TestCovrssSubmitBatchEmptyAndUnknownKind covers submitBatch's early
// returns: empty request lists are a no-op, and an unknown kind fails
// after the remote submit (the provider job is orphaned but no local
// state is corrupted).
func TestCovrssSubmitBatchEmptyAndUnknownKind(t *testing.T) {
	st := newRSSMistralStub(t)
	_, d, noteID, _ := summarizeFixture(t)

	// Empty requests → no-op without touching the client (nil is safe).
	n, err := submitBatch(d.DB, noteID, batchKindClassify, nil, nil, nil, 0)
	if err != nil || n != 0 {
		t.Errorf("empty submit = (%d, %v), want (0, nil)", n, err)
	}

	// Unknown kind: the remote submit succeeds, then the kind check fails.
	reqs := []llm.BatchRequest{{CustomID: "1", Messages: []llm.ChatMessage{{Role: "user", Content: "x"}}}}
	if _, err := submitBatch(d.DB, noteID, "bogus", st.client(), reqs, []int64{1}, 0); err == nil ||
		!strings.Contains(err.Error(), "unknown kind") {
		t.Errorf("err = %v, want an unknown-kind error", err)
	}
	// No local job row was recorded.
	if n := countBatchJobs(t, d); n != 0 {
		t.Errorf("job rows = %d, want 0", n)
	}
}

// TestCovrssSubmitBatchDBErrors covers submitBatch's local-bookkeeping
// error branches: begin-tx failure (closed DB), a blocked item update
// (trigger), and a missing job table (record insert fails).
func TestCovrssSubmitBatchDBErrors(t *testing.T) {
	st := newRSSMistralStub(t)
	reqs := []llm.BatchRequest{{CustomID: "1", Messages: []llm.ChatMessage{{Role: "user", Content: "x"}}}}

	// Closed DB: the remote submit succeeds, the local tx begin fails.
	if _, err := submitBatch(covrssClosedDB(t), 1, batchKindClassify, st.client(), reqs, []int64{1}, 0); err == nil ||
		!strings.Contains(err.Error(), "begin tx") {
		t.Errorf("closed DB: err = %v, want a begin-tx error", err)
	}

	// Blocked item UPDATE: the mark-queued write fails inside the tx.
	_, d, noteID, feedID := summarizeFixture(t)
	itemID := covrssInsertItem(t, d, feedID, "k1", "Item", "content")
	covrssFailTrigger(t, d, "covrss_block_batch_queue", "UPDATE", "ct_rss_items")
	reqs2 := []llm.BatchRequest{{CustomID: strconv.FormatInt(itemID, 10), Messages: []llm.ChatMessage{{Role: "user", Content: "x"}}}}
	if _, err := submitBatch(d.DB, noteID, batchKindClassify, st.client(), reqs2, []int64{itemID}, 0); err == nil ||
		!strings.Contains(err.Error(), "mark item") {
		t.Errorf("blocked update: err = %v, want a mark-item error", err)
	}
	// The tx rolled back: the item keeps its pending status.
	if status, _ := itemClassifyStatus(t, d, itemID); status != "pending" {
		t.Errorf("classify_status = %q, want pending after rollback", status)
	}

	// Missing job table: the record INSERT fails.
	_, d2, noteID2, feedID2 := summarizeFixture(t)
	itemID2 := covrssInsertItem(t, d2, feedID2, "k1", "Item", "content")
	if _, err := d2.Exec(`DROP TABLE ct_rss_batch_jobs`); err != nil {
		t.Fatalf("drop jobs table: %v", err)
	}
	reqs3 := []llm.BatchRequest{{CustomID: strconv.FormatInt(itemID2, 10), Messages: []llm.ChatMessage{{Role: "user", Content: "x"}}}}
	if _, err := submitBatch(d2.DB, noteID2, batchKindClassify, st.client(), reqs3, []int64{itemID2}, 0); err == nil ||
		!strings.Contains(err.Error(), "record job") {
		t.Errorf("missing job table: err = %v, want a record-job error", err)
	}
}

// TestCovrssSubmitClassifyBatchEmptyBacklog covers the classify submit's
// empty-backlog early return: nothing pending means no job and no error.
func TestCovrssSubmitClassifyBatchEmptyBacklog(t *testing.T) {
	_, d, noteID, _ := summarizeFixture(t)
	// No items at all → nothing to submit; the batch client is never used.
	n, err := submitClassifyBatch(d.DB, noteID, PromptRef{}, "prompt", nil)
	if err != nil || n != 0 {
		t.Errorf("empty backlog = (%d, %v), want (0, nil)", n, err)
	}
	if n := countBatchJobs(t, d); n != 0 {
		t.Errorf("job rows = %d, want 0", n)
	}
}

// TestCovrssSubmitSummarizeBatchActiveJob covers the summarize submit's
// one-job-per-kind guard: an active summarize job blocks a second submit.
func TestCovrssSubmitSummarizeBatchActiveJob(t *testing.T) {
	_, d, noteID, feedID := summarizeFixture(t)
	itemID := covrssInsertItem(t, d, feedID, "k1", "Item", "content")
	if _, err := d.Exec(`UPDATE ct_rss_items SET summary_status = 'pending' WHERE id = ?`, itemID); err != nil {
		t.Fatalf("mark pending: %v", err)
	}
	seedBatchJob(t, d, noteID, batchKindSummarize, "job-s", 0)

	n, err := submitSummarizeBatch(d.DB, noteID, nil) // client never reached
	if err != nil || n != 0 {
		t.Errorf("active job = (%d, %v), want (0, nil)", n, err)
	}
}

// TestCovrssSubmitSummarizeBatchLoadError covers the summarize submit's
// loader error branch with a schema-less database (the contentless sweeper
// and gate degrade silently, the loader fails).
func TestCovrssSubmitSummarizeBatchLoadError(t *testing.T) {
	bare := covrssBareDB(t)
	if _, err := submitSummarizeBatch(bare, 1, nil); err == nil {
		t.Error("bare DB: expected a load error")
	}
}

// TestCovrssSubmitSummarizeBatchContentlessStoreError covers the
// contentless fast-path's store error: with the sweeper's UPDATE blocked
// by a trigger, the contentless item reaches the submit loop and its
// instant store fails there.
func TestCovrssSubmitSummarizeBatchContentlessStoreError(t *testing.T) {
	st := newRSSMistralStub(t)
	_, d, noteID, feedID := summarizeFixture(t)
	setNoteBody(t, d, noteID, "summarize_min_points: 0\n")
	if _, err := d.Exec(`INSERT INTO ct_rss_items (feed_id, item_key, title, fetched_at, feed_content, summary_status)
		VALUES (?, 'empty', 'Empty', ?, '', 'pending')`, feedID, nowStr()); err != nil {
		t.Fatalf("seed empty item: %v", err)
	}
	// Block every item UPDATE: the contentless sweeper fails silently, the
	// loader still selects the pending item, and the in-loop instant store
	// fails.
	covrssFailTrigger(t, d, "covrss_block_contentless", "UPDATE", "ct_rss_items")

	if _, err := submitSummarizeBatch(d.DB, noteID, st.client()); err == nil {
		t.Error("expected the contentless store error")
	}
}

// TestCovrssClassifyStagePromptFailure covers classifyStage's prompt
// resolution failure: with no notes table the stage reports (0, nil) —
// the same degradation as the direct drain.
func TestCovrssClassifyStagePromptFailure(t *testing.T) {
	bare := covrssBareDB(t)
	n, err := classifyStage(bare, 1, Config{AutoClassify: true, UseBatch: true})
	if err != nil || n != 0 {
		t.Errorf("classifyStage = (%d, %v), want (0, nil)", n, err)
	}
}

// TestCovrssSummarizeStageDirectPath covers summarizeStage's direct-drain
// branch (auto-classify off) and its no-batch-client fallback.
func TestCovrssSummarizeStageDirectPath(t *testing.T) {
	// AutoClassify off → straight to the direct drain (which no-ops).
	_, d, noteID, _ := summarizeFixture(t)
	n, err := summarizeStage(d.DB, noteID, Config{AutoClassify: false, UseBatch: true})
	if err != nil || n != 0 {
		t.Errorf("summarizeStage(off) = (%d, %v), want (0, nil)", n, err)
	}

	// UseBatch on but no Mistral binding → the direct drain runs. Stub the
	// summarizer so the drain is hermetic, and seed one eligible item.
	calls := stubSummarizer(t, nil, nil)
	_, d2, noteID2, feedID2 := summarizeFixture(t)
	setNoteBody(t, d2, noteID2, "summarize_min_points: 0\n")
	itemID := covrssInsertItem(t, d2, feedID2, "k1", "Item", "A real article body.")
	if _, err := d2.Exec(`UPDATE ct_rss_items SET summary_status = 'pending' WHERE id = ?`, itemID); err != nil {
		t.Fatalf("mark pending: %v", err)
	}
	n, err = summarizeStage(d2.DB, noteID2, Config{AutoClassify: true, UseBatch: true})
	if err != nil {
		t.Fatalf("summarizeStage: %v", err)
	}
	if n != 1 || *calls != 1 {
		t.Errorf("summarizeStage = (%d, calls %d), want (1, 1) via the direct drain", n, *calls)
	}
}

// TestCovrssApplyDueBatchJobsLoadError covers the poller's load failure:
// a schema-less database applies nothing.
func TestCovrssApplyDueBatchJobsLoadError(t *testing.T) {
	bare := covrssBareDB(t)
	if n := applyDueBatchJobs(bare, 0); n != 0 {
		t.Errorf("applied = %d, want 0", n)
	}
}

// TestCovrssPollOneBatchJobErrors covers pollOneBatchJob's remote error
// branches: the job GET fails (unreachable provider) and the results
// download fails (output file unreadable).
func TestCovrssPollOneBatchJobErrors(t *testing.T) {
	_, d, noteID, feedID := summarizeFixture(t)
	itemID := covrssInsertItem(t, d, feedID, "k1", "Item", "content")
	if _, err := d.Exec(`UPDATE ct_rss_items SET classify_status = 'queued' WHERE id = ?`, itemID); err != nil {
		t.Fatalf("queue item: %v", err)
	}
	seedBatchJob(t, d, noteID, batchKindClassify, "job-1", 0)
	row := batchJobRow{JobID: "job-1", NoteID: noteID, Kind: batchKindClassify, Status: "submitted", CreatedAt: time.Now()}

	// Unreachable provider: connection refused on every call.
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := dead.URL
	dead.Close()
	bc := llm.NewBatchClient(deadURL, "m", "k")
	if _, err := pollOneBatchJob(d.DB, row, bc); err == nil {
		t.Error("unreachable provider: expected a job-GET error")
	}
	// The job row survives a transient poll failure.
	if n := countBatchJobs(t, d); n != 1 {
		t.Errorf("job rows = %d, want 1 (kept for retry)", n)
	}

	// Results download failure: the job reports SUCCESS with an output
	// file, but the file content endpoint fails.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/batch/jobs/job-1", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"job-1","status":"SUCCESS","output_file":"file-out","input_files":["file-in"]}`))
	})
	mux.HandleFunc("GET /v1/files/file-out/content", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusInternalServerError)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	bc2 := llm.NewBatchClient(srv.URL, "m", "k")
	if _, err := pollOneBatchJob(d.DB, row, bc2); err == nil {
		t.Error("failing results download: expected an error")
	}
}

// TestCovrssPollOneBatchJobInFlight covers the still-running branch: a
// QUEUED job with a working client stays untouched, and a status change is
// persisted on the job row.
func TestCovrssPollOneBatchJobInFlight(t *testing.T) {
	st := newRSSMistralStub(t)
	_, d, noteID, _ := summarizeFixture(t)
	seedBatchJob(t, d, noteID, batchKindClassify, "job-1", 0)
	row := batchJobRow{JobID: "job-1", NoteID: noteID, Kind: batchKindClassify, Status: "submitted", CreatedAt: time.Now()}

	// The stub serves QUEUED: in flight, no output file → (0, nil), row kept.
	st.jobStatus = llm.BatchStatusQueued
	n, err := pollOneBatchJob(d.DB, row, st.client())
	if err != nil || n != 0 {
		t.Errorf("in-flight poll = (%d, %v), want (0, nil)", n, err)
	}
	if n := countBatchJobs(t, d); n != 1 {
		t.Errorf("job rows = %d, want 1 (still in flight)", n)
	}

	// A status change (QUEUED → RUNNING) is persisted on the row.
	st.jobStatus = llm.BatchStatusRunning
	if _, err := pollOneBatchJob(d.DB, row, st.client()); err != nil {
		t.Fatalf("running poll: %v", err)
	}
	var status string
	if err := d.QueryRow(`SELECT status FROM ct_rss_batch_jobs WHERE job_id = 'job-1'`).Scan(&status); err != nil {
		t.Fatalf("load job: %v", err)
	}
	if status != llm.BatchStatusRunning {
		t.Errorf("job status = %q, want RUNNING persisted", status)
	}
}

// TestCovrssApplyDueBatchJobsPollErrorContinues covers the poller's
// per-job error swallowing: one unreachable job does not stop the tick.
func TestCovrssApplyDueBatchJobsPollErrorContinues(t *testing.T) {
	_, d, noteID, feedID := summarizeFixture(t)
	itemID := covrssInsertItem(t, d, feedID, "k1", "Item", "content")
	if _, err := d.Exec(`UPDATE ct_rss_items SET classify_status = 'queued' WHERE id = ?`, itemID); err != nil {
		t.Fatalf("queue item: %v", err)
	}
	seedBatchJob(t, d, noteID, batchKindClassify, "job-1", 0)

	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := dead.URL
	dead.Close()
	stubBatchSeams(t, nil, nil, llm.NewBatchClient(deadURL, "m", "k"))

	if n := applyDueBatchJobs(d.DB, noteID); n != 0 {
		t.Errorf("applied = %d, want 0 (poll failed, swallowed)", n)
	}
	// The row and the queued item survive for the next tick.
	if n := countBatchJobs(t, d); n != 1 {
		t.Errorf("job rows = %d, want 1", n)
	}
	if status, _ := itemClassifyStatus(t, d, itemID); status != "queued" {
		t.Errorf("classify_status = %q, want still queued", status)
	}
}

// TestCovrssApplyBatchResultsUnknownKind covers the result applier's
// unknown-kind branch.
func TestCovrssApplyBatchResultsUnknownKind(t *testing.T) {
	_, d, _, _ := summarizeFixture(t)
	if n := applyBatchResults(d.DB, batchJobRow{Kind: "bogus", NoteID: 1}, nil); n != 0 {
		t.Errorf("applied = %d, want 0", n)
	}
}

// TestCovrssApplyClassifyBatchResultsBadCustomID covers the classify
// applier's unparseable custom_id skip: a foreign result row is ignored.
func TestCovrssApplyClassifyBatchResultsBadCustomID(t *testing.T) {
	st := newRSSMistralStub(t)
	d, noteID, _, ids := batchFixture(t, 1)
	stubBatchSeams(t, st.client(), st.client(), st.client())

	if _, err := d.Exec(`UPDATE ct_rss_items SET classify_status = 'queued' WHERE id = ?`, ids[0]); err != nil {
		t.Fatalf("queue item: %v", err)
	}
	seedBatchJob(t, d, noteID, batchKindClassify, "job-1", 0)
	st.jobStatus = llm.BatchStatusSuccess
	// One foreign row (unparseable custom_id) + one valid row.
	st.results = `{"id":"r0","custom_id":"not-a-number","response":null,"error":{"message":"x"}}` + "\n" +
		batchResultJSON(t, ids[0], http.StatusOK, stubClassifyJSON)

	if applied := applyDueBatchJobs(d.DB, noteID); applied != 1 {
		t.Errorf("applied = %d, want 1 (foreign row ignored)", applied)
	}
}

// TestCovrssApplyClassifyBatchResultsStoreError covers the classify
// applier's store-error branch: a blocked guarded store becomes a visible
// per-item error attempt (itself blocked by the same trigger) and the apply
// counts nothing.
func TestCovrssApplyClassifyBatchResultsStoreError(t *testing.T) {
	st := newRSSMistralStub(t)
	d, noteID, _, ids := batchFixture(t, 1)
	stubBatchSeams(t, st.client(), st.client(), st.client())

	if _, err := d.Exec(`UPDATE ct_rss_items SET classify_status = 'queued' WHERE id = ?`, ids[0]); err != nil {
		t.Fatalf("queue item: %v", err)
	}
	seedBatchJob(t, d, noteID, batchKindClassify, "job-1", 0)
	covrssFailTrigger(t, d, "covrss_block_batch_apply", "UPDATE", "ct_rss_items")
	st.jobStatus = llm.BatchStatusSuccess
	st.results = batchResultJSON(t, ids[0], http.StatusOK, stubClassifyJSON)

	if applied := applyDueBatchJobs(d.DB, noteID); applied != 0 {
		t.Errorf("applied = %d, want 0 (store blocked)", applied)
	}
	// The item was never overwritten: still queued (the requeue write is
	// blocked by the same trigger).
	if status, _ := itemClassifyStatus(t, d, ids[0]); status != "queued" {
		t.Errorf("classify_status = %q, want queued (writes blocked)", status)
	}
}

// TestCovrssApplySummarizeBatchResultsErrorRows covers the summarize
// applier's per-row failure branches: unparseable custom_id, a row-level
// error, an invalid model output, and a blocked store.
func TestCovrssApplySummarizeBatchResultsErrorRows(t *testing.T) {
	st := newRSSMistralStub(t)
	d, noteID, _, ids := batchFixture(t, 4)
	stubBatchSeams(t, st.client(), st.client(), st.client())

	for _, id := range ids {
		if _, err := d.Exec(`UPDATE ct_rss_items SET summary_status = 'queued' WHERE id = ?`, id); err != nil {
			t.Fatalf("queue item: %v", err)
		}
	}
	seedBatchJob(t, d, noteID, batchKindSummarize, "job-1", 0)
	st.jobStatus = llm.BatchStatusSuccess
	st.results = strings.Join([]string{
		`{"id":"r0","custom_id":"bogus","response":null,"error":{"message":"x"}}`,
		`{"id":"r1","custom_id":"` + strconv.FormatInt(ids[0], 10) + `","response":null,"error":{"message":"quota"}}`,
		batchResultJSON(t, ids[1], http.StatusOK, "this is not json"),
		batchResultJSON(t, ids[2], http.StatusOK, stubSummaryJSON),
		// ids[3] has no result row → requeued below.
	}, "\n")

	applied := applyDueBatchJobs(d.DB, noteID)
	if applied != 1 {
		t.Errorf("applied = %d, want 1 (only the valid summary row)", applied)
	}
	if status, msg := itemSummaryStatus(t, d, ids[0]); status != "error" || !strings.Contains(msg, "quota") {
		t.Errorf("error row = (%q, %q), want a visible quota error", status, msg)
	}
	if status, msg := itemSummaryStatus(t, d, ids[1]); status != "error" || !strings.Contains(msg, "invalid model output") {
		t.Errorf("invalid row = (%q, %q), want an invalid-output error", status, msg)
	}
	if status, _ := itemSummaryStatus(t, d, ids[2]); status != "done" {
		t.Errorf("valid row summary_status = %q, want done", status)
	}
	if status, _ := itemSummaryStatus(t, d, ids[3]); status != "pending" {
		t.Errorf("dropped row summary_status = %q, want requeued pending", status)
	}
}

// TestCovrssApplySummarizeBatchResultsStoreError covers the summarize
// applier's store-error branch via a blocked guarded store.
func TestCovrssApplySummarizeBatchResultsStoreError(t *testing.T) {
	st := newRSSMistralStub(t)
	d, noteID, _, ids := batchFixture(t, 1)
	stubBatchSeams(t, st.client(), st.client(), st.client())

	if _, err := d.Exec(`UPDATE ct_rss_items SET summary_status = 'queued' WHERE id = ?`, ids[0]); err != nil {
		t.Fatalf("queue item: %v", err)
	}
	seedBatchJob(t, d, noteID, batchKindSummarize, "job-1", 0)
	covrssFailTrigger(t, d, "covrss_block_summary_apply", "UPDATE", "ct_rss_items")
	st.jobStatus = llm.BatchStatusSuccess
	st.results = batchResultJSON(t, ids[0], http.StatusOK, stubSummaryJSON)

	if applied := applyDueBatchJobs(d.DB, noteID); applied != 0 {
		t.Errorf("applied = %d, want 0 (store blocked)", applied)
	}
}

// TestCovrssBatchSeamsMistralBinding covers the production batch-client
// seams against a real Mistral-bound inferencer note: the classify submit
// seam (privacy-guarded resolution) and the poll seam both build clients,
// while a non-Mistral provider binding yields nil (never batched).
func TestCovrssBatchSeamsMistralBinding(t *testing.T) {
	p := notetype.Registry[PluginID].(*Plugin)
	d := plugintest.DB(t, p)
	if err := notetype.Registry["llm_inferencer"].InitSchema(d.DB); err != nil {
		t.Fatalf("llm_inferencer schema: %v", err)
	}
	folder := createTestNote(t, d, "News", "standard", 0)
	reader := createTestNote(t, d, "Reader", PluginID, folder)
	inferencer := createTestNote(t, d, "Inferencer", "llm_inferencer", folder)

	// Mistral provider binding rss_classify + rss_summarize → eligible.
	saveInferencerCfg(t, d, inferencer, `{
		"provider": "mistral",
		"api_key": "sk-mistral",
		"default_tier": "small",
		"tiers": {"small": {"model": "mistral-small-latest"}},
		"usages": {"rss_classify": {"tier": "small"}, "rss_summarize": {"tier": "small"}}
	}`)

	if bc := newBatchClassifyClient(d.DB, reader, 0); bc == nil {
		t.Error("Mistral binding: newBatchClassifyClient returned nil, want a client")
	} else if bc.Model != "mistral-small-latest" {
		t.Errorf("batch client model = %q, want mistral-small-latest", bc.Model)
	}
	if bc := newPollBatchClient(d.DB, "rss_classify"); bc == nil {
		t.Error("Mistral binding: newPollBatchClient returned nil, want a client")
	}
	if bc := newBatchSummarizeClient(d.DB, reader); bc == nil {
		t.Error("Mistral binding: newBatchSummarizeClient returned nil, want a client")
	}

	// Rebind to a non-Mistral provider → never batched.
	saveInferencerCfg(t, d, inferencer, `{
		"provider": "compatible",
		"base_url": "https://llm.example.com/v1",
		"api_key": "sk-x",
		"default_tier": "small",
		"tiers": {"small": {"model": "prov/small"}},
		"usages": {"rss_classify": {"tier": "small"}, "rss_summarize": {"tier": "small"}}
	}`)
	if bc := newBatchClassifyClient(d.DB, reader, 0); bc != nil {
		t.Error("compatible provider: newBatchClassifyClient must return nil")
	}
	if bc := newPollBatchClient(d.DB, "rss_classify"); bc != nil {
		t.Error("compatible provider: newPollBatchClient must return nil")
	}
	_ = p
}

// TestCovrssBatchEligibleMatrix pins batchEligible's routing matrix
// directly: only a note-sourced Mistral binding is batch-eligible.
func TestCovrssBatchEligibleMatrix(t *testing.T) {
	cases := []struct {
		name string
		res  llminferencer.ResolvedChat
		want bool
	}{
		{"note+mistral", llminferencer.ResolvedChat{Source: llminferencer.SourceNote, Provider: llminferencer.ProviderMistral}, true},
		{"note+other", llminferencer.ResolvedChat{Source: llminferencer.SourceNote, Provider: llminferencer.ProviderOpenRouter}, false},
		{"config+mistral", llminferencer.ResolvedChat{Source: llminferencer.SourceConfig, Provider: llminferencer.ProviderMistral}, false},
		{"local", llminferencer.ResolvedChat{Source: llminferencer.SourceLocal, Provider: ""}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := batchEligible(tc.res); got != tc.want {
				t.Errorf("batchEligible(%+v) = %v, want %v", tc.res, got, tc.want)
			}
		})
	}
}

// TestCovrssRequeueBatchItemsScoped pins the requeue's note scoping: only
// the job's own reader's queued items return to pending.
func TestCovrssRequeueBatchItemsScoped(t *testing.T) {
	p, d, noteID, feedID := summarizeFixture(t)
	mineID := covrssInsertItem(t, d, feedID, "mine", "Mine", "content")
	if _, err := d.Exec(`UPDATE ct_rss_items SET classify_status = 'queued' WHERE id = ?`, mineID); err != nil {
		t.Fatalf("queue mine: %v", err)
	}

	// Another reader with its own queued item.
	otherID := plugintest.CreateNote(t, d, "Other", p)
	tx, _ := d.Begin()
	if err := p.SaveConfig(context.Background(), tx, 0, otherID,
		jsonRaw(`{"feeds":[{"url":"https://b.example/rss","name":"B","enabled":true}]}`)); err != nil {
		_ = tx.Rollback()
		t.Fatalf("SaveConfig other: %v", err)
	}
	_ = tx.Commit()
	otherFeed := covrssFeedID(t, d, otherID)
	otherItemID := covrssInsertItem(t, d, otherFeed, "other", "Other", "content")
	if _, err := d.Exec(`UPDATE ct_rss_items SET classify_status = 'queued' WHERE id = ?`, otherItemID); err != nil {
		t.Fatalf("queue other: %v", err)
	}

	requeueBatchItems(d.DB, batchJobRow{Kind: batchKindClassify, NoteID: noteID})

	if status, _ := itemClassifyStatus(t, d, mineID); status != "pending" {
		t.Errorf("own item = %q, want requeued pending", status)
	}
	if status, _ := itemClassifyStatus(t, d, otherItemID); status != "queued" {
		t.Errorf("other reader's item = %q, want untouched queued", status)
	}
}

// TestCovrssCleanupBatchFilesSkipsEmpty pins the file cleanup's empty-id
// skip: nothing to delete means no remote calls.
func TestCovrssCleanupBatchFilesSkipsEmpty(t *testing.T) {
	st := newRSSMistralStub(t)
	cleanupBatchFiles(context.Background(), st.client(), llm.BatchJob{})
	if _, _, deletes := st.counts(); deletes != 0 {
		t.Errorf("deletes = %d, want 0 for an empty job", deletes)
	}
}

// TestCovrssBatchQueuedCountsEmpty pins the queued-count query on a reader
// with no queued items.
func TestCovrssBatchQueuedCountsEmpty(t *testing.T) {
	_, d, noteID, _ := summarizeFixture(t)
	c, s := batchQueuedCounts(d.DB, noteID)
	if c != 0 || s != 0 {
		t.Errorf("counts = (%d, %d), want (0, 0)", c, s)
	}
}

// TestCovrssLockBatchNoteSerializes pins the per-note batch mutex: a
// second locker blocks until the first unlocks.
func TestCovrssLockBatchNoteSerializes(t *testing.T) {
	unlock1 := lockBatchNote(42)
	acquired := make(chan struct{})
	go func() {
		unlock2 := lockBatchNote(42)
		close(acquired)
		unlock2()
	}()
	select {
	case <-acquired:
		t.Fatal("second lock acquired while the first was held")
	case <-time.After(50 * time.Millisecond):
		// Still blocked — correct.
	}
	unlock1()
	select {
	case <-acquired:
	case <-time.After(2 * time.Second):
		t.Fatal("second lock never acquired after unlock")
	}
}
