package rss

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/pkg/notetype"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
)

// enqueueRecorder captures job enqueues made by actions.
type enqueueRecorder struct {
	calls []struct {
		pluginID string
		jobName  string
		payload  []byte
	}
	returnID int64
}

func (r *enqueueRecorder) enqueue(pluginID, jobName string, payload []byte) (int64, error) {
	r.calls = append(r.calls, struct {
		pluginID string
		jobName  string
		payload  []byte
	}{pluginID, jobName, payload})
	r.returnID++
	return r.returnID, nil
}

func installEnqueue(t *testing.T, p *Plugin) *enqueueRecorder {
	t.Helper()
	rec := &enqueueRecorder{}
	p.SetJobEnqueueFunc(rec.enqueue)
	t.Cleanup(func() { p.SetJobEnqueueFunc(nil) })
	return rec
}

// readerFixture creates a reader with one feed and one item; returns p, db, note, feedID, itemID.
func readerFixture(t *testing.T, itemContent string) (*Plugin, *db.DB, int64, int64, int64) {
	p := notetype.Registry[PluginID].(*Plugin)
	d := plugintest.DB(t, p)
	noteID := plugintest.CreateNote(t, d, "Reader", p)

	tx, _ := d.Begin()
	if err := p.SaveConfig(context.Background(), tx, 0, noteID,
		json.RawMessage(`{"feeds":[{"url":"https://a.example/rss","name":"Feed A","enabled":true}]}`)); err != nil {
		_ = tx.Rollback()
		t.Fatalf("SaveConfig: %v", err)
	}
	_ = tx.Commit()

	var feedID int64
	if err := d.QueryRow(`SELECT id FROM ct_rss_feeds WHERE note_id = ?`, noteID).Scan(&feedID); err != nil {
		t.Fatalf("load feed: %v", err)
	}
	res, err := d.Exec(
		`INSERT INTO ct_rss_items (feed_id, item_key, title, url, author, fetched_at, feed_content, category, summary, quality, tags_json, classify_status)
		 VALUES (?, 'k1', 'The Article Title', 'https://example.com/article', 'An Author', ?, ?, 'Tech', 'A fine summary.', 8, '["a","b"]', 'done')`,
		feedID, nowStr(), itemContent,
	)
	if err != nil {
		t.Fatalf("insert item: %v", err)
	}
	itemID, _ := res.LastInsertId()
	return p, d, noteID, feedID, itemID
}

