package rss

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/db"
)

// TestCovrssNormalizeFillsDefaults pins Config.normalize's default-filling
// branches directly: zero values become the documented defaults, below-min
// values clamp to the minimum, nil feeds become an empty list, and feed
// URLs/names are canonicalized.
func TestCovrssNormalizeFillsDefaults(t *testing.T) {
	// All-zero config → every default fires.
	cfg := Config{}
	cfg.normalize()
	if cfg.IntervalMinutes != defaultInterval {
		t.Errorf("IntervalMinutes = %d, want default %d", cfg.IntervalMinutes, defaultInterval)
	}
	if cfg.MaxItemsPerFeed != defaultMaxItems {
		t.Errorf("MaxItemsPerFeed = %d, want default %d", cfg.MaxItemsPerFeed, defaultMaxItems)
	}
	if cfg.RetentionDays != defaultRetention {
		t.Errorf("RetentionDays = %d, want default %d", cfg.RetentionDays, defaultRetention)
	}
	if cfg.Feeds == nil {
		t.Error("Feeds must be non-nil after normalize")
	}

	// Below-minimum values clamp up to the minima.
	cfg = Config{IntervalMinutes: 1, MaxItemsPerFeed: 1, RetentionDays: 1}
	cfg.normalize()
	if cfg.IntervalMinutes != minIntervalMins {
		t.Errorf("IntervalMinutes = %d, want min %d", cfg.IntervalMinutes, minIntervalMins)
	}
	if cfg.MaxItemsPerFeed != minMaxItems {
		t.Errorf("MaxItemsPerFeed = %d, want min %d", cfg.MaxItemsPerFeed, minMaxItems)
	}
	if cfg.RetentionDays != minRetentionDays {
		t.Errorf("RetentionDays = %d, want min %d", cfg.RetentionDays, minRetentionDays)
	}

	// Feed canonicalization: URL trimmed of space and trailing slashes,
	// name trimmed of surrounding space.
	cfg = Config{Feeds: []Feed{{URL: "  https://a.example/rss///  ", Name: "  A  "}}}
	cfg.normalize()
	if cfg.Feeds[0].URL != "https://a.example/rss" {
		t.Errorf("URL = %q, want canonicalized", cfg.Feeds[0].URL)
	}
	if cfg.Feeds[0].Name != "A" {
		t.Errorf("Name = %q, want trimmed", cfg.Feeds[0].Name)
	}
}

// TestCovrssValidateConfigEmptyAndMalformed covers ValidateConfig's
// early-out branches: an empty payload is valid (nothing to check) and a
// malformed JSON payload is rejected with a wrapped error.
func TestCovrssValidateConfigEmptyAndMalformed(t *testing.T) {
	p := &Plugin{}
	if err := p.ValidateConfig(nil); err != nil {
		t.Errorf("empty payload: %v, want nil", err)
	}
	if err := p.ValidateConfig(jsonRaw("")); err != nil {
		t.Errorf("empty raw payload: %v, want nil", err)
	}
	if err := p.ValidateConfig(jsonRaw("not json")); err == nil {
		t.Error("malformed payload: expected an error")
	} else if !strings.Contains(err.Error(), "invalid payload") {
		t.Errorf("err = %v, want invalid payload", err)
	}
}

// TestCovrssValidateConfigNumericBounds covers the numeric bound checks
// that the existing table test does not reach: max_items_per_feed and
// retention_days beyond their maxima (and below zero).
func TestCovrssValidateConfigNumericBounds(t *testing.T) {
	cases := []struct {
		name    string
		cfg     Config
		wantErr string
	}{
		{"max items over max", Config{MaxItemsPerFeed: maxMaxItems + 1}, "max_items_per_feed"},
		{"max items negative", Config{MaxItemsPerFeed: -1}, "max_items_per_feed"},
		{"retention over max", Config{RetentionDays: maxRetentionDays + 1}, "retention_days"},
		{"retention negative", Config{RetentionDays: -1}, "retention_days"},
		{"interval negative", Config{IntervalMinutes: -1}, "interval_minutes"},
		{"threshold over max", Config{RejectThreshold: maxThreshold + 1}, "reject_threshold"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateConfig(tc.cfg)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("err = %v, want an error containing %q", err, tc.wantErr)
			}
		})
	}
}

