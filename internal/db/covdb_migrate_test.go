package db

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	// Plain sqlite3 driver for building pre-migration fixture databases.
	_ "github.com/mattn/go-sqlite3"
)

// covdbOpenFixture creates a database with the plain sqlite3 driver (no
// migrations), executes the given statements, closes it, and returns its
// path. Opening the path with Open afterwards runs the migrations.
func covdbOpenFixture(t *testing.T, stmts ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fixture.db")
	raw, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("open fixture: %v", err)
	}
	defer func() { _ = raw.Close() }()
	for _, stmt := range stmts {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatalf("fixture statement failed: %v\nstatement: %s", err, stmt)
		}
	}
	return path
}

// covdbRequireVSS skips the test when the sqlite-vec extension cannot be
// loaded in this environment (vec-dependent migration paths need it).
func covdbRequireVSS(t *testing.T) {
	t.Helper()
	d, err := Open(filepath.Join(t.TempDir(), "probe.db"))
	if err != nil {
		t.Fatalf("open probe: %v", err)
	}
	defer func() { _ = d.Close() }()
	if !d.VSSAvailable() {
		t.Skip("sqlite-vec extension not available")
	}
}

func TestCovDBMigrateLegacyNotesTable(t *testing.T) {
	// Pre-migration schema: body and updated_at still on notes, none of the
	// later columns (parent_id, type, pinned, high_private).
	path := covdbOpenFixture(t,
		`CREATE TABLE notes (
			id         INTEGER PRIMARY KEY AUTOINCREMENT,
			title      TEXT NOT NULL,
			body       TEXT NOT NULL DEFAULT '',
			updated_at DATETIME,
			created_at DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
		)`,
		`INSERT INTO notes (title, body) VALUES ('legacy note', 'legacy body')`,
		`INSERT INTO notes (title, body) VALUES ('empty body', '')`,
	)

	d, err := Open(path)
	if err != nil {
		t.Fatalf("open (migrate): %v", err)
	}
	defer func() { _ = d.Close() }()

	cols, err := d.tableColumns("notes")
	if err != nil {
		t.Fatalf("tableColumns: %v", err)
	}
	for _, dropped := range []string{"body", "updated_at"} {
		if cols[dropped] {
			t.Errorf("column %q should have been dropped", dropped)
		}
	}
	for _, added := range []string{"parent_id", "type", "pinned", "high_private"} {
		if !cols[added] {
			t.Errorf("column %q should have been added", added)
		}
	}

	// The non-empty legacy body moved into updates; the empty one did not.
	var body string
	if err := d.QueryRow(`SELECT body FROM updates WHERE note_id = 1`).Scan(&body); err != nil {
		t.Fatalf("read migrated update: %v", err)
	}
	if body != "legacy body" {
		t.Errorf("migrated body = %q, want %q", body, "legacy body")
	}
	var count int
	if err := d.QueryRow(`SELECT COUNT(*) FROM updates WHERE note_id = 2`).Scan(&count); err != nil {
		t.Fatalf("count updates: %v", err)
	}
	if count != 0 {
		t.Errorf("empty legacy body should not produce an updates row, got %d", count)
	}

	// New columns carry their defaults on pre-existing rows.
	var typ string
	var pinned, private int
	var parentID *int64
	if err := d.QueryRow(`SELECT type, pinned, high_private, parent_id FROM notes WHERE id = 1`).
		Scan(&typ, &pinned, &private, &parentID); err != nil {
		t.Fatalf("scan migrated row: %v", err)
	}
	if typ != "standard" || pinned != 0 || private != 0 || parentID != nil {
		t.Errorf("unexpected defaults: type=%q pinned=%d high_private=%d parent_id=%v",
			typ, pinned, private, parentID)
	}
}

