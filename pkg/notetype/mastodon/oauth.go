package mastodon

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/i5heu/MentisEterna/internal/config"
	"github.com/i5heu/MentisEterna/pkg/notetype"
)

// OAuthScopes is the scope set the app requests: reading the account
// (verify_credentials), reading notifications, and posting statuses.
const OAuthScopes = "read:accounts read:notifications write:statuses"

// oauthCallbackPath is the app-side route the instance redirects the browser
// back to after the user authorizes. It is registered in internal/server and
// must match the frontend's redirect_base + this constant.
const OAuthCallbackPath = "/oauth/mastodon/callback"

// oauthTTL bounds how long a pending authorization (the state row) stays
// usable; the instance's authorization codes expire after 10 minutes.
const oauthTTL = 10 * time.Minute

// oauthRow is one pending OAuth authorization-code flow, keyed by note.
type oauthRow struct {
	NoteID      int64
	Instance    string
	ClientID    string
	Secret      string
	RedirectURI string
	State       string
	CreatedAt   string
}

// StartOAuthResult is the start_oauth action's response: the instance URL the
// browser must navigate to so the user can authorize the app, plus the
// redirect base that was actually registered as the OAuth bounce URL — the
// frontend compares it with the tab's origin and warns when they differ
// (e.g. a public_base_url missing the port the app is really served on).
type StartOAuthResult struct {
	AuthorizeURL string `json:"authorize_url"`
	State        string `json:"state"`
	RedirectBase string `json:"redirect_base"`
}

// normalizeRedirectBase validates an app origin (scheme://host[:port], no
// path) — the OAuth redirect comes back to that origin + OAuthCallbackPath.
// It now validates the CONFIGURED [server] public_base_url only; the
// client-supplied redirect_base is no longer consulted (L-9 residual).
func normalizeRedirectBase(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("mastodon: redirect_base is required")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("mastodon: redirect_base must be a valid http(s) origin, got %q", raw)
	}
	if strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("mastodon: redirect_base must be the app origin without a path, got %q", raw)
	}
	return u.Scheme + "://" + u.Host, nil
}

