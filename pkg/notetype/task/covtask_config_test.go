package task

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
	"pgregory.net/rapid"
)

// TestCovtaskValidateConfig_Table exercises every validation branch of
// ValidateConfig: payload shape, status, numeric ranges, and recurring rules.
func TestCovtaskValidateConfig_Table(t *testing.T) {
	t.Parallel()

	p := &TaskPlugin{}
	cases := map[string]struct {
		payload string
		wantErr bool
	}{
		// Empty payload must be accepted for fresh notes; failure would block note creation.
		"empty payload accepted": {payload: "", wantErr: false},
		// Malformed JSON must be rejected; failure would persist corrupt config.
		"malformed json rejected": {payload: `{"status":`, wantErr: true},
		// Wrong field type must be rejected; failure would silently zero fields.
		"wrong field type rejected": {payload: `{"priority":"high"}`, wantErr: true},
		// Empty status is allowed (unset); failure would reject partial configs.
		"empty status accepted": {payload: `{"status":""}`, wantErr: false},
		// Each documented status must be accepted.
		"status todo accepted":        {payload: `{"status":"todo"}`, wantErr: false},
		"status in_progress accepted": {payload: `{"status":"in_progress"}`, wantErr: false},
		"status done accepted":        {payload: `{"status":"done"}`, wantErr: false},
		// Unknown status must be rejected; failure would store states the frontend cannot render.
		"status invalid rejected": {payload: `{"status":"archived"}`, wantErr: true},
		// Difficulty below 0 must be rejected.
		"difficulty negative rejected": {payload: `{"difficulty":-1}`, wantErr: true},
		// Difficulty above 10 must be rejected.
		"difficulty 11 rejected": {payload: `{"difficulty":11}`, wantErr: true},
		// Difficulty boundaries 0 and 10 must be accepted.
		"difficulty boundaries accepted": {payload: `{"difficulty":0}`, wantErr: false},
		"difficulty 10 accepted":         {payload: `{"difficulty":10}`, wantErr: false},
		// Fun below -5 must be rejected.
		"fun below -5 rejected": {payload: `{"fun":-6}`, wantErr: true},
		// Fun above 5 must be rejected.
		"fun above 5 rejected": {payload: `{"fun":6}`, wantErr: true},
		// Fun boundaries -5 and 5 must be accepted.
		"fun boundaries accepted": {payload: `{"fun":-5}`, wantErr: false},
		"fun 5 accepted":          {payload: `{"fun":5}`, wantErr: false},
		// Priority below 0 must be rejected.
		"priority negative rejected": {payload: `{"priority":-1}`, wantErr: true},
		// Priority above 10 must be rejected.
		"priority 11 rejected": {payload: `{"priority":11}`, wantErr: true},
		// Priority boundaries 0 and 10 must be accepted.
		"priority boundaries accepted": {payload: `{"priority":0}`, wantErr: false},
		"priority 10 accepted":         {payload: `{"priority":10}`, wantErr: false},
		// Empty recurring is allowed (unset).
		"empty recurring accepted": {payload: `{"recurring":""}`, wantErr: false},
		// Each documented recurring value must be accepted.
		"recurring none accepted":    {payload: `{"recurring":"none"}`, wantErr: false},
		"recurring daily accepted":   {payload: `{"recurring":"daily"}`, wantErr: false},
		"recurring weekly accepted":  {payload: `{"recurring":"weekly"}`, wantErr: false},
		"recurring monthly accepted": {payload: `{"recurring":"monthly"}`, wantErr: false},
		// Unknown recurring must be rejected; failure would store schedules nothing executes.
		"recurring invalid rejected": {payload: `{"recurring":"yearly"}`, wantErr: true},
		// Custom recurring without a day interval must be rejected; failure would create a schedule that never fires.
		"custom recurring without days rejected": {payload: `{"recurring":"custom","recurring_days":0}`, wantErr: true},
		// Custom recurring with a negative interval must be rejected.
		"custom recurring negative days rejected": {payload: `{"recurring":"custom","recurring_days":-2}`, wantErr: true},
		// Custom recurring with days >= 1 must be accepted.
		"custom recurring with days accepted": {payload: `{"recurring":"custom","recurring_days":1}`, wantErr: false},
		// Non-custom recurring ignores recurring_days; failure would reject valid configs.
		"weekly with zero days accepted": {payload: `{"recurring":"weekly","recurring_days":0}`, wantErr: false},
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

// TestCovtaskSaveConfig_Edges covers the error and completed_at branches of
// SaveConfig that the harness round-trip does not reach.
func TestCovtaskSaveConfig_Edges(t *testing.T) {
	t.Parallel()

	p := &TaskPlugin{}
	ctx := context.Background()

	t.Run("InvalidJSONFails", func(t *testing.T) {
		// Malformed JSON must abort before any write; failure would corrupt the stored row.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Task", p)
		tx, err := d.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback() }()
		if err := p.SaveConfig(ctx, tx, 0, noteID, json.RawMessage(`{"status":`)); err == nil {
			t.Fatal("SaveConfig with malformed JSON = nil, want error")
		}
	})

	t.Run("AbortedTxFailsDelete", func(t *testing.T) {
		// A rolled-back transaction must fail at the DELETE; failure would report success for config never written.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Task", p)
		tx, err := d.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		if err := tx.Rollback(); err != nil {
			t.Fatalf("rollback: %v", err)
		}
		if err := p.SaveConfig(ctx, tx, 0, noteID, json.RawMessage(`{"status":"todo"}`)); err == nil {
			t.Fatal("SaveConfig on rolled-back tx = nil, want error")
		}
	})

	t.Run("DoneWithoutCompletedAtStampsNow", func(t *testing.T) {
		// Saving status=done without a completed_at must stamp the current time; failure would lose completion tracking.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Task", p)
		tx, err := d.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		if err := p.SaveConfig(ctx, tx, 0, noteID, json.RawMessage(`{"status":"done"}`)); err != nil {
			_ = tx.Rollback()
			t.Fatalf("SaveConfig: %v", err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("commit: %v", err)
		}
		var completedAt string
		if err := d.QueryRow(`SELECT completed_at FROM ct_task_config WHERE note_id = ?`, noteID).Scan(&completedAt); err != nil {
			t.Fatalf("scan: %v", err)
		}
		if completedAt == "" {
			t.Fatal("completed_at empty after saving done without preset")
		}
	})

	t.Run("OpenStatusStoresEmptyCompletedAt", func(t *testing.T) {
		// Saving an open status must store an empty completed_at; failure would mark open tasks complete.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Task", p)
		tx, err := d.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		if err := p.SaveConfig(ctx, tx, 0, noteID, json.RawMessage(`{"status":"todo"}`)); err != nil {
			_ = tx.Rollback()
			t.Fatalf("SaveConfig: %v", err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("commit: %v", err)
		}
		var completedAt string
		if err := d.QueryRow(`SELECT completed_at FROM ct_task_config WHERE note_id = ?`, noteID).Scan(&completedAt); err != nil {
			t.Fatalf("scan: %v", err)
		}
		if completedAt != "" {
			t.Fatalf("completed_at = %q, want empty for todo", completedAt)
		}
	})

	t.Run("EmptyConfigSavesZeroValues", func(t *testing.T) {
		// An empty payload must save the zero-value config without error; failure would break first-time saves.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Task", p)
		tx, err := d.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		if err := p.SaveConfig(ctx, tx, 0, noteID, json.RawMessage(``)); err != nil {
			_ = tx.Rollback()
			t.Fatalf("SaveConfig: %v", err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("commit: %v", err)
		}
		var status string
		if err := d.QueryRow(`SELECT status FROM ct_task_config WHERE note_id = ?`, noteID).Scan(&status); err != nil {
			t.Fatalf("scan: %v", err)
		}
		if status != "" {
			t.Fatalf("status = %q, want empty zero value", status)
		}
	})
}

// TestCovtaskLoadConfig_Edges covers the no-row default and the database
// error paths of LoadConfig.
func TestCovtaskLoadConfig_Edges(t *testing.T) {
	t.Parallel()

	p := &TaskPlugin{}
	ctx := context.Background()

	t.Run("NoRowReturnsDefaultConfig", func(t *testing.T) {
		// A task that never saved config must load {"status":"todo","subtasks":[]}; failure would break first-open of the editor.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Task", p)
		raw, err := p.LoadConfig(ctx, d.DB, 0, noteID)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		var cfg TaskConfig
		if err := json.Unmarshal(raw, &cfg); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if cfg.Status != "todo" {
			t.Fatalf("status = %q, want todo", cfg.Status)
		}
		if cfg.SubTasks == nil || len(cfg.SubTasks) != 0 {
			t.Fatalf("subtasks = %#v, want non-nil empty slice", cfg.SubTasks)
		}
	})

	t.Run("MissingConfigTableErrors", func(t *testing.T) {
		// A dropped ct_task_config must surface an error; failure would mask schema corruption.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Task", p)
		if _, err := d.Exec(`DROP TABLE ct_task_config`); err != nil {
			t.Fatalf("drop table: %v", err)
		}
		if _, err := p.LoadConfig(ctx, d.DB, 0, noteID); err == nil {
			t.Fatal("LoadConfig with dropped ct_task_config = nil, want error")
		}
	})

	t.Run("MissingSubtasksTableErrors", func(t *testing.T) {
		// A dropped ct_task_subtasks must surface an error once a config row exists; failure would hide schema drift.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Task", p)
		if _, err := d.Exec(`INSERT INTO ct_task_config (note_id, status) VALUES (?, 'todo')`, noteID); err != nil {
			t.Fatalf("seed config: %v", err)
		}
		if _, err := d.Exec(`DROP TABLE ct_task_subtasks`); err != nil {
			t.Fatalf("drop table: %v", err)
		}
		if _, err := p.LoadConfig(ctx, d.DB, 0, noteID); err == nil {
			t.Fatal("LoadConfig with dropped ct_task_subtasks = nil, want error")
		}
	})
}

// TestCovtaskSaveLoadConfig_Rapid proves the save/load round-trip invariant
// over randomized valid configs.
func TestCovtaskSaveLoadConfig_Rapid(t *testing.T) {
	t.Parallel()

	p := &TaskPlugin{}
	d := plugintest.DB(t, p)
	noteID := plugintest.CreateNote(t, d, "Task", p)
	ctx := context.Background()

	// Invariant: for any valid config (trimmed strings, known enums, in-range
	// numbers, and a preset completed_at whenever status is done), saving then
	// loading returns an equivalent config; failure would silently drop or
	// mutate user data on every save.
	rapid.Check(t, func(rt *rapid.T) {
		status := rapid.SampledFrom([]string{"todo", "in_progress", "done"}).Draw(rt, "status")
		completedAt := ""
		if status == "done" {
			// A preset completed_at keeps the round-trip exact (otherwise SaveConfig stamps now).
			completedAt = "2026-01-02T03:04:05Z"
		}
		cfg := TaskConfig{
			Status:                            status,
			Difficulty:                        rapid.IntRange(0, 10).Draw(rt, "difficulty"),
			Fun:                               rapid.IntRange(-5, 5).Draw(rt, "fun"),
			Priority:                          rapid.IntRange(0, 10).Draw(rt, "priority"),
			Description:                       rapid.SampledFrom([]string{"", "desc", "multi word desc"}).Draw(rt, "description"),
			DueDate:                           rapid.SampledFrom([]string{"", "2026-01-01"}).Draw(rt, "dueDate"),
			TimeEstimation:                    rapid.SampledFrom([]string{"", "2h", "30m"}).Draw(rt, "timeEstimation"),
			TimeUsed:                          rapid.SampledFrom([]string{"", "1h30m"}).Draw(rt, "timeUsed"),
			Recurring:                         rapid.SampledFrom([]string{"none", "daily", "weekly", "monthly"}).Draw(rt, "recurring"),
			CompletedAt:                       completedAt,
			PendingDoesNotForceDailyInclusion: rapid.Bool().Draw(rt, "pending"),
		}
		nSub := rapid.IntRange(0, 3).Draw(rt, "nSubtasks")
		for i := 0; i < nSub; i++ {
			// Labels are drawn from pre-trimmed non-empty values so the round-trip is exact.
			cfg.SubTasks = append(cfg.SubTasks, SubTask{
				Label:       rapid.SampledFrom([]string{"a", "b", "c"}).Draw(rt, fmt.Sprintf("label_%d", i)),
				Description: rapid.SampledFrom([]string{"", "d"}).Draw(rt, fmt.Sprintf("desc_%d", i)),
				Checked:     rapid.Bool().Draw(rt, fmt.Sprintf("checked_%d", i)),
			})
		}

		payload, err := json.Marshal(cfg)
		if err != nil {
			rt.Fatalf("marshal: %v", err)
		}
		if err := p.ValidateConfig(payload); err != nil {
			rt.Fatalf("generated config must be valid: %v", err)
		}
		tx, err := d.Begin()
		if err != nil {
			rt.Fatalf("begin: %v", err)
		}
		if err := p.SaveConfig(ctx, tx, 0, noteID, payload); err != nil {
			_ = tx.Rollback()
			rt.Fatalf("SaveConfig: %v", err)
		}
		if err := tx.Commit(); err != nil {
			rt.Fatalf("commit: %v", err)
		}

		raw, err := p.LoadConfig(ctx, d.DB, 0, noteID)
		if err != nil {
			rt.Fatalf("LoadConfig: %v", err)
		}
		var got TaskConfig
		if err := json.Unmarshal(raw, &got); err != nil {
			rt.Fatalf("unmarshal loaded: %v", err)
		}
		// Subtask IDs are DB-assigned; everything else must round-trip exactly.
		if diff := cmp.Diff(cfg, got, cmpopts.IgnoreFields(SubTask{}, "ID"), cmpopts.EquateEmpty()); diff != "" {
			rt.Fatalf("round trip mismatch (-want +got):\n%s", diff)
		}
	})
}

// TestCovtaskInitSchema_ClosedDB verifies InitSchema surfaces database errors.
func TestCovtaskInitSchema_ClosedDB(t *testing.T) {
	t.Parallel()

	// A closed database must make InitSchema fail; failure would let the server boot against a broken schema unnoticed.
	d := plugintest.DB(t, &TaskPlugin{})
	if err := d.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	if err := (&TaskPlugin{}).InitSchema(d.DB); err == nil {
		t.Fatal("InitSchema on closed db = nil, want error")
	}
}
