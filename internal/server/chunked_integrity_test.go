package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/internal/jobs"
)

func newChunkedIntegrityFixture(t *testing.T) (*Server, int64, string, []byte) {
	t.Helper()
	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "chunked integrity")
	const token = "integrity-token"
	if _, err := s.db.Exec(`INSERT INTO updates (note_id, body) VALUES (?, ?)`, noteID,
		"before ![pic](__upload__:"+token+") after"); err != nil {
		t.Fatalf("seed note body: %v", err)
	}
	content := fakePNG()
	uploadID := "integrity-" + strings.ReplaceAll(t.Name(), "/", "-")
	covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{
		filename: "pic.png", mime: "image/png", totalSize: int64(len(content)), chunkSize: int64(len(content)),
		totalChunks: 1, chunksDone: "[0]", inline: true, placeholderToken: covinfraStrPtr(token),
	})
	covinfraWriteChunkFile(t, uploadID, 0, content)
	return s, noteID, uploadID, content
}

func TestAutoFinishFailureIsVisibleProtectedAndRetryableByStatus(t *testing.T) {
	s, noteID, uploadID, _ := newChunkedIntegrityFixture(t)
	if _, err := s.db.Exec(`CREATE TRIGGER integrity_fail_body_append BEFORE INSERT ON updates
		BEGIN SELECT RAISE(FAIL, 'injected body append failure'); END`); err != nil {
		t.Fatalf("create body failure trigger: %v", err)
	}

	// Wait on the goroutine's completion channel, not a sleep: this is the
	// exact bare auto-finish path with no HTTP finish request to rescue it.
	done := s.startAutoFinishChunkedUpload(noteID, uploadID)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("auto-finish did not complete")
	}
	if got := covinfraSessionStatus(t, s, uploadID); got != uploadStatusFinishFailed {
		t.Fatalf("status = %q, want %q", got, uploadStatusFinishFailed)
	}
	row, err := s.loadUploadSession(uploadID, noteID)
	if err != nil {
		t.Fatalf("load session: %v", err)
	}
	var stored map[string]any
	if err := json.Unmarshal([]byte(*row.FinishResult), &stored); err != nil {
		t.Fatalf("decode finish result: %v", err)
	}
	if stored["retryable"] != true || stored["error"] == "" {
		t.Fatalf("finish result is not user-visible and retryable: %v", stored)
	}
	if expiry := parseTime(row.ExpiresAt); expiry.IsZero() || expiry.Year() != 9999 {
		t.Fatalf("expires_at = %q, want retry-preserving expiry", row.ExpiresAt)
	}
	// A duplicate chunk retry must not shorten the retry-preserving expiry.
	if _, err := s.addChunkDone(uploadID, 0, 1); err != nil {
		t.Fatalf("duplicate chunk retry: %v", err)
	}
	row, err = s.loadUploadSession(uploadID, noteID)
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	if expiry := parseTime(row.ExpiresAt); expiry.IsZero() || expiry.Year() != 9999 {
		t.Fatalf("expires_at after chunk retry = %q, want retry-preserving expiry", row.ExpiresAt)
	}
	var fileID int64
	if err := s.db.QueryRow(`SELECT id FROM files`).Scan(&fileID); err != nil {
		t.Fatalf("load created file: %v", err)
	}

	// A status retry while the fault is still present returns an honest 503
	// and the same retryable result instead of claiming success.
	statusRequest := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/notes/%d/chunked/%s", noteID, uploadID), nil)
	statusResponse := httptest.NewRecorder()
	s.handleChunkedStatus(statusResponse, statusRequest, noteID, uploadID)
	if statusResponse.Code != http.StatusServiceUnavailable {
		t.Fatalf("status during fault = %d, want 503: %s", statusResponse.Code, statusResponse.Body.String())
	}
	var visible struct {
		Status    string `json:"status"`
		Error     string `json:"error"`
		Retryable bool   `json:"retryable"`
		Result    struct {
			File struct {
				ID int64 `json:"id"`
			} `json:"file"`
		} `json:"result"`
	}
	if err := json.Unmarshal(statusResponse.Body.Bytes(), &visible); err != nil {
		t.Fatalf("decode visible failure: %v", err)
	}
	if visible.Status != uploadStatusFinishFailed || !visible.Retryable || visible.Error == "" || visible.Result.File.ID != fileID {
		t.Fatalf("visible failure = %+v, want retryable status with file %d", visible, fileID)
	}

	// Age the pending file beyond the reaper cutoff. Its persisted file result
	// must protect it even though no inline ref exists yet.
	old := time.Now().UTC().Add(-2 * time.Hour).Format("2006-01-02T15:04:05.000Z")
	if _, err := s.db.Exec(`UPDATE files SET pending_inline_at = ? WHERE id = ?`, old, fileID); err != nil {
		t.Fatalf("age pending file: %v", err)
	}
	if _, err := s.mediaService.PendingInlineCleanupTask(context.Background(), &jobs.RunContext{DB: s.db.DB}); err != nil {
		t.Fatalf("PendingInlineCleanupTask: %v", err)
	}
	var deletedAt sql.NullString
	if err := s.db.QueryRow(`SELECT deleted_at FROM files WHERE id = ?`, fileID).Scan(&deletedAt); err != nil {
		t.Fatalf("load file after reaper: %v", err)
	}
	if deletedAt.Valid {
		t.Fatal("pending-inline reaper deleted an upload awaiting placeholder retry")
	}

	if _, err := s.db.Exec(`DROP TRIGGER integrity_fail_body_append`); err != nil {
		t.Fatalf("drop body failure trigger: %v", err)
	}
	statusResponse = httptest.NewRecorder()
	s.handleChunkedStatus(statusResponse, statusRequest, noteID, uploadID)
	if statusResponse.Code != http.StatusOK {
		t.Fatalf("status retry after recovery = %d, want 200: %s", statusResponse.Code, statusResponse.Body.String())
	}
	if err := json.Unmarshal(statusResponse.Body.Bytes(), &visible); err != nil {
		t.Fatalf("decode recovered status: %v", err)
	}
	if visible.Status != "done" || visible.Result.File.ID != fileID {
		t.Fatalf("recovered status = %+v, want done with original file %d", visible, fileID)
	}
	var fileCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM files`).Scan(&fileCount); err != nil {
		t.Fatalf("count files: %v", err)
	}
	if fileCount != 1 {
		t.Fatalf("retry created %d files, want the original one", fileCount)
	}
	var body string
	if err := s.db.QueryRow(`SELECT body FROM updates WHERE note_id = ? ORDER BY id DESC LIMIT 1`, noteID).Scan(&body); err != nil {
		t.Fatalf("load resolved body: %v", err)
	}
	if strings.Contains(body, "__upload__:") || !strings.Contains(body, fmt.Sprintf("/file/%d/%d", noteID, fileID)) {
		t.Fatalf("body was not resolved on retry: %q", body)
	}
	var pendingOwner sql.NullInt64
	var refs int
	if err := s.db.QueryRow(`SELECT pending_inline_note_id FROM files WHERE id = ?`, fileID).Scan(&pendingOwner); err != nil {
		t.Fatalf("load pending owner: %v", err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM files_refs WHERE note_id = ? AND file_id = ? AND ref_kind = 'inline'`, noteID, fileID).Scan(&refs); err != nil {
		t.Fatalf("count inline refs: %v", err)
	}
	if pendingOwner.Valid || refs != 1 {
		t.Fatalf("pending owner valid = %v, refs = %d; want cleared owner and one ref", pendingOwner.Valid, refs)
	}
}

