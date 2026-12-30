package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func deleteReconciledFileThroughHandler(t *testing.T, s *Server, noteID, fileID int64) {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/notes/%d/files/%d", noteID, fileID), nil)
	s.deleteAttachment(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("delete status = %d: %s", w.Code, w.Body.String())
	}
}

func TestDeleteDuringRetryReconciliationCannotResurrectState(t *testing.T) {
	s, noteID, uploadID, fileID := finalizeReconciledDeleteFixture(t)
	row, err := s.loadUploadSession(uploadID, noteID)
	if err != nil {
		t.Fatalf("load session: %v", err)
	}
	if row.PlaceholderToken == nil {
		t.Fatal("fixture has no placeholder token")
	}
	markerBody := fmt.Sprintf("before ![pic](__upload__:%s) after", *row.PlaceholderToken)
	// Reintroduce the pre-reconciliation marker to model a legacy retry that
	// loaded done before the user deleted the already-reconciled file.
	if _, err := s.db.Exec(`INSERT INTO updates (note_id, body) VALUES (?, ?)`, noteID, markerBody); err != nil {
		t.Fatalf("seed marker revision: %v", err)
	}
	var revisionsBefore int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM updates WHERE note_id = ?`, noteID).Scan(&revisionsBefore); err != nil {
		t.Fatalf("count revisions: %v", err)
	}

	enteredInsert := make(chan struct{})
	releaseInsert := make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseInsert) }) }
	s.beforeUploadResolutionInsert = func() {
		enteredOnce.Do(func() { close(enteredInsert) })
		<-releaseInsert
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
		s.beforeUploadResolutionInsert = nil
	})

	select {
	case <-enteredInsert:
	case <-time.After(5 * time.Second):
		t.Fatal("retry did not reach the guarded revision insert")
	}
	// The retry is paused after reading done/body but before its INSERT. The
	// real deletion must commit in this window and win the subsequent guard.
	deleteReconciledFileThroughHandler(t, s, noteID, fileID)
	release()
	select {
	case err := <-errCh:
		if !errors.Is(err, errChunkedUploadCancelled) {
			t.Fatalf("retry error = %v, want errChunkedUploadCancelled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("retry remained blocked after deletion")
	}
	<-done

	var revisionsAfter int
	var latestBody string
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM updates WHERE note_id = ?`, noteID).Scan(&revisionsAfter); err != nil {
		t.Fatalf("count revisions after retry: %v", err)
	}
	if err := s.db.QueryRow(`SELECT body FROM updates WHERE note_id = ? ORDER BY id DESC LIMIT 1`, noteID).Scan(&latestBody); err != nil {
		t.Fatalf("load latest body: %v", err)
	}
	if revisionsAfter != revisionsBefore || latestBody != markerBody {
		t.Fatalf("retry resurrected body state: revisions %d -> %d, latest %q", revisionsBefore, revisionsAfter, latestBody)
	}
	var refs int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM files_refs WHERE note_id = ? AND file_id = ?`, noteID, fileID).Scan(&refs); err != nil {
		t.Fatalf("count refs: %v", err)
	}
	if refs != 0 {
		t.Fatalf("retry recreated %d refs after deletion", refs)
	}
	if got := covinfraSessionStatus(t, s, uploadID); got != uploadStatusCancelled {
		t.Fatalf("session status = %q, want cancelled", got)
	}

	// Independently exercise a late media reconciliation after deletion. Its
	// INSERT...SELECT live-file guard must not recreate the deleted file's ref.
	body := fmt.Sprintf("![pic](/file/%d/%d)", noteID, fileID)
	if _, err := s.mediaService.ReconcileInlineRefs(context.Background(), noteID, body); err != nil {
		t.Fatalf("late reconciliation: %v", err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM files_refs WHERE note_id = ? AND file_id = ?`, noteID, fileID).Scan(&refs); err != nil {
		t.Fatalf("count refs after late reconciliation: %v", err)
	}
	if refs != 0 {
		t.Fatalf("late reconciliation recreated %d refs", refs)
	}
	var deletedAt sql.NullString
	if err := s.db.QueryRow(`SELECT deleted_at FROM files WHERE id = ?`, fileID).Scan(&deletedAt); err != nil {
		t.Fatalf("load file: %v", err)
	}
	if !deletedAt.Valid {
		t.Fatal("late reconciliation resurrected the deleted file")
	}
}

func TestStartAfterDeleteDoesNotReturnCancelledPlaceholder(t *testing.T) {
	s, noteID, uploadID, fileID := finalizeReconciledDeleteFixture(t)
	row, err := s.loadUploadSession(uploadID, noteID)
	if err != nil {
		t.Fatalf("load session: %v", err)
	}
	if row.PlaceholderToken == nil {
		t.Fatal("fixture has no placeholder token")
	}
	deleteReconciledFileThroughHandler(t, s, noteID, fileID)

	// An explicit new start is distinct from polling the old session. It must
	// not receive the cancelled row as an idempotent success, and starting alone
	// must not recreate the deleted file.
	payload, err := json.Marshal(map[string]interface{}{
		"filename": "new.png", "total_size": 1, "chunk_size": 1, "total_chunks": 1,
		"inline": true, "placeholder_token": *row.PlaceholderToken,
	})
	if err != nil {
		t.Fatalf("marshal start: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/notes/%d/chunked/start", noteID), bytes.NewReader(payload))
	w := httptest.NewRecorder()
	s.handleChunkedStart(w, req, noteID)
	if w.Code != http.StatusOK {
		t.Fatalf("start status = %d: %s", w.Code, w.Body.String())
	}
	var response struct {
		UploadID string `json:"upload_id"`
		Status   string `json:"status"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode start: %v", err)
	}
	if response.UploadID == "" || response.UploadID == uploadID || response.Status != "uploading" {
		t.Fatalf("start response = %+v, want a fresh uploading session", response)
	}
	if got := covinfraSessionStatus(t, s, uploadID); got != uploadStatusCancelled {
		t.Fatalf("old session status = %q, want cancelled", got)
	}
	var fileCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM files`).Scan(&fileCount); err != nil {
		t.Fatalf("count files: %v", err)
	}
	if fileCount != 1 {
		t.Fatalf("file count after start = %d, want only the original deleted file", fileCount)
	}
}
