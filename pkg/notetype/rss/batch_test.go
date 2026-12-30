package rss

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/internal/llm"
	"github.com/i5heu/MentisEterna/pkg/notetype"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
)

// rssMistralStub is a scriptable Mistral Batch API server for the pipeline
// tests: uploads/creates are counted, the job status and result JSONL are
// mutable between calls, file deletes are recorded.
type rssMistralStub struct {
	srv *httptest.Server

	mu         sync.Mutex
	uploads    int
	creates    int
	deletes    int
	failUpload bool
	failCreate bool

	jobStatus string // status served by GET /v1/batch/jobs/{id}
	results   string // JSONL served as the output file
}

func newRSSMistralStub(t *testing.T) *rssMistralStub {
	t.Helper()
	st := &rssMistralStub{jobStatus: llm.BatchStatusQueued}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/files", func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		defer st.mu.Unlock()
		if st.failUpload {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		st.uploads++
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = io.WriteString(w, `{"id":"file-1"}`)
	})
	mux.HandleFunc("POST /v1/batch/jobs", func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		defer st.mu.Unlock()
		if st.failCreate {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		st.creates++
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = io.WriteString(w, `{"id":"job-1","status":"`+llm.BatchStatusQueued+`"}`)
	})
	mux.HandleFunc("GET /v1/batch/jobs/", func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		defer st.mu.Unlock()
		status := st.jobStatus
		output := ""
		if status == llm.BatchStatusSuccess {
			output = `"output_file":"file-out",`
		}
		_, _ = io.WriteString(w, `{"id":"job-1","status":"`+status+`",`+output+`"input_files":["file-1"]}`)
	})
	mux.HandleFunc("GET /v1/files/file-out/content", func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		defer st.mu.Unlock()
		_, _ = io.WriteString(w, st.results)
	})
	mux.HandleFunc("DELETE /v1/files/", func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		defer st.mu.Unlock()
		st.deletes++
		_, _ = io.WriteString(w, `{}`)
	})
	st.srv = httptest.NewServer(mux)
	t.Cleanup(st.srv.Close)
	return st
}

func (st *rssMistralStub) client() *llm.BatchClient {
	return llm.NewBatchClient(st.srv.URL, "mistral-small-latest", "k")
}

func (st *rssMistralStub) counts() (uploads, creates, deletes int) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.uploads, st.creates, st.deletes
}

// stubBatchSeams replaces all three seams for the test's lifetime.
func stubBatchSeams(t *testing.T, classify, summarize, poll *llm.BatchClient) {
	t.Helper()
	prevC, prevS, prevP := newBatchClassifyClient, newBatchSummarizeClient, newPollBatchClient
	newBatchClassifyClient = func(*sql.DB, int64, int64) *llm.BatchClient { return classify }
	newBatchSummarizeClient = func(*sql.DB, int64) *llm.BatchClient { return summarize }
	newPollBatchClient = func(*sql.DB, string) *llm.BatchClient { return poll }
	t.Cleanup(func() {
		newBatchClassifyClient, newBatchSummarizeClient, newPollBatchClient = prevC, prevS, prevP
	})
}

// batchFixture seeds a reader with a feed and count items (feed_content
// "Content n.").
func batchFixture(t *testing.T, count int) (*db.DB, int64, int64, []int64) {
	t.Helper()
	p := notetype.Registry[PluginID].(*Plugin)
	d := plugintest.DB(t, p)
	noteID := plugintest.CreateNote(t, d, "Reader", p)

	tx, _ := d.Begin()
	if err := p.SaveConfig(context.Background(), tx, 0, noteID,
		jsonRaw(`{"feeds":[{"url":"https://a.example/rss","name":"A","enabled":true}]}`)); err != nil {
		_ = tx.Rollback()
		t.Fatalf("SaveConfig: %v", err)
	}
	_ = tx.Commit()

	var feedID int64
	if err := d.QueryRow(`SELECT id FROM ct_rss_feeds WHERE note_id = ?`, noteID).Scan(&feedID); err != nil {
		t.Fatalf("load feed: %v", err)
	}
	var ids []int64
	for i := 0; i < count; i++ {
		res, err := d.Exec(
			`INSERT INTO ct_rss_items (feed_id, item_key, title, fetched_at, feed_content, summary_status)
			 VALUES (?, ?, ?, ?, ?, 'pending')`,
			feedID, fmt.Sprintf("k-%d", i), fmt.Sprintf("Item %d", i+1), nowStr(), fmt.Sprintf("Content number %d.", i+1),
		)
		if err != nil {
			t.Fatalf("insert item: %v", err)
		}
		id, _ := res.LastInsertId()
		ids = append(ids, id)
	}
	return d, noteID, feedID, ids
}

