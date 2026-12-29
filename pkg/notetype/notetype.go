// Package notetype defines the plugin interface for custom note types.
// Each note type (recipe, checklist, index, etc.) implements Plugin
// and registers itself via Register() so the server can route requests to it.
package notetype

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/internal/llm"
)

// CronJob describes a background task registered by a plugin.
// Schedule is a simple interval expression ("@every 15m", "@hourly",
// "@daily"); empty means the job only runs on demand (ad-hoc).
//
// Task receives a context (cancelled when the run is cancelled, times
// out, or the server shuts down) and a RunContext carrying the DB
// handle, the run payload, and the live Progress reporter. It returns a
// human-readable result summary and an error.
type CronJob struct {
	Name string
	// Schedule: "@every 15m" / "@hourly" / "@daily"; "" = ad-hoc only.
	Schedule string
	// Priority: jobs.PriorityHigh runs on the dedicated fast worker
	// lane so interactive work never queues behind bulk jobs.
	// Default jobs.PriorityNormal.
	Priority int
	// MaxParallel caps concurrently running runs of this definition
	// (<=0 → 1).
	MaxParallel int
	// Timeout is a hard wall-clock cap per run; 0 = none.
	Timeout time.Duration
	// MaxRetries is the number of automatic retries (with backoff)
	// after an error; 0 = none.
	MaxRetries int
	// Task executes one run.
	Task jobs.TaskFunc
}

