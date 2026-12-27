package taskoverview

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
)

// covtoReadTaskConfig reads back the raw ct_task_config row for assertions.
func covtoReadTaskConfig(t *testing.T, db *sql.DB, noteID int64) (status, completedAt string, priority int) {
	t.Helper()
	row := db.QueryRow(`SELECT status, COALESCE(completed_at,''), priority FROM ct_task_config WHERE note_id = ?`, noteID)
	if err := row.Scan(&status, &completedAt, &priority); err != nil {
		t.Fatalf("read ct_task_config for note %d: %v", noteID, err)
	}
	return status, completedAt, priority
}

// TestCovtoQuickSetStatus_Validation covers the input-validation branches of
// the quick_set_status action handler.
func TestCovtoQuickSetStatus_Validation(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	cases := map[string]struct {
		params  string
		wantErr string
	}{
		// Malformed JSON must be rejected before any DB work; failure would write garbage into task rows.
		"malformed json": {params: `{"task_note_id":`, wantErr: "invalid params"},
		// A missing task_note_id must be rejected; failure would target note id 0 and corrupt unrelated rows.
		"missing task_note_id": {params: `{"status":"done"}`, wantErr: "task_note_id is required"},
		// A negative task_note_id must be rejected like a missing one.
		"negative task_note_id": {params: `{"task_note_id":-3,"status":"done"}`, wantErr: "task_note_id is required"},
		// Statuses outside the enum must be rejected; failure would store states the frontend cannot render.
		"invalid status": {params: `{"task_note_id":1,"status":"archived"}`, wantErr: "invalid status"},
		// An empty status must be rejected as invalid.
		"empty status": {params: `{"task_note_id":1,"status":""}`, wantErr: "invalid status"},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			d, overviewPlugin, _ := newDailyRegressionDB(t)
			overviewNoteID := plugintest.CreateNote(t, d, "Overview", overviewPlugin)
			_, err := overviewPlugin.HandleAction(ctx, d.DB, 0, overviewNoteID, "quick_set_status", json.RawMessage(tc.params))
			if err == nil {
				t.Fatalf("HandleAction quick_set_status(%s) = nil, want error containing %q", tc.params, tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %q, want it to contain %q", err.Error(), tc.wantErr)
			}
		})
	}
}

// TestCovtoQuickSetStatus_NoExistingConfig covers the insert path taken when
// the target task has no ct_task_config row yet.
func TestCovtoQuickSetStatus_NoExistingConfig(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	cases := map[string]struct {
		status        string
		wantCompleted bool
	}{
		// Setting "todo" on a config-less task must insert a row with empty completed_at; failure would mark new tasks as completed.
		"todo inserts without completed_at": {status: "todo", wantCompleted: false},
		// Setting "in_progress" must insert without completed_at.
		"in_progress inserts without completed_at": {status: "in_progress", wantCompleted: false},
		// Setting "done" on a config-less task must stamp completed_at; failure would lose the completion time.
		"done inserts with completed_at": {status: "done", wantCompleted: true},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			d, overviewPlugin, taskPlugin := newDailyRegressionDB(t)
			overviewNoteID := plugintest.CreateNote(t, d, "Overview", overviewPlugin)
			taskID := plugintest.CreateNote(t, d, "Fresh task", taskPlugin)

			params, err := json.Marshal(QuickSetStatusParams{TaskNoteID: taskID, Status: tc.status})
			if err != nil {
				t.Fatalf("marshal params: %v", err)
			}
			res, err := overviewPlugin.HandleAction(ctx, d.DB, 0, overviewNoteID, "quick_set_status", params)
			if err != nil {
				t.Fatalf("HandleAction: %v", err)
			}
			m, ok := res.(map[string]any)
			if !ok {
				t.Fatalf("result type = %T, want map[string]any", res)
			}
			if m["task_note_id"] != taskID {
				t.Fatalf("result task_note_id = %v, want %d", m["task_note_id"], taskID)
			}
			if m["status"] != tc.status {
				t.Fatalf("result status = %v, want %q", m["status"], tc.status)
			}

			status, completedAt, _ := covtoReadTaskConfig(t, d.DB, taskID)
			if status != tc.status {
				t.Fatalf("stored status = %q, want %q", status, tc.status)
			}
			if tc.wantCompleted && completedAt == "" {
				t.Fatal("completed_at is empty, want a timestamp for done")
			}
			if !tc.wantCompleted && completedAt != "" {
				t.Fatalf("completed_at = %q, want empty for %q", completedAt, tc.status)
			}
		})
	}
}

