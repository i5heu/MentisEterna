package mastodon

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
)

// View is the computed view data for a mastodon note. It never contains the
// access token (access_token_set only) and never touches the network —
// notifications come from the local table, kept fresh by the cron job and
// the refresh action.
type View struct {
	Configured    bool           `json:"configured"`
	Instance      string         `json:"instance"`
	Account       *Account       `json:"account,omitempty"`
	PollMinutes   int            `json:"poll_minutes"`
	LastRefresh   string         `json:"last_refresh"`
	Notifications []Notification `json:"notifications"`
	Warnings      []string       `json:"warnings,omitempty"`
}

// BuildView implements notetype.ViewBuilder.
func (p *Plugin) BuildView(ctx context.Context, db *sql.DB, userID int, noteID int64) (any, error) {
	if db == nil {
		return View{PollMinutes: 15, Notifications: []Notification{}}, nil
	}

	view := View{PollMinutes: 15, Notifications: []Notification{}}

	// The note type is a singleton; more than one can only come from a
	// database created before the uniqueness rule. Surface it loudly.
	if n, err := countMastodonNotes(db); err == nil && n > 1 {
		view.Warnings = append(view.Warnings, fmt.Sprintf(
			"%d mastodon notes exist — the note type is limited to one per app; delete the extras", n))
	}

	row, ok, err := loadConfigRow(db, noteID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return view, nil
	}

	view.Instance = row.Instance
	view.PollMinutes = row.PollMinutes
	view.LastRefresh = row.LastRefresh
	view.Configured = row.Instance != "" && row.Token != ""
	if row.AccountJSON != "" {
		var acct Account
		if err := json.Unmarshal([]byte(row.AccountJSON), &acct); err == nil && acct.Acct != "" {
			view.Account = &acct
		}
	}

	notifications, err := loadNotifications(db, noteID)
	if err != nil {
		view.Warnings = append(view.Warnings, fmt.Sprintf("notifications unavailable: %v", err))
	} else {
		view.Notifications = notifications
	}
	return view, nil
}

// loadNotifications returns the stored notifications for a note, newest
// first (capped at notificationsCap — trimNotifications enforces it, the
// LIMIT is defense in depth).
func loadNotifications(db *sql.DB, noteID int64) ([]Notification, error) {
	rows, err := db.Query(`
		SELECT notification_id, type, created_at, acct, display_name,
		       avatar_url, account_url, status_text, status_url, fetched_at
		FROM ct_mastodon_notifications
		WHERE note_id = ?
		ORDER BY created_at DESC, notification_id DESC
		LIMIT ?`, noteID, notificationsCap)
	if err != nil {
		return nil, fmt.Errorf("mastodon: load notifications: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := []Notification{}
	for rows.Next() {
		var n Notification
		if err := rows.Scan(&n.ID, &n.Type, &n.CreatedAt, &n.Acct, &n.DisplayName,
			&n.AvatarURL, &n.AccountURL, &n.StatusText, &n.StatusURL, &n.FetchedAt); err != nil {
			return nil, fmt.Errorf("mastodon: scan notification: %w", err)
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("mastodon: iterate notifications: %w", err)
	}
	return out, nil
}

// countMastodonNotes returns how many mastodon notes exist (used to warn
// about pre-uniqueness databases; the type is a singleton).
func countMastodonNotes(db *sql.DB) (int, error) {
	var n int
	err := db.QueryRow(`SELECT COUNT(*) FROM notes WHERE type = ?`, PluginID).Scan(&n)
	return n, err
}
