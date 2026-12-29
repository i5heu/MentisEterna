package notetype_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/i5heu/MentisEterna/pkg/notetype"
)

// Fakes for the pkg/notetype root-package tests. All helpers carry the
// covnt_ prefix. The fakes implement selectable subsets of the optional
// capability interfaces so ValidatePlugin / HasConfig / HasView / HasActions
// can be exercised for every declared-vs-implemented combination.

// covntBase implements only the required Plugin interface.
type covntBase struct {
	id       string
	manifest notetype.Manifest
}

func (p *covntBase) ID() string                   { return p.id }
func (p *covntBase) InitSchema(db notetype.SchemaDB) error { return nil }
func (p *covntBase) Manifest() notetype.Manifest  { return p.manifest }
func (p *covntBase) CronJobs() []notetype.CronJob { return nil }

// covntValidator adds ConfigValidator only.
type covntValidator struct {
	covntBase
}

func (p *covntValidator) ValidateConfig(config json.RawMessage) error { return nil }

// covntSaver adds ConfigSaver only.
type covntSaver struct {
	covntBase
}

func (p *covntSaver) SaveConfig(ctx context.Context, tx *sql.Tx, userID int, noteID int64, config json.RawMessage) error {
	return nil
}

// covntValidatorSaver implements ConfigValidator + ConfigSaver (but no
// ConfigLoader) — exactly what HasConfig() requires.
type covntValidatorSaver struct {
	covntBase
}

func (p *covntValidatorSaver) ValidateConfig(config json.RawMessage) error { return nil }
func (p *covntValidatorSaver) SaveConfig(ctx context.Context, tx *sql.Tx, userID int, noteID int64, config json.RawMessage) error {
	return nil
}

// covntFullConfig implements the complete config triple.
type covntFullConfig struct {
	covntBase
}

func (p *covntFullConfig) ValidateConfig(config json.RawMessage) error { return nil }
func (p *covntFullConfig) SaveConfig(ctx context.Context, tx *sql.Tx, userID int, noteID int64, config json.RawMessage) error {
	return nil
}
func (p *covntFullConfig) LoadConfig(ctx context.Context, db *sql.DB, userID int, noteID int64) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

// covntView adds ViewBuilder only.
type covntView struct {
	covntBase
}

func (p *covntView) BuildView(ctx context.Context, db *sql.DB, userID int, noteID int64) (any, error) {
	return map[string]any{}, nil
}

// covntActions adds ActionHandler only.
type covntActions struct {
	covntBase
}

func (p *covntActions) HandleAction(ctx context.Context, db *sql.DB, userID int, noteID int64, actionID string, params json.RawMessage) (any, error) {
	return nil, nil
}

// covntFull implements every optional interface.
type covntFull struct {
	covntBase
}

func (p *covntFull) ValidateConfig(config json.RawMessage) error { return nil }
func (p *covntFull) SaveConfig(ctx context.Context, tx *sql.Tx, userID int, noteID int64, config json.RawMessage) error {
	return nil
}
func (p *covntFull) LoadConfig(ctx context.Context, db *sql.DB, userID int, noteID int64) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (p *covntFull) BuildView(ctx context.Context, db *sql.DB, userID int, noteID int64) (any, error) {
	return map[string]any{}, nil
}
func (p *covntFull) HandleAction(ctx context.Context, db *sql.DB, userID int, noteID int64, actionID string, params json.RawMessage) (any, error) {
	return nil, nil
}

// covntNewBase returns a base plugin with a valid default manifest.
func covntNewBase(id string) *covntBase {
	return &covntBase{
		id: id,
		manifest: notetype.Manifest{
			ID:     id,
			Label:  "Covnt " + id,
			Editor: notetype.EditorMeta{Mode: "none"},
			Viewer: notetype.ViewerMeta{Mode: "none"},
		},
	}
}

// covntRegister registers p for the duration of the test and removes it
// afterwards so the global registry stays hermetic between tests.
func covntRegister(t *testing.T, p notetype.Plugin) {
	t.Helper()
	notetype.Register(p)
	t.Cleanup(func() { delete(notetype.Registry, p.ID()) })
}
