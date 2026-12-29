package server

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/i5heu/MentisEterna/internal/jobs"
)

func TestCleanupExpiredUploadSessionsTask(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "chunked-janitor-task")
	expiredID := uuid.NewString()
	covinfraInsertSession(t, s, noteID, expiredID, covinfraSessionOpts{
		expiresAt: time.Now().UTC().Add(-time.Hour).Truncate(time.Second),
	})
	covinfraWriteChunkFile(t, expiredID, 0, []byte("stale"))

	result, err := s.cleanupExpiredUploadSessionsTask(context.Background(), &jobs.RunContext{DB: s.db.DB})
	if err != nil {
		t.Fatalf("cleanup task: %v", err)
	}
	if result != "Cleaned up 1 expired chunked upload session(s)" {
		t.Fatalf("result = %q", result)
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM upload_sessions WHERE upload_id = ?`, expiredID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("expired session row survived the task")
	}
	if _, err := os.Stat(chunksDir(expiredID)); !os.IsNotExist(err) {
		t.Fatalf("expired chunk dir survived: %v", err)
	}

	result, err = s.cleanupExpiredUploadSessionsTask(context.Background(), &jobs.RunContext{DB: s.db.DB})
	if err != nil {
		t.Fatalf("empty cleanup task: %v", err)
	}
	if result != "No expired chunked upload sessions to clean up" {
		t.Fatalf("empty result = %q", result)
	}

	closed, _ := newTestServerWithMedia(t)
	if err := closed.db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := closed.cleanupExpiredUploadSessionsTask(context.Background(), &jobs.RunContext{DB: closed.db.DB}); err == nil {
		t.Fatal("expected task error after database close")
	}
}
