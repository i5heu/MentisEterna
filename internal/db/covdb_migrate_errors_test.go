package db

import (
	"strings"
	"testing"
)

// TestCovDBMigrateStepFailures verifies that every migration step propagates
// its failure: Open must return an error (on the vec driver and on the
// fallback) rather than a half-migrated handle. Each subtest sabotages one
// step of migrate() with a fixture object whose name collides with a table
// the step tries to create (SQLite indexes share the table namespace, so a
// pre-existing index named like the table breaks CREATE TABLE IF NOT EXISTS).
func TestCovDBMigrateStepFailures(t *testing.T) {
	dummy := `CREATE TABLE dummy (id INTEGER)`
	indexNamed := func(name string) []string {
		return []string{dummy, `CREATE INDEX ` + name + ` ON dummy(id)`}
	}

	cases := []struct {
		name    string
		stmts   []string
		wantErr string
	}{
		{"auth tables", indexNamed("auth"), "auth"},
		{"secrets table", indexNamed("secrets"), "secrets"},
		{"job tables", indexNamed("job_definitions"), "job_definitions"},
		{"notes create", indexNamed("notes"), "notes"},
		{"updates create", indexNamed("updates"), "updates"},
		{"media tables", indexNamed("files"), "files"},
		{"upload sessions create", indexNamed("upload_sessions"), "upload_sessions"},
		{"ocr tables", indexNamed("files_ocr"), "files_ocr"},
		{"stt tables", indexNamed("files_stt"), "files_stt"},
		{"device tables", indexNamed("device_registry"), "device_registry"},
		{"tags tables", indexNamed("tags"), "tags"},
		{"notes fts create", indexNamed("notes_fts"), "notes_fts"},
		{"job stats create", indexNamed("job_definition_stats"), "job_definition_stats"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := covdbOpenFixture(t, tc.stmts...)
			_, err := Open(path)
			if err == nil {
				t.Fatalf("expected Open to fail when %s cannot be created", tc.name)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error should mention %q, got %v", tc.wantErr, err)
			}
		})
	}
}

// TestCovDBMigrateUploadSessionsAlterFailures covers the ALTER TABLE error
// branches of ensureUploadSessions: a view named upload_sessions survives
// CREATE TABLE IF NOT EXISTS (no-op) and reports its columns via PRAGMA, so
// the migration attempts ALTER TABLE ... ADD COLUMN on a view, which SQLite
// refuses.
func TestCovDBMigrateUploadSessionsAlterFailures(t *testing.T) {
	cases := []struct {
		name     string
		viewCols string
		// alterCol is the column whose ALTER TABLE this variant exercises:
		// the view exposes all earlier columns, so the migration skips their
		// ALTERs and fails on this one. (SQLite's error text does not name
		// the column, so the distinction is by construction.)
		alterCol string
	}{
		{"status", "1 AS upload_id", "status"},
		{"finish_result", "1 AS upload_id, 'x' AS status", "finish_result"},
		{"placeholder_token", "1 AS upload_id, 'x' AS status, 'y' AS finish_result", "placeholder_token"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := covdbOpenFixture(t,
				`CREATE VIEW upload_sessions AS SELECT `+tc.viewCols,
			)
			_, err := Open(path)
			if err == nil {
				t.Fatalf("expected Open to fail altering view upload_sessions (%s)", tc.alterCol)
			}
			if !strings.Contains(err.Error(), "view") {
				t.Errorf("error should mention the view conflict, got %v", err)
			}
		})
	}
}

// TestCovDBMigrateJobTablesFailures covers the later error branches of
// ensureJobTables: the dedupe cleanup (job_runs without a payload column)
// and the stats-ledger backfill (job_definition_stats with a wrong schema).
func TestCovDBMigrateJobTablesFailures(t *testing.T) {
	t.Run("dedupe cleanup", func(t *testing.T) {
		// Indexes on status/job_id/created_at can be created, but the dedupe
		// DELETE references the missing payload column.
		path := covdbOpenFixture(t,
			`CREATE TABLE job_runs (
				id         INTEGER PRIMARY KEY AUTOINCREMENT,
				job_id     INTEGER NOT NULL,
				status     TEXT NOT NULL DEFAULT 'planned',
				created_at DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
			)`,
		)
		_, err := Open(path)
		if err == nil {
			t.Fatal("expected Open to fail on dedupe cleanup")
		}
		if !strings.Contains(err.Error(), "payload") {
			t.Errorf("error should mention payload, got %v", err)
		}
	})

	t.Run("stats backfill", func(t *testing.T) {
		// Earlier steps succeed (missing columns are ALTER-added), but the
		// backfill INSERT targets a job_definition_stats with wrong columns.
		path := covdbOpenFixture(t,
			`CREATE TABLE job_definitions (
				id         INTEGER PRIMARY KEY AUTOINCREMENT,
				plugin_id  TEXT NOT NULL,
				name       TEXT NOT NULL,
				schedule   TEXT NOT NULL,
				enabled    INTEGER NOT NULL DEFAULT 1,
				created_at DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
			)`,
			`CREATE TABLE job_runs (
				id         INTEGER PRIMARY KEY AUTOINCREMENT,
				job_id     INTEGER NOT NULL,
				status     TEXT NOT NULL DEFAULT 'planned',
				payload    TEXT,
				created_at DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
			)`,
			`CREATE TABLE job_definition_stats (id INTEGER)`,
		)
		_, err := Open(path)
		if err == nil {
			t.Fatal("expected Open to fail on stats backfill")
		}
		if !strings.Contains(err.Error(), "job_definition_stats") {
			t.Errorf("error should mention job_definition_stats, got %v", err)
		}
	})
}

