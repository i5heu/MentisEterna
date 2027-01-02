package media

// Second round of error-path coverage: trigger-based UPDATE failures, schema
// surgery for scan errors, TMPDIR manipulation for temp-file failures, and
// directory-as-file tricks for read/delete failures.

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/internal/jobs"
)

// covmediaFailUpdateTrigger installs a trigger that aborts every UPDATE on
// the given table.
func covmediaFailUpdateTrigger(t *testing.T, svc *Service, table string) {
	t.Helper()
	_, err := svc.DB.Exec(`CREATE TRIGGER covmedia_fail_update BEFORE UPDATE ON ` + table +
		` BEGIN SELECT RAISE(ABORT, 'covmedia boom'); END`)
	if err != nil {
		t.Fatalf("create trigger: %v", err)
	}
}

func TestCovmediaHashFileSHA256ReadError(t *testing.T) {
	// Opening a directory succeeds; reading from it fails mid-copy.
	if _, err := hashFileSHA256(t.TempDir()); err == nil {
		t.Error("expected error hashing a directory")
	}
}

func TestCovmediaReadFileUnknownFile(t *testing.T) {
	svc, _ := newTestService(t)
	var out bytes.Buffer
	if _, err := svc.ReadFile(context.Background(), 99999, &out); err == nil {
		t.Error("expected error for unknown file")
	}
}

func TestCovmediaReadFileCacheDeleteAlsoFails(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "n")

	rec, _, err := svc.CreateAttachment(ctx, noteID, "f.bin", "application/octet-stream", strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}

	// Replace the cache file with a non-empty DIRECTORY: Open succeeds
	// (directories open fine), decryption fails on read, and the cleanup
	// Delete fails too (directory not empty) — exercising the log branch.
	cachePath := svc.Cache.PathFor(rec.ID, rec.CiphertextSHA256)
	if err := os.Remove(cachePath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(cachePath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cachePath, "inner"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	_, err = svc.ReadFile(ctx, rec.ID, &out)
	if err == nil || !strings.Contains(err.Error(), "decrypt cache") {
		t.Errorf("err = %v, want 'decrypt cache'", err)
	}
}

func TestCovmediaReadFileTempFetchFailure(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "n")

	rec, _, err := svc.CreateAttachment(ctx, noteID, "f.bin", "application/octet-stream", strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Cache.Delete(rec.ID, rec.CiphertextSHA256); err != nil {
		t.Fatal(err)
	}

	// Break os.CreateTemp for the replica-fetch staging file.
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "nonexistent"))
	var out bytes.Buffer
	_, err = svc.ReadFile(ctx, rec.ID, &out)
	if err == nil || !strings.Contains(err.Error(), "create temp fetch file") {
		t.Errorf("err = %v, want 'create temp fetch file'", err)
	}
}

func TestCovmediaCreateFileTempAndReadErrors(t *testing.T) {
	ctx := context.Background()

	t.Run("plaintext temp creation fails", func(t *testing.T) {
		svc, _ := newTestService(t)
		noteID := covmediaCreateNote(t, svc, "n")
		t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "nonexistent"))
		_, _, err := svc.CreateAttachment(ctx, noteID, "f.bin", "application/octet-stream", strings.NewReader("x"))
		if err == nil || !strings.Contains(err.Error(), "create plaintext temp") {
			t.Errorf("err = %v, want 'create plaintext temp'", err)
		}
	})

	t.Run("upload source read fails", func(t *testing.T) {
		svc, _ := newTestService(t)
		noteID := covmediaCreateNote(t, svc, "n")
		_, _, err := svc.CreateAttachment(ctx, noteID, "f.bin", "application/octet-stream",
			&covmediaErrReader{err: errors.New("upload source exploded")})
		if err == nil || !strings.Contains(err.Error(), "read upload") {
			t.Errorf("err = %v, want 'read upload'", err)
		}
	})
}

func TestCovmediaUploadToReplicasOpenFailure(t *testing.T) {
	svc, _ := newTestService(t)
	// Direct call with a nonexistent ciphertext path: every endpoint's
	// os.Open fails and is recorded as an upload failure.
	results := svc.uploadToReplicasFromFile(context.Background(), 1, "files/k", "/nonexistent/ciphertext.enc", 100)
	if len(results) != 2 {
		t.Fatalf("results = %+v", results)
	}
	for _, r := range results {
		if r.State != ReplicaStateUploadFailed || r.Error == "" {
			t.Errorf("result = %+v, want upload_failed with error", r)
		}
	}
}