func TestCovDBMigrateLegacyUploadSessions(t *testing.T) {
	// Pre-migration upload_sessions lacks status, finish_result, file_id and
	// placeholder_token.
	path := covdbOpenFixture(t,
		`CREATE TABLE notes (id INTEGER PRIMARY KEY AUTOINCREMENT, title TEXT NOT NULL)`,
		`CREATE TABLE upload_sessions (
			upload_id   TEXT PRIMARY KEY,
			note_id     INTEGER NOT NULL,
			filename    TEXT NOT NULL,
			mime_type   TEXT NOT NULL DEFAULT '',
			total_size  INTEGER NOT NULL,
			chunk_size  INTEGER NOT NULL,
			total_chunks INTEGER NOT NULL,
			file_sha256 TEXT,
			inline      INTEGER NOT NULL DEFAULT 0,
			chunks_done TEXT NOT NULL DEFAULT '[]',
			created_at  DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
			expires_at  DATETIME NOT NULL
		)`,
		`INSERT INTO upload_sessions (upload_id, note_id, filename, total_size, chunk_size, total_chunks, expires_at)
		 VALUES ('u1', 1, 'f.txt', 100, 10, 10, '2999-01-01T00:00:00Z')`,
	)

	d, err := Open(path)
	if err != nil {
		t.Fatalf("open (migrate): %v", err)
	}
	defer func() { _ = d.Close() }()

	cols, err := d.tableColumns("upload_sessions")
	if err != nil {
		t.Fatalf("tableColumns: %v", err)
	}
	for _, added := range []string{"status", "finish_result", "file_id", "placeholder_token"} {
		if !cols[added] {
			t.Errorf("column %q should have been added", added)
		}
	}

	// The pre-existing row survives with the new-column defaults.
	var status string
	var finishResult, placeholderToken *string
	var fileID *int64
	if err := d.QueryRow(`SELECT status, finish_result, file_id, placeholder_token FROM upload_sessions WHERE upload_id = 'u1'`).
		Scan(&status, &finishResult, &fileID, &placeholderToken); err != nil {
		t.Fatalf("scan migrated upload session: %v", err)
	}
	if status != "uploading" {
		t.Errorf("status = %q, want %q", status, "uploading")
	}
	if finishResult != nil || fileID != nil || placeholderToken != nil {
		t.Errorf("finish_result=%v file_id=%v placeholder_token=%v, want all NULL", finishResult, fileID, placeholderToken)
	}
}

func TestCovDBMigrateLegacyWebAuthnCredentials(t *testing.T) {
	// Pre-migration webauthn_credentials lacks flags and attestation_format.
	path := covdbOpenFixture(t,
		`CREATE TABLE auth (
			id            INTEGER PRIMARY KEY AUTOINCREMENT,
			username      TEXT NOT NULL UNIQUE,
			password_hash TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE webauthn_credentials (
			id                INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id           INTEGER NOT NULL,
			credential_id     BLOB NOT NULL UNIQUE,
			public_key        BLOB NOT NULL,
			attestation_type  TEXT NOT NULL DEFAULT '',
			sign_count        INTEGER NOT NULL DEFAULT 0
		)`,
		`INSERT INTO auth (username) VALUES ('admin')`,
		`INSERT INTO webauthn_credentials (user_id, credential_id, public_key, attestation_type, sign_count)
		 VALUES (1, X'0102', X'0304', 'none', 7)`,
	)

	d, err := Open(path)
	if err != nil {
		t.Fatalf("open (migrate): %v", err)
	}
	defer func() { _ = d.Close() }()

	cols, err := d.tableColumns("webauthn_credentials")
	if err != nil {
		t.Fatalf("tableColumns: %v", err)
	}
	for _, added := range []string{"flags", "attestation_format"} {
		if !cols[added] {
			t.Errorf("column %q should have been added", added)
		}
	}

	// The pre-existing row is readable through the WebAuthn helpers with
	// default flags/format.
	creds, err := d.GetWebAuthnCredentials(1)
	if err != nil {
		t.Fatalf("GetWebAuthnCredentials: %v", err)
	}
	if len(creds) != 1 {
		t.Fatalf("expected 1 credential, got %d", len(creds))
	}
	if creds[0].Authenticator.SignCount != 7 {
		t.Errorf("sign count = %d, want 7", creds[0].Authenticator.SignCount)
	}
	if creds[0].Flags.ProtocolValue() != 0 {
		t.Errorf("flags = %#x, want 0", creds[0].Flags.ProtocolValue())
	}
	if creds[0].AttestationFormat != "" {
		t.Errorf("attestation format = %q, want empty", creds[0].AttestationFormat)
	}
}

