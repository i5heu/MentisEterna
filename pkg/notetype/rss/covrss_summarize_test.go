package rss

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/internal/llm"
	"github.com/i5heu/MentisEterna/pkg/notetype"
)

// covrssSeqSummarizer is a per-call scripted summarizer (mirrors
// covrssSeqClassifier): call n returns replies[n]/errs[n].
type covrssSeqSummarizer struct {
	replies []string
	errs    []error
	n       int
}

func (s *covrssSeqSummarizer) Summarize(system, user string) (string, error) {
	idx := s.n
	s.n++
	if idx < len(s.errs) && s.errs[idx] != nil {
		return "", s.errs[idx]
	}
	if idx < len(s.replies) {
		return s.replies[idx], nil
	}
	return "", errors.New("covrss: stub exhausted")
}

func (s *covrssSeqSummarizer) BeginUse() func() { return func() {} }

// TestCovrssSummarizeOnceBranches covers summarizeOnce's retry branches:
// transport error on the first call, transport error on the corrective
// retry, and a successful retry after an invalid first reply.
func TestCovrssSummarizeOnceBranches(t *testing.T) {
	// First call fails outright.
	s := &covrssSeqSummarizer{errs: []error{errors.New("summarizer down")}}
	if _, _, err := summarizeOnce(s, "sys", "user"); err == nil ||
		!strings.Contains(err.Error(), "summarizer down") {
		t.Errorf("first-call error = %v, want the transport error", err)
	}

	// First reply invalid, retry call fails: the raw first reply comes back
	// with the retry's error.
	s = &covrssSeqSummarizer{
		replies: []string{"not json", ""},
		errs:    []error{nil, errors.New("retry down")},
	}
	_, raw, err := summarizeOnce(s, "sys", "user")
	if err == nil || !strings.Contains(err.Error(), "retry down") {
		t.Errorf("retry error = %v, want the retry transport error", err)
	}
	if raw != "not json" {
		t.Errorf("raw = %q, want the first invalid reply", raw)
	}

	// First reply invalid, retry succeeds.
	s = &covrssSeqSummarizer{replies: []string{"not json", stubSummaryJSON}}
	out, raw2, err := summarizeOnce(s, "sys", "user")
	if err != nil {
		t.Fatalf("retry success: %v", err)
	}
	if raw2 != stubSummaryJSON || len(out.WhatChanged) == 0 {
		t.Errorf("out = %+v raw = %q, want the parsed stub summary", out, raw2)
	}

	// Both replies invalid: a wrapped invalid-output error.
	s = &covrssSeqSummarizer{replies: []string{"nope", "nope again"}}
	if _, _, err := summarizeOnce(s, "sys", "user"); err == nil ||
		!strings.Contains(err.Error(), "invalid model output") {
		t.Errorf("double-invalid error = %v, want invalid model output", err)
	}
}

// TestCovrssNewSummarizerSeams covers the production newSummarizer seam's
// two resolution outcomes: resolver failure (no notes table) degrades to
// the config.toml feature client, and a resolvable-but-unbound usage (notes
// table present, no inferencer note) returns the resolved config client.
func TestCovrssNewSummarizerSeams(t *testing.T) {
	// Resolver failure → explicit fallback branch.
	bare := covrssBareDB(t)
	sum := newSummarizer(bare, 1)
	ll, ok := sum.(llmSummarizer)
	if !ok {
		t.Fatalf("summarizer type = %T, want llmSummarizer", sum)
	}
	if ll.client == nil || ll.client.Model != llm.FeatureModel("rss_summarize") {
		t.Errorf("fallback client = %+v, want the config rss_summarize client", ll.client)
	}

	// Resolvable, unbound → the resolved (config) client path.
	p, d, _ := covrssNewReader(t, "")
	sum = newSummarizer(d.DB, 1)
	ll, ok = sum.(llmSummarizer)
	if !ok {
		t.Fatalf("summarizer type = %T, want llmSummarizer", sum)
	}
	if ll.client == nil {
		t.Error("resolved client must not be nil")
	}
	if ll.client.Source != llm.ChatSourceConfig {
		t.Errorf("source = %q, want config (no inferencer binding)", ll.client.Source)
	}
	_ = p
}

// TestCovrssLLMSummarizerProductionSeam exercises the real llmSummarizer
// against an OpenAI-compatible stub, including BeginUse.
func TestCovrssLLMSummarizerProductionSeam(t *testing.T) {
	srv := covrssChatServer(t, 200, "pong-summary")
	sum := llmSummarizer{client: llm.NewChatClientWithKey(srv.URL, "covrss-model", "k")}

	out, err := sum.Summarize("system prompt", "user prompt")
	if err != nil {
		t.Fatalf("Summarize: %v", err)
	}
	if out != "pong-summary" {
		t.Errorf("Summarize = %q, want %q", out, "pong-summary")
	}
	release := sum.BeginUse()
	release()
}

// TestCovrssSummarizeGateBodyReadError covers the gate resolution's
// degradation: an unreadable note body (no updates table) yields the
// default summarize bar instead of failing.
func TestCovrssSummarizeGateBodyReadError(t *testing.T) {
	bare := covrssBareDB(t)
	if gate := summarizeGate(bare, 1); gate != defaultSummarizeMinPoints {
		t.Errorf("gate = %v, want the default %v", gate, defaultSummarizeMinPoints)
	}
}

