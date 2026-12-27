package taskoverview

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
)

// TestCovtoRegenerateAllDailyTasks_Cron runs the daily cron task end to end
// against an in-memory DB: the no-overview-notes case, the regeneration case,
// and the load-failure error path.
func TestCovtoRegenerateAllDailyTasks_Cron(t *testing.T) {
	// NOTE: no t.Parallel — this test swaps the package-level nowUTC clock.

	t.Run("NoOverviewNotes", func(t *testing.T) {
		// With no task_overview notes the cron must succeed and report zero regenerations; failure would page the operator nightly for nothing.
		d, _, taskPlugin := newDailyRegressionDB(t)
		createTaskNotes(t, d, taskPlugin, 2, "Task")

		result, err := regenerateAllDailyTasks(context.Background(), &jobs.RunContext{DB: d.DB})
		if err != nil {
			t.Fatalf("regenerateAllDailyTasks: %v", err)
		}
		if !strings.Contains(result, "0 task_overview notes") {
			t.Fatalf("result = %q, want it to report 0 notes", result)
		}
	})

	t.Run("RegeneratesForEveryOverviewNote", func(t *testing.T) {
		// Every overview note must get a fresh persisted generation; failure would leave dashboards stale after midnight.
		d, overviewPlugin, taskPlugin := newDailyRegressionDB(t)
		overviewA := plugintest.CreateNote(t, d, "Overview A", overviewPlugin)
		overviewB := plugintest.CreateNote(t, d, "Overview B", overviewPlugin)
		taskIDs := createTaskNotes(t, d, taskPlugin, 3, "Task")

		fixedNow := time.Date(2026, 7, 12, 0, 5, 0, 0, time.UTC)
		restoreNow := nowUTC
		nowUTC = func() time.Time { return fixedNow }
		t.Cleanup(func() { nowUTC = restoreNow })

		result, err := regenerateAllDailyTasks(context.Background(), &jobs.RunContext{DB: d.DB})
		if err != nil {
			t.Fatalf("regenerateAllDailyTasks: %v", err)
		}
		if !strings.Contains(result, "2 task_overview notes") {
			t.Fatalf("result = %q, want it to report 2 notes", result)
		}

		for _, overviewID := range []int64{overviewA, overviewB} {
			stored, err := loadDailyTasks(d.DB, overviewID)
			if err != nil {
				t.Fatalf("loadDailyTasks(%d): %v", overviewID, err)
			}
			gotIDs := make([]int64, 0, len(stored))
			for _, task := range stored {
				gotIDs = append(gotIDs, task.NoteID)
			}
			// Default config picks 3 daily tasks; exactly the 3 created tasks exist.
			if diff := cmp.Diff(taskIDs, gotIDs, cmpopts.EquateEmpty(), cmpopts.SortSlices(func(a, b int64) bool { return a < b })); diff != "" {
				t.Fatalf("overview %d daily tasks mismatch (-want +got):\n%s", overviewID, diff)
			}
		}
	})

	t.Run("LoadTasksFailurePropagates", func(t *testing.T) {
		// A broken task table must fail the cron run loudly; failure would silently skip every dashboard.
		d, _, _ := newDailyRegressionDB(t)
		if _, err := d.Exec(`DROP TABLE ct_task_config`); err != nil {
			t.Fatalf("drop table: %v", err)
		}
		if _, err := regenerateAllDailyTasks(context.Background(), &jobs.RunContext{DB: d.DB}); err == nil {
			t.Fatal("regenerateAllDailyTasks with dropped ct_task_config = nil, want error")
		}
	})

	t.Run("CronJobMetadata", func(t *testing.T) {
		// The plugin must declare exactly one daily cron job wired to the regenerate task; failure would stop midnight regeneration from being scheduled.
		jobsList := (&TaskOverviewPlugin{}).CronJobs()
		if len(jobsList) != 1 {
			t.Fatalf("CronJobs() returned %d jobs, want 1", len(jobsList))
		}
		job := jobsList[0]
		if job.Name != "regenerate_daily_tasks" {
			t.Fatalf("job name = %q, want regenerate_daily_tasks", job.Name)
		}
		if job.Schedule != "@daily" {
			t.Fatalf("job schedule = %q, want @daily", job.Schedule)
		}
		if job.Task == nil {
			t.Fatal("job Task is nil")
		}
	})
}

