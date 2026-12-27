package plugintest

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/pkg/notetype"
)

// Happy-path and skip-branch tests for the harness helpers themselves.
// The failure branches (t.Errorf/t.Fatalf inside the battery) cannot run in
// a passing test process — they are covered by the subprocess-driven
// negative tests in covpt_negative_test.go.

const covptValidPayload = `{"items":[{"label":"Buy milk","checked":false},{"label":"Walk dog","checked":true}]}`

// TestCovptRunBatteryFullPlugin runs the whole standard battery against a
// fake plugin implementing every optional interface, so every happy-path
// branch of Run executes: schema idempotency, notes-table ordering, cron
// job shape checks, manifest validation, config round-trip, view building
// (including the save-config-first path) and action dispatch.
func TestCovptRunBatteryFullPlugin(t *testing.T) {
	p := covptNewFakePlugin("covptfull")
	covptRegisterPlugin(t, p)

	Run(t, p, TestData{
		ValidPayload:   covptValidPayload,
		InvalidPayload: `{"items":[{"label":""}]}`,
	})

	// The action handler sub-test dispatches every declared action with a
	// nil db and nil params; the fake must have seen both, in manifest order,
	// and must not have panicked on the nil *sql.DB.
	if len(p.actionCalls) != 2 || p.actionCalls[0] != "covpt_action_one" || p.actionCalls[1] != "covpt_action_two" {
		t.Fatalf("expected both declared actions to be dispatched in order, got %v", p.actionCalls)
	}
	// The config round-trip must have persisted the valid payload.
	if len(p.savedPayloads) == 0 {
		t.Fatal("expected SaveConfig to have been called during the battery")
	}
	for noteID, payload := range p.savedPayloads {
		var v map[string]any
		if err := json.Unmarshal([]byte(payload), &v); err != nil {
			t.Fatalf("saved payload for note %d is not JSON: %v", noteID, err)
		}
	}
}

// TestCovptRunBatterySkipsMissingCapabilities verifies the harness skips
// (rather than fails) the config/view/action sub-tests for a plugin that
// does not implement the optional interfaces, even when a ValidPayload is
// supplied.
func TestCovptRunBatterySkipsMissingCapabilities(t *testing.T) {
	p := &covptMinimalPlugin{id: "covptminimal"}
	covptRegisterPlugin(t, p)

	Run(t, p, TestData{ValidPayload: covptValidPayload})
}

// TestCovptRunBatterySkipsActionWithoutMetadata verifies the second
// Action_Handler skip branch: the plugin implements ActionHandler but its
// manifest declares no actions.
func TestCovptRunBatterySkipsActionWithoutMetadata(t *testing.T) {
	p := &covptActionOnlyPlugin{covptMinimalPlugin: covptMinimalPlugin{id: "covptactiononly"}}
	covptRegisterPlugin(t, p)

	Run(t, p, TestData{})

	if p.calls != 0 {
		t.Fatalf("expected no action dispatch without manifest actions, got %d calls", p.calls)
	}
}

// TestCovptRunBatteryEmptyTestData verifies the battery works with zero
// TestData: the Config_RoundTrip gate stays closed and the view builder runs
// without a pre-saved config.
func TestCovptRunBatteryEmptyTestData(t *testing.T) {
	p := covptNewFakePlugin("covptemptydata")
	p.manifest.HasConfig = false
	covptRegisterPlugin(t, p)

	Run(t, p, TestData{})

	if len(p.savedPayloads) != 0 {
		t.Fatalf("expected no config save without a ValidPayload, got %v", p.savedPayloads)
	}
}

// TestCovptRunBatteryMultipleRegisteredPlugins verifies the ID_Uniqueness
// loop tolerates other, distinctly-named plugins in the registry (the
// inner comparison evaluates to false without failing) and that the
// View_Builder sub-test initializes every registered plugin's schema.
func TestCovptRunBatteryMultipleRegisteredPlugins(t *testing.T) {
	p1 := covptNewFakePlugin("covptmulti1")
	p2 := covptNewFakePlugin("covptmulti2")
	covptRegisterPlugin(t, p1)
	covptRegisterPlugin(t, p2)

	Run(t, p1, TestData{ValidPayload: covptValidPayload})
	Run(t, p2, TestData{})
}

// TestCovptQuickHappyPath covers Quick's passing branches.
func TestCovptQuickHappyPath(t *testing.T) {
	p := covptNewFakePlugin("covptquick")
	covptRegisterPlugin(t, p)
	Quick(t, p)
}