// randomState returns a 256-bit random state token (hex).
func randomState() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("mastodon: generate state: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// configuredRedirectBase returns the app's configured public origin
// ([server] public_base_url) when it is set — the canonical URL the app is
// reachable at. Port-forwards (SSH/VS Code) and redirecting reverse proxies
// can leave the browser tab on a localhost origin the user does not want
// registered as the OAuth redirect; a configured public_base_url pins the
// bounce URL. Empty when unset or unparseable.
func configuredRedirectBase() string {
	raw := strings.TrimSpace(config.Get().Server.PublicBaseURL)
	if raw == "" {
		return ""
	}
	base, err := normalizeRedirectBase(raw)
	if err != nil {
		return ""
	}
	return base
}

// startOAuth is the start_oauth action body: it registers the app on the
// instance (POST /api/v1/apps), persists the client credentials plus a
// random state, and returns the /oauth/authorize URL the browser navigates
// to. The redirect base is derived from server configuration ONLY —
// [server] public_base_url — and the client-supplied redirectBase is
// ignored entirely (L-9 residual: a client must not be able to register an
// attacker-controlled OAuth bounce URL). When public_base_url is unset or
// invalid the flow is refused with an operator-actionable error. instance,
// clientName (the app name the instance shows under posts — "via <name>")
// and clientWebsite (where that attribution links) come from the params or,
// when empty, from the saved config.
func startOAuth(ctx context.Context, db *sql.DB, noteID int64, instance, redirectBase, clientName, clientWebsite string) (StartOAuthResult, error) {
	if db == nil {
		return StartOAuthResult{}, &notetype.BadRequestError{Message: "mastodon: start_oauth requires a database"}
	}
	instance = strings.TrimSpace(instance)
	if instance == "" || strings.TrimSpace(clientName) == "" || strings.TrimSpace(clientWebsite) == "" {
		// Fall back to the saved config for whichever is missing.
		if row, ok, err := loadConfigRow(db, noteID); err != nil {
			return StartOAuthResult{}, err
		} else if ok {
			if instance == "" {
				instance = row.Instance
			}
			if strings.TrimSpace(clientName) == "" {
				clientName = row.ClientName
			}
			if strings.TrimSpace(clientWebsite) == "" {
				clientWebsite = row.ClientWebsite
			}
		}
	}
	instance, err := normalizeInstance(instance)
	if err != nil {
		return StartOAuthResult{}, err
	}
	if instance == "" {
		return StartOAuthResult{}, &notetype.BadRequestError{Message: "mastodon: set the instance URL first"}
	}
	clientName, err = normalizeClientName(clientName)
	if err != nil {
		return StartOAuthResult{}, &notetype.BadRequestError{Message: err.Error()}
	}
	clientWebsite, err = normalizeClientWebsite(clientWebsite)
	if err != nil {
		return StartOAuthResult{}, &notetype.BadRequestError{Message: err.Error()}
	}

	// The redirect base comes from server configuration only; the
	// client-supplied redirect_base is ignored (see the doc comment).
	_ = redirectBase
	base := configuredRedirectBase()
	if base == "" {
		raw := strings.TrimSpace(config.Get().Server.PublicBaseURL)
		if raw == "" {
			return StartOAuthResult{}, &notetype.BadRequestError{Message: "mastodon: set [server] public_base_url in the server configuration to the app's public origin — the OAuth redirect base is derived from it (client-supplied redirect_base is ignored)"}
		}
		return StartOAuthResult{}, &notetype.BadRequestError{Message: fmt.Sprintf("mastodon: [server] public_base_url %q is not a valid http(s) origin — fix the server configuration to start OAuth", raw)}
	}
	redirectURI := base + OAuthCallbackPath

	clientID, secret, err := createApp(ctx, instance, clientName, clientWebsite, redirectURI)
	if err != nil {
		return StartOAuthResult{}, &notetype.BadRequestError{Message: err.Error()}
	}

	state, err := randomState()
	if err != nil {
		return StartOAuthResult{}, err
	}

	if _, err := db.Exec(`
		INSERT INTO ct_mastodon_oauth (note_id, instance, client_id, client_secret, redirect_uri, state, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(note_id) DO UPDATE SET
			instance = excluded.instance,
			client_id = excluded.client_id,
			client_secret = excluded.client_secret,
			redirect_uri = excluded.redirect_uri,
			state = excluded.state,
			created_at = excluded.created_at`,
		noteID, instance, clientID, secret, redirectURI, state, nowUTC(),
	); err != nil {
		return StartOAuthResult{}, fmt.Errorf("mastodon: store oauth state: %w", err)
	}

	authorize := instance + "/oauth/authorize?" + url.Values{
		"client_id":     {clientID},
		"redirect_uri":  {redirectURI},
		"response_type": {"code"},
		"scope":         {OAuthScopes},
		"state":         {state},
	}.Encode()
	return StartOAuthResult{AuthorizeURL: authorize, State: state, RedirectBase: base}, nil
}

// CompleteOAuthResult is the outcome of a finished OAuth login.
type CompleteOAuthResult struct {
	NoteID  int64
	Account Account
}

// CompleteOAuth finishes the OAuth authorization-code flow from the
// /oauth/mastodon/callback route: it looks the pending flow up by state,
// validates its age, exchanges the code for a token (POST /oauth/token),
// stores the token with the config's usual write-only semantics, caches the
// account (verify_credentials), and consumes the state row (single use).
//
// The route lives in internal/server; the lookup by state is why this takes
// no note id — the caller only has the callback's query parameters.
func CompleteOAuth(ctx context.Context, db *sql.DB, code, state string) (CompleteOAuthResult, error) {
	if db == nil {
		return CompleteOAuthResult{}, fmt.Errorf("mastodon: complete oauth requires a database")
	}
	state = strings.TrimSpace(state)
	code = strings.TrimSpace(code)
	if state == "" || code == "" {
		return CompleteOAuthResult{}, &notetype.BadRequestError{Message: "mastodon: missing code or state"}
	}

	var row oauthRow
	err := db.QueryRow(`
		SELECT note_id, instance, client_id, client_secret, redirect_uri, state, created_at
		FROM ct_mastodon_oauth WHERE state = ?`, state,
	).Scan(&row.NoteID, &row.Instance, &row.ClientID, &row.Secret, &row.RedirectURI, &row.State, &row.CreatedAt)
	if err == sql.ErrNoRows {
		return CompleteOAuthResult{}, &notetype.BadRequestError{Message: "mastodon: unknown or expired OAuth state — start the login again"}
	} else if err != nil {
		return CompleteOAuthResult{}, fmt.Errorf("mastodon: load oauth state: %w", err)
	}

	created, perr := time.Parse("2006-01-02T15:04:05.000Z", row.CreatedAt)
	if perr != nil {
		// L-9: fail closed — an unparseable created_at means the state's age
		// cannot be verified, so the exchange must not proceed on a row of
		// unknown age. Consume the row with the flow it belonged to.
		_, _ = db.Exec(`DELETE FROM ct_mastodon_oauth WHERE note_id = ?`, row.NoteID)
		return CompleteOAuthResult{NoteID: row.NoteID}, &notetype.BadRequestError{Message: "mastodon: the OAuth login state is invalid — start the login again"}
	}
	if time.Since(created) > oauthTTL {
		// Expired rows are consumed with the flow they belonged to.
		_, _ = db.Exec(`DELETE FROM ct_mastodon_oauth WHERE note_id = ?`, row.NoteID)
		return CompleteOAuthResult{NoteID: row.NoteID}, &notetype.BadRequestError{Message: "mastodon: the OAuth login expired (max 10 minutes) — start again"}
	}

	token, err := exchangeCode(ctx, row.Instance, row.ClientID, row.Secret, row.RedirectURI, code)
	if err != nil {
		return CompleteOAuthResult{NoteID: row.NoteID}, &notetype.BadRequestError{Message: err.Error()}
	}

	// Persist instance + token with the config's write-only semantics. A
	// pre-existing row keeps its poll_minutes; a fresh note gets the default.
	if _, err := db.Exec(`
		INSERT INTO ct_mastodon_config (note_id, instance, access_token, poll_minutes)
		VALUES (?, ?, ?, 15)
		ON CONFLICT(note_id) DO UPDATE SET
			instance = excluded.instance,
			access_token = excluded.access_token`,
		row.NoteID, row.Instance, token,
	); err != nil {
		return CompleteOAuthResult{}, fmt.Errorf("mastodon: store oauth token: %w", err)
	}

	res := CompleteOAuthResult{NoteID: row.NoteID}

	// Cache the account for the view (same as the test_connection action);
	// a failure here must not fail the login itself.
	if acct, aerr := verifyCredentials(ctx, row.Instance, token); aerr == nil {
		res.Account = acct
		if b, jerr := json.Marshal(acct); jerr == nil {
			_, _ = db.Exec(`UPDATE ct_mastodon_config SET account_json = ? WHERE note_id = ?`, string(b), row.NoteID)
		}
	}

	// The state is single-use: consume it whether or not the account lookup
	// worked (the token itself is already stored).
	if _, err := db.Exec(`DELETE FROM ct_mastodon_oauth WHERE note_id = ?`, row.NoteID); err != nil {
		return res, fmt.Errorf("mastodon: consume oauth state: %w", err)
	}
	return res, nil
}
