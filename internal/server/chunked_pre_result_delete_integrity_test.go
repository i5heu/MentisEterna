package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/internal/media"
)

// blockingReplicaStore pauses the first replica Put after the media file/ref
// transaction has committed, which is the pre-finish_result deletion window.
type blockingReplicaStore struct {
	media.ReplicaStore
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (s *blockingReplicaStore) Put(ctx context.Context, ep media.EndpointConfig, key string, src io.Reader, size int64) (string, error) {
	s.once.Do(func() { close(s.entered) })
	select {
	case <-s.release:
		return s.ReplicaStore.Put(ctx, ep, key, src, size)
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

type failingReplicaStore struct {
	media.ReplicaStore
}

func (s failingReplicaStore) Put(context.Context, media.EndpointConfig, string, io.Reader, int64) (string, error) {
	return "", errors.New("injected replica put failure")
}

func TestDeleteDuringPreResultReplicaUploadStaysCancelled(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "pre-result delete")
	content := []byte("hello world")
	uploadID := "pre-result-delete"
	covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{
		filename: "attachment.bin", totalSize: int64(len(content)), chunkSize: int64(len(content)),
		totalChunks: 1, chunksDone: "[0]", inline: false,
	})
	covinfraWriteChunkFile(t, uploadID, 0, content)

	store := &blockingReplicaStore{
		ReplicaStore: s.mediaService.Store,
		entered:      make(chan struct{}),
		release:      make(chan struct{}),
	}
	s.mediaService.Store = store
	t.Cleanup(func() {
		select {
		case <-store.release:
		default:
			close(store.release)
		}
	})

	type finalizeResult struct {
		resp map[string]interface{}
		file *NoteFile
		err  error
	}
	resultCh := make(chan finalizeResult, 1)
	go func() {
		resp, file, err := s.finalizeChunkedUploadSessionContext(context.Background(), noteID, uploadID)
		resultCh <- finalizeResult{resp: resp, file: file, err: err}
	}()

	select {
	case <-store.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("finalizer did not reach the blocking replica Put")
	}
	var fileID int64
	var finishResult sql.NullString
	var linkedFileID sql.NullInt64
	var status string
	if err := s.db.QueryRow(`SELECT id FROM files`).Scan(&fileID); err != nil {
		t.Fatalf("load committed file: %v", err)
	}
	if err := s.db.QueryRow(`SELECT status, finish_result, file_id FROM upload_sessions WHERE upload_id = ?`, uploadID).
		Scan(&status, &finishResult, &linkedFileID); err != nil {
		t.Fatalf("load pre-result session: %v", err)
	}
	if status != "processing" || finishResult.Valid {
		t.Fatalf("fixture is not in the pre-result window: status=%q finish_result=%v", status, finishResult)
	}
	if !linkedFileID.Valid || linkedFileID.Int64 != fileID {
		t.Fatalf("session file link = %v, want %d", linkedFileID, fileID)
	}

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/notes/%d/files/%d", noteID, fileID), nil)
	s.deleteAttachment(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("delete during replica upload = %d: %s", w.Code, w.Body.String())
	}
	close(store.release)

	var result finalizeResult
	select {
	case result = <-resultCh:
	case <-time.After(5 * time.Second):
		t.Fatal("finalizer did not finish after replica release")
	}
	if !errors.Is(result.err, errChunkedUploadCancelled) {
		t.Errorf("finalize error = %v, want errChunkedUploadCancelled (response=%+v file=%+v)", result.err, result.resp, result.file)
	}
	if got := covinfraSessionStatus(t, s, uploadID); got != uploadStatusCancelled {
		t.Errorf("session status = %q, want cancelled", got)
	}
	var deletedAt sql.NullString
	if err := s.db.QueryRow(`SELECT deleted_at FROM files WHERE id = ?`, fileID).Scan(&deletedAt); err != nil {
		t.Fatalf("load deleted file: %v", err)
	}
	if !deletedAt.Valid {
		t.Error("deleted file was resurrected by finalization")
	}
	var refs int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM files_refs WHERE file_id = ?`, fileID).Scan(&refs); err != nil {
		t.Fatalf("count refs: %v", err)
	}
	if refs != 0 {
		t.Errorf("deleted file has %d refs, want zero", refs)
	}
}

func TestLegacyPreResultDeleteCannotPersistDone(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "legacy pre-result delete")
	rec, _, err := s.mediaService.CreateAttachment(context.Background(), noteID, "legacy.bin", "application/octet-stream", strings.NewReader("legacy"))
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	uploadID := "legacy-pre-result-delete"
	covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{status: "processing", inline: false})
	if err := s.mediaService.RemoveAttachment(context.Background(), noteID, rec.ID); err != nil {
		t.Fatalf("RemoveAttachment: %v", err)
	}
	if got := covinfraSessionStatus(t, s, uploadID); got != "processing" {
		t.Fatalf("legacy fixture status = %q, want processing before late write", got)
	}

	err = s.persistChunkedFinishResult(uploadID, "done", map[string]interface{}{
		"file": &NoteFile{ID: rec.ID, URL: fmt.Sprintf("/file/%d/%d", noteID, rec.ID)},
	})
	if !errors.Is(err, errChunkedUploadCancelled) {
		t.Fatalf("late legacy result error = %v, want errChunkedUploadCancelled", err)
	}
	if got := covinfraSessionStatus(t, s, uploadID); got != uploadStatusCancelled {
		t.Errorf("legacy session status = %q, want cancelled", got)
	}
}

func TestRestartResumesLinkedPreResultFileWithoutDuplicate(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "linked restart")
	content := []byte("original file")
	uploadID := "linked-restart"
	covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{
		filename: "original.bin", totalSize: int64(len(content)), chunkSize: int64(len(content)),
		totalChunks: 1, chunksDone: "[0]", status: "processing", inline: false,
	})
	covinfraWriteChunkFile(t, uploadID, 0, content)

	// Return from the real media method at the exact crash boundary: file/ref
	// and file_id are durable, but the server has not written finish_result.
	rec, _, err := s.mediaService.CreateAttachmentForUpload(context.Background(), uploadID, noteID, "original.bin", "application/octet-stream", strings.NewReader("original file"))
	if err != nil {
		t.Fatalf("CreateAttachmentForUpload: %v", err)
	}
	row, err := s.loadUploadSession(uploadID, noteID)
	if err != nil {
		t.Fatalf("load linked row: %v", err)
	}
	if row.FileID == nil || *row.FileID != rec.ID || row.FinishResult != nil {
		t.Fatalf("fixture is not linked pre-result: file_id=%v finish_result=%v", row.FileID, row.FinishResult)
	}

	if err := s.failInterruptedUploadFinalizations(); err != nil {
		t.Fatalf("failInterruptedUploadFinalizations: %v", err)
	}
	row, err = s.loadUploadSession(uploadID, noteID)
	if err != nil {
		t.Fatalf("load recovered row: %v", err)
	}
	if row.Status != uploadStatusFinishFailed || !uploadSessionHasFileResult(row) || uploadSessionFileID(row) != rec.ID {
		t.Fatalf("recovered row = status %q file ID %d, want finish_failed for %d", row.Status, uploadSessionFileID(row), rec.ID)
	}

	// Also cover the legacy state where an older recovery pass left the linked
	// row uploading. Retry must still consume the reconstructed result.
	if _, err := s.db.Exec(`UPDATE upload_sessions SET status = 'uploading' WHERE upload_id = ?`, uploadID); err != nil {
		t.Fatalf("make linked row uploading: %v", err)
	}

	// A second create for the same session must roll back its file/ref rather
	// than overwrite the established identity.
	if _, _, err := s.mediaService.CreateAttachmentForUpload(context.Background(), uploadID, noteID, "duplicate.bin", "application/octet-stream", strings.NewReader("duplicate")); err == nil {
		t.Fatal("duplicate CreateAttachmentForUpload succeeded")
	}
	assertSingleFile := func(stage string) {
		t.Helper()
		var files, refs int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM files`).Scan(&files); err != nil {
			t.Fatalf("count files %s: %v", stage, err)
		}
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM files_refs`).Scan(&refs); err != nil {
			t.Fatalf("count refs %s: %v", stage, err)
		}
		if files != 1 || refs != 1 {
			t.Fatalf("%s: files=%d refs=%d, want one of each", stage, files, refs)
		}
	}
	assertSingleFile("after duplicate attempt")

	resp, file, err := s.finalizeChunkedUploadSessionContext(context.Background(), noteID, uploadID)
	if err != nil {
		t.Fatalf("retry after restart: %v (response=%+v)", err, resp)
	}
	if file == nil || file.ID != rec.ID {
		t.Fatalf("retry file = %+v, want original %d", file, rec.ID)
	}
	assertSingleFile("after retry")
}

func seedUnreplicatedLinkedUpload(t *testing.T, withAssembled, inline bool) (*Server, int64, string, media.FileRecord, []byte) {
	t.Helper()
	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "unreplicated linked upload")
	content := []byte("the only remaining plaintext copy")
	uploadID := "unreplicated-" + strings.ReplaceAll(t.Name(), "/", "-")
	var placeholderToken *string
	if inline {
		token := "token-" + uploadID
		placeholderToken = &token
		if _, err := s.db.Exec(`INSERT INTO updates (note_id, body) VALUES (?, ?)`, noteID, "before ![pic](__upload__:"+token+") after"); err != nil {
			t.Fatalf("seed inline placeholder: %v", err)
		}
	}
	covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{
		filename: "original.bin", totalSize: int64(len(content)), chunkSize: int64(len(content)),
		totalChunks: 1, chunksDone: "[0]", status: "processing", inline: inline, placeholderToken: placeholderToken,
	})
	covinfraWriteChunkFile(t, uploadID, 0, content)
	create := s.mediaService.CreateAttachmentForUpload
	if inline {
		create = s.mediaService.CreatePendingInlineForUpload
	}
	rec, _, err := create(context.Background(), uploadID, noteID, "original.bin", "application/octet-stream", strings.NewReader(string(content)))
	if err != nil {
		t.Fatalf("create linked file: %v", err)
	}

	// Simulate the process dying before the first replica/cache write became
	// durable: the row/ref/link survive, but no encrypted copy is readable.
	s.mediaService.Store = newFakeMediaStore()
	s.mediaService.Cache = media.Cache{Root: t.TempDir()}
	if _, err := s.db.Exec(`UPDATE file_s3 SET state = 'uploading', etag = NULL, last_success_at = NULL WHERE file_id = ?`, rec.ID); err != nil {
		t.Fatalf("reset replica state: %v", err)
	}
	if withAssembled {
		if err := os.MkdirAll(chunksDir(uploadID), 0700); err != nil {
			t.Fatalf("create chunk dir: %v", err)
		}
		if err := os.WriteFile(chunksDir(uploadID)+"/assembled", content, 0600); err != nil {
			t.Fatalf("write assembled source: %v", err)
		}
	}
	if _, err := s.mediaService.ReadFile(context.Background(), rec.ID, io.Discard); err == nil {
		t.Fatal("fixture unexpectedly has a readable replica or cache copy")
	}
	return s, noteID, uploadID, rec, content
}

func TestRestartResumesUnreplicatedLinkedFileFromAssembled(t *testing.T) {
	s, noteID, uploadID, rec, _ := seedUnreplicatedLinkedUpload(t, true, false)
	if err := s.failInterruptedUploadFinalizations(); err != nil {
		t.Fatalf("failInterruptedUploadFinalizations: %v", err)
	}
	row, err := s.loadUploadSession(uploadID, noteID)
	if err != nil {
		t.Fatalf("load recovered row: %v", err)
	}
	if row.Status != uploadStatusFinishFailed || uploadSessionFileID(row) != rec.ID || !uploadSessionHasFileResult(row) {
		t.Fatalf("recovered row = status %q file %d, want retryable original %d", row.Status, uploadSessionFileID(row), rec.ID)
	}
	if _, err := os.Stat(chunksDir(uploadID) + "/assembled"); err != nil {
		t.Fatalf("recovery removed the source before retry: %v", err)
	}

	_, file, err := s.finalizeChunkedUploadSessionContext(context.Background(), noteID, uploadID)
	if err != nil {
		t.Fatalf("retry resumed upload: %v", err)
	}
	if file == nil || file.ID != rec.ID {
		t.Fatalf("retry file = %+v, want original %d", file, rec.ID)
	}
	if _, err := s.mediaService.ReadFile(context.Background(), rec.ID, io.Discard); err != nil {
		t.Fatalf("resumed file is not readable: %v", err)
	}
	var files, refs int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM files`).Scan(&files); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM files_refs`).Scan(&refs); err != nil {
		t.Fatal(err)
	}
	if files != 1 || refs != 1 {
		t.Fatalf("files=%d refs=%d, want one of each", files, refs)
	}
}

func TestDeferredLinkedRecoveryRetriesThroughFinish(t *testing.T) {
	s, noteID, uploadID, rec, _ := seedUnreplicatedLinkedUpload(t, true, false)
	s.mediaService.Store = failingReplicaStore{ReplicaStore: newFakeMediaStore()}
	if err := s.failInterruptedUploadFinalizations(); err != nil {
		t.Fatalf("deferred recovery returned a fatal error: %v", err)
	}
	row, err := s.loadUploadSession(uploadID, noteID)
	if err != nil {
		t.Fatalf("load deferred row: %v", err)
	}
	if row.Status != "uploading" || row.FileID == nil || *row.FileID != rec.ID || row.FinishResult != nil {
		t.Fatalf("deferred row = %+v, want uploading with original link and no result", row)
	}

	// Restore the backend and use the production finish entry point directly;
	// no test-only status UPDATE is permitted to make this retry reachable.
	s.mediaService.Store = newFakeMediaStore()
	_, file, err := s.finalizeChunkedUploadSessionContext(context.Background(), noteID, uploadID)
	if err != nil {
		t.Fatalf("finish after transient recovery failure: %v", err)
	}
	if file == nil || file.ID != rec.ID {
		t.Fatalf("finish file = %+v, want original %d", file, rec.ID)
	}
	if _, err := s.mediaService.ReadFile(context.Background(), rec.ID, io.Discard); err != nil {
		t.Fatalf("file after deferred retry is unreadable: %v", err)
	}
	var files, refs int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM files`).Scan(&files); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM files_refs`).Scan(&refs); err != nil {
		t.Fatal(err)
	}
	if files != 1 || refs != 1 {
		t.Fatalf("files=%d refs=%d, want one of each", files, refs)
	}
}

func TestDeferredInlineUploadSurvivesPendingCleanupAndRetries(t *testing.T) {
	s, noteID, uploadID, rec, _ := seedUnreplicatedLinkedUpload(t, true, true)
	s.mediaService.Store = failingReplicaStore{ReplicaStore: newFakeMediaStore()}
	if err := s.failInterruptedUploadFinalizations(); err != nil {
		t.Fatalf("deferred inline recovery: %v", err)
	}
	var owner sql.NullInt64
	if err := s.db.QueryRow(`SELECT pending_inline_note_id FROM files WHERE id = ?`, rec.ID).Scan(&owner); err != nil {
		t.Fatalf("load pending owner: %v", err)
	}
	if !owner.Valid || owner.Int64 != noteID {
		t.Fatalf("pending owner = %v, want note %d", owner, noteID)
	}
	old := time.Now().UTC().Add(-2 * time.Hour).Format("2006-01-02T15:04:05.000Z")
	if _, err := s.db.Exec(`UPDATE files SET pending_inline_at = ? WHERE id = ?`, old, rec.ID); err != nil {
		t.Fatalf("age pending inline file: %v", err)
	}
	if _, err := s.mediaService.PendingInlineCleanupTask(context.Background(), &jobs.RunContext{DB: s.db.DB}); err != nil {
		t.Fatalf("PendingInlineCleanupTask: %v", err)
	}
	var deletedAt sql.NullString
	if err := s.db.QueryRow(`SELECT deleted_at FROM files WHERE id = ?`, rec.ID).Scan(&deletedAt); err != nil {
		t.Fatalf("load file after pending cleanup: %v", err)
	}
	if deletedAt.Valid {
		t.Fatal("deferred inline file was reaped despite its durable upload link")
	}

	s.mediaService.Store = newFakeMediaStore()
	_, file, err := s.finalizeChunkedUploadSessionContext(context.Background(), noteID, uploadID)
	if err != nil {
		t.Fatalf("inline finish after deferred recovery: %v", err)
	}
	if file == nil || file.ID != rec.ID {
		t.Fatalf("inline finish file = %+v, want original %d", file, rec.ID)
	}
	if err := s.db.QueryRow(`SELECT pending_inline_note_id FROM files WHERE id = ?`, rec.ID).Scan(&owner); err != nil {
		t.Fatalf("load resolved owner: %v", err)
	}
	var refs int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM files_refs WHERE note_id = ? AND file_id = ? AND ref_kind = 'inline'`, noteID, rec.ID).Scan(&refs); err != nil {
		t.Fatalf("count inline refs: %v", err)
	}
	if owner.Valid || refs != 1 {
		t.Fatalf("resolved owner=%v refs=%d, want cleared owner and one ref", owner, refs)
	}
	if _, err := s.mediaService.ReadFile(context.Background(), rec.ID, io.Discard); err != nil {
		t.Fatalf("resolved inline file is unreadable: %v", err)
	}
}

