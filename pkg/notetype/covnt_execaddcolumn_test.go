package notetype_test

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/pkg/notetype"

	_ "github.com/mattn/go-sqlite3"
)

// Tests for notetype.ExecAddColumn — the best-effort ALTER TABLE ... ADD
// COLUMN migration helper. The "duplicate column name" failure is the
// expected no-op on already-migrated databases; any other error must be
// returned so real migration problems are not swallowed.

func covntOpenSQLite(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`CREATE TABLE covnt_t (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	return db
}

func TestCovntExecAddColumn(t *testing.T) {
	t.Run("adds a missing column", func(t *testing.T) {
		db := covntOpenSQLite(t)
		if err := notetype.ExecAddColumn(db, `ALTER TABLE covnt_t ADD COLUMN name TEXT`); err != nil {
			t.Fatalf("ExecAddColumn: %v", err)
		}
		var found int
		if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('covnt_t') WHERE name = 'name'`).Scan(&found); err != nil {
			t.Fatalf("pragma_table_info: %v", err)
		}
		if found != 1 {
			t.Fatal("column was not added")
		}
	})

	t.Run("ignores duplicate column name", func(t *testing.T) {
		db := covntOpenSQLite(t)
		stmt := `ALTER TABLE covnt_t ADD COLUMN name TEXT`
		if err := notetype.ExecAddColumn(db, stmt); err != nil {
			t.Fatalf("first add: %v", err)
		}
		// Second add fails with "duplicate column name" — must be swallowed.
		if err := notetype.ExecAddColumn(db, stmt); err != nil {
			t.Fatalf("duplicate column error was not ignored: %v", err)
		}
	})

	t.Run("returns real errors", func(t *testing.T) {
		db := covntOpenSQLite(t)
		// Missing table: a genuine migration problem, must be returned.
		err := notetype.ExecAddColumn(db, `ALTER TABLE covnt_missing ADD COLUMN name TEXT`)
		if err == nil {
			t.Fatal("expected error for missing table, got nil")
		}
		if !strings.Contains(err.Error(), "covnt_missing") {
			t.Fatalf("error %q does not mention the missing table", err.Error())
		}

		// Syntax error: also a real problem.
		if err := notetype.ExecAddColumn(db, `THIS IS NOT SQL`); err == nil {
			t.Fatal("expected error for invalid SQL, got nil")
		}
	})
}
