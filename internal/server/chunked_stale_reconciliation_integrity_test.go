package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/internal/notebody"
)

func staleReconciliationSeedRevisionRetry(t *testing.T) (*Server, int64, string, int64) {
	t.Helper()
	s, noteID, uploadID, fileID := finalizeReconciledDeleteFixture(t)
	row, err := s.loadUploadSession(uploadID, noteID)
	if err != nil {
		t.Fatalf("load session: %v", err)
	}
	if row.PlaceholderToken == nil || row.FinishResult == nil {
		t.Fatal("fixture lacks placeholder or finish result")
	}
	marker := fmt.Sprintf("before ![pic](__upload__:%s) after", *row.PlaceholderToken)
	if err := notebody.Insert(context.Background(), s.db, noteID, marker); err != nil {
		t.Fatalf("seed marker revision: %v", err)
	}
	if _, err := s.db.Exec(`UPDATE upload_sessions SET status = ?, finish_result = ?, expires_at = ? WHERE upload_id = ?`,
		uploadStatusFinishFailed, *row.FinishResult, retryableUploadExpiry, uploadID); err != nil {
		t.Fatalf("make session retryable: %v", err)
	}
	return s, noteID, uploadID, fileID
}

func staleReconciliationRunPausedRetry(t *testing.T, s *Server, noteID int64, uploadID string, duringPause func()) error {
	t.Helper()
	entered := make(chan struct{})
	releaseCh := make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
	s.afterUploadResolutionInsert = func() {
		enteredOnce.Do(func() { close(entered) })
		<-releaseCh
	}
	errCh := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _, err := s.retryFinishedChunkedUpload(context.Background(), noteID, uploadID)
		errCh <- err
	}()
	t.Cleanup(func() {
		release()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("retry did not stop during cleanup")
		}
		s.afterUploadResolutionInsert = nil
	})

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("retry did not reach the post-insert pause")
	}
	duringPause()
	release()
	var err error
	select {
	case err = <-errCh:
	case <-time.After(5 * time.Second):
		t.Fatal("retry did not finish after release")
	}
	<-done
	s.afterUploadResolutionInsert = nil
	return err
}

func TestStaleReconciliationStaleRevisionCannotOverwriteNewerRefs(t *testing.T) {
	s, noteID, uploadID, fileID := staleReconciliationSeedRevisionRetry(t)
	var otherID int64
	err := staleReconciliationRunPausedRetry(t, s, noteID, uploadID, func() {
		other, _, err := s.mediaService.CreateAttachment(context.Background(), noteID, "other.png", "image/png", strings.NewReader("other"))
		if err != nil {
			t.Fatalf("create other file: %v", err)
		}
		otherID = other.ID
		rev3 := fmt.Sprintf("new revision ![other](/file/%d/%d)", noteID, otherID)
		if err := notebody.Insert(context.Background(), s.db, noteID, rev3); err != nil {
			t.Fatalf("insert newer revision: %v", err)
		}
		if _, err := s.mediaService.ReconcileInlineRefs(context.Background(), noteID, rev3); err != nil {
			t.Fatalf("reconcile newer revision: %v", err)
		}
	})
	if err != nil {
		t.Errorf("latest-body retry error = %v, want successful reconciliation of the newer revision", err)
	}

	for name, tc := range map[string]struct {
		fileID int64
		want   int
	}{
		// The old resolved revision must not restore its ref after rev3 removed it.
		"old file ref stays removed": {fileID: fileID, want: 0},
		// The newer revision's ref must survive the old retry's reconciliation.
		"new file ref survives": {fileID: otherID, want: 1},
	} {
		t.Run(name, func(t *testing.T) {
			var refs int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM files_refs WHERE note_id = ? AND file_id = ? AND ref_kind = 'inline'`, noteID, tc.fileID).Scan(&refs); err != nil {
				t.Fatalf("count refs: %v", err)
			}
			if refs != tc.want {
				t.Errorf("inline refs for file %d = %d, want %d", tc.fileID, refs, tc.want)
			}
		})
	}
}

func TestStaleReconciliationStaleRevisionCannotDeleteNewerPendingFile(t *testing.T) {
	s, noteID, uploadID, fileID := staleReconciliationSeedRevisionRetry(t)
	var pendingID int64
	err := staleReconciliationRunPausedRetry(t, s, noteID, uploadID, func() {
		pending, _, err := s.mediaService.CreatePendingInline(context.Background(), noteID, "pending.png", "image/png", strings.NewReader("pending"))
		if err != nil {
			t.Fatalf("create newer pending file: %v", err)
		}
		pendingID = pending.ID
		// Rev3 includes the new pending file. Reconciling stale rev2 would
		// delete it; reconciling the latest committed body must retain it.
		rev3 := fmt.Sprintf("newer user revision ![pending](/file/%d/%d)", noteID, pendingID)
		if err := notebody.Insert(context.Background(), s.db, noteID, rev3); err != nil {
			t.Fatalf("insert newer revision: %v", err)
		}
	})
	if err != nil {
		t.Errorf("latest-body retry error = %v, want successful reconciliation of the newer revision", err)
	}

	var deletedAt sql.NullString
	var pendingOwner sql.NullInt64
	if err := s.db.QueryRow(`SELECT deleted_at, pending_inline_note_id FROM files WHERE id = ?`, pendingID).Scan(&deletedAt, &pendingOwner); err != nil {
		t.Fatalf("load newer pending file: %v", err)
	}
	if deletedAt.Valid || pendingOwner.Valid {
		t.Errorf("newer referenced file was not reconciled from rev3: deleted=%v owner=%v", deletedAt.Valid, pendingOwner)
	}
	for name, tc := range map[string]struct {
		fileID int64
		want   int
	}{
		// The latest revision omits the old file, so its stale ref must stay removed.
		"old file ref stays removed": {fileID: fileID, want: 0},
		// The latest revision includes the newer file, so stale rev2 must not delete it.
		"new pending file gains its current ref": {fileID: pendingID, want: 1},
	} {
		t.Run(name, func(t *testing.T) {
			var refs int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM files_refs WHERE note_id = ? AND file_id = ? AND ref_kind = 'inline'`, noteID, tc.fileID).Scan(&refs); err != nil {
				t.Fatalf("count refs: %v", err)
			}
			if refs != tc.want {
				t.Errorf("inline refs for file %d = %d, want %d", tc.fileID, refs, tc.want)
			}
		})
	}
}

