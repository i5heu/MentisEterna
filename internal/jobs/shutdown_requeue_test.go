package jobs

import (
	"context"
	"testing"
	"time"
)

// A user cancel that lands before/during a graceful shutdown must keep its
// terminal verdict: the worker's shutdown requeue is guarded by the row's
// status and no-ops against the already-cancelled row.
func TestUserCancelSurvivesShutdownRequeue(t *testing.T) {
	d := openTestDB(t)
	m := newTestManager(t, d)

	started := make(chan struct{})
	if err := m.UpsertDefinitions("test", []CronJob{{
		Name: "job",
		Task: func(ctx context.Context, _ *RunContext) (string, error) {
			close(started)
			<-ctx.Done()
			return "", ctx.Err()
		},
	}}); err != nil {
		t.Fatalf("register: %v", err)
	}
	startManager(t, m)

	runID, err := m.Enqueue("test", "job", nil)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	<-started

	// User cancel commits its terminal write first; Stop then cancels
	// the (already-cancelled) task context. The worker's requeue must
	// not resurrect the row.
	if err := m.CancelRun(runID); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	m.Stop()

	if status, _ := fetchRun(t, d, runID); status != StatusCancelled {
		t.Fatalf("user-cancelled run = %q after shutdown, want cancelled", status)
	}
	defID := mustDefinitionID(t, d, "test", "job")
	var runsCancelled int
	if err := d.QueryRow(`SELECT runs_cancelled FROM job_definition_stats WHERE job_id = ?`, defID).Scan(&runsCancelled); err != nil {
		t.Fatalf("stats: %v", err)
	}
	if runsCancelled != 1 {
		t.Fatalf("cancelled ledger count = %d, want exactly 1 (no double transition)", runsCancelled)
	}
}

// The requeue must clear the worker claim so neither the watchdog's
// lost-claim sweep nor the next boot's zombie recovery treats the row as
// wedged — otherwise the run could be finalized errored or crash-counted
// while it is simply waiting for the next process (double-run risk).
func TestShutdownRequeueClearsClaimForWatchdogAndZombie(t *testing.T) {
	d, path := openFileTestDB(t, 2)

	m1 := newTestManager(t, d)
	started := make(chan struct{})
	if err := m1.UpsertDefinitions("test", []CronJob{{
		Name: "job",
		Task: func(ctx context.Context, _ *RunContext) (string, error) {
			close(started)
			<-ctx.Done()
			return "", ctx.Err()
		},
	}}); err != nil {
		t.Fatalf("register: %v", err)
	}
	if err := m1.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	runID, err := m1.Enqueue("test", "job", []byte(`{"oneshot":true}`))
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	<-started
	m1.Stop()
	_ = d.Close()

	// Next process: zombie recovery must leave the requeued row alone
	// (it is planned, not running) — no crash-reset increment, no
	// errored finalization — and the run executes exactly once.
	d2 := openFileTestDBAt(t, path, 2)
	var retryCount int
	var status string
	if err := d2.QueryRow(`SELECT status, retry_count FROM job_runs WHERE id = ?`, runID).Scan(&status, &retryCount); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if status != StatusPlanned || retryCount != 0 {
		t.Fatalf("before restart: status=%q retry_count=%d, want planned/0", status, retryCount)
	}

	ran := 0
	m2 := newTestManager(t, d2)
	if err := m2.UpsertDefinitions("test", []CronJob{{
		Name: "job",
		Task: func(_ context.Context, rt *RunContext) (string, error) {
			ran++
			return "done", nil
		},
	}}); err != nil {
		t.Fatalf("re-register: %v", err)
	}
	startManager(t, m2)
	if !waitUntil(2*time.Second, func() bool { return statusDone(t, d2, runID) }) {
		status, _ := fetchRun(t, d2, runID)
		t.Fatalf("requeued run did not complete after restart, got %q", status)
	}
	if ran != 1 {
		t.Fatalf("task executed %d times, want exactly 1 (no double-run)", ran)
	}
	if err := d2.QueryRow(`SELECT retry_count FROM job_runs WHERE id = ?`, runID).Scan(&retryCount); err != nil {
		t.Fatalf("read retry_count: %v", err)
	}
	if retryCount != 0 {
		t.Fatalf("retry_count = %d after clean restart, want 0 (graceful requeue is not a crash recovery)", retryCount)
	}
}
