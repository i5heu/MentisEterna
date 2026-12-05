package rss

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/i5heu/MentisEterna/internal/jobs"
)

// refreshFeedsTask is the cron job task (definition "rss/refresh_feeds").
// Two invocation modes:
//
//   - cron-scheduled: payload nil/empty → refresh every due reader (per-feed
//     interval_minutes freshness),
//   - action-enqueued: payload {"note_id":N,"force":true} → force-refresh all
//     enabled feeds of that one reader.
func (p *Plugin) refreshFeedsTask(ctx context.Context, rt *jobs.RunContext) (string, error) {
	db, payload := rt.DB, rt.Payload
	noteID, force := int64(0), false
	if len(payload) > 0 {
		var pl struct {
			NoteID int64 `json:"note_id"`
			Force  bool  `json:"force"`
		}
		if err := json.Unmarshal(payload, &pl); err != nil {
			return "", fmt.Errorf("rss: invalid refresh payload: %w", err)
		}
		noteID, force = pl.NoteID, pl.Force || pl.NoteID > 0
	}

	// Force mode: one reader, everything refreshed.
	if noteID > 0 {
		return refreshNote(db, noteID, force)
	}

	// Cron mode: iterate readers, refresh those with due feeds.
	now := time.Now().UTC()
	rows, err := db.Query(`SELECT note_id FROM ct_rss_config`)
	if err != nil {
		return "", fmt.Errorf("rss: list readers: %w", err)
	}
	var noteIDs []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return "", fmt.Errorf("rss: scan reader: %w", err)
		}
		noteIDs = append(noteIDs, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return "", fmt.Errorf("rss: iterate readers: %w", err)
	}
	_ = rows.Close()

	// Poll every reader's active batch jobs on EVERY tick, independently of
	// the per-reader fetch intervals: a finished Mistral batch job must be
	// applied within one cron period (~15 min), not within the reader's
	// own interval (60+ min by default). Cheap when nothing is in flight.
	batchApplied := applyDueBatchJobs(db, 0)

	summaries := make([]string, 0, len(noteIDs))
	done := 0
	for _, id := range noteIDs {
		// Coarse live progress for the job queue UI (per-article progress
		// still streams through the plugin's own ProgressReporter).
		rt.Progress(done, len(noteIDs), fmt.Sprintf("reader %d/%d", done+1, len(noteIDs)))
		cfg, err := loadConfigRow(db, id)
		if err != nil {
			summaries = append(summaries, fmt.Sprintf("reader %d: %v", id, err))
			continue
		}
		if !refreshDue(db, id, cfg, now) {
			continue
		}
		summary, err := refreshNote(db, id, false)
		if err != nil {
			return "", err
		}
		summaries = append(summaries, fmt.Sprintf("note %d: %s", id, summary))
		done++
	}
	rt.Progress(len(noteIDs), len(noteIDs), "")
	if batchApplied > 0 {
		summaries = append(summaries, fmt.Sprintf("batch: %d result(s) applied", batchApplied))
	}
	if len(summaries) == 0 {
		return "no readers due", nil
	}
	total := 0
	if err := db.QueryRow(`SELECT COUNT(*) FROM ct_rss_config`).Scan(&total); err != nil {
		return "", fmt.Errorf("rss: count readers: %w", err)
	}
	return fmt.Sprintf("%d/%d reader(s): %s", len(summaries), total, joinNonEmpty("; ", summaries)), nil
}

func joinNonEmpty(sep string, parts []string) string {
	out := ""
	for _, p := range parts {
		if p == "" {
			continue
		}
		if out != "" {
			out += sep
		}
		out += p
	}
	return out
}

// refreshDue reports whether any enabled feed of the reader is due for a
// fetch under its interval (or has never been fetched).
func refreshDue(db *sql.DB, noteID int64, cfg Config, now time.Time) bool {
	rows, err := db.Query(
		`SELECT COALESCE(last_fetch_at, ''), enabled FROM ct_rss_feeds WHERE note_id = ?`, noteID,
	)
	if err != nil {
		return false
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var lastFetch string
		var enabled int
		if err := rows.Scan(&lastFetch, &enabled); err != nil {
			return false
		}
		if enabled == 0 {
			continue
		}
		if lastFetch == "" {
			return true
		}
		if t := parseDBTime(lastFetch); t.IsZero() {
			return true
		} else if now.Sub(t) >= time.Duration(cfg.IntervalMinutes)*time.Minute {
			return true
		}
	}
	return false
}
