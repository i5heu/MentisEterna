package server

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/backup"
	"github.com/i5heu/MentisEterna/internal/db"
)

// TestBootAfterRestoreDemandsInitialPassword pins the restore-gate /
// initAdminPassword interaction (audit finding: the gate must wipe auth).
// A restored database is data-only: the admin credential from the backup
// must NOT survive, so the next boot refuses to start until the operator
// deliberately re-establishes the password via MENTIS_INITIAL_PASSWORD —
// with an error message that says so.
func TestBootAfterRestoreDemandsInitialPassword(t *testing.T) {
	// Source: a real, fully migrated database with an admin password.
	srcPath := filepath.Join(t.TempDir(), "source.db")
	src, err := db.Open(srcPath)
	if err != nil {
		t.Fatalf("open source db: %v", err)
	}
	if err := src.SetAdminPassword("original-admin-password-123"); err != nil {
		t.Fatalf("set admin password: %v", err)
	}
	// Fold the WAL into the main file so the byte copy below is complete.
	if _, err := src.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	if err := src.Close(); err != nil {
		t.Fatalf("close source db: %v", err)
	}
	srcBytes, err := os.ReadFile(srcPath)
	if err != nil {
		t.Fatalf("read source db: %v", err)
	}

	// Restore it through the real restore gate (bare-database payload path).
	outPath := filepath.Join(t.TempDir(), "restored.db")
	if _, err := backup.RestorePayload(context.Background(), bytes.NewReader(srcBytes), outPath, nil, nil); err != nil {
		t.Fatalf("RestorePayload: %v", err)
	}

	// Boot the restored database: the gate must have wiped auth.
	restored, err := db.Open(outPath)
	if err != nil {
		t.Fatalf("open restored db: %v", err)
	}
	defer func() { _ = restored.Close() }()
	if has, err := restored.HasAdminPassword(); err != nil || has {
		t.Fatalf("restored db still has an admin password: has=%v err=%v", has, err)
	}

	// Boot refuses with a clear instruction while the env var is unset.
	t.Setenv("MENTIS_INITIAL_PASSWORD", "")
	err = initAdminPassword(restored)
	if err == nil {
		t.Fatal("boot after restore must refuse while MENTIS_INITIAL_PASSWORD is unset")
	}
	if !strings.Contains(err.Error(), "MENTIS_INITIAL_PASSWORD") {
		t.Fatalf("boot error must explain the MENTIS_INITIAL_PASSWORD recovery, got: %v", err)
	}

	// The documented recovery path works: setting the env var re-establishes
	// the admin credential on the restored database.
	t.Setenv("MENTIS_INITIAL_PASSWORD", "brand-new-admin-password-456")
	if err := initAdminPassword(restored); err != nil {
		t.Fatalf("initAdminPassword with env var: %v", err)
	}
	if has, err := restored.HasAdminPassword(); err != nil || !has {
		t.Fatalf("admin password not re-established: has=%v err=%v", has, err)
	}
}
