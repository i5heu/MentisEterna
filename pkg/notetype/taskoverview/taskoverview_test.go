package taskoverview

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	internaldb "github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
	_ "github.com/i5heu/MentisEterna/pkg/notetype/task" // ensure task plugin registers its schema
)

func TestTaskOverviewPlugin(t *testing.T) {
	plugintest.Run(t, &TaskOverviewPlugin{}, plugintest.TestData{
		ValidPayload: `{
			"daily_task_count": 4,
			"urgent_due_days": 2,
			"priority_weight": 5,
			"due_urgency_weight": 7,
			"difficulty_weight": -1,
			"fun_weight": 0.5,
			"time_estimation_weight": -0.25,
			"fun_time_weight": 0.2
		}`,
		InvalidPayload: `{"daily_task_count":0,"priority_weight":1000}`,
	})
}

func TestTaskOverviewPlugin_InitSchemaMigratesLegacyDailyTable(t *testing.T) {
	t.Parallel()

	d, err := internaldb.OpenInMemory()
	if err != nil {
		t.Fatalf("open in-memory db: %v", err)
	}
	defer func() { _ = d.Close() }()

	if _, err := d.Exec(`DROP TABLE IF EXISTS ct_taskoverview_daily`); err != nil {
		t.Fatalf("drop ct_taskoverview_daily: %v", err)
	}
	if _, err := d.Exec(`DROP TABLE IF EXISTS ct_taskoverview_config`); err != nil {
		t.Fatalf("drop ct_taskoverview_config: %v", err)
	}

	if _, err := d.Exec(`
		CREATE TABLE ct_taskoverview_daily (
			overview_note_id INTEGER NOT NULL,
			task_note_id     INTEGER NOT NULL,
			assigned_at      TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
			FOREIGN KEY (overview_note_id) REFERENCES notes(id) ON DELETE CASCADE,
			FOREIGN KEY (task_note_id) REFERENCES notes(id) ON DELETE CASCADE
		);
	`); err != nil {
		t.Fatalf("create legacy ct_taskoverview_daily: %v", err)
	}
	if _, err := d.Exec(`CREATE TABLE ct_taskoverview_config (note_id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatalf("create legacy ct_taskoverview_config: %v", err)
	}

	plugin := &TaskOverviewPlugin{}
	if err := plugin.InitSchema(d.DB); err != nil {
		t.Fatalf("InitSchema legacy migration: %v", err)
	}

	rows, err := d.Query(`PRAGMA table_info(ct_taskoverview_daily)`)
	if err != nil {
		t.Fatalf("pragma daily table info: %v", err)
	}
	defer func() { _ = rows.Close() }()

	cols := map[string]bool{}
	for rows.Next() {
		var cid, notNull, pk int
		var name, typ string
		var dfltValue any
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dfltValue, &pk); err != nil {
			t.Fatalf("scan daily table info: %v", err)
		}
		cols[name] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate daily table info: %v", err)
	}
	if !cols["generation_id"] {
		t.Fatal("generation_id column missing after legacy migration")
	}
	if !cols["position"] {
		t.Fatal("position column missing after legacy migration")
	}

	indexRows, err := d.Query(`PRAGMA index_list(ct_taskoverview_daily)`)
	if err != nil {
		t.Fatalf("pragma daily index list: %v", err)
	}
	defer func() { _ = indexRows.Close() }()

	seenGenerationIndex := false
	for indexRows.Next() {
		var seq int
		var name string
		var unique int
		var origin string
		var partial int
		if err := indexRows.Scan(&seq, &name, &unique, &origin, &partial); err != nil {
			t.Fatalf("scan daily index list: %v", err)
		}
		if strings.Contains(name, "generation") {
			seenGenerationIndex = true
		}
	}
	if err := indexRows.Err(); err != nil {
		t.Fatalf("iterate daily index list: %v", err)
	}
	if !seenGenerationIndex {
		t.Fatal("generation index missing after legacy migration")
	}
}

// TestBuildView_IncludesSubtaskProgress verifies that the overview view
// carries per-task subtask progress (checked/total) into the daily tasks and
// the full task list, so the dashboard can render a progress bar.
func TestBuildView_IncludesSubtaskProgress(t *testing.T) {
	d, overviewPlugin, taskPlugin := newDailyRegressionDB(t)
	overviewNoteID := plugintest.CreateNote(t, d, "Overview", overviewPlugin)
	taskID := plugintest.CreateNote(t, d, "Task with subtasks", taskPlugin)

	// Save a task config with 3 subtasks, 1 checked.
	cfgJSON := `{"status":"todo","subtasks":[{"label":"a","checked":true,"description":"first"},{"label":"b","checked":false},{"label":"c","checked":false}]}`
	tx, err := d.Begin()
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	if err := taskPlugin.SaveConfig(context.Background(), tx, 0, taskID, json.RawMessage(cfgJSON)); err != nil {
		_ = tx.Rollback()
		t.Fatalf("SaveConfig: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	view, err := overviewPlugin.BuildView(context.Background(), d.DB, 0, overviewNoteID)
	if err != nil {
		t.Fatalf("BuildView: %v", err)
	}
	data, ok := view.(*OverviewData)
	if !ok {
		t.Fatalf("BuildView returned %T, want *OverviewData", view)
	}

	assertCounts := func(label string, tasks []TaskSummary) {
		t.Helper()
		for _, task := range tasks {
			if task.NoteID != taskID {
				continue
			}
			if task.SubtasksTotal != 3 {
				t.Errorf("%s: subtasks_total = %d, want 3", label, task.SubtasksTotal)
			}
			if task.SubtasksDone != 1 {
				t.Errorf("%s: subtasks_done = %d, want 1", label, task.SubtasksDone)
			}
			return
		}
		t.Errorf("%s: task %d not present in view", label, taskID)
	}

	assertCounts("all tasks", data.Tasks)
	assertCounts("scored open tasks", data.ScoredOpenTasks)
	assertCounts("daily tasks", data.DailyTasks)
}
