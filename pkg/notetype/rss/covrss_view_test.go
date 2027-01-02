package rss

import (
	"context"
	"strings"
	"testing"
)

// TestCovrssParseTagsJSONBranches covers parseTagsJSON's tolerance
// branches: empty column, malformed JSON, and a valid list.
func TestCovrssParseTagsJSONBranches(t *testing.T) {
	if tags := parseTagsJSON(""); tags == nil || len(tags) != 0 {
		t.Errorf("empty = %#v, want non-nil empty", tags)
	}
	if tags := parseTagsJSON("not json"); tags == nil || len(tags) != 0 {
		t.Errorf("malformed = %#v, want non-nil empty", tags)
	}
	if tags := parseTagsJSON(`["a","b"]`); len(tags) != 2 || tags[0] != "a" || tags[1] != "b" {
		t.Errorf("valid = %#v, want [a b]", tags)
	}
}

// TestCovrssRejectedItemBranches covers rejectedItem's decision matrix
// directly: banned, manually rejected, over the penalty threshold, below
// the min-points floor, and the disabled-check zero values.
func TestCovrssRejectedItemBranches(t *testing.T) {
	cases := []struct {
		name              string
		it                ItemView
		threshold, minPts float64
		want              bool
	}{
		{"banned", ItemView{Banned: true}, 0, 0, true},
		{"state rejected", ItemView{State: "rejected"}, 0, 0, true},
		{"over threshold", ItemView{PenaltyScore: 5}, 5, 0, true},
		{"under threshold", ItemView{PenaltyScore: 4.9}, 5, 0, false},
		{"threshold disabled", ItemView{PenaltyScore: 100}, 0, 0, false},
		{"evaluated below floor", ItemView{Evaluated: true, Points: 1.5}, 0, 2, true},
		{"evaluated at floor", ItemView{Evaluated: true, Points: 2}, 0, 2, false},
		{"unevaluated exempt", ItemView{Evaluated: false, Points: 0}, 0, 2, false},
		{"floor disabled", ItemView{Evaluated: true, Points: 0}, 0, 0, false},
		{"clean", ItemView{}, 5, 2, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := rejectedItem(tc.it, tc.threshold, tc.minPts); got != tc.want {
				t.Errorf("rejectedItem(%+v, %v, %v) = %v, want %v", tc.it, tc.threshold, tc.minPts, got, tc.want)
			}
		})
	}
}

// TestCovrssSummarizeEligibleBranches covers summarizeEligible's gate
// matrix directly: gate off, classification unfinished, legacy exemption,
// and the points comparison.
func TestCovrssSummarizeEligibleBranches(t *testing.T) {
	cases := []struct {
		name string
		it   ItemView
		gate float64
		want bool
	}{
		{"gate off", ItemView{}, 0, true},
		{"gate negative", ItemView{}, -1, true},
		{"classify pending", ItemView{ClassifyStatus: "pending", Evaluated: true, Points: 9}, 5, false},
		{"classify error", ItemView{ClassifyStatus: "error", Evaluated: true, Points: 9}, 5, false},
		{"legacy exempt", ItemView{ClassifyStatus: "done", Evaluated: false, Points: 0}, 5, true},
		{"evaluated above", ItemView{ClassifyStatus: "done", Evaluated: true, Points: 7}, 5, true},
		{"evaluated at gate", ItemView{ClassifyStatus: "done", Evaluated: true, Points: 5}, 5, true},
		{"evaluated below", ItemView{ClassifyStatus: "done", Evaluated: true, Points: 4.9}, 5, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := summarizeEligible(tc.it, tc.gate); got != tc.want {
				t.Errorf("summarizeEligible(%+v, %v) = %v, want %v", tc.it, tc.gate, got, tc.want)
			}
		})
	}
}