// TestCovrssCompleteContentlessPendingDBError covers the contentless
// sweeper's error swallow: a failed UPDATE reports zero completions.
func TestCovrssCompleteContentlessPendingDBError(t *testing.T) {
	if n := completeContentlessPending(covrssClosedDB(t), 1); n != 0 {
		t.Errorf("n = %d, want 0 on a closed DB", n)
	}
}

// TestCovrssLoadPendingSummariesQueryError covers the pending-summary
// loader's query error branch with a schema-less database.
func TestCovrssLoadPendingSummariesQueryError(t *testing.T) {
	bare := covrssBareDB(t)
	if _, err := loadPendingSummariesLimit(bare, 1, 0, 10); err == nil ||
		!strings.Contains(err.Error(), "load pending") {
		t.Errorf("err = %v, want a load-pending error", err)
	}
}

// TestCovrssStoreSummaryDBError covers the guarded summary store's exec
// error branch with a closed database.
func TestCovrssStoreSummaryDBError(t *testing.T) {
	_, err := storeSummaryGuarded(covrssClosedDB(t), 1, StructuredSummary{WhatChanged: []string{"F: x"}}, "")
	if err == nil || !strings.Contains(err.Error(), "store item") {
		t.Errorf("err = %v, want a store-item error", err)
	}
}

// TestCovrssParseSummaryJSONMalformed covers the stored-summary decoder's
// tolerance: empty and malformed columns decode to nil (no summary).
func TestCovrssParseSummaryJSONMalformed(t *testing.T) {
	if s := parseSummaryJSON(""); s != nil {
		t.Errorf("empty = %+v, want nil", s)
	}
	if s := parseSummaryJSON("not json"); s != nil {
		t.Errorf("malformed = %+v, want nil", s)
	}
	// A structurally valid but line-free summary also decodes to nil.
	if s := parseSummaryJSON(`{"title":"T","what_changed":[],"why":[],"implications":[]}`); s != nil {
		t.Errorf("empty summary = %+v, want nil", s)
	}
}

// TestCovrssSummarizeDrainWhitespaceContent covers the in-drain instant
// completion for whitespace-only content: the SQL contentless sweeper only
// matches exactly-empty content, so a whitespace body reaches the drain
// loop and is finished there without an LLM call.
func TestCovrssSummarizeDrainWhitespaceContent(t *testing.T) {
	calls := stubSummarizer(t, nil, nil)
	p, d, noteID, feedID := summarizeFixture(t)
	setNoteBody(t, d, noteID, "summarize_min_points: 0\n") // gate off

	// Whitespace-only content: not caught by the SQL sweeper ('' match),
	// finished instantly inside the drain loop.
	wsID := covrssInsertItem(t, d, feedID, "ws", "Whitespace", "   ")
	// A real article: goes through the LLM.
	realID := covrssInsertItem(t, d, feedID, "real", "Real", "A real article body with content.")
	// Both await summarization (the insert helper leaves the legacy ''
	// status; the drain only processes 'pending').
	if _, err := d.Exec(`UPDATE ct_rss_items SET summary_status = 'pending' WHERE id IN (?, ?)`, wsID, realID); err != nil {
		t.Fatalf("mark pending: %v", err)
	}

	processed := summarizePendingItems(d.DB, noteID, Config{AutoClassify: true})
	if processed != 2 {
		t.Fatalf("processed = %d, want 2", processed)
	}
	if *calls != 1 {
		t.Errorf("Summarize calls = %d, want 1 (whitespace item must not burn an LLM call)", *calls)
	}
	var wsStatus, wsJSON string
	if err := d.QueryRow(`SELECT summary_status, summary_json FROM ct_rss_items WHERE id = ?`, wsID).Scan(&wsStatus, &wsJSON); err != nil {
		t.Fatalf("load whitespace item: %v", err)
	}
	if wsStatus != "done" {
		t.Errorf("whitespace summary_status = %q, want done", wsStatus)
	}
	var realStatus string
	if err := d.QueryRow(`SELECT summary_status FROM ct_rss_items WHERE id = ?`, realID).Scan(&realStatus); err != nil {
		t.Fatalf("load real item: %v", err)
	}
	if realStatus != "done" {
		t.Errorf("real summary_status = %q, want done", realStatus)
	}
	_ = p
}

// TestCovrssSummarizeErrorMessageTruncated covers the 500-char cap on
// stored summary errors in the drain.
func TestCovrssSummarizeErrorMessageTruncated(t *testing.T) {
	stubSummarizer(t, nil, errors.New(strings.Repeat("y", 600)))
	_, d, noteID, feedID := summarizeFixture(t)
	setNoteBody(t, d, noteID, "summarize_min_points: 0\n")
	itemID := covrssInsertItem(t, d, feedID, "k1", "Item", "A real article body.")
	if _, err := d.Exec(`UPDATE ct_rss_items SET summary_status = 'pending' WHERE id = ?`, itemID); err != nil {
		t.Fatalf("mark pending: %v", err)
	}

	if processed := summarizePendingItems(d.DB, noteID, Config{AutoClassify: true}); processed != 1 {
		t.Fatalf("processed = %d, want 1", processed)
	}
	var status, msg string
	if err := d.QueryRow(`SELECT summary_status, summary_error FROM ct_rss_items WHERE id = ?`, itemID).Scan(&status, &msg); err != nil {
		t.Fatalf("load item: %v", err)
	}
	if status != "error" {
		t.Errorf("summary_status = %q, want error", status)
	}
	if len(msg) != 500 {
		t.Errorf("summary_error len = %d, want truncated to 500", len(msg))
	}
}

