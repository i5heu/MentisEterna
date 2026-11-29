package media

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/internal/jobs"
)

// TestRepairSweepTaskReschedulesFailedReplicas pins two sweep invariants:
//   - a repair that fails gets its next_retry_at pushed into the future
//     (with growing backoff), so permanently-failing rows cannot starve
//     the LIMIT 10 selection;
//   - the repair runs with the DB cursor already closed.
func TestRepairSweepTaskReschedulesFailedReplicas(t *testing.T) {
	svc, store := newTestService(t)
	ctx := context.Background()

	res, err := svc.DB.Exec(`INSERT INTO notes (title) VALUES ('sweep note')`)
	if err != nil {
		t.Fatal(err)
	}
	noteID, _ := res.LastInsertId()

	rec, _, err := svc.CreateAttachment(ctx, noteID, "f.bin", "application/octet-stream", strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}

	// Mark the replica as failed and due, then make every Put fail.
	if _, err := svc.DB.Exec(`
		UPDATE file_s3 SET state = 'upload_failed', next_retry_at = NULL, retry_count = 0
		WHERE file_id = ?`, rec.ID); err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	for id := range store.failPut {
		delete(store.failPut, id)
	}
	store.failPut["primary"] = true
	store.failPut["secondary"] = true
	store.mu.Unlock()

	// Drop the cache so the repair must reach S3 (and fail there).
	_ = svc.Cache.Delete(rec.ID, rec.CiphertextSHA256)

	if _, err := svc.RepairSweepTask(ctx, &jobs.RunContext{DB: svc.DB.DB}); err != nil {
		t.Fatalf("RepairSweepTask: %v", err)
	}

	var lastError string
	var retryCount int
	// next_retry_at is a DATETIME column: the SQLite driver delivers it
	// as a time.Time. Scanning it into a string round-trips through
	// RFC3339Nano, which trims trailing-zero milliseconds (".860Z" →
	// ".86Z") and made a strict layout parse flake on ~1 run in 10.
	var nextRetry time.Time
	if err := svc.DB.QueryRow(`
		SELECT next_retry_at, last_error, retry_count FROM file_s3
		WHERE file_id = ? AND endpoint_id = 'primary'`, rec.ID,
	).Scan(&nextRetry, &lastError, &retryCount); err != nil {
		t.Fatalf("read repair state: %v", err)
	}
	if retryCount != 1 {
		t.Errorf("retry_count = %d, want 1 after one failed sweep", retryCount)
	}
	if lastError == "" {
		t.Error("last_error not recorded for failed repair")
	}
	// First failure backs off ~1 minute into the future — the row must
	// no longer be immediately due (that is the starvation bug).
	if wait := time.Until(nextRetry); wait < 30*time.Second {
		t.Errorf("next_retry_at is only %s away: failed repair was not rescheduled", wait)
	}

	// The exponential schedule grows with attempts.
	if got := repairBackoff(0); got != time.Minute {
		t.Errorf("repairBackoff(0) = %s, want 1m", got)
	}
	if got := repairBackoff(3); got != 8*time.Minute {
		t.Errorf("repairBackoff(3) = %s, want 8m", got)
	}
	if got := repairBackoff(20); got != 24*time.Hour {
		t.Errorf("repairBackoff(20) = %s, want 24h cap", got)
	}
}

// TestRepairSweepTaskRepairsDueReplica verifies the happy path still works:
// a due failed replica gets repaired and its next_retry_at cleared.
func TestRepairSweepTaskRepairsDueReplica(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	res, err := svc.DB.Exec(`INSERT INTO notes (title) VALUES ('sweep note ok')`)
	if err != nil {
		t.Fatal(err)
	}
	noteID, _ := res.LastInsertId()

	rec, _, err := svc.CreateAttachment(ctx, noteID, "ok.bin", "application/octet-transparent", strings.NewReader("healthy"))
	if err != nil {
		t.Fatal(err)
	}

	// Simulate a previously failed replica that is due for retry.
	if _, err := svc.DB.Exec(`
		UPDATE file_s3 SET state = 'upload_failed', next_retry_at = NULL, retry_count = 2
		WHERE file_id = ? AND endpoint_id = 'primary'`, rec.ID); err != nil {
		t.Fatal(err)
	}

	out, err := svc.RepairSweepTask(ctx, &jobs.RunContext{DB: svc.DB.DB})
	if err != nil {
		t.Fatalf("RepairSweepTask: %v", err)
	}
	if !strings.Contains(out, "Repaired") {
		t.Errorf("expected repair result, got %q", out)
	}

	var state, nextRetry string
	if err := svc.DB.QueryRow(`
		SELECT state, COALESCE(next_retry_at, '') FROM file_s3
		WHERE file_id = ? AND endpoint_id = 'primary'`, rec.ID,
	).Scan(&state, &nextRetry); err != nil {
		t.Fatal(err)
	}
	if state != string(ReplicaStateUploaded) {
		t.Errorf("state = %s, want uploaded", state)
	}
	if nextRetry != "" {
		t.Errorf("next_retry_at = %q after successful repair, want cleared", nextRetry)
	}
}