func TestStaleReconciliationSharedFileDeleteStaysDeletedOnStatusRetry(t *testing.T) {
	s, noteA, uploadA, fileID := finalizeReconciledDeleteFixture(t)
	noteB := covinfraCreateNoteDirect(t, s, "staleReconciliation shared file other note")
	if _, err := s.db.Exec(`INSERT INTO files_refs (note_id, file_id, ref_kind) VALUES (?, ?, 'attachment')`, noteB, fileID); err != nil {
		t.Fatalf("share file with note B: %v", err)
	}
	resultB := fmt.Sprintf(`{"file":{"id":%d,"url":"/file/%d/%d"}}`, fileID, noteB, fileID)
	uploadB := "staleReconciliation-shared-note-b"
	covinfraInsertSession(t, s, noteB, uploadB, covinfraSessionOpts{
		status: "done", inline: true, finishResult: &resultB,
		expiresAt: time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC),
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/notes/%d/files/%d", noteA, fileID), nil)
	s.deleteAttachment(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("delete note A ref = %d: %s", w.Code, w.Body.String())
	}

	statusW := httptest.NewRecorder()
	statusReq := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/notes/%d/chunked/%s", noteA, uploadA), nil)
	s.handleChunkedStatus(statusW, statusReq, noteA, uploadA)
	var response struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(statusW.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if statusW.Code != http.StatusOK || response.Status != uploadStatusCancelled {
		t.Errorf("note A status after shared delete = (%d, %q), want cancelled", statusW.Code, response.Status)
	}
	if got := covinfraSessionStatus(t, s, uploadA); got != uploadStatusCancelled {
		t.Errorf("note A session = %q, want cancelled", got)
	}
	if got := covinfraSessionStatus(t, s, uploadB); got != "done" {
		t.Errorf("note B session = %q, want its independent done state preserved", got)
	}
	for name, tc := range map[string]struct {
		noteID int64
		want   int
	}{
		// A's deliberate ref removal must not be undone by its old session.
		"note A ref stays removed": {noteID: noteA, want: 0},
		// B's independent ref and the shared live file must remain intact.
		"note B ref survives": {noteID: noteB, want: 1},
	} {
		t.Run(name, func(t *testing.T) {
			var refs int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM files_refs WHERE note_id = ? AND file_id = ?`, tc.noteID, fileID).Scan(&refs); err != nil {
				t.Fatalf("count refs: %v", err)
			}
			if refs != tc.want {
				t.Errorf("refs for note %d = %d, want %d", tc.noteID, refs, tc.want)
			}
		})
	}
	var deletedAt sql.NullString
	if err := s.db.QueryRow(`SELECT deleted_at FROM files WHERE id = ?`, fileID).Scan(&deletedAt); err != nil {
		t.Fatalf("load shared file: %v", err)
	}
	if deletedAt.Valid {
		t.Error("shared file was soft-deleted despite note B's surviving ref")
	}
}
