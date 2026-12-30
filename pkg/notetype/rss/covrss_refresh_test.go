package rss

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/internal/db"
)

// TestCovrssRefreshNoteEarlyErrors covers refreshNote's setup failure
// branches: config load error (closed DB), note-body read error (no
// updates table), feed load error (no feeds table), and the no-enabled-
// feeds early return.
func TestCovrssRefreshNoteEarlyErrors(t *testing.T) {
	// Closed DB → config load fails.
	if _, err := refreshNote(covrssClosedDB(t), 1, true); err == nil {
		t.Error("closed DB: expected a config error")
	}

	// Config table present, updates missing → the body read fails.
	bare := covrssBareDB(t)
	if _, err := bare.Exec(`CREATE TABLE ct_rss_config (note_id INTEGER PRIMARY KEY,
		interval_minutes INTEGER NOT NULL DEFAULT 60, auto_classify INTEGER NOT NULL DEFAULT 1,
		fetch_full_content INTEGER NOT NULL DEFAULT 1, max_items_per_feed INTEGER NOT NULL DEFAULT 100,
		retention_days INTEGER NOT NULL DEFAULT 90, reject_threshold REAL NOT NULL DEFAULT 5,
		use_batch INTEGER NOT NULL DEFAULT 1)`); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if _, err := refreshNote(bare, 1, true); err == nil ||
		!strings.Contains(err.Error(), "note body") {
		t.Errorf("missing updates: err = %v, want a note-body error", err)
	}

	// Config + updates present, feeds missing → the feed load fails.
	bare2 := covrssBareDB(t)
	if _, err := bare2.Exec(`CREATE TABLE ct_rss_config (note_id INTEGER PRIMARY KEY,
		interval_minutes INTEGER NOT NULL DEFAULT 60, auto_classify INTEGER NOT NULL DEFAULT 1,
		fetch_full_content INTEGER NOT NULL DEFAULT 1, max_items_per_feed INTEGER NOT NULL DEFAULT 100,
		retention_days INTEGER NOT NULL DEFAULT 90, reject_threshold REAL NOT NULL DEFAULT 5,
		use_batch INTEGER NOT NULL DEFAULT 1);
		CREATE TABLE updates (id INTEGER PRIMARY KEY, note_id INTEGER, body TEXT);
		INSERT INTO updates (note_id, body) VALUES (1, '')`); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if _, err := refreshNote(bare2, 1, true); err == nil ||
		!strings.Contains(err.Error(), "load feeds") {
		t.Errorf("missing feeds: err = %v, want a load-feeds error", err)
	}

	// Full schema, no feeds → the early return.
	p, d, noteID := covrssNewReader(t, `{"feeds":[]}`)
	setNoteBody(t, d, noteID, "")
	summary, err := refreshNote(d.DB, noteID, true)
	if err != nil || summary != "no enabled feeds" {
		t.Errorf("feedless reader = (%q, %v), want (no enabled feeds, nil)", summary, err)
	}
	_ = p
}

// TestCovrssRefreshNoteFeedParseError covers the feed-parse failure path: a
// server returning malformed XML records a per-feed error and the refresh
// completes with an error count instead of failing.
func TestCovrssRefreshNoteFeedParseError(t *testing.T) {
	withPrivateHosts(t)
	srv := covrssFeedServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("this is not xml at all"))
	})
	p, d, noteID := covrssNewReader(t, `{"feeds":[{"url":"`+srv.URL+`/feed","name":"F","enabled":true}]}`)
	setNoteBody(t, d, noteID, "")

	summary, err := refreshNote(d.DB, noteID, true)
	if err != nil {
		t.Fatalf("refreshNote: %v", err)
	}
	if !strings.Contains(summary, "1 error") {
		t.Errorf("summary = %q, want 1 error", summary)
	}
	var status, lastErr string
	if err := d.QueryRow(`SELECT last_status, last_error FROM ct_rss_feeds`).Scan(&status, &lastErr); err != nil {
		t.Fatalf("load feed: %v", err)
	}
	if status != "error" || !strings.Contains(lastErr, "feed parse") {
		t.Errorf("feed = (%q, %q), want an error status with a parse message", status, lastErr)
	}
	_ = p
}

