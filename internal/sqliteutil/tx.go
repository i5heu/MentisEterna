// Package sqliteutil contains small SQLite transaction primitives shared by
// migrations and transactional dispatchers.
package sqliteutil

import (
	"context"
	"database/sql"
)

// DBTX is the context-aware surface implemented by *sql.DB, *sql.Tx, and
// *sql.Conn. It lets a function run against a pool or a caller-owned
// transaction without taking a second connection.
type DBTX interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// WithImmediate runs fn on one dedicated connection inside BEGIN IMMEDIATE.
// The write lock is acquired before fn starts, so a ledger re-check inside fn
// is serialized with other openers. Rollback uses a background context so
// cancellation of the caller cannot strand the transaction.
func WithImmediate(ctx context.Context, db *sql.DB, fn func(DBTX) error) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), `ROLLBACK`)
		}
	}()

	if err := fn(conn); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return err
	}
	committed = true
	return nil
}
