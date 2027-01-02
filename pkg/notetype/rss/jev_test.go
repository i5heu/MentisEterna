package rss

// Tests for the Jev-judged evaluation path (docs/RSSReader.md §15): the
// code-owned question set, expected-value extraction, the store semantics,
// the drain's judge selection (auto/jev/llm + fallbacks + privacy), the
// item-column migration, reapply_rules on jev-judged rows, and the view
// exposure.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/internal/llm"
	"github.com/i5heu/MentisEterna/pkg/notetype"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
)

// --- helpers ---

// jevStubResponse is the deterministic systemone answer of the test stub:
// significance p(0)=0.25/p(5)=0.75 → 0.75*0.7 = 0.525; negativity 0.4;
// relevance p(2)=1 → 0.6; affected_now_direct p(millions)=1 → 1M; the rest
// none; confidence min(0.8, 0.6) = 0.6; tag_cloud 0.9 (applied),
// tag_go 0.2 (not applied).
const jevStubResponse = `{
	"model": "jev-1.16.0",
	"answers": {
		"significance": {"type": "score", "score": 3.75,
			"probabilities": {"0": 0.25, "5": 0.75}, "confidence": 0.8},
		"negativity": {"type": "noul", "noul": 0.4},
		"relevance": {"type": "score", "score": 2,
			"probabilities": {"2": 1.0}, "confidence": 0.6},
		"affected_now_direct": {"type": "choice", "choice": "millions",
			"probabilities": {"millions": 1.0}, "confidence": 0.9},
		"affected_now_indirect": {"type": "choice", "choice": "none", "probabilities": {"none": 1.0}},
		"affected_future_direct": {"type": "choice", "choice": "none", "probabilities": {"none": 1.0}},
		"affected_future_indirect": {"type": "choice", "choice": "none", "probabilities": {"none": 1.0}},
		"tag_cloud": {"type": "noul", "noul": 0.9},
		"tag_go": {"type": "noul", "noul": 0.2}
	},
	"usage": {"input_tokens": 100, "output_tokens": 0}
}`