// TestCovtoQuickSetStatus_ExistingConfig covers the update path: field
// preservation and completed_at semantics across status transitions.
func TestCovtoQuickSetStatus_ExistingConfig(t *testing.T) {
	t.Parallel()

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

	t.Run("PreservesOtherFields", func(t *testing.T) {
		// Updating only the status must preserve priority and every other column; failure would wipe task data on a quick status change.
		d, overviewPlugin, taskPlugin := newDailyRegressionDB(t)
		overviewNoteID := plugintest.CreateNote(t, d, "Overview", overviewPlugin)
		taskID := plugintest.CreateNote(t, d, "Task", taskPlugin)
		seedConfig(t, d.DB, taskID, "todo", "")

		params, _ := json.Marshal(QuickSetStatusParams{TaskNoteID: taskID, Status: "in_progress"})
		if _, err := overviewPlugin.HandleAction(ctx, d.DB, 0, overviewNoteID, "quick_set_status", params); err != nil {
			t.Fatalf("HandleAction: %v", err)
		}

		status, completedAt, priority := covtoReadTaskConfig(t, d.DB, taskID)
		if status != "in_progress" {
			t.Fatalf("status = %q, want in_progress", status)
		}
		if priority != 8 {
			t.Fatalf("priority = %d, want preserved 8", priority)
		}
		if completedAt != "" {
			t.Fatalf("completed_at = %q, want empty for in_progress", completedAt)
		}
		var description, dueDate, timeEst, timeUsed, recurring string
		var pending int
		if err := d.QueryRow(`SELECT description, due_date, time_estimation, time_used, recurring, pending_does_not_force_daily_inclusion FROM ct_task_config WHERE note_id = ?`, taskID).
			Scan(&description, &dueDate, &timeEst, &timeUsed, &recurring, &pending); err != nil {
			t.Fatalf("read preserved fields: %v", err)
		}
		if description != "keep me" || dueDate != "2026-01-01" || timeEst != "2h" || timeUsed != "30m" || recurring != "weekly" || pending != 1 {
			t.Fatalf("fields not preserved: %q %q %q %q %q %d", description, dueDate, timeEst, timeUsed, recurring, pending)
		}
	})

	t.Run("DoneStampsCompletedAt", func(t *testing.T) {
		// Transitioning to done with no prior completed_at must stamp it; failure would lose completion time.
		d, overviewPlugin, taskPlugin := newDailyRegressionDB(t)
		overviewNoteID := plugintest.CreateNote(t, d, "Overview", overviewPlugin)
		taskID := plugintest.CreateNote(t, d, "Task", taskPlugin)
		seedConfig(t, d.DB, taskID, "todo", "")

		params, _ := json.Marshal(QuickSetStatusParams{TaskNoteID: taskID, Status: "done"})
		if _, err := overviewPlugin.HandleAction(ctx, d.DB, 0, overviewNoteID, "quick_set_status", params); err != nil {
			t.Fatalf("HandleAction: %v", err)
		}
		_, completedAt, _ := covtoReadTaskConfig(t, d.DB, taskID)
		if completedAt == "" {
			t.Fatal("completed_at empty after transition to done")
		}
	})

	t.Run("DoneKeepsExistingCompletedAt", func(t *testing.T) {
		// Re-setting done must keep the original completion timestamp; failure would rewrite history on every toggle.
		d, overviewPlugin, taskPlugin := newDailyRegressionDB(t)
		overviewNoteID := plugintest.CreateNote(t, d, "Overview", overviewPlugin)
		taskID := plugintest.CreateNote(t, d, "Task", taskPlugin)
		const preset = "2026-05-01T10:00:00Z"
		seedConfig(t, d.DB, taskID, "done", preset)

		params, _ := json.Marshal(QuickSetStatusParams{TaskNoteID: taskID, Status: "done"})
		if _, err := overviewPlugin.HandleAction(ctx, d.DB, 0, overviewNoteID, "quick_set_status", params); err != nil {
			t.Fatalf("HandleAction: %v", err)
		}
		_, completedAt, _ := covtoReadTaskConfig(t, d.DB, taskID)
		if completedAt != preset {
			t.Fatalf("completed_at = %q, want preserved %q", completedAt, preset)
		}
	})

	t.Run("LeavingDoneClearsCompletedAt", func(t *testing.T) {
		// Moving from done back to an open status must clear completed_at; failure would show open tasks as completed.
		d, overviewPlugin, taskPlugin := newDailyRegressionDB(t)
		overviewNoteID := plugintest.CreateNote(t, d, "Overview", overviewPlugin)
		taskID := plugintest.CreateNote(t, d, "Task", taskPlugin)
		seedConfig(t, d.DB, taskID, "done", "2026-05-01T10:00:00Z")

		params, _ := json.Marshal(QuickSetStatusParams{TaskNoteID: taskID, Status: "todo"})
		if _, err := overviewPlugin.HandleAction(ctx, d.DB, 0, overviewNoteID, "quick_set_status", params); err != nil {
			t.Fatalf("HandleAction: %v", err)
		}
		status, completedAt, _ := covtoReadTaskConfig(t, d.DB, taskID)
		if status != "todo" {
			t.Fatalf("status = %q, want todo", status)
		}
		if completedAt != "" {
			t.Fatalf("completed_at = %q, want cleared", completedAt)
		}
	})

	t.Run("UnknownTaskNoteFails", func(t *testing.T) {
		// A task_note_id with no matching note must fail on the foreign key, not silently insert an orphan row.
		d, overviewPlugin, _ := newDailyRegressionDB(t)
		overviewNoteID := plugintest.CreateNote(t, d, "Overview", overviewPlugin)

		params, _ := json.Marshal(QuickSetStatusParams{TaskNoteID: 999999, Status: "done"})
		if _, err := overviewPlugin.HandleAction(ctx, d.DB, 0, overviewNoteID, "quick_set_status", params); err == nil {
			t.Fatal("quick_set_status for nonexistent note = nil, want FK error")
		}
	})
}

