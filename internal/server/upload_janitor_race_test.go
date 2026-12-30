package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestCleanupPreservesActiveFinalization(t *testing.T) {
	s := newTestServer(t)
	noteID := covinfraCreateNoteDirect(t, s, "cleanup-active")
	active := []string{"assembling", "verifying", "processing"}
	for _, status := range active {
		id := fmt.Sprintf("cleanup-active-%s", status)
		covinfraInsertSession(t, s, noteID, id, covinfraSessionOpts{
			status:    status,
			expiresAt: time.Now().UTC().Add(time.Hour).Truncate(time.Second),
		})
		covinfraWriteChunkFile(t, id, 0, []byte("active"))
	}
	for _, status := range []string{"uploading", "done"} {
		id := fmt.Sprintf("cleanup-expired-%s", status)
		covinfraInsertSession(t, s, noteID, id, covinfraSessionOpts{
			status:    status,
			expiresAt: time.Now().UTC().Add(-time.Hour).Truncate(time.Second),
		})
	}

	removed, err := s.CleanupExpiredUploadSessions()
	if err != nil {
		t.Fatal(err)
	}
	if removed != 2 {
		t.Fatalf("removed = %d, want 2 expired inactive sessions", removed)
	}
	for _, status := range active {
		id := fmt.Sprintf("cleanup-active-%s", status)
		var count int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM upload_sessions WHERE upload_id = ?`, id).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Errorf("active %s session was deleted", status)
		}
	}
}

func TestCleanupRemovesExpiredStaleFinalization(t *testing.T) {
	s := newTestServer(t)
	noteID := covinfraCreateNoteDirect(t, s, "cleanup-stale")
	for _, status := range []string{"assembling", "verifying", "processing"} {
		id := fmt.Sprintf("cleanup-stale-%s", status)
		covinfraInsertSession(t, s, noteID, id, covinfraSessionOpts{
			status:    status,
			expiresAt: time.Now().UTC().Add(-time.Hour).Truncate(time.Second),
		})
		covinfraWriteChunkFile(t, id, 0, []byte("stale"))
	}

	removed, err := s.CleanupExpiredUploadSessions()
	if err != nil {
		t.Fatal(err)
	}
	if removed != 3 {
		t.Fatalf("removed = %d, want 3 expired stale finalizations", removed)
	}
}

func TestCleanupExpiredUploadSessionsContextStopsAfterCancellation(t *testing.T) {
	s := newTestServer(t)
	noteID := covinfraCreateNoteDirect(t, s, "cleanup-context-cancel")
	firstID := "cleanup-context-cancel-a"
	secondID := "cleanup-context-cancel-b"
	for _, uploadID := range []string{firstID, secondID} {
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{
			expiresAt: time.Now().UTC().Add(-time.Hour).Truncate(time.Second),
		})
		covinfraWriteChunkFile(t, uploadID, 0, []byte("stale"))
	}

	// This old directory would be removed if the canceled run incorrectly
	// advanced to orphan sweeping, providing a second deletion sentinel.
	orphanID := "cleanup-context-cancel-orphan"
	orphanDir := chunksDir(orphanID)
	if err := os.MkdirAll(orphanDir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().Add(-uploadSessionTTL - time.Hour)
	if err := os.Chtimes(orphanDir, old, old); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(orphanDir) })

	previousHook := cleanupUploadBeforeLock
	secondReached := make(chan struct{})
	releaseSecond := make(chan struct{})
	var reachedOnce, releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseSecond) }) }
	cleanupUploadBeforeLock = func(uploadID string) {
		if uploadID != secondID {
			return
		}
		reachedOnce.Do(func() { close(secondReached) })
		<-releaseSecond
	}
	t.Cleanup(func() {
		release()
		cleanupUploadBeforeLock = previousHook
	})

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	type cleanupResult struct {
		removed int
		err     error
	}
	done := make(chan cleanupResult, 1)
	go func() {
		removed, err := s.CleanupExpiredUploadSessionsContext(ctx)
		done <- cleanupResult{removed: removed, err: err}
	}()

	// The ordered selection has removed the first session and paused before
	// the second. Cancellation while paused must prevent all further deletes.
	select {
	case <-secondReached:
	case <-time.After(5 * time.Second):
		t.Fatal("cleanup did not reach the second expired session")
	}
	cancel()
	release()
	select {
	case result := <-done:
		if !errors.Is(result.err, context.Canceled) {
			t.Fatalf("cleanup error = %v, want context.Canceled", result.err)
		}
		if result.removed != 1 {
			t.Fatalf("removed = %d, want only the first session", result.removed)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled cleanup did not return")
	}

	assertSessionCount := func(uploadID string, want int) {
		t.Helper()
		var count int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM upload_sessions WHERE upload_id = ?`, uploadID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != want {
			t.Errorf("session %s count = %d, want %d", uploadID, count, want)
		}
	}
	assertSessionCount(firstID, 0)
	assertSessionCount(secondID, 1)
	if _, err := os.Stat(chunksDir(firstID)); !os.IsNotExist(err) {
		t.Fatalf("first chunk directory was not removed before cancellation: %v", err)
	}
	if _, err := os.Stat(chunksDir(secondID)); err != nil {
		t.Fatalf("second chunk directory was deleted after cancellation: %v", err)
	}
	if _, err := os.Stat(orphanDir); err != nil {
		t.Fatalf("orphan sweeping continued after cancellation: %v", err)
	}
}