// jevStub starts an httptest systemone stub answering jevStubResponse and
// returns its URL. Requests are counted via the returned pointer.
func jevStub(t *testing.T, response string) (url string, calls *int) {
	t.Helper()
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		if r.URL.Path != "/v1/systemone" {
			t.Errorf("stub path = %q, want /v1/systemone", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, response)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &n
}

// setupJevBinding creates the llm_inferencer schema on the test DB plus a
// singleton note whose rss_classify usage binds {jev: true} to a jev block
// pointing at the given stub URL (key set) — through the real SaveConfig.
func setupJevBinding(t *testing.T, d *db.DB, jevURL string) int64 {
	t.Helper()
	if err := notetype.Registry["llm_inferencer"].InitSchema(d.DB); err != nil {
		t.Fatalf("llm_inferencer InitSchema: %v", err)
	}
	noteID := createTestNote(t, d, "LLM", "llm_inferencer", 0)
	saveInferencerCfg(t, d, noteID, fmt.Sprintf(`{
		"provider": "openrouter",
		"usages": {"rss_classify": {"jev": true}},
		"jev": {"base_url": %q, "model": "jev-test", "api_key": "k"}
	}`, jevURL))
	return noteID
}

// --- question set ---

func TestBuildJevQuestionSet(t *testing.T) {
	qs := buildJevQuestionSet([]string{"cloud computing", "cloud-computing", "go"})
	for _, id := range []string{jevQSignificance, jevQNegativity, jevQRelevance,
		jevQNowDirect, jevQNowIndirect, jevQFutureDirect, jevQFutureIndirect} {
		if _, ok := qs.Questions[id]; !ok {
			t.Errorf("missing fixed question %q", id)
		}
	}
	// Three tags → three tag questions; the slug collision
	// ("cloud computing" vs "cloud-computing") is disambiguated.
	if len(qs.TagIDs) != 3 {
		t.Fatalf("tag questions = %d, want 3 (%v)", len(qs.TagIDs), qs.TagIDs)
	}
	seen := map[string]bool{}
	for id, tag := range qs.TagIDs {
		if seen[id] {
			t.Errorf("duplicate question id %q", id)
		}
		seen[id] = true
		if !strings.HasPrefix(id, jevQTagPrefix) {
			t.Errorf("tag question id %q lacks the prefix", id)
		}
		if qs.Questions[id].Type != "noul" {
			t.Errorf("tag question %q type = %q, want noul", id, qs.Questions[id].Type)
		}
		if !strings.Contains(qs.Questions[id].Instructions, tag) {
			t.Errorf("tag question %q instructions must name the tag %q", id, tag)
		}
	}
	// Score questions carry their ordered levels; choice carries options.
	if got := qs.Questions[jevQSignificance].Criteria.([]string); len(got) != 8 {
		t.Errorf("significance levels = %d, want 8", len(got))
	}
	if got := qs.Questions[jevQNowDirect].Criteria.(map[string]string); len(got) != 6 {
		t.Errorf("affected options = %d, want 6", len(got))
	}
	// No tags → no tag questions.
	if qs := buildJevQuestionSet(nil); len(qs.TagIDs) != 0 || len(qs.Questions) != 7 {
		t.Errorf("no-tag set = %d questions, want 7", len(qs.Questions))
	}
}

// --- extraction ---

func TestExtractJevEvaluation(t *testing.T) {
	qs := buildJevQuestionSet([]string{"cloud", "go"})
	var resp llm.JevResponse
	if err := json.Unmarshal([]byte(jevStubResponse), &resp); err != nil {
		t.Fatalf("unmarshal fixture: %v", err)
	}
	ev, err := extractJevEvaluation(&resp, qs)
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	// Expected values over the distributions.
	if !approx(ev.Metrics.Significance, 0.525) { // 0.25*0 + 0.75*0.7
		t.Errorf("significance = %v, want 0.525", ev.Metrics.Significance)
	}
	if ev.Metrics.Negativity != 0.4 {
		t.Errorf("negativity = %v, want 0.4", ev.Metrics.Negativity)
	}
	if ev.Metrics.Relevance != 0.6 { // p(level 2)=1 → value 0.6
		t.Errorf("relevance = %v, want 0.6", ev.Metrics.Relevance)
	}
	if ev.Metrics.NowDirect != 1 { // p(millions)=1 → 1 million
		t.Errorf("now_direct = %v, want 1", ev.Metrics.NowDirect)
	}
	if ev.Metrics.NowIndirect != 0 || ev.Metrics.FutureDirect != 0 || ev.Metrics.FutureIndirect != 0 {
		t.Errorf("other affected = %+v, want zeros", ev.Metrics)
	}
	// Confidence = min across confidence-bearing answers (0.8, 0.6, 0.9).
	if ev.Confidence != 0.6 {
		t.Errorf("confidence = %v, want 0.6 (min)", ev.Confidence)
	}
	// Tags: cloud p=0.9 applied, go p=0.2 not.
	if len(ev.Tags) != 1 || ev.Tags[0] != "cloud" {
		t.Errorf("tags = %v, want [cloud]", ev.Tags)
	}
	if len(ev.Decisions) == 0 {
		t.Error("decisions must retain the raw distributions")
	}
}

func TestExtractJevEvaluationFallbacks(t *testing.T) {
	qs := buildJevQuestionSet(nil)
	// No probabilities: the score index interpolates over the values;
	// the choice argmax maps through the option values; no confidence
	// anywhere → default 1.0.
	resp := &llm.JevResponse{Answers: map[string]llm.JevAnswer{
		jevQSignificance: {Type: "score", Score: floatPtr(2.5)}, // between low(0.2) and moderate(0.3)
		jevQNegativity:   {Type: "noul", Noul: floatPtr(0.25)},
		jevQNowDirect:    {Type: "choice", Choice: "billions"},
	}}
	ev, err := extractJevEvaluation(resp, qs)
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if ev.Metrics.Significance != 0.25 {
		t.Errorf("significance = %v, want 0.25 (interpolated index 2.5)", ev.Metrics.Significance)
	}
	if ev.Metrics.NowDirect != 1000 {
		t.Errorf("now_direct = %v, want 1000 (billions argmax)", ev.Metrics.NowDirect)
	}
	if ev.Confidence != 1.0 {
		t.Errorf("confidence = %v, want the 1.0 default", ev.Confidence)
	}
	// Nil response → error, not a panic.
	if _, err := extractJevEvaluation(nil, qs); err == nil {
		t.Error("nil response must error")
	}
}

func floatPtr(v float64) *float64 { return &v }

// approx reports whether a and b are within 1e-9 (expected-value arithmetic
// is float64; exact equality is too strict for assertions).
func approx(a, b float64) bool {
	d := a - b
	return d < 1e-9 && d > -1e-9
}

// --- store ---

func TestStoreJevClassification(t *testing.T) {
	p, d, noteID, ids := classifyFixture(t)
	_ = p
	_ = noteID
	itemID := ids[0]

	ev := &jevEvaluation{
		Metrics: evalMetrics{
			Significance: 0.525, Negativity: 0.4, Relevance: 0.6,
			NowDirect: 1, NowIndirect: 0, FutureDirect: 0, FutureIndirect: 0,
		},
		Confidence: 0.6,
		Tags:       []string{"cloud"},
		Decisions:  json.RawMessage(`{"significance":{"probabilities":{"0":0.25}}}`),
	}
	// Pre-existing LLM judging: reflection + old tags must be overwritten
	// (the current judge owns the columns).
	if _, err := d.Exec(`UPDATE ct_rss_items SET reflection = 'old reflection', tags_json = '["old"]',
		judge = 'llm', confidence = 1.0, prompt_note_id = 7, classify_status = 'done' WHERE id = ?`, itemID); err != nil {
		t.Fatalf("prime item: %v", err)
	}

	scoring := defaultScoring()
	if err := storeJevClassification(d.DB, itemID, ev, scoring, 0.5); err != nil {
		t.Fatalf("storeJevClassification: %v", err)
	}

	var judge, reflection, tagsJSON, decisions string
	var confidence, points, sig float64
	var evaluated, promptNoteID int
	var status string
	if err := d.QueryRow(`SELECT judge, confidence, reflection, tags_json, decisions_json,
		points, significance, evaluated, prompt_note_id, classify_status
		FROM ct_rss_items WHERE id = ?`, itemID).
		Scan(&judge, &confidence, &reflection, &tagsJSON, &decisions, &points, &sig, &evaluated, &promptNoteID, &status); err != nil {
		t.Fatalf("read back: %v", err)
	}
	if judge != "jev" {
		t.Errorf("judge = %q, want jev", judge)
	}
	if confidence != 0.6 {
		t.Errorf("confidence = %v, want 0.6", confidence)
	}
	if reflection != "" {
		t.Errorf("reflection = %q, want cleared (Jev generates no text)", reflection)
	}
	if tagsJSON != `["cloud"]` {
		t.Errorf("tags_json = %s, want the vocabulary tags", tagsJSON)
	}
	if decisions == "" {
		t.Error("decisions_json must retain the raw distributions")
	}
	if promptNoteID != 0 {
		t.Errorf("prompt_note_id = %d, want 0 (code-owned question set)", promptNoteID)
	}
	if evaluated != 1 || status != "done" {
		t.Errorf("evaluated=%d status=%q, want 1/done", evaluated, status)
	}
	wantPoints := computePoints(ev.Metrics, scoring, 0.5, 0.6)
	if points != wantPoints {
		t.Errorf("points = %v, want %v (formula with conf)", points, wantPoints)
	}
	if sig != 0.525 {
		t.Errorf("significance = %v, want 0.525", sig)
	}
}

// --- drain & judge selection ---

// TestClassifyDrainJevPath pins the full Jev drain against the stub: judge
// resolution, one Decide per item, expected values stored, vocabulary tags,
// and the judge columns.
func TestClassifyDrainJevPath(t *testing.T) {
	allowPrivateLLMHosts(t)
	stubURL, calls := jevStub(t, jevStubResponse)

	p, d, noteID, ids := classifyFixture(t)
	setupJevBinding(t, d, stubURL)
	setNoteBody(t, d, noteID, "judge: jev\ntag: cloud\ntag: go")

	n := classifyPendingItems(d.DB, noteID, Config{AutoClassify: true})
	if n != 2 {
		t.Fatalf("processed = %d, want 2", n)
	}
	if *calls != 2 {
		t.Errorf("jev calls = %d, want 2 (one Decide per item)", *calls)
	}
	for _, id := range ids {
		var judge, tagsJSON, status string
		var confidence, sig float64
		if err := d.QueryRow(`SELECT judge, confidence, significance, tags_json, classify_status
			FROM ct_rss_items WHERE id = ?`, id).
			Scan(&judge, &confidence, &sig, &tagsJSON, &status); err != nil {
			t.Fatalf("read item %d: %v", id, err)
		}
		if judge != "jev" || status != "done" {
			t.Errorf("item %d: judge=%q status=%q, want jev/done", id, judge, status)
		}
		if !approx(sig, 0.525) || confidence != 0.6 {
			t.Errorf("item %d: sig=%v conf=%v, want 0.525/0.6", id, sig, confidence)
		}
		if tagsJSON != `["cloud"]` {
			t.Errorf("item %d: tags = %s, want [cloud] (go p=0.2 not applied)", id, tagsJSON)
		}
	}
	_ = p
}

// TestClassifyDrainJudgeSelection pins the judge matrix: llm always uses the
// chat classifier; auto/jev without a resolvable binding fall back to it;
// a high_private reader refuses Jev and falls back.
func TestClassifyDrainJudgeSelection(t *testing.T) {
	allowPrivateLLMHosts(t)
	stubURL, calls := jevStub(t, jevStubResponse)

	// A canned LLM classification reply for the fallback path.
	const llmReply = `{"evaluationReflectionParagraph":"r","significance":0.9,"negativity":0.1,"personalRelevance":0.9,"tags":["llm"]}`

	cases := []struct {
		name      string
		body      string
		binding   bool
		private   bool
		wantJev   bool
		wantJudge string
	}{
		{"llm ignores the binding", "judge: llm", true, false, false, "llm"},
		{"auto without binding falls back", "judge: auto", false, false, false, "llm"},
		{"jev without binding falls back", "judge: jev", false, false, false, "llm"},
		{"auto with binding uses jev", "judge: auto", true, false, true, "jev"},
		{"private reader refuses jev", "judge: jev", true, true, false, "llm"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, d, noteID, ids := classifyFixture(t)
			_ = p
			if tc.binding {
				setupJevBinding(t, d, stubURL)
			}
			setNoteBody(t, d, noteID, tc.body)
			if tc.private {
				if _, err := d.Exec(`UPDATE notes SET high_private = 1 WHERE id = ?`, noteID); err != nil {
					t.Fatalf("mark private: %v", err)
				}
			}
			stubSeqClassifier(t, []string{llmReply, llmReply}, nil)
			before := *calls
			n := classifyPendingItems(d.DB, noteID, Config{AutoClassify: true})
			if n != 2 {
				t.Fatalf("processed = %d, want 2", n)
			}
			jevCalls := *calls - before
			if tc.wantJev && jevCalls != 2 {
				t.Errorf("jev calls = %d, want 2", jevCalls)
			}
			if !tc.wantJev && jevCalls != 0 {
				t.Errorf("jev calls = %d, want 0 (LLM fallback)", jevCalls)
			}
			var judge string
			if err := d.QueryRow(`SELECT judge FROM ct_rss_items WHERE id = ?`, ids[0]).Scan(&judge); err != nil {
				t.Fatalf("read judge: %v", err)
			}
			if judge != tc.wantJudge {
				t.Errorf("judge = %q, want %q", judge, tc.wantJudge)
			}
		})
	}
}