// TestCovrssBuildViewNoFeeds covers the view's empty-reader branch: a
// reader without feeds yields empty item lists and zero counts.
func TestCovrssBuildViewNoFeeds(t *testing.T) {
	p, d, noteID := covrssNewReader(t, `{"feeds":[]}`)
	view, err := p.BuildView(context.Background(), d.DB, 0, noteID)
	if err != nil {
		t.Fatalf("BuildView: %v", err)
	}
	v := view.(*View)
	if len(v.Items) != 0 || len(v.Rejected) != 0 {
		t.Errorf("items=%d rejected=%d, want 0/0", len(v.Items), len(v.Rejected))
	}
	if v.Counts.Total != 0 {
		t.Errorf("counts.Total = %d, want 0", v.Counts.Total)
	}
	if v.Prompt == nil || !v.Prompt.Default {
		t.Errorf("prompt = %+v, want the built-in default", v.Prompt)
	}
}

// TestCovrssBuildViewStateCounts covers the view's per-state counters:
// starred and read items increment their counts (branches the existing
// view tests do not reach).
func TestCovrssBuildViewStateCounts(t *testing.T) {
	p, d, noteID := covrssNewReader(t, `{"feeds":[{"url":"https://a.example/rss","name":"A","enabled":true}]}`)
	feedID := covrssFeedID(t, d, noteID)
	covrssInsertItem(t, d, feedID, "new", "New", "c")
	starID := covrssInsertItem(t, d, feedID, "star", "Star", "c")
	readID := covrssInsertItem(t, d, feedID, "read", "Read", "c")
	if _, err := d.Exec(`UPDATE ct_rss_items SET state = 'starred' WHERE id = ?`, starID); err != nil {
		t.Fatalf("star: %v", err)
	}
	if _, err := d.Exec(`UPDATE ct_rss_items SET state = 'read' WHERE id = ?`, readID); err != nil {
		t.Fatalf("read: %v", err)
	}

	view, err := p.BuildView(context.Background(), d.DB, 0, noteID)
	if err != nil {
		t.Fatalf("BuildView: %v", err)
	}
	v := view.(*View)
	if v.Counts.Starred != 1 || v.Counts.Read != 1 || v.Counts.New != 1 || v.Counts.Total != 3 {
		t.Errorf("counts = %+v, want starred/read/new 1/1/1 of 3", v.Counts)
	}
	_ = p
}

