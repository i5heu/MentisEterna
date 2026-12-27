package example

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
)

// covexDB opens the harness in-memory DB (notes + updates + plugin schema).
func covexDB(t *testing.T) *db.DB {
	t.Helper()
	return plugintest.DB(t, &ExamplePlugin{})
}

// covexSave runs the production SaveConfig write path inside a transaction.
func covexSave(t *testing.T, d *db.DB, noteID int64, payload string) error {
	t.Helper()
	tx, err := d.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	err = (&ExamplePlugin{}).SaveConfig(context.Background(), tx, 0, noteID, json.RawMessage(payload))
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	return nil
}

// TestCovexValidateConfigEdges pins the validation contract beyond the
// harness happy path: empty payloads are no-ops, malformed JSON fails, and
// every item must carry a non-empty label (the failure mode is a checklist
// row that renders as a blank line).
func TestCovexValidateConfigEdges(t *testing.T) {
	p := &ExamplePlugin{}
	cases := map[string]struct {
		payload string
		wantErr bool
	}{
		// An empty payload means "no config yet" — valid by contract.
		"empty payload": {payload: ``, wantErr: false},
		// No items key at all: a valid empty checklist.
		"empty object": {payload: `{}`, wantErr: false},
		// Explicit null items: same as empty.
		"null items": {payload: `{"items":null}`, wantErr: false},
		// The canonical shape with labels.
		"valid items": {payload: `{"items":[{"label":"a","checked":true}]}`, wantErr: false},
		// A blank label would render as an empty checklist row.
		"empty label": {payload: `{"items":[{"label":""}]}`, wantErr: true},
		// The offending item is reported by 1-based position.
		"second item empty label": {payload: `{"items":[{"label":"ok"},{"label":""}]}`, wantErr: true},
		// Malformed JSON must fail, not silently save nothing.
		"invalid json": {payload: `{"items":[`, wantErr: true},
		// Wrong type for items must fail loudly.
		"items not an array": {payload: `{"items":42}`, wantErr: true},
	}
	for name, tc := range cases {
		tc := tc
		t.Run(name, func(t *testing.T) {
			err := p.ValidateConfig(json.RawMessage(tc.payload))
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateConfig(%s) error = %v, wantErr %v", tc.payload, err, tc.wantErr)
			}
		})
	}

	// The error names the 1-based item position so the UI can point at it.
	err := p.ValidateConfig(json.RawMessage(`{"items":[{"label":"ok"},{"label":""}]}`))
	if err == nil || !strings.Contains(err.Error(), "item 2") {
		t.Fatalf("error must name the offending item position, got %v", err)
	}
}

