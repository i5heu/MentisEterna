// Package mastodon implements the "mastodon" note type: a minimal Mastodon
// client inside a note — post statuses and read notifications, nothing more.
//
// Login is OAuth-ONLY (authorization-code flow): the start_oauth action
// registers the app on the instance and returns the authorize URL, which the
// frontend opens in a NEW TAB; the instance redirects back to the app origin
// + /oauth/mastodon/callback, where internal/server finishes the login and
// renders a completion page in that tab while the original tab polls for the
// stored token. The token lives only in ct_mastodon_config.access_token — it
// is never returned to the client — and the clear_token action ("Disconnect")
// removes it. Fetched notifications are persisted in
// ct_mastodon_notifications so the note's view never needs the network; a
// cron job (and the refresh_notifications action) keep them fresh.
//
// The note type is a SINGLETON: at most one mastodon note may exist in the
// whole app (enforced on create and on type changes by the server) — the app
// logo in the sidebar opens it.
package mastodon

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/pkg/notetype"
)

// PluginID is the mastodon note type.
const PluginID = "mastodon"

// Visibility values accepted by the Mastodon posting API.
const (
	VisibilityPublic   = "public"
	VisibilityUnlisted = "unlisted"
	VisibilityPrivate  = "private"
	VisibilityDirect   = "direct"
)

// DefaultVisibility is used when a post carries no explicit visibility.
const DefaultVisibility = VisibilityPublic

func init() {
	notetype.Register(&Plugin{})
}

// Plugin is the "mastodon" note type.
type Plugin struct{}

// ID implements notetype.Plugin.
func (p *Plugin) ID() string { return PluginID }