// TestCovrssRefreshNoteFeedUpdateErrors covers the outcome-loop's feed-row
// write failures via a blocking trigger: the error-record write, the
// 304-record write, the feed-name fill, and the success-record write each
// abort the refresh with their wrapped error.
func TestCovrssRefreshNoteFeedUpdateErrors(t *testing.T) {
	withPrivateHosts(t)

	newReaderWithFeed := func(t *testing.T, handler http.HandlerFunc, feedSQL string) (*Plugin, *db.DB, int64) {
		t.Helper()
		srv := covrssFeedServer(t, handler)
		p, d, noteID := covrssNewReader(t, `{"feeds":[{"url":"`+srv.URL+`/feed","name":"F","enabled":true}]}`)
		setNoteBody(t, d, noteID, "")
		if feedSQL != "" {
			if _, err := d.Exec(feedSQL); err != nil {
				t.Fatalf("feed setup: %v", err)
			}
		}
		return p, d, noteID
	}

	// 1. Fetch failure + blocked error-record write.
	t.Run("record feed error", func(t *testing.T) {
		p, d, noteID := newReaderWithFeed(t, func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "no", http.StatusInternalServerError)
		}, "")
		covrssFailTrigger(t, d, "covrss_block_feed_updates", "UPDATE", "ct_rss_feeds")
		if _, err := refreshNote(d.DB, noteID, true); err == nil ||
			!strings.Contains(err.Error(), "record feed error") {
			t.Errorf("err = %v, want a record-feed-error", err)
		}
		_ = p
	})

	// 2. 304 Not Modified + blocked 304-record write. The feed row carries
	// an etag the server honors.
	t.Run("record feed 304", func(t *testing.T) {
		p, d, noteID := newReaderWithFeed(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("If-None-Match") == `"v1"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"v1"`)
			_, _ = w.Write([]byte(covrssEmptyFeedXML))
		}, `UPDATE ct_rss_feeds SET etag = '"v1"'`)
		covrssFailTrigger(t, d, "covrss_block_feed_updates", "UPDATE", "ct_rss_feeds")
		if _, err := refreshNote(d.DB, noteID, true); err == nil ||
			!strings.Contains(err.Error(), "record feed 304") {
			t.Errorf("err = %v, want a record-feed-304 error", err)
		}
		_ = p
	})

	// 3. Successful fetch with an empty feed name + a titled feed → the
	// name-fill write fails.
	t.Run("fill feed name", func(t *testing.T) {
		p, d, noteID := newReaderWithFeed(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(covrssEmptyFeedXML))
		}, `UPDATE ct_rss_feeds SET name = ''`)
		covrssFailTrigger(t, d, "covrss_block_feed_updates", "UPDATE", "ct_rss_feeds")
		if _, err := refreshNote(d.DB, noteID, true); err == nil ||
			!strings.Contains(err.Error(), "fill feed name") {
			t.Errorf("err = %v, want a fill-feed-name error", err)
		}
		_ = p
	})

	// 4. Successful fetch with the name already set → the success-record
	// write fails.
	t.Run("record feed success", func(t *testing.T) {
		p, d, noteID := newReaderWithFeed(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(covrssEmptyFeedXML))
		}, "")
		covrssFailTrigger(t, d, "covrss_block_feed_updates", "UPDATE", "ct_rss_feeds")
		if _, err := refreshNote(d.DB, noteID, true); err == nil ||
			!strings.Contains(err.Error(), "record feed success") {
			t.Errorf("err = %v, want a record-feed-success error", err)
		}
		_ = p
	})
}

// TestCovrssRefreshNoteInsertItemsError covers the item-insert failure
// propagating out of refreshNote (blocked INSERT trigger).
func TestCovrssRefreshNoteInsertItemsError(t *testing.T) {
	withPrivateHosts(t)
	feedXML := `<?xml version="1.0"?><rss version="2.0"><channel><title>T</title>
		<item><title>Item</title><guid>g1</guid><description>Body text</description></item>
		</channel></rss>`
	srv := covrssFeedServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(feedXML))
	})
	p, d, noteID := covrssNewReader(t, `{"feeds":[{"url":"`+srv.URL+`/feed","name":"F","enabled":true}]}`)
	setNoteBody(t, d, noteID, "")
	covrssFailTrigger(t, d, "covrss_block_item_inserts", "INSERT", "ct_rss_items")

	if _, err := refreshNote(d.DB, noteID, true); err == nil ||
		!strings.Contains(err.Error(), "insert item") {
		t.Errorf("err = %v, want an insert-item error", err)
	}
	_ = p
}