func itemClassifyStatus(t *testing.T, d *db.DB, id int64) (status string, errText string) {
	t.Helper()
	if err := d.QueryRow(`SELECT classify_status, classify_error FROM ct_rss_items WHERE id = ?`, id).Scan(&status, &errText); err != nil {
		t.Fatal(err)
	}
	return status, errText
}

func itemSummaryStatus(t *testing.T, d *db.DB, id int64) (status string, errText string) {
	t.Helper()
	if err := d.QueryRow(`SELECT summary_status, summary_error FROM ct_rss_items WHERE id = ?`, id).Scan(&status, &errText); err != nil {
		t.Fatal(err)
	}
	return status, errText
}

func countBatchJobs(t *testing.T, d *db.DB) int {
	t.Helper()
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM ct_rss_batch_jobs`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// seedBatchJob inserts an active job row with optional age.
func seedBatchJob(t *testing.T, d *db.DB, noteID int64, kind, jobID string, age time.Duration) {
	t.Helper()
	created := nowStr()
	if age > 0 {
		created = time.Now().UTC().Add(-age).Format(timeFormat)
	}
	if _, err := d.Exec(
		`INSERT INTO ct_rss_batch_jobs (job_id, note_id, kind, model, status, prompt_note_id, created_at)
		 VALUES (?, ?, ?, 'mistral-small-latest', 'submitted', 7, ?)`,
		jobID, noteID, kind, created,
	); err != nil {
		t.Fatal(err)
	}
}

// TestClassifyStageSubmitsBatch pins the submit contract: the whole pending
// backlog goes into ONE job, items flip to 'queued' (so no drain resubmits
// them), and the job row records kind + prompt note.
func TestClassifyStageSubmitsBatch(t *testing.T) {
	st := newRSSMistralStub(t)
	d, noteID, _, ids := batchFixture(t, 2)
	stubBatchSeams(t, st.client(), st.client(), st.client())

	submitted, err := classifyStage(d.DB, noteID, Config{AutoClassify: true, UseBatch: true})
	if err != nil {
		t.Fatalf("classifyStage: %v", err)
	}
	if submitted != 2 {
		t.Fatalf("submitted = %d, want 2", submitted)
	}
	for _, id := range ids {
		if status, _ := itemClassifyStatus(t, d, id); status != "queued" {
			t.Errorf("item %d classify_status = %q, want queued", id, status)
		}
	}
	if n := countBatchJobs(t, d); n != 1 {
		t.Fatalf("job rows = %d, want 1", n)
	}
	var kind string
	var promptNoteID int64
	if err := d.QueryRow(`SELECT kind, prompt_note_id FROM ct_rss_batch_jobs`).Scan(&kind, &promptNoteID); err != nil {
		t.Fatal(err)
	}
	if kind != batchKindClassify {
		t.Errorf("kind = %q, want %q", kind, batchKindClassify)
	}
	// The default prompt was used (no rss_prompt note) — prompt_note_id 0
	// must still be stamped through to the apply.
	if promptNoteID != 0 {
		t.Errorf("prompt_note_id = %d, want 0 (default prompt)", promptNoteID)
	}
	// A second stage run while the job is in flight must not double-submit.
	if again, err := classifyStage(d.DB, noteID, Config{AutoClassify: true, UseBatch: true}); err != nil || again != 0 {
		t.Errorf("second classifyStage = (%d, %v), want (0, nil) while a job is in flight", again, err)
	}
	if _, creates, _ := st.counts(); creates != 1 {
		t.Errorf("creates = %d, want 1", creates)
	}
}

// TestClassifyStageSubmitFailureKeepsItemsPending: a provider outage must
// never eat the backlog — items stay pending, no job row, the error surfaces.
func TestClassifyStageSubmitFailureKeepsItemsPending(t *testing.T) {
	st := newRSSMistralStub(t)
	st.failCreate = true
	d, noteID, _, ids := batchFixture(t, 2)
	stubBatchSeams(t, st.client(), st.client(), st.client())

	if _, err := classifyStage(d.DB, noteID, Config{AutoClassify: true, UseBatch: true}); err == nil {
		t.Fatal("classifyStage: expected a submit error")
	}
	for _, id := range ids {
		if status, _ := itemClassifyStatus(t, d, id); status != "pending" {
			t.Errorf("item %d classify_status = %q, want pending after failed submit", id, status)
		}
	}
	if n := countBatchJobs(t, d); n != 0 {
		t.Errorf("job rows = %d, want 0", n)
	}
}

// TestClassifyStageNonMistralFallsBackDirect pins the eligibility default:
// without a Mistral binding (no llm_inferencer note here) the seam returns
// nil and the DIRECT drain runs — batch never hijacks other providers or
// local routing.
func TestClassifyStageNonMistralFallsBackDirect(t *testing.T) {
	prev := newClassifier
	newClassifier = func(*sql.DB, int64, int64) classifier { return stubClassifyClient{raw: stubClassifyJSON} }
	t.Cleanup(func() { newClassifier = prev })

	d, noteID, _, ids := batchFixture(t, 2)
	// Real seams: no inferencer note → not eligible → direct.
	submitted, err := classifyStage(d.DB, noteID, Config{AutoClassify: true, UseBatch: true})
	if err != nil {
		t.Fatalf("classifyStage: %v", err)
	}
	if submitted != 2 {
		t.Fatalf("classified = %d, want 2 (direct)", submitted)
	}
	for _, id := range ids {
		if status, _ := itemClassifyStatus(t, d, id); status != "done" {
			t.Errorf("item %d classify_status = %q, want done", id, status)
		}
	}
	if n := countBatchJobs(t, d); n != 0 {
		t.Errorf("job rows = %d, want 0", n)
	}
}

// TestClassifyStageToggleOffForcesDirect: use_batch=false must bypass a
// perfectly eligible Mistral client.
func TestClassifyStageToggleOffForcesDirect(t *testing.T) {
	st := newRSSMistralStub(t)
	prev := newClassifier
	newClassifier = func(*sql.DB, int64, int64) classifier { return stubClassifyClient{raw: stubClassifyJSON} }
	t.Cleanup(func() { newClassifier = prev })

	d, noteID, _, ids := batchFixture(t, 1)
	stubBatchSeams(t, st.client(), st.client(), st.client())

	if done, err := classifyStage(d.DB, noteID, Config{AutoClassify: true, UseBatch: false}); err != nil || done != 1 {
		t.Fatalf("classifyStage = (%d, %v), want (1, nil) via direct", done, err)
	}
	for _, id := range ids {
		if status, _ := itemClassifyStatus(t, d, id); status != "done" {
			t.Errorf("item %d classify_status = %q, want done (direct path)", id, status)
		}
	}
	if uploads, _, _ := st.counts(); uploads != 0 {
		t.Errorf("uploads = %d, want 0 with use_batch off", uploads)
	}
}

// TestApplyClassifyBatchResults pins the apply contract: successful rows are
// stored through the guarded store (evaluation columns + points), error rows
// become visible item errors, and items whose requests vanished from the
// output file fall back to pending (never stuck in 'queued').
func TestApplyClassifyBatchResults(t *testing.T) {
	st := newRSSMistralStub(t)
	d, noteID, _, ids := batchFixture(t, 3)
	stubBatchSeams(t, st.client(), st.client(), st.client())

	// Two items queued in the job, one of them errored remotely; the third
	// item is queued but its request was dropped by the provider.
	queued := ids[:2]
	for _, id := range queued {
		if _, err := d.Exec(`UPDATE ct_rss_items SET classify_status = 'queued' WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`UPDATE ct_rss_items SET classify_status = 'queued' WHERE id = ?`, ids[2]); err != nil {
		t.Fatal(err)
	}
	seedBatchJob(t, d, noteID, batchKindClassify, "job-1", 0)

	st.jobStatus = llm.BatchStatusSuccess
	st.results = strings.Join([]string{
		batchResultJSON(t, queued[0], http.StatusOK, stubClassifyJSON),
		`{"id":"r2","custom_id":"` + strconv.FormatInt(queued[1], 10) + `","response":null,"error":{"message":"quota exceeded"}}`,
	}, "\n")

	applied := applyDueBatchJobs(d.DB, noteID)
	if applied != 1 {
		t.Fatalf("applied = %d, want 1", applied)
	}

	// The good row: full evaluation stored, prompt note stamped.
	var evaluated int
	var points float64
	var promptNoteID int64
	if err := d.QueryRow(
		`SELECT evaluated, points, prompt_note_id FROM ct_rss_items WHERE id = ?`, queued[0],
	).Scan(&evaluated, &points, &promptNoteID); err != nil {
		t.Fatal(err)
	}
	if evaluated != 1 || points <= 0 {
		t.Errorf("item %d evaluated=%d points=%v — evaluation not stored", queued[0], evaluated, points)
	}
	if promptNoteID != 7 {
		t.Errorf("prompt_note_id = %d, want 7 (from the job row)", promptNoteID)
	}
	// The failed row: visible error, still re-attemptable.
	if status, msg := itemClassifyStatus(t, d, queued[1]); status != "error" || msg == "" {
		t.Errorf("failed row = (%q, %q), want a visible error", status, msg)
	}
	// The dropped row: back to pending.
	if status, _ := itemClassifyStatus(t, d, ids[2]); status != "pending" {
		t.Errorf("dropped row classify_status = %q, want pending", status)
	}
	// The job is fully consumed: row gone, remote files cleaned up.
	if n := countBatchJobs(t, d); n != 0 {
		t.Errorf("job rows = %d, want 0 after apply", n)
	}
	if _, _, deletes := st.counts(); deletes < 2 {
		t.Errorf("deletes = %d, want input+output files deleted", deletes)
	}
}