// TestCovrssSummarizeItemActionErrors covers actionSummarizeItem's
// validation and failure branches: malformed params, missing item_id,
// unknown item, contentless article, cancelled context, summarizer
// failure (with the error recorded on the item), and a blocked store.
func TestCovrssSummarizeItemActionErrors(t *testing.T) {
	p, d, noteID, feedID := summarizeFixture(t)
	itemID := covrssInsertItem(t, d, feedID, "k1", "Item", "A real article body.")
	emptyID := covrssInsertItem(t, d, feedID, "empty", "Empty", "")
	ctx := context.Background()

	// Malformed params / missing id / unknown item.
	for _, params := range []string{"not-json", `{}`, `{"item_id":0}`} {
		if _, err := p.HandleAction(ctx, d.DB, 0, noteID, "summarize_item", jsonRaw(params)); err == nil {
			t.Errorf("params %q: expected an error", params)
		}
	}
	if _, err := p.HandleAction(ctx, d.DB, 0, noteID, "summarize_item", jsonRaw(`{"item_id":999999}`)); err == nil {
		t.Error("unknown item: expected an error")
	}

	// Contentless article: refused before any LLM call.
	if _, err := p.HandleAction(ctx, d.DB, 0, noteID, "summarize_item",
		jsonRaw(`{"item_id":`+itoa(emptyID)+`}`)); err == nil ||
		!strings.Contains(err.Error(), "no stored content") {
		t.Errorf("contentless: err = %v, want a no-content error", err)
	}

	// Cancelled context: refused after the item load.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := p.HandleAction(cancelled, d.DB, 0, noteID, "summarize_item",
		jsonRaw(`{"item_id":`+itoa(itemID)+`}`)); err == nil ||
		!strings.Contains(err.Error(), "context cancelled") {
		t.Errorf("cancelled: err = %v, want a context-cancelled error", err)
	}

	// Summarizer failure: recorded on the item (truncated) and returned.
	stubSummarizer(t, nil, errors.New(strings.Repeat("z", 600)))
	if _, err := p.HandleAction(ctx, d.DB, 0, noteID, "summarize_item",
		jsonRaw(`{"item_id":`+itoa(itemID)+`}`)); err == nil ||
		!strings.Contains(err.Error(), "summarization failed") {
		t.Errorf("failing summarizer: err = %v, want a summarization-failed error", err)
	}
	var status, msg string
	if err := d.QueryRow(`SELECT summary_status, summary_error FROM ct_rss_items WHERE id = ?`, itemID).Scan(&status, &msg); err != nil {
		t.Fatalf("load item: %v", err)
	}
	if status != "error" || len(msg) != 500 {
		t.Errorf("item = (%q, %d chars), want error with a 500-char message", status, len(msg))
	}

	// Store failure (BEFORE UPDATE trigger): the action returns the store
	// error after a successful summarization.
	stubSummarizer(t, []string{stubSummaryJSON}, nil)
	covrssFailTrigger(t, d, "covrss_block_summary_store", "UPDATE", "ct_rss_items")
	if _, err := p.HandleAction(ctx, d.DB, 0, noteID, "summarize_item",
		jsonRaw(`{"item_id":`+itoa(itemID)+`}`)); err == nil {
		t.Error("blocked store: expected an error")
	}
}

// TestCovrssReclassifyActionErrors covers actionReclassify's validation
// and failure branches: malformed params, missing id, unknown item,
// cancelled context, classifier failure (recorded + returned), and a
// blocked classification store.
func TestCovrssReclassifyActionErrors(t *testing.T) {
	stubClassifier(t, stubClassifyJSON)
	p, d, noteID, ids := classifyFixture(t)
	ctx := context.Background()

	for _, params := range []string{"not-json", `{}`, `{"item_id":0}`} {
		if _, err := p.HandleAction(ctx, d.DB, 0, noteID, "reclassify", jsonRaw(params)); err == nil {
			t.Errorf("params %q: expected an error", params)
		}
	}
	if _, err := p.HandleAction(ctx, d.DB, 0, noteID, "reclassify", jsonRaw(`{"item_id":999999}`)); err == nil {
		t.Error("unknown item: expected an error")
	}

	// Cancelled context.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := p.HandleAction(cancelled, d.DB, 0, noteID, "reclassify",
		jsonRaw(`{"item_id":`+itoa(ids[0])+`}`)); err == nil ||
		!strings.Contains(err.Error(), "context cancelled") {
		t.Errorf("cancelled: err = %v, want a context-cancelled error", err)
	}

	// Classifier failure with an over-long message: recorded truncated and
	// returned as a bad request.
	stubSeqClassifier(t, nil, errors.New(strings.Repeat("w", 600)))
	if _, err := p.HandleAction(ctx, d.DB, 0, noteID, "reclassify",
		jsonRaw(`{"item_id":`+itoa(ids[0])+`}`)); err == nil ||
		!strings.Contains(err.Error(), "evaluation failed") {
		t.Errorf("failing classifier: err = %v, want an evaluation-failed error", err)
	}
	var status, msg string
	if err := d.QueryRow(`SELECT classify_status, classify_error FROM ct_rss_items WHERE id = ?`, ids[0]).Scan(&status, &msg); err != nil {
		t.Fatalf("load item: %v", err)
	}
	if status != "error" || len(msg) != 500 {
		t.Errorf("item = (%q, %d chars), want error with a 500-char message", status, len(msg))
	}

	// Blocked store: the classification succeeds but persisting fails.
	stubClassifier(t, stubClassifyJSON)
	covrssFailTrigger(t, d, "covrss_block_classify_store", "UPDATE", "ct_rss_items")
	if _, err := p.HandleAction(ctx, d.DB, 0, noteID, "reclassify",
		jsonRaw(`{"item_id":`+itoa(ids[1])+`}`)); err == nil {
		t.Error("blocked store: expected an error")
	}
}

