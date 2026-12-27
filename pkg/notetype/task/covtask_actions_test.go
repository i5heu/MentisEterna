package task

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/i5heu/MentisEterna/pkg/notetype"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
)

// TestCovtaskSetStatus_Validation covers the input-validation branches of the
// set_status action, asserting the BadRequestError contract.
func TestCovtaskSetStatus_Validation(t *testing.T) {
	t.Parallel()

	p := &TaskPlugin{}
	ctx := context.Background()

	cases := map[string]struct {
		params string
	}{
		// Malformed JSON must be a BadRequestError; failure would surface a 500 instead of a 400 for client input errors.
		"malformed json": {params: `{"status":`},
		// Wrong JSON type must be a BadRequestError.
		"wrong type": {params: `{"status":42}`},
		// Unknown status must be a BadRequestError; failure would store unrenderable states.
		"invalid status": {params: `{"status":"archived"}`},
		// Empty status must be rejected as invalid.
		"empty status": {params: `{"status":""}`},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			d := plugintest.DB(t, p)
			noteID := plugintest.CreateNote(t, d, "Task", p)
			_, err := p.HandleAction(ctx, d.DB, 0, noteID, "set_status", json.RawMessage(tc.params))
			var badReq *notetype.BadRequestError
			if !errors.As(err, &badReq) {
				t.Fatalf("error = %v, want *notetype.BadRequestError", err)
			}
		})
	}
}