func TestFinishRetryRepairsBodyWriteThenReferenceFailure(t *testing.T) {
	s, noteID, uploadID, _ := newChunkedIntegrityFixture(t)
	if _, err := s.db.Exec(`CREATE TRIGGER integrity_fail_inline_ref BEFORE INSERT ON files_refs
		WHEN NEW.ref_kind = 'inline' BEGIN SELECT RAISE(FAIL, 'injected ref failure'); END`); err != nil {
		t.Fatalf("create ref failure trigger: %v", err)
	}

	_, _, err := s.finalizeChunkedUploadSession(noteID, uploadID)
	if !errors.Is(err, errChunkedUploadFinishRetryable) || !errors.Is(err, errChunkedPlaceholderResolution) {
		t.Fatalf("finalize error = %v, want retryable placeholder resolution failure", err)
	}
	var fileID int64
	if err := s.db.QueryRow(`SELECT id FROM files`).Scan(&fileID); err != nil {
		t.Fatalf("load created file: %v", err)
	}
	var body string
	if err := s.db.QueryRow(`SELECT body FROM updates WHERE note_id = ? ORDER BY id DESC LIMIT 1`, noteID).Scan(&body); err != nil {
		t.Fatalf("load partially resolved body: %v", err)
	}
	if strings.Contains(body, "__upload__:") {
		t.Fatalf("test requires the body append to have succeeded: %q", body)
	}
	var pendingOwner sql.NullInt64
	var refs int
	if err := s.db.QueryRow(`SELECT pending_inline_note_id FROM files WHERE id = ?`, fileID).Scan(&pendingOwner); err != nil {
		t.Fatalf("load pending owner: %v", err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM files_refs WHERE file_id = ?`, fileID).Scan(&refs); err != nil {
		t.Fatalf("count refs: %v", err)
	}
	if !pendingOwner.Valid || pendingOwner.Int64 != noteID || refs != 0 {
		t.Fatalf("partial state owner = %+v, refs = %d; want pending owner and no refs", pendingOwner, refs)
	}

	if _, err := s.db.Exec(`DROP TRIGGER integrity_fail_inline_ref`); err != nil {
		t.Fatalf("drop ref failure trigger: %v", err)
	}
	// The placeholder is already gone, so this retry must take the partial
	// body-write recovery path rather than expecting to rewrite the body again.
	response := callFinish(t, s, noteID, uploadID)
	if response.Code != http.StatusCreated {
		t.Fatalf("finish retry = %d, want 201: %s", response.Code, response.Body.String())
	}
	var fileCount, revisionCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM files`).Scan(&fileCount); err != nil {
		t.Fatalf("count files: %v", err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM updates WHERE note_id = ?`, noteID).Scan(&revisionCount); err != nil {
		t.Fatalf("count revisions: %v", err)
	}
	if fileCount != 1 || revisionCount != 2 {
		t.Fatalf("files = %d, revisions = %d; want one file and no duplicate body rewrite", fileCount, revisionCount)
	}
	if err := s.db.QueryRow(`SELECT pending_inline_note_id FROM files WHERE id = ?`, fileID).Scan(&pendingOwner); err != nil {
		t.Fatalf("load recovered owner: %v", err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM files_refs WHERE note_id = ? AND file_id = ? AND ref_kind = 'inline'`, noteID, fileID).Scan(&refs); err != nil {
		t.Fatalf("count recovered refs: %v", err)
	}
	if pendingOwner.Valid || refs != 1 {
		t.Fatalf("recovered owner valid = %v, refs = %d; want cleared owner and one ref", pendingOwner.Valid, refs)
	}
}

func TestFinalizeRejectsAssembledSizeMismatch(t *testing.T) {
	cases := map[string]struct {
		declaredDelta int
	}{
		// Declaring fewer bytes than were assembled must fail closed rather
		// than persisting an upload larger than the client declaration.
		"assembled larger than declared": {declaredDelta: -1},
		// Declaring more bytes must also fail rather than silently accepting a
		// truncated upload when no whole-file hash was supplied.
		"assembled smaller than declared": {declaredDelta: 1},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s, noteID, uploadID, content := newChunkedIntegrityFixture(t)
			if _, err := s.db.Exec(`UPDATE upload_sessions SET total_size = ? WHERE upload_id = ?`,
				int64(len(content))+int64(tc.declaredDelta), uploadID); err != nil {
				t.Fatalf("change declared size: %v", err)
			}
			_, _, err := s.finalizeChunkedUploadSession(noteID, uploadID)
			if !errors.Is(err, errChunkedAssembledSizeMismatch) {
				t.Fatalf("error = %v, want errChunkedAssembledSizeMismatch", err)
			}
			var fileCount int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM files`).Scan(&fileCount); err != nil {
				t.Fatalf("count files: %v", err)
			}
			if fileCount != 0 {
				t.Fatalf("size mismatch persisted %d files, want zero", fileCount)
			}
		})
	}
}