// TestCovrssBuildViewSchemaErrors covers BuildView's per-stage error
// branches with hand-built schemas: feeds query failure, items query
// failure, batch-jobs query failure, and the prompt-scope fallback when
// the notes table is missing.
func TestCovrssBuildViewSchemaErrors(t *testing.T) {
	p := &Plugin{}
	ctx := context.Background()

	configDDL := `CREATE TABLE ct_rss_config (note_id INTEGER PRIMARY KEY,
		interval_minutes INTEGER NOT NULL DEFAULT 60, auto_classify INTEGER NOT NULL DEFAULT 1,
		fetch_full_content INTEGER NOT NULL DEFAULT 1, max_items_per_feed INTEGER NOT NULL DEFAULT 100,
		retention_days INTEGER NOT NULL DEFAULT 90, reject_threshold REAL NOT NULL DEFAULT 5,
		use_batch INTEGER NOT NULL DEFAULT 1);
		INSERT INTO ct_rss_config (note_id) VALUES (1);`
	feedsDDL := `CREATE TABLE ct_rss_feeds (id INTEGER PRIMARY KEY AUTOINCREMENT, note_id INTEGER NOT NULL,
		url TEXT NOT NULL, name TEXT NOT NULL DEFAULT '', enabled INTEGER NOT NULL DEFAULT 1,
		last_fetch_at TEXT, last_status TEXT NOT NULL DEFAULT '', last_error TEXT NOT NULL DEFAULT '');
		INSERT INTO ct_rss_feeds (note_id, url, name) VALUES (1, 'https://a.example/rss', 'A');`

	// Config present, feeds missing → the feed-status load fails.
	t.Run("load feeds", func(t *testing.T) {
		bare := covrssBareDB(t)
		if _, err := bare.Exec(configDDL); err != nil {
			t.Fatalf("setup: %v", err)
		}
		if _, err := p.BuildView(ctx, bare, 0, 1); err == nil ||
			!strings.Contains(err.Error(), "load feeds") {
			t.Errorf("err = %v, want a load-feeds error", err)
		}
	})

	// Feeds present, items table too minimal for the item select → the
	// items load fails. (The feeds query's new-count subquery needs
	// ct_rss_items to exist at all, so a stub table is required.)
	t.Run("load items", func(t *testing.T) {
		bare := covrssBareDB(t)
		if _, err := bare.Exec(configDDL + feedsDDL +
			`CREATE TABLE ct_rss_items (id INTEGER PRIMARY KEY, feed_id INTEGER, state TEXT)`); err != nil {
			t.Fatalf("setup: %v", err)
		}
		if _, err := p.BuildView(ctx, bare, 0, 1); err == nil ||
			!strings.Contains(err.Error(), "load items") {
			t.Errorf("err = %v, want a load-items error", err)
		}
	})

	// Items present, batch jobs missing → the batch load fails.
	t.Run("load batch", func(t *testing.T) {
		bare := covrssBareDB(t)
		itemsDDL := `CREATE TABLE ct_rss_items (id INTEGER PRIMARY KEY AUTOINCREMENT, feed_id INTEGER NOT NULL,
			item_key TEXT NOT NULL, title TEXT NOT NULL DEFAULT '', url TEXT NOT NULL DEFAULT '',
			author TEXT NOT NULL DEFAULT '', published_at TEXT NOT NULL DEFAULT '', fetched_at TEXT NOT NULL DEFAULT '',
			category TEXT NOT NULL DEFAULT '', tags_json TEXT NOT NULL DEFAULT '[]', quality INTEGER NOT NULL DEFAULT 0,
			classify_status TEXT NOT NULL DEFAULT 'pending', significance REAL NOT NULL DEFAULT 0,
			negativity REAL NOT NULL DEFAULT 0, personal_relevance REAL NOT NULL DEFAULT 0,
			affected_now_direct REAL NOT NULL DEFAULT 0, affected_now_indirect REAL NOT NULL DEFAULT 0,
			affected_future_direct REAL NOT NULL DEFAULT 0, affected_future_indirect REAL NOT NULL DEFAULT 0,
			points REAL NOT NULL DEFAULT 0, evaluated INTEGER NOT NULL DEFAULT 0,
			summary_json TEXT NOT NULL DEFAULT '', summary_status TEXT NOT NULL DEFAULT '',
			penalty_score REAL NOT NULL DEFAULT 0, penalty_json TEXT NOT NULL DEFAULT '[]',
			banned INTEGER NOT NULL DEFAULT 0, state TEXT NOT NULL DEFAULT 'new',
			full_status TEXT NOT NULL DEFAULT 'none', saved_note_id INTEGER NOT NULL DEFAULT 0,
			decisions_json TEXT NOT NULL DEFAULT '', confidence REAL NOT NULL DEFAULT 1,
			judge TEXT NOT NULL DEFAULT 'llm');`
		if _, err := bare.Exec(configDDL + feedsDDL + itemsDDL); err != nil {
			t.Fatalf("setup: %v", err)
		}
		if _, err := p.BuildView(ctx, bare, 0, 1); err == nil {
			t.Errorf("err = nil, want a load-batch error")
		}
	})

	// Everything present except notes → the prompt scope resolution fails
	// and the view degrades to the fallback prompt ref with a warning.
	t.Run("prompt scope fallback", func(t *testing.T) {
		bare := covrssBareDB(t)
		itemsDDL := `CREATE TABLE ct_rss_items (id INTEGER PRIMARY KEY AUTOINCREMENT, feed_id INTEGER NOT NULL,
			item_key TEXT NOT NULL, title TEXT NOT NULL DEFAULT '', url TEXT NOT NULL DEFAULT '',
			author TEXT NOT NULL DEFAULT '', published_at TEXT NOT NULL DEFAULT '', fetched_at TEXT NOT NULL DEFAULT '',
			category TEXT NOT NULL DEFAULT '', tags_json TEXT NOT NULL DEFAULT '[]', quality INTEGER NOT NULL DEFAULT 0,
			classify_status TEXT NOT NULL DEFAULT 'pending', significance REAL NOT NULL DEFAULT 0,
			negativity REAL NOT NULL DEFAULT 0, personal_relevance REAL NOT NULL DEFAULT 0,
			affected_now_direct REAL NOT NULL DEFAULT 0, affected_now_indirect REAL NOT NULL DEFAULT 0,
			affected_future_direct REAL NOT NULL DEFAULT 0, affected_future_indirect REAL NOT NULL DEFAULT 0,
			points REAL NOT NULL DEFAULT 0, evaluated INTEGER NOT NULL DEFAULT 0,
			summary_json TEXT NOT NULL DEFAULT '', summary_status TEXT NOT NULL DEFAULT '',
			penalty_score REAL NOT NULL DEFAULT 0, penalty_json TEXT NOT NULL DEFAULT '[]',
			banned INTEGER NOT NULL DEFAULT 0, state TEXT NOT NULL DEFAULT 'new',
			full_status TEXT NOT NULL DEFAULT 'none', saved_note_id INTEGER NOT NULL DEFAULT 0,
			decisions_json TEXT NOT NULL DEFAULT '', confidence REAL NOT NULL DEFAULT 1,
			judge TEXT NOT NULL DEFAULT 'llm');`
		jobsDDL := `CREATE TABLE ct_rss_batch_jobs (id INTEGER PRIMARY KEY AUTOINCREMENT, job_id TEXT NOT NULL UNIQUE,
			note_id INTEGER NOT NULL, kind TEXT NOT NULL, model TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'submitted', prompt_note_id INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL DEFAULT '');`
		if _, err := bare.Exec(configDDL + feedsDDL + itemsDDL + jobsDDL); err != nil {
			t.Fatalf("setup: %v", err)
		}
		view, err := p.BuildView(ctx, bare, 0, 1)
		if err != nil {
			t.Fatalf("BuildView: %v (scope failure must degrade, not fail)", err)
		}
		v := view.(*View)
		if v.Prompt == nil || !v.Prompt.Default || v.Prompt.Warning != "scope resolution failed" {
			t.Errorf("prompt = %+v, want the fallback ref with a warning", v.Prompt)
		}
	})
}

