// Package notebody centralizes writes to the append-only note revision table.
package notebody

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

const maxUpdateAttempts = 64

// DB is implemented by both sql.DB and sql.Tx.
type DB interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// LoadLatest returns the ID and body of the current revision. It returns
// sql.ErrNoRows when the note has no revisions yet.
func LoadLatest(ctx context.Context, db DB, noteID int64) (int64, string, error) {
	var id int64
	var body string
	err := db.QueryRowContext(ctx,
		`SELECT id, body FROM updates WHERE note_id = ? ORDER BY id DESC LIMIT 1`, noteID,
	).Scan(&id, &body)
	return id, body, err
}

// Insert appends an unconditional revision inside the caller's transaction or
// directly on the supplied database.
func Insert(ctx context.Context, db DB, noteID int64, body string) error {
	_, err := db.ExecContext(ctx,
		`INSERT INTO updates (note_id, body) VALUES (?, ?)`, noteID, body,
	)
	return err
}

// InsertIfLatest appends body only when lastID is still the newest revision.
// The comparison and insert are one SQLite statement, so a concurrent writer
// makes this return false instead of allowing a stale read to overwrite the
// current body. A false result means the caller should re-read and retry.
func InsertIfLatest(ctx context.Context, db DB, noteID, lastID int64, body string) (bool, error) {
	result, err := db.ExecContext(ctx, `
		INSERT INTO updates (note_id, body)
		SELECT ?, ?
		WHERE (SELECT COALESCE(MAX(id), 0) FROM updates WHERE note_id = ?) = ?
	`, noteID, body, noteID, lastID)
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	switch rows {
	case 0:
		return false, nil
	case 1:
		return true, nil
	default:
		return false, fmt.Errorf("note %d: guarded revision insert affected %d rows", noteID, rows)
	}
}

// Append adds text to the current body with the same whitespace semantics as
// the ingest pipeline. Concurrent appenders retry on top of the newest body;
// exhausting the bound returns an explicit error rather than losing text.
func Append(ctx context.Context, db DB, noteID int64, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	for attempt := 0; attempt < maxUpdateAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		lastID, current, err := LoadLatest(ctx, db, noteID)
		if errors.Is(err, sql.ErrNoRows) {
			lastID = 0
			current = ""
		} else if err != nil {
			return err
		}

		body := text
		if strings.TrimSpace(current) != "" {
			body = strings.TrimRight(current, "\n") + "\n\n" + text
		}
		inserted, err := InsertIfLatest(ctx, db, noteID, lastID, body)
		if err != nil {
			return err
		}
		if inserted {
			return nil
		}
	}
	return fmt.Errorf("note %d: body changed concurrently after %d attempts", noteID, maxUpdateAttempts)
}

// RewriteLatest applies transform to the current body and appends the result
// only if no newer revision appeared in the meantime. A note without revisions
// is left unchanged. The transform must be side-effect free because it can run
// more than once during contention.
func RewriteLatest(ctx context.Context, db DB, noteID int64, transform func(string) (string, bool)) (string, bool, error) {
	for attempt := 0; attempt < maxUpdateAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return "", false, err
		}
		lastID, current, err := LoadLatest(ctx, db, noteID)
		if errors.Is(err, sql.ErrNoRows) {
			return "", false, nil
		}
		if err != nil {
			return "", false, err
		}
		updated, changed := transform(current)
		if !changed {
			return current, false, nil
		}
		inserted, err := InsertIfLatest(ctx, db, noteID, lastID, updated)
		if err != nil {
			return "", false, err
		}
		if inserted {
			return updated, true, nil
		}
	}
	return "", false, fmt.Errorf("note %d: body changed concurrently after %d attempts", noteID, maxUpdateAttempts)
}
