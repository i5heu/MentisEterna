package media

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/i5heu/MentisEterna/internal/jobs"
)

func TestCollectDeletableFilesOwnershipScanErrorPreservesFile(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "ownership fault")
	rec, _, err := svc.CreateAttachment(ctx, noteID, "owned.bin", "application/octet-stream", strings.NewReader("payload"))
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}

	setPendingOwner := func(value any) {
		t.Helper()
		if _, err := svc.DB.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
			t.Fatalf("disable foreign keys: %v", err)
		}
		if _, err := svc.DB.Exec(`UPDATE files SET pending_inline_note_id = ? WHERE id = ?`, value, rec.ID); err != nil {
			t.Fatalf("set pending owner: %v", err)
		}
		if _, err := svc.DB.Exec(`PRAGMA foreign_keys=ON`); err != nil {
			t.Fatalf("enable foreign keys: %v", err)
		}
	}

	// A text value in the INTEGER ownership column makes only the per-file
	// ownership scan fail. The old discarded error treated this as no owner
	// and returned the file as deletable.
	setPendingOwner("temporarily-unreadable")
	deletable, err := svc.CollectDeletableFilesAfterNoteDelete(ctx, noteID)
	if err == nil {
		t.Fatal("ownership scan failure must propagate")
	}
	if diff := cmp.Diff([]int64(nil), deletable); diff != "" {
		t.Fatalf("deletable files on lookup failure (-want +got):\n%s", diff)
	}
	var deletedAt sql.NullString
	if err := svc.DB.QueryRow(`SELECT deleted_at FROM files WHERE id = ?`, rec.ID).Scan(&deletedAt); err != nil {
		t.Fatalf("load file after fault: %v", err)
	}
	if deletedAt.Valid {
		t.Fatal("ownership lookup failure soft-deleted the file")
	}

	// Restoring a readable owner models the transient fault clearing; the
	// same file can then be classified normally without any manual repair.
	setPendingOwner(nil)
	deletable, err = svc.CollectDeletableFilesAfterNoteDelete(ctx, noteID)
	if err != nil {
		t.Fatalf("collect after recovery: %v", err)
	}
	if diff := cmp.Diff([]int64{rec.ID}, deletable); diff != "" {
		t.Fatalf("deletable files after recovery (-want +got):\n%s", diff)
	}
}

