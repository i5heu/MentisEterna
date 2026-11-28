package jobs

import (
	"fmt"
	"log"
	"sync"
	"time"
)

// runWatchdog is the safety net while the server runs (zombie recovery
// covers crashes at startup). It ticks at m.watchdogInterval:
//
//   - enforceTimeouts: cancels and finalizes runs that exceeded their
//     definition's timeout, requeueing them per the retry policy;
//   - clearLostClaims: marks running rows that no worker of this
//     manager tracks as errored (manual DB edits, lost claims, bugs);
//   - wakeDueRetries: kicks workers when delayed auto-retries become
//     due, so they start without waiting for the fallback poll.
func (m *Manager) runWatchdog(wg *sync.WaitGroup) {
	defer wg.Done()
	ticker := time.NewTicker(m.watchdogInterval)
	defer ticker.Stop()
	for {
		select {
		case <-m.stop:
			return
		case <-ticker.C:
		}
		m.enforceTimeouts()
		m.clearLostClaims()
		m.wakeDueRetries()
	}
}

// enforceTimeouts cancels running tasks whose definition timeout has
// expired, finalizes their rows (the worker's own final update then
// no-ops thanks to the status guard), and requeues them if the retry
// policy allows.
func (m *Manager) enforceTimeouts() {
	type victim struct {
		runID int64
		ar    *activeRun
		meta  jobDefMeta
		over  time.Duration
	}
	var victims []victim

	now := time.Now()
	m.activeMu.Lock()
	for _, ar := range m.active {
		meta := m.lookupDefinition(ar.defID)
		if meta.Timeout <= 0 {
			continue
		}
		if over := now.Sub(ar.started); over > meta.Timeout {
			victims = append(victims, victim{runID: ar.runID, ar: ar, meta: meta, over: over})
			ar.timedOut.Store(true) // before cancel: the worker reads it when the task returns
			ar.cancel()
		}
	}
	m.activeMu.Unlock()

	for _, v := range victims {
		errMsg := fmt.Sprintf("timed out after %s (limit %s)", v.over.Round(time.Second), v.meta.Timeout)
		log.Printf("jobs: watchdog timeout run=%d %s %s", v.runID, formatJobMeta(v.meta), errMsg)

		// Recover the original payload and attempt so the requeue is a
		// faithful retry of the same work. On a scan error the retry
		// budget is unknown — do NOT auto-retry with a fresh budget
		// (retryCount 0), or an always-timing-out job whose row is
		// unreadable could loop forever.
		var payloadStr *string
		var retryCount int
		if err := m.db.QueryRow(
			`SELECT payload, retry_count FROM job_runs WHERE id = ?`, v.runID,
		).Scan(&payloadStr, &retryCount); err != nil {
			log.Printf("jobs: watchdog cannot requeue timed-out run=%d: read row: %v", v.runID, err)
			continue
		}
		var payload []byte
		if payloadStr != nil {
			payload = []byte(*payloadStr)
		}

		// Guarded transition: only the winner of the terminal write
		// emits the event and requeues. Without this guard a task that
		// ignores its cancelled context keeps the run in m.active, and
		// every watchdog tick would re-emit the errored event (and
		// re-attempt the retry) until the task finally returns.
		if m.finishRun(v.runID, v.ar.defID, v.meta, StatusErrored, "", errMsg, v.meta.Timeout.Milliseconds()) {
			m.emitEvent(RunEvent{Type: "errored", RunID: v.runID, PluginID: v.meta.PluginID,
				JobName: v.meta.Name, Status: StatusErrored, Error: &errMsg})
			m.autoRetry(dqClaim{runID: v.runID, defID: v.ar.defID, payload: payload, retryCount: retryCount}, v.meta, errMsg)
		}
	}
}

// clearLostClaims marks running rows that no worker of this manager
// tracks as errored, so a wedged/inconsistent row can never count
// against a definition's max_parallel forever.
//
// A grace period (2× the watchdog interval) bounds the check: a freshly
// claimed row whose worker has not yet registered it in m.active must
// not be mistaken for a lost claim — finalizing it would requeue the
// run while the original task is still executing, duplicating side
// effects of non-idempotent jobs.
func (m *Manager) clearLostClaims() {
	graceSeconds := int64((2 * m.watchdogInterval) / time.Second)
	rows, err := m.db.Query(`
		SELECT id, job_id FROM job_runs
		WHERE status = ? AND started_at IS NOT NULL
		  AND started_at <= strftime('%Y-%m-%dT%H:%M:%fZ','now', '-' || ? || ' seconds')`,
		StatusRunning, graceSeconds)
	if err != nil {
		return
	}
	type lostRun struct {
		runID int64
		defID int64
	}
	var candidates []lostRun
	for rows.Next() {
		var l lostRun
		if err := rows.Scan(&l.runID, &l.defID); err != nil {
			continue
		}
		candidates = append(candidates, l)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return
	}
	_ = rows.Close()
	if len(candidates) == 0 {
		return
	}

	m.activeMu.Lock()
	tracked := make(map[int64]bool, len(m.active))
	for id := range m.active {
		tracked[id] = true
	}
	m.activeMu.Unlock()

	for _, l := range candidates {
		if tracked[l.runID] {
			continue
		}
		meta := m.lookupDefinition(l.defID)
		errMsg := "run lost its worker (crashed claim); cleared by watchdog"
		log.Printf("jobs: watchdog clearing run=%d %s", l.runID, formatJobMeta(meta))
		m.finishRun(l.runID, l.defID, meta, StatusErrored, "", errMsg, 0)
		m.emitEvent(RunEvent{Type: "errored", RunID: l.runID, PluginID: meta.PluginID,
			JobName: meta.Name, Status: StatusErrored, Error: ptrStr(errMsg)})
	}
}

// wakeDueRetries kicks workers when delayed retry runs become due, so
// they start without waiting for the fallback poll.
func (m *Manager) wakeDueRetries() {
	var n int
	if err := m.db.QueryRow(
		`SELECT COUNT(*) FROM job_runs
		 WHERE status = ? AND next_run_at IS NOT NULL AND next_run_at <= strftime('%Y-%m-%dT%H:%M:%fZ','now')`,
		StatusPlanned,
	).Scan(&n); err != nil {
		return
	}
	if n > 0 {
		m.kick()
	}
}