// TestCovrssReclassifyLoadError covers actionReclassify's item-load error
// branch (non-ErrNoRows) with a closed database.
func TestCovrssReclassifyLoadError(t *testing.T) {
	p := &Plugin{}
	if _, err := p.HandleAction(context.Background(), covrssClosedDB(t), 0, 1, "reclassify",
		jsonRaw(`{"item_id":1}`)); err == nil {
		t.Error("closed DB: expected a load error")
	}
}

// TestCovrssGetItemLoadError covers actionGetItem's load error branch
// (non-ErrNoRows) with a closed database.
func TestCovrssGetItemLoadError(t *testing.T) {
	p := &Plugin{}
	if _, err := p.HandleAction(context.Background(), covrssClosedDB(t), 0, 1, "get_item",
		jsonRaw(`{"item_id":1}`)); err == nil {
		t.Error("closed DB: expected a load error")
	}
}

// TestCovrssSummarizeItemLoadError covers actionSummarizeItem's load error
// branch (non-ErrNoRows) with a closed database.
func TestCovrssSummarizeItemLoadError(t *testing.T) {
	p := &Plugin{}
	if _, err := p.HandleAction(context.Background(), covrssClosedDB(t), 0, 1, "summarize_item",
		jsonRaw(`{"item_id":1}`)); err == nil {
		t.Error("closed DB: expected a load error")
	}
}

// TestCovrssSaveAsNoteLoadErrors covers actionSaveAsNote's validation and
// load branches: malformed params, missing id, unknown item, and the
// non-ErrNoRows load error on a closed database.
func TestCovrssSaveAsNoteLoadErrors(t *testing.T) {
	p, d, noteID, _ := summarizeFixture(t)
	ctx := context.Background()

	for _, params := range []string{"not-json", `{}`, `{"item_id":0}`} {
		if _, err := p.HandleAction(ctx, d.DB, 0, noteID, "save_as_note", jsonRaw(params)); err == nil {
			t.Errorf("params %q: expected an error", params)
		}
	}
	if _, err := p.HandleAction(ctx, d.DB, 0, noteID, "save_as_note", jsonRaw(`{"item_id":999999}`)); err == nil {
		t.Error("unknown item: expected an error")
	}

	p2 := &Plugin{}
	if _, err := p2.HandleAction(ctx, covrssClosedDB(t), 0, 1, "save_as_note",
		jsonRaw(`{"item_id":1}`)); err == nil {
		t.Error("closed DB: expected a load error")
	}
}

// TestCovrssActionSetItemStateValidation covers actionSetItemState's
// param-validation branches and its exec-error branch (via trigger).
func TestCovrssActionSetItemStateValidation(t *testing.T) {
	p, d, noteID, feedID := summarizeFixture(t)
	itemID := covrssInsertItem(t, d, feedID, "k1", "Item", "content")

	for _, params := range []string{"not-json", `{}`, `{"item_id":0}`} {
		if _, err := actionSetItemState(d.DB, noteID, jsonRaw(params)); err == nil {
			t.Errorf("params %q: expected an error", params)
		}
	}

	covrssFailTrigger(t, d, "covrss_block_state_update", "UPDATE", "ct_rss_items")
	if _, err := actionSetItemState(d.DB, noteID,
		jsonRaw(`{"item_id":`+itoa(itemID)+`,"state":"read"}`)); err == nil ||
		!strings.Contains(err.Error(), "set item state") {
		t.Errorf("blocked update: err = %v, want a set-item-state error", err)
	}
	_ = p
}

// TestCovrssBulkActionExecErrors covers the bulk actions' exec-error
// branches via a BEFORE UPDATE trigger: reclassify_all, evaluate_missing,
// and summarize_missing all surface the write failure.
func TestCovrssBulkActionExecErrors(t *testing.T) {
	p, d, noteID, feedID := summarizeFixture(t)
	// A legacy-classified, gate-exempt item: every bulk UPDATE's WHERE
	// matches it, so the blocking trigger fires for all three actions.
	if _, err := d.Exec(`INSERT INTO ct_rss_items (feed_id, item_key, title, fetched_at, feed_content,
		classify_status, evaluated, summary_status)
		VALUES (?, 'k1', 'Item', ?, 'content', 'done', 0, '')`, feedID, nowStr()); err != nil {
		t.Fatalf("seed item: %v", err)
	}
	covrssFailTrigger(t, d, "covrss_block_bulk_updates", "UPDATE", "ct_rss_items")
	ctx := context.Background()

	for _, action := range []string{"reclassify_all", "evaluate_missing", "summarize_missing"} {
		if _, err := p.HandleAction(ctx, d.DB, 0, noteID, action, jsonRaw(`{}`)); err == nil {
			t.Errorf("%s: expected an exec error", action)
		}
	}
}

