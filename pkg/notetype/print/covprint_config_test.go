package print

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	internaldb "github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/pkg/notetype"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
)

// covprintInsertNote inserts a note of an arbitrary type and returns its ID.
func covprintInsertNote(t *testing.T, d *internaldb.DB, title, noteType string) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO notes (title, type) VALUES (?, ?)`, title, noteType)
	if err != nil {
		t.Fatalf("insert note %q: %v", title, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("last insert id: %v", err)
	}
	return id
}

// TestCovprintValidateConfig_Table exercises the validation branches of
// ValidateConfig.
func TestCovprintValidateConfig_Table(t *testing.T) {
	t.Parallel()

	p := &PrintPlugin{}
	cases := map[string]struct {
		payload string
		wantErr bool
	}{
		// Empty payload must be accepted for fresh notes; failure would block note creation.
		"empty payload accepted": {payload: "", wantErr: false},
		// Empty object must be accepted (target unset).
		"empty object accepted": {payload: `{}`, wantErr: false},
		// Malformed JSON must be rejected; failure would persist corrupt config.
		"malformed json rejected": {payload: `{"target_note_id":`, wantErr: true},
		// Wrong field type must be rejected; failure would silently zero the target.
		"wrong field type rejected": {payload: `{"target_note_id":"42"}`, wantErr: true},
		// A positive target must be accepted.
		"positive target accepted": {payload: `{"target_note_id":42}`, wantErr: false},
		// ValidateConfig intentionally does not range-check the target (the action does); pin that split so a future change is deliberate.
		"negative target passes config validation": {payload: `{"target_note_id":-1}`, wantErr: false},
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

// TestCovprintSaveLoadConfig_RoundTrip covers persistence, upsert, defaults,
// and the error branches of SaveConfig/LoadConfig.
func TestCovprintSaveLoadConfig_RoundTrip(t *testing.T) {
	t.Parallel()

	p := &PrintPlugin{}
	ctx := context.Background()

	save := func(t *testing.T, d *internaldb.DB, noteID int64, payload string) error {
		t.Helper()
		tx, err := d.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback() }()
		if err := p.SaveConfig(ctx, tx, 0, noteID, json.RawMessage(payload)); err != nil {
			return err
		}
		return tx.Commit()
	}

	t.Run("RoundTrip", func(t *testing.T) {
		// The target note id must survive save+load unchanged; failure would print the wrong note.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Print", p)
		if err := save(t, d, noteID, `{"target_note_id":42}`); err != nil {
			t.Fatalf("SaveConfig: %v", err)
		}
		raw, err := p.LoadConfig(ctx, d.DB, 0, noteID)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		var got Config
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if got.TargetNoteID != 42 {
			t.Fatalf("target_note_id = %d, want 42", got.TargetNoteID)
		}
	})

	t.Run("ResaveUpserts", func(t *testing.T) {
		// Saving twice must replace the row; failure would error on the PK or leave a stale target.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Print", p)
		if err := save(t, d, noteID, `{"target_note_id":1}`); err != nil {
			t.Fatalf("first save: %v", err)
		}
		if err := save(t, d, noteID, `{"target_note_id":2}`); err != nil {
			t.Fatalf("second save: %v", err)
		}
		raw, err := p.LoadConfig(ctx, d.DB, 0, noteID)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		var got Config
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if got.TargetNoteID != 2 {
			t.Fatalf("target_note_id = %d, want 2 after upsert", got.TargetNoteID)
		}
	})

	t.Run("EmptyConfigSavesZeroTarget", func(t *testing.T) {
		// An empty payload must save target 0 without error; failure would break first-time saves.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Print", p)
		if err := save(t, d, noteID, ``); err != nil {
			t.Fatalf("SaveConfig: %v", err)
		}
		raw, err := p.LoadConfig(ctx, d.DB, 0, noteID)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		var got Config
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if got.TargetNoteID != 0 {
			t.Fatalf("target_note_id = %d, want 0", got.TargetNoteID)
		}
	})

	t.Run("InvalidJSONFails", func(t *testing.T) {
		// Malformed JSON must abort before any write; failure would corrupt the stored row.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Print", p)
		if err := save(t, d, noteID, `{"target_note_id":`); err == nil {
			t.Fatal("SaveConfig with malformed JSON = nil, want error")
		}
	})

	t.Run("AbortedTxFailsDelete", func(t *testing.T) {
		// A rolled-back transaction must fail at the DELETE; failure would report success for config never written.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Print", p)
		tx, err := d.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		if err := tx.Rollback(); err != nil {
			t.Fatalf("rollback: %v", err)
		}
		if err := p.SaveConfig(ctx, tx, 0, noteID, json.RawMessage(`{"target_note_id":1}`)); err == nil {
			t.Fatal("SaveConfig on rolled-back tx = nil, want error")
		}
	})

	t.Run("ForeignKeyViolationFailsInsert", func(t *testing.T) {
		// Saving config for a nonexistent note must fail at the INSERT on the FK; failure would orphan config rows.
		d := plugintest.DB(t, p)
		if err := save(t, d, 999999, `{"target_note_id":1}`); err == nil {
			t.Fatal("SaveConfig for nonexistent note = nil, want FK error")
		}
	})

	t.Run("NoRowLoadsDefault", func(t *testing.T) {
		// A print note that never saved config must load target 0; failure would break first-open.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Print", p)
		raw, err := p.LoadConfig(ctx, d.DB, 0, noteID)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		var got Config
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if got.TargetNoteID != 0 {
			t.Fatalf("target_note_id = %d, want 0 default", got.TargetNoteID)
		}
	})

	t.Run("MissingTableErrors", func(t *testing.T) {
		// A dropped target table must surface an error; failure would mask schema corruption.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Print", p)
		if _, err := d.Exec(`DROP TABLE ct_print_target`); err != nil {
			t.Fatalf("drop table: %v", err)
		}
		if _, err := p.LoadConfig(ctx, d.DB, 0, noteID); err == nil {
			t.Fatal("LoadConfig with dropped ct_print_target = nil, want error")
		}
	})
}

// TestCovprintBuildView_Candidates covers the candidate list building: empty,
// filtered by printable type, labeled, ordered, and target reflection.
func TestCovprintBuildView_Candidates(t *testing.T) {
	t.Parallel()

	p := &PrintPlugin{}
	ctx := context.Background()

	t.Run("NoCandidates", func(t *testing.T) {
		// With no printable notes the view must return an empty (non-nil) candidate list; failure would nil-panic the frontend picker.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Print", p)
		view, err := p.BuildView(ctx, d.DB, 0, noteID)
		if err != nil {
			t.Fatalf("BuildView: %v", err)
		}
		data, ok := view.(*ViewData)
		if !ok {
			t.Fatalf("view type = %T, want *ViewData", view)
		}
		if data.TargetNoteID != 0 {
			t.Fatalf("target_note_id = %d, want 0", data.TargetNoteID)
		}
		if data.Candidates == nil || len(data.Candidates) != 0 {
			t.Fatalf("candidates = %#v, want non-nil empty slice", data.Candidates)
		}
	})

	t.Run("OnlyPrintableTypesListedAndLabeled", func(t *testing.T) {
		// Only notes of printable types (recipe) may be candidates, labeled with the friendly type name and ordered by title; failure would offer unprintable notes or confuse the picker.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Print", p)
		covprintInsertNote(t, d, "Zebra cake", "recipe")
		covprintInsertNote(t, d, "Apple pie", "recipe")
		covprintInsertNote(t, d, "Plain note", "standard")
		covprintInsertNote(t, d, "A task", "task")

		view, err := p.BuildView(ctx, d.DB, 0, noteID)
		if err != nil {
			t.Fatalf("BuildView: %v", err)
		}
		data := view.(*ViewData)
		want := []Candidate{
			{Title: "Apple pie", Type: "recipe", TypeLabel: "Recipe"},
			{Title: "Zebra cake", Type: "recipe", TypeLabel: "Recipe"},
		}
		got := make([]Candidate, 0, len(data.Candidates))
		for _, c := range data.Candidates {
			got = append(got, Candidate{Title: c.Title, Type: c.Type, TypeLabel: c.TypeLabel})
		}
		if diff := cmp.Diff(want, got, cmpopts.EquateEmpty()); diff != "" {
			t.Fatalf("candidates mismatch (-want +got):\n%s", diff)
		}
		for _, c := range data.Candidates {
			if c.NoteID <= 0 {
				t.Fatalf("candidate %+v has no note id", c)
			}
		}
	})

	t.Run("ReflectsSavedTarget", func(t *testing.T) {
		// The view must echo the persisted target_note_id so the frontend can preselect it; failure would desync picker from config.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Print", p)
		targetID := covprintInsertNote(t, d, "Soup", "recipe")

		tx, err := d.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		payload, err := json.Marshal(Config{TargetNoteID: targetID})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if err := p.SaveConfig(ctx, tx, 0, noteID, payload); err != nil {
			_ = tx.Rollback()
			t.Fatalf("SaveConfig: %v", err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("commit: %v", err)
		}

		view, err := p.BuildView(ctx, d.DB, 0, noteID)
		if err != nil {
			t.Fatalf("BuildView: %v", err)
		}
		data := view.(*ViewData)
		if data.TargetNoteID != targetID {
			t.Fatalf("target_note_id = %d, want %d", data.TargetNoteID, targetID)
		}
		if len(data.Candidates) != 1 || data.Candidates[0].NoteID != targetID {
			t.Fatalf("candidates = %+v, want the recipe note %d", data.Candidates, targetID)
		}
	})

	t.Run("ConfigLoadFailurePropagates", func(t *testing.T) {
		// A dropped target table must fail the view; failure would render a silent default over corrupt state.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Print", p)
		if _, err := d.Exec(`DROP TABLE ct_print_target`); err != nil {
			t.Fatalf("drop table: %v", err)
		}
		if _, err := p.BuildView(ctx, d.DB, 0, noteID); err == nil {
			t.Fatal("BuildView with dropped ct_print_target = nil, want error")
		}
	})
}

// TestCovprintBuildView_PrintableTypesEdges covers the BuildView branches that
// depend on the printableTypes registry contents.
func TestCovprintBuildView_PrintableTypesEdges(t *testing.T) {
	// NOTE: no t.Parallel — these tests mutate the package-level printableTypes registry.
	p := &PrintPlugin{}
	ctx := context.Background()

	t.Run("EmptyRegistrySkipsCandidateQuery", func(t *testing.T) {
		// With no printable types registered, BuildView must skip the candidate query and return an empty list; failure would generate invalid SQL ("IN ()").
		restore := printableTypes
		printableTypes = map[string]string{}
		t.Cleanup(func() { printableTypes = restore })

		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Print", p)
		covprintInsertNote(t, d, "Soup", "recipe")

		view, err := p.BuildView(ctx, d.DB, 0, noteID)
		if err != nil {
			t.Fatalf("BuildView: %v", err)
		}
		data := view.(*ViewData)
		if len(data.Candidates) != 0 {
			t.Fatalf("candidates = %+v, want empty with no printable types registered", data.Candidates)
		}
	})

	t.Run("EmptyLabelFallsBackToTypeName", func(t *testing.T) {
		// A printable type with an empty label must fall back to the raw type name; failure would render blank labels in the picker.
		restore := printableTypes
		printableTypes = map[string]string{"recipe": "Recipe", "custom": ""}
		t.Cleanup(func() { printableTypes = restore })

		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Print", p)
		covprintInsertNote(t, d, "Custom note", "custom")

		view, err := p.BuildView(ctx, d.DB, 0, noteID)
		if err != nil {
			t.Fatalf("BuildView: %v", err)
		}
		data := view.(*ViewData)
		if len(data.Candidates) != 1 {
			t.Fatalf("candidates = %+v, want 1", data.Candidates)
		}
		if data.Candidates[0].TypeLabel != "custom" {
			t.Fatalf("type_label = %q, want fallback %q", data.Candidates[0].TypeLabel, "custom")
		}
	})
}

// TestCovprintHandleAction_Dispatch covers the routing branches of HandleAction.
func TestCovprintHandleAction_Dispatch(t *testing.T) {
	t.Parallel()

	p := &PrintPlugin{}
	ctx := context.Background()

	t.Run("NilDBGuarded", func(t *testing.T) {
		// The print action must refuse a nil DB instead of panicking.
		if _, err := p.HandleAction(ctx, nil, 0, 1, "print", nil); err == nil {
			t.Fatal("HandleAction(print) with nil db = nil error, want error")
		}
	})

	t.Run("UnknownActionSentinel", func(t *testing.T) {
		// Unknown actions must wrap notetype.ErrUnknownAction so the server maps them to 404.
		_, err := p.HandleAction(ctx, nil, 0, 1, "no_such_action", nil)
		if !errors.Is(err, notetype.ErrUnknownAction) {
			t.Fatalf("error = %v, want errors.Is(err, ErrUnknownAction)", err)
		}
	})
}
