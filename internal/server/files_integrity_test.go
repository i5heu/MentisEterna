package server

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDeleteAttachmentPreservesSameOwnerLiveUpload(t *testing.T) {
	cases := map[string]struct {
		status            string
		finishResult      func(int64) string
		wantDeleted       bool
		wantEnqueue       int
		wantSessionStatus string
	}{
		// A processing result still owns the pending file; removing the last
		// ordinary ref must not soft-delete it or enqueue replica deletion.
		"processing": {
			status:            "processing",
			wantSessionStatus: "processing",
			finishResult: func(id int64) string {
				return fmt.Sprintf(`{"file":{"id":%d,"url":"/file/1/%d"}}`, id, id)
			},
		},
		// The year-9999 retry row remains usable only if its file survives the
		// actual attachment removal path.
		"finish failed": {
			status:            uploadStatusFinishFailed,
			wantSessionStatus: uploadStatusFinishFailed,
			finishResult: func(id int64) string {
				return fmt.Sprintf(`{"file":{"id":%d,"url":"/file/1/%d"}}`, id, id)
			},
		},
		// Malformed JSON cannot prove that deletion is safe. The guard fails
		// closed rather than treating an unreadable result as no ownership.
		"malformed retry result": {
			status:            uploadStatusFinishFailed,
			wantSessionStatus: uploadStatusFinishFailed,
			finishResult: func(int64) string {
				return `{not-json`
			},
		},
		// A non-finalizing session does not block deletion; any result that
		// references the deleted file is cancelled instead of left retryable.
		"uploading control": {
			status:            "uploading",
			wantSessionStatus: uploadStatusCancelled,
			finishResult: func(id int64) string {
				return fmt.Sprintf(`{"file":{"id":%d,"url":"/file/1/%d"}}`, id, id)
			},
			wantDeleted: true,
			wantEnqueue: 1,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s, _ := newTestServerWithMedia(t)
			noteID := covinfraCreateNoteDirect(t, s, "same owner removal "+name)
			rec, _, err := s.mediaService.CreatePendingInline(context.Background(), noteID, "pending.bin", "application/octet-stream", strings.NewReader("payload"))
			if err != nil {
				t.Fatalf("CreatePendingInline: %v", err)
			}
			if _, err := s.db.Exec(`INSERT INTO files_refs (note_id, file_id, ref_kind) VALUES (?, ?, 'attachment')`, noteID, rec.ID); err != nil {
				t.Fatalf("insert ordinary ref: %v", err)
			}
			result := tc.finishResult(rec.ID)
			uploadID := "session-" + strings.ReplaceAll(name, " ", "-")
			covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{
				status: tc.status, inline: true, finishResult: &result,
				expiresAt: time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC),
			})
			enqueueCalls := 0
			s.mediaService.EnqueueFunc = func(_, _ string, _ []byte) (int64, error) {
				enqueueCalls++
				return 1, nil
			}

			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/notes/%d/files/%d", noteID, rec.ID), nil)
			s.deleteAttachment(w, req)
			if w.Code != http.StatusNoContent {
				t.Fatalf("delete status = %d: %s", w.Code, w.Body.String())
			}
			var deletedAt sql.NullString
			var pendingOwner sql.NullInt64
			if err := s.db.QueryRow(`SELECT deleted_at, pending_inline_note_id FROM files WHERE id = ?`, rec.ID).
				Scan(&deletedAt, &pendingOwner); err != nil {
				t.Fatalf("load file: %v", err)
			}
			if deletedAt.Valid != tc.wantDeleted {
				t.Fatalf("deleted_at valid = %v, want %v", deletedAt.Valid, tc.wantDeleted)
			}
			if !tc.wantDeleted && (!pendingOwner.Valid || pendingOwner.Int64 != noteID) {
				t.Fatalf("pending owner = %v, want note %d", pendingOwner, noteID)
			}
			if enqueueCalls != tc.wantEnqueue {
				t.Fatalf("delete enqueues = %d, want %d", enqueueCalls, tc.wantEnqueue)
			}
			var refs int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM files_refs WHERE note_id = ? AND file_id = ?`, noteID, rec.ID).Scan(&refs); err != nil {
				t.Fatal(err)
			}
			if refs != 0 {
				t.Fatalf("ordinary ref survived removal: %d", refs)
			}
			var sessionStatus string
			if err := s.db.QueryRow(`SELECT status FROM upload_sessions WHERE upload_id = ?`, uploadID).Scan(&sessionStatus); err != nil {
				t.Fatalf("load session status: %v", err)
			}
			if sessionStatus != tc.wantSessionStatus {
				t.Fatalf("session status = %q, want %q", sessionStatus, tc.wantSessionStatus)
			}
		})
	}
}
