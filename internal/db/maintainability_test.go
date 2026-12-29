package db

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestLatestRevisionQueryUsesIndex(t *testing.T) {
	d := openTestDB(t)

	rows, err := d.Query(`EXPLAIN QUERY PLAN
		SELECT body FROM updates WHERE note_id = 1 ORDER BY id DESC LIMIT 1`)
	if err != nil {
		t.Fatalf("explain latest revision query: %v", err)
	}
	defer func() { _ = rows.Close() }()

	var plans []string
	for rows.Next() {
		var id, parent, notUsed int
		var detail string
		if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
			t.Fatalf("scan query plan: %v", err)
		}
		plans = append(plans, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate query plan: %v", err)
	}

	plan := strings.Join(plans, "\n")
	if !strings.Contains(plan, "idx_updates_note_id_id") {
		t.Fatalf("latest revision query does not use idx_updates_note_id_id: %s", plan)
	}
	if strings.Contains(plan, "SCAN updates") {
		t.Fatalf("latest revision query still scans the updates table: %s", plan)
	}
}

func TestOpenReturnsWebAuthnColumnMigrationErrors(t *testing.T) {
	path := covdbOpenFixture(t, `
		CREATE VIEW webauthn_credentials AS
		SELECT 1 AS id,
		       1 AS user_id,
		       X'00' AS credential_id,
		       X'00' AS public_key,
		       '' AS attestation_type,
		       0 AS sign_count
	`)

	d, err := Open(path)
	if err == nil {
		_ = d.Close()
		t.Fatal("expected WebAuthn column migration to fail on a view")
	}
	if !strings.Contains(err.Error(), "webauthn_credentials") {
		t.Fatalf("error does not identify webauthn_credentials: %v", err)
	}
}

func TestVersionedMigrationAppliesOnce(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	m := migration{
		version: 10001,
		name:    "test_apply_once",
		up: func(ctx context.Context, tx migrationTx) error {
			_, err := tx.ExecContext(ctx, `CREATE TABLE migration_apply_once (id INTEGER PRIMARY KEY)`)
			return err
		},
	}

	if err := d.applyMigrations(ctx, []migration{m}); err != nil {
		t.Fatalf("apply migration: %v", err)
	}
	if err := d.applyMigrations(ctx, []migration{m}); err != nil {
		t.Fatalf("reapply migration: %v", err)
	}

	var name string
	if err := d.QueryRow(`SELECT name FROM schema_migrations WHERE version = 10001`).Scan(&name); err != nil {
		t.Fatalf("load migration ledger row: %v", err)
	}
	if name != m.name {
		t.Fatalf("ledger name = %q, want %q", name, m.name)
	}
	var baseline bool
	if err := d.QueryRow(`SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version = 1 AND name = 'legacy_baseline')`).Scan(&baseline); err != nil {
		t.Fatalf("check legacy baseline: %v", err)
	}
	if !baseline {
		t.Fatal("legacy baseline was not recorded")
	}
}

func TestVersionedMigrationRollsBackSchemaAndLedger(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	wantErr := errors.New("stop migration")
	m := migration{
		version: 10002,
		name:    "test_rollback",
		up: func(ctx context.Context, tx migrationTx) error {
			if _, err := tx.ExecContext(ctx, `CREATE TABLE migration_rollback (id INTEGER PRIMARY KEY)`); err != nil {
				return err
			}
			return wantErr
		},
	}

	err := d.applyMigrations(ctx, []migration{m})
	if !errors.Is(err, wantErr) {
		t.Fatalf("migration error = %v, want wrapped %v", err, wantErr)
	}
	var tables int
	if err := d.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'migration_rollback'`).Scan(&tables); err != nil {
		t.Fatalf("check rolled-back table: %v", err)
	}
	if tables != 0 {
		t.Fatal("failed migration left its table behind")
	}
	var ledgerRows int
	if err := d.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = 10002`).Scan(&ledgerRows); err != nil {
		t.Fatalf("check rolled-back ledger row: %v", err)
	}
	if ledgerRows != 0 {
		t.Fatal("failed migration left its ledger row behind")
	}

	retry := m
	retry.up = func(ctx context.Context, tx migrationTx) error {
		_, err := tx.ExecContext(ctx, `CREATE TABLE migration_rollback (id INTEGER PRIMARY KEY)`)
		return err
	}
	if err := d.applyMigrations(ctx, []migration{retry}); err != nil {
		t.Fatalf("retry migration after rollback: %v", err)
	}
}

