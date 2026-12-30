package server

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"
)

func TestAwaitChunkedUploadFinishHonorsCancellation(t *testing.T) {
	s := newTestServerWithMediaForNotes(t)
	noteID, uploadID := seedChunkedRaceFixture(t, s)
	t.Cleanup(func() { _ = os.RemoveAll(chunksDir(uploadID)) })
	if _, err := s.db.Exec(`UPDATE upload_sessions SET status = 'assembling' WHERE upload_id = ?`, uploadID); err != nil {
		t.Fatalf("claim session: %v", err)
	}

	previousPoll, previousTimeout := chunkedFinishAwaitPoll, chunkedFinishAwaitTimeout
	previousHook := awaitChunkedUploadBeforeWait
	chunkedFinishAwaitPoll = time.Hour
	chunkedFinishAwaitTimeout = time.Hour
	enteredWait := make(chan struct{})
	var hookOnce sync.Once
	awaitChunkedUploadBeforeWait = func() {
		hookOnce.Do(func() { close(enteredWait) })
	}
	t.Cleanup(func() {
		chunkedFinishAwaitPoll = previousPoll
		chunkedFinishAwaitTimeout = previousTimeout
		awaitChunkedUploadBeforeWait = previousHook
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		_, err := s.awaitChunkedUploadFinishContext(ctx, noteID, uploadID)
		errCh <- err
	}()

	// The hook proves the first session load reached the wait. Cancellation,
	// rather than a sleep or polling interval, must release the goroutine.
	select {
	case <-enteredWait:
	case <-time.After(5 * time.Second):
		t.Fatal("await did not reach its wait select")
	}
	cancel()
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("await remained blocked after request cancellation")
	}
}
