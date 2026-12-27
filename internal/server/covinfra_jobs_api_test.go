package server

// Coverage tests for jobs_api.go: /jobs, /jobs/stats, /jobs/:id/retry|cancel.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/i5heu/MentisEterna/internal/jobs"
)

// covinfraSetRunStatus forces a job run into the given status directly in the
// DB. The handler under test only reads the row; driving the real worker pool
// would make these tests slow and flaky for no coverage gain.
func covinfraSetRunStatus(t *testing.T, s *Server, runID int64, status string) {
	t.Helper()
	if _, err := s.db.Exec(`UPDATE job_runs SET status = ? WHERE id = ?`, status, runID); err != nil {
		t.Fatalf("set run %d status %s: %v", runID, status, err)
	}
}

// TestCovinfraHandleJobStatsMethodNotAllowed pins the 405 branch of
// GET /jobs/stats (a POST must not silently return stats).
func TestCovinfraHandleJobStatsMethodNotAllowed(t *testing.T) {
	s := newTestServer(t)
	w := httptest.NewRecorder()
	s.handleJobStats(w, httptest.NewRequest(http.MethodPost, "/jobs/stats", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", w.Code)
	}
}

// TestCovinfraHandleJobStatsError pins the writeErr branch: when the stats
// query fails (here: DB closed underneath), the handler must answer 500
// rather than a half-encoded 200.
func TestCovinfraHandleJobStatsError(t *testing.T) {
	s := newTestServer(t)
	if err := s.db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	w := httptest.NewRecorder()
	s.handleJobStats(w, httptest.NewRequest(http.MethodGet, "/jobs/stats", nil))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", w.Code)
	}
}

// TestCovinfraHandleJobsMethodNotAllowed pins the 405 branch of GET /jobs.
func TestCovinfraHandleJobsMethodNotAllowed(t *testing.T) {
	s := newTestServer(t)
	w := httptest.NewRecorder()
	s.handleJobs(w, httptest.NewRequest(http.MethodDelete, "/jobs", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", w.Code)
	}
}

// TestCovinfraHandleJobsError pins the writeErr branch of GET /jobs on a
// failing DB (same rationale as the stats error test).
func TestCovinfraHandleJobsError(t *testing.T) {
	s := newTestServer(t)
	if err := s.db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	w := httptest.NewRecorder()
	s.handleJobs(w, httptest.NewRequest(http.MethodGet, "/jobs", nil))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", w.Code)
	}
}

// TestCovinfraHandleJobByIDPathErrors covers the routing/precondition
// branches of /jobs/:id/<action> that jobs_api_test.go never reaches.
func TestCovinfraHandleJobByIDPathErrors(t *testing.T) {
	s := newTestServer(t)
	runID := runJobInline(t, s, "covinfra_path_job", func(_ context.Context, _ *jobs.RunContext) (string, error) {
		return "ok", nil
	}, nil)

	cases := map[string]struct {
		path       string
		method     string
		wantStatus int
	}{
		"missing action segment": {
			// /jobs/123 without /retry|/cancel must 404, not panic on parts[1].
			path: fmt.Sprintf("/jobs/%d", runID), method: http.MethodPost, wantStatus: http.StatusNotFound,
		},
		"empty action segment": {
			path: fmt.Sprintf("/jobs/%d/", runID), method: http.MethodPost, wantStatus: http.StatusNotFound,
		},
		"non-numeric id": {
			// Failure mode prevented: strconv error must become a 400, not a 500.
			path: "/jobs/abc/retry", method: http.MethodPost, wantStatus: http.StatusBadRequest,
		},
		"empty id": {
			path: "/jobs//retry", method: http.MethodPost, wantStatus: http.StatusBadRequest,
		},
		"retry with wrong method": {
			// State-changing actions must refuse GET (CSRF/crawler safety).
			path: fmt.Sprintf("/jobs/%d/retry", runID), method: http.MethodGet, wantStatus: http.StatusMethodNotAllowed,
		},
		"cancel with wrong method": {
			path: fmt.Sprintf("/jobs/%d/cancel", runID), method: http.MethodGet, wantStatus: http.StatusMethodNotAllowed,
		},
		"unknown action": {
			path: fmt.Sprintf("/jobs/%d/explode", runID), method: http.MethodPost, wantStatus: http.StatusNotFound,
		},
		"retry unknown run": {
			// RetryRun's lookup error must surface as a 400 JSON error.
			path: "/jobs/999999/retry", method: http.MethodPost, wantStatus: http.StatusBadRequest,
		},
		"cancel unknown run": {
			path: "/jobs/999999/cancel", method: http.MethodPost, wantStatus: http.StatusBadRequest,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			s.handleJobByID(w, httptest.NewRequest(tc.method, tc.path, nil))
			if w.Code != tc.wantStatus {
				t.Fatalf("%s %s: status = %d, want %d (body %s)", tc.method, tc.path, w.Code, tc.wantStatus, w.Body.String())
			}
		})
	}
}

