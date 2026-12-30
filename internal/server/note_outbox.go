package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/internal/sqliteutil"
)

const (
	noteOutboxKindJob  = "job"
	noteOutboxKindLive = "live"

	noteOutboxMaxAttempts           = 20
	noteOutboxDeadLetterNextAttempt = "9999-12-31T23:59:59.000Z"
)

type noteOutboxJobPayload struct {
	PluginID string          `json:"plugin_id"`
	JobName  string          `json:"job_name"`
	Payload  json.RawMessage `json:"payload,omitempty"`
}

type noteOutboxLivePayload struct {
	Reason        string  `json:"reason"`
	NoteIDs       []int64 `json:"note_ids"`
	IncludeParent bool    `json:"include_parent,omitempty"`
}

type noteOutboxItem struct {
	id      int64
	kind    string
	noteID  int64
	payload string
}

// noteOutboxDispatcher persists side-effect intent with the note write and
// dispatches it afterward. Job insertion and intent deletion share one
// transaction. Live publication happens before intent deletion, so a crash
// can cause a duplicate notification but cannot silently lose the intent.
type noteOutboxDispatcher struct {
	db   *sql.DB
	jobs *jobs.Manager
	live *liveHub

	mu   sync.Mutex
	wake chan struct{}

	// beforeDispatch is an optional deterministic test hook run after the
	// intent is loaded and before any side effect. Production leaves it nil.
	beforeDispatch func()
}

func newNoteOutboxDispatcher(db *sql.DB, jobManager *jobs.Manager, live *liveHub) *noteOutboxDispatcher {
	return &noteOutboxDispatcher{db: db, jobs: jobManager, live: live, wake: make(chan struct{}, 1)}
}

