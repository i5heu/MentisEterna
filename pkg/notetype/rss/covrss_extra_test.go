package rss

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/internal/jobs"
)

// TestCovrssRefreshFeedsTaskListReadersErrors covers the cron task's
// reader-listing failure branches: the query error (closed DB) and the row
// scan error (a TEXT note_id that cannot scan into an int64).
func TestCovrssRefreshFeedsTaskListReadersErrors(t *testing.T) {
	p := &Plugin{}

	// Closed DB → the list query fails.
	if _, err := p.refreshFeedsTask(context.Background(), covrssRunCtx2(covrssClosedDB(t), "")); err == nil ||
		!strings.Contains(err.Error(), "list readers") {
		t.Errorf("closed DB: err = %v, want a list-readers error", err)
	}

	// note_id stored as TEXT → the row scan fails.
	bare := covrssBareDB(t)
	if _, err := bare.Exec(`CREATE TABLE ct_rss_config (note_id TEXT);
		INSERT INTO ct_rss_config (note_id) VALUES ('abc')`); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if _, err := p.refreshFeedsTask(context.Background(), covrssRunCtx2(bare, "")); err == nil ||
		!strings.Contains(err.Error(), "scan reader") {
		t.Errorf("poisoned note_id: err = %v, want a scan-reader error", err)
	}
}

// covrssRunCtx2 builds a minimal RunContext over a raw *sql.DB.
func covrssRunCtx2(sqldb *sql.DB, payload string) *jobs.RunContext {
	return &jobs.RunContext{
		DB:       sqldb,
		Payload:  []byte(payload),
		Progress: func(done, total int, message string) {},
	}
}

// TestCovrssRefreshFeedsTaskReaderConfigError covers the per-reader config
// load failure: a poisoned settings column makes loadConfigRow fail for one
// reader, which is reported in the summary while the run itself succeeds.
func TestCovrssRefreshFeedsTaskReaderConfigError(t *testing.T) {
	p, d, noteID := covrssNewReader(t, `{"feeds":[{"url":"https://a.example/rss","name":"A","enabled":true}]}`)
	// Poison a settings column: the readers list (note_id only) still
	// scans, but loadConfigRow's wider scan fails.
	if _, err := d.Exec(`UPDATE ct_rss_config SET interval_minutes = 'abc' WHERE note_id = ?`, noteID); err != nil {
		t.Fatalf("poison interval: %v", err)
	}

	summary, err := p.refreshFeedsTask(context.Background(), covrssRunCtx(d, "", nil))
	if err != nil {
		t.Fatalf("refreshFeedsTask must survive a per-reader config error: %v", err)
	}
	if !strings.Contains(summary, "reader ") || !strings.Contains(summary, "1/1 reader(s)") {
		t.Errorf("summary = %q, want the reader error reported in a 1/1 summary", summary)
	}
}

// TestCovrssRefreshFeedsTaskRefreshError covers the cron task's
// refreshNote error propagation: a due reader whose note body cannot be
// read (no updates table) fails the whole run.
func TestCovrssRefreshFeedsTaskRefreshError(t *testing.T) {
	p := &Plugin{}
	bare := covrssBareDB(t)
	if _, err := bare.Exec(`CREATE TABLE ct_rss_config (note_id INTEGER PRIMARY KEY,
		interval_minutes INTEGER NOT NULL DEFAULT 60, auto_classify INTEGER NOT NULL DEFAULT 1,
		fetch_full_content INTEGER NOT NULL DEFAULT 1, max_items_per_feed INTEGER NOT NULL DEFAULT 100,
		retention_days INTEGER NOT NULL DEFAULT 90, reject_threshold REAL NOT NULL DEFAULT 5,
		use_batch INTEGER NOT NULL DEFAULT 1);
		CREATE TABLE ct_rss_feeds (id INTEGER PRIMARY KEY AUTOINCREMENT, note_id INTEGER NOT NULL,
			url TEXT NOT NULL, name TEXT NOT NULL DEFAULT '', enabled INTEGER NOT NULL DEFAULT 1,
			etag TEXT NOT NULL DEFAULT '', last_modified TEXT NOT NULL DEFAULT '',
			last_fetch_at TEXT, last_status TEXT NOT NULL DEFAULT '', last_error TEXT NOT NULL DEFAULT '');
		INSERT INTO ct_rss_config (note_id) VALUES (1);
		INSERT INTO ct_rss_feeds (note_id, url, name, enabled) VALUES (1, 'https://a.example/rss', 'A', 1)`); err != nil {
		t.Fatalf("setup: %v", err)
	}
	// The feed was never fetched → due; refreshNote then fails reading the
	// note body (no updates table).
	if _, err := p.refreshFeedsTask(context.Background(), covrssRunCtx2(bare, "")); err == nil ||
		!strings.Contains(err.Error(), "note body") {
		t.Errorf("err = %v, want the refreshNote note-body error", err)
	}
}

