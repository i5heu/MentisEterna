package server

import (
	"context"
	"testing"

	"github.com/i5heu/MentisEterna/internal/jobs"
)

func TestCreateNoteCoreDispatchesOutboxEffectsExactlyOnce(t *testing.T) {
	s := newTestServer(t)
	generator := &stubAutoTagGenerator{title: "Generated"}
	s.titleClient = generator
	s.autoTagger = generator
	if err := s.jobManager.RegisterAdHoc("_system", []jobs.CronJob{
		{Name: "generate_title", Task: func(context.Context, *jobs.RunContext) (string, error) { return "ok", nil }},
		{Name: "generate_auto_tags", Task: func(context.Context, *jobs.RunContext) (string, error) { return "ok", nil }},
	}); err != nil {
		t.Fatalf("register jobs: %v", err)
	}

	n, err := s.createNoteCore(context.Background(), createNoteInput{Body: "body"})
	if err != nil {
		t.Fatalf("create note: %v", err)
	}
	if n.Title != "Untitled" {
		t.Fatalf("title = %q, want Untitled", n.Title)
	}
	assertNoteOutboxCount(t, s, 0)
	assertNoteOutboxJobRuns(t, s, "generate_title", 1)
	assertNoteOutboxJobRuns(t, s, "generate_auto_tags", 1)
	assertNoteEventCount(t, s, 1)

	if err := s.outbox.drain(context.Background()); err != nil {
		t.Fatalf("repeat drain: %v", err)
	}
	assertNoteOutboxJobRuns(t, s, "generate_title", 1)
	assertNoteOutboxJobRuns(t, s, "generate_auto_tags", 1)
	assertNoteEventCount(t, s, 1)
}

func assertNoteEventCount(t *testing.T, s *Server, want int) {
	t.Helper()
	s.liveHub.logMu.Lock()
	defer s.liveHub.logMu.Unlock()
	got := 0
	for _, entry := range s.liveHub.logRing {
		if entry.msg.Type == liveTypeNotesChange {
			got++
		}
	}
	if got != want {
		t.Fatalf("notes.changed events = %d, want %d", got, want)
	}
}

func TestCreateNoteCoreCanceledContextLeavesNoEffects(t *testing.T) {
	s := newTestServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.createNoteCore(ctx, createNoteInput{Title: "cancelled", Body: "body"}); err == nil {
		t.Fatal("expected canceled create to fail")
	}
	var notes int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM notes`).Scan(&notes); err != nil {
		t.Fatalf("count notes: %v", err)
	}
	if notes != 0 {
		t.Fatalf("notes = %d, want 0", notes)
	}
	assertNoteOutboxCount(t, s, 0)
	if got := s.liveHub.currentSeq(); got != 0 {
		t.Fatalf("live seq = %d, want 0", got)
	}
}