// TestCovrssSaveConfigRejectsBadPayload covers SaveConfig's payload
// validation: malformed JSON and semantically invalid configs are rejected
// inside the transaction before anything is written.
func TestCovrssSaveConfigRejectsBadPayload(t *testing.T) {
	p, d, noteID := covrssNewReader(t, "")

	save := func(raw string) error {
		tx, err := d.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback() }()
		return p.SaveConfig(context.Background(), tx, 0, noteID, jsonRaw(raw))
	}

	if err := save("not json"); err == nil || !strings.Contains(err.Error(), "unmarshal payload") {
		t.Errorf("malformed JSON: err = %v, want unmarshal payload error", err)
	}
	if err := save(`{"feeds":[{"url":"ftp://bad.example/feed"}]}`); err == nil || !strings.Contains(err.Error(), "http(s)") {
		t.Errorf("invalid feed URL: err = %v, want validation error", err)
	}
	// Nothing was persisted by the failed saves.
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM ct_rss_config WHERE note_id = ?`, noteID).Scan(&n); err != nil {
		t.Fatalf("count config: %v", err)
	}
	if n != 0 {
		t.Errorf("config rows = %d, want 0 after failed saves", n)
	}
}

// TestCovrssSaveConfigEmptyFeedsList covers the empty-feeds sync branch:
// saving an explicit empty feed list takes the blanket-delete path and
// LoadConfig reports an empty (non-nil) feed list.
func TestCovrssSaveConfigEmptyFeedsList(t *testing.T) {
	p, d, noteID := covrssNewReader(t, `{"feeds":[{"url":"https://a.example/rss","name":"A","enabled":true}]}`)
	feedID := covrssFeedID(t, d, noteID)
	covrssInsertItem(t, d, feedID, "k1", "Item", "content")

	// Save with an explicit empty list: the old feed and its items cascade
	// away through the blanket delete.
	tx, err := d.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := p.SaveConfig(context.Background(), tx, 0, noteID, jsonRaw(`{"feeds":[]}`)); err != nil {
		_ = tx.Rollback()
		t.Fatalf("SaveConfig: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	var feeds, items int
	if err := d.QueryRow(`SELECT COUNT(*) FROM ct_rss_feeds WHERE note_id = ?`, noteID).Scan(&feeds); err != nil {
		t.Fatalf("count feeds: %v", err)
	}
	if err := d.QueryRow(`SELECT COUNT(*) FROM ct_rss_items`).Scan(&items); err != nil {
		t.Fatalf("count items: %v", err)
	}
	if feeds != 0 || items != 0 {
		t.Errorf("feeds=%d items=%d, want 0/0 after empty-list save", feeds, items)
	}

	// LoadConfig on the empty state returns a non-nil empty feed list.
	raw, err := p.LoadConfig(context.Background(), d.DB, 0, noteID)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if cfg.Feeds == nil || len(cfg.Feeds) != 0 {
		t.Errorf("Feeds = %#v, want non-nil empty", cfg.Feeds)
	}
}

// TestCovrssLoadConfigDBErrors covers LoadConfig/loadConfigRow failure
// branches with deterministic database states: a closed DB (every query
// fails) and a schema where the config table exists but the feeds table
// does not.
func TestCovrssLoadConfigDBErrors(t *testing.T) {
	p := &Plugin{}

	// Closed DB: the config query itself fails.
	if _, err := p.LoadConfig(context.Background(), covrssClosedDB(t), 0, 1); err == nil {
		t.Error("closed DB: expected a load error")
	}
	if _, err := loadConfigRow(covrssClosedDB(t), 1); err == nil {
		t.Error("closed DB: expected a loadConfigRow error")
	}

	// Config table present with a row, feeds table missing: the settings
	// load succeeds and the feeds query fails.
	bare := covrssBareDB(t)
	if _, err := bare.Exec(`CREATE TABLE ct_rss_config (
		note_id INTEGER PRIMARY KEY, interval_minutes INTEGER NOT NULL DEFAULT 60,
		auto_classify INTEGER NOT NULL DEFAULT 1, fetch_full_content INTEGER NOT NULL DEFAULT 1,
		max_items_per_feed INTEGER NOT NULL DEFAULT 100, retention_days INTEGER NOT NULL DEFAULT 90,
		reject_threshold REAL NOT NULL DEFAULT 5, use_batch INTEGER NOT NULL DEFAULT 1)`); err != nil {
		t.Fatalf("create config: %v", err)
	}
	if _, err := bare.Exec(`INSERT INTO ct_rss_config (note_id) VALUES (1)`); err != nil {
		t.Fatalf("insert config: %v", err)
	}
	if _, err := p.LoadConfig(context.Background(), bare, 0, 1); err == nil ||
		!strings.Contains(err.Error(), "load feeds") {
		t.Errorf("err = %v, want a load-feeds error", err)
	}

	// Feeds table present but with an unscannable enabled value: the row
	// scan fails. SQLite's flexible typing stores 'abc' in an INTEGER
	// column as TEXT, which cannot scan into an int.
	if _, err := bare.Exec(`CREATE TABLE ct_rss_feeds (id INTEGER PRIMARY KEY, note_id INTEGER, url TEXT, name TEXT, enabled INTEGER)`); err != nil {
		t.Fatalf("create feeds: %v", err)
	}
	if _, err := bare.Exec(`INSERT INTO ct_rss_feeds (note_id, url, name, enabled) VALUES (1, 'https://a.example/rss', 'A', 'abc')`); err != nil {
		t.Fatalf("insert feed: %v", err)
	}
	if _, err := p.LoadConfig(context.Background(), bare, 0, 1); err == nil ||
		!strings.Contains(err.Error(), "scan feed") {
		t.Errorf("err = %v, want a scan-feed error", err)
	}
}

// TestCovrssSaveConfigSchemaErrors covers SaveConfig's write-error branches
// with minimal hand-built schemas: a missing config table (delete fails), a
// config table that rejects the insert, a missing feeds table (update
// fails), and a feeds table whose insert violates a NOT NULL column.
func TestCovrssSaveConfigSchemaErrors(t *testing.T) {
	p := &Plugin{}
	ctx := context.Background()

	saveOn := func(t *testing.T, sqldb *db.DB, setup string, wantErr string) {
		t.Helper()
		if setup != "" {
			if _, err := sqldb.Exec(setup); err != nil {
				t.Fatalf("setup: %v", err)
			}
		}
		tx, err := sqldb.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback() }()
		err = p.SaveConfig(ctx, tx, 0, 1, jsonRaw(`{"feeds":[{"url":"https://a.example/rss","name":"A","enabled":true}]}`))
		if err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Errorf("err = %v, want an error containing %q", err, wantErr)
		}
	}

	// No ct_rss_config at all: the settings DELETE fails.
	t.Run("delete config", func(t *testing.T) {
		bare := covrssBareDB(t)
		saveOn(t, &db.DB{DB: bare}, "", "delete config")
	})

	// ct_rss_config exists but rejects the INSERT (extra NOT NULL column
	// without default): the DELETE succeeds, the INSERT fails.
	t.Run("insert config", func(t *testing.T) {
		bare := covrssBareDB(t)
		saveOn(t, &db.DB{DB: bare}, `CREATE TABLE ct_rss_config (
			note_id INTEGER PRIMARY KEY, interval_minutes INTEGER, auto_classify INTEGER,
			fetch_full_content INTEGER, max_items_per_feed INTEGER, retention_days INTEGER,
			reject_threshold REAL, use_batch INTEGER, extra TEXT NOT NULL)`, "insert config")
	})

	// Config writes fine, but ct_rss_feeds is missing: the feed UPDATE fails.
	t.Run("update feed", func(t *testing.T) {
		bare := covrssBareDB(t)
		saveOn(t, &db.DB{DB: bare}, `CREATE TABLE ct_rss_config (
			note_id INTEGER PRIMARY KEY, interval_minutes INTEGER, auto_classify INTEGER,
			fetch_full_content INTEGER, max_items_per_feed INTEGER, retention_days INTEGER,
			reject_threshold REAL, use_batch INTEGER)`, "update feed")
	})

	// Feeds table exists and updates, but the INSERT violates an extra
	// NOT NULL column: RowsAffected is 0 on the UPDATE, then INSERT fails.
	t.Run("insert feed", func(t *testing.T) {
		bare := covrssBareDB(t)
		saveOn(t, &db.DB{DB: bare}, `CREATE TABLE ct_rss_config (
			note_id INTEGER PRIMARY KEY, interval_minutes INTEGER, auto_classify INTEGER,
			fetch_full_content INTEGER, max_items_per_feed INTEGER, retention_days INTEGER,
			reject_threshold REAL, use_batch INTEGER);
			CREATE TABLE ct_rss_feeds (
			id INTEGER PRIMARY KEY AUTOINCREMENT, note_id INTEGER NOT NULL, url TEXT NOT NULL,
			name TEXT NOT NULL DEFAULT '', enabled INTEGER NOT NULL DEFAULT 1,
			extra TEXT NOT NULL)`, "insert feed")
	})
}

// TestCovrssLoadConfigRowDefaults pins loadConfigRow's no-row degradation:
// a note without a persisted settings row loads the built-in defaults.
func TestCovrssLoadConfigRowDefaults(t *testing.T) {
	p, d, noteID := covrssNewReader(t, "")
	cfg, err := loadConfigRow(d.DB, noteID)
	if err != nil {
		t.Fatalf("loadConfigRow: %v", err)
	}
	if cfg.IntervalMinutes != defaultInterval || !cfg.AutoClassify || !cfg.UseBatch ||
		cfg.RejectThreshold != defaultThreshold {
		t.Errorf("defaults = %+v, want the built-in defaults", cfg)
	}
	_ = p
}