// TestCovexSaveLoadRoundTrip pins the persist contract: items save and load
// in insertion order with checked flags intact, re-saving REPLACES the old
// rows (delete+insert, no duplicates), and a note without rows loads the
// canonical empty shape.
func TestCovexSaveLoadRoundTrip(t *testing.T) {
	d := covexDB(t)
	p := &ExamplePlugin{}
	ctx := context.Background()

	res, err := d.Exec(`INSERT INTO notes (title, type) VALUES ('List', 'example')`)
	if err != nil {
		t.Fatalf("insert note: %v", err)
	}
	noteID, _ := res.LastInsertId()

	// A note without any saved items loads the canonical empty shape —
	// never null, never an error (the harness round-trip relies on it).
	raw, err := p.LoadConfig(ctx, d.DB, 0, noteID)
	if err != nil {
		t.Fatalf("LoadConfig empty: %v", err)
	}
	var empty ExamplePayload
	if err := json.Unmarshal(raw, &empty); err != nil {
		t.Fatalf("unmarshal empty: %v", err)
	}
	if diff := cmp.Diff(ExamplePayload{Items: []ExampleItem{}}, empty); diff != "" {
		t.Errorf("empty load mismatch (-want +got):\n%s", diff)
	}

	want := ExamplePayload{Items: []ExampleItem{
		{Label: "Buy milk", Checked: false},
		{Label: "Walk dog", Checked: true},
		{Label: "Read", Checked: true},
	}}
	if err := covexSave(t, d, noteID, `{"items":[{"label":"Buy milk","checked":false},{"label":"Walk dog","checked":true},{"label":"Read","checked":true}]}`); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	raw, err = p.LoadConfig(ctx, d.DB, 0, noteID)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	var got ExamplePayload
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got.Items) != 3 {
		t.Fatalf("loaded %d items, want 3", len(got.Items))
	}
	for i, item := range got.Items {
		// Ids are assigned by the database; labels/flags must round-trip
		// in insertion order.
		if item.Label != want.Items[i].Label || item.Checked != want.Items[i].Checked {
			t.Errorf("item %d = %+v, want label %q checked %v", i, item, want.Items[i].Label, want.Items[i].Checked)
		}
		if item.ID <= 0 {
			t.Errorf("item %d has no database id: %+v", i, item)
		}
	}

	// Re-saving replaces: the old rows are deleted first, so the checklist
	// never accumulates duplicates across saves.
	if err := covexSave(t, d, noteID, `{"items":[{"label":"Only one","checked":true}]}`); err != nil {
		t.Fatalf("SaveConfig (replace): %v", err)
	}
	raw, err = p.LoadConfig(ctx, d.DB, 0, noteID)
	if err != nil {
		t.Fatalf("LoadConfig after replace: %v", err)
	}
	got = ExamplePayload{}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal after replace: %v", err)
	}
	if diff := cmp.Diff([]ExampleItem{{ID: got.Items[0].ID, Label: "Only one", Checked: true}}, got.Items); diff != "" {
		t.Errorf("replace mismatch (-want +got):\n%s", diff)
	}

	// Saving an empty item list clears the checklist.
	if err := covexSave(t, d, noteID, `{"items":[]}`); err != nil {
		t.Fatalf("SaveConfig (clear): %v", err)
	}
	raw, _ = p.LoadConfig(ctx, d.DB, 0, noteID)
	got = ExamplePayload{}
	_ = json.Unmarshal(raw, &got)
	if len(got.Items) != 0 {
		t.Errorf("cleared checklist still has %d items", len(got.Items))
	}
}

// TestCovexSaveConfigErrors pins the error paths: malformed JSON fails
// before anything is written, and a missing table surfaces as an error
// rather than a silent no-op save.
func TestCovexSaveConfigErrors(t *testing.T) {
	d := covexDB(t)
	res, err := d.Exec(`INSERT INTO notes (title, type) VALUES ('List', 'example')`)
	if err != nil {
		t.Fatalf("insert note: %v", err)
	}
	noteID, _ := res.LastInsertId()

	// Malformed JSON must fail (a wedged payload must not wipe the row).
	if err := covexSave(t, d, noteID, `{"items":[`); err == nil {
		t.Fatal("malformed JSON must fail SaveConfig")
	}

	// A dropped table surfaces the delete error.
	if _, err := d.Exec(`DROP TABLE ct_example_items`); err != nil {
		t.Fatalf("drop: %v", err)
	}
	if err := covexSave(t, d, noteID, `{"items":[{"label":"a"}]}`); err == nil {
		t.Fatal("SaveConfig against a dropped table must error")
	}
	// LoadConfig against the dropped table errors too (no silent empty).
	if _, err := (&ExamplePlugin{}).LoadConfig(context.Background(), d.DB, 0, noteID); err == nil {
		t.Fatal("LoadConfig against a dropped table must error")
	}
}

// TestCovexInitSchemaError pins that schema creation failures propagate
// (a closed database), instead of being swallowed.
func TestCovexInitSchemaError(t *testing.T) {
	d := covexDB(t)
	if err := d.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := (&ExamplePlugin{}).InitSchema(d.DB); err == nil {
		t.Fatal("InitSchema on a closed database must error")
	}
}

// TestCovexManifestContract pins the static metadata the server validates
// at startup: config capability declared together with its interfaces, no
// view/actions, and no cron jobs.
func TestCovexManifestContract(t *testing.T) {
	p := &ExamplePlugin{}
	m := p.Manifest()
	if m.ID != "example" || !m.HasConfig || m.HasView || m.HasActions {
		t.Errorf("manifest capability flags wrong: %+v", m)
	}
	if len(p.CronJobs()) != 0 {
		t.Error("example declares no cron jobs")
	}
	// The declared default config must itself validate.
	if err := p.ValidateConfig(m.DefaultConfig); err != nil {
		t.Errorf("default config does not validate: %v", err)
	}
}
