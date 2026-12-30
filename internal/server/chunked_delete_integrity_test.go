package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

func finalizeReconciledDeleteFixture(t *testing.T) (*Server, int64, string, int64) {
	t.Helper()
	s, noteID, uploadID, _ := newChunkedIntegrityFixture(t)
	_, file, err := s.finalizeChunkedUploadSession(noteID, uploadID)
	if err != nil {
		t.Fatalf("finalize reconciled fixture: %v", err)
	}
	if file == nil || file.ID <= 0 {
		t.Fatalf("finalize returned no durable file: %+v", file)
	}
	var pendingOwner sql.NullInt64
	var refs int
	if err := s.db.QueryRow(`SELECT pending_inline_note_id FROM files WHERE id = ?`, file.ID).Scan(&pendingOwner); err != nil {
		t.Fatalf("load pending owner: %v", err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM files_refs WHERE note_id = ? AND file_id = ? AND ref_kind = 'inline'`, noteID, file.ID).Scan(&refs); err != nil {
		t.Fatalf("count reconciled refs: %v", err)
	}
	if pendingOwner.Valid || refs != 1 {
		t.Fatalf("fixture is not reconciled: pending owner=%v refs=%d", pendingOwner, refs)
	}
	if got := covinfraSessionStatus(t, s, uploadID); got != "done" {
		t.Fatalf("fixture status = %q, want done", got)
	}
	return s, noteID, uploadID, file.ID
}

func TestDoneReconciledDeleteWinsOverStatusAndFinishRetry(t *testing.T) {
	s, noteID, uploadID, fileID := finalizeReconciledDeleteFixture(t)
	secondResult := fmt.Sprintf(`{"file":{"id":%d,"url":"/file/%d/%d"},"error":"old retry","retryable":true}`, fileID, noteID, fileID)
	secondUploadID := uploadID + "-second"
	covinfraInsertSession(t, s, noteID, secondUploadID, covinfraSessionOpts{
		status: uploadStatusFinishFailed, inline: true, finishResult: &secondResult,
		expiresAt: time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC),
	})

	// Exercise the actual user deletion handler after reconciliation has cleared
	// pending_inline_note_id. The old path soft-deleted here and a later done
	// status poll changed the session to finish_failed/9999 with perpetual 503s.
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/notes/%d/files/%d", noteID, fileID), nil)
	s.deleteAttachment(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("delete status = %d: %s", w.Code, w.Body.String())
	}
	row, err := s.loadUploadSession(uploadID, noteID)
	if err != nil {
		t.Fatalf("load cancelled session: %v", err)
	}
	if row.Status != uploadStatusCancelled {
		t.Fatalf("session status after delete = %q, want cancelled", row.Status)
	}
	if expiry := parseTime(row.ExpiresAt); expiry.IsZero() || expiry.Year() == 9999 {
		t.Fatalf("cancelled expiry = %q, want bounded visible TTL", row.ExpiresAt)
	}
	secondRow, err := s.loadUploadSession(secondUploadID, noteID)
	if err != nil {
		t.Fatalf("load second cancelled session: %v", err)
	}
	if secondRow.Status != uploadStatusCancelled || parseTime(secondRow.ExpiresAt).Year() == 9999 {
		t.Fatalf("second referencing session = status %q expiry %q, want bounded cancelled", secondRow.Status, secondRow.ExpiresAt)
	}
	var deletedAt sql.NullString
	if err := s.db.QueryRow(`SELECT deleted_at FROM files WHERE id = ?`, fileID).Scan(&deletedAt); err != nil {
		t.Fatalf("load deleted file: %v", err)
	}
	if !deletedAt.Valid {
		t.Fatal("user-approved file deletion was not committed")
	}

	type statusResponse struct {
		Status    string          `json:"status"`
		Error     string          `json:"error"`
		Retryable bool            `json:"retryable"`
		Result    json.RawMessage `json:"result"`
	}
	pollStatus := func() (int, statusResponse) {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/notes/%d/chunked/%s", noteID, uploadID), nil)
		s.handleChunkedStatus(w, req, noteID, uploadID)
		var response statusResponse
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatalf("decode status response: %v (body %s)", err, w.Body.String())
		}
		return w.Code, response
	}
	assertCancelled := func(code int, response statusResponse) {
		t.Helper()
		if code != http.StatusOK || response.Status != uploadStatusCancelled || response.Retryable || response.Error != "" || len(response.Result) != 0 {
			t.Fatalf("status poll = (%d, %+v), want clean terminal cancelled response", code, response)
		}
	}
	code, response := pollStatus()
	assertCancelled(code, response)

	// Finish must not reassemble or reconcile the deleted file.
	finished := callFinish(t, s, noteID, uploadID)
	if finished.Code != http.StatusConflict || !strings.Contains(finished.Body.String(), uploadStatusCancelled) {
		t.Fatalf("finish after delete = %d: %s, want terminal cancelled conflict", finished.Code, finished.Body.String())
	}

	// Simulate a retry that loaded done before deletion and tries to persist its
	// result late. The conditional UPDATE must preserve the user's decision.
	lateErr := s.persistChunkedFinishResult(uploadID, "done", map[string]interface{}{
		"file": map[string]interface{}{"id": fileID},
	})
	if !errors.Is(lateErr, errChunkedUploadCancelled) {
		t.Fatalf("late finish write error = %v, want errChunkedUploadCancelled", lateErr)
	}

	// Simulate finalizer, heartbeat, and chunk requests that loaded the old
	// state before deletion and write only now. A fixed expiry makes any TTL
	// extension deterministic; all three mutations must be complete no-ops.
	const lateExpiry = "2000-01-01T00:00:00.000Z"
	if _, err := s.db.Exec(`UPDATE upload_sessions SET expires_at = ? WHERE upload_id = ?`, lateExpiry, uploadID); err != nil {
		t.Fatalf("set late-write expiry sentinel: %v", err)
	}
	type mutationState struct {
		Status     string
		ExpiresAt  string
		ChunksDone string
	}
	readMutationState := func() mutationState {
		t.Helper()
		row, err := s.loadUploadSession(uploadID, noteID)
		if err != nil {
			t.Fatalf("load late-write state: %v", err)
		}
		return mutationState{Status: row.Status, ExpiresAt: row.ExpiresAt, ChunksDone: row.ChunksDone}
	}
	beforeLateWrites := readMutationState()
	s.updateUploadStatus(uploadID, "processing")
	if err := s.touchUploadSession(uploadID); !errors.Is(err, errChunkedUploadCancelled) {
		t.Fatalf("late heartbeat error = %v, want errChunkedUploadCancelled", err)
	}
	if _, err := s.addChunkDone(uploadID, 0, 1); !errors.Is(err, errChunkedUploadCancelled) {
		t.Fatalf("late chunk write error = %v, want errChunkedUploadCancelled", err)
	}
	if diff := cmp.Diff(beforeLateWrites, readMutationState()); diff != "" {
		t.Fatalf("late writes changed cancelled session (-before +after):\n%s", diff)
	}
	code, response = pollStatus()
	assertCancelled(code, response)

	var fileCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM files`).Scan(&fileCount); err != nil {
		t.Fatalf("count files: %v", err)
	}
	if fileCount != 1 {
		t.Fatalf("file count = %d, want only the original deleted file", fileCount)
	}
	if got := covinfraSessionStatus(t, s, uploadID); got != uploadStatusCancelled {
		t.Fatalf("final session status = %q, want cancelled", got)
	}
}

func TestDoneReconciledDeleteCancellationFailureRollsBack(t *testing.T) {
	s, noteID, uploadID, fileID := finalizeReconciledDeleteFixture(t)
	if _, err := s.db.Exec(`CREATE TRIGGER fail_reconciled_session_cancel BEFORE UPDATE ON upload_sessions
		BEGIN SELECT RAISE(FAIL, 'injected session cancellation failure'); END`); err != nil {
		t.Fatalf("install cancellation fault: %v", err)
	}

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/notes/%d/files/%d", noteID, fileID), nil)
	s.deleteAttachment(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("delete during cancellation fault = %d, want 500: %s", w.Code, w.Body.String())
	}
	var deletedAt sql.NullString
	var refs int
	if err := s.db.QueryRow(`SELECT deleted_at FROM files WHERE id = ?`, fileID).Scan(&deletedAt); err != nil {
		t.Fatalf("load file after rollback: %v", err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM files_refs WHERE note_id = ? AND file_id = ?`, noteID, fileID).Scan(&refs); err != nil {
		t.Fatalf("count refs after rollback: %v", err)
	}
	if deletedAt.Valid || refs != 1 {
		t.Fatalf("cancellation failure partially deleted file: deleted=%v refs=%d", deletedAt.Valid, refs)
	}
	if got := covinfraSessionStatus(t, s, uploadID); got != "done" {
		t.Fatalf("session status after rollback = %q, want done", got)
	}
	if _, err := s.db.Exec(`DROP TRIGGER fail_reconciled_session_cancel`); err != nil {
		t.Fatalf("remove cancellation fault: %v", err)
	}
}
