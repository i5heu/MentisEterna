package mastodon

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/i5heu/MentisEterna/pkg/notetype"
)

// TestResult is the outcome of the test_connection action.
type TestResult struct {
	OK          bool    `json:"ok"`
	Error       string  `json:"error,omitempty"`
	Instance    string  `json:"instance"`
	Account     Account `json:"account,omitempty"`
	DisplayName string  `json:"display_name,omitempty"`
	Acct        string  `json:"acct,omitempty"`
	URL         string  `json:"url,omitempty"`
}

// RefreshResult is the outcome of the refresh_notifications action.
type RefreshResult struct {
	NewCount int `json:"new"`
	Total    int `json:"total"`
}

// HandleAction implements notetype.ActionHandler.
func (p *Plugin) HandleAction(ctx context.Context, db *sql.DB, userID int, noteID int64, actionID string, params json.RawMessage) (any, error) {
	switch actionID {
	case "post_status":
		return p.actionPostStatus(ctx, db, noteID, params)
	case "refresh_notifications":
		return p.actionRefreshNotifications(ctx, db, noteID)
	case "test_connection":
		return p.actionTestConnection(ctx, db, noteID)
	case "start_oauth":
		return p.actionStartOAuth(ctx, db, noteID, params)
	case "clear_token":
		return p.actionClearToken(ctx, db, noteID)
	default:
		return nil, notetype.ErrUnknownAction
	}
}

// requireConfig loads the persisted config row and rejects the call when the
// note has no usable configuration yet.
func requireConfig(db *sql.DB, noteID int64) (configRow, error) {
	if db == nil {
		return configRow{}, &notetype.BadRequestError{Message: "mastodon: this action requires a database"}
	}
	row, ok, err := loadConfigRow(db, noteID)
	if err != nil {
		return configRow{}, err
	}
	if !ok || row.Instance == "" || row.Token == "" {
		return configRow{}, &notetype.BadRequestError{Message: "mastodon: set the instance URL and log in with Mastodon first"}
	}
	return row, nil
}

// actionPostStatus publishes one status toot.
func (p *Plugin) actionPostStatus(ctx context.Context, db *sql.DB, noteID int64, params json.RawMessage) (any, error) {
	var pr struct {
		Status     string `json:"status"`
		Visibility string `json:"visibility"`
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &pr); err != nil {
			return nil, &notetype.BadRequestError{Message: fmt.Sprintf("mastodon: invalid params: %v", err)}
		}
	}
	pr.Status = strings.TrimSpace(pr.Status)
	pr.Visibility = strings.TrimSpace(pr.Visibility)
	if pr.Status == "" {
		return nil, &notetype.BadRequestError{Message: "mastodon: status must not be empty"}
	}
	if utf8.RuneCountInString(pr.Status) > maxStatusRunes {
		return nil, &notetype.BadRequestError{Message: fmt.Sprintf("mastodon: status is too long (max %d characters)", maxStatusRunes)}
	}
	if pr.Visibility != "" && !validVisibility(pr.Visibility) {
		return nil, &notetype.BadRequestError{Message: fmt.Sprintf("mastodon: visibility must be one of public/unlisted/private/direct, got %q", pr.Visibility)}
	}

	row, err := requireConfig(db, noteID)
	if err != nil {
		return nil, err
	}
	res, err := postStatus(ctx, row.Instance, row.Token, pr.Status, pr.Visibility)
	if err != nil {
		return nil, &notetype.BadRequestError{Message: err.Error()}
	}
	return res, nil
}

// actionRefreshNotifications pulls the latest notifications into the note's
// table and reports how many were new.
func (p *Plugin) actionRefreshNotifications(ctx context.Context, db *sql.DB, noteID int64) (any, error) {
	row, err := requireConfig(db, noteID)
	if err != nil {
		return nil, err
	}
	added, err := syncNotifications(ctx, db, row)
	if err != nil {
		return nil, &notetype.BadRequestError{Message: err.Error()}
	}
	total, err := countNotifications(db, noteID)
	if err != nil {
		return nil, err
	}
	return RefreshResult{NewCount: added, Total: total}, nil
}