// InitSchema creates the plugin tables. Both cascade away with their note.
func (p *Plugin) InitSchema(db notetype.SchemaDB) error {
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS ct_mastodon_config (
			note_id        INTEGER PRIMARY KEY,
			instance       TEXT    NOT NULL DEFAULT '',
			access_token   TEXT    NOT NULL DEFAULT '',
			poll_minutes   INTEGER NOT NULL DEFAULT 15,
			client_name    TEXT    NOT NULL DEFAULT '',
			client_website TEXT    NOT NULL DEFAULT '',
			account_json   TEXT    NOT NULL DEFAULT '',
			last_refresh   TEXT    NOT NULL DEFAULT '',
			FOREIGN KEY(note_id) REFERENCES notes(id) ON DELETE CASCADE
		);

		CREATE TABLE IF NOT EXISTS ct_mastodon_notifications (
			note_id         INTEGER NOT NULL,
			notification_id TEXT    NOT NULL,
			type            TEXT    NOT NULL DEFAULT '',
			created_at      TEXT    NOT NULL DEFAULT '',
			acct            TEXT    NOT NULL DEFAULT '',
			display_name    TEXT    NOT NULL DEFAULT '',
			avatar_url      TEXT    NOT NULL DEFAULT '',
			account_url     TEXT    NOT NULL DEFAULT '',
			status_text     TEXT    NOT NULL DEFAULT '',
			status_url      TEXT    NOT NULL DEFAULT '',
			fetched_at      TEXT    NOT NULL DEFAULT '',
			PRIMARY KEY (note_id, notification_id),
			FOREIGN KEY(note_id) REFERENCES notes(id) ON DELETE CASCADE
		);

		CREATE INDEX IF NOT EXISTS idx_ct_mastodon_notifications_note
			ON ct_mastodon_notifications(note_id, created_at DESC);

		CREATE TABLE IF NOT EXISTS ct_mastodon_oauth (
			note_id       INTEGER PRIMARY KEY,
			instance      TEXT    NOT NULL DEFAULT '',
			client_id     TEXT    NOT NULL DEFAULT '',
			client_secret TEXT    NOT NULL DEFAULT '',
			redirect_uri  TEXT    NOT NULL DEFAULT '',
			state         TEXT    NOT NULL DEFAULT '',
			created_at    TEXT    NOT NULL DEFAULT '',
			FOREIGN KEY(note_id) REFERENCES notes(id) ON DELETE CASCADE
		);

		CREATE UNIQUE INDEX IF NOT EXISTS idx_ct_mastodon_oauth_state
			ON ct_mastodon_oauth(state);
	`); err != nil {
		return err
	}
	// Databases created before the customizable client_name: CREATE TABLE
	// IF NOT EXISTS never alters an existing table, so add the column
	// explicitly (idempotent — checked via the pragma first).
	if err := ensureConfigColumns(db); err != nil {
		return err
	}
	return nil
}

// ensureConfigColumns migrates an existing ct_mastodon_config table to the
// current shape. Runs on every startup; each missing column is added only
// when absent.
func ensureConfigColumns(db notetype.SchemaDB) error {
	migrations := []struct {
		column string
		ddl    string
	}{
		{"client_name", `ALTER TABLE ct_mastodon_config ADD COLUMN client_name TEXT NOT NULL DEFAULT ''`},
		{"client_website", `ALTER TABLE ct_mastodon_config ADD COLUMN client_website TEXT NOT NULL DEFAULT ''`},
	}
	for _, m := range migrations {
		has, err := tableHasColumn(db, "ct_mastodon_config", m.column)
		if err != nil {
			return fmt.Errorf("mastodon: schema check %s: %w", m.column, err)
		}
		if has {
			continue
		}
		if _, err := db.Exec(m.ddl); err != nil {
			return fmt.Errorf("mastodon: migrate ct_mastodon_config.%s: %w", m.column, err)
		}
	}
	return nil
}

// tableHasColumn reports whether the given SQLite table already has the
// named column (via the pragma_table_info table-valued function).
func tableHasColumn(db notetype.SchemaDB, table, column string) (bool, error) {
	rows, err := db.Query(`SELECT 1 FROM pragma_table_info(?) WHERE name = ?`, table, column)
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()
	if rows.Next() {
		return true, nil
	}
	return false, rows.Err()
}

// Manifest implements notetype.Plugin.
func (p *Plugin) Manifest() notetype.Manifest {
	return notetype.Manifest{
		ID:          PluginID,
		Label:       "Mastodon",
		Description: "Minimal Mastodon client: post statuses and read your notifications. Login is OAuth-only — the button opens the instance's authorize page in a new tab; the token is stored automatically and never shown. Only ONE Mastodon note can exist",
		Category:    "Tools",
		SortOrder:   530,
		DefaultConfig: json.RawMessage(`{
			"instance": "",
			"access_token_set": false,
			"poll_minutes": 15,
			"client_name": "",
			"client_website": ""
		}`),
		Editor: notetype.EditorMeta{Mode: "custom"},
		Viewer: notetype.ViewerMeta{Mode: "custom"},
		Actions: []notetype.ActionMeta{
			{
				ID:          "post_status",
				Label:       "Post",
				Description: "Publish a status toot to the instance",
				ParamsSchema: json.RawMessage(`{
					"type": "object",
					"properties": {
						"status": {"type": "string"},
						"visibility": {"type": "string", "enum": ["public", "unlisted", "private", "direct"]}
					},
					"required": ["status"]
				}`),
				Dangerous:       false,
				RefreshStrategy: "none",
				SuccessMessage:  "Posted",
			},
			{
				ID:          "refresh_notifications",
				Label:       "Refresh Notifications",
				Description: "Fetch the latest notifications from the instance into the note",
				ParamsSchema: json.RawMessage(`{
					"type": "object",
					"properties": {},
					"required": []
				}`),
				Dangerous:       false,
				RefreshStrategy: "reload_view",
				SuccessMessage:  "Notifications refreshed",
			},
			{
				ID:          "test_connection",
				Label:       "Test Connection",
				Description: "Verify the instance and access token against the Mastodon API (account lookup)",
				ParamsSchema: json.RawMessage(`{
					"type": "object",
					"properties": {},
					"required": []
				}`),
				Dangerous:       false,
				RefreshStrategy: "reload_view",
				SuccessMessage:  "Connected",
			},
			{
				ID:          "start_oauth",
				Label:       "Login with Mastodon (OAuth)",
				Description: "Register the app on the instance and return the authorize URL the browser navigates to (authorization-code flow; the callback lands on /oauth/mastodon/callback)",
				ParamsSchema: json.RawMessage(`{
					"type": "object",
					"properties": {
						"instance": {"type": "string"},
						"redirect_base": {"type": "string", "description": "Ignored: the redirect base is derived from [server] public_base_url only (audit L-9). Set public_base_url before connecting."}
					}
				}`),
				Dangerous:       false,
				RefreshStrategy: "none",
				SuccessMessage:  "Redirecting to the instance…",
			},
			{
				ID:          "clear_token",
				Label:       "Disconnect",
				Description: "Remove the stored OAuth access token (disconnect the account)",
				ParamsSchema: json.RawMessage(`{
					"type": "object",
					"properties": {},
					"required": []
				}`),
				Dangerous:       false,
				RefreshStrategy: "reload_view",
				SuccessMessage:  "Access token cleared",
			},
		},
		HasConfig:  true,
		HasView:    true,
		HasActions: true,
		Singleton:  true,
	}
}

// CronJobs implements notetype.Plugin: one periodic refresh that pulls the
// latest notifications for every configured mastodon note. Per-note
// poll_minutes (in the config) throttle the refresh; a payload
// {"note_id":N,"force":true} refreshes exactly that note regardless of the
// throttle.
func (p *Plugin) CronJobs() []notetype.CronJob {
	return []notetype.CronJob{
		{
			Name:     "refresh_notifications",
			Schedule: "@every 15m",
			Timeout:  2 * time.Minute,
			Task: func(ctx context.Context, rt *jobs.RunContext) (string, error) {
				n, err := refreshDueNotes(ctx, rt.DB, rt.Payload)
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("refreshed notifications for %d mastodon notes", n), nil
			},
		},
	}
}

// validVisibility reports whether a visibility value is one of the four
// Mastodon posting visibilities.
func validVisibility(v string) bool {
	switch v {
	case VisibilityPublic, VisibilityUnlisted, VisibilityPrivate, VisibilityDirect:
		return true
	}
	return false
}
