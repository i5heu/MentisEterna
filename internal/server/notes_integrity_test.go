package server

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDeleteNoteOwnershipFailureRollsBackAndRetryPreservesRow(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "delete ownership fault")
	rec, _, err := s.mediaService.CreateAttachment(context.Background(), noteID, "owned.bin", "application/octet-stream", strings.NewReader("payload"))
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	setOwner := func(value any) {
		t.Helper()
		if _, err := s.db.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
			t.Fatalf("disable foreign keys: %v", err)
		}
		if _, err := s.db.Exec(`UPDATE files SET pending_inline_note_id = ? WHERE id = ?`, value, rec.ID); err != nil {
			t.Fatalf("set owner: %v", err)
		}
		if _, err := s.db.Exec(`PRAGMA foreign_keys=ON`); err != nil {
			t.Fatalf("enable foreign keys: %v", err)
		}
	}
	setOwner("temporarily-unreadable")

	request := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		s.deleteNote(w, httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/notes/%d", noteID), nil))
		return w
	}
	if w := request(); w.Code != http.StatusInternalServerError {
		t.Fatalf("delete during ownership fault = %d, want 500: %s", w.Code, w.Body.String())
	}
	var notes int
	var deletedAt sql.NullString
	var refs int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM notes WHERE id = ?`, noteID).Scan(&notes); err != nil {
		t.Fatalf("count notes: %v", err)
	}
	if err := s.db.QueryRow(`SELECT deleted_at FROM files WHERE id = ?`, rec.ID).Scan(&deletedAt); err != nil {
		t.Fatalf("load file: %v", err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM files_refs WHERE file_id = ?`, rec.ID).Scan(&refs); err != nil {
		t.Fatalf("count refs: %v", err)
	}
	if notes != 1 || deletedAt.Valid || refs != 1 {
		t.Fatalf("rollback state notes=%d deleted=%v refs=%d; want note/ref preserved and file active", notes, deletedAt.Valid, refs)
	}

	setOwner(nil)
	if w := request(); w.Code != http.StatusNoContent {
		t.Fatalf("delete after recovery = %d, want 204: %s", w.Code, w.Body.String())
	}
	var originalNoteID, pendingOwner sql.NullInt64
	if err := s.db.QueryRow(`SELECT original_note_id, pending_inline_note_id, deleted_at FROM files WHERE id = ?`, rec.ID).
		Scan(&originalNoteID, &pendingOwner, &deletedAt); err != nil {
		t.Fatalf("load file after delete: %v", err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM notes WHERE id = ?`, noteID).Scan(&notes); err != nil {
		t.Fatalf("count notes after delete: %v", err)
	}
	if notes != 0 || !deletedAt.Valid || originalNoteID.Valid || pendingOwner.Valid {
		t.Fatalf("post-delete notes=%d deleted=%v original=%v pending=%v; want note gone and soft-deleted file row retained",
			notes, deletedAt.Valid, originalNoteID.Valid, pendingOwner.Valid)
	}
}

func TestDeleteNotePreservesSharedPendingFile(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	ownerNoteID := covinfraCreateNoteDirect(t, s, "pending owner")
	otherNoteID := covinfraCreateNoteDirect(t, s, "other reference")
	rec, _, err := s.mediaService.CreatePendingInline(context.Background(), ownerNoteID, "shared.bin", "application/octet-stream", strings.NewReader("payload"))
	if err != nil {
		t.Fatalf("CreatePendingInline: %v", err)
	}
	if _, err := s.db.Exec(`INSERT INTO files_refs (note_id, file_id, ref_kind) VALUES (?, ?, 'attachment')`, otherNoteID, rec.ID); err != nil {
		t.Fatalf("share file: %v", err)
	}

	w := httptest.NewRecorder()
	s.deleteNote(w, httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/notes/%d", ownerNoteID), nil))
	if w.Code != http.StatusNoContent {
		t.Fatalf("delete owner = %d, want 204: %s", w.Code, w.Body.String())
	}
	var deletedAt sql.NullString
	var pendingOwner sql.NullInt64
	var otherRefs int
	if err := s.db.QueryRow(`SELECT deleted_at, pending_inline_note_id FROM files WHERE id = ?`, rec.ID).Scan(&deletedAt, &pendingOwner); err != nil {
		t.Fatalf("load shared file: %v", err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM files_refs WHERE note_id = ? AND file_id = ?`, otherNoteID, rec.ID).Scan(&otherRefs); err != nil {
		t.Fatalf("count other refs: %v", err)
	}
	if deletedAt.Valid || pendingOwner.Valid || otherRefs != 1 {
		t.Fatalf("shared file deleted=%v pending=%v other refs=%d; want active detached file with ref intact",
			deletedAt.Valid, pendingOwner.Valid, otherRefs)
	}
}

