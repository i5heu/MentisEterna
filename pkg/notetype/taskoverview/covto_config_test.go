package taskoverview

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/i5heu/MentisEterna/pkg/notetype"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
)

// TestCovtoValidateConfig_Table exercises every validation branch of
// ValidateConfig: payload shape errors, counter bounds, and per-weight bounds.
func TestCovtoValidateConfig_Table(t *testing.T) {
	t.Parallel()

	p := &TaskOverviewPlugin{}
	cases := map[string]struct {
		payload string
		wantErr bool
	}{
		// Empty payload must be accepted (server sends nil for fresh notes); failure would block note creation.
		"empty payload accepted": {payload: "", wantErr: false},
		// Empty object falls back to defaults and must validate; failure would reject the manifest DefaultConfig shape.
		"empty object accepted": {payload: `{}`, wantErr: false},
		// Malformed JSON must be rejected; failure would persist corrupt config that breaks every later load.
		"malformed json rejected": {payload: `{"daily_task_count":`, wantErr: true},
		// Wrong JSON type for a numeric field must be rejected; failure would silently zero user tuning.
		"wrong field type rejected": {payload: `{"daily_task_count":"three"}`, wantErr: true},
		// Lower bound of daily_task_count is exclusive at 0; failure would allow a generation count of zero tasks.
		"daily_task_count zero rejected": {payload: `{"daily_task_count":0}`, wantErr: true},
		// Negative daily_task_count must be rejected; failure would make selectDailyTasks clamp unpredictably.
		"daily_task_count negative rejected": {payload: `{"daily_task_count":-2}`, wantErr: true},
		// Upper bound of daily_task_count is 50; failure would allow unbounded daily lists that flood the dashboard.
		"daily_task_count 51 rejected": {payload: `{"daily_task_count":51}`, wantErr: true},
		// Boundary value 1 must be accepted; failure would reject the smallest meaningful configuration.
		"daily_task_count boundary 1 accepted": {payload: `{"daily_task_count":1}`, wantErr: false},
		// Boundary value 50 must be accepted; failure would reject the largest allowed configuration.
		"daily_task_count boundary 50 accepted": {payload: `{"daily_task_count":50}`, wantErr: false},
		// urgent_due_days below 0 must be rejected; failure would invert the urgency window arithmetic.
		"urgent_due_days negative rejected": {payload: `{"urgent_due_days":-1}`, wantErr: true},
		// urgent_due_days above 30 must be rejected; failure would let every task be "urgent".
		"urgent_due_days 31 rejected": {payload: `{"urgent_due_days":31}`, wantErr: true},
		// Boundary value 0 (only overdue/today counts as urgent) must be accepted.
		"urgent_due_days boundary 0 accepted": {payload: `{"urgent_due_days":0}`, wantErr: false},
		// Boundary value 30 must be accepted.
		"urgent_due_days boundary 30 accepted": {payload: `{"urgent_due_days":30}`, wantErr: false},
		// priority_weight below -100 must be rejected; failure would allow scores that overflow the intended range.
		"priority_weight below -100 rejected": {payload: `{"priority_weight":-100.5}`, wantErr: true},
		// priority_weight above 100 must be rejected.
		"priority_weight above 100 rejected": {payload: `{"priority_weight":101}`, wantErr: true},
		// due_urgency_weight out of range must be rejected; failure would let due dates dominate all other signals.
		"due_urgency_weight out of range rejected": {payload: `{"due_urgency_weight":-101}`, wantErr: true},
		// difficulty_weight out of range must be rejected.
		"difficulty_weight out of range rejected": {payload: `{"difficulty_weight":100.1}`, wantErr: true},
		// fun_weight out of range must be rejected.
		"fun_weight out of range rejected": {payload: `{"fun_weight":-200}`, wantErr: true},
		// time_estimation_weight out of range must be rejected.
		"time_estimation_weight out of range rejected": {payload: `{"time_estimation_weight":150}`, wantErr: true},
		// fun_time_weight out of range must be rejected.
		"fun_time_weight out of range rejected": {payload: `{"fun_time_weight":-100.01}`, wantErr: true},
		// Boundary weights at exactly +/-100 must be accepted; failure would reject legitimate extreme tuning.
		"weight boundaries +/-100 accepted": {payload: `{"priority_weight":-100,"due_urgency_weight":100,"difficulty_weight":-100,"fun_weight":100,"time_estimation_weight":-100,"fun_time_weight":100}`, wantErr: false},
		// A fully populated valid payload must be accepted; failure would reject the harness ValidPayload shape.
		"full valid payload accepted": {payload: `{"daily_task_count":4,"urgent_due_days":2,"priority_weight":5,"due_urgency_weight":7,"difficulty_weight":-1,"fun_weight":0.5,"time_estimation_weight":-0.25,"fun_time_weight":0.2}`, wantErr: false},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := p.ValidateConfig(json.RawMessage(tc.payload))
			if tc.wantErr && err == nil {
				t.Fatalf("ValidateConfig(%s) = nil, want error", tc.payload)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("ValidateConfig(%s) = %v, want nil", tc.payload, err)
			}
		})
	}
}