func (d *noteOutboxDispatcher) kick() {
	if d == nil {
		return
	}
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// recordJobTx adds a job intent to the caller's note transaction. A missing
// job definition is deliberately left for the dispatcher to discard with the
// same log-only behavior as the legacy enqueue helpers.
func (d *noteOutboxDispatcher) recordJobTx(ctx context.Context, tx sqliteutil.DBTX, noteID int64, pluginID, jobName string, payload []byte) (bool, error) {
	if d == nil || d.jobs == nil {
		return false, nil
	}
	encoded, err := json.Marshal(noteOutboxJobPayload{PluginID: pluginID, JobName: jobName, Payload: payload})
	if err != nil {
		return false, fmt.Errorf("encode outbox job: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO note_outbox(kind, note_id, payload) VALUES (?, ?, ?)`,
		noteOutboxKindJob, noteID, string(encoded),
	); err != nil {
		return false, err
	}
	return true, nil
}

func (d *noteOutboxDispatcher) recordLiveTx(ctx context.Context, tx sqliteutil.DBTX, noteID int64, reason string, noteIDs ...int64) (bool, error) {
	normalized := uniquePositiveNoteIDs(noteIDs)
	if len(normalized) == 0 {
		return false, nil
	}
	return d.recordLivePayloadTx(ctx, tx, noteID, noteOutboxLivePayload{Reason: reason, NoteIDs: normalized})
}

// recordLiveParentTx records an intent whose parent ID is resolved after the
// note commit, matching the inline-content endpoint's response-time read.
func (d *noteOutboxDispatcher) recordLiveParentTx(ctx context.Context, tx sqliteutil.DBTX, noteID int64, reason string) (bool, error) {
	return d.recordLivePayloadTx(ctx, tx, noteID, noteOutboxLivePayload{
		Reason: reason, NoteIDs: []int64{noteID}, IncludeParent: true,
	})
}

func (d *noteOutboxDispatcher) recordLivePayloadTx(ctx context.Context, tx sqliteutil.DBTX, noteID int64, payload noteOutboxLivePayload) (bool, error) {
	if d == nil || d.live == nil {
		return false, nil
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return false, fmt.Errorf("encode outbox live event: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO note_outbox(kind, note_id, payload) VALUES (?, ?, ?)`,
		noteOutboxKindLive, noteID, string(encoded),
	); err != nil {
		return false, err
	}
	return true, nil
}

// drain dispatches all currently due intents in ID order. It is safe to call
// from both a request path and the background loop; the mutex prevents two
// local drainers from publishing the same live intent concurrently.
func (d *noteOutboxDispatcher) drain(ctx context.Context) error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()

	rows, err := d.db.QueryContext(ctx, `
		SELECT id, kind, note_id, payload FROM note_outbox
		WHERE next_attempt_at <= strftime('%Y-%m-%dT%H:%M:%fZ','now')
		ORDER BY id
	`)
	if err != nil {
		return err
	}
	items := make([]noteOutboxItem, 0)
	for rows.Next() {
		var item noteOutboxItem
		if err := rows.Scan(&item.id, &item.kind, &item.noteID, &item.payload); err != nil {
			_ = rows.Close()
			return err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()

	var firstErr error
	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return err
		}
		result, err := d.dispatchOne(ctx, item.id)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				// Caller cancellation is not a delivery failure. The immediate
				// transaction rolled back, so leave the intent due without
				// consuming one of its bounded delivery attempts.
				return errors.Join(err, ctxErr)
			}
			log.Printf("outbox: dispatch id=%d kind=%s: %v", item.id, item.kind, err)
			if markErr := d.markFailure(item.id, err); markErr != nil {
				log.Printf("outbox: ERROR record failure id=%d kind=%s: %v", item.id, item.kind, markErr)
				if firstErr == nil {
					firstErr = markErr
				}
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if result.discardErr != nil {
			log.Printf("outbox: discard id=%d kind=%s: %v", item.id, item.kind, result.discardErr)
		}
		if result.receipt.RunID > 0 {
			d.jobs.AnnounceEnqueued(result.receipt)
		}
	}
	return firstErr
}

type noteOutboxDispatchResult struct {
	receipt    jobs.EnqueueReceipt
	discardErr error
}

func (d *noteOutboxDispatcher) dispatchOne(ctx context.Context, id int64) (noteOutboxDispatchResult, error) {
	var result noteOutboxDispatchResult
	err := sqliteutil.WithImmediate(ctx, d.db, func(tx sqliteutil.DBTX) error {
		var item noteOutboxItem
		err := tx.QueryRowContext(ctx, `
			SELECT id, kind, note_id, payload FROM note_outbox
			WHERE id = ? AND next_attempt_at <= strftime('%Y-%m-%dT%H:%M:%fZ','now')
		`, id).Scan(&item.id, &item.kind, &item.noteID, &item.payload)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if d.beforeDispatch != nil {
			d.beforeDispatch()
		}
		if err := ctx.Err(); err != nil {
			return err
		}

		switch item.kind {
		case noteOutboxKindJob:
			var payload noteOutboxJobPayload
			if err := json.Unmarshal([]byte(item.payload), &payload); err != nil {
				result.discardErr = fmt.Errorf("invalid job payload: %w", err)
				return deleteNoteOutboxRow(ctx, tx, id)
			}
			if d.jobs == nil {
				return fmt.Errorf("job manager is not configured")
			}
			receipt, err := d.jobs.EnqueueTx(ctx, tx, payload.PluginID, payload.JobName, payload.Payload)
			if errors.Is(err, sql.ErrNoRows) {
				result.discardErr = err
				return deleteNoteOutboxRow(ctx, tx, id)
			}
			if err != nil {
				return err
			}
			if receipt.Duplicate {
				// M-23: an identical run is already active (same job + same
				// payload — the payloads carry only the note id, so every
				// re-save of a note dedupes against its in-flight run).
				// Deleting the intent here would lose the re-index/re-tag
				// intent forever: the in-flight run may already have read the
				// pre-save note state, so its commit leaves the index stale
				// with no run left to repair it. Re-arm the intent instead —
				// the next drain pass re-enqueues once the active run reaches
				// a terminal state.
				_, err := tx.ExecContext(ctx, `
					UPDATE note_outbox
					SET next_attempt_at = strftime('%Y-%m-%dT%H:%M:%fZ','now','+1 second')
					WHERE id = ?`, id)
				return err
			}
			result.receipt = receipt
			return deleteNoteOutboxRow(ctx, tx, id)

		case noteOutboxKindLive:
			var payload noteOutboxLivePayload
			if err := json.Unmarshal([]byte(item.payload), &payload); err != nil {
				result.discardErr = fmt.Errorf("invalid live payload: %w", err)
				return deleteNoteOutboxRow(ctx, tx, id)
			}
			if d.live == nil {
				return fmt.Errorf("live hub is not configured")
			}
			noteIDs := append([]int64(nil), payload.NoteIDs...)
			if payload.IncludeParent {
				var parentID sql.NullInt64
				err := tx.QueryRowContext(ctx, `SELECT parent_id FROM notes WHERE id = ?`, item.noteID).Scan(&parentID)
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return err
				}
				if err == nil && parentID.Valid && parentID.Int64 > 0 {
					noteIDs = append(noteIDs, parentID.Int64)
				}
			}
			d.live.publishReplayable(liveMessage{
				Type: liveTypeNotesChange, Reason: payload.Reason, NoteIDs: uniquePositiveNoteIDs(noteIDs),
			})
			return deleteNoteOutboxRow(ctx, tx, id)

		default:
			result.discardErr = fmt.Errorf("unknown outbox kind %q", item.kind)
			return deleteNoteOutboxRow(ctx, tx, id)
		}
	})
	return result, err
}

func deleteNoteOutboxRow(ctx context.Context, tx sqliteutil.DBTX, id int64) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM note_outbox WHERE id = ?`, id)
	return err
}

func (d *noteOutboxDispatcher) markFailure(id int64, dispatchErr error) error {
	if d == nil || d.db == nil {
		return nil
	}
	// Use a fresh context for the bookkeeping write: the dispatch context may
	// already be canceled, but the intent must remain visible for restart.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var attempts int
	err := d.db.QueryRowContext(ctx, `
		UPDATE note_outbox
		SET attempts = attempts + 1, last_error = ?,
		    next_attempt_at = CASE
		        WHEN attempts + 1 >= ? THEN ?
		        ELSE strftime('%Y-%m-%dT%H:%M:%fZ','now','+1 second')
		    END
		WHERE id = ?
		RETURNING attempts
	`, dispatchErr.Error(), noteOutboxMaxAttempts, noteOutboxDeadLetterNextAttempt, id).Scan(&attempts)
	if err != nil {
		return fmt.Errorf("record outbox failure for id %d: %w", id, err)
	}
	if attempts >= noteOutboxMaxAttempts {
		// The row is retained as a dead letter. An operator can retry it by
		// resetting next_attempt_at; a successful dispatch then deletes it.
		log.Printf("outbox: ERROR dead-lettered id=%d after %d attempts; reset next_attempt_at to retry: %v", id, attempts, dispatchErr)
	}
	return nil
}

func (d *noteOutboxDispatcher) run(ctx context.Context) {
	if d == nil {
		return
	}
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := d.drain(ctx); err != nil && ctx.Err() == nil {
			log.Printf("outbox: drain: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-d.wake:
		case <-ticker.C:
		}
	}
}
