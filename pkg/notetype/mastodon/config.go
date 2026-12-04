package mastodon

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/i5heu/MentisEterna/pkg/notetype"
)

// --- Limits ---

const (
	maxInstanceLength = 300
	maxStatusRunes    = 5000 // hard paranoia cap; instances enforce their own (usually 500)
	minPollMinutes    = 5
	maxPollMinutes    = 720
	notificationsCap  = 100 // rows kept per note (newest first beyond the cap are trimmed)
)

// Config is the persisted config payload for a mastodon note.
// ValidateConfig, SaveConfig, and LoadConfig all use this exact JSON shape.
//
// Login is OAuth-ONLY (the start_oauth action + /oauth/mastodon/callback
// route); the config never carries a token. The stored access token lives in
// ct_mastodon_config.access_token, is never returned (access_token_set
// reports whether one is stored), and is removed by the clear_token action
// ("Disconnect").
type Config struct {
	Instance       string `json:"instance"`
	AccessTokenSet bool   `json:"access_token_set"` // read-only, computed by LoadConfig
	PollMinutes    int    `json:"poll_minutes"`
}

func defaultConfig() Config {
	return Config{PollMinutes: 15}
}

func defaultConfigJSON() json.RawMessage {
	b, err := json.Marshal(defaultConfig())
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return b
}

// normalizeInstance trims a raw instance URL into the canonical form used for
// API calls: scheme://host[:port] with no trailing slash and no path — the
// Mastodon REST API is always at the instance root.
func normalizeInstance(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("mastodon: instance must be a valid http(s) URL, got %q", raw)
	}
	if strings.Trim(u.Path, "/") != "" {
		return "", fmt.Errorf("mastodon: instance must be the server root without a path, got %q", raw)
	}
	return strings.TrimRight(u.Scheme+"://"+u.Host, "/"), nil
}

// ValidateConfig implements notetype.ConfigValidator.
func (p *Plugin) ValidateConfig(payload json.RawMessage) error {
	if len(payload) == 0 {
		return nil
	}
	var cfg Config
	if err := json.Unmarshal(payload, &cfg); err != nil {
		return fmt.Errorf("mastodon: invalid payload: %w", err)
	}
	return validateConfig(cfg)
}

func validateConfig(cfg Config) error {
	if cfg.Instance != "" {
		if len(cfg.Instance) > maxInstanceLength {
			return fmt.Errorf("mastodon: instance is too long (max %d)", maxInstanceLength)
		}
		if _, err := normalizeInstance(cfg.Instance); err != nil {
			return err
		}
	}
	if cfg.PollMinutes != 0 && (cfg.PollMinutes < minPollMinutes || cfg.PollMinutes > maxPollMinutes) {
		return fmt.Errorf("mastodon: poll_minutes must be between %d and %d, got %d",
			minPollMinutes, maxPollMinutes, cfg.PollMinutes)
	}
	return nil
}

// SaveConfig implements notetype.ConfigSaver.
//
// The payload never carries a token (OAuth-only login): whatever token a
// previous OAuth login stored always survives a config save; removal is done
// via the clear_token action.
func (p *Plugin) SaveConfig(ctx context.Context, tx *sql.Tx, userID int, noteID int64, config json.RawMessage) error {
	cfg := defaultConfig()
	if len(config) > 0 {
		if err := json.Unmarshal(config, &cfg); err != nil {
			return fmt.Errorf("mastodon: unmarshal payload: %w", err)
		}
		if err := validateConfig(cfg); err != nil {
			return err
		}
	}

	instance, err := normalizeInstance(cfg.Instance)
	if err != nil {
		return err
	}
	if cfg.PollMinutes == 0 {
		cfg.PollMinutes = 15
	}

	// Preserve the OAuth-stored token across saves (legacy notes with a
	// manually stored token keep theirs).
	storedToken := ""
	var existing sql.NullString
	err = tx.QueryRow(`SELECT access_token FROM ct_mastodon_config WHERE note_id = ?`, noteID).Scan(&existing)
	if err != nil && err != sql.ErrNoRows {
		return fmt.Errorf("mastodon: load stored token: %w", err)
	}
	storedToken = existing.String

	if _, err := tx.Exec(`DELETE FROM ct_mastodon_config WHERE note_id = ?`, noteID); err != nil {
		return fmt.Errorf("mastodon: delete config: %w", err)
	}
	if _, err := tx.Exec(
		`INSERT INTO ct_mastodon_config (note_id, instance, access_token, poll_minutes) VALUES (?, ?, ?, ?)`,
		noteID, instance, storedToken, cfg.PollMinutes,
	); err != nil {
		return fmt.Errorf("mastodon: insert config: %w", err)
	}
	return nil
}

// LoadConfig implements notetype.ConfigLoader.
//
// The stored access token is never returned; access_token_set reports
// whether one is stored (set by the OAuth login, removed by clear_token).
func (p *Plugin) LoadConfig(ctx context.Context, db *sql.DB, userID int, noteID int64) (json.RawMessage, error) {
	cfg := defaultConfig()
	var tokenSet bool
	err := db.QueryRow(
		`SELECT instance, poll_minutes, access_token != '' FROM ct_mastodon_config WHERE note_id = ?`,
		noteID,
	).Scan(&cfg.Instance, &cfg.PollMinutes, &tokenSet)
	if err == sql.ErrNoRows {
		return defaultConfigJSON(), nil
	} else if err != nil {
		return nil, fmt.Errorf("mastodon: load config: %w", err)
	}
	cfg.AccessTokenSet = tokenSet
	out, err := json.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("mastodon: marshal config: %w", err)
	}
	return out, nil
}

// configRow is the persisted server-side state of a mastodon note (including
// the token — this is the one place it feeds into API calls).
type configRow struct {
	NoteID      int64
	Instance    string
	Token       string
	PollMinutes int
	AccountJSON string
	LastRefresh string
}

// loadConfigRow returns the persisted state for a note and whether a row
// exists.
func loadConfigRow(db *sql.DB, noteID int64) (configRow, bool, error) {
	var row configRow
	err := db.QueryRow(
		`SELECT note_id, instance, access_token, poll_minutes, account_json, last_refresh
		 FROM ct_mastodon_config WHERE note_id = ?`, noteID,
	).Scan(&row.NoteID, &row.Instance, &row.Token, &row.PollMinutes, &row.AccountJSON, &row.LastRefresh)
	if err == sql.ErrNoRows {
		return row, false, nil
	} else if err != nil {
		return row, false, fmt.Errorf("mastodon: load config row: %w", err)
	}
	if row.PollMinutes <= 0 {
		row.PollMinutes = 15
	}
	return row, true, nil
}

var _ notetype.ConfigValidator = (*Plugin)(nil)
var _ notetype.ConfigSaver = (*Plugin)(nil)
var _ notetype.ConfigLoader = (*Plugin)(nil)