// TestClassifyDrainJevError pins the error handling: a failing Jev endpoint
// error-statuses the item (retried on the next refresh) instead of losing it.
// A 401 is used (non-retryable) so the test stays fast — the 429/529 backoff
// policy itself is pinned in internal/llm's jev tests.
func TestClassifyDrainJevError(t *testing.T) {
	allowPrivateLLMHosts(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprint(w, `{"error":"bad key"}`)
	}))
	defer srv.Close()

	p, d, noteID, ids := classifyFixture(t)
	_ = p
	setupJevBinding(t, d, srv.URL)
	setNoteBody(t, d, noteID, "judge: jev")

	n := classifyPendingItems(d.DB, noteID, Config{AutoClassify: true})
	if n != 2 {
		t.Fatalf("processed = %d, want 2 (errors count as processed)", n)
	}
	for _, id := range ids {
		var status, errMsg string
		if err := d.QueryRow(`SELECT classify_status, classify_error FROM ct_rss_items WHERE id = ?`, id).
			Scan(&status, &errMsg); err != nil {
			t.Fatalf("read item: %v", err)
		}
		if status != "error" || errMsg == "" {
			t.Errorf("item %d: status=%q error=%q, want error + message", id, status, errMsg)
		}
	}
}

// --- migration ---

// TestJevItemColumnsMigration pins the schema upgrade: a pre-v2 items table
// gains decisions_json/confidence/judge with defaults, preserving rows.
func TestJevItemColumnsMigration(t *testing.T) {
	p := notetype.Registry[PluginID].(*Plugin)
	d := plugintest.DB(t, p)
	noteID := plugintest.CreateNote(t, d, "Reader", p)

	if _, err := d.Exec(`DROP TABLE ct_rss_items`); err != nil {
		t.Fatalf("drop: %v", err)
	}
	// The pre-Jev layout (everything except the three judge columns).
	if _, err := d.Exec(`
		CREATE TABLE ct_rss_items (
			id INTEGER PRIMARY KEY AUTOINCREMENT, feed_id INTEGER NOT NULL,
			item_key TEXT NOT NULL, title TEXT NOT NULL, url TEXT NOT NULL DEFAULT '',
			author TEXT NOT NULL DEFAULT '', published_at TEXT NOT NULL DEFAULT '',
			fetched_at TEXT NOT NULL, prompt_note_id INTEGER NOT NULL DEFAULT 0,
			feed_content TEXT NOT NULL DEFAULT '', full_content TEXT NOT NULL DEFAULT '',
			full_status TEXT NOT NULL DEFAULT 'none', category TEXT NOT NULL DEFAULT '',
			summary TEXT NOT NULL DEFAULT '', tags_json TEXT NOT NULL DEFAULT '[]',
			quality INTEGER NOT NULL DEFAULT 0, significance REAL NOT NULL DEFAULT 0,
			negativity REAL NOT NULL DEFAULT 0, personal_relevance REAL NOT NULL DEFAULT 0,
			affected_now_direct REAL NOT NULL DEFAULT 0, affected_now_indirect REAL NOT NULL DEFAULT 0,
			affected_future_direct REAL NOT NULL DEFAULT 0, affected_future_indirect REAL NOT NULL DEFAULT 0,
			reflection TEXT NOT NULL DEFAULT '', points REAL NOT NULL DEFAULT 0,
			evaluated INTEGER NOT NULL DEFAULT 0, summary_json TEXT NOT NULL DEFAULT '',
			summary_status TEXT NOT NULL DEFAULT '', summary_error TEXT NOT NULL DEFAULT '',
			classify_status TEXT NOT NULL DEFAULT 'pending', classify_error TEXT NOT NULL DEFAULT '',
			penalty_score REAL NOT NULL DEFAULT 0, penalty_json TEXT NOT NULL DEFAULT '[]',
			banned INTEGER NOT NULL DEFAULT 0, state TEXT NOT NULL DEFAULT 'new',
			saved_note_id INTEGER NOT NULL DEFAULT 0,
			FOREIGN KEY(feed_id) REFERENCES ct_rss_feeds(id) ON DELETE CASCADE,
			UNIQUE(feed_id, item_key)
		)`); err != nil {
		t.Fatalf("create pre-v2 table: %v", err)
	}
	var feedID int64
	if _, err := d.Exec(`INSERT INTO ct_rss_feeds (note_id, url) VALUES (?, 'https://a.example/rss')`, noteID); err != nil {
		t.Fatalf("insert feed: %v", err)
	}
	if err := d.QueryRow(`SELECT id FROM ct_rss_feeds WHERE note_id = ?`, noteID).Scan(&feedID); err != nil {
		t.Fatalf("feed id: %v", err)
	}
	if _, err := d.Exec(`INSERT INTO ct_rss_items (feed_id, item_key, title, fetched_at) VALUES (?, 'k', 'T', ?)`, feedID, nowStr()); err != nil {
		t.Fatalf("insert legacy item: %v", err)
	}

	if err := p.InitSchema(d.DB); err != nil {
		t.Fatalf("InitSchema upgrade: %v", err)
	}
	if err := p.InitSchema(d.DB); err != nil {
		t.Fatalf("InitSchema idempotent: %v", err)
	}
	var judge, decisions string
	var confidence float64
	if err := d.QueryRow(`SELECT judge, confidence, decisions_json FROM ct_rss_items WHERE feed_id = ?`, feedID).
		Scan(&judge, &confidence, &decisions); err != nil {
		t.Fatalf("select upgraded row: %v", err)
	}
	if judge != "llm" || confidence != 1.0 || decisions != "" {
		t.Errorf("defaults = judge %q conf %v decisions %q, want llm/1.0/''", judge, confidence, decisions)
	}
}