func TestSaveAsNoteAction(t *testing.T) {
	p, d, noteID, _, itemID := readerFixture(t, "The full article body text.")
	rec := installEnqueue(t, p)

	res, err := p.HandleAction(context.Background(), d.DB, 0, noteID, "save_as_note",
		json.RawMessage(`{"item_id":`+itoa(itemID)+`}`))
	if err != nil {
		t.Fatalf("save_as_note: %v", err)
	}
	m, ok := res.(map[string]any)
	if !ok {
		t.Fatalf("result type: %#v", res)
	}
	newNoteID, _ := m["note_id"].(int64)
	if newNoteID <= 0 {
		t.Fatalf("note_id missing: %#v", m)
	}

	// Note created under the reader with the article as body.
	var title, noteType string
	var parent int64
	if err := d.QueryRow(
		`SELECT title, type, parent_id FROM notes WHERE id = ?`, newNoteID,
	).Scan(&title, &noteType, &parent); err != nil {
		t.Fatalf("load note: %v", err)
	}
	if title != "The Article Title" || noteType != "standard" || parent != noteID {
		t.Errorf("note wrong: title=%q type=%q parent=%d", title, noteType, parent)
	}
	var body string
	if err := d.QueryRow(
		`SELECT body FROM updates WHERE note_id = ? ORDER BY id DESC LIMIT 1`, newNoteID,
	).Scan(&body); err != nil {
		t.Fatalf("load body: %v", err)
	}
	for _, want := range []string{"The Article Title", "Feed A", "The full article body text.", "Open original"} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q: %q", want, body)
		}
	}
	// The old summary column is discarded from the pipeline: it must NOT
	// render into the saved note anymore (the fixture row carries one).
	if strings.Contains(body, "A fine summary.") {
		t.Errorf("body contains the discarded old summary: %q", body)
	}

	// Item updated: saved_note_id, state read.
	var savedNote int64
	var state string
	if err := d.QueryRow(
		`SELECT saved_note_id, state FROM ct_rss_items WHERE id = ?`, itemID,
	).Scan(&savedNote, &state); err != nil {
		t.Fatalf("load item: %v", err)
	}
	if savedNote != newNoteID || state != "read" {
		t.Errorf("item not marked: saved=%d state=%q", savedNote, state)
	}

	// Embedding job enqueued for the new note.
	var sawVSS bool
	for _, c := range rec.calls {
		if c.pluginID == "_system" && c.jobName == "vss_index" {
			var pl struct {
				NoteID int64 `json:"note_id"`
			}
			_ = json.Unmarshal(c.payload, &pl)
			if pl.NoteID == newNoteID {
				sawVSS = true
			}
		}
	}
	if !sawVSS {
		t.Errorf("vss_index not enqueued for note %d: %+v", newNoteID, rec.calls)
	}

	// Idempotent: second call points at the same note without creating more.
	res, err = p.HandleAction(context.Background(), d.DB, 0, noteID, "save_as_note",
		json.RawMessage(`{"item_id":`+itoa(itemID)+`}`))
	if err != nil {
		t.Fatalf("second save_as_note: %v", err)
	}
	m2, _ := res.(map[string]any)
	secondID, _ := m2["note_id"].(int64)
	if secondID != newNoteID {
		t.Errorf("second save created %d, want same %d", secondID, newNoteID)
	}
	var noteCount int
	_ = d.QueryRow(`SELECT COUNT(*) FROM notes WHERE parent_id = ?`, noteID).Scan(&noteCount)
	if noteCount != 1 {
		t.Errorf("child notes = %d, want 1", noteCount)
	}
}

func TestRefreshActionEnqueuesJob(t *testing.T) {
	p, d, noteID, _, _ := readerFixture(t, "content")
	rec := installEnqueue(t, p)

	res, err := p.HandleAction(context.Background(), d.DB, 0, noteID, "refresh", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("refresh action: %v", err)
	}
	m, ok := res.(map[string]any)
	if !ok {
		t.Fatalf("result: %#v", res)
	}
	if runID, _ := m["run_id"].(int64); runID <= 0 {
		t.Errorf("run_id = %v", m["run_id"])
	}
	if len(rec.calls) != 1 {
		t.Fatalf("enqueue calls = %d, want 1", len(rec.calls))
	}
	c := rec.calls[0]
	if c.pluginID != PluginID || c.jobName != JobRefreshFeeds {
		t.Errorf("wrong job: %s/%s", c.pluginID, c.jobName)
	}
	var pl struct {
		NoteID int64 `json:"note_id"`
		Force  bool  `json:"force"`
	}
	if err := json.Unmarshal(c.payload, &pl); err != nil {
		t.Fatalf("payload: %v", err)
	}
	if pl.NoteID != noteID || !pl.Force {
		t.Errorf("payload wrong: %+v (want note %d force)", pl, noteID)
	}
}

func mustGetItem(t *testing.T, p *Plugin, d *db.DB, noteID, itemID int64) *ArticleDetail {
	t.Helper()
	res, err := p.HandleAction(context.Background(), d.DB, 0, noteID, "get_item",
		json.RawMessage(`{"item_id":`+itoa(itemID)+`}`))
	if err != nil {
		t.Fatalf("get_item %d: %v", itemID, err)
	}
	it, ok := res.(*ArticleDetail)
	if !ok {
		t.Fatalf("get_item result type: %#v", res)
	}
	return it
}