// TestCovtaskSetStatus_Transitions covers the status-update semantics of
// setTaskStatus: field preservation and completed_at handling.
func TestCovtaskSetStatus_Transitions(t *testing.T) {
	t.Parallel()

	p := &TaskPlugin{}
	ctx := context.Background()

	// seedConfig writes a fully populated ct_task_config row directly.
	seedConfig := func(t *testing.T, db *sql.DB, noteID int64, status, completedAt string) {
		t.Helper()
		_, err := db.Exec(
			`INSERT INTO ct_task_config (note_id, status, difficulty, fun, priority, description, due_date, time_estimation, time_used, recurring, recurring_days, completed_at, pending_does_not_force_daily_inclusion)
			 VALUES (?, ?, 3, 2, 8, 'keep me', '2026-01-01', '2h', '30m', 'weekly', 0, ?, 1)`,
			noteID, status, completedAt,
		)
		if err != nil {
			t.Fatalf("seed ct_task_config: %v", err)
		}
	}

	t.Run("NoExistingConfigCreatesRow", func(t *testing.T) {
		// Setting a status on a config-less task must create the row from defaults; failure would lose the status write.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Task", p)

		res, err := p.HandleAction(ctx, d.DB, 0, noteID, "set_status", json.RawMessage(`{"status":"in_progress"}`))
		if err != nil {
			t.Fatalf("HandleAction: %v", err)
		}
		m, ok := res.(map[string]any)
		if !ok {
			t.Fatalf("result type = %T, want map[string]any", res)
		}
		if m["status"] != "in_progress" {
			t.Fatalf("result status = %v, want in_progress", m["status"])
		}
		if m["completed_at"] != "" {
			t.Fatalf("result completed_at = %v, want empty", m["completed_at"])
		}
		var status string
		if err := d.QueryRow(`SELECT status FROM ct_task_config WHERE note_id = ?`, noteID).Scan(&status); err != nil {
			t.Fatalf("scan: %v", err)
		}
		if status != "in_progress" {
			t.Fatalf("stored status = %q, want in_progress", status)
		}
	})

	t.Run("PreservesOtherFields", func(t *testing.T) {
		// A status change must preserve every other config field; failure would wipe task data.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Task", p)
		seedConfig(t, d.DB, noteID, "todo", "")

		if _, err := p.HandleAction(ctx, d.DB, 0, noteID, "set_status", json.RawMessage(`{"status":"in_progress"}`)); err != nil {
			t.Fatalf("HandleAction: %v", err)
		}
		var difficulty, fun, priority int
		var description, dueDate, timeEst, timeUsed, recurring string
		var pending int
		if err := d.QueryRow(`SELECT difficulty, fun, priority, description, due_date, time_estimation, time_used, recurring, pending_does_not_force_daily_inclusion FROM ct_task_config WHERE note_id = ?`, noteID).
			Scan(&difficulty, &fun, &priority, &description, &dueDate, &timeEst, &timeUsed, &recurring, &pending); err != nil {
			t.Fatalf("scan: %v", err)
		}
		if difficulty != 3 || fun != 2 || priority != 8 || description != "keep me" || dueDate != "2026-01-01" || timeEst != "2h" || timeUsed != "30m" || recurring != "weekly" || pending != 1 {
			t.Fatalf("fields not preserved: %d %d %d %q %q %q %q %q %d", difficulty, fun, priority, description, dueDate, timeEst, timeUsed, recurring, pending)
		}
	})

	t.Run("DoneStampsCompletedAt", func(t *testing.T) {
		// Transitioning to done with no prior completed_at must stamp it and return it in the result.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Task", p)
		seedConfig(t, d.DB, noteID, "todo", "")

		res, err := p.HandleAction(ctx, d.DB, 0, noteID, "set_status", json.RawMessage(`{"status":"done"}`))
		if err != nil {
			t.Fatalf("HandleAction: %v", err)
		}
		m := res.(map[string]any)
		if m["completed_at"] == "" {
			t.Fatal("result completed_at empty after transition to done")
		}
		var completedAt string
		if err := d.QueryRow(`SELECT completed_at FROM ct_task_config WHERE note_id = ?`, noteID).Scan(&completedAt); err != nil {
			t.Fatalf("scan: %v", err)
		}
		if completedAt == "" {
			t.Fatal("stored completed_at empty after transition to done")
		}
	})

	t.Run("DoneKeepsExistingCompletedAt", func(t *testing.T) {
		// Re-setting done must keep the original completion timestamp; failure would rewrite history.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Task", p)
		const preset = "2026-05-01T10:00:00Z"
		seedConfig(t, d.DB, noteID, "done", preset)

		res, err := p.HandleAction(ctx, d.DB, 0, noteID, "set_status", json.RawMessage(`{"status":"done"}`))
		if err != nil {
			t.Fatalf("HandleAction: %v", err)
		}
		if res.(map[string]any)["completed_at"] != preset {
			t.Fatalf("result completed_at = %v, want preserved %q", res.(map[string]any)["completed_at"], preset)
		}
	})

	t.Run("ResultConfigReflectsStoredRow", func(t *testing.T) {
		// The returned config payload must match the stored row so the frontend can render without a refetch; failure would show stale data.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Task", p)
		seedConfig(t, d.DB, noteID, "todo", "")

		res, err := p.HandleAction(ctx, d.DB, 0, noteID, "set_status", json.RawMessage(`{"status":"in_progress"}`))
		if err != nil {
			t.Fatalf("HandleAction: %v", err)
		}
		rawCfg, ok := res.(map[string]any)["config"].(json.RawMessage)
		if !ok {
			t.Fatalf("result config type = %T, want json.RawMessage", res.(map[string]any)["config"])
		}
		var cfg TaskConfig
		if err := json.Unmarshal(rawCfg, &cfg); err != nil {
			t.Fatalf("unmarshal result config: %v", err)
		}
		if cfg.Status != "in_progress" || cfg.Priority != 8 || cfg.Description != "keep me" {
			t.Fatalf("result config = %+v, want status in_progress with preserved fields", cfg)
		}
	})
}