func TestCleanupWaitsForChunkWriteAndHonorsRenewedExpiry(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "cleanup-chunk-write")
	uploadID := "cleanup-chunk-write"
	covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{
		totalChunks: 2,
		chunkSize:   1 << 20,
		expiresAt:   time.Now().UTC().Add(300 * time.Millisecond),
	})

	pr, pw := io.Pipe()
	req := httptest.NewRequest(http.MethodPost, "/x?index=0", pr)
	req.Header.Set("Content-Type", "multipart/form-data; boundary=x")
	response := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		s.handleChunkedChunk(w, req, noteID, uploadID)
		response <- w
	}()

	// Let the handler pass its expiry check and block in FormValue.
	time.Sleep(600 * time.Millisecond)
	selected := make(chan struct{})
	previousHook := cleanupUploadBeforeLock
	cleanupUploadBeforeLock = func(id string) {
		if id == uploadID {
			close(selected)
		}
	}
	t.Cleanup(func() { cleanupUploadBeforeLock = previousHook })

	cleanupDone := make(chan error, 1)
	go func() {
		_, err := s.CleanupExpiredUploadSessions()
		cleanupDone <- err
	}()
	select {
	case <-selected:
	case <-time.After(5 * time.Second):
		t.Fatal("cleanup did not select the expired session")
	}
	// The sweep has selected the row and is waiting for the handler's read
	// lock. Only now let the request body finish and renew the session.
	go func() {
		_, _ = pw.Write([]byte("--x\r\nContent-Disposition: form-data; name=\"chunk\"; filename=\"c\"\r\nContent-Type: application/octet-stream\r\n\r\nDATA\r\n--x--\r\n"))
		_ = pw.Close()
	}()

	var w *httptest.ResponseRecorder
	select {
	case w = <-response:
	case <-time.After(5 * time.Second):
		t.Fatal("chunk handler did not finish")
	}
	if w.Code != http.StatusOK {
		t.Fatalf("chunk status = %d: %s", w.Code, w.Body.String())
	}
	select {
	case err := <-cleanupDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cleanup did not finish")
	}

	var chunksDone, expiresAt string
	if err := s.db.QueryRow(`SELECT chunks_done, expires_at FROM upload_sessions WHERE upload_id = ?`, uploadID).Scan(&chunksDone, &expiresAt); err != nil {
		t.Fatalf("session was removed after its accepted chunk: %v", err)
	}
	if chunksDone != "[0]" {
		t.Fatalf("chunks_done = %s, want [0]", chunksDone)
	}
	if !parseTime(expiresAt).After(time.Now().UTC()) {
		t.Fatalf("accepted chunk did not renew expiry: %s", expiresAt)
	}
	if _, err := os.Stat(filepath.Join(chunksDir(uploadID), "0.chunk")); err != nil {
		t.Fatalf("accepted chunk file is missing: %v", err)
	}

	// An immediate second sweep must honor the renewed expiry as well.
	if _, err := s.CleanupExpiredUploadSessions(); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM upload_sessions WHERE upload_id = ?`, uploadID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatal("second sweep removed the renewed session")
	}
}

func TestCleanupReturnsDeleteErrorsForRetry(t *testing.T) {
	s := newTestServer(t)
	noteID := covinfraCreateNoteDirect(t, s, "cleanup-retry")
	uploadID := "cleanup-retry"
	covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{
		expiresAt: time.Now().UTC().Add(-time.Hour).Truncate(time.Second),
	})
	covinfraWriteChunkFile(t, uploadID, 0, []byte("stale"))
	if _, err := s.db.Exec(`CREATE TRIGGER fail_upload_delete BEFORE DELETE ON upload_sessions
		BEGIN SELECT RAISE(FAIL, 'blocked delete'); END`); err != nil {
		t.Fatal(err)
	}

	if _, err := s.CleanupExpiredUploadSessions(); err == nil {
		t.Fatal("expected the delete failure to be returned")
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM upload_sessions WHERE upload_id = ?`, uploadID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatal("failed cleanup lost the session row needed for retry")
	}

	if _, err := s.db.Exec(`DROP TRIGGER fail_upload_delete`); err != nil {
		t.Fatal(err)
	}
	removed, err := s.CleanupExpiredUploadSessions()
	if err != nil {
		t.Fatal(err)
	}
	if removed != 1 {
		t.Fatalf("retry removed = %d, want 1", removed)
	}
}