// TestApplyClassifyBatchResultsUsesBodyScoring pins that the batch apply
// path resolves the reader's scoring from the note body (batch.go's
// classificationScoring call) exactly like the direct drain: a custom
// `formula:` wins over `weights:` and lands in the stored points column.
func TestApplyClassifyBatchResultsUsesBodyScoring(t *testing.T) {
	st := newRSSMistralStub(t)
	d, noteID, _, ids := batchFixture(t, 1)
	stubBatchSeams(t, st.client(), st.client(), st.client())

	// Zeroed weights would score the item 0; the formula must win:
	// 10 x 0.7 (stub significance).
	setNoteBody(t, d, noteID, "formula: 10*sig\nweights: sig=0, rel=0, pos=0, hum=0\n")
	if _, err := d.Exec(`UPDATE ct_rss_items SET classify_status = 'queued' WHERE id = ?`, ids[0]); err != nil {
		t.Fatal(err)
	}
	seedBatchJob(t, d, noteID, batchKindClassify, "job-1", 0)

	st.jobStatus = llm.BatchStatusSuccess
	st.results = batchResultJSON(t, ids[0], http.StatusOK, stubClassifyJSON)

	if applied := applyDueBatchJobs(d.DB, noteID); applied != 1 {
		t.Fatalf("applied = %d, want 1", applied)
	}
	var points float64
	if err := d.QueryRow(`SELECT points FROM ct_rss_items WHERE id = ?`, ids[0]).Scan(&points); err != nil {
		t.Fatal(err)
	}
	if points != 7 {
		t.Errorf("points = %v, want 7 (body formula 10*sig, not the zeroed weights)", points)
	}
}