func TestGetItemAction(t *testing.T) {
	p, d, noteID, _, itemID := readerFixture(t, "Feed snippet text.")

	// Extracted content present → preferred over the feed snippet.
	if _, err := d.Exec(
		`UPDATE ct_rss_items SET full_content = 'The extracted article body.',
		full_status = 'fetched', published_at = '2026-06-01T00:00:00Z' WHERE id = ?`,
		itemID,
	); err != nil {
		t.Fatalf("update item: %v", err)
	}

	it := mustGetItem(t, p, d, noteID, itemID)
	if it.Content != "The extracted article body." || it.ContentSource != "extracted" {
		t.Errorf("content = %q source = %q, want extracted body", it.Content, it.ContentSource)
	}
	if it.Title != "The Article Title" || it.FeedName != "Feed A" ||
		it.Author != "An Author" || it.URL != "https://example.com/article" {
		t.Errorf("meta wrong: %+v", it)
	}
	if it.Category != "Tech" || it.Summary != "A fine summary." || it.Quality != 8 {
		t.Errorf("classification wrong: %+v", it)
	}
	if len(it.Tags) != 2 || it.Tags[0] != "a" || it.Tags[1] != "b" {
		t.Errorf("tags = %#v", it.Tags)
	}
	if it.ClassifyStatus != "done" || it.State != "new" || it.FullStatus != "fetched" {
		t.Errorf("status wrong: classify=%q state=%q full=%q", it.ClassifyStatus, it.State, it.FullStatus)
	}
	if it.PublishedAt != "2026-06-01T00:00:00Z" || it.FetchedAt == "" {
		t.Errorf("dates wrong: published=%q fetched=%q", it.PublishedAt, it.FetchedAt)
	}
	if it.Banned || it.SavedNoteID != 0 || it.ID != itemID {
		t.Errorf("flags wrong: %+v", it)
	}
	// penalty must round-trip as valid JSON.
	var penalty []map[string]any
	if err := json.Unmarshal(it.Penalty, &penalty); err != nil {
		t.Errorf("penalty not valid JSON: %v", err)
	}

	// No extracted content → falls back to the feed-provided snippet.
	if _, err := d.Exec(`UPDATE ct_rss_items SET full_content = '', full_status = 'failed' WHERE id = ?`, itemID); err != nil {
		t.Fatalf("clear full_content: %v", err)
	}
	if it := mustGetItem(t, p, d, noteID, itemID); it.Content != "Feed snippet text." || it.ContentSource != "feed" {
		t.Errorf("fallback content = %q source = %q", it.Content, it.ContentSource)
	}

	// No content at all → empty content and source: the UI shows the
	// external link instead.
	if _, err := d.Exec(`UPDATE ct_rss_items SET feed_content = '' WHERE id = ?`, itemID); err != nil {
		t.Fatalf("clear feed_content: %v", err)
	}
	if it := mustGetItem(t, p, d, noteID, itemID); it.Content != "" || it.ContentSource != "" {
		t.Errorf("empty content = %q source = %q", it.Content, it.ContentSource)
	}

	// Rejected items stay viewable (shown dimmed, but readable).
	if _, err := d.Exec(`UPDATE ct_rss_items SET banned = 1, state = 'rejected' WHERE id = ?`, itemID); err != nil {
		t.Fatalf("reject item: %v", err)
	}
	if it := mustGetItem(t, p, d, noteID, itemID); !it.Banned || it.State != "rejected" {
		t.Errorf("rejected item flags: %+v", it)
	}
}