// TestCovrssLoadFeedStatusesScanError covers the feed-status scan error
// branch: enabled holds TEXT that cannot scan into an int.
func TestCovrssLoadFeedStatusesScanError(t *testing.T) {
	bare := covrssBareDB(t)
	if _, err := bare.Exec(`CREATE TABLE ct_rss_feeds (id INTEGER PRIMARY KEY AUTOINCREMENT, note_id INTEGER NOT NULL,
		url TEXT NOT NULL, name TEXT NOT NULL DEFAULT '', enabled INTEGER NOT NULL DEFAULT 1,
		last_fetch_at TEXT, last_status TEXT NOT NULL DEFAULT '', last_error TEXT NOT NULL DEFAULT '');
		CREATE TABLE ct_rss_items (id INTEGER PRIMARY KEY AUTOINCREMENT, feed_id INTEGER NOT NULL, state TEXT NOT NULL DEFAULT 'new');
		INSERT INTO ct_rss_feeds (note_id, url, name, enabled) VALUES (1, 'https://a.example/rss', 'A', 'abc')`); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if _, err := loadFeedStatuses(bare, 1); err == nil ||
		!strings.Contains(err.Error(), "scan feed") {
		t.Errorf("err = %v, want a scan-feed error", err)
	}
}

// TestCovrssLoadItemsScanError covers the view item scan error branch: a
// poisoned quality value (TEXT in an INTEGER column) fails the row scan.
func TestCovrssLoadItemsScanError(t *testing.T) {
	p, d, noteID := covrssNewReader(t, `{"feeds":[{"url":"https://a.example/rss","name":"A","enabled":true}]}`)
	feedID := covrssFeedID(t, d, noteID)
	itemID := covrssInsertItem(t, d, feedID, "k1", "Item", "content")
	if _, err := d.Exec(`UPDATE ct_rss_items SET quality = 'abc' WHERE id = ?`, itemID); err != nil {
		t.Fatalf("poison quality: %v", err)
	}
	feeds, err := loadFeedStatuses(d.DB, noteID)
	if err != nil {
		t.Fatalf("loadFeedStatuses: %v", err)
	}
	byID := map[int64]int{feeds[0].ID: 0}
	if _, _, _, err := loadItems(d.DB, noteID, 5, 2, 5, feeds, byID); err == nil ||
		!strings.Contains(err.Error(), "scan item") {
		t.Errorf("err = %v, want a scan-item error", err)
	}
	_ = p
}

