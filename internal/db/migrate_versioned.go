package db

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/i5heu/MentisEterna/internal/sqliteutil"
)

const legacyBaselineVersion = 1

type migrationTx interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type migration struct {
	version int
	name    string
	up      func(context.Context, migrationTx) error
}

// schemaMigrations contains changes made after the original idempotent schema
// setup. Versions must be unique and strictly increasing; never edit an
// already-released migration.
var schemaMigrations = []migration{
	{
		version: 2,
		name:    "idx_updates_note_id_id",
		up: func(ctx context.Context, tx migrationTx) error {
			_, err := tx.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_updates_note_id_id ON updates(note_id, id DESC)`)
			return err
		},
	},
	{
		version: 3,
		name:    "drop_redundant_lookup_indexes",
		up: func(ctx context.Context, tx migrationTx) error {
			// These lookups are already covered by UNIQUE or composite PRIMARY
			// KEY indexes (and by INTEGER PRIMARY KEY rowid lookups).
			_, err := tx.ExecContext(ctx, `
				DROP INDEX IF EXISTS idx_tags_name;
				DROP INDEX IF EXISTS idx_tags_refs_note_id;
				DROP INDEX IF EXISTS idx_auto_tags_refs_note_id;
				DROP INDEX IF EXISTS idx_files_refs_note_id;
				DROP INDEX IF EXISTS idx_files_ocr_file_id;
				DROP INDEX IF EXISTS idx_files_stt_file_id;
			`)
			return err
		},
	},
	{
		version: 4,
		name:    "note_outbox",
		up: func(ctx context.Context, tx migrationTx) error {
			// note_id is deliberately not a foreign key: an outbox intent must
			// survive deletion of the note that produced it until dispatch.
			_, err := tx.ExecContext(ctx, `
				CREATE TABLE IF NOT EXISTS note_outbox (
					id             INTEGER PRIMARY KEY AUTOINCREMENT,
					kind           TEXT NOT NULL,
					note_id        INTEGER NOT NULL,
					payload        TEXT NOT NULL,
					attempts       INTEGER NOT NULL DEFAULT 0,
					last_error     TEXT NOT NULL DEFAULT '',
					next_attempt_at DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
					created_at     DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
				);
				CREATE INDEX IF NOT EXISTS idx_note_outbox_due
					ON note_outbox(next_attempt_at, id);
			`)
			return err
		},
	},
}

func (d *DB) migrate() error {
	if err := d.migrateLegacy(); err != nil {
		return err
	}
	return d.applyMigrations(context.Background(), schemaMigrations)
}

func (d *DB) applyMigrations(ctx context.Context, migrations []migration) error {
	previous := 0
	for _, m := range migrations {
		if m.version <= previous {
			return fmt.Errorf("migration versions must be strictly increasing: %d after %d", m.version, previous)
		}
		if m.name == "" || m.up == nil {
			return fmt.Errorf("migration %d has no name or up function", m.version)
		}
		previous = m.version
	}

	if err := d.ensureMigrationLedger(ctx); err != nil {
		return err
	}
	for _, m := range migrations {
		var applied bool
		if err := d.QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version = ?)`, m.version,
		).Scan(&applied); err != nil {
			return fmt.Errorf("check migration %d (%s): %w", m.version, m.name, err)
		}
		if applied {
			continue
		}
		if err := d.applyMigration(ctx, m); err != nil {
			return fmt.Errorf("migration %d (%s): %w", m.version, m.name, err)
		}
	}
	return nil
}

func (d *DB) ensureMigrationLedger(ctx context.Context) error {
	return d.withImmediateTransaction(ctx, func(tx migrationTx) error {
		if _, err := tx.ExecContext(ctx, `
			CREATE TABLE IF NOT EXISTS schema_migrations (
				version    INTEGER PRIMARY KEY,
				name       TEXT NOT NULL UNIQUE,
				applied_at DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
			)
		`); err != nil {
			return fmt.Errorf("create migration ledger: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO schema_migrations(version, name) VALUES (?, ?)`,
			legacyBaselineVersion, "legacy_baseline",
		); err != nil {
			return fmt.Errorf("record legacy baseline: %w", err)
		}
		return nil
	})
}

func (d *DB) applyMigration(ctx context.Context, m migration) error {
	return d.withImmediateTransaction(ctx, func(tx migrationTx) error {
		// Re-check after obtaining the write lock. A concurrent opener may have
		// applied the migration after the unlocked check in applyMigrations.
		var applied bool
		if err := tx.QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version = ?)`, m.version,
		).Scan(&applied); err != nil {
			return err
		}
		if applied {
			return nil
		}
		if err := m.up(ctx, tx); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO schema_migrations(version, name) VALUES (?, ?)`, m.version, m.name,
		)
		return err
	})
}

// withImmediateTransaction runs migrations on a dedicated connection inside
// BEGIN IMMEDIATE. Application transactions are already immediate via the
// DSN's _txlock=immediate (see Open); the dedicated connection here keeps
// every migration statement and the commit on one SQLite connection regardless
// of pool scheduling.
func (d *DB) withImmediateTransaction(ctx context.Context, fn func(migrationTx) error) error {
	return sqliteutil.WithImmediate(ctx, d.DB, func(tx sqliteutil.DBTX) error {
		return fn(tx)
	})
}