func TestVersionedMigrationReopen(t *testing.T) {
	path := t.TempDir() + "/reopen.db"
	d, err := Open(path)
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatalf("close first open: %v", err)
	}

	d, err = Open(path)
	if err != nil {
		t.Fatalf("second open: %v", err)
	}
	defer func() { _ = d.Close() }()
	var rows int
	if err := d.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = 2`).Scan(&rows); err != nil {
		t.Fatalf("count migration ledger rows: %v", err)
	}
	if rows != 1 {
		t.Fatalf("migration v2 ledger rows = %d, want 1", rows)
	}
}

func TestVersionedMigrationUpgradesLegacyDatabase(t *testing.T) {
	path := covdbOpenFixture(t,
		`CREATE TABLE notes (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			title TEXT NOT NULL,
			parent_id INTEGER REFERENCES notes(id) ON DELETE SET NULL,
			created_at DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
			type TEXT NOT NULL DEFAULT 'standard',
			pinned INTEGER NOT NULL DEFAULT 0,
			high_private INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE updates (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			note_id INTEGER NOT NULL REFERENCES notes(id) ON DELETE CASCADE,
			body TEXT NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
		)`,
		`INSERT INTO notes(title) VALUES ('legacy')`,
		`INSERT INTO updates(note_id, body) VALUES (1, 'old')`,
		`INSERT INTO updates(note_id, body) VALUES (1, 'new')`,
	)

	d, err := Open(path)
	if err != nil {
		t.Fatalf("open legacy database: %v", err)
	}
	defer func() { _ = d.Close() }()
	var body string
	if err := d.QueryRow(`SELECT body FROM updates WHERE note_id = 1 ORDER BY id DESC LIMIT 1`).Scan(&body); err != nil {
		t.Fatalf("load latest body: %v", err)
	}
	if body != "new" {
		t.Fatalf("latest body = %q, want new", body)
	}
	var indexed bool
	if err := d.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type = 'index' AND name = 'idx_updates_note_id_id')`).Scan(&indexed); err != nil {
		t.Fatalf("check revision index: %v", err)
	}
	if !indexed {
		t.Fatal("legacy database did not gain idx_updates_note_id_id")
	}
}

func TestVersionedMigrationRejectsInvalidVersions(t *testing.T) {
	d := openTestDB(t)
	m := migration{version: 1, name: "duplicate", up: func(context.Context, migrationTx) error { return nil }}
	err := d.applyMigrations(context.Background(), []migration{m, m})
	if err == nil || !strings.Contains(err.Error(), "strictly increasing") {
		t.Fatalf("expected strictly-increasing version error, got %v", err)
	}
}

func TestRedundantLookupIndexesAreRemoved(t *testing.T) {
	d := openTestDB(t)
	indexes := map[string]string{
		"idx_tags_name":              `CREATE INDEX idx_tags_name ON tags(name)`,
		"idx_tags_refs_note_id":      `CREATE INDEX idx_tags_refs_note_id ON tags_refs(note_id)`,
		"idx_auto_tags_refs_note_id": `CREATE INDEX idx_auto_tags_refs_note_id ON auto_tags_refs(note_id)`,
		"idx_files_refs_note_id":     `CREATE INDEX idx_files_refs_note_id ON files_refs(note_id)`,
		"idx_files_ocr_file_id":      `CREATE INDEX idx_files_ocr_file_id ON files_ocr(file_id)`,
		"idx_files_stt_file_id":      `CREATE INDEX idx_files_stt_file_id ON files_stt(file_id)`,
	}
	for name := range indexes {
		assertIndexAbsent(t, d, name)
	}

	// Simulate a database created by an older build, then run the versioned
	// cleanup again after removing only its ledger marker.
	for name, statement := range indexes {
		if _, err := d.Exec(statement); err != nil {
			t.Fatalf("create legacy index %s: %v", name, err)
		}
	}
	if _, err := d.Exec(`DELETE FROM schema_migrations WHERE version = 3`); err != nil {
		t.Fatalf("reset cleanup migration marker: %v", err)
	}
	if err := d.applyMigrations(context.Background(), schemaMigrations); err != nil {
		t.Fatalf("apply redundant-index cleanup: %v", err)
	}
	for name := range indexes {
		assertIndexAbsent(t, d, name)
	}
}

func assertIndexAbsent(t *testing.T, d *DB, name string) {
	t.Helper()
	var count int
	if err := d.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, name).Scan(&count); err != nil {
		t.Fatalf("check index %s: %v", name, err)
	}
	if count != 0 {
		t.Fatalf("redundant index %s still exists", name)
	}
}