// TestApplySummarizeBatchResults mirrors the classify apply for the summary
// pass, including the F/O/Q parse.
func TestApplySummarizeBatchResults(t *testing.T) {
	st := newRSSMistralStub(t)
	d, noteID, _, ids := batchFixture(t, 1)
	stubBatchSeams(t, st.client(), st.client(), st.client())

	if _, err := d.Exec(`UPDATE ct_rss_items SET summary_status = 'queued' WHERE id = ?`, ids[0]); err != nil {
		t.Fatal(err)
	}
	seedBatchJob(t, d, noteID, batchKindSummarize, "job-1", 0)

	st.jobStatus = llm.BatchStatusSuccess
	st.results = batchResultJSON(t, ids[0], http.StatusOK, stubSummaryJSON)

	if applied := applyDueBatchJobs(d.DB, noteID); applied != 1 {
		t.Fatalf("applied = %d, want 1", applied)
	}
	var summaryJSON string
	if err := d.QueryRow(`SELECT summary_json FROM ct_rss_items WHERE id = ?`, ids[0]).Scan(&summaryJSON); err != nil {
		t.Fatal(err)
	}
	var s StructuredSummary
	if err := json.Unmarshal([]byte(summaryJSON), &s); err != nil {
		t.Fatalf("stored summary does not parse: %v", err)
	}
	if len(s.WhatChanged) == 0 {
		t.Errorf("stored summary is empty: %s", summaryJSON)
	}
	if n := countBatchJobs(t, d); n != 0 {
		t.Errorf("job rows = %d, want 0", n)
	}
}