func TestGetItemActionIsolationAndErrors(t *testing.T) {
	p, d, noteID, _, _ := readerFixture(t, "content")

	// A second reader with its own feed and item: must not be reachable
	// through the first reader's note.
	note2 := plugintest.CreateNote(t, d, "Reader 2", p)
	res, err := d.Exec(
		`INSERT INTO ct_rss_feeds (note_id, url, name) VALUES (?, 'https://b.example/rss', 'Feed B')`,
		note2,
	)
	if err != nil {
		t.Fatalf("insert feed 2: %v", err)
	}
	feed2, _ := res.LastInsertId()
	res, err = d.Exec(
		`INSERT INTO ct_rss_items (feed_id, item_key, title, fetched_at) VALUES (?, 'other', 'Other reader item', ?)`,
		feed2, nowStr(),
	)
	if err != nil {
		t.Fatalf("insert item 2: %v", err)
	}
	item2, _ := res.LastInsertId()

	if _, err := p.HandleAction(context.Background(), d.DB, 0, noteID, "get_item",
		json.RawMessage(`{"item_id":`+itoa(item2)+`}`)); err == nil {
		t.Errorf("get_item reached across readers: item %d via note %d", item2, noteID)
	}
	// ...but the owning reader can read it.
	if it := mustGetItem(t, p, d, note2, item2); it.Title != "Other reader item" || it.FeedName != "Feed B" {
		t.Errorf("owning reader got wrong item: %+v", it)
	}

	// Unknown item id.
	if _, err := p.HandleAction(context.Background(), d.DB, 0, noteID, "get_item",
		json.RawMessage(`{"item_id":999999}`)); err == nil {
		t.Errorf("get_item unknown id: expected error")
	}
	// Invalid / missing item_id.
	for _, bad := range []string{`{}`, `{"item_id":0}`, `not-json`} {
		if _, err := p.HandleAction(context.Background(), d.DB, 0, noteID, "get_item",
			json.RawMessage(bad)); err == nil {
			t.Errorf("get_item params %q: expected error", bad)
		}
	}
}

func TestHandleActionReapplyRulesDispatch(t *testing.T) {
	p, d, noteID, _, itemID := readerFixture(t, "a webinar about webinars")

	// Rules are typed into the reader's body; reapply must flow through the
	// HandleAction dispatch (the manifest declares this route).
	setNoteBody(t, d, noteID, "webinar: 6\nthreshold: 8\n")

	res, err := p.HandleAction(context.Background(), d.DB, 0, noteID, "reapply_rules",
		json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("reapply_rules dispatch: %v", err)
	}
	m, ok := res.(map[string]any)
	if !ok || m["applied"] != 1 {
		t.Fatalf("reapply_rules result: %#v", res)
	}
	if th, _ := m["threshold"].(float64); th != 8 {
		t.Errorf("threshold = %v, want 8", m["threshold"])
	}
	if mp, _ := m["min_points"].(float64); mp != defaultMinPoints {
		t.Errorf("min_points = %v, want default %v", m["min_points"], defaultMinPoints)
	}
	var score, points float64
	if err := d.QueryRow(`SELECT penalty_score, points FROM ct_rss_items WHERE id = ?`, itemID).Scan(&score, &points); err != nil {
		t.Fatalf("load item: %v", err)
	}
	if score != 12 { // "webinar" × 2 occurrences × 6 points
		t.Errorf("penalty_score = %v, want 12", score)
	}
	// Zero-metrics + heavy penalty → floored at 0 points.
	if points != 0 {
		t.Errorf("points = %v, want 0 (floored)", points)
	}
}