// --- reapply_rules on jev-judged rows ---

func TestReapplyRulesUsesStoredConfidence(t *testing.T) {
	p, d, noteID, ids := classifyFixture(t)
	itemID := ids[0]
	// A jev-judged row whose formula leans on conf: points must recompute
	// from the STORED confidence (0.5), not a hardcoded 1.0.
	if _, err := d.Exec(`UPDATE ct_rss_items SET judge = 'jev', confidence = 0.5,
		significance = 0.5, evaluated = 1, classify_status = 'done' WHERE id = ?`, itemID); err != nil {
		t.Fatalf("prime item: %v", err)
	}
	setNoteBody(t, d, noteID, "formula: 10*conf")

	out, err := actionReapplyRules(d.DB, noteID)
	if err != nil {
		t.Fatalf("reapply_rules: %v", err)
	}
	if out.(map[string]any)["applied"] != 2 {
		t.Errorf("applied = %v, want 2", out.(map[string]any)["applied"])
	}
	var points float64
	if err := d.QueryRow(`SELECT points FROM ct_rss_items WHERE id = ?`, itemID).Scan(&points); err != nil {
		t.Fatalf("read points: %v", err)
	}
	if points != 5.0 {
		t.Errorf("points = %v, want 5.0 (10*conf with stored conf 0.5)", points)
	}
	_ = p
}