// TestCovrssRefreshNoteStageErrorsInSummary covers the LLM-stage error
// reporting: batch submit failures for both stages land in the refresh
// summary ("batch submit failed: classify: ...; summarize: ...") instead of
// failing the run — the feeds were already fetched.
func TestCovrssRefreshNoteStageErrorsInSummary(t *testing.T) {
	withPrivateHosts(t)
	st := newRSSMistralStub(t)
	st.failCreate = true
	stubBatchSeams(t, st.client(), st.client(), st.client())
	// The direct drains must not run: stub them to fail loudly if reached.
	stubClassifier(t, stubClassifyJSON)
	stubSummarizer(t, nil, nil)

	srv := covrssFeedServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(covrssEmptyFeedXML))
	})
	p, d, noteID := covrssNewReader(t, `{"feeds":[{"url":"`+srv.URL+`/feed","name":"F","enabled":true}]}`)
	setNoteBody(t, d, noteID, "summarize_min_points: 0\n")
	feedID := covrssFeedID(t, d, noteID)
	// One item pending both stages so both submits are attempted.
	itemID := covrssInsertItem(t, d, feedID, "k1", "Item", "A real article body.")
	if _, err := d.Exec(`UPDATE ct_rss_items SET summary_status = 'pending' WHERE id = ?`, itemID); err != nil {
		t.Fatalf("mark pending: %v", err)
	}

	summary, err := refreshNote(d.DB, noteID, true)
	if err != nil {
		t.Fatalf("refreshNote must not fail over stage errors: %v", err)
	}
	if !strings.Contains(summary, "batch submit failed") ||
		!strings.Contains(summary, "classify:") || !strings.Contains(summary, "summarize:") {
		t.Errorf("summary = %q, want both stage errors reported", summary)
	}
	// The items stay pending — a failed submit never eats the backlog.
	if status, _ := itemClassifyStatus(t, d, itemID); status != "pending" {
		t.Errorf("classify_status = %q, want pending", status)
	}
	_ = p
}

// TestCovrssRefreshNoteRetentionError covers the retention failure
// propagating out of refreshNote (blocked DELETE with an expired item).
func TestCovrssRefreshNoteRetentionError(t *testing.T) {
	withPrivateHosts(t)
	// Hermetic LLM seams: the seeded item is classify-pending and would
	// otherwise drain through the real config client.
	stubClassifier(t, stubClassifyJSON)
	stubSummarizer(t, nil, nil)
	srv := covrssFeedServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(covrssEmptyFeedXML))
	})
	p, d, noteID := covrssNewReader(t, `{"feeds":[{"url":"`+srv.URL+`/feed","name":"F","enabled":true}],"retention_days":7}`)
	setNoteBody(t, d, noteID, "")
	feedID := covrssFeedID(t, d, noteID)
	old := time.Now().UTC().Add(-30 * 24 * time.Hour).Format(timeFormat)
	if _, err := d.Exec(`INSERT INTO ct_rss_items (feed_id, item_key, title, fetched_at, feed_content)
		VALUES (?, 'old', 'Old', ?, 'content')`, feedID, old); err != nil {
		t.Fatalf("seed old item: %v", err)
	}
	covrssFailTrigger(t, d, "covrss_block_item_deletes", "DELETE", "ct_rss_items")

	if _, err := refreshNote(d.DB, noteID, true); err == nil ||
		!strings.Contains(err.Error(), "retention delete") {
		t.Errorf("err = %v, want a retention-delete error", err)
	}
	_ = p
}