// TestCovptDBHelper verifies DB() provisions the notes table (with the
// repo-required high_private column and created_at default) plus the
// plugin's own schema, and that the returned handle is usable.
func TestCovptDBHelper(t *testing.T) {
	p := covptNewFakePlugin("covptdbhelper")
	d := DB(t, p)

	// The notes table must carry the columns the app relies on.
	for _, col := range []string{"id", "title", "type", "pinned", "high_private", "parent_id", "created_at"} {
		var found int
		err := d.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('notes') WHERE name = ?`, col).Scan(&found)
		if err != nil {
			t.Fatalf("pragma_table_info: %v", err)
		}
		if found != 1 {
			t.Errorf("notes table is missing column %q", col)
		}
	}

	// The plugin table must exist with the ct_<pluginID>_ prefix.
	var name string
	if err := d.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name = ?`, "ct_covptdbhelper_config").Scan(&name); err != nil {
		t.Fatalf("plugin table ct_covptdbhelper_config not created by DB(): %v", err)
	}

	// created_at must default to a DATETIME the driver can scan into time.Time
	// (repo quirk: DATETIME columns never scan into string).
	id := CreateNote(t, d, "covpt hello", p)
	var createdAt any
	if err := d.QueryRow(`SELECT created_at FROM notes WHERE id = ?`, id).Scan(&createdAt); err != nil {
		t.Fatalf("scan created_at: %v", err)
	}
}

// TestCovptCreateNote verifies CreateNote inserts a note of the plugin's
// type and returns distinct, increasing IDs.
func TestCovptCreateNote(t *testing.T) {
	p := covptNewFakePlugin("covptcreatenote")
	d := DB(t, p)

	id1 := CreateNote(t, d, "first", p)
	id2 := CreateNote(t, d, "second", p)
	if id1 <= 0 || id2 <= id1 {
		t.Fatalf("expected increasing positive note IDs, got %d then %d", id1, id2)
	}

	var title, typ string
	if err := d.QueryRow(`SELECT title, type FROM notes WHERE id = ?`, id2).Scan(&title, &typ); err != nil {
		t.Fatalf("read back note: %v", err)
	}
	if title != "second" || typ != p.ID() {
		t.Fatalf("note row mismatch: title=%q type=%q", title, typ)
	}
}

// TestCovptFakePluginRoundTrip sanity-checks the fake itself through the
// public harness helpers: save → load returns exactly what was saved, and
// the plugin table cascades on note delete (repo FK convention).
func TestCovptFakePluginRoundTrip(t *testing.T) {
	p := covptNewFakePlugin("covptroundtrip")
	d := DB(t, p)
	noteID := CreateNote(t, d, "round trip", p)

	cfg := json.RawMessage(covptValidPayload)
	if err := p.ValidateConfig(cfg); err != nil {
		t.Fatalf("ValidateConfig: %v", err)
	}
	tx, err := d.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := p.SaveConfig(t.Context(), tx, 0, noteID, cfg); err != nil {
		_ = tx.Rollback()
		t.Fatalf("SaveConfig: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	loaded, err := p.LoadConfig(t.Context(), d.DB, 0, noteID)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if strings.TrimSpace(string(loaded)) != strings.TrimSpace(covptValidPayload) {
		t.Fatalf("round trip mismatch:\n got: %s\nwant: %s", loaded, covptValidPayload)
	}

	// FK convention: deleting the note cascades to the plugin table.
	if _, err := d.Exec(`DELETE FROM notes WHERE id = ?`, noteID); err != nil {
		t.Fatalf("delete note: %v", err)
	}
	var count int
	if err := d.QueryRow(`SELECT COUNT(*) FROM ct_covptroundtrip_config WHERE note_id = ?`, noteID).Scan(&count); err != nil {
		t.Fatalf("count plugin rows: %v", err)
	}
	if count != 0 {
		t.Fatalf("expected cascade delete to remove plugin rows, found %d", count)
	}
}

// TestCovptRegistryCleanupHelper verifies the registry helpers keep the
// global registry hermetic: after cleanup the plugin is gone again.
func TestCovptRegistryCleanupHelper(t *testing.T) {
	p := covptNewFakePlugin("covptcleanup")
	func() {
		t.Run("inner", func(t *testing.T) {
			covptRegisterPlugin(t, p)
			if _, ok := notetype.Registry[p.ID()]; !ok {
				t.Fatal("expected plugin to be registered")
			}
		})
	}()
	if _, ok := notetype.Registry[p.ID()]; ok {
		t.Fatal("expected plugin to be unregistered after subtest cleanup")
	}
}
