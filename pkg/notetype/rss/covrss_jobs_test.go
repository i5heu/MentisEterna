package rss

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
)

// covrssRunCtx builds a jobs.RunContext for direct cron-task invocation.
// Progress must be non-nil: refreshFeedsTask calls it unconditionally.
func covrssRunCtx(d *db.DB, payload string, progress *[]string) *jobs.RunContext {
	rt := &jobs.RunContext{DB: d.DB, Payload: []byte(payload)}
	rt.Progress = func(done, total int, message string) {
		if progress != nil {
			*progress = append(*progress, message)
		}
	}
	return rt
}

// TestCovrssRefreshFeedsTaskInvalidPayload pins the payload-validation
// branch: a malformed action payload fails the run with a wrapped error
// instead of refreshing anything.
func TestCovrssRefreshFeedsTaskInvalidPayload(t *testing.T) {
	p, d, _ := covrssNewReader(t, "")
	var progress []string
	_, err := p.refreshFeedsTask(context.Background(), covrssRunCtx(d, "not-json", &progress))
	if err == nil || !strings.Contains(err.Error(), "invalid refresh payload") {
		t.Fatalf("err = %v, want invalid refresh payload", err)
	}
}

// TestCovrssRefreshFeedsTaskCronNoReaders covers the cron mode with an
// empty reader table: no readers due, plus the final progress heartbeat.
func TestCovrssRefreshFeedsTaskCronNoReaders(t *testing.T) {
	p, d, _ := covrssNewReader(t, "")
	// Remove the reader's config row so the reader list is empty.
	if _, err := d.Exec(`DELETE FROM ct_rss_config`); err != nil {
		t.Fatalf("clear config: %v", err)
	}
	var progress []string
	summary, err := p.refreshFeedsTask(context.Background(), covrssRunCtx(d, "", &progress))
	if err != nil {
		t.Fatalf("refreshFeedsTask: %v", err)
	}
	if summary != "no readers due" {
		t.Errorf("summary = %q, want %q", summary, "no readers due")
	}
	if len(progress) == 0 || progress[len(progress)-1] != "" {
		t.Errorf("progress heartbeat missing: %v", progress)
	}
}

// TestCovrssRefreshFeedsTaskForceMode covers the action-enqueued mode:
// payload {"note_id":N,"force":true} refreshes exactly that reader. The
// reader has no enabled feeds, so the refresh is a no-network no-op that
// still exercises the force dispatch.
func TestCovrssRefreshFeedsTaskForceMode(t *testing.T) {
	p, d, noteID := covrssNewReader(t, `{"feeds":[]}`)
	setNoteBody(t, d, noteID, "")

	summary, err := p.refreshFeedsTask(context.Background(),
		covrssRunCtx(d, `{"note_id":`+itoa(noteID)+`,"force":true}`, nil))
	if err != nil {
		t.Fatalf("refreshFeedsTask: %v", err)
	}
	if summary != "no enabled feeds" {
		t.Errorf("summary = %q, want %q", summary, "no enabled feeds")
	}

	// note_id alone implies force (pl.Force || pl.NoteID > 0).
	summary, err = p.refreshFeedsTask(context.Background(),
		covrssRunCtx(d, `{"note_id":`+itoa(noteID)+`}`, nil))
	if err != nil || summary != "no enabled feeds" {
		t.Errorf("note_id-only payload = (%q, %v), want force refresh", summary, err)
	}
}