// TestCovrssRefreshActionErrors covers actionRefresh's failure branches: nil
// database, no job system injected, and an enqueue failure.
func TestCovrssRefreshActionErrors(t *testing.T) {
	p := &Plugin{}
	// Nil DB is rejected before the enqueue check.
	if _, err := p.HandleAction(context.Background(), nil, 0, 1, "refresh", nil); err == nil ||
		!strings.Contains(err.Error(), "database not available") {
		t.Errorf("nil DB: err = %v, want a database-not-available error", err)
	}
	p2, d, noteID := covrssNewReader(t, "")
	// No enqueue func installed → "job system not available".
	if _, err := p2.HandleAction(context.Background(), d.DB, 0, noteID, "refresh", jsonRaw(`{}`)); err == nil ||
		!strings.Contains(err.Error(), "job system not available") {
		t.Errorf("no enqueue: err = %v, want a job-system error", err)
	}
	// Failing enqueue → wrapped error.
	p2.SetJobEnqueueFunc(func(pluginID, jobName string, payload []byte) (int64, error) {
		return 0, errors.New("queue down")
	})
	if _, err := p2.HandleAction(context.Background(), d.DB, 0, noteID, "refresh", jsonRaw(`{}`)); err == nil ||
		!strings.Contains(err.Error(), "enqueue refresh") {
		t.Errorf("failing enqueue: err = %v, want an enqueue error", err)
	}
}

// TestCovrssQueueEvaluationRunNoEnqueue pins the best-effort contract: the
// bulk actions succeed without a job system (items stay pending for the
// next cron tick) and report no run_id.
func TestCovrssQueueEvaluationRunNoEnqueue(t *testing.T) {
	p, d, noteID, feedID := summarizeFixture(t)
	covrssInsertItem(t, d, feedID, "k1", "Item", "content")

	res, err := p.HandleAction(context.Background(), d.DB, 0, noteID, "reclassify_all", jsonRaw(`{}`))
	if err != nil {
		t.Fatalf("reclassify_all without enqueue: %v", err)
	}
	m, ok := res.(map[string]any)
	if !ok {
		t.Fatalf("result type = %T", res)
	}
	if _, present := m["run_id"]; present {
		t.Errorf("run_id present without an enqueue func: %#v", m)
	}
	if m["reset"] != int64(1) {
		t.Errorf("reset = %v, want 1", m["reset"])
	}
}

// TestCovrssSaveAsNoteEnqueueFailureLogged covers the vss_index enqueue
// failure path: the note is still created and the action succeeds; only a
// log line records the embedding-queue failure.
func TestCovrssSaveAsNoteEnqueueFailureLogged(t *testing.T) {
	p, d, noteID, feedID := summarizeFixture(t)
	itemID := covrssInsertItem(t, d, feedID, "k1", "Item", "content")
	p.SetJobEnqueueFunc(func(pluginID, jobName string, payload []byte) (int64, error) {
		return 0, errors.New("queue down")
	})

	res, err := p.HandleAction(context.Background(), d.DB, 0, noteID, "save_as_note",
		jsonRaw(`{"item_id":`+itoa(itemID)+`}`))
	if err != nil {
		t.Fatalf("save_as_note with failing enqueue: %v (must still succeed)", err)
	}
	m, ok := res.(map[string]any)
	if !ok || m["note_id"] == nil {
		t.Errorf("result = %#v, want a created note id", res)
	}
}

// TestCovrssReapplyRulesErrorBranches covers actionReapplyRules' error
// branches: unreadable note body, unloadable config, unloadable items, and
// a blocked per-item update.
func TestCovrssReapplyRulesErrorBranches(t *testing.T) {
	// No updates table → noteBody fails.
	bare := covrssBareDB(t)
	if _, err := actionReapplyRules(bare, 1); err == nil {
		t.Error("missing updates table: expected a note-body error")
	}

	// updates present but no ct_rss_config → loadConfigRow fails.
	bare2 := covrssBareDB(t)
	if _, err := bare2.Exec(`CREATE TABLE updates (id INTEGER PRIMARY KEY, note_id INTEGER, body TEXT)`); err != nil {
		t.Fatalf("create updates: %v", err)
	}
	if _, err := bare2.Exec(`INSERT INTO updates (note_id, body) VALUES (1, '')`); err != nil {
		t.Fatalf("insert body: %v", err)
	}
	if _, err := actionReapplyRules(bare2, 1); err == nil {
		t.Error("missing ct_rss_config: expected a config error")
	}

	// Config present but no items/feeds tables → the items query fails.
	bare3 := covrssBareDB(t)
	if _, err := bare3.Exec(`CREATE TABLE updates (id INTEGER PRIMARY KEY, note_id INTEGER, body TEXT);
		CREATE TABLE ct_rss_config (note_id INTEGER PRIMARY KEY,
			interval_minutes INTEGER NOT NULL DEFAULT 60, auto_classify INTEGER NOT NULL DEFAULT 1,
			fetch_full_content INTEGER NOT NULL DEFAULT 1, max_items_per_feed INTEGER NOT NULL DEFAULT 100,
			retention_days INTEGER NOT NULL DEFAULT 90, reject_threshold REAL NOT NULL DEFAULT 5,
			use_batch INTEGER NOT NULL DEFAULT 1);
		INSERT INTO updates (note_id, body) VALUES (1, '');
		INSERT INTO ct_rss_config (note_id) VALUES (1)`); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if _, err := actionReapplyRules(bare3, 1); err == nil ||
		!strings.Contains(err.Error(), "load items") {
		t.Errorf("missing items table: err = %v, want a load-items error", err)
	}

	// Full schema but a blocked item UPDATE → the per-item update error.
	p, d, noteID, feedID := summarizeFixture(t)
	setNoteBody(t, d, noteID, "webinar: 2\n")
	covrssInsertItem(t, d, feedID, "k1", "A webinar", "content")
	covrssFailTrigger(t, d, "covrss_block_reapply_update", "UPDATE", "ct_rss_items")
	if _, err := actionReapplyRules(d.DB, noteID); err == nil ||
		!strings.Contains(err.Error(), "update item") {
		t.Errorf("blocked update: err = %v, want an update-item error", err)
	}
	_ = p
}