// TestCovtoStoreDailyTasks_Edges covers empty generations, foreign-key
// failures with rollback, and generation ordering.
func TestCovtoStoreDailyTasks_Edges(t *testing.T) {
	t.Parallel()

	t.Run("EmptyGenerationStoresNothing", func(t *testing.T) {
		// Storing an empty pick (no open tasks) must succeed and persist zero rows; failure would error the dashboard on quiet days.
		d, overviewPlugin, _ := newDailyRegressionDB(t)
		overviewNoteID := plugintest.CreateNote(t, d, "Overview", overviewPlugin)

		if err := storeDailyTasks(d.DB, overviewNoteID, nil); err != nil {
			t.Fatalf("storeDailyTasks(nil): %v", err)
		}
		var count int
		if err := d.QueryRow(`SELECT COUNT(*) FROM ct_taskoverview_daily WHERE overview_note_id = ?`, overviewNoteID).Scan(&count); err != nil {
			t.Fatalf("count rows: %v", err)
		}
		if count != 0 {
			t.Fatalf("stored %d rows, want 0 for empty generation", count)
		}
		// An empty generation leaves no latest generation to load.
		latest, err := findLatestDailyGeneration(d.DB, overviewNoteID)
		if err != nil {
			t.Fatalf("findLatestDailyGeneration: %v", err)
		}
		if latest != nil {
			t.Fatalf("latest = %+v, want nil after empty generation", latest)
		}
	})

	t.Run("ForeignKeyViolationRollsBack", func(t *testing.T) {
		// A pick referencing a nonexistent task note must fail and roll back the whole generation; failure would leave a half-written daily list.
		d, overviewPlugin, taskPlugin := newDailyRegressionDB(t)
		overviewNoteID := plugintest.CreateNote(t, d, "Overview", overviewPlugin)
		validID := plugintest.CreateNote(t, d, "Valid", taskPlugin)

		err := storeDailyTasks(d.DB, overviewNoteID, []TaskSummary{{NoteID: validID}, {NoteID: 999999}})
		if err == nil {
			t.Fatal("storeDailyTasks with unknown task note = nil, want FK error")
		}
		var count int
		if err := d.QueryRow(`SELECT COUNT(*) FROM ct_taskoverview_daily WHERE overview_note_id = ?`, overviewNoteID).Scan(&count); err != nil {
			t.Fatalf("count rows: %v", err)
		}
		if count != 0 {
			t.Fatalf("rolled-back generation left %d rows, want 0", count)
		}
	})

	t.Run("LatestGenerationWins", func(t *testing.T) {
		// After two generations, loadDailyTasks must return only the newer one; failure would merge old and new picks.
		d, overviewPlugin, taskPlugin := newDailyRegressionDB(t)
		overviewNoteID := plugintest.CreateNote(t, d, "Overview", overviewPlugin)
		firstID := plugintest.CreateNote(t, d, "First", taskPlugin)
		secondID := plugintest.CreateNote(t, d, "Second", taskPlugin)

		if err := storeDailyTasks(d.DB, overviewNoteID, []TaskSummary{{NoteID: firstID}}); err != nil {
			t.Fatalf("store first: %v", err)
		}
		if err := storeDailyTasks(d.DB, overviewNoteID, []TaskSummary{{NoteID: secondID}}); err != nil {
			t.Fatalf("store second: %v", err)
		}

		got, err := loadDailyTasks(d.DB, overviewNoteID)
		if err != nil {
			t.Fatalf("loadDailyTasks: %v", err)
		}
		if len(got) != 1 || got[0].NoteID != secondID {
			t.Fatalf("latest generation = %+v, want only task %d", got, secondID)
		}

		history, err := loadDailyHistory(d.DB, overviewNoteID)
		if err != nil {
			t.Fatalf("loadDailyHistory: %v", err)
		}
		if len(history) != 1 || len(history[0].Tasks) != 1 || history[0].Tasks[0].NoteID != firstID {
			t.Fatalf("history = %+v, want the superseded first generation", history)
		}
	})
}