// TestCovtoHandleDailyTasks covers the daily_tasks action: parameter parsing,
// count override, and persistence of the picked generation.
func TestCovtoHandleDailyTasks(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("InvalidParamsJSON", func(t *testing.T) {
		// Malformed params must be rejected; failure would generate with unintended defaults.
		d, overviewPlugin, _ := newDailyRegressionDB(t)
		overviewNoteID := plugintest.CreateNote(t, d, "Overview", overviewPlugin)
		if _, err := overviewPlugin.HandleAction(ctx, d.DB, 0, overviewNoteID, "daily_tasks", json.RawMessage(`{"count":`)); err == nil {
			t.Fatal("daily_tasks with malformed params = nil, want error")
		}
	})

	t.Run("EmptyParamsUsesConfigCount", func(t *testing.T) {
		// Nil params must fall back to the configured daily_task_count; failure would ignore the user's setting.
		d, overviewPlugin, taskPlugin := newDailyRegressionDB(t)
		overviewNoteID := plugintest.CreateNote(t, d, "Overview", overviewPlugin)
		createTaskNotes(t, d, taskPlugin, 5, "Task")
		// Default config daily_task_count = 3.
		res, err := overviewPlugin.HandleAction(ctx, d.DB, 0, overviewNoteID, "daily_tasks", nil)
		if err != nil {
			t.Fatalf("HandleAction: %v", err)
		}
		m := res.(map[string]any)
		picked, ok := m["daily_tasks"].([]TaskSummary)
		if !ok {
			t.Fatalf("daily_tasks type = %T, want []TaskSummary", m["daily_tasks"])
		}
		if len(picked) != 3 {
			t.Fatalf("picked %d tasks, want configured default 3", len(picked))
		}
	})

	t.Run("CountOverrideAndPersistence", func(t *testing.T) {
		// A count override must win over the config and the picked set must be persisted so BuildView returns the same generation; failure would reshuffle on reload.
		d, overviewPlugin, taskPlugin := newDailyRegressionDB(t)
		overviewNoteID := plugintest.CreateNote(t, d, "Overview", overviewPlugin)
		createTaskNotes(t, d, taskPlugin, 5, "Task")

		res, err := overviewPlugin.HandleAction(ctx, d.DB, 0, overviewNoteID, "daily_tasks", json.RawMessage(`{"count":2}`))
		if err != nil {
			t.Fatalf("HandleAction: %v", err)
		}
		m := res.(map[string]any)
		picked := m["daily_tasks"].([]TaskSummary)
		if len(picked) != 2 {
			t.Fatalf("picked %d tasks, want override 2", len(picked))
		}
		scored := m["scored_open_tasks"].([]TaskSummary)
		if len(scored) != 5 {
			t.Fatalf("scored_open_tasks = %d, want all 5 open tasks", len(scored))
		}

		stored, err := loadDailyTasks(d.DB, overviewNoteID)
		if err != nil {
			t.Fatalf("loadDailyTasks: %v", err)
		}
		if len(stored) != len(picked) {
			t.Fatalf("stored %d daily tasks, want %d persisted", len(stored), len(picked))
		}
		for i := range picked {
			if stored[i].NoteID != picked[i].NoteID {
				t.Fatalf("stored[%d] = %d, want %d (same order as picked)", i, stored[i].NoteID, picked[i].NoteID)
			}
		}
	})

	t.Run("CountOverrideExceedingAvailable", func(t *testing.T) {
		// Requesting more tasks than exist must return all available open tasks, not pad or error.
		d, overviewPlugin, taskPlugin := newDailyRegressionDB(t)
		overviewNoteID := plugintest.CreateNote(t, d, "Overview", overviewPlugin)
		createTaskNotes(t, d, taskPlugin, 2, "Task")

		res, err := overviewPlugin.HandleAction(ctx, d.DB, 0, overviewNoteID, "daily_tasks", json.RawMessage(`{"count":10}`))
		if err != nil {
			t.Fatalf("HandleAction: %v", err)
		}
		picked := res.(map[string]any)["daily_tasks"].([]TaskSummary)
		if len(picked) != 2 {
			t.Fatalf("picked %d tasks, want all 2 available", len(picked))
		}
	})

	t.Run("DoneTasksExcluded", func(t *testing.T) {
		// Tasks already done must never be picked for a new daily generation; failure would resurrect completed work.
		d, overviewPlugin, taskPlugin := newDailyRegressionDB(t)
		overviewNoteID := plugintest.CreateNote(t, d, "Overview", overviewPlugin)
		openID := plugintest.CreateNote(t, d, "Open", taskPlugin)
		doneID := plugintest.CreateNote(t, d, "Done", taskPlugin)
		if _, err := d.Exec(`INSERT INTO ct_task_config (note_id, status) VALUES (?, 'done')`, doneID); err != nil {
			t.Fatalf("seed done task: %v", err)
		}

		res, err := overviewPlugin.HandleAction(ctx, d.DB, 0, overviewNoteID, "daily_tasks", nil)
		if err != nil {
			t.Fatalf("HandleAction: %v", err)
		}
		picked := res.(map[string]any)["daily_tasks"].([]TaskSummary)
		for _, task := range picked {
			if task.NoteID == doneID {
				t.Fatal("done task was picked for daily generation")
			}
		}
		if len(picked) != 1 || picked[0].NoteID != openID {
			t.Fatalf("picked = %+v, want only the open task %d", picked, openID)
		}
	})
}