func TestCovmediaCreatePendingInlineOwnershipAtomic(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "n")

	// The old implementation committed the file and then failed this UPDATE,
	// leaving no pending owner. Atomic INSERT ownership must not depend on any
	// follow-up UPDATE and therefore succeeds with this fault installed.
	covmediaFailUpdateTrigger(t, svc, "files")
	rec, _, err := svc.CreatePendingInline(ctx, noteID, "f.bin", "application/octet-stream", strings.NewReader("x"))
	if err != nil {
		t.Fatalf("CreatePendingInline: %v", err)
	}
	if rec.PendingInlineNoteID == nil || *rec.PendingInlineNoteID != noteID || rec.PendingInlineAt == nil {
		t.Fatalf("returned pending ownership = %+v, want note %d and timestamp", rec, noteID)
	}
	var storedNoteID int64
	var hasPendingAt bool
	if err := svc.DB.QueryRow(`SELECT pending_inline_note_id, pending_inline_at IS NOT NULL FROM files WHERE id = ?`, rec.ID).
		Scan(&storedNoteID, &hasPendingAt); err != nil {
		t.Fatalf("load pending ownership: %v", err)
	}
	if storedNoteID != noteID || !hasPendingAt {
		t.Fatalf("stored ownership = (%d, %v), want (%d, true)", storedNoteID, hasPendingAt, noteID)
	}
}

func TestCovmediaRemoveAttachmentUpdateFailure(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "n")

	rec, _, err := svc.CreateAttachment(ctx, noteID, "f.bin", "application/octet-stream", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	// Remove the ref manually so refCount reaches 0 and the soft-delete
	// UPDATE runs — into the trigger.
	if _, err := svc.DB.Exec(`DELETE FROM files_refs WHERE file_id = ?`, rec.ID); err != nil {
		t.Fatal(err)
	}
	covmediaFailUpdateTrigger(t, svc, "files")

	err = svc.RemoveAttachment(ctx, noteID, rec.ID)
	if err == nil {
		t.Error("expected error from aborted soft-delete UPDATE")
	}
}

func TestCovmediaReconcileInlineRefsOrphanScanError(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "n")

	// files with a TEXT id: the orphan query returns a row that cannot be
	// scanned into an int64.
	if _, err := svc.DB.Exec(`DROP TABLE files`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.Exec(`CREATE TABLE files (id TEXT PRIMARY KEY, pending_inline_note_id INTEGER, deleted_at DATETIME)`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.Exec(`INSERT INTO files (id, pending_inline_note_id, deleted_at) VALUES ('abc', ?, NULL)`, noteID); err != nil {
		t.Fatal(err)
	}

	_, err := svc.ReconcileInlineRefs(ctx, noteID, "no refs here")
	if err == nil {
		t.Error("expected scan error from TEXT file id")
	}
}

func TestCovmediaReconcileInlineRefsOrphanDeleteFailure(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "n")

	orphan, _, err := svc.CreatePendingInline(ctx, noteID, "orphan.bin", "application/octet-stream", strings.NewReader("o"))
	if err != nil {
		t.Fatal(err)
	}
	covmediaFailUpdateTrigger(t, svc, "files")

	_, err = svc.ReconcileInlineRefs(ctx, noteID, "no refs here")
	if err == nil || !strings.Contains(err.Error(), "soft delete orphaned file") {
		t.Errorf("err = %v, want 'soft delete orphaned file' (orphan %d)", err, orphan.ID)
	}
}

func TestCovmediaSoftDeleteFilesUpdateFailure(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "n")

	rec, _, err := svc.CreateAttachment(ctx, noteID, "f.bin", "application/octet-stream", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	covmediaFailUpdateTrigger(t, svc, "files")

	err = svc.SoftDeleteFiles([]int64{rec.ID})
	if err == nil || !strings.Contains(err.Error(), "soft delete file") {
		t.Errorf("err = %v, want 'soft delete file'", err)
	}
}

func TestCovmediaPendingInlineCleanupScanError(t *testing.T) {
	svc, _ := newTestService(t)
	// TEXT id again: the cleanup query returns a row that fails to scan.
	if _, err := svc.DB.Exec(`DROP TABLE files`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.Exec(`CREATE TABLE files (id TEXT PRIMARY KEY, pending_inline_at DATETIME, deleted_at DATETIME)`); err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().Add(-2 * time.Hour).Format("2006-01-02T15:04:05.000Z")
	if _, err := svc.DB.Exec(`INSERT INTO files (id, pending_inline_at, deleted_at) VALUES ('abc', ?, NULL)`, old); err != nil {
		t.Fatal(err)
	}

	_, err := svc.PendingInlineCleanupTask(context.Background(), &jobs.RunContext{DB: svc.DB.DB})
	if err == nil {
		t.Error("expected scan error from TEXT file id")
	}
}

func TestCovmediaPendingInlineCleanupSoftDeleteFailure(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "n")

	rec, _, err := svc.CreatePendingInline(ctx, noteID, "abandoned.bin", "application/octet-stream", strings.NewReader("a"))
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().Add(-2 * time.Hour).Format("2006-01-02T15:04:05.000Z")
	if _, err := svc.DB.Exec(`UPDATE files SET pending_inline_at = ? WHERE id = ?`, old, rec.ID); err != nil {
		t.Fatal(err)
	}
	// The cleanup finds the abandoned file, then SoftDeleteFiles hits the
	// trigger and the task must propagate the error.
	covmediaFailUpdateTrigger(t, svc, "files")

	_, err = svc.PendingInlineCleanupTask(ctx, &jobs.RunContext{DB: svc.DB.DB})
	if err == nil || !strings.Contains(err.Error(), "soft delete file") {
		t.Errorf("err = %v, want 'soft delete file'", err)
	}
}