func TestMaintenanceTasksHonorCanceledContext(t *testing.T) {
	cases := map[string]struct {
		run func(*Service, context.Context, int64) error
	}{
		// Pending cleanup must not select or soft-delete work after cancellation.
		"pending inline cleanup": {
			run: func(svc *Service, ctx context.Context, fileID int64) error {
				_, err := svc.PendingInlineCleanupTask(ctx, &jobs.RunContext{DB: svc.DB.DB})
				return err
			},
		},
		// Replica deletion must stop before cache or remote deletion when its
		// supplied context is already canceled.
		"replica deletion": {
			run: func(svc *Service, ctx context.Context, fileID int64) error {
				_, err := svc.DeleteReplicaTask(ctx, &jobs.RunContext{
					DB: svc.DB.DB, Payload: []byte(fmt.Sprintf(`{"file_id":%d}`, fileID)),
				})
				return err
			},
		},
		// Unknown-object maintenance must not list and then permanently delete
		// objects using a detached background context.
		"unknown S3 cleanup": {
			run: func(svc *Service, ctx context.Context, _ int64) error {
				_, err := svc.DeleteUnknownS3Files(ctx)
				return err
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			svc, store := newTestService(t)
			noteID := covmediaCreateNote(t, svc, "canceled maintenance")
			rec, _, err := svc.CreatePendingInline(context.Background(), noteID, "pending.bin", "application/octet-stream", strings.NewReader("payload"))
			if err != nil {
				t.Fatalf("CreatePendingInline: %v", err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if err := tc.run(svc, ctx, rec.ID); !errors.Is(err, context.Canceled) {
				t.Fatalf("error = %v, want context.Canceled", err)
			}
			var deletedAt sql.NullString
			if err := svc.DB.QueryRow(`SELECT deleted_at FROM files WHERE id = ?`, rec.ID).Scan(&deletedAt); err != nil {
				t.Fatalf("load file: %v", err)
			}
			if deletedAt.Valid {
				t.Fatal("canceled maintenance soft-deleted the file")
			}
			store.mu.Lock()
			_, exists := store.objects["primary/"+rec.StorageKey]
			store.mu.Unlock()
			if !exists {
				t.Fatal("canceled maintenance deleted the remote object")
			}
		})
	}
}

func TestPendingInlineCleanupProtectsUnresolvedUploadResults(t *testing.T) {
	cases := map[string]struct {
		status       string
		finishResult func(int64) string
		wantDeleted  bool
	}{
		// A file result being reconciled must survive the older-than-one-hour reaper.
		"processing result": {
			status: "processing",
			finishResult: func(id int64) string {
				return fmt.Sprintf(`{"file":{"id":%d}}`, id)
			},
		},
		// The explicit retryable state must remain protected until a client
		// retries, cancels, or deletes the note.
		"retryable finish failure": {
			status: uploadStatusFinishFailedForMediaTest,
			finishResult: func(id int64) string {
				return fmt.Sprintf(`{"file":{"id":%d}}`, id)
			},
		},
		// Legacy done rows can also represent a body/reference split and must
		// not be reaped before a status or finish retry repairs them.
		"legacy done result": {
			status: "done",
			finishResult: func(id int64) string {
				return fmt.Sprintf(`{"file":{"id":%d}}`, id)
			},
		},
		// Corrupt JSON cannot prove ownership or orphanhood; failing open here
		// would recreate the data-loss bug, so the complete note is protected.
		"malformed retryable result": {
			status: uploadStatusFinishFailedForMediaTest,
			finishResult: func(int64) string {
				return `{not-json`
			},
		},
		// A session that has not reached file creation is not a finalization
		// guard, so genuine abandoned pending files remain collectable.
		"uploading session is not a finalize guard": {
			status: "uploading",
			finishResult: func(id int64) string {
				return fmt.Sprintf(`{"file":{"id":%d}}`, id)
			},
			wantDeleted: true,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			svc, _ := newTestService(t)
			noteID := covmediaCreateNote(t, svc, "reaper guard")
			rec, _, err := svc.CreatePendingInline(context.Background(), noteID, "pending.bin", "application/octet-stream", strings.NewReader("payload"))
			if err != nil {
				t.Fatalf("CreatePendingInline: %v", err)
			}
			old := time.Now().UTC().Add(-2 * time.Hour).Format("2006-01-02T15:04:05.000Z")
			if _, err := svc.DB.Exec(`UPDATE files SET pending_inline_at = ? WHERE id = ?`, old, rec.ID); err != nil {
				t.Fatalf("age pending file: %v", err)
			}
			if _, err := svc.DB.Exec(`INSERT INTO upload_sessions
				(upload_id, note_id, filename, total_size, chunk_size, total_chunks, inline, status, finish_result, expires_at)
				VALUES (?, ?, 'pending.bin', 1, 1, 1, 1, ?, ?, ?)`,
				"session-"+strings.ReplaceAll(name, " ", "-"), noteID, tc.status, tc.finishResult(rec.ID), retryableUploadExpiryForMediaTest); err != nil {
				t.Fatalf("insert upload session: %v", err)
			}

			if _, err := svc.PendingInlineCleanupTask(context.Background(), &jobs.RunContext{DB: svc.DB.DB}); err != nil {
				t.Fatalf("PendingInlineCleanupTask: %v", err)
			}
			var deletedAt sql.NullString
			if err := svc.DB.QueryRow(`SELECT deleted_at FROM files WHERE id = ?`, rec.ID).Scan(&deletedAt); err != nil {
				t.Fatalf("load file: %v", err)
			}
			if deletedAt.Valid != tc.wantDeleted {
				t.Fatalf("deleted_at valid = %v, want %v", deletedAt.Valid, tc.wantDeleted)
			}
		})
	}
}

const uploadStatusFinishFailedForMediaTest = "finish_failed"
const retryableUploadExpiryForMediaTest = "9999-12-31T23:59:59.000Z"

func TestRepairSweepRecoversOnlyStaleUploadingReplicas(t *testing.T) {
	cases := map[string]struct {
		age           time.Duration
		failPut       bool
		wantState     ReplicaState
		wantNextRetry bool
	}{
		// A stale row left by a crashed upload is repaired from the cache and
		// returned to the healthy uploaded state.
		"stale upload recovers": {age: 2 * time.Hour, wantState: ReplicaStateUploaded},
		// If recovery itself fails, the row becomes upload_failed with a future
		// retry instead of remaining wedged in uploading forever.
		"stale failed recovery becomes retryable": {
			age: 2 * time.Hour, failPut: true, wantState: ReplicaStateUploadFailed, wantNextRetry: true,
		},
		// A fresh uploading row may still have a live writer; the sweep must
		// not duplicate its upload even when the injected Put would fail.
		"fresh upload is left alone": {failPut: true, wantState: ReplicaStateUploading},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			svc, store := newTestService(t)
			noteID := covmediaCreateNote(t, svc, "stale replica")
			rec, _, err := svc.CreateAttachment(context.Background(), noteID, "file.bin", "application/octet-stream", strings.NewReader("payload"))
			if err != nil {
				t.Fatalf("CreateAttachment: %v", err)
			}
			updatedAt := time.Now().UTC().Add(-tc.age).Format("2006-01-02T15:04:05.000Z")
			if _, err := svc.DB.Exec(`UPDATE file_s3 SET state = 'uploading', updated_at = ?, next_retry_at = NULL, retry_count = 0
				WHERE file_id = ? AND endpoint_id = 'primary'`, updatedAt, rec.ID); err != nil {
				t.Fatalf("set uploading state: %v", err)
			}
			store.mu.Lock()
			store.failPut["primary"] = tc.failPut
			store.mu.Unlock()

			if _, err := svc.RepairSweepTask(context.Background(), &jobs.RunContext{DB: svc.DB.DB}); err != nil {
				t.Fatalf("RepairSweepTask: %v", err)
			}
			var state string
			var nextRetry sql.NullTime
			if err := svc.DB.QueryRow(`SELECT state, next_retry_at FROM file_s3
				WHERE file_id = ? AND endpoint_id = 'primary'`, rec.ID).Scan(&state, &nextRetry); err != nil {
				t.Fatalf("load replica state: %v", err)
			}
			if state != string(tc.wantState) {
				t.Fatalf("state = %q, want %q", state, tc.wantState)
			}
			if nextRetry.Valid != tc.wantNextRetry {
				t.Fatalf("next_retry_at valid = %v, want %v", nextRetry.Valid, tc.wantNextRetry)
			}
		})
	}
}

