package taskoverview

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
)

// TestCovtoSaveConfig_ErrorPaths covers the delete and insert failure branches
// of SaveConfig.
func TestCovtoSaveConfig_ErrorPaths(t *testing.T) {
	t.Parallel()

	p := &TaskOverviewPlugin{}
	ctx := context.Background()

	t.Run("DeleteFailsOnAbortedTx", func(t *testing.T) {
		// A rolled-back transaction must make SaveConfig fail at the DELETE; failure would report success for config never written.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Overview", p)
		tx, err := d.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		if err := tx.Rollback(); err != nil {
			t.Fatalf("rollback: %v", err)
		}
		if err := p.SaveConfig(ctx, tx, 0, noteID, json.RawMessage(`{"daily_task_count":2}`)); err == nil {
			t.Fatal("SaveConfig on rolled-back tx = nil, want error")
		}
	})

	t.Run("InsertFailsOnForeignKey", func(t *testing.T) {
		// Saving config for a nonexistent note must fail at the INSERT on the FK; failure would orphan config rows.
		d := plugintest.DB(t, p)
		tx, err := d.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback() }()
		if err := p.SaveConfig(ctx, tx, 0, 999999, json.RawMessage(`{"daily_task_count":2}`)); err == nil {
			t.Fatal("SaveConfig for nonexistent note = nil, want FK error")
		}
	})
}

// TestCovtoHandleDailyTasks_ErrorPaths covers the config-load and task-load
// failure branches of the daily_tasks action.
func TestCovtoHandleDailyTasks_ErrorPaths(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("ConfigLoadFails", func(t *testing.T) {
		// A dropped config table must fail the action before any generation; failure would generate with silent defaults over corrupt state.
		d, overviewPlugin, _ := newDailyRegressionDB(t)
		overviewNoteID := plugintest.CreateNote(t, d, "Overview", overviewPlugin)
		if _, err := d.Exec(`DROP TABLE ct_taskoverview_config`); err != nil {
			t.Fatalf("drop table: %v", err)
		}
		if _, err := overviewPlugin.HandleAction(ctx, d.DB, 0, overviewNoteID, "daily_tasks", nil); err == nil {
			t.Fatal("daily_tasks with dropped config table = nil, want error")
		}
	})

	t.Run("TaskLoadFails", func(t *testing.T) {
		// A dropped task table must fail the action; failure would return an empty generation as if no tasks existed.
		d, overviewPlugin, _ := newDailyRegressionDB(t)
		overviewNoteID := plugintest.CreateNote(t, d, "Overview", overviewPlugin)
		if _, err := d.Exec(`DROP TABLE ct_task_config`); err != nil {
			t.Fatalf("drop table: %v", err)
		}
		if _, err := overviewPlugin.HandleAction(ctx, d.DB, 0, overviewNoteID, "daily_tasks", nil); err == nil {
			t.Fatal("daily_tasks with dropped ct_task_config = nil, want error")
		}
	})
}

// TestCovtoRegenerateAllDailyTasks_ConfigLoadFailure covers the per-note
// config load failure branch of the cron task.
func TestCovtoRegenerateAllDailyTasks_ConfigLoadFailure(t *testing.T) {
	t.Parallel()

	// With tasks loadable but the overview config table dropped, the cron must fail on the per-note config load.
	d, overviewPlugin, taskPlugin := newDailyRegressionDB(t)
	plugintest.CreateNote(t, d, "Overview", overviewPlugin)
	createTaskNotes(t, d, taskPlugin, 1, "Task")
	if _, err := d.Exec(`DROP TABLE ct_taskoverview_config`); err != nil {
		t.Fatalf("drop table: %v", err)
	}
	if _, err := regenerateAllDailyTasks(context.Background(), &jobs.RunContext{DB: d.DB}); err == nil {
		t.Fatal("regenerateAllDailyTasks with dropped config table = nil, want error")
	}
}

// TestCovtoLoadDailyTasks_SubtaskTableFailure covers the subtask-count
// attachment failure branch of loadDailyTasks.
func TestCovtoLoadDailyTasks_SubtaskTableFailure(t *testing.T) {
	t.Parallel()

	d, overviewPlugin, taskPlugin := newDailyRegressionDB(t)
	overviewNoteID := plugintest.CreateNote(t, d, "Overview", overviewPlugin)
	taskID := plugintest.CreateNote(t, d, "Task", taskPlugin)
	if err := storeDailyTasks(d.DB, overviewNoteID, []TaskSummary{{NoteID: taskID}}); err != nil {
		t.Fatalf("storeDailyTasks: %v", err)
	}
	if _, err := d.Exec(`DROP TABLE ct_task_subtasks`); err != nil {
		t.Fatalf("drop table: %v", err)
	}
	if _, err := loadDailyTasks(d.DB, overviewNoteID); err == nil {
		t.Fatal("loadDailyTasks with dropped ct_task_subtasks = nil, want error")
	}
}

// TestCovtoInitSchema_SchemaConflicts covers the migration error branches of
// InitSchema using conflicting schema objects.
func TestCovtoInitSchema_SchemaConflicts(t *testing.T) {
	t.Parallel()

	t.Run("ViewBlocksColumnMigration", func(t *testing.T) {
		// A view squatting on the daily table name must make the ALTER fail with a non-duplicate error that InitSchema surfaces; failure would silently skip migrations on corrupt schemas.
		d := plugintest.DB(t, &TaskOverviewPlugin{})
		if _, err := d.Exec(`DROP TABLE ct_taskoverview_daily`); err != nil {
			t.Fatalf("drop table: %v", err)
		}
		if _, err := d.Exec(`CREATE VIEW ct_taskoverview_daily AS SELECT 1 AS x`); err != nil {
			t.Fatalf("create conflicting view: %v", err)
		}
		if err := (&TaskOverviewPlugin{}).InitSchema(d.DB); err == nil {
			t.Fatal("InitSchema with view blocking the daily table = nil, want error")
		}
	})

	t.Run("TableBlocksOverviewIndex", func(t *testing.T) {
		// A table squatting on the first index name must make CREATE INDEX fail and InitSchema surface it.
		d := plugintest.DB(t, &TaskOverviewPlugin{})
		if _, err := d.Exec(`DROP INDEX idx_ct_taskoverview_daily_ov`); err != nil {
			t.Fatalf("drop index: %v", err)
		}
		if _, err := d.Exec(`CREATE TABLE idx_ct_taskoverview_daily_ov (a INTEGER)`); err != nil {
			t.Fatalf("create conflicting table: %v", err)
		}
		if err := (&TaskOverviewPlugin{}).InitSchema(d.DB); err == nil {
			t.Fatal("InitSchema with table blocking idx_ct_taskoverview_daily_ov = nil, want error")
		}
	})

	t.Run("TableBlocksGenerationIndex", func(t *testing.T) {
		// A table squatting on the second index name must make CREATE INDEX fail and InitSchema surface it.
		d := plugintest.DB(t, &TaskOverviewPlugin{})
		if _, err := d.Exec(`DROP INDEX idx_ct_taskoverview_daily_generation`); err != nil {
			t.Fatalf("drop index: %v", err)
		}
		if _, err := d.Exec(`CREATE TABLE idx_ct_taskoverview_daily_generation (a INTEGER)`); err != nil {
			t.Fatalf("create conflicting table: %v", err)
		}
		if err := (&TaskOverviewPlugin{}).InitSchema(d.DB); err == nil {
			t.Fatal("InitSchema with table blocking idx_ct_taskoverview_daily_generation = nil, want error")
		}
	})
}