// TestCovrssSaveAsNoteBodyRendering covers saveAsNoteBody's conditional
// meta lines and fallbacks directly: the no-content placeholder, the
// published line, the category-only classification line (no quality), and
// the evaluation line.
func TestCovrssSaveAsNoteBodyRendering(t *testing.T) {
	// No content but a URL → the placeholder line.
	body := saveAsNoteBody(&itemForSave{Title: "T", URL: "https://a.example/x"})
	if !strings.Contains(body, "_(no content available") {
		t.Errorf("body = %q, want the no-content placeholder", body)
	}

	// Published + category-without-quality + evaluation meta lines.
	body = saveAsNoteBody(&itemForSave{
		Title:        "Original Title",
		URL:          "https://a.example/x",
		FeedName:     "Feed",
		Author:       "Author",
		PublishedAt:  "2026-01-02T15:04:05Z",
		Category:     "Tech",
		Quality:      0, // category alone → no quality suffix
		Evaluated:    true,
		Significance: 0.7, Negativity: 0.2, PersonalRelevance: 0.6,
		FeedContent: "body text",
	})
	for _, want := range []string{
		"**Published:** 2026-01-02T15:04:05Z",
		"**Classification:** Tech ·", // no "(quality" suffix
		"**Evaluation:** significance 0.70",
		"**Author:** Author",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "quality") {
		t.Errorf("body must not carry a quality suffix when quality is 0:\n%s", body)
	}

	// Category WITH quality → the quality suffix appears.
	body = saveAsNoteBody(&itemForSave{Title: "T", Category: "Tech", Quality: 8, FeedContent: "x"})
	if !strings.Contains(body, "**Classification:** Tech (quality 8/10)") {
		t.Errorf("body = %q, want the quality suffix", body)
	}

	// Generated headline replaces the feed title and keeps the original as
	// a meta line.
	body = saveAsNoteBody(&itemForSave{
		Title:       "Clickbait Original",
		SummaryJSON: `{"title":"Factual headline","what_changed":["F: x"],"why":[],"implications":[]}`,
		FeedContent: "x",
	})
	if !strings.Contains(body, "# Factual headline") || !strings.Contains(body, "**Original title:** Clickbait Original") {
		t.Errorf("body = %q, want the generated headline plus original-title meta", body)
	}
}

// TestCovrssSaveAsNoteTitleFallbacks covers actionSaveAsNote's title
// fallbacks end to end: an empty title becomes "RSS article", an over-long
// title is truncated, and an over-long body is capped.
func TestCovrssSaveAsNoteTitleFallbacks(t *testing.T) {
	p, d, noteID, feedID := summarizeFixture(t)
	ctx := context.Background()

	// Empty title (and no generated headline) → "RSS article".
	emptyTitleID := covrssInsertItem(t, d, feedID, "notitle", "", "content")
	res, err := p.HandleAction(ctx, d.DB, 0, noteID, "save_as_note",
		jsonRaw(`{"item_id":`+itoa(emptyTitleID)+`}`))
	if err != nil {
		t.Fatalf("save empty-title item: %v", err)
	}
	newNoteID := res.(map[string]any)["note_id"].(int64)
	var title string
	if err := d.QueryRow(`SELECT title FROM notes WHERE id = ?`, newNoteID).Scan(&title); err != nil {
		t.Fatalf("load note: %v", err)
	}
	if title != "RSS article" {
		t.Errorf("title = %q, want %q", title, "RSS article")
	}

	// Over-long title → truncated to 300 runes + ellipsis.
	longTitle := strings.Repeat("T", 400)
	longTitleID := covrssInsertItem(t, d, feedID, "longtitle", longTitle, "content")
	res, err = p.HandleAction(ctx, d.DB, 0, noteID, "save_as_note",
		jsonRaw(`{"item_id":`+itoa(longTitleID)+`}`))
	if err != nil {
		t.Fatalf("save long-title item: %v", err)
	}
	newNoteID = res.(map[string]any)["note_id"].(int64)
	if err := d.QueryRow(`SELECT title FROM notes WHERE id = ?`, newNoteID).Scan(&title); err != nil {
		t.Fatalf("load note: %v", err)
	}
	if len([]rune(title)) != 301 || !strings.HasSuffix(title, "…") {
		t.Errorf("title runes = %d, want 300 + ellipsis", len([]rune(title)))
	}

	// Over-long body → capped at defaultFeedLength.
	longBodyID := covrssInsertItem(t, d, feedID, "longbody", "T", strings.Repeat("x", defaultFeedLength+5000))
	res, err = p.HandleAction(ctx, d.DB, 0, noteID, "save_as_note",
		jsonRaw(`{"item_id":`+itoa(longBodyID)+`}`))
	if err != nil {
		t.Fatalf("save long-body item: %v", err)
	}
	newNoteID = res.(map[string]any)["note_id"].(int64)
	var body string
	if err := d.QueryRow(`SELECT body FROM updates WHERE note_id = ? ORDER BY id DESC LIMIT 1`, newNoteID).Scan(&body); err != nil {
		t.Fatalf("load body: %v", err)
	}
	if len(body) > defaultFeedLength {
		t.Errorf("body len = %d, want capped at %d", len(body), defaultFeedLength)
	}
}