func TestSoftDeleteFilesVectorFailureRollsBack(t *testing.T) {
	svc, _ := newTestService(t)
	if !svc.DB.VSSAvailable() {
		t.Skip("sqlite-vec extension not available")
	}
	noteID := covmediaCreateNote(t, svc, "soft delete rollback")
	rec, _, err := svc.CreateAttachment(context.Background(), noteID, "file.bin", "application/octet-stream", strings.NewReader("payload"))
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	// sqlite-vec virtual tables do not support triggers, so removing the
	// table is the deterministic fault for the first vector DELETE.
	if _, err := svc.DB.Exec(`DROP TABLE vss_files_ocr`); err != nil {
		t.Fatalf("drop OCR index: %v", err)
	}
	if err := svc.SoftDeleteFiles([]int64{rec.ID}); err == nil {
		t.Fatal("vector cleanup failure must propagate")
	}
	var deletedAt sql.NullString
	if err := svc.DB.QueryRow(`SELECT deleted_at FROM files WHERE id = ?`, rec.ID).Scan(&deletedAt); err != nil {
		t.Fatalf("load file: %v", err)
	}
	if deletedAt.Valid {
		t.Fatal("file update committed despite vector cleanup failure")
	}

	if _, err := svc.DB.Exec(`CREATE VIRTUAL TABLE vss_files_ocr USING vec0(
		ocr_embedding float[2560] distance_metric=cosine
	)`); err != nil {
		t.Fatalf("restore OCR index: %v", err)
	}
	if err := svc.SoftDeleteFiles([]int64{rec.ID}); err != nil {
		t.Fatalf("retry after recovery: %v", err)
	}
	if err := svc.DB.QueryRow(`SELECT deleted_at FROM files WHERE id = ?`, rec.ID).Scan(&deletedAt); err != nil {
		t.Fatalf("load file after retry: %v", err)
	}
	if !deletedAt.Valid {
		t.Fatal("successful retry did not soft-delete the file")
	}
}