func TestDeleteNoteSearchCleanupFailureRollsBack(t *testing.T) {
	s := newTestServerWithEmbedder(t)
	note := helperCreateNoteSync(t, s, "indexed delete", "searchable body", nil)
	if _, err := s.db.Exec(`CREATE TRIGGER integrity_fail_chunk_delete BEFORE DELETE ON note_search_chunks
		BEGIN SELECT RAISE(FAIL, 'injected search cleanup failure'); END`); err != nil {
		t.Fatalf("create search failure trigger: %v", err)
	}
	countChunks := func() int {
		t.Helper()
		var count int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM note_search_chunks WHERE note_id = ?`, note.ID).Scan(&count); err != nil {
			t.Fatalf("count chunks: %v", err)
		}
		return count
	}
	before := countChunks()
	if before == 0 {
		t.Fatal("test requires indexed chunks")
	}
	w := httptest.NewRecorder()
	s.deleteNote(w, httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/notes/%d", note.ID), nil))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("delete during search cleanup fault = %d, want 500: %s", w.Code, w.Body.String())
	}
	if after := countChunks(); after != before {
		t.Fatalf("chunks after rollback = %d, want %d", after, before)
	}
	var notes int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM notes WHERE id = ?`, note.ID).Scan(&notes); err != nil {
		t.Fatalf("count notes: %v", err)
	}
	if notes != 1 {
		t.Fatal("note was deleted despite search cleanup failure")
	}

	if _, err := s.db.Exec(`DROP TRIGGER integrity_fail_chunk_delete`); err != nil {
		t.Fatalf("drop search failure trigger: %v", err)
	}
	w = httptest.NewRecorder()
	s.deleteNote(w, httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/notes/%d", note.ID), nil))
	if w.Code != http.StatusNoContent {
		t.Fatalf("delete after search recovery = %d, want 204: %s", w.Code, w.Body.String())
	}
	if after := countChunks(); after != 0 {
		t.Fatalf("chunks after successful delete = %d, want zero", after)
	}
}

func TestDeleteNoteSoftDeleteFailureRollsBack(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "soft delete fault")
	rec, _, err := s.mediaService.CreateAttachment(context.Background(), noteID, "file.bin", "application/octet-stream", strings.NewReader("payload"))
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER integrity_fail_file_soft_delete BEFORE UPDATE ON files
		BEGIN SELECT RAISE(FAIL, 'injected soft delete failure'); END`); err != nil {
		t.Fatalf("create file failure trigger: %v", err)
	}
	w := httptest.NewRecorder()
	s.deleteNote(w, httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/notes/%d", noteID), nil))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("delete during soft-delete fault = %d, want 500: %s", w.Code, w.Body.String())
	}
	var notes int
	var deletedAt sql.NullString
	var refs int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM notes WHERE id = ?`, noteID).Scan(&notes); err != nil {
		t.Fatalf("count notes: %v", err)
	}
	if err := s.db.QueryRow(`SELECT deleted_at FROM files WHERE id = ?`, rec.ID).Scan(&deletedAt); err != nil {
		t.Fatalf("load file: %v", err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM files_refs WHERE file_id = ?`, rec.ID).Scan(&refs); err != nil {
		t.Fatalf("count refs: %v", err)
	}
	if notes != 1 || deletedAt.Valid || refs != 1 {
		t.Fatalf("rollback notes=%d deleted=%v refs=%d; want complete preservation", notes, deletedAt.Valid, refs)
	}
}