// TestCovinfraHandleJobByIDRetryStateGuard pins that retrying a run in a
// non-terminal state is refused with 400 (retrying a planned run would
// duplicate work).
func TestCovinfraHandleJobByIDRetryStateGuard(t *testing.T) {
	s := newTestServer(t)
	runID := runJobInline(t, s, "covinfra_retry_guard", func(_ context.Context, _ *jobs.RunContext) (string, error) {
		return "ok", nil
	}, nil)
	// runID is 'planned' — retry must be refused.
	w := httptest.NewRecorder()
	s.handleJobByID(w, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/jobs/%d/retry", runID), nil))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("retry planned run: status = %d, want 400 (body %s)", w.Code, w.Body.String())
	}
}

// TestCovinfraHandleJobByIDRetrySuccess covers the happy path: an errored run
// is retried into a fresh planned run and the response carries the new id.
func TestCovinfraHandleJobByIDRetrySuccess(t *testing.T) {
	s := newTestServer(t)
	runID := runJobInline(t, s, "covinfra_retry_ok", func(_ context.Context, _ *jobs.RunContext) (string, error) {
		return "ok", nil
	}, []byte(`{"k":1}`))
	covinfraSetRunStatus(t, s, runID, jobs.StatusErrored)

	w := httptest.NewRecorder()
	s.handleJobByID(w, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/jobs/%d/retry", runID), nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}
	var resp struct {
		Retried  bool  `json:"retried"`
		NewRunID int64 `json:"new_run_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !resp.Retried || resp.NewRunID <= 0 || resp.NewRunID == runID {
		t.Fatalf("unexpected retry response: %+v", resp)
	}
	var status string
	if err := s.db.QueryRow(`SELECT status FROM job_runs WHERE id = ?`, resp.NewRunID).Scan(&status); err != nil {
		t.Fatalf("load new run: %v", err)
	}
	if status != jobs.StatusPlanned {
		t.Fatalf("new run status = %q, want planned", status)
	}
}

// TestCovinfraHandleJobByIDCancel covers cancel of a planned run (200) and
// the refusal to cancel an already-terminal run (400).
func TestCovinfraHandleJobByIDCancel(t *testing.T) {
	s := newTestServer(t)
	plannedID := runJobInline(t, s, "covinfra_cancel_planned", func(_ context.Context, _ *jobs.RunContext) (string, error) {
		return "ok", nil
	}, nil)
	doneID := runJobInline(t, s, "covinfra_cancel_done", func(_ context.Context, _ *jobs.RunContext) (string, error) {
		return "ok", nil
	}, nil)
	covinfraSetRunStatus(t, s, doneID, jobs.StatusDone)

	// Cancelling a planned run succeeds and reports cancelled:true.
	w := httptest.NewRecorder()
	s.handleJobByID(w, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/jobs/%d/cancel", plannedID), nil))
	if w.Code != http.StatusOK {
		t.Fatalf("cancel planned: status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}
	var resp struct {
		Cancelled bool `json:"cancelled"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !resp.Cancelled {
		t.Fatal("cancelled = false, want true")
	}
	var status string
	if err := s.db.QueryRow(`SELECT status FROM job_runs WHERE id = ?`, plannedID).Scan(&status); err != nil {
		t.Fatalf("load run: %v", err)
	}
	if status != jobs.StatusCancelled {
		t.Fatalf("run status = %q, want cancelled", status)
	}

	// Cancelling a finished run must be refused (no silent no-op 200).
	w2 := httptest.NewRecorder()
	s.handleJobByID(w2, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/jobs/%d/cancel", doneID), nil))
	if w2.Code != http.StatusBadRequest {
		t.Fatalf("cancel done run: status = %d, want 400 (body %s)", w2.Code, w2.Body.String())
	}
}