// actionTestConnection verifies instance + token and caches the account.
func (p *Plugin) actionTestConnection(ctx context.Context, db *sql.DB, noteID int64) (any, error) {
	if db == nil {
		return nil, &notetype.BadRequestError{Message: "mastodon: test_connection requires a database"}
	}
	row, ok, err := loadConfigRow(db, noteID)
	if err != nil {
		return nil, err
	}
	if !ok || row.Instance == "" || row.Token == "" {
		return nil, &notetype.BadRequestError{Message: "mastodon: set the instance URL and log in first"}
	}
	acct, err := verifyCredentials(ctx, row.Instance, row.Token)
	res := TestResult{OK: err == nil, Instance: row.Instance, Account: acct}
	if err != nil {
		res.Error = trimForJSON(err.Error(), 400)
		return res, nil
	}
	// Cache the account so the view can show it without a live call.
	if b, jerr := json.Marshal(acct); jerr == nil {
		if _, uerr := db.Exec(`UPDATE ct_mastodon_config SET account_json = ? WHERE note_id = ?`, string(b), noteID); uerr != nil {
			return nil, fmt.Errorf("mastodon: cache account: %w", uerr)
		}
	}
	res.DisplayName = acct.DisplayName
	res.Acct = acct.Acct
	res.URL = acct.URL
	return res, nil
}

// actionStartOAuth begins the OAuth authorization-code login: it registers
// the app on the instance and returns the /oauth/authorize URL the browser
// navigates to. redirect_base is the origin the frontend is served on —
// the instance redirects back to it + /oauth/mastodon/callback.
func (p *Plugin) actionStartOAuth(ctx context.Context, db *sql.DB, noteID int64, params json.RawMessage) (any, error) {
	var pr struct {
		Instance      string `json:"instance"`
		RedirectBase  string `json:"redirect_base"`
		ClientName    string `json:"client_name"`
		ClientWebsite string `json:"client_website"`
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &pr); err != nil {
			return nil, &notetype.BadRequestError{Message: fmt.Sprintf("mastodon: invalid params: %v", err)}
		}
	}
	return startOAuth(ctx, db, noteID, pr.Instance, pr.RedirectBase, pr.ClientName, pr.ClientWebsite)
}

// actionClearToken wipes the stored access token ("Disconnect": the only way
// the OAuth-stored token is ever removed).
func (p *Plugin) actionClearToken(ctx context.Context, db *sql.DB, noteID int64) (any, error) {
	if db == nil {
		return nil, &notetype.BadRequestError{Message: "mastodon: clear_token requires a database"}
	}
	if _, err := db.Exec(`UPDATE ct_mastodon_config SET access_token = '' WHERE note_id = ?`, noteID); err != nil {
		return nil, fmt.Errorf("mastodon: clear token: %w", err)
	}
	return map[string]any{"cleared": true, "access_token_set": false}, nil
}

// --- notification persistence ---

// nowUTC returns the app's canonical fixed-format UTC timestamp.
func nowUTC() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
}

// syncNotifications fetches the instance's latest notifications and upserts
// them into ct_mastodon_notifications (idempotent by notification id),
// stamps last_refresh, and trims the table beyond the newest cap. It returns
// how many notifications were newly inserted.
func syncNotifications(ctx context.Context, db *sql.DB, row configRow) (int, error) {
	items, err := fetchNotifications(ctx, row.Instance, row.Token)
	if err != nil {
		return 0, err
	}

	fetched := nowUTC()
	added := 0
	for _, it := range items {
		if strings.TrimSpace(it.ID) == "" {
			continue
		}
		n := flattenNotification(it, fetched)
		res, err := db.Exec(`
			INSERT INTO ct_mastodon_notifications
				(note_id, notification_id, type, created_at, acct, display_name,
				 avatar_url, account_url, status_text, status_url, fetched_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(note_id, notification_id) DO NOTHING`,
			row.NoteID, n.ID, n.Type, n.CreatedAt, n.Acct, n.DisplayName,
			n.AvatarURL, n.AccountURL, n.StatusText, n.StatusURL, n.FetchedAt)
		if err != nil {
			return added, fmt.Errorf("mastodon: insert notification: %w", err)
		}
		if ins, _ := res.RowsAffected(); ins > 0 {
			added++
		}
	}

	if _, err := db.Exec(`UPDATE ct_mastodon_config SET last_refresh = ? WHERE note_id = ?`, fetched, row.NoteID); err != nil {
		return added, fmt.Errorf("mastodon: stamp last_refresh: %w", err)
	}
	if err := trimNotifications(db, row.NoteID); err != nil {
		return added, err
	}
	return added, nil
}

// Notification is one flattened stored notification (the view row).
type Notification struct {
	ID          string `json:"id"`
	Type        string `json:"type"`
	CreatedAt   string `json:"created_at"`
	Acct        string `json:"acct"`
	DisplayName string `json:"display_name"`
	AvatarURL   string `json:"avatar_url"`
	AccountURL  string `json:"account_url"`
	StatusText  string `json:"status_text"`
	StatusURL   string `json:"status_url"`
	FetchedAt   string `json:"fetched_at"`
}

