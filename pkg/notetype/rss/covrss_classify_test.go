package rss

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/llm"
	"github.com/i5heu/MentisEterna/pkg/notetype"
)

// covrssSeqClassifier is a per-call scripted classifier: call n returns
// replies[n]/errs[n]. Unlike seqClassifyClient it allows mixing successes
// and failures across the corrective retry.
type covrssSeqClassifier struct {
	replies []string
	errs    []error
	n       int
}

func (s *covrssSeqClassifier) Classify(system, user string) (string, error) {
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

func (s *covrssSeqClassifier) BeginUse() func() { return func() {} }

// TestCovrssParseClassificationClips covers the defensive clipping branches
// of parseClassification that the existing tests do not reach: the error
// diagnostics cap, the legacy category/summary caps, the quality ceiling,
// and the per-tag rune cap.
func TestCovrssParseClassificationClips(t *testing.T) {
	longErr := strings.Repeat("e", 600)
	longCat := strings.Repeat("c", 150)
	longSummary := strings.Repeat("s", 1300)
	longTag := strings.Repeat("t", 80)

	out, err := parseClassification(`{"error":"` + longErr + `","category":"` + longCat +
		`","summary":"` + longSummary + `","quality":42,"tags":["` + longTag + `"]}`)
	if err != nil {
		t.Fatalf("parseClassification: %v", err)
	}
	if got := len([]rune(out.Error)); got != 500 {
		t.Errorf("Error runes = %d, want clipped to 500", got)
	}
	if got := len([]rune(out.Category)); got != 100 {
		t.Errorf("Category runes = %d, want clipped to 100", got)
	}
	if got := len([]rune(out.Summary)); got != 1200 {
		t.Errorf("Summary runes = %d, want clipped to 1200", got)
	}
	if out.Quality != 10 {
		t.Errorf("Quality = %d, want clamped to 10", out.Quality)
	}
	if len(out.Tags) != 1 || len([]rune(out.Tags[0])) != 60 {
		t.Errorf("Tags = %#v, want one 60-rune tag", out.Tags)
	}
}

// TestCovrssClassifyUserMessageEmptyContent covers the no-content fallback
// and the optional feed/url lines of the classification user message.
func TestCovrssClassifyUserMessageEmptyContent(t *testing.T) {
	msg := classifyUserMessage("Title", "", "", "")
	if !strings.Contains(msg, "(no content available)") {
		t.Errorf("msg = %q, want the no-content placeholder", msg)
	}
	if strings.Contains(msg, "Feed:") || strings.Contains(msg, "URL:") {
		t.Errorf("msg = %q, must not carry empty feed/url lines", msg)
	}

	msg = classifyUserMessage("Title", "My Feed", "https://a.example/x", "body")
	if !strings.Contains(msg, "Feed: My Feed") || !strings.Contains(msg, "URL: https://a.example/x") {
		t.Errorf("msg = %q, want feed and url lines", msg)
	}
}

// TestCovrssClassifyOnceRetryTransportError covers the corrective-retry
// failure branch: the first reply is unparseable, the retry call itself
// fails — the raw first reply is returned alongside the transport error.
func TestCovrssClassifyOnceRetryTransportError(t *testing.T) {
	c := &covrssSeqClassifier{
		replies: []string{"not json at all", ""},
		errs:    []error{nil, errors.New("retry transport down")},
	}
	_, raw, err := classifyOnce(c, "sys", "user")
	if err == nil || !strings.Contains(err.Error(), "retry transport down") {
		t.Fatalf("err = %v, want the retry transport error", err)
	}
	if raw != "not json at all" {
		t.Errorf("raw = %q, want the first (invalid) reply", raw)
	}
}

// TestCovrssNewClassifierResolverFailure covers the production seam's
// degradation branch: when the inferencer resolution fails outright (no
// notes table at all), the classifier falls back to the config.toml
// rss_classify client instead of failing.
func TestCovrssNewClassifierResolverFailure(t *testing.T) {
	bare := covrssBareDB(t) // no notes table → resolution errors
	cls := newClassifier(bare, 0, 0)
	ll, ok := cls.(llmClassifier)
	if !ok {
		t.Fatalf("classifier type = %T, want llmClassifier", cls)
	}
	if ll.client == nil || ll.client.Model != llm.FeatureModel("rss_classify") {
		t.Errorf("fallback client = %+v, want the config rss_classify client", ll.client)
	}
}

// TestCovrssClassifyPendingItemsPromptFailure covers the drain's bail-out
// when the scoped prompt cannot be resolved (here: no notes table): the
// drain reports zero processed and touches nothing.
func TestCovrssClassifyPendingItemsPromptFailure(t *testing.T) {
	bare := covrssBareDB(t)
	if n := classifyPendingItems(bare, 1, Config{AutoClassify: true}); n != 0 {
		t.Errorf("processed = %d, want 0 when the prompt cannot resolve", n)
	}
}

// TestCovrssClassificationScoringBodyReadError covers the scoring
// resolution's degradation: an unreadable note body (no updates table)
// falls back to the default scoring instead of failing the drain.
func TestCovrssClassificationScoringBodyReadError(t *testing.T) {
	bare := covrssBareDB(t)
	s := classificationScoring(bare, 1)
	def := defaultScoring()
	if s.Custom || s.Formula == nil || s.Weights != def.Weights || s.Judge != def.Judge {
		t.Errorf("scoring = %+v, want the default scoring", s)
	}
}

// TestCovrssReportEvaluationProgressNilEmitter pins the fire-and-forget
// contract: with no injected emitter the progress report is a silent no-op.
func TestCovrssReportEvaluationProgressNilEmitter(t *testing.T) {
	prev := progressFunc
	progressFunc = nil
	t.Cleanup(func() { progressFunc = prev })
	// Must not panic.
	reportEvaluationProgress(1, progressStageEvaluate, 0, 0, false)
}

// TestCovrssClassifyErrorMessageTruncated covers the 500-char cap on
// stored classification errors: an over-long model failure is stored
// truncated, never in full.
func TestCovrssClassifyErrorMessageTruncated(t *testing.T) {
	longErr := errors.New(strings.Repeat("x", 600))
	stubSeqClassifier(t, nil, longErr)
	_, d, noteID, ids := classifyFixture(t)

	if done := classifyPendingItems(d.DB, noteID, Config{AutoClassify: true}); done != 2 {
		t.Fatalf("processed = %d, want 2", done)
	}
	var msg string
	if err := d.QueryRow(`SELECT classify_error FROM ct_rss_items WHERE id = ?`, ids[0]).Scan(&msg); err != nil {
		t.Fatalf("load error: %v", err)
	}
	if len(msg) != 500 {
		t.Errorf("classify_error len = %d, want truncated to 500", len(msg))
	}
}

// TestCovrssClassifyStoreFailureMarksError covers the drain branch where
// persisting a successful classification fails (here via a BEFORE UPDATE
// trigger): the item is marked errored through the fallback write and the
// drain keeps going instead of aborting.
func TestCovrssClassifyStoreFailureMarksError(t *testing.T) {
	stubClassifier(t, stubClassifyJSON)
	_, d, noteID, ids := classifyFixture(t)
	covrssFailTrigger(t, d, "covrss_block_item_updates", "UPDATE", "ct_rss_items")

	if done := classifyPendingItems(d.DB, noteID, Config{AutoClassify: true}); done != 2 {
		t.Fatalf("processed = %d, want 2 (drain continues past store failures)", done)
	}
	// The guarded store failed, so no evaluation landed; the fallback error
	// write is blocked by the same trigger, so the row keeps its pending
	// status — the contract is "never lose the item, never store a partial
	// evaluation".
	var status string
	if err := d.QueryRow(`SELECT classify_status FROM ct_rss_items WHERE id = ?`, ids[0]).Scan(&status); err != nil {
		t.Fatalf("load status: %v", err)
	}
	if status != "pending" {
		t.Errorf("classify_status = %q, want pending (store blocked by trigger)", status)
	}
}

// TestCovrssLoadPendingItemsQueryError covers the pending-loader's query
// error branch with a schema-less database.
func TestCovrssLoadPendingItemsQueryError(t *testing.T) {
	bare := covrssBareDB(t)
	if _, err := loadPendingItemsLimit(bare, 1, 10); err == nil ||
		!strings.Contains(err.Error(), "load pending") {
		t.Errorf("err = %v, want a load-pending error", err)
	}
}

// TestCovrssLoadPendingItemsScanError covers the row-scan error branch:
// SQLite's flexible typing lets a TEXT value sit in the REAL penalty_score
// column, which cannot scan into a float64.
func TestCovrssLoadPendingItemsScanError(t *testing.T) {
	_, d, noteID, ids := classifyFixture(t)
	if _, err := d.Exec(`UPDATE ct_rss_items SET penalty_score = 'abc' WHERE id = ?`, ids[0]); err != nil {
		t.Fatalf("poison penalty: %v", err)
	}
	if _, err := loadPendingItemsLimit(d.DB, noteID, 10); err == nil {
		t.Error("expected a scan error for the poisoned penalty_score")
	}
}

// TestCovrssStoreClassificationDBError covers the guarded store's exec
// error branch with a closed database.
func TestCovrssStoreClassificationDBError(t *testing.T) {
	err := storeClassification(covrssClosedDB(t), 1, 0, Classification{Significance: 0.5}, defaultScoring(), 0)
	if err == nil || !strings.Contains(err.Error(), "store item") {
		t.Errorf("err = %v, want a store-item error", err)
	}
}

// TestCovrssLLMClassifierProductionSeam exercises the real llmClassifier
// against an OpenAI-compatible stub: Classify round-trips the messages and
// BeginUse returns a working release function.
func TestCovrssLLMClassifierProductionSeam(t *testing.T) {
	srv := covrssChatServer(t, 200, "pong")
	cls := llmClassifier{client: llm.NewChatClientWithKey(srv.URL, "covrss-model", "k")}

	out, err := cls.Classify("system prompt", "user prompt")
	if err != nil {
		t.Fatalf("Classify: %v", err)
	}
	if out != "pong" {
		t.Errorf("Classify = %q, want %q", out, "pong")
	}
	release := cls.BeginUse()
	release() // must be safe to call

	// Backend failure propagates as an error. A deterministic 4xx is
	// returned as-is by the LLM transport's retry gate (5xx would retry
	// with multi-second delays), keeping the test fast.
	bad := covrssChatServer(t, 400, "")
	clsBad := llmClassifier{client: llm.NewChatClientWithKey(bad.URL, "m", "k")}
	if _, err := clsBad.Classify("s", "u"); err == nil {
		t.Error("expected an error from the failing backend")
	}
}

// TestCovrssHandleActionDispatchAndNilDB covers the action dispatcher's
// guard branches: a nil database is rejected up front, an unknown action id
// returns ErrUnknownAction, and set_item_state dispatches through
// HandleAction (previously only called directly).
func TestCovrssHandleActionDispatchAndNilDB(t *testing.T) {
	p, d, noteID := covrssNewReader(t, `{"feeds":[{"url":"https://a.example/rss","name":"A","enabled":true}]}`)
	feedID := covrssFeedID(t, d, noteID)
	itemID := covrssInsertItem(t, d, feedID, "k1", "Item", "content")

	if _, err := p.HandleAction(context.Background(), nil, 0, noteID, "refresh", nil); err == nil {
		t.Error("nil DB: expected an error")
	}
	if _, err := p.HandleAction(context.Background(), d.DB, 0, noteID, "no_such_action", nil); err != notetype.ErrUnknownAction {
		t.Errorf("unknown action err = %v, want ErrUnknownAction", err)
	}
	res, err := p.HandleAction(context.Background(), d.DB, 0, noteID, "set_item_state",
		jsonRaw(`{"item_id":`+itoa(itemID)+`,"state":"read"}`))
	if err != nil {
		t.Fatalf("set_item_state dispatch: %v", err)
	}
	m, ok := res.(map[string]any)
	if !ok || m["state"] != "read" {
		t.Errorf("result = %#v, want state read", res)
	}
}

// TestCovrssBuildViewCancelledContext covers BuildView's context check: a
// cancelled context aborts the view build after the config load.
func TestCovrssBuildViewCancelledContext(t *testing.T) {
	p, d, noteID := covrssNewReader(t, `{"feeds":[]}`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.BuildView(ctx, d.DB, 0, noteID); err == nil {
		t.Error("cancelled context: expected an error")
	}
}

// TestCovrssBuildViewDBError covers BuildView's config-load failure branch
// with a closed database.
func TestCovrssBuildViewDBError(t *testing.T) {
	p := &Plugin{}
	if _, err := p.BuildView(context.Background(), covrssClosedDB(t), 0, 1); err == nil {
		t.Error("closed DB: expected an error")
	}
}