// TestCovtoSaveLoadConfig_RoundTrip verifies SaveConfig/LoadConfig persist all
// fields, upsert on re-save, default on empty input, and surface DB errors.
func TestCovtoSaveLoadConfig_RoundTrip(t *testing.T) {
	t.Parallel()

	p := &TaskOverviewPlugin{}
	d := plugintest.DB(t, p)
	noteID := plugintest.CreateNote(t, d, "Overview", p)
	ctx := context.Background()

	save := func(t *testing.T, payload string) error {
		t.Helper()
		tx, err := d.Begin()
		if err != nil {
			t.Fatalf("begin tx: %v", err)
		}
		defer func() { _ = tx.Rollback() }()
		if err := p.SaveConfig(ctx, tx, 0, noteID, json.RawMessage(payload)); err != nil {
			return err
		}
		return tx.Commit()
	}

	t.Run("CustomValuesRoundTrip", func(t *testing.T) {
		// Every field must survive save+load unchanged; failure would silently drop user tuning on reload.
		want := TaskOverviewConfig{
			DailyTaskCount:       7,
			UrgentDueDays:        5,
			PriorityWeight:       1.5,
			DueUrgencyWeight:     2.5,
			DifficultyWeight:     -3.5,
			FunWeight:            4.5,
			TimeEstimationWeight: -5.5,
			FunTimeWeight:        6.5,
		}
		payload, err := json.Marshal(want)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if err := save(t, string(payload)); err != nil {
			t.Fatalf("SaveConfig: %v", err)
		}
		raw, err := p.LoadConfig(ctx, d.DB, 0, noteID)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		var got TaskOverviewConfig
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("unmarshal loaded: %v", err)
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Fatalf("round trip mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("ResaveUpserts", func(t *testing.T) {
		// Saving twice must replace the row, not fail on the primary key or duplicate it.
		if err := save(t, `{"daily_task_count":2}`); err != nil {
			t.Fatalf("first save: %v", err)
		}
		if err := save(t, `{"daily_task_count":9}`); err != nil {
			t.Fatalf("second save: %v", err)
		}
		raw, err := p.LoadConfig(ctx, d.DB, 0, noteID)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		var got TaskOverviewConfig
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if got.DailyTaskCount != 9 {
			t.Fatalf("daily_task_count = %d, want 9 after upsert", got.DailyTaskCount)
		}
		var rowCount int
		if err := d.QueryRow(`SELECT COUNT(*) FROM ct_taskoverview_config WHERE note_id = ?`, noteID).Scan(&rowCount); err != nil {
			t.Fatalf("count rows: %v", err)
		}
		if rowCount != 1 {
			t.Fatalf("config rows = %d, want exactly 1 after upsert", rowCount)
		}
	})

	t.Run("EmptyConfigSavesDefaults", func(t *testing.T) {
		// Empty payload must persist the documented defaults; failure would store zero values that normalize differently than defaults.
		if err := save(t, ``); err != nil {
			t.Fatalf("SaveConfig empty: %v", err)
		}
		raw, err := p.LoadConfig(ctx, d.DB, 0, noteID)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		var got TaskOverviewConfig
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if diff := cmp.Diff(defaultOverviewConfig(), got); diff != "" {
			t.Fatalf("empty save should yield defaults (-want +got):\n%s", diff)
		}
	})

	t.Run("InvalidJSONFails", func(t *testing.T) {
		// Malformed JSON must abort the save before any write; failure would corrupt the stored row.
		if err := save(t, `{"daily_task_count":`); err == nil {
			t.Fatal("SaveConfig with malformed JSON = nil, want error")
		}
	})
}

// TestCovtoLoadConfig_NoRowAndError covers the no-row default path and the
// database error path of LoadConfig/loadOverviewConfig.
func TestCovtoLoadConfig_NoRowAndError(t *testing.T) {
	t.Parallel()

	p := &TaskOverviewPlugin{}
	ctx := context.Background()

	t.Run("NoRowReturnsDefaults", func(t *testing.T) {
		// A note that never saved config must load the defaults, not an error; failure would break first-open of the dashboard.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Fresh", p)
		raw, err := p.LoadConfig(ctx, d.DB, 0, noteID)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		var got TaskOverviewConfig
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if diff := cmp.Diff(defaultOverviewConfig(), got); diff != "" {
			t.Fatalf("no-row load should yield defaults (-want +got):\n%s", diff)
		}
	})

	t.Run("MissingTableReturnsError", func(t *testing.T) {
		// A broken schema must surface an error, not silently return defaults; failure would mask DB corruption.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Broken", p)
		if _, err := d.Exec(`DROP TABLE ct_taskoverview_config`); err != nil {
			t.Fatalf("drop table: %v", err)
		}
		if _, err := p.LoadConfig(ctx, d.DB, 0, noteID); err == nil {
			t.Fatal("LoadConfig with dropped config table = nil, want error")
		}
	})
}

// TestCovtoHandleAction_Dispatch verifies action routing, the unknown-action
// sentinel, and the nil-database guard for both declared actions.
func TestCovtoHandleAction_Dispatch(t *testing.T) {
	t.Parallel()

	p := &TaskOverviewPlugin{}
	ctx := context.Background()

	t.Run("UnknownActionSentinel", func(t *testing.T) {
		// Unknown actions must wrap notetype.ErrUnknownAction so the server maps them to 404; failure would turn typos into 500s.
		_, err := p.HandleAction(ctx, nil, 0, 1, "no_such_action", nil)
		if !errors.Is(err, notetype.ErrUnknownAction) {
			t.Fatalf("error = %v, want errors.Is(err, ErrUnknownAction)", err)
		}
	})

	t.Run("NilDBGuarded", func(t *testing.T) {
		// Both actions must refuse a nil DB instead of panicking; failure would crash the request goroutine.
		for _, actionID := range []string{"daily_tasks", "quick_set_status"} {
			if _, err := p.HandleAction(ctx, nil, 0, 1, actionID, nil); err == nil {
				t.Fatalf("HandleAction(%q) with nil db = nil error, want error", actionID)
			}
		}
	})

	t.Run("DispatchesDailyTasks", func(t *testing.T) {
		// The daily_tasks action must route to the generator and return its result shape; failure would break the dashboard button.
		d, overviewPlugin, taskPlugin := newDailyRegressionDB(t)
		overviewNoteID := plugintest.CreateNote(t, d, "Overview", overviewPlugin)
		createTaskNotes(t, d, taskPlugin, 2, "Task")

		res, err := overviewPlugin.HandleAction(ctx, d.DB, 0, overviewNoteID, "daily_tasks", json.RawMessage(`{"count":1}`))
		if err != nil {
			t.Fatalf("HandleAction daily_tasks: %v", err)
		}
		m, ok := res.(map[string]any)
		if !ok {
			t.Fatalf("result type = %T, want map[string]any", res)
		}
		if _, ok := m["daily_tasks"]; !ok {
			t.Fatal("result missing daily_tasks key")
		}
		if _, ok := m["scored_open_tasks"]; !ok {
			t.Fatal("result missing scored_open_tasks key")
		}
	})
}

// TestCovtoBuildView_EdgeCases covers BuildView with no task data, with
// persisted daily tasks (annotate path), and with a broken config table.
func TestCovtoBuildView_EdgeCases(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("EmptyDatabase", func(t *testing.T) {
		// A fresh overview note with zero tasks must render empty collections and zeroed stats; failure would nil-panic the frontend.
		d, overviewPlugin, _ := newDailyRegressionDB(t)
		overviewNoteID := plugintest.CreateNote(t, d, "Overview", overviewPlugin)

		view, err := overviewPlugin.BuildView(ctx, d.DB, 0, overviewNoteID)
		if err != nil {
			t.Fatalf("BuildView: %v", err)
		}
		data, ok := view.(*OverviewData)
		if !ok {
			t.Fatalf("view type = %T, want *OverviewData", view)
		}
		if len(data.Tasks) != 0 || len(data.ScoredOpenTasks) != 0 || len(data.DailyTasks) != 0 || len(data.DailyHistory) != 0 {
			t.Fatalf("expected all-empty view, got %+v", data)
		}
		if diff := cmp.Diff(TaskStats{TotalTimeUsed: "0h"}, data.Stats); diff != "" {
			t.Fatalf("stats mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("PersistedDailyTasksGetAnnotated", func(t *testing.T) {
		// When a generation already exists, BuildView must annotate stored rows with fresh scores instead of regenerating; failure would reshuffle the user's daily list on every open.
		d, overviewPlugin, taskPlugin := newDailyRegressionDB(t)
		overviewNoteID := plugintest.CreateNote(t, d, "Overview", overviewPlugin)
		taskIDs := createTaskNotes(t, d, taskPlugin, 2, "Task")

		if err := storeDailyTasks(d.DB, overviewNoteID, taskSummariesForIDs(taskIDs)); err != nil {
			t.Fatalf("storeDailyTasks: %v", err)
		}

		view, err := overviewPlugin.BuildView(ctx, d.DB, 0, overviewNoteID)
		if err != nil {
			t.Fatalf("BuildView: %v", err)
		}
		data := view.(*OverviewData)
		gotIDs := make([]int64, 0, len(data.DailyTasks))
		for _, task := range data.DailyTasks {
			gotIDs = append(gotIDs, task.NoteID)
		}
		if diff := cmp.Diff(taskIDs, gotIDs, cmpopts.EquateEmpty()); diff != "" {
			t.Fatalf("daily tasks should be the persisted generation (-want +got):\n%s", diff)
		}
		if len(data.DailyHistory) != 0 {
			t.Fatalf("history should be empty with a single generation, got %d entries", len(data.DailyHistory))
		}
	})

	t.Run("BrokenConfigTableErrors", func(t *testing.T) {
		// A dropped config table must surface an error from BuildView; failure would render a silent empty dashboard over corrupt data.
		d, overviewPlugin, _ := newDailyRegressionDB(t)
		overviewNoteID := plugintest.CreateNote(t, d, "Overview", overviewPlugin)
		if _, err := d.Exec(`DROP TABLE ct_taskoverview_config`); err != nil {
			t.Fatalf("drop table: %v", err)
		}
		if _, err := overviewPlugin.BuildView(ctx, d.DB, 0, overviewNoteID); err == nil {
			t.Fatal("BuildView with dropped config table = nil, want error")
		}
	})

	t.Run("BrokenTaskTableErrors", func(t *testing.T) {
		// A dropped task config table must surface an error from loadAllTasks via BuildView; failure would hide schema drift.
		d, overviewPlugin, _ := newDailyRegressionDB(t)
		overviewNoteID := plugintest.CreateNote(t, d, "Overview", overviewPlugin)
		if _, err := d.Exec(`DROP TABLE ct_task_config`); err != nil {
			t.Fatalf("drop table: %v", err)
		}
		if _, err := overviewPlugin.BuildView(ctx, d.DB, 0, overviewNoteID); err == nil {
			t.Fatal("BuildView with dropped ct_task_config = nil, want error")
		}
	})
}

// TestCovtoInitSchema_ClosedDB verifies InitSchema surfaces database errors
// instead of silently succeeding.
func TestCovtoInitSchema_ClosedDB(t *testing.T) {
	t.Parallel()

	// A closed database must make InitSchema fail; failure would let the server boot against a broken schema unnoticed.
	d := plugintest.DB(t, &TaskOverviewPlugin{})
	if err := d.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	if err := (&TaskOverviewPlugin{}).InitSchema(d.DB); err == nil {
		t.Fatal("InitSchema on closed db = nil, want error")
	}
}