// flattenNotification converts one raw API notification into the stored row.
// Every field is instance-supplied — and for federated notifications,
// remote-server-supplied (an arbitrary fediverse server controls its
// account URL, avatar, and display name once it mentions/follows the user)
// — so URLs survive only as http(s) (safeURL) and text is capped before
// anything is persisted or rendered.
func flattenNotification(it rawNotification, fetchedAt string) Notification {
	n := Notification{
		ID:         capText(it.ID, maxNameLength),
		Type:       capText(it.Type, maxNameLength),
		CreatedAt:  capText(it.CreatedAt, maxNameLength),
		Acct:       capText(it.Account.Acct, maxNameLength),
		AvatarURL:  safeURL(it.Account.Avatar),
		AccountURL: safeURL(it.Account.URL),
		FetchedAt:  fetchedAt,
	}
	if it.Account.DisplayName != "" {
		n.DisplayName = capText(it.Account.DisplayName, maxNameLength)
	} else {
		n.DisplayName = capText(it.Account.Username, maxNameLength)
	}
	if it.Status != nil {
		n.StatusText = capText(htmlToText(it.Status.Content), maxStatusTextLength)
		n.StatusURL = safeURL(it.Status.URL)
	}
	return n
}

// trimNotifications keeps only the newest notificationsCap rows per note.
func trimNotifications(db *sql.DB, noteID int64) error {
	_, err := db.Exec(`
		DELETE FROM ct_mastodon_notifications
		WHERE note_id = ? AND notification_id NOT IN (
			SELECT notification_id FROM ct_mastodon_notifications
			WHERE note_id = ?
			ORDER BY created_at DESC, notification_id DESC
			LIMIT ?
		)`, noteID, noteID, notificationsCap)
	if err != nil {
		return fmt.Errorf("mastodon: trim notifications: %w", err)
	}
	return nil
}

// countNotifications returns how many notifications are stored for a note.
func countNotifications(db *sql.DB, noteID int64) (int, error) {
	var n int
	err := db.QueryRow(`SELECT COUNT(*) FROM ct_mastodon_notifications WHERE note_id = ?`, noteID).Scan(&n)
	return n, err
}

// refreshDueNotes is the cron task body: refresh every configured mastodon
// note whose poll interval has elapsed (or exactly the payload's note when
// force is set). It returns how many notes were refreshed.
func refreshDueNotes(ctx context.Context, db *sql.DB, payload []byte) (int, error) {
	if db == nil {
		return 0, fmt.Errorf("mastodon: refresh requires a database")
	}

	var pl struct {
		NoteID int64 `json:"note_id"`
		Force  bool  `json:"force"`
	}
	if len(payload) > 0 {
		if err := json.Unmarshal(payload, &pl); err != nil {
			return 0, fmt.Errorf("mastodon: invalid cron payload: %w", err)
		}
	}

	// All mastodon notes that carry an instance + token.
	rows, err := db.Query(`
		SELECT c.note_id, c.instance, c.access_token, c.poll_minutes, c.account_json, c.last_refresh
		FROM ct_mastodon_config c
		JOIN notes n ON n.id = c.note_id
		WHERE n.type = ? AND c.instance != '' AND c.access_token != ''`, PluginID)
	if err != nil {
		return 0, fmt.Errorf("mastodon: list notes: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var due []configRow
	for rows.Next() {
		var row configRow
		if err := rows.Scan(&row.NoteID, &row.Instance, &row.Token, &row.PollMinutes, &row.AccountJSON, &row.LastRefresh); err != nil {
			return 0, fmt.Errorf("mastodon: scan note: %w", err)
		}
		if row.PollMinutes <= 0 {
			row.PollMinutes = 15
		}
		if pl.NoteID != 0 && row.NoteID != pl.NoteID {
			continue
		}
		if !pl.Force && !pollDue(row.LastRefresh, row.PollMinutes) {
			continue
		}
		due = append(due, row)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("mastodon: iterate notes: %w", err)
	}

	refreshed := 0
	for _, row := range due {
		if _, err := syncNotifications(ctx, db, row); err != nil {
			// One unreachable instance must not abort the others.
			continue
		}
		refreshed++
	}
	return refreshed, nil
}

// pollDue reports whether lastRefresh (fixed .000Z text) is older than
// pollMinutes. Unparseable/empty timestamps count as due.
func pollDue(lastRefresh string, pollMinutes int) bool {
	if strings.TrimSpace(lastRefresh) == "" {
		return true
	}
	t, err := time.Parse("2006-01-02T15:04:05.000Z", lastRefresh)
	if err != nil {
		return true
	}
	return time.Since(t) >= time.Duration(pollMinutes)*time.Minute
}

// trimForJSON bounds a string for action/API responses.
func trimForJSON(s string, max int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > max {
		return string([]rune(s)[:max]) + "…"
	}
	return s
}

var _ notetype.ActionHandler = (*Plugin)(nil)