// TestReapplyRulesCustomFormulaRescores pins the reapply_rules scoring
// contract: a `formula:` edit re-scores already-evaluated items from their
// STORED metrics (no LLM call) and subtracts the freshly applied rule
// penalties — exactly what actionReapplyRules' doc comment promises.
func TestReapplyRulesCustomFormulaRescores(t *testing.T) {
	p, d, noteID, _, itemID := readerFixture(t, "a webinar about webinars")

	// Stored evaluation metrics (as the classify drain would have written).
	if _, err := d.Exec(`UPDATE ct_rss_items SET
		significance = 0.7, negativity = 0.2, personal_relevance = 0.6,
		affected_now_direct = 3.2, affected_now_indirect = 40,
		affected_future_direct = 120.5, affected_future_indirect = 2000,
		evaluated = 1 WHERE id = ?`, itemID); err != nil {
		t.Fatalf("set metrics: %v", err)
	}

	// Custom formula over the stored relevance + a penalty rule ("webinar"
	// occurs twice in the content → 2 x 2 = 4 penalty points).
	setNoteBody(t, d, noteID, "formula: 10*rel - penalty\nwebinar: 2\n")

	res, err := p.HandleAction(context.Background(), d.DB, 0, noteID, "reapply_rules",
		json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("reapply_rules: %v", err)
	}
	if m, ok := res.(map[string]any); !ok || m["applied"] != 1 {
		t.Fatalf("reapply_rules result: %#v", res)
	}

	var penalty, points float64
	if err := d.QueryRow(`SELECT penalty_score, points FROM ct_rss_items WHERE id = ?`, itemID).Scan(&penalty, &points); err != nil {
		t.Fatalf("load item: %v", err)
	}
	if penalty != 4 {
		t.Errorf("penalty_score = %v, want 4 (2 occurrences x 2)", penalty)
	}
	// 10 x 0.6 (stored personal_relevance) - 4 — zero metrics would floor
	// at 0, so this proves the stored metrics drove the re-score.
	if points != 2 {
		t.Errorf("points = %v, want 2 (10*0.6 - 4 from stored metrics)", points)
	}
}

func TestReclassifyAllAction(t *testing.T) {
	p, d, noteID, feedID, itemID := readerFixture(t, "content")
	rec := installEnqueue(t, p)

	// A second, already-classified item.
	if _, err := d.Exec(
		`INSERT INTO ct_rss_items (feed_id, item_key, title, fetched_at, feed_content, classify_status)
		 VALUES (?, 'k2', 'Second', ?, 'more', 'error')`, feedID, nowStr(),
	); err != nil {
		t.Fatalf("insert second: %v", err)
	}

	res, err := p.HandleAction(context.Background(), d.DB, 0, noteID, "reclassify_all",
		json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("reclassify_all: %v", err)
	}
	m, ok := res.(map[string]any)
	if !ok || m["reset"] != int64(2) {
		t.Fatalf("reclassify_all result: %#v", res)
	}

	// Every item is queued as pending with cleared errors.
	var pending int
	if err := d.QueryRow(
		`SELECT COUNT(*) FROM ct_rss_items WHERE classify_status = 'pending' AND classify_error = ''`,
	).Scan(&pending); err != nil {
		t.Fatalf("count pending: %v", err)
	}
	if pending != 2 {
		t.Errorf("pending = %d, want 2", pending)
	}

	// A refresh job is scheduled to drain the queue.
	if len(rec.calls) != 1 {
		t.Fatalf("enqueue calls = %d, want 1", len(rec.calls))
	}
	c := rec.calls[0]
	var pl struct {
		NoteID int64 `json:"note_id"`
		Force  bool  `json:"force"`
	}
	if err := json.Unmarshal(c.payload, &pl); err != nil {
		t.Fatalf("payload: %v", err)
	}
	if c.pluginID != PluginID || c.jobName != JobRefreshFeeds || pl.NoteID != noteID || !pl.Force {
		t.Errorf("enqueued = %+v (want force refresh of note %d)", c, noteID)
	}

	// Item states (starred etc.) survive the reset.
	var state string
	_ = d.QueryRow(`SELECT state FROM ct_rss_items WHERE id = ?`, itemID).Scan(&state)
	if state != "new" {
		t.Errorf("item state changed: %q", state)
	}
}