// TestCovrssRefreshFeedsTaskBatchAppliedSummary covers the cron summary's
// batch-applied suffix: a finished job applied during the tick is reported
// even when no reader was due for a fetch.
func TestCovrssRefreshFeedsTaskBatchAppliedSummary(t *testing.T) {
	st := newRSSMistralStub(t)
	stubBatchSeams(t, nil, nil, st.client())
	stubClassifier(t, stubClassifyJSON)
	stubSummarizer(t, nil, nil)

	p, d, noteID := covrssNewReader(t, `{"feeds":[{"url":"https://a.example/rss","name":"A","enabled":true}]}`)
	setNoteBody(t, d, noteID, "")
	feedID := covrssFeedID(t, d, noteID)
	itemID := covrssInsertItem(t, d, feedID, "k1", "Item", "content")
	if _, err := d.Exec(`UPDATE ct_rss_items SET classify_status = 'queued' WHERE id = ?`, itemID); err != nil {
		t.Fatalf("queue item: %v", err)
	}
	// The reader is NOT due (recently fetched) so only the batch poll runs.
	if _, err := d.Exec(`UPDATE ct_rss_feeds SET last_fetch_at = ? WHERE id = ?`, nowStr(), feedID); err != nil {
		t.Fatalf("stamp fetch: %v", err)
	}
	seedBatchJob(t, d, noteID, batchKindClassify, "job-1", 0)
	st.jobStatus = "SUCCESS"
	st.results = batchResultJSON(t, itemID, 200, stubClassifyJSON)

	summary, err := p.refreshFeedsTask(context.Background(), covrssRunCtx(d, "", nil))
	if err != nil {
		t.Fatalf("refreshFeedsTask: %v", err)
	}
	if !strings.Contains(summary, "batch: 1 result(s) applied") {
		t.Errorf("summary = %q, want the batch-applied suffix", summary)
	}
}

// TestCovrssRefreshDueScanError covers refreshDue's row-scan failure: a
// poisoned enabled column fails the scan and reports not-due.
func TestCovrssRefreshDueScanError(t *testing.T) {
	_, d, noteID := covrssNewReader(t, `{"feeds":[{"url":"https://a.example/rss","name":"A","enabled":true}]}`)
	feedID := covrssFeedID(t, d, noteID)
	if _, err := d.Exec(`UPDATE ct_rss_feeds SET enabled = 'abc' WHERE id = ?`, feedID); err != nil {
		t.Fatalf("poison enabled: %v", err)
	}
	if refreshDue(d.DB, noteID, Config{IntervalMinutes: 60}, time.Now().UTC()) {
		t.Error("poisoned enabled column must report not due")
	}
}

// TestCovrssInitSchemaEnsureErrors covers InitSchema's schema-upgrade error
// returns: a view squatting on ct_rss_items (with the index names
// pre-registered so the main exec still succeeds) fails ensureItemColumns,
// and a view squatting on ct_rss_config fails ensureConfigColumns.
func TestCovrssInitSchemaEnsureErrors(t *testing.T) {
	p := &Plugin{}

	// ct_rss_items pre-existing as a real table with the indexed columns
	// but an uppercase SIGNIFICANCE column: the main exec succeeds (table
	// creation skipped, indexes build), then ensureItemColumns' exact-case
	// column check misses SIGNIFICANCE and the ALTER fails on SQLite's
	// case-insensitive duplicate-column rule.
	bare := covrssBareDB(t)
	if _, err := bare.Exec(`CREATE TABLE ct_rss_items (id INTEGER PRIMARY KEY, feed_id INTEGER,
		published_at TEXT, state TEXT, fetched_at TEXT, SIGNIFICANCE REAL)`); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if err := p.InitSchema(bare); err == nil ||
		!strings.Contains(err.Error(), "add column") {
		t.Errorf("err = %v, want an add-column error from ensureItemColumns", err)
	}

	// ct_rss_config as a view without use_batch → the main exec succeeds
	// (the table creation is skipped), ensureItemColumns passes, then
	// ensureConfigColumns' ALTER fails on the view.
	bare2 := covrssBareDB(t)
	if _, err := bare2.Exec(`CREATE VIEW ct_rss_config AS SELECT 1 AS note_id, 60 AS interval_minutes,
		1 AS auto_classify, 1 AS fetch_full_content, 100 AS max_items_per_feed,
		90 AS retention_days, 5.0 AS reject_threshold`); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if err := p.InitSchema(bare2); err == nil ||
		!strings.Contains(err.Error(), "add config column") {
		t.Errorf("err = %v, want an add-config-column error from ensureConfigColumns", err)
	}
}

