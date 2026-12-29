package plugintest

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/pkg/notetype"
)

// This file defines the fake plugins used to exercise the harness itself.
// All helpers carry the covpt_ prefix so they cannot collide with other
// agents' files. The fakes follow the repo conventions: plugin tables use
// the ct_<pluginID>_ prefix and FOREIGN KEY(note_id) REFERENCES notes(id)
// ON DELETE CASCADE.

// covptFakePlugin is a configurable fake implementing the full capability
// set (config validator/saver/loader, view builder, action handler). Every
// behavior can be turned into an error path via the struct fields so the
// harness's failure branches can be exercised.
type covptFakePlugin struct {
	id       string
	manifest notetype.Manifest
	cronJobs []notetype.CronJob

	initSchemaErr error
	// initSchemaFailOnCall makes InitSchema fail from the Nth call onwards
	// (1-based) — exercises the harness's "second InitSchema" branch.
	initSchemaFailOnCall int
	initSchemaCalls      int
	validateErr          error
	saveErr              error
	loadErr              error
	// loadOverride, when non-nil, is returned by LoadConfig instead of the
	// persisted payload (simulates a store that returns corrupt data).
	loadOverride json.RawMessage
	view         any
	viewErr      error

	// actionCalls records HandleAction invocations (actionID order).
	actionCalls []string
	// savedPayloads records what SaveConfig persisted, keyed by noteID.
	savedPayloads map[int64]string
}

func covptNewFakePlugin(id string) *covptFakePlugin {
	return &covptFakePlugin{
		id: id,
		manifest: notetype.Manifest{
			ID:            id,
			Label:         "Covpt Fake " + id,
			DefaultConfig: json.RawMessage(`{"items":[]}`),
			Editor:        notetype.EditorMeta{Mode: "custom"},
			Viewer:        notetype.ViewerMeta{Mode: "custom"},
			HasConfig:     true,
			HasView:       true,
			HasActions:    true,
			Actions: []notetype.ActionMeta{
				{ID: "covpt_action_one", Label: "One", RefreshStrategy: "reload"},
				{ID: "covpt_action_two", Label: "Two", RefreshStrategy: "none",
					ParamsSchema: json.RawMessage(`{"type":"object"}`)},
			},
		},
		cronJobs: []notetype.CronJob{
			{
				Name:     id + "/covpt_noop",
				Schedule: "@every 15m",
				Task: func(ctx context.Context, rt *jobs.RunContext) (string, error) {
					return "ok", nil
				},
			},
		},
		view:          map[string]any{"kind": "covpt", "items": []any{}},
		savedPayloads: map[int64]string{},
	}
}

func (p *covptFakePlugin) ID() string { return p.id }

func (p *covptFakePlugin) InitSchema(db notetype.SchemaDB) error {
	p.initSchemaCalls++
	if p.initSchemaErr != nil {
		return p.initSchemaErr
	}
	if p.initSchemaFailOnCall > 0 && p.initSchemaCalls >= p.initSchemaFailOnCall {
		return fmt.Errorf("covpt: InitSchema failing from call %d", p.initSchemaFailOnCall)
	}
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS ct_` + p.id + `_config (
		note_id INTEGER PRIMARY KEY REFERENCES notes(id) ON DELETE CASCADE,
		payload TEXT NOT NULL DEFAULT ''
	)`)
	return err
}

func (p *covptFakePlugin) Manifest() notetype.Manifest { return p.manifest }

func (p *covptFakePlugin) CronJobs() []notetype.CronJob { return p.cronJobs }

func (p *covptFakePlugin) ValidateConfig(config json.RawMessage) error {
	if p.validateErr != nil {
		return p.validateErr
	}
	var v map[string]any
	if err := json.Unmarshal(config, &v); err != nil {
		return err
	}
	if _, ok := v["items"]; !ok {
		return errors.New("covpt: missing items key")
	}
	return nil
}

func (p *covptFakePlugin) SaveConfig(ctx context.Context, tx *sql.Tx, userID int, noteID int64, config json.RawMessage) error {
	if p.saveErr != nil {
		return p.saveErr
	}
	if _, err := tx.Exec(`DELETE FROM ct_`+p.id+`_config WHERE note_id = ?`, noteID); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO ct_`+p.id+`_config (note_id, payload) VALUES (?, ?)`, noteID, string(config)); err != nil {
		return err
	}
	p.savedPayloads[noteID] = string(config)
	return nil
}

func (p *covptFakePlugin) LoadConfig(ctx context.Context, db *sql.DB, userID int, noteID int64) (json.RawMessage, error) {
	if p.loadErr != nil {
		return nil, p.loadErr
	}
	if p.loadOverride != nil {
		return p.loadOverride, nil
	}
	var payload string
	if err := db.QueryRow(`SELECT payload FROM ct_`+p.id+`_config WHERE note_id = ?`, noteID).Scan(&payload); err != nil {
		return nil, err
	}
	return json.RawMessage(payload), nil
}

func (p *covptFakePlugin) BuildView(ctx context.Context, db *sql.DB, userID int, noteID int64) (any, error) {
	if p.viewErr != nil {
		return nil, p.viewErr
	}
	return p.view, nil
}

func (p *covptFakePlugin) HandleAction(ctx context.Context, db *sql.DB, userID int, noteID int64, actionID string, params json.RawMessage) (any, error) {
	p.actionCalls = append(p.actionCalls, actionID)
	return map[string]any{"action": actionID, "note_id": noteID}, nil
}

// covptMinimalPlugin implements only the base Plugin interface — no optional
// capabilities — to exercise the harness's skip branches.
type covptMinimalPlugin struct {
	id           string
	manifest     notetype.Manifest
	initSchemaEr error
}

func (p *covptMinimalPlugin) ID() string { return p.id }

func (p *covptMinimalPlugin) InitSchema(db notetype.SchemaDB) error {
	if p.initSchemaEr != nil {
		return p.initSchemaEr
	}
	return nil
}

func (p *covptMinimalPlugin) Manifest() notetype.Manifest {
	if p.manifest.ID == "" {
		return notetype.Manifest{
			ID:     p.id,
			Label:  "Covpt Minimal " + p.id,
			Editor: notetype.EditorMeta{Mode: "none"},
			Viewer: notetype.ViewerMeta{Mode: "none"},
		}
	}
	return p.manifest
}

func (p *covptMinimalPlugin) CronJobs() []notetype.CronJob { return nil }

// covptActionOnlyPlugin implements ActionHandler but declares no actions in
// its manifest — exercises the Action_Handler "no action metadata" skip.
type covptActionOnlyPlugin struct {
	covptMinimalPlugin
	calls int
}

func (p *covptActionOnlyPlugin) HandleAction(ctx context.Context, db *sql.DB, userID int, noteID int64, actionID string, params json.RawMessage) (any, error) {
	p.calls++
	return nil, nil
}

// covptRegisterPlugin registers p in the global notetype registry for the
// duration of the test and removes it afterwards, keeping the registry
// hermetic between scenarios (the harness's View_Builder iterates every
// registered plugin).
func covptRegisterPlugin(t *testing.T, p notetype.Plugin) {
	t.Helper()
	notetype.Register(p)
	t.Cleanup(func() { delete(notetype.Registry, p.ID()) })
}

// covptUnregister removes a registry key directly (for hand-crafted
// registry entries that do not key by plugin ID).
func covptUnregister(t *testing.T, key string) {
	t.Helper()
	t.Cleanup(func() { delete(notetype.Registry, key) })
}