// TestCovDBMigrateNotesFailures covers the body-migration error branches of
// migrateNotes: the backfill INSERT into a malformed updates table and the
// DROP COLUMN blocked by a dependent view.
func TestCovDBMigrateNotesFailures(t *testing.T) {
	t.Run("body backfill insert", func(t *testing.T) {
		path := covdbOpenFixture(t,
			`CREATE TABLE notes (
				id         INTEGER PRIMARY KEY AUTOINCREMENT,
				title      TEXT NOT NULL,
				body       TEXT NOT NULL DEFAULT '',
				created_at DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
			)`,
			`INSERT INTO notes (title, body) VALUES ('n', 'body')`,
			`CREATE TABLE updates (id INTEGER)`,
		)
		_, err := Open(path)
		if err == nil {
			t.Fatal("expected Open to fail on body backfill")
		}
		if !strings.Contains(err.Error(), "updates") {
			t.Errorf("error should mention updates, got %v", err)
		}
	})

	t.Run("drop body column blocked by view", func(t *testing.T) {
		path := covdbOpenFixture(t,
			`CREATE TABLE notes (
				id         INTEGER PRIMARY KEY AUTOINCREMENT,
				title      TEXT NOT NULL,
				body       TEXT NOT NULL DEFAULT '',
				created_at DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
			)`,
			`INSERT INTO notes (title, body) VALUES ('n', 'body')`,
			`CREATE VIEW vb AS SELECT body FROM notes`,
		)
		_, err := Open(path)
		if err == nil {
			t.Fatal("expected Open to fail on DROP COLUMN body")
		}
		if !strings.Contains(err.Error(), "body") {
			t.Errorf("error should mention body, got %v", err)
		}
	})

	t.Run("drop updated_at column blocked by view", func(t *testing.T) {
		path := covdbOpenFixture(t,
			`CREATE TABLE notes (
				id         INTEGER PRIMARY KEY AUTOINCREMENT,
				title      TEXT NOT NULL,
				updated_at DATETIME,
				created_at DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
			)`,
			`CREATE VIEW vu AS SELECT updated_at FROM notes`,
		)
		_, err := Open(path)
		if err == nil {
			t.Fatal("expected Open to fail on DROP COLUMN updated_at")
		}
		if !strings.Contains(err.Error(), "updated_at") {
			t.Errorf("error should mention updated_at, got %v", err)
		}
	})
}

// TestCovDBMigrateVecTableCreateFailures covers the per-table error wrapping
// in migrateNotes and the createVecTable error branch: an index named like
// the vector table makes CREATE VIRTUAL TABLE fail on the vec driver (the
// sqlite_master lookup filters on type='table', so the index is invisible to
// it). Open then degrades to the plain driver without VSS — the observable
// contract is a successfully opened handle with VSSAvailable() == false and
// no vector table created.
func TestCovDBMigrateVecTableCreateFailures(t *testing.T) {
	covdbRequireVSS(t)
	cases := []struct {
		name  string
		table string
	}{
		{"vss_notes", "vss_notes"},
		{"vss_note_search", "vss_note_search"},
		{"vss_files_ocr", "vss_files_ocr"},
		{"vss_files_stt", "vss_files_stt"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := covdbOpenFixture(t,
				`CREATE TABLE dummy (id INTEGER)`,
				`CREATE INDEX `+tc.table+` ON dummy(id)`,
			)
			d, err := Open(path)
			if err != nil {
				t.Fatalf("expected Open to degrade to the plain driver, got error %v", err)
			}
			defer func() { _ = d.Close() }()
			if d.VSSAvailable() {
				t.Error("expected VSSAvailable() == false after vec table creation failure")
			}
			var count int
			if err := d.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, tc.table).Scan(&count); err != nil {
				t.Fatalf("query sqlite_master: %v", err)
			}
			if count != 0 {
				t.Errorf("expected no %s table after degraded open, got %d", tc.table, count)
			}
		})
	}
}