// --- view exposure ---

func TestViewExposesJevScoring(t *testing.T) {
	allowPrivateLLMHosts(t)
	stubURL, _ := jevStub(t, jevStubResponse)

	p, d, noteID, ids := classifyFixture(t)
	setupJevBinding(t, d, stubURL)
	setNoteBody(t, d, noteID, "judge: jev\nformula: 10*sig")

	// Judge the item on the Jev path first so the row carries jev columns.
	stubSeqClassifier(t, nil, nil) // unused on the jev path
	if n := classifyPendingItems(d.DB, noteID, Config{AutoClassify: true}); n != 2 {
		t.Fatalf("processed = %d, want 2", n)
	}

	view, err := p.BuildView(context.Background(), d.DB, 0, noteID)
	if err != nil {
		t.Fatalf("BuildView: %v", err)
	}
	v := view.(*View)
	if v.Scoring.Judge != "jev" {
		t.Errorf("scoring.judge = %q, want jev", v.Scoring.Judge)
	}
	if v.Scoring.JudgeRequested != "jev" {
		t.Errorf("scoring.judge_requested = %q, want jev", v.Scoring.JudgeRequested)
	}
	if !v.Scoring.Jev.Configured || v.Scoring.Jev.Model == "" {
		t.Errorf("scoring.jev = %+v, want configured with a model", v.Scoring.Jev)
	}
	if v.Scoring.Formula != "10*sig" || !v.Scoring.Custom {
		t.Errorf("scoring formula = %q custom=%v", v.Scoring.Formula, v.Scoring.Custom)
	}
	if len(v.Items) == 0 {
		t.Fatalf("no items in view")
	}
	it := v.Items[0]
	if it.Judge != "jev" || it.Confidence != 0.6 {
		t.Errorf("item judge/confidence = %q/%v, want jev/0.6", it.Judge, it.Confidence)
	}
	_ = ids

	// Without a resolvable binding, judge: jev degrades to llm WITH a
	// warning explaining why.
	p2, d2, noteID2, _ := classifyFixture(t)
	setNoteBody(t, d2, noteID2, "judge: jev")
	view2, err := p2.BuildView(context.Background(), d2.DB, 0, noteID2)
	if err != nil {
		t.Fatalf("BuildView 2: %v", err)
	}
	v2 := view2.(*View)
	if v2.Scoring.Judge != "llm" {
		t.Errorf("fallback scoring.judge = %q, want llm", v2.Scoring.Judge)
	}
	if v2.Scoring.Jev.Configured {
		t.Error("fallback scoring.jev must not be configured")
	}
	if !strings.Contains(v2.Scoring.Jev.Warning, "jev") {
		t.Errorf("fallback warning = %q, want an explanation", v2.Scoring.Jev.Warning)
	}
}

// TestGetItemExposesJevDecisions pins the get_item response: judge,
// confidence, and the raw decisions travel with the article detail.
func TestGetItemExposesJevDecisions(t *testing.T) {
	p, d, noteID, ids := classifyFixture(t)
	itemID := ids[0]
	if _, err := d.Exec(`UPDATE ct_rss_items SET judge = 'jev', confidence = 0.6,
		decisions_json = '{"significance":{"probabilities":{"0":1}}}', evaluated = 1,
		classify_status = 'done' WHERE id = ?`, itemID); err != nil {
		t.Fatalf("prime item: %v", err)
	}
	out, err := actionGetItem(d.DB, noteID, json.RawMessage(fmt.Sprintf(`{"item_id":%d}`, itemID)))
	if err != nil {
		t.Fatalf("get_item: %v", err)
	}
	detail := out.(*ArticleDetail)
	if detail.Judge != "jev" || detail.Confidence != 0.6 {
		t.Errorf("judge/confidence = %q/%v", detail.Judge, detail.Confidence)
	}
	if len(detail.Decisions) == 0 || !strings.Contains(string(detail.Decisions), "significance") {
		t.Errorf("decisions = %s", detail.Decisions)
	}
	_ = p
	_ = noteID
}
