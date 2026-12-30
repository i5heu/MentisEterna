package server

import (
	"context"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/internal/jobs"
)

func TestNoteOutboxJobIntentRollsBackWithNoteTransaction(t *testing.T) {
	s := newTestServer(t)
	dispatcher := newNoteOutboxDispatcher(s.db.DB, s.jobManager, s.liveHub)
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	recorded, err := dispatcher.recordJobTx(context.Background(), tx, 42, "_system", "vss_index", []byte(`{"note_id":42}`))
	if err != nil || !recorded {
		t.Fatalf("record job intent = %v, %v", recorded, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	assertNoteOutboxCount(t, s, 0)
}

func TestNoteOutboxDispatchesCrashLeftJobExactlyOnce(t *testing.T) {
	s := newTestServer(t)
	dispatcher := newNoteOutboxDispatcher(s.db.DB, s.jobManager, s.liveHub)
	if err := s.jobManager.RegisterAdHoc("_system", []jobs.CronJob{{Name: "vss_index", Task: func(context.Context, *jobs.RunContext) (string, error) { return "ok", nil }}}); err != nil {
		t.Fatalf("register job: %v", err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := dispatcher.recordJobTx(context.Background(), tx, 42, "_system", "vss_index", []byte(`{"note_id":42}`)); err != nil {
		t.Fatalf("record job intent: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit intent: %v", err)
	}
	assertNoteOutboxCount(t, s, 1)
	assertNoteOutboxJobRuns(t, s, "vss_index", 0)

	// The first drain represents restart recovery: no request-path dispatcher
	// ran before the simulated crash.
	if err := dispatcher.drain(context.Background()); err != nil {
		t.Fatalf("recovery drain: %v", err)
	}
	assertNoteOutboxCount(t, s, 0)
	assertNoteOutboxJobRuns(t, s, "vss_index", 1)
	if err := dispatcher.drain(context.Background()); err != nil {
		t.Fatalf("second drain: %v", err)
	}
	assertNoteOutboxJobRuns(t, s, "vss_index", 1)
}

func TestNoteOutboxPublishesLiveIntentAfterCommit(t *testing.T) {
	s := newTestServer(t)
	dispatcher := newNoteOutboxDispatcher(s.db.DB, s.jobManager, s.liveHub)
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	recorded, err := dispatcher.recordLiveTx(context.Background(), tx, 42, "updated", 42, 7, 42)
	if err != nil || !recorded {
		t.Fatalf("record live intent = %v, %v", recorded, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if got := s.liveHub.currentSeq(); got != 0 {
		t.Fatalf("live seq before dispatch = %d, want 0", got)
	}
	if err := dispatcher.drain(context.Background()); err != nil {
		t.Fatalf("drain: %v", err)
	}
	if got := s.liveHub.currentSeq(); got != 1 {
		t.Fatalf("live seq after dispatch = %d, want 1", got)
	}
	s.liveHub.logMu.Lock()
	event := s.liveHub.logRing[len(s.liveHub.logRing)-1].msg
	s.liveHub.logMu.Unlock()
	if event.Reason != "updated" || len(event.NoteIDs) != 2 || event.NoteIDs[0] != 42 || event.NoteIDs[1] != 7 {
		t.Fatalf("live event = %#v", event)
	}
	assertNoteOutboxCount(t, s, 0)
}

func TestNoteOutboxRetainsTransientFailureAndRetries(t *testing.T) {
	s := newTestServer(t)
	dispatcher := newNoteOutboxDispatcher(s.db.DB, s.jobManager, s.liveHub)
	if err := s.jobManager.RegisterAdHoc("_system", []jobs.CronJob{{Name: "vss_index", Task: func(context.Context, *jobs.RunContext) (string, error) { return "ok", nil }}}); err != nil {
		t.Fatalf("register job: %v", err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := dispatcher.recordJobTx(context.Background(), tx, 42, "_system", "vss_index", []byte(`{"note_id":42}`)); err != nil {
		t.Fatalf("record job intent: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER reject_outbox_job BEFORE INSERT ON job_runs BEGIN SELECT RAISE(FAIL, 'injected insert failure'); END`); err != nil {
		t.Fatalf("create failure trigger: %v", err)
	}
	if err := dispatcher.drain(context.Background()); err == nil {
		t.Fatal("expected injected dispatch failure")
	}
	assertNoteOutboxCount(t, s, 1)
	assertNoteOutboxJobRuns(t, s, "vss_index", 0)
	var attempts int
	if err := s.db.QueryRow(`SELECT attempts FROM note_outbox`).Scan(&attempts); err != nil {
		t.Fatalf("load attempts: %v", err)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}

	if _, err := s.db.Exec(`DROP TRIGGER reject_outbox_job`); err != nil {
		t.Fatalf("drop failure trigger: %v", err)
	}
	if _, err := s.db.Exec(`UPDATE note_outbox SET next_attempt_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')`); err != nil {
		t.Fatalf("make intent due: %v", err)
	}
	if err := dispatcher.drain(context.Background()); err != nil {
		t.Fatalf("retry drain: %v", err)
	}
	assertNoteOutboxCount(t, s, 0)
	assertNoteOutboxJobRuns(t, s, "vss_index", 1)
}

func TestNoteOutboxDiscardsMissingDefinitionWithoutLosingNote(t *testing.T) {
	s := newTestServer(t)
	dispatcher := newNoteOutboxDispatcher(s.db.DB, s.jobManager, s.liveHub)
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := dispatcher.recordJobTx(context.Background(), tx, 42, "_system", "not_registered", []byte(`{}`)); err != nil {
		t.Fatalf("record job intent: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if err := dispatcher.drain(context.Background()); err != nil {
		t.Fatalf("missing definition should be log-only, got %v", err)
	}
	assertNoteOutboxCount(t, s, 0)
	assertNoteOutboxJobRuns(t, s, "not_registered", 0)
}

func assertNoteOutboxCount(t *testing.T, s *Server, want int) {
	t.Helper()
	var got int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM note_outbox`).Scan(&got); err != nil {
		t.Fatalf("count outbox rows: %v", err)
	}
	if got != want {
		t.Fatalf("outbox rows = %d, want %d", got, want)
	}
}

func assertNoteOutboxJobRuns(t *testing.T, s *Server, name string, want int) {
	t.Helper()
	var got int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM job_runs jr JOIN job_definitions jd ON jd.id = jr.job_id WHERE jd.name = ?`, name).Scan(&got); err != nil {
		t.Fatalf("count %s runs: %v", name, err)
	}
	if got != want {
		t.Fatalf("%s runs = %d, want %d", name, got, want)
	}
}

// TestNoteOutboxRearmsIntentOnDuplicateRun pins M-23: when the job enqueue
// dedupes against an identical active run, the intent must be RE-ARMED, not
// deleted — otherwise a save landing while a run is in flight loses its
// re-index/re-tag intent forever and the search index stays stale.
func TestNoteOutboxRearmsIntentOnDuplicateRun(t *testing.T) {
	s := newTestServer(t)
	dispatcher := newNoteOutboxDispatcher(s.db.DB, s.jobManager, s.liveHub)
	if err := s.jobManager.RegisterAdHoc("_system", []jobs.CronJob{{Name: "vss_index", Task: func(context.Context, *jobs.RunContext) (string, error) { return "ok", nil }}}); err != nil {
		t.Fatalf("register job: %v", err)
	}
	payload := []byte(`{"note_id":42}`)

	// The in-flight run from the previous save (no workers run in tests, so
	// the planned row stays active).
	if _, err := s.jobManager.Enqueue("_system", "vss_index", payload); err != nil {
		t.Fatalf("enqueue in-flight run: %v", err)
	}
	assertNoteOutboxJobRuns(t, s, "vss_index", 1)

	// The re-save intent with the identical payload.
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := dispatcher.recordJobTx(context.Background(), tx, 42, "_system", "vss_index", payload); err != nil {
		t.Fatalf("record job intent: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit intent: %v", err)
	}

	// The drain dedupes against the active run: the intent must be re-armed,
	// not deleted, and no second run may be created.
	if err := dispatcher.drain(context.Background()); err != nil {
		t.Fatalf("drain: %v", err)
	}
	assertNoteOutboxCount(t, s, 1)
	assertNoteOutboxJobRuns(t, s, "vss_index", 1)
	var nextAttempt string
	if err := s.db.QueryRow(`SELECT next_attempt_at FROM note_outbox`).Scan(&nextAttempt); err != nil {
		t.Fatalf("load re-armed intent: %v", err)
	}
	if nextAttempt <= time.Now().UTC().Format("2006-01-02T15:04:05.000Z") {
		t.Fatalf("re-armed next_attempt_at = %q, want a future timestamp", nextAttempt)
	}

	// Once the active run reaches a terminal state, the re-armed intent
	// enqueues a fresh run and retires.
	if _, err := s.db.Exec(`UPDATE job_runs SET status = 'done' WHERE status = 'planned'`); err != nil {
		t.Fatalf("complete in-flight run: %v", err)
	}
	if _, err := s.db.Exec(`UPDATE note_outbox SET next_attempt_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')`); err != nil {
		t.Fatalf("due the intent: %v", err)
	}
	if err := dispatcher.drain(context.Background()); err != nil {
		t.Fatalf("second drain: %v", err)
	}
	assertNoteOutboxCount(t, s, 0)
	assertNoteOutboxJobRuns(t, s, "vss_index", 2)
}
