package server

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/internal/jobs"
)

func TestNoteOutboxDeadLettersAtRetryCapAndAllowsManualRetry(t *testing.T) {
	s := newTestServer(t)
	dispatcher := newNoteOutboxDispatcher(s.db.DB, s.jobManager, s.liveHub)
	if err := s.jobManager.RegisterAdHoc("_system", []jobs.CronJob{{
		Name: "vss_index",
		Task: func(context.Context, *jobs.RunContext) (string, error) { return "ok", nil },
	}}); err != nil {
		t.Fatalf("register job: %v", err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := dispatcher.recordJobTx(context.Background(), tx, 42, "_system", "vss_index", []byte(`{"note_id":42}`)); err != nil {
		t.Fatalf("record intent: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit intent: %v", err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER integrity_reject_outbox_job BEFORE INSERT ON job_runs
		BEGIN SELECT RAISE(FAIL, 'injected persistent dispatch failure'); END`); err != nil {
		t.Fatalf("create dispatch failure trigger: %v", err)
	}
	if _, err := s.db.Exec(`UPDATE note_outbox SET attempts = ?, next_attempt_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')`,
		noteOutboxMaxAttempts-1); err != nil {
		t.Fatalf("seed retry boundary: %v", err)
	}

	if err := dispatcher.drain(context.Background()); err == nil {
		t.Fatal("persistent dispatch failure must be returned")
	}
	var attempts int
	var nextAttempt time.Time
	var lastError string
	if err := s.db.QueryRow(`SELECT attempts, next_attempt_at, last_error FROM note_outbox`).Scan(&attempts, &nextAttempt, &lastError); err != nil {
		t.Fatalf("load dead letter: %v", err)
	}
	if attempts != noteOutboxMaxAttempts || nextAttempt.Year() != 9999 || lastError == "" {
		t.Fatalf("attempts=%d next=%s last_error=%q; want capped dead letter with cause", attempts, nextAttempt, lastError)
	}

	// Without manual intervention the far-future row is not selected again;
	// the still-failing trigger proves that no hidden retry occurred.
	if err := dispatcher.drain(context.Background()); err != nil {
		t.Fatalf("dead letter was dispatched again: %v", err)
	}
	if err := s.db.QueryRow(`SELECT attempts FROM note_outbox`).Scan(&attempts); err != nil {
		t.Fatalf("reload attempts: %v", err)
	}
	if attempts != noteOutboxMaxAttempts {
		t.Fatalf("attempts after dead-letter drain = %d, want %d", attempts, noteOutboxMaxAttempts)
	}

	// Resetting next_attempt_at is the documented manual recovery path. Once
	// the transient fault clears, the retained intent dispatches exactly once.
	if _, err := s.db.Exec(`DROP TRIGGER integrity_reject_outbox_job`); err != nil {
		t.Fatalf("drop dispatch failure trigger: %v", err)
	}
	if _, err := s.db.Exec(`UPDATE note_outbox SET next_attempt_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')`); err != nil {
		t.Fatalf("manually retry dead letter: %v", err)
	}
	if err := dispatcher.drain(context.Background()); err != nil {
		t.Fatalf("manual retry: %v", err)
	}
	assertNoteOutboxCount(t, s, 0)
	assertNoteOutboxJobRuns(t, s, "vss_index", 1)
}

func TestNoteOutboxCallerCancellationDoesNotConsumeAttempts(t *testing.T) {
	s := newTestServer(t)
	dispatcher := newNoteOutboxDispatcher(s.db.DB, s.jobManager, s.liveHub)
	if err := s.jobManager.RegisterAdHoc("_system", []jobs.CronJob{{
		Name: "vss_index",
		Task: func(context.Context, *jobs.RunContext) (string, error) { return "ok", nil },
	}}); err != nil {
		t.Fatalf("register job: %v", err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := dispatcher.recordJobTx(context.Background(), tx, 42, "_system", "vss_index", []byte(`{"note_id":42}`)); err != nil {
		t.Fatalf("record intent: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit intent: %v", err)
	}

	// Cancel inside dispatch more times than the dead-letter cap. Every run
	// must roll back without incrementing attempts or hiding the due intent.
	for i := 0; i < noteOutboxMaxAttempts+5; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		dispatcher.beforeDispatch = cancel
		err := dispatcher.drain(ctx)
		dispatcher.beforeDispatch = nil
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation %d error = %v, want context.Canceled", i, err)
		}
		var attempts int
		var lastError string
		var due bool
		if err := s.db.QueryRow(`SELECT attempts, last_error,
			next_attempt_at <= strftime('%Y-%m-%dT%H:%M:%fZ','now') FROM note_outbox`).
			Scan(&attempts, &lastError, &due); err != nil {
			t.Fatalf("load intent after cancellation %d: %v", i, err)
		}
		if attempts != 0 || lastError != "" || !due {
			t.Fatalf("cancellation %d produced attempts=%d last_error=%q due=%v; want untouched due intent", i, attempts, lastError, due)
		}
		// Model a later request arriving after any external backoff.
		if _, err := s.db.Exec(`UPDATE note_outbox SET next_attempt_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')`); err != nil {
			t.Fatalf("make intent due for cancellation %d: %v", i, err)
		}
	}

	dispatcher.beforeDispatch = nil
	if err := dispatcher.drain(context.Background()); err != nil {
		t.Fatalf("successful drain after cancellations: %v", err)
	}
	assertNoteOutboxCount(t, s, 0)
	assertNoteOutboxJobRuns(t, s, "vss_index", 1)
}