// TestCovrssRefreshFeedsTaskCronDueReader covers the full cron path: a
// reader whose enabled feed was never fetched is due, gets refreshed
// against a loopback stub feed, and lands in the joined summary. A second
// reader whose feed was fetched recently is skipped as not due.
func TestCovrssRefreshFeedsTaskCronDueReader(t *testing.T) {
	withPrivateHosts(t)
	srv := covrssFeedServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(covrssEmptyFeedXML))
	})

	p, d, noteID := covrssNewReader(t, `{"feeds":[{"url":"`+srv.URL+`/feed.xml","name":"F","enabled":true}]}`)
	setNoteBody(t, d, noteID, "")

	// A second reader in the SAME database whose feed was fetched recently:
	// not due, must be skipped.
	otherID := plugintest.CreateNote(t, d, "Other Reader", p)
	tx, err := d.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := p.SaveConfig(context.Background(), tx, 0, otherID,
		jsonRaw(`{"feeds":[{"url":"https://b.example/rss","name":"B","enabled":true}],"interval_minutes":60}`)); err != nil {
		_ = tx.Rollback()
		t.Fatalf("SaveConfig other: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	setNoteBody(t, d, otherID, "")
	if _, err := d.Exec(`UPDATE ct_rss_feeds SET last_fetch_at = ? WHERE note_id = ?`, nowStr(), otherID); err != nil {
		t.Fatalf("stamp other fetch: %v", err)
	}

	var progress []string
	summary, err := p.refreshFeedsTask(context.Background(), covrssRunCtx(d, "", &progress))
	if err != nil {
		t.Fatalf("refreshFeedsTask: %v", err)
	}
	if !strings.Contains(summary, "1/2 reader(s)") {
		t.Errorf("summary = %q, want 1/2 readers refreshed", summary)
	}
	if !strings.Contains(summary, "1 ok") {
		t.Errorf("summary missing the due reader's refresh outcome: %q", summary)
	}
	// The not-due reader was skipped: its feed keeps no fetch status.
	var status string
	if err := d.QueryRow(`SELECT last_status FROM ct_rss_feeds WHERE note_id = ?`, otherID).Scan(&status); err != nil {
		t.Fatalf("load other feed: %v", err)
	}
	if status != "" {
		t.Errorf("not-due reader was refreshed: last_status = %q", status)
	}
	// Per-reader progress messages were emitted (plus the heartbeat).
	if len(progress) < 3 {
		t.Errorf("progress = %v, want per-reader messages plus heartbeat", progress)
	}
	_ = noteID
}

// TestCovrssRefreshDue covers every branch of the due-check: query error,
// no feeds, disabled feeds, never fetched, unparseable timestamp, fresh
// within the interval, and stale beyond it.
func TestCovrssRefreshDue(t *testing.T) {
	now := time.Now().UTC()

	// Query error (closed DB) → not due, never panics.
	if refreshDue(covrssClosedDB(t), 1, Config{IntervalMinutes: 60}, now) {
		t.Error("closed DB must report not due")
	}

	p, d, noteID := covrssNewReader(t, `{"feeds":[{"url":"https://a.example/rss","name":"A","enabled":true}],"interval_minutes":60}`)
	feedID := covrssFeedID(t, d, noteID)
	cfg := Config{IntervalMinutes: 60}

	// Never fetched (last_fetch_at NULL → '') → due.
	if !refreshDue(d.DB, noteID, cfg, now) {
		t.Error("never-fetched feed must be due")
	}

	// Disabled feed → skipped, not due.
	if _, err := d.Exec(`UPDATE ct_rss_feeds SET enabled = 0 WHERE id = ?`, feedID); err != nil {
		t.Fatalf("disable feed: %v", err)
	}
	if refreshDue(d.DB, noteID, cfg, now) {
		t.Error("disabled feed must not be due")
	}
	if _, err := d.Exec(`UPDATE ct_rss_feeds SET enabled = 1 WHERE id = ?`, feedID); err != nil {
		t.Fatalf("re-enable feed: %v", err)
	}

	// Unparseable timestamp → treated as never fetched → due.
	if _, err := d.Exec(`UPDATE ct_rss_feeds SET last_fetch_at = 'garbage' WHERE id = ?`, feedID); err != nil {
		t.Fatalf("set garbage: %v", err)
	}
	if !refreshDue(d.DB, noteID, cfg, now) {
		t.Error("unparseable last_fetch_at must be due")
	}

	// Fresh within the interval → not due.
	if _, err := d.Exec(`UPDATE ct_rss_feeds SET last_fetch_at = ? WHERE id = ?`, nowStr(), feedID); err != nil {
		t.Fatalf("stamp now: %v", err)
	}
	if refreshDue(d.DB, noteID, cfg, now) {
		t.Error("just-fetched feed must not be due")
	}

	// Stale beyond the interval → due.
	old := now.Add(-2 * time.Hour).Format(timeFormat)
	if _, err := d.Exec(`UPDATE ct_rss_feeds SET last_fetch_at = ? WHERE id = ?`, old, feedID); err != nil {
		t.Fatalf("stamp old: %v", err)
	}
	if !refreshDue(d.DB, noteID, cfg, now) {
		t.Error("stale feed must be due")
	}

	// A reader with no feeds at all → not due.
	emptyID := plugintest.CreateNote(t, d, "Empty", p)
	if refreshDue(d.DB, emptyID, cfg, now) {
		t.Error("feedless reader must not be due")
	}
}

// TestCovrssJoinNonEmpty pins the summary joiner: empty parts are dropped,
// the separator only appears between non-empty parts.
func TestCovrssJoinNonEmpty(t *testing.T) {
	if got := joinNonEmpty("; ", nil); got != "" {
		t.Errorf("nil parts = %q, want empty", got)
	}
	if got := joinNonEmpty("; ", []string{"", "a", "", "b", ""}); got != "a; b" {
		t.Errorf("mixed parts = %q, want %q", got, "a; b")
	}
	if got := joinNonEmpty(", ", []string{"x"}); got != "x" {
		t.Errorf("single part = %q, want %q", got, "x")
	}
}