// TestCovrssRefreshNoteSummarySuffixes covers the summary's conditional
// suffixes: the swept count (retention removed something) and the
// batch-applied count (a finished job was applied during the refresh).
func TestCovrssRefreshNoteSummarySuffixes(t *testing.T) {
	withPrivateHosts(t)

	// Swept suffix: an expired item is removed during the refresh.
	t.Run("swept", func(t *testing.T) {
		// Hermetic LLM seams: the seeded item is classify-pending and would
		// otherwise drain through the real config client.
		stubClassifier(t, stubClassifyJSON)
		stubSummarizer(t, nil, nil)
		srv := covrssFeedServer(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(covrssEmptyFeedXML))
		})
		p, d, noteID := covrssNewReader(t, `{"feeds":[{"url":"`+srv.URL+`/feed","name":"F","enabled":true}],"retention_days":7}`)
		setNoteBody(t, d, noteID, "")
		feedID := covrssFeedID(t, d, noteID)
		old := time.Now().UTC().Add(-30 * 24 * time.Hour).Format(timeFormat)
		if _, err := d.Exec(`INSERT INTO ct_rss_items (feed_id, item_key, title, fetched_at, feed_content)
			VALUES (?, 'old', 'Old', ?, 'content')`, feedID, old); err != nil {
			t.Fatalf("seed old item: %v", err)
		}
		summary, err := refreshNote(d.DB, noteID, true)
		if err != nil {
			t.Fatalf("refreshNote: %v", err)
		}
		if !strings.Contains(summary, "1 swept") {
			t.Errorf("summary = %q, want a swept suffix", summary)
		}
		_ = p
	})

	// Batch-applied suffix: a finished classify job applies during the
	// refresh's applyDueBatchJobs pass.
	t.Run("batch applied", func(t *testing.T) {
		st := newRSSMistralStub(t)
		stubBatchSeams(t, st.client(), st.client(), st.client())
		stubClassifier(t, stubClassifyJSON)
		stubSummarizer(t, nil, nil)

		srv := covrssFeedServer(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(covrssEmptyFeedXML))
		})
		p, d, noteID := covrssNewReader(t, `{"feeds":[{"url":"`+srv.URL+`/feed","name":"F","enabled":true}]}`)
		setNoteBody(t, d, noteID, "")
		feedID := covrssFeedID(t, d, noteID)
		itemID := covrssInsertItem(t, d, feedID, "k1", "Item", "content")
		if _, err := d.Exec(`UPDATE ct_rss_items SET classify_status = 'queued' WHERE id = ?`, itemID); err != nil {
			t.Fatalf("queue item: %v", err)
		}
		seedBatchJob(t, d, noteID, batchKindClassify, "job-1", 0)
		st.jobStatus = "SUCCESS"
		st.results = batchResultJSON(t, itemID, http.StatusOK, stubClassifyJSON)

		summary, err := refreshNote(d.DB, noteID, true)
		if err != nil {
			t.Fatalf("refreshNote: %v", err)
		}
		if !strings.Contains(summary, "1 batch-applied") {
			t.Errorf("summary = %q, want a batch-applied suffix", summary)
		}
		_ = p
	})
}

// TestCovrssPrepareItemFullFetchFailed covers prepareItem's full-content
// failure branches: the article fetch errors, and the fetch succeeds but
// no readable article text can be extracted.
func TestCovrssPrepareItemFullFetchFailed(t *testing.T) {
	withPrivateHosts(t)
	cfg := Config{FetchFullContent: true}

	// Fetch failure (server 500 — the rss fetch client does not retry).
	srv500 := covrssFeedServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusInternalServerError)
	})
	p, fetched := prepareItem(context.Background(), FeedItem{
		Title: "T", Link: srv500.URL + "/article", Content: "short",
	}, cfg)
	if fetched != 0 || p.FullStatus != "failed" {
		t.Errorf("fetch failure: status = %q, fetched = %d; want failed/0", p.FullStatus, fetched)
	}

	// Fetch OK but no extractable article (empty body element).
	srvEmpty := covrssFeedServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<html><body></body></html>"))
	})
	p, fetched = prepareItem(context.Background(), FeedItem{
		Title: "T", Link: srvEmpty.URL + "/article", Content: "short",
	}, cfg)
	if fetched != 0 || p.FullStatus != "failed" {
		t.Errorf("unextractable: status = %q, fetched = %d; want failed/0", p.FullStatus, fetched)
	}

	// Long feed content needs no full fetch at all.
	p, fetched = prepareItem(context.Background(), FeedItem{
		Title: "T", Link: srv500.URL + "/article",
		Content: strings.Repeat("x", fullContentMinRunes+10),
	}, cfg)
	if fetched != 0 || p.FullStatus != "none" {
		t.Errorf("long content: status = %q, fetched = %d; want none/0", p.FullStatus, fetched)
	}

	// FetchFullContent disabled → never fetches.
	p, fetched = prepareItem(context.Background(), FeedItem{
		Title: "T", Link: srv500.URL + "/article", Content: "short",
	}, Config{FetchFullContent: false})
	if fetched != 0 || p.FullStatus != "none" {
		t.Errorf("disabled: status = %q, fetched = %d; want none/0", p.FullStatus, fetched)
	}
}