// TestCovrssLoadViewBatchEmpty pins the batch view's empty result: no job
// rows means a nil slice (the view omits the batch section).
func TestCovrssLoadViewBatchEmpty(t *testing.T) {
	_, d, noteID, _ := summarizeFixture(t)
	jobs, err := loadViewBatch(d.DB, noteID)
	if err != nil {
		t.Fatalf("loadViewBatch: %v", err)
	}
	if jobs != nil {
		t.Errorf("jobs = %#v, want nil", jobs)
	}
}

// TestCovrssBuildViewLegacyURISanitized pins the read-boundary URL guard in
// the view: a legacy javascript: item URL never reaches the view payload.
func TestCovrssBuildViewLegacyURISanitized(t *testing.T) {
	p, d, noteID := covrssNewReader(t, `{"feeds":[{"url":"https://a.example/rss","name":"A","enabled":true}]}`)
	feedID := covrssFeedID(t, d, noteID)
	if _, err := d.Exec(`INSERT INTO ct_rss_items (feed_id, item_key, title, url, fetched_at, feed_content)
		VALUES (?, 'evil', 'Evil', 'javascript:alert(1)', ?, 'content')`, feedID, nowStr()); err != nil {
		t.Fatalf("insert evil item: %v", err)
	}
	view, err := p.BuildView(context.Background(), d.DB, 0, noteID)
	if err != nil {
		t.Fatalf("BuildView: %v", err)
	}
	v := view.(*View)
	if len(v.Items) != 1 {
		t.Fatalf("items = %d, want 1", len(v.Items))
	}
	if v.Items[0].URL != "" {
		t.Errorf("URL = %q, want dropped to empty", v.Items[0].URL)
	}
	_ = p
}

// TestCovrssLoadItemsQueryError covers loadItems' query error branch
// directly with a schema-less database.
func TestCovrssLoadItemsQueryError(t *testing.T) {
	bare := covrssBareDB(t)
	feeds := []FeedStatus{{ID: 1, Name: "A"}}
	byID := map[int64]int{1: 0}
	if _, _, _, err := loadItems(bare, 1, 5, 2, 5, feeds, byID); err == nil ||
		!strings.Contains(err.Error(), "load items") {
		t.Errorf("err = %v, want a load-items error", err)
	}
}

// TestCovrssLoadFeedStatusesQueryError covers loadFeedStatuses' query error
// branch directly with a schema-less database.
func TestCovrssLoadFeedStatusesQueryError(t *testing.T) {
	bare := covrssBareDB(t)
	if _, err := loadFeedStatuses(bare, 1); err == nil ||
		!strings.Contains(err.Error(), "load feeds") {
		t.Errorf("err = %v, want a load-feeds error", err)
	}
}