// TestCovtaskToggleSubtask_ErrorContract covers the BadRequestError vs opaque
// error split of toggleSubtask.
func TestCovtaskToggleSubtask_ErrorContract(t *testing.T) {
	t.Parallel()

	p := &TaskPlugin{}
	ctx := context.Background()

	cases := map[string]struct {
		params string
	}{
		// Malformed JSON must be a BadRequestError (caller-visible input error).
		"malformed json": {params: `{"subtask_id":`},
		// A missing subtask_id must be a BadRequestError.
		"missing subtask_id": {params: `{"checked":true}`},
		// A negative subtask_id must be a BadRequestError.
		"negative subtask_id": {params: `{"subtask_id":-1,"checked":true}`},
		// An unknown subtask id must be a BadRequestError naming the miss.
		"unknown subtask": {params: `{"subtask_id":999999,"checked":true}`},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			d := plugintest.DB(t, p)
			noteID := plugintest.CreateNote(t, d, "Task", p)
			_, err := p.HandleAction(ctx, d.DB, 0, noteID, "toggle_subtask", json.RawMessage(tc.params))
			var badReq *notetype.BadRequestError
			if !errors.As(err, &badReq) {
				t.Fatalf("error = %v, want *notetype.BadRequestError", err)
			}
		})
	}

	t.Run("DatabaseFailureStaysOpaque", func(t *testing.T) {
		// A database failure must NOT be a BadRequestError (it is a server fault, not client input); failure would leak internals as 400s.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Task", p)
		if _, err := d.Exec(`DROP TABLE ct_task_subtasks`); err != nil {
			t.Fatalf("drop table: %v", err)
		}
		_, err := p.HandleAction(ctx, d.DB, 0, noteID, "toggle_subtask", json.RawMessage(`{"subtask_id":1,"checked":true}`))
		if err == nil {
			t.Fatal("toggle_subtask with dropped table = nil, want error")
		}
		var badReq *notetype.BadRequestError
		if errors.As(err, &badReq) {
			t.Fatalf("database error must not be a BadRequestError, got %v", err)
		}
	})

	t.Run("CannotToggleOtherNotesSubtask", func(t *testing.T) {
		// The UPDATE is scoped by note_id; a subtask belonging to another note must read as not found.
		d := plugintest.DB(t, p)
		noteA := plugintest.CreateNote(t, d, "Task A", p)
		noteB := plugintest.CreateNote(t, d, "Task B", p)
		res, err := d.Exec(`INSERT INTO ct_task_subtasks (note_id, label, checked) VALUES (?, 'only', 0)`, noteA)
		if err != nil {
			t.Fatalf("seed subtask: %v", err)
		}
		subtaskID, err := res.LastInsertId()
		if err != nil {
			t.Fatalf("last insert id: %v", err)
		}

		_, err = p.HandleAction(ctx, d.DB, 0, noteB, "toggle_subtask", json.RawMessage(fmt.Sprintf(`{"subtask_id":%d,"checked":true}`, subtaskID)))
		var badReq *notetype.BadRequestError
		if !errors.As(err, &badReq) {
			t.Fatalf("cross-note toggle error = %v, want *notetype.BadRequestError", err)
		}
	})
}

// TestCovtaskHandleAction_Dispatch covers the routing branches of HandleAction:
// nil-DB guards, the unknown-action sentinel, and the enqueue failure path.
func TestCovtaskHandleAction_Dispatch(t *testing.T) {
	t.Parallel()

	p := &TaskPlugin{}
	ctx := context.Background()

	t.Run("NilDBGuarded", func(t *testing.T) {
		// set_status and toggle_subtask must refuse a nil DB instead of panicking.
		for _, actionID := range []string{"set_status", "toggle_subtask"} {
			if _, err := p.HandleAction(ctx, nil, 0, 1, actionID, nil); err == nil {
				t.Fatalf("HandleAction(%q) with nil db = nil error, want error", actionID)
			}
		}
	})

	t.Run("UnknownActionSentinel", func(t *testing.T) {
		// Unknown actions must wrap notetype.ErrUnknownAction so the server maps them to 404.
		_, err := p.HandleAction(ctx, nil, 0, 1, "no_such_action", nil)
		if !errors.Is(err, notetype.ErrUnknownAction) {
			t.Fatalf("error = %v, want errors.Is(err, ErrUnknownAction)", err)
		}
	})

	t.Run("GenerateSubtasksEnqueueFailure", func(t *testing.T) {
		// An enqueue failure must propagate a wrapped error; failure would report a planned job that never runs.
		p := &TaskPlugin{}
		p.SetJobEnqueueFunc(func(pluginID, jobName string, payload []byte) (int64, error) {
			return 0, fmt.Errorf("queue full")
		})
		if _, err := p.HandleAction(ctx, nil, 0, 7, "generate_subtasks", nil); err == nil {
			t.Fatal("generate_subtasks with failing enqueue = nil, want error")
		}
	})

	t.Run("SetStatusDispatches", func(t *testing.T) {
		// The set_status action must route through to setTaskStatus and return its result shape.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Task", p)
		res, err := p.HandleAction(ctx, d.DB, 0, noteID, "set_status", json.RawMessage(`{"status":"todo"}`))
		if err != nil {
			t.Fatalf("HandleAction: %v", err)
		}
		if res.(map[string]any)["status"] != "todo" {
			t.Fatalf("result = %v, want status todo", res)
		}
	})
}