// TestCovrssInsertFeedItemsBranches covers insertFeedItems' remaining
// branches directly: auto-classify-off disabled statuses, the dedup
// conflict skip, and the blocked score update.
func TestCovrssInsertFeedItemsBranches(t *testing.T) {
	_, d, noteID, feedID := summarizeFixture(t)
	oc := feedOutcome{
		feed: feedRow{ID: feedID, URL: "https://a.example/rss"},
		items: []preparedItem{{
			Key: "k1", Title: "Item", Link: "https://a.example/1",
			FeedContent: "content", FullStatus: "none",
		}},
	}

	// AutoClassify off → both statuses are 'disabled'.
	inserted, rejected, err := insertFeedItems(d.DB, oc, Config{AutoClassify: false}, RulesDoc{})
	if err != nil || inserted != 1 || rejected != 0 {
		t.Fatalf("insert = (%d, %d, %v), want (1, 0, nil)", inserted, rejected, err)
	}
	var classifyStatus, summaryStatus string
	if err := d.QueryRow(`SELECT classify_status, summary_status FROM ct_rss_items WHERE item_key = 'k1'`).
		Scan(&classifyStatus, &summaryStatus); err != nil {
		t.Fatalf("load item: %v", err)
	}
	if classifyStatus != "disabled" || summaryStatus != "disabled" {
		t.Errorf("statuses = (%q, %q), want disabled/disabled", classifyStatus, summaryStatus)
	}

	// Same key again → the conflict target skips the insert (dedup).
	inserted, _, err = insertFeedItems(d.DB, oc, Config{AutoClassify: true}, RulesDoc{})
	if err != nil || inserted != 0 {
		t.Errorf("dedup insert = (%d, %v), want (0, nil)", inserted, err)
	}

	// Blocked score UPDATE → the score-item error.
	oc2 := feedOutcome{
		feed: feedRow{ID: feedID, URL: "https://a.example/rss"},
		items: []preparedItem{{
			Key: "k2", Title: "Item 2", Link: "https://a.example/2",
			FeedContent: "content", FullStatus: "none",
		}},
	}
	covrssFailTrigger(t, d, "covrss_block_score_update", "UPDATE", "ct_rss_items")
	if _, _, err := insertFeedItems(d.DB, oc2, Config{AutoClassify: true}, RulesDoc{}); err == nil ||
		!strings.Contains(err.Error(), "score item") {
		t.Errorf("err = %v, want a score-item error", err)
	}
	_ = noteID
}

// TestCovrssInsertFeedItemsRejectedByRules covers the rule-rejection count:
// a newly inserted item matching a ban rule is counted as rejected.
func TestCovrssInsertFeedItemsRejectedByRules(t *testing.T) {
	_, d, _, feedID := summarizeFixture(t)
	oc := feedOutcome{
		feed: feedRow{ID: feedID, URL: "https://a.example/rss"},
		items: []preparedItem{
			{Key: "bad", Title: "A webinar", FeedContent: "content"},
			{Key: "good", Title: "News", FeedContent: "content"},
		},
	}
	rules := parseRules("ban: webinar\n")
	inserted, rejected, err := insertFeedItems(d.DB, oc, Config{AutoClassify: true}, rules)
	if err != nil || inserted != 2 || rejected != 1 {
		t.Errorf("insert = (%d, %d, %v), want (2, 1, nil)", inserted, rejected, err)
	}
	var banned int
	if err := d.QueryRow(`SELECT banned FROM ct_rss_items WHERE item_key = 'bad'`).Scan(&banned); err != nil {
		t.Fatalf("load bad item: %v", err)
	}
	if banned != 1 {
		t.Errorf("banned = %d, want 1", banned)
	}
}

// TestCovrssRunRetentionTrimError covers the retention trim failure: no
// expired items (the expiry DELETE matches nothing, so the trigger does not
// fire), but overflow items exist so the trim DELETE hits the trigger.
func TestCovrssRunRetentionTrimError(t *testing.T) {
	p, d, noteID := covrssNewReader(t, `{"feeds":[{"url":"https://a.example/rss","name":"A","enabled":true}],"max_items_per_feed":10,"retention_days":90}`)
	feedID := covrssFeedID(t, d, noteID)
	for i := 0; i < 12; i++ {
		covrssInsertItem(t, d, feedID, "k"+itoa(int64(i)), "Item", "content")
	}
	cfg, err := loadConfigRow(d.DB, noteID)
	if err != nil {
		t.Fatalf("loadConfigRow: %v", err)
	}
	covrssFailTrigger(t, d, "covrss_block_trim_deletes", "DELETE", "ct_rss_items")
	if _, err := runRetention(d.DB, noteID, cfg); err == nil ||
		!strings.Contains(err.Error(), "retention trim") {
		t.Errorf("err = %v, want a retention-trim error", err)
	}
	_ = p
}

