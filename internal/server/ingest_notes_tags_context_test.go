package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/internal/llm"
)

// Focused regressions for the ctx threading in ingest.go (finalizeIngestNote
// → generateTitleForNoteContext) and notes_tags.go (handleAutoTags →
// r.Context()). Each test is differential: with the old background-context
// call the asserted side effect would have happened.

func TestFinalizeIngestNoteCancelMidTitleGeneration(t *testing.T) {
	// Why: pins that finalizeIngestNote threads its ctx into title
	// generation. A run canceled while the model is thinking must not
	// persist the late title; the old code called the background-context
	// wrapper and would have written "Generated Title".
	s, d := newCancellationTestServer(t)
	note := helperCreateNote(t, s, "Original", "body", nil)
	gen := newCancelTestGenerator("Generated Title")
	s.titleClient = gen

	ctx, cancel := context.WithCancel(context.Background())
	errCh := runTaskAsync(func() (string, error) {
		return "", s.finalizeIngestNote(ctx, d.DB, note.ID, "recognized text", "", "")
	})

	<-gen.called // title model is thinking
	cancel()
	close(gen.release)

	select {
	case err := <-errCh:
		// The forced-tag transaction at the end of finalizeIngestNote uses
		// the same ctx, so the cancellation surfaces as the return error.
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("finalizeIngestNote error = %v, want errors.Is(_, context.Canceled)", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("finalizeIngestNote did not return after cancel")
	}
	if got := gen.callCount(); got != 1 {
		t.Errorf("generator calls = %d, want 1", got)
	}
	var title string
	if err := d.QueryRow(`SELECT title FROM notes WHERE id = ?`, note.ID).Scan(&title); err != nil {
		t.Fatalf("load title: %v", err)
	}
	if title != "Original" {
		t.Errorf("stored title = %q, want %q (canceled run must not persist the late title)", title, "Original")
	}
}

func TestHandleAutoTagsCancelMidRequest(t *testing.T) {
	// Why: pins that handleAutoTags passes r.Context() into tag generation.
	// A canceled HTTP request must not persist auto tags; the old code
	// passed context.Background() and would have persisted them and
	// answered 200.
	s, d := newCancellationTestServer(t)
	note := helperCreateNote(t, s, "Tag me", "body", nil)
	tagger := newCancelTestAutoTagger(llm.AutoTagSuggestion{NewTags: []string{"x"}})
	s.autoTagger = tagger

	ctx, cancel := context.WithCancel(context.Background())
	r := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/notes/%d/auto-tags", note.ID), nil).WithContext(ctx)
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.handleAutoTags(w, r)
	}()

	<-tagger.called // suggestion in flight
	cancel()        // client disconnects / request canceled
	close(tagger.release)

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("handleAutoTags did not return after cancel")
	}
	if w.Code == http.StatusOK {
		t.Errorf("canceled request answered 200 and persisted tags")
	}
	var refs int
	if err := d.QueryRow(`SELECT COUNT(*) FROM auto_tags_refs WHERE note_id = ?`, note.ID).Scan(&refs); err != nil {
		t.Fatalf("count auto tag refs: %v", err)
	}
	if refs != 0 {
		t.Errorf("auto tag refs = %d, want 0 (canceled request must not persist tags)", refs)
	}
}

func TestCleanupExpiredUploadSessionsTaskCanceledContextKeepsSessions(t *testing.T) {
	// Why: pins that cleanupExpiredUploadSessionsTask passes the framework
	// ctx into CleanupExpiredUploadSessionsContext. A canceled run must not
	// delete expired sessions; the old code called the background-context
	// wrapper and would have removed the row.
	s, d := newCancellationTestServer(t)
	note := helperCreateNote(t, s, "Upload target", "body", nil)
	if _, err := d.Exec(`INSERT INTO upload_sessions (upload_id, note_id, filename, total_size, chunk_size, total_chunks, expires_at)
		VALUES ('expired-session', ?, 'f.bin', 1, 1, 1, '2000-01-01T00:00:00.000Z')`, note.ID); err != nil {
		t.Fatalf("seed upload session: %v", err)
	}

	_, err := s.cleanupExpiredUploadSessionsTask(alreadyCanceledCtx(), &jobs.RunContext{DB: d.DB})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cleanupExpiredUploadSessionsTask error = %v, want errors.Is(_, context.Canceled)", err)
	}
	var count int
	if err := d.QueryRow(`SELECT COUNT(*) FROM upload_sessions WHERE upload_id = 'expired-session'`).Scan(&count); err != nil {
		t.Fatalf("count upload sessions: %v", err)
	}
	if count != 1 {
		t.Errorf("expired session rows = %d, want 1 (canceled run must not delete sessions)", count)
	}
}