// TestCovrssSaveAsNoteSchemaErrors covers actionSaveAsNote's write-error
// branches with hand-built schemas: no notes table (create fails) and no
// updates table (body insert fails).
func TestCovrssSaveAsNoteSchemaErrors(t *testing.T) {
	p := &Plugin{}

	// Minimal reader schema: feeds + items only.
	setup := func(t *testing.T, extra string) *db.DB {
		t.Helper()
		bare := covrssBareDB(t)
		if _, err := bare.Exec(`CREATE TABLE ct_rss_feeds (
			id INTEGER PRIMARY KEY AUTOINCREMENT, note_id INTEGER NOT NULL, url TEXT NOT NULL,
			name TEXT NOT NULL DEFAULT '', enabled INTEGER NOT NULL DEFAULT 1);
			CREATE TABLE ct_rss_items (
			id INTEGER PRIMARY KEY AUTOINCREMENT, feed_id INTEGER NOT NULL, item_key TEXT NOT NULL,
			title TEXT NOT NULL DEFAULT '', url TEXT NOT NULL DEFAULT '', author TEXT NOT NULL DEFAULT '',
			published_at TEXT NOT NULL DEFAULT '', fetched_at TEXT NOT NULL DEFAULT '',
			feed_content TEXT NOT NULL DEFAULT '', full_content TEXT NOT NULL DEFAULT '',
			full_status TEXT NOT NULL DEFAULT 'none', category TEXT NOT NULL DEFAULT '',
			quality INTEGER NOT NULL DEFAULT 0, tags_json TEXT NOT NULL DEFAULT '[]',
			significance REAL NOT NULL DEFAULT 0, negativity REAL NOT NULL DEFAULT 0,
			personal_relevance REAL NOT NULL DEFAULT 0, evaluated INTEGER NOT NULL DEFAULT 0,
			summary_json TEXT NOT NULL DEFAULT '', saved_note_id INTEGER NOT NULL DEFAULT 0);
			INSERT INTO ct_rss_feeds (note_id, url, name) VALUES (1, 'https://a.example/rss', 'A');
			INSERT INTO ct_rss_items (feed_id, item_key, title, fetched_at, feed_content)
				VALUES (1, 'k1', 'Item', '2026-01-02T15:04:05Z', 'content');` + extra); err != nil {
			t.Fatalf("setup: %v", err)
		}
		return &db.DB{DB: bare}
	}

	// No notes table → the note INSERT fails.
	t.Run("create note", func(t *testing.T) {
		d := setup(t, "")
		if _, err := p.actionSaveAsNote(context.Background(), d.DB, 1, jsonRaw(`{"item_id":1}`)); err == nil ||
			!strings.Contains(err.Error(), "create note") {
			t.Errorf("err = %v, want a create-note error", err)
		}
	})

	// Notes table present, updates missing → the body INSERT fails.
	t.Run("create note body", func(t *testing.T) {
		d := setup(t, `CREATE TABLE notes (id INTEGER PRIMARY KEY AUTOINCREMENT, title TEXT, type TEXT, parent_id INTEGER)`)
		if _, err := p.actionSaveAsNote(context.Background(), d.DB, 1, jsonRaw(`{"item_id":1}`)); err == nil ||
			!strings.Contains(err.Error(), "create note body") {
			t.Errorf("err = %v, want a create-note-body error", err)
		}
	})

	// Full schema but a blocked item UPDATE → the mark-saved error.
	t.Run("mark item saved", func(t *testing.T) {
		d := setup(t, `CREATE TABLE notes (id INTEGER PRIMARY KEY AUTOINCREMENT, title TEXT, type TEXT, parent_id INTEGER);
			CREATE TABLE updates (id INTEGER PRIMARY KEY AUTOINCREMENT, note_id INTEGER, body TEXT);
			CREATE TRIGGER covrss_block_save_mark BEFORE UPDATE ON ct_rss_items
				BEGIN SELECT RAISE(FAIL, 'covrss: write refused'); END`)
		if _, err := p.actionSaveAsNote(context.Background(), d.DB, 1, jsonRaw(`{"item_id":1}`)); err == nil ||
			!strings.Contains(err.Error(), "mark item saved") {
			t.Errorf("err = %v, want a mark-item-saved error", err)
		}
	})
}