// TestApplyBatchInvalidOutput: a malformed model reply has no corrective
// retry in batch mode — it must become a visible per-item error, never a
// silent skip.
func TestApplyBatchInvalidOutput(t *testing.T) {
	st := newRSSMistralStub(t)
	d, noteID, _, ids := batchFixture(t, 1)
	stubBatchSeams(t, st.client(), st.client(), st.client())

	if _, err := d.Exec(`UPDATE ct_rss_items SET classify_status = 'queued' WHERE id = ?`, ids[0]); err != nil {
		t.Fatal(err)
	}
	seedBatchJob(t, d, noteID, batchKindClassify, "job-1", 0)
	st.jobStatus = llm.BatchStatusSuccess
	st.results = batchResultJSON(t, ids[0], http.StatusOK, "this is not JSON")

	if applied := applyDueBatchJobs(d.DB, noteID); applied != 0 {
		t.Fatalf("applied = %d, want 0", applied)
	}
	status, msg := itemClassifyStatus(t, d, ids[0])
	if status != "error" || !strings.Contains(msg, "invalid model output") {
		t.Errorf("item = (%q, %q), want an invalid-output error", status, msg)
	}
}

// TestApplyGuardSkipsRePendedItems pins the stale-result guard: an item the
// user re-pended (reclassify_all) while the job was in flight keeps its
// fresh state — the late batch result must not overwrite it.
func TestApplyGuardSkipsRePendedItems(t *testing.T) {
	st := newRSSMistralStub(t)
	d, noteID, _, ids := batchFixture(t, 1)
	stubBatchSeams(t, st.client(), st.client(), st.client())

	if _, err := d.Exec(`UPDATE ct_rss_items SET classify_status = 'queued' WHERE id = ?`, ids[0]); err != nil {
		t.Fatal(err)
	}
	seedBatchJob(t, d, noteID, batchKindClassify, "job-1", 0)
	// The user re-pended the item while the job flew.
	if _, err := d.Exec(`UPDATE ct_rss_items SET classify_status = 'pending' WHERE id = ?`, ids[0]); err != nil {
		t.Fatal(err)
	}

	st.jobStatus = llm.BatchStatusSuccess
	st.results = batchResultJSON(t, ids[0], http.StatusOK, stubClassifyJSON)

	if applied := applyDueBatchJobs(d.DB, noteID); applied != 0 {
		t.Fatalf("applied = %d, want 0 — stale result must not apply", applied)
	}
	var evaluated int
	if err := d.QueryRow(`SELECT evaluated FROM ct_rss_items WHERE id = ?`, ids[0]).Scan(&evaluated); err != nil {
		t.Fatal(err)
	}
	if evaluated != 0 {
		t.Errorf("stale batch result overwrote the re-pended item (evaluated=%d)", evaluated)
	}
}

// TestBatchFailedJobRequeues: a FAILED job (no output file) requeues its
// items and removes itself — the backlog is never stranded.
func TestBatchFailedJobRequeues(t *testing.T) {
	st := newRSSMistralStub(t)
	d, noteID, _, ids := batchFixture(t, 1)
	stubBatchSeams(t, st.client(), st.client(), st.client())

	if _, err := d.Exec(`UPDATE ct_rss_items SET classify_status = 'queued' WHERE id = ?`, ids[0]); err != nil {
		t.Fatal(err)
	}
	seedBatchJob(t, d, noteID, batchKindClassify, "job-1", 0)

	st.jobStatus = llm.BatchStatusFailed
	applyDueBatchJobs(d.DB, noteID)

	if status, _ := itemClassifyStatus(t, d, ids[0]); status != "pending" {
		t.Errorf("classify_status = %q, want pending after FAILED job", status)
	}
	if n := countBatchJobs(t, d); n != 0 {
		t.Errorf("job rows = %d, want 0", n)
	}
}