// TestCovrssComputePointsLegacyFallback covers computePoints' defensive
// nil-formula branch directly: a Scoring without a compiled formula falls
// back to the legacy weighted-sum arithmetic.
func TestCovrssComputePointsLegacyFallback(t *testing.T) {
	m := evalMetrics{Significance: 0.7, Negativity: 0.2, Relevance: 0.6, NowDirect: 3.2, FutureIndirect: 2000}
	s := Scoring{Weights: defaultScoreWeights()} // Formula deliberately nil
	got := computePoints(m, s, 1.5, 1.0)
	want := computePointsLegacy(m, s.Weights, 1.5)
	if got != want {
		t.Errorf("computePoints(nil formula) = %v, want the legacy result %v", got, want)
	}
}

// TestCovrssReclassifyPromptError covers actionReclassify's prompt
// resolution failure: the item loads (feeds/items present) but the prompt
// scope cannot resolve (no notes table).
func TestCovrssReclassifyPromptError(t *testing.T) {
	p := &Plugin{}
	bare := covrssBareDB(t)
	if _, err := bare.Exec(`CREATE TABLE ct_rss_feeds (id INTEGER PRIMARY KEY AUTOINCREMENT,
		note_id INTEGER NOT NULL, url TEXT NOT NULL, name TEXT NOT NULL DEFAULT '');
		CREATE TABLE ct_rss_items (id INTEGER PRIMARY KEY AUTOINCREMENT, feed_id INTEGER NOT NULL,
			title TEXT NOT NULL DEFAULT '', url TEXT NOT NULL DEFAULT '',
			full_content TEXT NOT NULL DEFAULT '', feed_content TEXT NOT NULL DEFAULT '',
			penalty_score REAL NOT NULL DEFAULT 0);
		INSERT INTO ct_rss_feeds (note_id, url, name) VALUES (1, 'https://a.example/rss', 'A');
		INSERT INTO ct_rss_items (feed_id, title, feed_content) VALUES (1, 'Item', 'content')`); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if _, err := p.HandleAction(context.Background(), bare, 0, 1, "reclassify",
		jsonRaw(`{"item_id":1}`)); err == nil {
		t.Error("expected a prompt-resolution error")
	}
}

// TestCovrssReapplyRulesScanError covers actionReapplyRules' item scan
// error: a poisoned significance value (TEXT in a REAL column) fails the
// row scan mid-iteration.
func TestCovrssReapplyRulesScanError(t *testing.T) {
	p, d, noteID := covrssNewReader(t, `{"feeds":[{"url":"https://a.example/rss","name":"A","enabled":true}]}`)
	setNoteBody(t, d, noteID, "")
	feedID := covrssFeedID(t, d, noteID)
	itemID := covrssInsertItem(t, d, feedID, "k1", "Item", "content")
	if _, err := d.Exec(`UPDATE ct_rss_items SET significance = 'abc' WHERE id = ?`, itemID); err != nil {
		t.Fatalf("poison significance: %v", err)
	}
	if _, err := actionReapplyRules(d.DB, noteID); err == nil {
		t.Error("expected a scan error for the poisoned significance")
	}
	_ = p
}

// TestCovrssSaveConfigDeleteFeedsErrors covers SaveConfig's two
// delete-dropped-feeds error returns via a blocking DELETE trigger: the
// NOT IN variant (non-empty feed list) and the blanket variant (empty
// list).
func TestCovrssSaveConfigDeleteFeedsErrors(t *testing.T) {
	ctx := context.Background()

	// Non-empty list → the NOT IN delete fires the trigger. A feed row must
	// exist for the DELETE to match (triggers fire per matched row).
	t.Run("not in variant", func(t *testing.T) {
		p, d, noteID := covrssNewReader(t, `{"feeds":[{"url":"https://old.example/rss","name":"Old","enabled":true}]}`)
		covrssFailTrigger(t, d, "covrss_block_feed_deletes", "DELETE", "ct_rss_feeds")
		tx, err := d.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback() }()
		err = p.SaveConfig(ctx, tx, 0, noteID,
			jsonRaw(`{"feeds":[{"url":"https://a.example/rss","name":"A","enabled":true}]}`))
		if err == nil || !strings.Contains(err.Error(), "delete dropped feeds") {
			t.Errorf("err = %v, want a delete-dropped-feeds error", err)
		}
	})

	// Empty list → the blanket delete fires the trigger.
	t.Run("blanket variant", func(t *testing.T) {
		p, d, noteID := covrssNewReader(t, `{"feeds":[{"url":"https://old.example/rss","name":"Old","enabled":true}]}`)
		covrssFailTrigger(t, d, "covrss_block_feed_deletes", "DELETE", "ct_rss_feeds")
		tx, err := d.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback() }()
		err = p.SaveConfig(ctx, tx, 0, noteID, jsonRaw(`{"feeds":[]}`))
		if err == nil || !strings.Contains(err.Error(), "delete dropped feeds") {
			t.Errorf("err = %v, want a delete-dropped-feeds error", err)
		}
	})
}