func TestEvaluateMissingAction(t *testing.T) {
	p, d, noteID, feedID, _ := readerFixture(t, "content")
	rec := installEnqueue(t, p)

	seed := func(key string, status string, evaluated int, sig float64) {
		t.Helper()
		if _, err := d.Exec(
			`INSERT INTO ct_rss_items (feed_id, item_key, title, fetched_at, feed_content,
			 classify_status, classify_error, evaluated, significance, points)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			feedID, key, key, nowStr(), "content",
			status, "", evaluated, sig, sig*10,
		); err != nil {
			t.Fatalf("seed %s: %v", key, err)
		}
	}
	seed("k2", "done", 1, 0.7) // evaluated → must stay untouched
	seed("k3", "done", 0, 0)   // legacy row → requeue
	seed("k4", "error", 0, 0)  // errored, no evaluation → requeue

	// Reader fixture item is 'done' but unevaluated (legacy shape) → requeue.
	res, err := p.HandleAction(context.Background(), d.DB, 0, noteID, "evaluate_missing",
		json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("evaluate_missing: %v", err)
	}
	m, ok := res.(map[string]any)
	if !ok {
		t.Fatalf("result type: %#v", res)
	}
	// k1 (legacy fixture), k3, k4 — NOT k2 (already evaluated).
	if m["reset"] != int64(3) {
		t.Fatalf("reset = %v, want 3", m["reset"])
	}

	var pending int
	if err := d.QueryRow(
		`SELECT COUNT(*) FROM ct_rss_items WHERE classify_status = 'pending'`,
	).Scan(&pending); err != nil {
		t.Fatalf("count pending: %v", err)
	}
	if pending != 3 {
		t.Errorf("pending = %d, want 3", pending)
	}

	// The evaluated row keeps its scores and its done status.
	var status string
	var sig, pts float64
	var evaluated int
	if err := d.QueryRow(
		`SELECT classify_status, significance, points, evaluated FROM ct_rss_items WHERE item_key = 'k2'`,
	).Scan(&status, &sig, &pts, &evaluated); err != nil {
		t.Fatalf("load k2: %v", err)
	}
	if status != "done" || sig != 0.7 || pts != 7 || evaluated != 1 {
		t.Errorf("evaluated item must be untouched: status=%q sig=%v pts=%v evaluated=%d", status, sig, pts, evaluated)
	}

	// A drain refresh was scheduled.
	if len(rec.calls) != 1 || rec.calls[0].jobName != JobRefreshFeeds {
		t.Fatalf("enqueue calls = %+v", rec.calls)
	}
	var pl struct {
		NoteID int64 `json:"note_id"`
		Force  bool  `json:"force"`
	}
	_ = json.Unmarshal(rec.calls[0].payload, &pl)
	if pl.NoteID != noteID || !pl.Force {
		t.Errorf("payload = %+v (want force refresh of note %d)", pl, noteID)
	}
}

func TestGetItemEvaluationFields(t *testing.T) {
	p, d, noteID, _, itemID := readerFixture(t, "content")

	if _, err := d.Exec(
		`UPDATE ct_rss_items SET
			significance = 0.8, negativity = 0.3, personal_relevance = 0.6,
			affected_now_direct = 1.5, affected_now_indirect = 20,
			affected_future_direct = 100, affected_future_indirect = 3000,
			reflection = 'A transformative change with global reach.',
			points = 7.2, evaluated = 1, classify_error = 'ambiguous author field'
		 WHERE id = ?`, itemID,
	); err != nil {
		t.Fatalf("seed evaluation: %v", err)
	}

	it := mustGetItem(t, p, d, noteID, itemID)
	if it.Significance != 0.8 || it.Negativity != 0.3 || it.PersonalRelevance != 0.6 {
		t.Errorf("scores wrong: %+v", it)
	}
	if it.AffectedNowDirect != 1.5 || it.AffectedNowIndirect != 20 ||
		it.AffectedFutureDirect != 100 || it.AffectedFutureIndirect != 3000 {
		t.Errorf("humans wrong: %+v", it)
	}
	if it.Reflection != "A transformative change with global reach." {
		t.Errorf("reflection = %q", it.Reflection)
	}
	if it.Points != 7.2 || !it.Evaluated {
		t.Errorf("points/evaluated wrong: %v %v", it.Points, it.Evaluated)
	}
	if it.ClassifyStatus != "done" || it.ClassifyError != "ambiguous author field" {
		t.Errorf("classify status/error not round-tripped: %q %q", it.ClassifyStatus, it.ClassifyError)
	}
}