func TestCleanupRemovesOrphanedChunkDirectoryAfterGrace(t *testing.T) {
	s := newTestServer(t)
	uploadID := "cleanup-orphan"
	dir := chunksDir(uploadID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "0.chunk"), []byte("orphan"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	if _, err := s.CleanupExpiredUploadSessions(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("recent directory was removed before the grace period: %v", err)
	}

	old := time.Now().UTC().Add(-uploadSessionTTL - time.Hour)
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CleanupExpiredUploadSessions(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("orphaned directory still exists after the grace period: %v", err)
	}
}

func TestCancelRefusesActiveFinalization(t *testing.T) {
	s := newTestServer(t)
	noteID := covinfraCreateNoteDirect(t, s, "cancel-active")
	uploadID := "cancel-active"
	covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{status: "processing"})
	covinfraWriteChunkFile(t, uploadID, 0, []byte("active"))

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/cancel", nil)
	s.handleChunkedCancel(w, req, noteID, uploadID)
	if w.Code != http.StatusConflict {
		t.Fatalf("cancel status = %d, want 409", w.Code)
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM upload_sessions WHERE upload_id = ?`, uploadID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatal("cancel deleted an active finalization")
	}
}

func TestCancelAllowsExpiredStaleFinalization(t *testing.T) {
	s := newTestServer(t)
	noteID := covinfraCreateNoteDirect(t, s, "cancel-stale")
	uploadID := "cancel-stale"
	covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{
		status:    "processing",
		expiresAt: time.Now().UTC().Add(-time.Hour).Truncate(time.Second),
	})
	covinfraWriteChunkFile(t, uploadID, 0, []byte("stale"))

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/cancel", nil)
	s.handleChunkedCancel(w, req, noteID, uploadID)
	if w.Code != http.StatusOK {
		t.Fatalf("cancel status = %d: %s", w.Code, w.Body.String())
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM upload_sessions WHERE upload_id = ?`, uploadID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("cancel preserved an expired stale finalization")
	}
}

func TestFailInterruptedUploadFinalizations(t *testing.T) {
	s := newTestServer(t)
	noteID := covinfraCreateNoteDirect(t, s, "startup-reset")
	for _, status := range []string{"assembling", "verifying", "processing", "uploading"} {
		covinfraInsertSession(t, s, noteID, "startup-"+status, covinfraSessionOpts{status: status})
	}

	if err := s.failInterruptedUploadFinalizations(); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"assembling", "verifying", "processing", "uploading"} {
		var got string
		if err := s.db.QueryRow(`SELECT status FROM upload_sessions WHERE upload_id = ?`, "startup-"+status).Scan(&got); err != nil {
			t.Fatal(err)
		}
		// Interrupted pre-file work is resumable, not terminally poisoned.
		if got != "uploading" {
			t.Errorf("status %s became %s, want uploading", status, got)
		}
	}
}

func TestUploadHeartbeatRenewsExpiryAndStops(t *testing.T) {
	s := newTestServer(t)
	noteID := covinfraCreateNoteDirect(t, s, "heartbeat")
	uploadID := "heartbeat"
	covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{
		status:    "processing",
		expiresAt: time.Now().UTC().Add(time.Hour).Truncate(time.Second),
	})
	previousInterval := uploadHeartbeatInterval
	uploadHeartbeatInterval = 10 * time.Millisecond
	t.Cleanup(func() { uploadHeartbeatInterval = previousInterval })

	stop := s.startUploadHeartbeat(uploadID)
	stopped := false
	defer func() {
		if !stopped {
			stop()
		}
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		var expiresAt string
		if err := s.db.QueryRow(`SELECT expires_at FROM upload_sessions WHERE upload_id = ?`, uploadID).Scan(&expiresAt); err != nil {
			t.Fatal(err)
		}
		if parseTime(expiresAt).After(time.Now().UTC().Add(2 * time.Hour)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("heartbeat did not renew expiry")
		}
		time.Sleep(5 * time.Millisecond)
	}
	stop()
	stopped = true

	var before string
	if err := s.db.QueryRow(`SELECT expires_at FROM upload_sessions WHERE upload_id = ?`, uploadID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	var after string
	if err := s.db.QueryRow(`SELECT expires_at FROM upload_sessions WHERE upload_id = ?`, uploadID).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("heartbeat continued after stop: %s -> %s", before, after)
	}
}
