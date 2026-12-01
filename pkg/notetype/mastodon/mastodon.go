// Package mastodon implements the "mastodon" note type: a minimal Mastodon
// client inside a note — post statuses and read notifications, nothing more.
//
// The note's config carries the instance URL and an OAuth access token
// (write-only: stored in the plugin table, never returned to the client — an
// empty access_token on save keeps the stored one, the clear_token action
// removes it). Fetched notifications are persisted in
// ct_mastodon_notifications so the note's view never needs the network; a
// cron job (and the refresh_notifications action) keep them fresh.
//
// The note type is a SINGLETON: at most one mastodon note may exist in the
// whole app (enforced on create and on type changes by the server) — the app
// logo in the sidebar opens it.
package mastodon

import (
	"context"
	"database/sql"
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
func (p *Plugin) InitSchema(db *sql.DB) error {
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS ct_mastodon_config (
			note_id      INTEGER PRIMARY KEY,
			instance     TEXT    NOT NULL DEFAULT '',
			access_token TEXT    NOT NULL DEFAULT '',
			poll_minutes INTEGER NOT NULL DEFAULT 15,
			account_json TEXT    NOT NULL DEFAULT '',
			last_refresh TEXT    NOT NULL DEFAULT '',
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
	`); err != nil {
		return err
	}
	return nil
}

// Manifest implements notetype.Plugin.
func (p *Plugin) Manifest() notetype.Manifest {
	return notetype.Manifest{
		ID:          PluginID,
		Label:       "Mastodon",
		Description: "Minimal Mastodon client: post statuses and read your notifications. The access token is write-only and never shown again. Only ONE Mastodon note can exist",
		Category:    "Tools",
		SortOrder:   530,
		DefaultConfig: json.RawMessage(`{
			"instance": "",
			"access_token": "",
			"access_token_set": false,
			"poll_minutes": 15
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
				ID:          "clear_token",
				Label:       "Clear Stored Access Token",
				Description: "Remove the stored access token (write-only field: viewing never shows it)",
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