// TestCovrssNoteFeedIDsError covers noteFeedIDs' query error branch with a
// schema-less database.
func TestCovrssNoteFeedIDsError(t *testing.T) {
	bare := covrssBareDB(t)
	if _, err := noteFeedIDs(bare, 1); err == nil ||
		!strings.Contains(err.Error(), "list note feeds") {
		t.Errorf("err = %v, want a list-note-feeds error", err)
	}
}

// TestCovrssRunRetentionQueryError covers runRetention's feed-list error
// propagation with a schema-less database.
func TestCovrssRunRetentionQueryError(t *testing.T) {
	bare := covrssBareDB(t)
	if _, err := runRetention(bare, 1, Config{RetentionDays: 90, MaxItemsPerFeed: 100}); err == nil {
		t.Error("bare DB: expected an error")
	}
}

// TestCovrssParseDBTimeLayouts covers parseDBTime's layout matrix: empty,
// the canonical format, the millis variant, the RFC3339-offset variant,
// and unparseable input.
func TestCovrssParseDBTimeLayouts(t *testing.T) {
	if got := parseDBTime(""); !got.IsZero() {
		t.Errorf("empty = %v, want zero", got)
	}
	if got := parseDBTime("2026-05-01T10:00:00Z"); got.IsZero() || got.UTC().Format(timeFormat) != "2026-05-01T10:00:00Z" {
		t.Errorf("canonical = %v, want 2026-05-01T10:00:00Z", got)
	}
	if got := parseDBTime("2026-05-01T10:00:00.123Z"); got.IsZero() {
		t.Error("millis variant did not parse")
	}
	if got := parseDBTime("2026-05-01T12:00:00+02:00"); got.IsZero() ||
		got.UTC().Format(timeFormat) != "2026-05-01T10:00:00Z" {
		t.Errorf("offset variant = %v, want 2026-05-01T10:00:00Z UTC", got)
	}
	if got := parseDBTime("garbage"); !got.IsZero() {
		t.Errorf("garbage = %v, want zero", got)
	}
}

// TestCovrssFetchFeedOutcomeFreshSkip covers the per-feed freshness skip:
// a recently fetched feed is skipped when not forced, and fetched when
// forced.
func TestCovrssFetchFeedOutcomeFreshSkip(t *testing.T) {
	withPrivateHosts(t)
	var hits int
	srv := covrssFeedServer(t, func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = w.Write([]byte(covrssEmptyFeedXML))
	})
	f := feedRow{ID: 1, URL: srv.URL + "/feed", LastFetchAt: nowStr()}
	cfg := Config{IntervalMinutes: 60}

	// Not forced + fresh → skipped, no HTTP hit.
	oc := fetchFeedOutcome(context.Background(), f, cfg, false, nil)
	if !oc.fresh || hits != 0 {
		t.Errorf("fresh skip: fresh = %v, hits = %d; want true/0", oc.fresh, hits)
	}

	// Forced → fetched despite the fresh timestamp.
	oc = fetchFeedOutcome(context.Background(), f, cfg, true, nil)
	if oc.fresh || hits != 1 {
		t.Errorf("forced: fresh = %v, hits = %d; want false/1", oc.fresh, hits)
	}

	// Stale timestamp + not forced → fetched.
	f.LastFetchAt = time.Now().UTC().Add(-2 * time.Hour).Format(timeFormat)
	oc = fetchFeedOutcome(context.Background(), f, cfg, false, nil)
	if oc.fresh || hits != 2 {
		t.Errorf("stale: fresh = %v, hits = %d; want false/2", oc.fresh, hits)
	}

	// Unparseable timestamp + not forced → fetched (treated as stale).
	f.LastFetchAt = "garbage"
	oc = fetchFeedOutcome(context.Background(), f, cfg, false, nil)
	if oc.fresh || hits != 3 {
		t.Errorf("garbage ts: fresh = %v, hits = %d; want false/3", oc.fresh, hits)
	}
}

// TestCovrssLoadFeedRowsQueryError covers loadFeedRows' query error branch
// with a schema-less database.
func TestCovrssLoadFeedRowsQueryError(t *testing.T) {
	bare := covrssBareDB(t)
	if _, err := loadFeedRows(bare, 1); err == nil ||
		!strings.Contains(err.Error(), "load feeds") {
		t.Errorf("err = %v, want a load-feeds error", err)
	}
}