func TestCovDBNormalizeTagNamesMergesDuplicates(t *testing.T) {
	d := openTestDB(t)

	insertNote := func(title string) int64 {
		res, err := d.Exec(`INSERT INTO notes (title) VALUES (?)`, title)
		if err != nil {
			t.Fatalf("insert note: %v", err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	n1 := insertNote("n1")
	n2 := insertNote("n2")

	insertTag := func(name string) int64 {
		res, err := d.Exec(`INSERT INTO tags (name) VALUES (?)`, name)
		if err != nil {
			t.Fatalf("insert tag %q: %v", name, err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	// id1 is the canonical of the "foo" group but is NOT normalized itself
	// (exercises the rename UPDATE); id2/id3 are duplicates; id4 normalizes
	// to blank; id5 is an already-normalized canonical; id6 its duplicate.
	tagFooCanonical := insertTag("Foo")
	tagFooDup := insertTag("foo")
	tagFooHash := insertTag("#foo")
	tagBlank := insertTag("   ")
	tagBarCanonical := insertTag("bar")
	tagBarDup := insertTag(" BAR ")

	mustExec := func(query string, args ...any) {
		t.Helper()
		if _, err := d.Exec(query, args...); err != nil {
			t.Fatalf("exec %q: %v", query, err)
		}
	}
	// Manual refs: n1 holds both canonical and duplicate (merge conflict →
	// INSERT OR IGNORE), n2 holds two duplicates of the same group, both
	// notes reference the blank tag.
	mustExec(`INSERT INTO tags_refs (note_id, tag_id) VALUES (?, ?)`, n1, tagFooCanonical)
	mustExec(`INSERT INTO tags_refs (note_id, tag_id) VALUES (?, ?)`, n1, tagFooDup)
	mustExec(`INSERT INTO tags_refs (note_id, tag_id) VALUES (?, ?)`, n2, tagFooDup)
	mustExec(`INSERT INTO tags_refs (note_id, tag_id) VALUES (?, ?)`, n2, tagFooHash)
	mustExec(`INSERT INTO tags_refs (note_id, tag_id) VALUES (?, ?)`, n1, tagBlank)
	mustExec(`INSERT INTO tags_refs (note_id, tag_id) VALUES (?, ?)`, n2, tagBlank)
	// Auto-tag refs exercise the second ref table independently.
	mustExec(`INSERT INTO auto_tags_refs (note_id, tag_id) VALUES (?, ?)`, n1, tagFooDup)
	mustExec(`INSERT INTO auto_tags_refs (note_id, tag_id) VALUES (?, ?)`, n2, tagBlank)
	mustExec(`INSERT INTO auto_tags_refs (note_id, tag_id) VALUES (?, ?)`, n1, tagBarCanonical)
	mustExec(`INSERT INTO auto_tags_refs (note_id, tag_id) VALUES (?, ?)`, n2, tagBarDup)

	if err := d.normalizeTagNames(); err != nil {
		t.Fatalf("normalizeTagNames: %v", err)
	}

	// Only the two canonical tags survive; the canonical of the foo group
	// was renamed to its normalized form.
	rows, err := d.Query(`SELECT id, name FROM tags ORDER BY id`)
	if err != nil {
		t.Fatalf("query tags: %v", err)
	}
	defer func() { _ = rows.Close() }()
	got := map[int64]string{}
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			t.Fatalf("scan tag: %v", err)
		}
		got[id] = name
	}
	want := map[int64]string{tagFooCanonical: "foo", tagBarCanonical: "bar"}
	if len(got) != len(want) {
		t.Fatalf("tags after normalize = %v, want %v", got, want)
	}
	for id, name := range want {
		if got[id] != name {
			t.Errorf("tag %d = %q, want %q", id, got[id], name)
		}
	}

	countRefs := func(table string) int {
		t.Helper()
		var n int
		if err := d.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		return n
	}
	// tags_refs: (n1,foo) and (n2,foo); blank refs deleted, duplicates merged.
	if n := countRefs("tags_refs"); n != 2 {
		t.Errorf("tags_refs count = %d, want 2", n)
	}
	// auto_tags_refs: (n1,foo), (n1,bar), (n2,bar).
	if n := countRefs("auto_tags_refs"); n != 3 {
		t.Errorf("auto_tags_refs count = %d, want 3", n)
	}

	// Spot-check the merged rows point at the canonical ids.
	var m int
	if err := d.QueryRow(`SELECT COUNT(*) FROM tags_refs WHERE note_id = ? AND tag_id = ?`, n2, tagFooCanonical).Scan(&m); err != nil {
		t.Fatalf("query merged ref: %v", err)
	}
	if m != 1 {
		t.Errorf("expected merged ref (n2, foo), got count %d", m)
	}
	if err := d.QueryRow(`SELECT COUNT(*) FROM auto_tags_refs WHERE note_id = ? AND tag_id = ?`, n2, tagBarCanonical).Scan(&m); err != nil {
		t.Fatalf("query merged auto ref: %v", err)
	}
	if m != 1 {
		t.Errorf("expected merged auto ref (n2, bar), got count %d", m)
	}
}

func TestCovDBNormalizeTagNamesEmpty(t *testing.T) {
	d := openTestDB(t)
	if err := d.normalizeTagNames(); err != nil {
		t.Fatalf("normalizeTagNames on empty tags: %v", err)
	}
}

func TestCovDBReassignMergedTagRefsEdges(t *testing.T) {
	d := openTestDB(t)
	tx, err := d.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	// Non-positive source id is a no-op.
	if err := reassignMergedTagRefs(tx, "tags_refs", 0, 5); err != nil {
		t.Errorf("fromTagID=0: %v", err)
	}
	if err := reassignMergedTagRefs(tx, "tags_refs", -3, 5); err != nil {
		t.Errorf("fromTagID=-3: %v", err)
	}
	// Source == target skips the copy and only deletes (nothing to delete).
	if err := reassignMergedTagRefs(tx, "tags_refs", 5, 5); err != nil {
		t.Errorf("from==to: %v", err)
	}
	// Target 0 deletes without copying.
	if err := reassignMergedTagRefs(tx, "auto_tags_refs", 7, 0); err != nil {
		t.Errorf("toTagID=0: %v", err)
	}

	// A rolled-back transaction surfaces the Exec error from both the copy
	// branch and the delete branch.
	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if err := reassignMergedTagRefs(tx, "tags_refs", 5, 3); err == nil {
		t.Error("expected error from copy Exec on rolled-back tx")
	}
	if err := reassignMergedTagRefs(tx, "tags_refs", 5, 0); err == nil {
		t.Error("expected error from delete Exec on rolled-back tx")
	}
}

// TestCovDBNormalizeTagNamesBeginError verifies the transaction-begin error
// propagates (closed handle).
func TestCovDBNormalizeTagNamesBeginError(t *testing.T) {
	d := openTestDB(t)
	if err := d.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := d.normalizeTagNames(); err == nil {
		t.Error("expected error from normalizeTagNames on closed DB")
	}
}

func TestCovDBVecTableRecreatedWhenLegacySchema(t *testing.T) {
	covdbRequireVSS(t)
	// A pre-existing vss_notes that is not a vec0 table at all.
	path := covdbOpenFixture(t, `CREATE TABLE vss_notes (id INTEGER)`)

	d, err := Open(path)
	if err != nil {
		t.Fatalf("open (migrate): %v", err)
	}
	defer func() { _ = d.Close() }()

	var tableSQL string
	if err := d.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='vss_notes'`).Scan(&tableSQL); err != nil {
		t.Fatalf("read vss_notes schema: %v", err)
	}
	if !strings.Contains(strings.ToLower(tableSQL), "using vec0") {
		t.Errorf("vss_notes was not recreated as a vec0 table: %q", tableSQL)
	}
	if !strings.Contains(strings.ToLower(tableSQL), "body_embedding float[2560]") {
		t.Errorf("vss_notes has wrong column/dimension: %q", tableSQL)
	}
}

func TestCovDBVecTableRecreatedWhenShapeRejected(t *testing.T) {
	covdbRequireVSS(t)
	// A plain table whose stored SQL *looks* like a valid vec0 table (the
	// magic strings hide in a column default) but rejects the probe insert
	// via a CHECK constraint — exercises the shape-rejection recreate path.
	path := covdbOpenFixture(t,
		`CREATE TABLE vss_note_search (
			embedding float[2560] CHECK(0),
			note text DEFAULT 'using vec0 distance_metric=cosine'
		)`,
	)

	d, err := Open(path)
	if err != nil {
		t.Fatalf("open (migrate): %v", err)
	}
	defer func() { _ = d.Close() }()

	var tableSQL string
	if err := d.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='vss_note_search'`).Scan(&tableSQL); err != nil {
		t.Fatalf("read vss_note_search schema: %v", err)
	}
	if !strings.Contains(strings.ToLower(tableSQL), "using vec0") {
		t.Errorf("vss_note_search was not recreated as a vec0 table: %q", tableSQL)
	}
}

func TestCovDBOpenFailsForBadPath(t *testing.T) {
	// Both the vec driver and the fallback fail to open a database in a
	// nonexistent directory.
	_, err := Open(filepath.Join(t.TempDir(), "no-such-dir", "x.db"))
	if err == nil {
		t.Fatal("expected error opening a database in a nonexistent directory")
	}
}

func TestCovDBOpenFailsWhenMigrationFails(t *testing.T) {
	// A plain table named notes_fts breaks the FTS backfill, so Open must
	// fail (on the vec driver AND on the fallback) instead of returning a
	// half-migrated handle.
	path := covdbOpenFixture(t,
		`CREATE TABLE notes (id INTEGER PRIMARY KEY AUTOINCREMENT, title TEXT NOT NULL)`,
		`INSERT INTO notes (title) VALUES ('n')`,
		`CREATE TABLE notes_fts (id INTEGER)`,
	)
	_, err := Open(path)
	if err == nil {
		t.Fatal("expected migration error for conflicting notes_fts table")
	}
	if !strings.Contains(err.Error(), "notes_fts") {
		t.Errorf("error should mention notes_fts, got %v", err)
	}
}