func TestDeleteFailureRemainsRetryableBySweep(t *testing.T) {
	wrapper := newCovmediaStoreWrapper()
	svc := covmediaNewServiceWithStore(t, wrapper)
	noteID := covmediaCreateNote(t, svc, "delete retry")
	rec, _, err := svc.CreateAttachment(context.Background(), noteID, "file.bin", "application/octet-stream", strings.NewReader("payload"))
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	if err := svc.SoftDeleteFiles([]int64{rec.ID}); err != nil {
		t.Fatalf("SoftDeleteFiles: %v", err)
	}
	wrapper.failDelete["backup"] = true
	_, err = svc.DeleteReplicaTask(context.Background(), &jobs.RunContext{
		DB: svc.DB.DB, Payload: []byte(fmt.Sprintf(`{"file_id":%d}`, rec.ID)),
	})
	if err == nil {
		t.Fatal("transient replica failure must reach the job")
	}
	var state string
	var nextRetry sql.NullTime
	if err := svc.DB.QueryRow(`SELECT state, next_retry_at FROM file_s3
		WHERE file_id = ? AND endpoint_id = 'backup'`, rec.ID).Scan(&state, &nextRetry); err != nil {
		t.Fatalf("load failed delete state: %v", err)
	}
	if state != string(ReplicaStateDeleteFailed) || !nextRetry.Valid {
		t.Fatalf("state = %q, next_retry valid = %v; want delete_failed with retry", state, nextRetry.Valid)
	}

	wrapper.failDelete["backup"] = false
	if _, err := svc.DB.Exec(`UPDATE file_s3 SET next_retry_at = NULL
		WHERE file_id = ? AND endpoint_id = 'backup'`, rec.ID); err != nil {
		t.Fatalf("make retry due: %v", err)
	}
	if _, err := svc.RepairSweepTask(context.Background(), &jobs.RunContext{DB: svc.DB.DB}); err != nil {
		t.Fatalf("RepairSweepTask retry: %v", err)
	}
	if err := svc.DB.QueryRow(`SELECT state FROM file_s3
		WHERE file_id = ? AND endpoint_id = 'backup'`, rec.ID).Scan(&state); err != nil {
		t.Fatalf("load recovered state: %v", err)
	}
	if state != string(ReplicaStateDeleted) {
		t.Fatalf("state after retry = %q, want deleted", state)
	}
}

func TestRemoveAttachmentPreservesForeignPendingOwner(t *testing.T) {
	svc, _ := newTestService(t)
	ownerNoteID := covmediaCreateNote(t, svc, "pending owner")
	otherNoteID := covmediaCreateNote(t, svc, "attachment removal")
	rec, _, err := svc.CreatePendingInline(context.Background(), ownerNoteID, "pending.bin", "application/octet-stream", strings.NewReader("payload"))
	if err != nil {
		t.Fatalf("CreatePendingInline: %v", err)
	}
	if _, err := svc.DB.Exec(`INSERT INTO files_refs (note_id, file_id, ref_kind) VALUES (?, ?, 'attachment')`, otherNoteID, rec.ID); err != nil {
		t.Fatalf("insert attachment ref: %v", err)
	}
	enqueue := &covmediaEnqueueRecorder{}
	svc.EnqueueFunc = enqueue.fn

	// Removing the last ordinary ref must not override a different note's
	// unresolved pending ownership or enqueue permanent replica deletion.
	if err := svc.RemoveAttachment(context.Background(), otherNoteID, rec.ID); err != nil {
		t.Fatalf("RemoveAttachment: %v", err)
	}
	var deletedAt sql.NullString
	var pendingOwner sql.NullInt64
	if err := svc.DB.QueryRow(`SELECT deleted_at, pending_inline_note_id FROM files WHERE id = ?`, rec.ID).
		Scan(&deletedAt, &pendingOwner); err != nil {
		t.Fatalf("load pending file: %v", err)
	}
	if deletedAt.Valid || !pendingOwner.Valid || pendingOwner.Int64 != ownerNoteID {
		t.Fatalf("deleted=%v pending=%v; want active file owned by note %d", deletedAt.Valid, pendingOwner, ownerNoteID)
	}
	if len(enqueue.calls) != 0 {
		t.Fatalf("delete jobs enqueued for foreign pending file: %+v", enqueue.calls)
	}
}

func TestRepairSweepDoesNotDeleteActiveFile(t *testing.T) {
	svc, store := newTestService(t)
	noteID := covmediaCreateNote(t, svc, "active delete guard")
	rec, _, err := svc.CreateAttachment(context.Background(), noteID, "active.bin", "application/octet-stream", strings.NewReader("payload"))
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	if _, err := svc.DB.Exec(`UPDATE file_s3 SET state = 'delete_failed', next_retry_at = NULL
		WHERE file_id = ? AND endpoint_id = 'primary'`, rec.ID); err != nil {
		t.Fatalf("set inconsistent delete state: %v", err)
	}
	if _, err := svc.RepairSweepTask(context.Background(), &jobs.RunContext{DB: svc.DB.DB}); err != nil {
		t.Fatalf("RepairSweepTask: %v", err)
	}
	var nextRetry sql.NullTime
	if err := svc.DB.QueryRow(`SELECT next_retry_at FROM file_s3
		WHERE file_id = ? AND endpoint_id = 'primary'`, rec.ID).Scan(&nextRetry); err != nil {
		t.Fatalf("load retry state: %v", err)
	}
	if !nextRetry.Valid {
		t.Fatal("active-file safety refusal did not move the row out of the due window")
	}
	store.mu.Lock()
	_, exists := store.objects["primary/"+rec.StorageKey]
	store.mu.Unlock()
	if !exists {
		t.Fatal("repair sweep deleted an active file's remote object")
	}
}