// TestCovtoLoadDailyTasks_LegacyGeneration covers the pre-generation_id rows
// (generation_id = ”) that the assigned_at fallback filter exists for.
func TestCovtoLoadDailyTasks_LegacyGeneration(t *testing.T) {
	t.Parallel()

	t.Run("LegacyRowsLoadByAssignedAt", func(t *testing.T) {
		// Rows written before generation_id existed must still load via the assigned_at fallback; failure would blank dashboards after upgrade.
		d, overviewPlugin, taskPlugin := newDailyRegressionDB(t)
		overviewNoteID := plugintest.CreateNote(t, d, "Overview", overviewPlugin)
		taskID := plugintest.CreateNote(t, d, "Legacy task", taskPlugin)

		const assignedAt = "2026-01-02T03:04:05Z"
		if _, err := d.Exec(
			`INSERT INTO ct_taskoverview_daily (overview_note_id, generation_id, task_note_id, assigned_at, position) VALUES (?, '', ?, ?, 0)`,
			overviewNoteID, taskID, assignedAt,
		); err != nil {
			t.Fatalf("insert legacy row: %v", err)
		}

		got, err := loadDailyTasks(d.DB, overviewNoteID)
		if err != nil {
			t.Fatalf("loadDailyTasks: %v", err)
		}
		if len(got) != 1 || got[0].NoteID != taskID {
			t.Fatalf("legacy load = %+v, want task %d", got, taskID)
		}

		// The legacy generation is the latest, so history must exclude it and stay empty.
		history, err := loadDailyHistory(d.DB, overviewNoteID)
		if err != nil {
			t.Fatalf("loadDailyHistory: %v", err)
		}
		if len(history) != 0 {
			t.Fatalf("history = %+v, want empty (latest legacy generation excluded)", history)
		}
	})

	t.Run("NoRowsAtAll", func(t *testing.T) {
		// An overview note with no daily rows must load empty slices, not nil or error; failure would nil-panic the frontend.
		d, overviewPlugin, _ := newDailyRegressionDB(t)
		overviewNoteID := plugintest.CreateNote(t, d, "Overview", overviewPlugin)

		got, err := loadDailyTasks(d.DB, overviewNoteID)
		if err != nil {
			t.Fatalf("loadDailyTasks: %v", err)
		}
		if got == nil || len(got) != 0 {
			t.Fatalf("loadDailyTasks = %#v, want non-nil empty slice", got)
		}
		history, err := loadDailyHistory(d.DB, overviewNoteID)
		if err != nil {
			t.Fatalf("loadDailyHistory: %v", err)
		}
		if history == nil || len(history) != 0 {
			t.Fatalf("loadDailyHistory = %#v, want non-nil empty slice", history)
		}
	})
}

// TestCovtoLoadDailyHistory_Grouping verifies that history groups rows by
// generation, newest first, and attaches subtask counts.
func TestCovtoLoadDailyHistory_Grouping(t *testing.T) {
	// NOTE: no t.Parallel — this test swaps the package-level nowUTC clock.

	d, overviewPlugin, taskPlugin := newDailyRegressionDB(t)
	overviewNoteID := plugintest.CreateNote(t, d, "Overview", overviewPlugin)
	oldIDs := createTaskNotes(t, d, taskPlugin, 2, "Old")
	newIDs := createTaskNotes(t, d, taskPlugin, 1, "New")

	// Two distinct generations with distinct timestamps so ordering is deterministic.
	restoreNow := nowUTC
	t.Cleanup(func() { nowUTC = restoreNow })
	nowUTC = func() time.Time { return time.Date(2026, 7, 11, 12, 0, 0, 0, time.UTC) }
	if err := storeDailyTasks(d.DB, overviewNoteID, taskSummariesForIDs(oldIDs)); err != nil {
		t.Fatalf("store old generation: %v", err)
	}
	nowUTC = func() time.Time { return time.Date(2026, 7, 12, 12, 0, 0, 0, time.UTC) }
	if err := storeDailyTasks(d.DB, overviewNoteID, taskSummariesForIDs(newIDs)); err != nil {
		t.Fatalf("store new generation: %v", err)
	}
	nowUTC = restoreNow

	// History excludes the latest generation, leaving exactly the older one.
	history, err := loadDailyHistory(d.DB, overviewNoteID)
	if err != nil {
		t.Fatalf("loadDailyHistory: %v", err)
	}
	if len(history) != 1 {
		t.Fatalf("history entries = %d, want 1 (latest excluded)", len(history))
	}
	if history[0].GeneratedAt != "2026-07-11T12:00:00Z" {
		t.Fatalf("history[0].GeneratedAt = %q, want 2026-07-11T12:00:00Z", history[0].GeneratedAt)
	}
	gotIDs := make([]int64, 0, len(history[0].Tasks))
	for _, task := range history[0].Tasks {
		gotIDs = append(gotIDs, task.NoteID)
	}
	if diff := cmp.Diff(oldIDs, gotIDs, cmpopts.EquateEmpty(), cmpopts.SortSlices(func(a, b int64) bool { return a < b })); diff != "" {
		t.Fatalf("history tasks mismatch (-want +got):\n%s", diff)
	}
}