func TestCovmediaRepairReplicaLoadError(t *testing.T) {
	svc, _ := newTestService(t)
	_, err := svc.repairReplica(context.Background(), 99999, "primary")
	if err == nil || !strings.Contains(err.Error(), "load file") {
		t.Errorf("err = %v, want 'load file'", err)
	}
}

func TestCovmediaRepairReplicaCacheReadError(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "n")

	rec, _, err := svc.CreateAttachment(ctx, noteID, "f.bin", "application/octet-stream", strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}
	// Cache entry as a directory: Open succeeds, io.ReadAll fails.
	cachePath := svc.Cache.PathFor(rec.ID, rec.CiphertextSHA256)
	if err := os.Remove(cachePath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(cachePath, 0o700); err != nil {
		t.Fatal(err)
	}

	_, err = svc.repairReplica(ctx, rec.ID, "primary")
	if err == nil || !strings.Contains(err.Error(), "read cache") {
		t.Errorf("err = %v, want 'read cache'", err)
	}
}

func TestCovmediaRepairReplicaDBUpdateFailure(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "n")

	rec, _, err := svc.CreateAttachment(ctx, noteID, "f.bin", "application/octet-stream", strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}
	// The repair itself succeeds (cache + Put), but the state UPDATE is
	// aborted and must be returned.
	covmediaFailUpdateTrigger(t, svc, "file_s3")

	_, err = svc.repairReplica(ctx, rec.ID, "primary")
	if err == nil {
		t.Error("expected error from aborted file_s3 UPDATE")
	}
}

func TestCovmediaRescheduleFailedRepairDBError(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "n")

	rec, _, err := svc.CreateAttachment(ctx, noteID, "f.bin", "application/octet-stream", strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}
	covmediaFailUpdateTrigger(t, svc, "file_s3")

	// Must not panic; the failure is only logged.
	_ = svc.rescheduleFailedRepair(rec.ID, "primary", 0, errors.New("cause"))

	var retryCount int
	if err := svc.DB.QueryRow(`SELECT retry_count FROM file_s3 WHERE file_id = ? AND endpoint_id = 'primary'`, rec.ID).
		Scan(&retryCount); err != nil {
		t.Fatal(err)
	}
	if retryCount != 0 {
		t.Errorf("retry_count = %d, want 0 (UPDATE was aborted)", retryCount)
	}
}

func TestCovmediaDeleteUnknownS3FilesQueryError(t *testing.T) {
	svc, _ := newTestService(t)
	if err := svc.DB.Close(); err != nil {
		t.Fatal(err)
	}
	_, err := svc.DeleteUnknownS3Files(context.Background())
	if err == nil || !strings.Contains(err.Error(), "query known files") {
		t.Errorf("err = %v, want 'query known files'", err)
	}
}

func TestCovmediaDeleteUnknownS3FilesScanError(t *testing.T) {
	svc, _ := newTestService(t)
	// A NULL storage_key cannot be scanned into a string.
	if _, err := svc.DB.Exec(`DROP TABLE files`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.Exec(`CREATE TABLE files (storage_key TEXT, deleted_at DATETIME)`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.Exec(`INSERT INTO files (storage_key, deleted_at) VALUES (NULL, NULL)`); err != nil {
		t.Fatal(err)
	}

	_, err := svc.DeleteUnknownS3Files(context.Background())
	if err == nil || !strings.Contains(err.Error(), "scan known file") {
		t.Errorf("err = %v, want 'scan known file'", err)
	}
}

func TestCovmediaCollectDeletableScanErrors(t *testing.T) {
	ctx := context.Background()

	t.Run("ref rows scan error", func(t *testing.T) {
		svc, _ := newTestService(t)
		// files_refs with a TEXT file_id: the first query returns a row
		// that fails to scan into an int64.
		if _, err := svc.DB.Exec(`DROP TABLE files_refs`); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.DB.Exec(`CREATE TABLE files_refs (note_id INTEGER, file_id TEXT, ref_kind TEXT)`); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.DB.Exec(`INSERT INTO files_refs (note_id, file_id, ref_kind) VALUES (1, 'abc', 'attachment')`); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.CollectDeletableFilesAfterNoteDelete(ctx, 1); err == nil {
			t.Error("expected scan error from TEXT file_id")
		}
	})

	t.Run("pending rows scan error", func(t *testing.T) {
		svc, _ := newTestService(t)
		// files with a TEXT id: refs query is empty, the pending query
		// returns the unscannable row.
		if _, err := svc.DB.Exec(`DROP TABLE files`); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.DB.Exec(`CREATE TABLE files (id TEXT PRIMARY KEY, pending_inline_note_id INTEGER, deleted_at DATETIME)`); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.DB.Exec(`INSERT INTO files (id, pending_inline_note_id, deleted_at) VALUES ('abc', 1, NULL)`); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.CollectDeletableFilesAfterNoteDelete(ctx, 1); err == nil {
			t.Error("expected scan error from TEXT file id")
		}
	})
}
