package index

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
)

// TestCovidxValidateConfig_Table exercises every validation branch of
// ValidateConfig.
func TestCovidxValidateConfig_Table(t *testing.T) {
	t.Parallel()

	p := &IndexPlugin{}
	cases := map[string]struct {
		payload string
		wantErr bool
	}{
		// Empty payload must be accepted for fresh notes; failure would block note creation.
		"empty payload accepted": {payload: "", wantErr: false},
		// Empty object must be accepted (mode unset).
		"empty object accepted": {payload: `{}`, wantErr: false},
		// Malformed JSON must be rejected; failure would persist corrupt config.
		"malformed json rejected": {payload: `{"mode":`, wantErr: true},
		// Wrong field type must be rejected.
		"wrong field type rejected": {payload: `{"mode":42}`, wantErr: true},
		// Empty mode is allowed (unset → defaulted at save).
		"empty mode accepted": {payload: `{"mode":""}`, wantErr: false},
		// Both documented modes must be accepted.
		"global mode accepted": {payload: `{"mode":"global"}`, wantErr: false},
		"local mode accepted":  {payload: `{"mode":"local"}`, wantErr: false},
		// Unknown mode must be rejected; failure would store a mode no code path handles.
		"invalid mode rejected": {payload: `{"mode":"branch"}`, wantErr: true},
		// Mode matching is case-sensitive; failure would silently accept misspelled modes.
		"uppercase mode rejected": {payload: `{"mode":"Global"}`, wantErr: true},
		// selected_tags of the wrong type must be rejected.
		"wrong tags type rejected": {payload: `{"selected_tags":"alpha"}`, wantErr: true},
		// A full valid payload must be accepted.
		"full valid payload accepted": {payload: `{"mode":"local","selected_tags":["a","b"]}`, wantErr: false},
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

// TestCovidxSaveConfig_Edges covers normalization, defaults, upsert, and the
// error branches of SaveConfig.
func TestCovidxSaveConfig_Edges(t *testing.T) {
	t.Parallel()

	p := &IndexPlugin{}
	ctx := context.Background()

	t.Run("InvalidJSONFails", func(t *testing.T) {
		// Malformed JSON must abort before any write; failure would corrupt the stored row.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Index", p)
		tx, err := d.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback() }()
		if err := p.SaveConfig(ctx, tx, 0, noteID, json.RawMessage(`{"mode":`)); err == nil {
			t.Fatal("SaveConfig with malformed JSON = nil, want error")
		}
	})

	t.Run("AbortedTxFailsDelete", func(t *testing.T) {
		// A rolled-back transaction must fail at the DELETE; failure would report success for config never written.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Index", p)
		tx, err := d.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		if err := tx.Rollback(); err != nil {
			t.Fatalf("rollback: %v", err)
		}
		if err := p.SaveConfig(ctx, tx, 0, noteID, json.RawMessage(`{"mode":"global"}`)); err == nil {
			t.Fatal("SaveConfig on rolled-back tx = nil, want error")
		}
	})

	t.Run("ForeignKeyViolationFailsInsert", func(t *testing.T) {
		// Saving config for a nonexistent note must fail at the INSERT on the FK; failure would orphan config rows.
		d := plugintest.DB(t, p)
		tx, err := d.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback() }()
		if err := p.SaveConfig(ctx, tx, 0, 999999, json.RawMessage(`{"mode":"global"}`)); err == nil {
			t.Fatal("SaveConfig for nonexistent note = nil, want FK error")
		}
	})

	t.Run("EmptyConfigDefaultsToGlobal", func(t *testing.T) {
		// An empty payload must persist mode=global with no selected tags; failure would store an empty mode no query handles.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Index", p)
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
		var mode string
		if err := d.QueryRow(`SELECT mode FROM ct_index_config WHERE note_id = ?`, noteID).Scan(&mode); err != nil {
			t.Fatalf("scan: %v", err)
		}
		if mode != "global" {
			t.Fatalf("mode = %q, want global", mode)
		}
		// The behavioral contract: loading the saved empty config yields global mode and no selection.
		raw, err := p.LoadConfig(ctx, d.DB, 0, noteID)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		var got Payload
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if got.Mode != "global" || len(got.SelectedTags) != 0 {
			t.Fatalf("loaded = %+v, want global with no tags", got)
		}
	})

	t.Run("TagsAreNormalized", func(t *testing.T) {
		// Selected tags must be normalized (trimmed, #-stripped, lowercased, deduped) before storage; failure would store duplicate or mismatched tag names that never match real tags.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Index", p)
		tx, err := d.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		if err := p.SaveConfig(ctx, tx, 0, noteID, json.RawMessage(`{"mode":"local","selected_tags":[" #Foo ","foo","BAR","", "  "]}`)); err != nil {
			_ = tx.Rollback()
			t.Fatalf("SaveConfig: %v", err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("commit: %v", err)
		}
		var tagsJSON string
		if err := d.QueryRow(`SELECT selected_tags_json FROM ct_index_config WHERE note_id = ?`, noteID).Scan(&tagsJSON); err != nil {
			t.Fatalf("scan: %v", err)
		}
		var got []string
		if err := json.Unmarshal([]byte(tagsJSON), &got); err != nil {
			t.Fatalf("unmarshal stored tags: %v", err)
		}
		if diff := cmp.Diff([]string{"foo", "bar"}, got); diff != "" {
			t.Fatalf("stored tags mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("ResaveUpserts", func(t *testing.T) {
		// Saving twice must replace the row; failure would either error on the PK or leave stale config.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Index", p)
		save := func(payload string) {
			t.Helper()
			tx, err := d.Begin()
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = tx.Rollback() }()
			if err := p.SaveConfig(ctx, tx, 0, noteID, json.RawMessage(payload)); err != nil {
				t.Fatalf("SaveConfig: %v", err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatalf("commit: %v", err)
			}
		}
		save(`{"mode":"global"}`)
		save(`{"mode":"local","selected_tags":["x"]}`)

		raw, err := p.LoadConfig(ctx, d.DB, 0, noteID)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		var got Payload
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if got.Mode != "local" || len(got.SelectedTags) != 1 || got.SelectedTags[0] != "x" {
			t.Fatalf("loaded = %+v, want local/x after upsert", got)
		}
		var rowCount int
		if err := d.QueryRow(`SELECT COUNT(*) FROM ct_index_config WHERE note_id = ?`, noteID).Scan(&rowCount); err != nil {
			t.Fatalf("count: %v", err)
		}
		if rowCount != 1 {
			t.Fatalf("config rows = %d, want exactly 1", rowCount)
		}
	})
}

// TestCovidxLoadConfig_Edges covers the no-row default, corrupt stored JSON,
// and the database error path of LoadConfig.
func TestCovidxLoadConfig_Edges(t *testing.T) {
	t.Parallel()

	p := &IndexPlugin{}
	ctx := context.Background()

	t.Run("NoRowReturnsDefault", func(t *testing.T) {
		// A note that never saved config must load the global default; failure would break first-open.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Index", p)
		raw, err := p.LoadConfig(ctx, d.DB, 0, noteID)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		var got Payload
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if got.Mode != "global" || len(got.SelectedTags) != 0 {
			t.Fatalf("loaded = %+v, want global with no tags", got)
		}
	})

	t.Run("CorruptTagsJSONDegradesToEmpty", func(t *testing.T) {
		// A corrupted selected_tags_json must degrade to no selection instead of failing the load; failure would brick the note view over one bad row.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Index", p)
		if _, err := d.Exec(`INSERT INTO ct_index_config (note_id, mode, selected_tags_json) VALUES (?, 'local', 'not-json{')`, noteID); err != nil {
			t.Fatalf("seed corrupt row: %v", err)
		}
		raw, err := p.LoadConfig(ctx, d.DB, 0, noteID)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		var got Payload
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if got.Mode != "local" {
			t.Fatalf("mode = %q, want local (mode survives corrupt tags)", got.Mode)
		}
		if len(got.SelectedTags) != 0 {
			t.Fatalf("selected tags = %v, want empty after corruption", got.SelectedTags)
		}
	})

	t.Run("EmptyTagsJSONDegradesToEmpty", func(t *testing.T) {
		// An empty selected_tags_json string must load as no selection.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Index", p)
		if _, err := d.Exec(`INSERT INTO ct_index_config (note_id, mode, selected_tags_json) VALUES (?, 'global', '')`, noteID); err != nil {
			t.Fatalf("seed row: %v", err)
		}
		raw, err := p.LoadConfig(ctx, d.DB, 0, noteID)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		var got Payload
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if len(got.SelectedTags) != 0 {
			t.Fatalf("selected tags = %v, want empty", got.SelectedTags)
		}
	})

	t.Run("StoredTagsAreNormalizedOnLoad", func(t *testing.T) {
		// Legacy rows with unnormalized tag names must be normalized on load; failure would make stored selections miss real tags.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Index", p)
		if _, err := d.Exec(`INSERT INTO ct_index_config (note_id, mode, selected_tags_json) VALUES (?, 'global', '["#Foo"," foo ","FOO"]')`, noteID); err != nil {
			t.Fatalf("seed row: %v", err)
		}
		raw, err := p.LoadConfig(ctx, d.DB, 0, noteID)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		var got Payload
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if diff := cmp.Diff([]string{"foo"}, got.SelectedTags); diff != "" {
			t.Fatalf("loaded tags mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("MissingTableErrors", func(t *testing.T) {
		// A dropped config table must surface an error; failure would mask schema corruption.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Index", p)
		if _, err := d.Exec(`DROP TABLE ct_index_config`); err != nil {
			t.Fatalf("drop table: %v", err)
		}
		if _, err := p.LoadConfig(ctx, d.DB, 0, noteID); err == nil {
			t.Fatal("LoadConfig with dropped ct_index_config = nil, want error")
		}
	})
}