// TestBatchAgeCapRequeues: a job stuck in-flight past the age limit (SLA
// 24 h + grace) is given up on even while the provider still reports
// QUEUED/RUNNING — and with no reachable Mistral client at all.
func TestBatchAgeCapRequeues(t *testing.T) {
	st := newRSSMistralStub(t)
	d, noteID, _, ids := batchFixture(t, 2)
	// No poll client: the binding moved away from Mistral mid-flight.
	stubBatchSeams(t, st.client(), st.client(), nil)

	for _, id := range ids {
		if _, err := d.Exec(`UPDATE ct_rss_items SET classify_status = 'queued' WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
	}
	seedBatchJob(t, d, noteID, batchKindClassify, "job-1", batchMaxAge+time.Hour)

	applyDueBatchJobs(d.DB, noteID)
	for _, id := range ids {
		if status, _ := itemClassifyStatus(t, d, id); status != "pending" {
			t.Errorf("item %d classify_status = %q, want pending after age cap", id, status)
		}
	}
	if n := countBatchJobs(t, d); n != 0 {
		t.Errorf("job rows = %d, want 0", n)
	}

	// A FRESH job without a poll client stays queued — the age cap is the
	// only give-up path, not a missing binding.
	if _, err := d.Exec(`UPDATE ct_rss_items SET classify_status = 'queued' WHERE id = ?`, ids[0]); err != nil {
		t.Fatal(err)
	}
	seedBatchJob(t, d, noteID, batchKindClassify, "job-2", 0)
	applyDueBatchJobs(d.DB, noteID)
	if status, _ := itemClassifyStatus(t, d, ids[0]); status != "queued" {
		t.Errorf("fresh job without a poll client: classify_status = %q, want still queued", status)
	}
}

// TestSubmitSummarizeBatchSkipsEmptyContent: items with no article text are
// finished instantly with an empty summary (mirroring the direct drain) —
// they never burn a batch row.
func TestSubmitSummarizeBatchSkipsEmptyContent(t *testing.T) {
	st := newRSSMistralStub(t)
	d, noteID, feedID, _ := batchFixture(t, 1)
	stubBatchSeams(t, st.client(), st.client(), st.client())

	if _, err := d.Exec(
		`INSERT INTO ct_rss_items (feed_id, item_key, title, fetched_at, feed_content, summary_status)
		 VALUES (?, 'empty', 'No text', ?, '', 'pending')`, feedID, nowStr(),
	); err != nil {
		t.Fatal(err)
	}
	// The summarize relevance gate applies to batch submits exactly like to
	// the direct drain: the fixture item must be classified above the bar.
	markEvaluated(t, d, "k-0", 7.0)

	submitted, err := summarizeStage(d.DB, noteID, Config{AutoClassify: true, UseBatch: true})
	if err != nil {
		t.Fatalf("summarizeStage: %v", err)
	}
	if submitted != 1 {
		t.Fatalf("submitted = %d, want 1 (only the item with content)", submitted)
	}
	var emptyStatus string
	if err := d.QueryRow(`SELECT summary_status FROM ct_rss_items WHERE item_key = 'empty'`).Scan(&emptyStatus); err != nil {
		t.Fatal(err)
	}
	if emptyStatus != "done" {
		t.Errorf("empty-content item summary_status = %q, want done without an LLM call", emptyStatus)
	}
}

// TestSubmitSummarizeBatchGatesLowPoints: a below-bar article must never be
// submitted to the batch API — it would cost money for a digest the reader
// deliberately does not want.
func TestSubmitSummarizeBatchGatesLowPoints(t *testing.T) {
	st := newRSSMistralStub(t)
	d, noteID, feedID, _ := batchFixture(t, 0)
	stubBatchSeams(t, st.client(), st.client(), st.client())

	seed := func(key string, points float64, classifyStatus string, evaluated bool) {
		t.Helper()
		res, err := d.Exec(
			`INSERT INTO ct_rss_items (feed_id, item_key, title, fetched_at, feed_content, summary_status,
			 classify_status, evaluated, points)
			 VALUES (?, ?, ?, ?, 'body', 'pending', ?, ?, ?)`,
			feedID, key, key, nowStr(), classifyStatus, boolToInt(evaluated), points,
		)
		if err != nil {
			t.Fatalf("seed %s: %v", key, err)
		}
		_ = res
	}
	seed("b-high", 6.0, "done", true)
	seed("b-low", 3.0, "done", true)
	seed("b-fresh", 0, "pending", false) // classification still pending → no relevance decision

	submitted, err := submitSummarizeBatch(d.DB, noteID, st.client())
	if err != nil {
		t.Fatalf("submitSummarizeBatch: %v", err)
	}
	if submitted != 1 {
		t.Fatalf("submitted = %d, want 1 (only the above-bar item)", submitted)
	}
	var queued, pending int
	if err := d.QueryRow(`SELECT COUNT(*) FROM ct_rss_items WHERE summary_status = 'queued'`).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT COUNT(*) FROM ct_rss_items WHERE summary_status = 'pending'`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if queued != 1 || pending != 2 {
		t.Errorf("queue = (%d queued, %d pending), want (1, 2) — below-bar stays pending uncharged", queued, pending)
	}
}

// TestBulkActionsSkipInFlightItems: Evaluate missing and Summarize missing
// must not reset items that are queued in a running batch job (that would
// double-bill them); Reclassify all intentionally DOES (explicit overwrite,
// the guarded apply keeps it safe).
func TestBulkActionsSkipInFlightItems(t *testing.T) {
	p := notetype.Registry[PluginID].(*Plugin)
	d, noteID, _, ids := batchFixture(t, 1)

	if _, err := d.Exec(`UPDATE ct_rss_items SET classify_status = 'queued', summary_status = 'queued' WHERE id = ?`, ids[0]); err != nil {
		t.Fatal(err)
	}

	if _, err := p.HandleAction(context.Background(), d.DB, 0, noteID, "evaluate_missing", nil); err != nil {
		t.Fatalf("evaluate_missing: %v", err)
	}
	if status, _ := itemClassifyStatus(t, d, ids[0]); status != "queued" {
		t.Errorf("evaluate_missing reset an in-flight item: %q", status)
	}

	if _, err := p.HandleAction(context.Background(), d.DB, 0, noteID, "summarize_missing", nil); err != nil {
		t.Fatalf("summarize_missing: %v", err)
	}
	if status, _ := itemSummaryStatus(t, d, ids[0]); status != "queued" {
		t.Errorf("summarize_missing reset an in-flight item: %q", status)
	}

	if _, err := p.HandleAction(context.Background(), d.DB, 0, noteID, "reclassify_all", nil); err != nil {
		t.Fatalf("reclassify_all: %v", err)
	}
	if status, _ := itemClassifyStatus(t, d, ids[0]); status != "pending" {
		t.Errorf("reclassify_all must reset even queued items (explicit overwrite), got %q", status)
	}
}

// TestViewExposesBatchState: the view surfaces the in-flight jobs and the
// queued counts so the reader can show "batch running" instead of the live
// progress bar that does not exist in batch mode.
func TestViewExposesBatchState(t *testing.T) {
	p := notetype.Registry[PluginID].(*Plugin)
	d, noteID, _, ids := batchFixture(t, 2)

	if _, err := d.Exec(`UPDATE ct_rss_items SET classify_status = 'queued' WHERE id = ?`, ids[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE ct_rss_items SET summary_status = 'queued' WHERE id = ?`, ids[1]); err != nil {
		t.Fatal(err)
	}
	seedBatchJob(t, d, noteID, batchKindClassify, "job-c", 0)
	seedBatchJob(t, d, noteID, batchKindSummarize, "job-s", 0)

	view, err := p.BuildView(context.Background(), d.DB, 0, noteID)
	if err != nil {
		t.Fatalf("BuildView: %v", err)
	}
	v := view.(*View)
	if len(v.Batch) != 2 {
		t.Fatalf("view batch = %+v, want 2 jobs", v.Batch)
	}
	if v.Counts.QueuedClassify != 1 || v.Counts.QueuedSummarize != 1 {
		t.Errorf("queued counts = %d/%d, want 1/1", v.Counts.QueuedClassify, v.Counts.QueuedSummarize)
	}
	for _, b := range v.Batch {
		if b.Model != "mistral-small-latest" || b.Status == "" || b.Queued != 1 {
			t.Errorf("batch job entry = %+v", b)
		}
	}
}

// batchResultJSON builds one output-file row: a per-request response with
// the given status and completion body.
func batchResultJSON(t *testing.T, itemID int64, statusCode int, content string) string {
	t.Helper()
	body := map[string]any{
		"choices": []any{map[string]any{
			"index":         0,
			"finish_reason": "stop",
			"message":      map[string]any{"role": "assistant", "content": content},
		}},
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	row := map[string]any{
		"id":         "row-1",
		"custom_id":  strconv.FormatInt(itemID, 10),
		"response":   map[string]any{"status_code": statusCode, "body": json.RawMessage(raw)},
		"error":      nil,
	}
	out, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// TestApplyBatchResultsScopesCustomIDToJobNote pins the B.12 fix: the batch
// provider controls custom_id, so apply-path writes must be scoped to the
// job's own reader note. A result row naming another reader's item — whether
// carrying a classification or an error — must not touch that item.
func TestApplyBatchResultsScopesCustomIDToJobNote(t *testing.T) {
	st := newRSSMistralStub(t)
	p := notetype.Registry[PluginID].(*Plugin)
	d := plugintest.DB(t, p)

	newReaderWithItem := func(title string) (int64, int64) {
		t.Helper()
		noteID := plugintest.CreateNote(t, d, title, p)
		tx, err := d.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if err := p.SaveConfig(context.Background(), tx, 0, noteID,
			jsonRaw(`{"feeds":[{"url":"https://a.example/rss","name":"A","enabled":true}]}`)); err != nil {
			_ = tx.Rollback()
			t.Fatalf("SaveConfig: %v", err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		var feedID int64
		if err := d.QueryRow(`SELECT id FROM ct_rss_feeds WHERE note_id = ?`, noteID).Scan(&feedID); err != nil {
			t.Fatal(err)
		}
		res, err := d.Exec(
			`INSERT INTO ct_rss_items (feed_id, item_key, title, fetched_at, feed_content, classify_status, summary_status)
			 VALUES (?, 'k', 'T', ?, 'C', 'queued', 'queued')`, feedID, nowStr())
		if err != nil {
			t.Fatal(err)
		}
		itemID, _ := res.LastInsertId()
		return noteID, itemID
	}
	noteA, itemA := newReaderWithItem("Reader A")
	_, itemB := newReaderWithItem("Reader B")

	stubBatchSeams(t, st.client(), st.client(), st.client())
	seedBatchJob(t, d, noteA, batchKindClassify, "job-1", 0)
	st.jobStatus = llm.BatchStatusSuccess

	// One in-note result and one cross-note result (provider-controlled id),
	// plus a cross-note row-level error.
	crossNoteErr := func() string {
		row := map[string]any{
			"id":        "row-err",
			"custom_id": strconv.FormatInt(itemB, 10),
			"response":  nil,
			"error":     map[string]any{"message": "attacker-chosen error text"},
		}
		out, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	st.results = strings.Join([]string{
		batchResultJSON(t, itemA, http.StatusOK, stubClassifyJSON),
		batchResultJSON(t, itemB, http.StatusOK, stubClassifyJSON),
		crossNoteErr(),
	}, "\n")

	if applied := applyDueBatchJobs(d.DB, noteA); applied != 1 {
		t.Errorf("applied = %d, want 1 (only the in-note item)", applied)
	}
	status, msg := itemClassifyStatus(t, d, itemB)
	if status != "queued" || msg != "" {
		t.Errorf("cross-note item was modified: status=%q error=%q, want untouched queued/\"\"", status, msg)
	}
	var evaluated int
	if err := d.QueryRow(`SELECT evaluated FROM ct_rss_items WHERE id = ?`, itemB).Scan(&evaluated); err != nil {
		t.Fatal(err)
	}
	if evaluated != 0 {
		t.Errorf("cross-note item was evaluated by another note's job (evaluated=%d)", evaluated)
	}
	// The in-note item applied normally.
	if status, _ := itemClassifyStatus(t, d, itemA); status == "queued" || status == "error" {
		t.Errorf("in-note item status = %q, want an applied classification", status)
	}
}