// TestCovrssSummarizeMissingGateReport covers actionSummarizeMissing's
// gate reporting: below-bar articles are skipped and counted, above-bar
// ones are queued.
func TestCovrssSummarizeMissingGateReport(t *testing.T) {
	p, d, noteID, feedID := summarizeFixture(t)
	setNoteBody(t, d, noteID, "summarize_min_points: 5\n")

	seed := func(key string, points float64, evaluated int, classifyStatus, summaryStatus string) {
		t.Helper()
		if _, err := d.Exec(`INSERT INTO ct_rss_items (feed_id, item_key, title, fetched_at, feed_content,
			classify_status, evaluated, points, summary_status)
			VALUES (?, ?, ?, ?, 'body', ?, ?, ?, ?)`,
			feedID, key, key, nowStr(), classifyStatus, evaluated, points, summaryStatus); err != nil {
			t.Fatalf("seed %s: %v", key, err)
		}
	}
	seed("above", 7.0, 1, "done", "")             // eligible → queued
	seed("below", 2.0, 1, "done", "")             // below the gate → skipped
	seed("pending-classify", 0, 0, "pending", "") // no relevance decision → skipped
	seed("done-already", 9.0, 1, "done", "done")  // already summarized → untouched

	res, err := p.HandleAction(context.Background(), d.DB, 0, noteID, "summarize_missing", jsonRaw(`{}`))
	if err != nil {
		t.Fatalf("summarize_missing: %v", err)
	}
	m := res.(map[string]any)
	if m["reset"] != int64(1) {
		t.Errorf("reset = %v, want 1 (only the above-bar item)", m["reset"])
	}
	if m["skipped_below_gate"] != int64(2) {
		t.Errorf("skipped_below_gate = %v, want 2", m["skipped_below_gate"])
	}
	if m["summarize_min_points"] != 5.0 {
		t.Errorf("summarize_min_points = %v, want 5", m["summarize_min_points"])
	}

	var aboveStatus, belowStatus string
	if err := d.QueryRow(`SELECT summary_status FROM ct_rss_items WHERE item_key = 'above'`).Scan(&aboveStatus); err != nil {
		t.Fatalf("load above: %v", err)
	}
	if err := d.QueryRow(`SELECT summary_status FROM ct_rss_items WHERE item_key = 'below'`).Scan(&belowStatus); err != nil {
		t.Fatalf("load below: %v", err)
	}
	if aboveStatus != "pending" || belowStatus != "" {
		t.Errorf("above = %q (want pending), below = %q (want untouched)", aboveStatus, belowStatus)
	}
	_ = p
}

// TestCovrssEvaluateMissingSkipsQueued pins the in-flight guard from the
// action side: evaluate_missing leaves queued items alone while
// re-queueing unevaluated ones (covered end-to-end elsewhere; here the
// count contract).
func TestCovrssEvaluateMissingSkipsQueued(t *testing.T) {
	p, d, noteID, feedID := summarizeFixture(t)
	seed := func(key, classifyStatus string, evaluated int) {
		t.Helper()
		if _, err := d.Exec(`INSERT INTO ct_rss_items (feed_id, item_key, title, fetched_at, feed_content,
			classify_status, evaluated) VALUES (?, ?, ?, ?, 'body', ?, ?)`,
			feedID, key, key, nowStr(), classifyStatus, evaluated); err != nil {
			t.Fatalf("seed %s: %v", key, err)
		}
	}
	seed("queued", "queued", 0)  // in flight → skipped
	seed("legacy", "done", 0)    // unevaluated → re-queued
	seed("evaluated", "done", 1) // evaluated → untouched

	res, err := p.HandleAction(context.Background(), d.DB, 0, noteID, "evaluate_missing", jsonRaw(`{}`))
	if err != nil {
		t.Fatalf("evaluate_missing: %v", err)
	}
	m := res.(map[string]any)
	if m["reset"] != int64(1) {
		t.Errorf("reset = %v, want 1 (only the legacy row)", m["reset"])
	}
	var queuedStatus string
	if err := d.QueryRow(`SELECT classify_status FROM ct_rss_items WHERE item_key = 'queued'`).Scan(&queuedStatus); err != nil {
		t.Fatalf("load queued: %v", err)
	}
	if queuedStatus != "queued" {
		t.Errorf("in-flight item reset to %q, want queued", queuedStatus)
	}
	_ = p
}

// TestCovrssHandleActionNilDBGuard pins the dispatcher's nil-DB guard
// explicitly (all actions reject a nil database before dispatch).
func TestCovrssHandleActionNilDBGuard(t *testing.T) {
	p := &Plugin{}
	for _, action := range []string{"refresh", "save_as_note", "set_item_state", "get_item", "reclassify",
		"reclassify_all", "evaluate_missing", "summarize_item", "summarize_missing", "reapply_rules"} {
		if _, err := p.HandleAction(context.Background(), nil, 0, 1, action, nil); err == nil {
			t.Errorf("%s: expected a nil-DB error", action)
		} else if !strings.Contains(err.Error(), "database not available") {
			t.Errorf("%s: err = %v, want a database-not-available error", action, err)
		}
	}
	_ = notetype.ErrUnknownAction
}
