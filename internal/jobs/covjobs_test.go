package jobs

// Coverage top-up tests for internal/jobs. The existing suite is broad; these
// target the remaining deterministic error/edge branches in unclaimOnShutdown
// and finishRun via fault injection (schema-less or closed DB, dropped stats
// table) and status-based guards. Reuses the existing openTestDB /
// newTestManager / brokenDB / seedRunningRun helpers; new helpers carry the
// covjobs prefix.

import (
	"database/sql"
	"testing"
)

// covjobsRunStatus returns the current status of one run row.
func covjobsRunStatus(t *testing.T, d *sql.DB, runID int64) string {
	t.Helper()
	var status string
	if err := d.QueryRow(`SELECT status FROM job_runs WHERE id = ?`, runID).Scan(&status); err != nil {
		t.Fatalf("read run %d status: %v", runID, err)
	}
	return status
}

// TestCovjobsUnclaimOnShutdownExecError covers the branch where the guarded
// unclaim UPDATE itself fails (here: no job_runs table). Failure mode
// prevented: a shutdown-time unclaim error must be logged and swallowed (the
// next startup's zombie recovery resets the row) rather than panic the worker.
func TestCovjobsUnclaimOnShutdownExecError(t *testing.T) {
	m := newTestManager(t, brokenDB(t)) // valid connection, no schema
	// Must not panic; the error is logged and the row left for zombie recovery.
	m.unclaimOnShutdown(dqClaim{runID: 1})
}

// TestCovjobsUnclaimOnShutdownAlreadyFinalized covers the branch where the
// guarded UPDATE matches zero rows because a concurrent cancel/timeout already
// finalized the run. Failure mode prevented: the exactly-once guard must leave
// a terminal row untouched instead of resurrecting it to planned.
func TestCovjobsUnclaimOnShutdownAlreadyFinalized(t *testing.T) {
	d := openTestDB(t)
	m := newTestManager(t, d)
	_, runID := seedRunningRun(t, m, StatusDone) // already terminal

	m.unclaimOnShutdown(dqClaim{runID: runID})

	if got := covjobsRunStatus(t, d, runID); got != StatusDone {
		t.Errorf("status = %q, want %q (terminal row must not be unclaimed)", got, StatusDone)
	}
}

// TestCovjobsUnclaimOnShutdownSuccess pins the happy path: a run claimed by a
// straddled dequeue is returned to the planned queue on shutdown. Failure mode
// prevented: queued work must survive a restart instead of being stranded in
// "running" forever.
func TestCovjobsUnclaimOnShutdownSuccess(t *testing.T) {
	d := openTestDB(t)
	m := newTestManager(t, d)
	_, runID := seedRunningRun(t, m, StatusRunning)

	m.unclaimOnShutdown(dqClaim{runID: runID})

	if got := covjobsRunStatus(t, d, runID); got != StatusPlanned {
		t.Errorf("status = %q, want %q (run returned to the planned queue)", got, StatusPlanned)
	}
}

// TestCovjobsFinishRunBeginError covers the branch where the terminal-transition
// transaction cannot begin (closed DB). Failure mode prevented: a lost DB must
// report failure (return false) so the caller does not assume the run finalized.
func TestCovjobsFinishRunBeginError(t *testing.T) {
	d := openTestDB(t)
	if err := d.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	m := newTestManager(t, d)
	if won := m.finishRun(1, 1, jobDefMeta{}, StatusDone, "r", "", 5); won {
		t.Error("finishRun on a closed DB must return false")
	}
}

// TestCovjobsFinishRunStatsBumpError covers the branch where the run UPDATE
// succeeds but folding into the stats ledger fails (here: stats table dropped).
// Failure mode prevented: a stats-ledger failure must be logged and must NOT
// roll back the run's terminal transition — the run still finalizes exactly once.
func TestCovjobsFinishRunStatsBumpError(t *testing.T) {
	d := openTestDB(t)
	m := newTestManager(t, d)
	defID, runID := seedRunningRun(t, m, StatusRunning)

	// Fault injection: remove the stats ledger so bumpStatsTx fails.
	if _, err := d.Exec(`DROP TABLE job_definition_stats`); err != nil {
		t.Fatalf("drop stats table: %v", err)
	}

	// The terminal transition must still win (return true) despite the ledger error.
	if won := m.finishRun(runID, defID, jobDefMeta{}, StatusDone, "ok", "", 12); !won {
		t.Error("finishRun must return true even when the stats bump fails")
	}
	if got := covjobsRunStatus(t, d, runID); got != StatusDone {
		t.Errorf("status = %q, want %q (run still finalized)", got, StatusDone)
	}
}

// TestCovjobsFinishRunAlreadyFinalized pins the exactly-once guard: finishing an
// already-terminal run is a no-op returning false. Failure mode prevented: a
// double-finalize would double-count the stats ledger.
func TestCovjobsFinishRunAlreadyFinalized(t *testing.T) {
	d := openTestDB(t)
	m := newTestManager(t, d)
	defID, runID := seedRunningRun(t, m, StatusDone) // already terminal

	if won := m.finishRun(runID, defID, jobDefMeta{}, StatusErrored, "", "late", 3); won {
		t.Error("finishRun on an already-finalized run must return false (no-op)")
	}
	if got := covjobsRunStatus(t, d, runID); got != StatusDone {
		t.Errorf("status = %q, want %q (terminal row unchanged)", got, StatusDone)
	}
}