// SchemaDB is the database surface available while initializing a plugin
// schema. Both *sql.DB and *sql.Tx implement it, so schema initialization can
// run directly or as part of a migration transaction without changing plugin
// SQL.
type SchemaDB interface {
	Exec(query string, args ...any) (sql.Result, error)
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Plugin is the required base interface that every note type must implement.
//
// Lifecycle:
//  1. InitSchema creates plugin tables when the server applies the plugin's
//     current schema version.
//  2. Manifest provides static metadata (label, icon, editor/viewer modes, capabilities, actions).
//  3. Config is persisted/loaded/validated via the optional ConfigValidator, ConfigSaver, ConfigLoader interfaces.
//  4. View data is computed via the optional ViewBuilder interface.
//  5. Actions are dispatched via the optional ActionHandler interface.
//  6. CronJobs returns optional background tasks (e.g., generating grocery lists).
type Plugin interface {
	// ID returns a short, unique identifier for this plugin (e.g. "recipe").
	ID() string

	// InitSchema creates or upgrades plugin-specific tables in the database.
	// Table names MUST be prefixed: ct_{pluginID}_
	// The server calls it when applying a new plugin schema version. Implementations
	// must be idempotent because existing databases are adopted into the version
	// ledger with their current schema.
	InitSchema(db SchemaDB) error

	// Manifest returns static metadata about this note type.
	Manifest() Manifest

	// CronJobs returns any background cron jobs this plugin needs.
	// Jobs are registered by the server and run on a shared scheduler.
	CronJobs() []CronJob
}

// Registry holds all active plugins, keyed by their ID().
var Registry = make(map[string]Plugin)

// Register adds a plugin to the global registry.
// Plugins typically call this from their init() function.
func Register(p Plugin) {
	Registry[p.ID()] = p
}

// SnapshotRegistry returns a shallow plugin-map snapshot for explicit server
// dependency injection. Plugin instances are shared; the map itself can be
// changed without altering the process-wide registry.
func SnapshotRegistry() map[string]Plugin {
	snapshot := make(map[string]Plugin, len(Registry))
	for id, plugin := range Registry {
		snapshot[id] = plugin
	}
	return snapshot
}

// --- Config/view/action interfaces ---

// EditorMeta describes the editing experience for a note type.
type EditorMeta struct {
	Mode   string          `json:"mode"`
	Schema json.RawMessage `json:"schema,omitempty"`
}

// ViewerMeta describes the read-only display for a note type.
type ViewerMeta struct {
	Mode string `json:"mode"`
}

// ActionMeta describes a single plugin action (RPC endpoint).
type ActionMeta struct {
	ID              string          `json:"id"`
	Label           string          `json:"label"`
	Description     string          `json:"description,omitempty"`
	ParamsSchema    json.RawMessage `json:"params_schema,omitempty"`
	Dangerous       bool            `json:"dangerous"`
	RefreshStrategy string          `json:"refresh_strategy"`
	SuccessMessage  string          `json:"success_message,omitempty"`
}

// Manifest holds static metadata about a note type.
type Manifest struct {
	ID            string          `json:"id"`
	Label         string          `json:"label"`
	Description   string          `json:"description,omitempty"`
	Icon          string          `json:"icon,omitempty"`
	Category      string          `json:"category,omitempty"`
	SortOrder     int             `json:"sort_order"`
	DefaultConfig json.RawMessage `json:"default_config,omitempty"`
	Editor        EditorMeta      `json:"editor"`
	Viewer        ViewerMeta      `json:"viewer"`
	Actions       []ActionMeta    `json:"actions,omitempty"`
	HasConfig     bool            `json:"has_config"`
	HasView       bool            `json:"has_view"`
	HasActions    bool            `json:"has_actions"`

	// Singleton marks a note type of which at most ONE note may exist in
	// the whole app (e.g. llm_inferencer — one global LLM provider
	// configuration). The server rejects creating or switching to a second
	// note of the type with a 400, and the frontend type pickers hide the
	// type once an instance exists.
	Singleton bool `json:"singleton,omitempty"`
}

// ConfigValidator validates configuration payload before saving.
type ConfigValidator interface {
	ValidateConfig(config json.RawMessage) error
}

// ConfigSaver persists plugin configuration within a transaction.
type ConfigSaver interface {
	SaveConfig(ctx context.Context, tx *sql.Tx, userID int, noteID int64, config json.RawMessage) error
}

// ConfigLoader retrieves plugin configuration as raw JSON.
type ConfigLoader interface {
	LoadConfig(ctx context.Context, db *sql.DB, userID int, noteID int64) (json.RawMessage, error)
}

// ViewBuilder builds a dynamic, computed view of a note's data.
type ViewBuilder interface {
	BuildView(ctx context.Context, db *sql.DB, userID int, noteID int64) (any, error)
}

// ActionHandler dispatches a named plugin action and returns the result.
type ActionHandler interface {
	HandleAction(ctx context.Context, db *sql.DB, userID int, noteID int64, actionID string, params json.RawMessage) (any, error)
}

// JobEnqueuer is implemented by plugins whose actions need to schedule
// background jobs. The server injects the job manager's Enqueue function at
// startup; plugins call the injected function with a pluginID/jobName the
// server has registered as an ad-hoc job.
type JobEnqueuer interface {
	SetJobEnqueueFunc(fn func(pluginID, jobName string, payload []byte) (int64, error))
}

// ProgressReporter is implemented by plugins that stream live progress for
// long-running background work (the rss reader's LLM evaluation drain, for
// example). The server injects a broadcast function at startup; the plugin
// may call it from job/task code with an arbitrary JSON payload, which is
// broadcast to the user's websocket connections as a `plugin.progress` live
// message carrying the plugin id. The injected function is safe for
// concurrent use, never blocks, and swallows its own errors — callers
// should still guard against the nil pre-injection zero value.
type ProgressReporter interface {
	SetProgressFunc(fn func(payload json.RawMessage))
}

// CallStatsRecorder is implemented by plugins that persist the app's LLM
// chat-call statistics (tokens, routing, latency — llm_inferencer). The
// server injects the app database at startup via SetCallStatsDB and attaches
// RecordCall to directly constructed clients through
// llm.CallStatsRecorderSetter. Resolved clients use an explicitly owned
// DB-backed recorder instead. RecordCall must tolerate concurrent calls,
// never block the transport, swallow its own errors, and never panic.
type CallStatsRecorder interface {
	SetCallStatsDB(db *sql.DB)
	RecordCall(stats llm.CallStats)
}

// ErrUnknownAction is returned by ActionHandler when the requested action is not recognised.
// The server translates this to HTTP 404.
var ErrUnknownAction = errors.New("unknown action")

// BadRequestError indicates that the caller supplied invalid action input.
// The server translates this to HTTP 400 and returns the message verbatim.
type BadRequestError struct {
	Message string
}

func (e *BadRequestError) Error() string {
	if e == nil {
		return "bad request"
	}
	return e.Message
}

// ValidatePlugin checks that a plugin's implementation matches its declared capabilities.
// Returns nil if the plugin is valid, or an error describing the inconsistency.
func ValidatePlugin(p Plugin) error {
	m := p.Manifest()

	if m.HasConfig {
		if _, ok := p.(ConfigValidator); !ok {
			return fmt.Errorf("plugin %q: HasConfig=true but does not implement ConfigValidator", p.ID())
		}
		if _, ok := p.(ConfigSaver); !ok {
			return fmt.Errorf("plugin %q: HasConfig=true but does not implement ConfigSaver", p.ID())
		}
		if _, ok := p.(ConfigLoader); !ok {
			return fmt.Errorf("plugin %q: HasConfig=true but does not implement ConfigLoader", p.ID())
		}
	}

	if m.HasView {
		if _, ok := p.(ViewBuilder); !ok {
			return fmt.Errorf("plugin %q: HasView=true but does not implement ViewBuilder", p.ID())
		}
	}

	if m.HasActions {
		if _, ok := p.(ActionHandler); !ok {
			return fmt.Errorf("plugin %q: HasActions=true but does not implement ActionHandler", p.ID())
		}
		if len(m.Actions) == 0 {
			return fmt.Errorf("plugin %q: HasActions=true but Actions list is empty", p.ID())
		}
	}

	if len(m.Actions) > 0 && !m.HasActions {
		return fmt.Errorf("plugin %q: HasActions=false but Actions list is non-empty", p.ID())
	}

	if m.Editor.Mode == "schema" && len(m.Editor.Schema) == 0 {
		return fmt.Errorf("plugin %q: Editor.Mode is 'schema' but Editor.Schema is empty", p.ID())
	}

	return nil
}

// ExecAddColumn runs a best-effort "ALTER TABLE ... ADD COLUMN" migration.
// The expected failure is "duplicate column name" (the column already exists
// on newer databases); it is ignored. Any other error is returned so real
// migration problems (corrupt schema, disk failure, typo) are not silently
// swallowed by InitSchema.
func ExecAddColumn(db SchemaDB, stmt string) error {
	if _, err := db.Exec(stmt); err != nil {
		if !strings.Contains(err.Error(), "duplicate column name") {
			return err
		}
	}
	return nil
}
