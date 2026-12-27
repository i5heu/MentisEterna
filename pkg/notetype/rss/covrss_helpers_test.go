package rss

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
)

// covrssBareDB opens a truly bare in-memory SQLite database: no app
// migrations, no plugin schema. Error-path tests use it to make specific
// queries fail with "no such table" while others keep working. The driver
// is registered by internal/db's import of mattn/go-sqlite3.
func covrssBareDB(t *testing.T) *sql.DB {
	t.Helper()
	sqldb, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open bare db: %v", err)
	}
	t.Cleanup(func() { _ = sqldb.Close() })
	return sqldb
}

// covrssClosedDB returns an already-closed *sql.DB: every operation fails
// with sql.ErrDBClosed — the deterministic way to exercise DB-error
// branches without breaking shared fixtures.
func covrssClosedDB(t *testing.T) *sql.DB {
	t.Helper()
	sqldb, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := sqldb.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	return sqldb
}

// covrssFailTrigger installs a BEFORE <event> trigger on <table> that
// raises FAIL: every matching write errors while reads keep working. This
// is the deterministic seam for "the UPDATE/INSERT/DELETE fails" branches.
// event is one of UPDATE/INSERT/DELETE; name must be unique per database.
func covrssFailTrigger(t *testing.T, d *db.DB, name, event, table string) {
	t.Helper()
	if _, err := d.Exec(`CREATE TRIGGER ` + name + ` BEFORE ` + event + ` ON ` + table +
		` BEGIN SELECT RAISE(FAIL, 'covrss: write refused'); END`); err != nil {
		t.Fatalf("create trigger %s: %v", name, err)
	}
}

// covrssChatServer is an OpenAI-compatible chat-completions stub: it answers
// POST /v1/chat/completions with the given status and assistant content.
// Used to exercise the production llmClassifier/llmSummarizer seams without
// any real LLM backend.
func covrssChatServer(t *testing.T, status int, content string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		if status != http.StatusOK {
			http.Error(w, "covrss: backend down", status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{
				"index":         0,
				"finish_reason": "stop",
				"message":       map[string]any{"role": "assistant", "content": content},
			}},
			"usage": map[string]any{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// covrssEmptyFeedXML is a valid RSS 2.0 document with a channel title and
// no items — enough for a successful fetch+parse with zero new articles.
const covrssEmptyFeedXML = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>CovRSS Feed</title></channel></rss>`

// covrssFeedServer serves handler over HTTP on a loopback listener. Tests
// must call withPrivateHosts(t) so the SSRF dial guard allows the dial.
func covrssFeedServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv
}

// covrssNewReader builds a fresh plugin instance, an in-memory DB with the
// plugin schema, and one reader note with the given config payload saved.
// A fresh *Plugin (not the registry singleton) keeps enqueue/progress
// injections test-local.
func covrssNewReader(t *testing.T, configJSON string) (*Plugin, *db.DB, int64) {
	t.Helper()
	p := &Plugin{}
	d := plugintest.DB(t, p)
	noteID := plugintest.CreateNote(t, d, "CovRSS Reader", p)
	if configJSON != "" {
		tx, err := d.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		if err := p.SaveConfig(context.Background(), tx, 0, noteID, jsonRaw(configJSON)); err != nil {
			_ = tx.Rollback()
			t.Fatalf("SaveConfig: %v", err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("commit: %v", err)
		}
	}
	return p, d, noteID
}

// covrssFeedID loads the single feed id of a reader note.
func covrssFeedID(t *testing.T, d *db.DB, noteID int64) int64 {
	t.Helper()
	var feedID int64
	if err := d.QueryRow(`SELECT id FROM ct_rss_feeds WHERE note_id = ?`, noteID).Scan(&feedID); err != nil {
		t.Fatalf("load feed: %v", err)
	}
	return feedID
}

// covrssInsertItem inserts one item row on a feed and returns its id.
func covrssInsertItem(t *testing.T, d *db.DB, feedID int64, key, title, content string) int64 {
	t.Helper()
	res, err := d.Exec(
		`INSERT INTO ct_rss_items (feed_id, item_key, title, fetched_at, feed_content)
		 VALUES (?, ?, ?, ?, ?)`, feedID, key, title, nowStr(), content,
	)
	if err != nil {
		t.Fatalf("insert item %s: %v", key, err)
	}
	id, _ := res.LastInsertId()
	return id
}