func TestUnreadableLinkedRecoveryPreservesSessionAndChunks(t *testing.T) {
	s, noteID, uploadID, rec, _ := seedUnreplicatedLinkedUpload(t, false, false)
	if err := s.failInterruptedUploadFinalizations(); err != nil {
		t.Fatalf("deferred recovery returned a fatal error: %v", err)
	}
	row, err := s.loadUploadSession(uploadID, noteID)
	if err != nil {
		t.Fatalf("load deferred row: %v", err)
	}
	if row.Status != "uploading" || row.FinishResult != nil {
		t.Fatalf("deferred row = status %q result %v, want uploading without result", row.Status, row.FinishResult)
	}

	past := time.Now().UTC().Add(-time.Hour).Format("2006-01-02T15:04:05.000Z")
	if _, err := s.db.Exec(`UPDATE upload_sessions SET expires_at = ? WHERE upload_id = ?`, past, uploadID); err != nil {
		t.Fatalf("expire deferred row: %v", err)
	}
	removed, err := s.CleanupExpiredUploadSessionsContext(context.Background())
	if err != nil || removed != 0 {
		t.Fatalf("expired cleanup removed %d rows, err=%v; want zero", removed, err)
	}
	cleaned, err := s.cleanupExpiredUploadSessionContext(context.Background(), uploadID, time.Now().UTC())
	if err != nil || cleaned {
		t.Fatalf("per-row cleanup = %v, %v; want preserved", cleaned, err)
	}

	statusResponse := httptest.NewRecorder()
	statusRequest := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/notes/%d/chunked/%s", noteID, uploadID), nil)
	s.handleChunkedStatus(statusResponse, statusRequest, noteID, uploadID)
	if statusResponse.Code != http.StatusServiceUnavailable || !strings.Contains(statusResponse.Body.String(), `"retryable":true`) {
		t.Fatalf("unreadable status retry = %d: %s, want retryable 503", statusResponse.Code, statusResponse.Body.String())
	}
	if _, err := os.Stat(chunksDir(uploadID) + "/0.chunk"); err != nil {
		t.Fatalf("only remaining plaintext chunk was removed: %v", err)
	}
	row, err = s.loadUploadSession(uploadID, noteID)
	if err != nil {
		t.Fatalf("deferred row was deleted: %v", err)
	}
	if row.Status != "uploading" || row.FileID == nil || *row.FileID != rec.ID || row.FinishResult != nil {
		t.Fatalf("deferred row changed after failed retry: %+v", row)
	}

	// Terminal rows do not receive the nonterminal preservation exemption:
	// once cancelled, the normal expiry path must still collect row and chunks.
	if _, err := s.db.Exec(`UPDATE upload_sessions SET status = 'cancelled' WHERE upload_id = ?`, uploadID); err != nil {
		t.Fatalf("cancel deferred row: %v", err)
	}
	removed, err = s.CleanupExpiredUploadSessionsContext(context.Background())
	if err != nil || removed != 1 {
		t.Fatalf("terminal cleanup removed %d rows, err=%v; want one", removed, err)
	}
	if _, err := os.Stat(chunksDir(uploadID) + "/0.chunk"); !os.IsNotExist(err) {
		t.Fatalf("terminal chunk still exists or stat failed unexpectedly: %v", err)
	}
}
