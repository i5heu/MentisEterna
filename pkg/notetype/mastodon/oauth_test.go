package mastodon

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/internal/config"
	"github.com/i5heu/MentisEterna/pkg/notetype"
)

// startOAuthViaAction drives the start_oauth action through the production
// dispatch path and returns its result.
func startOAuthViaAction(t *testing.T, p *Plugin, db *sql.DB, noteID int64, params string) StartOAuthResult {
	t.Helper()
	res, err := p.HandleAction(context.Background(), db, 0, noteID, "start_oauth", json.RawMessage(params))
	if err != nil {
		t.Fatalf("start_oauth: %v", err)
	}
	out, ok := res.(StartOAuthResult)
	if !ok {
		t.Fatalf("start_oauth returned %T, want StartOAuthResult", res)
	}
	return out
}

func TestOAuthFlowHappyPath(t *testing.T) {
	mock := newMockMastodon(t)
	p := &Plugin{}
	db := newTestDB(t)
	noteID := createNote(t, db, "Masto")

	res := startOAuthViaAction(t, p, db, noteID,
		`{"instance":"`+mock.instance+`","redirect_base":"https://notes.example.org"}`)

	// The authorize URL points at the instance with the registered client,
	// the app's callback, and the stored state.
	if !strings.HasPrefix(res.AuthorizeURL, mock.instance+"/oauth/authorize?") {
		t.Fatalf("authorize URL must be on the instance, got %s", res.AuthorizeURL)
	}
	for _, want := range []string{
		"client_id=cid-mock",
		"response_type=code",
		"state=" + res.State,
	} {
		if !strings.Contains(res.AuthorizeURL, want) {
			t.Fatalf("authorize URL %s must contain %s", res.AuthorizeURL, want)
		}
	}
	if !strings.Contains(res.AuthorizeURL, "redirect_uri=https%3A%2F%2Fnotes.example.org"+
		"%2Foauth%2Fmastodon%2Fcallback") {
		t.Fatalf("authorize URL must carry the encoded callback redirect_uri, got %s", res.AuthorizeURL)
	}
	if res.RedirectBase != "https://notes.example.org" {
		t.Fatalf("redirect_base = %q, want the registered origin", res.RedirectBase)
	}
	if res.State == "" {
		t.Fatal("state must not be empty")
	}

	// The pending state row is stored with the client credentials.
	var state, cid, ruri string
	if err := db.QueryRow(`SELECT state, client_id, redirect_uri FROM ct_mastodon_oauth WHERE note_id = ?`, noteID).
		Scan(&state, &cid, &ruri); err != nil {
		t.Fatalf("oauth row: %v", err)
	}
	if state != res.State || cid != "cid-mock" || ruri != "https://notes.example.org/oauth/mastodon/callback" {
		t.Fatalf("stored oauth row = (%s, %s, %s)", state, cid, ruri)
	}

	// The app registration reached the instance with the right payload.
	mock.mu.Lock()
	apps := append([]url.Values(nil), mock.apps...)
	mock.mu.Unlock()
	if len(apps) != 1 {
		t.Fatalf("expected one app registration, got %d", len(apps))
	}
	if apps[0].Get("client_name") != "MentisEterna" || apps[0].Get("client_secret") != "" {
		t.Fatalf("unexpected app registration: %v", apps[0])
	}
	if apps[0].Get("website") != defaultClientWebsite {
		t.Fatalf("registered website %q != default %q", apps[0].Get("website"), defaultClientWebsite)
	}
	if apps[0].Get("redirect_uris") != ruri {
		t.Fatalf("registered redirect_uris %q != stored %q", apps[0].Get("redirect_uris"), ruri)
	}
	if apps[0].Get("scopes") != OAuthScopes {
		t.Fatalf("registered scopes %q != %q", apps[0].Get("scopes"), OAuthScopes)
	}

	// Completing the flow exchanges the code and persists the token.
	done, err := CompleteOAuth(context.Background(), db, mock.validCode, res.State)
	if err != nil {
		t.Fatalf("CompleteOAuth: %v", err)
	}
	if done.NoteID != noteID {
		t.Fatalf("CompleteOAuth note id = %d, want %d", done.NoteID, noteID)
	}
	if done.Account.Acct != "alice@example.org" {
		t.Fatalf("CompleteOAuth account = %+v", done.Account)
	}

	var token, instance, account string
	if err := db.QueryRow(
		`SELECT access_token, instance, account_json FROM ct_mastodon_config WHERE note_id = ?`, noteID,
	).Scan(&token, &instance, &account); err != nil {
		t.Fatalf("config after oauth: %v", err)
	}
	if token != "tok-oauth" {
		t.Fatalf("stored token = %q, want tok-oauth", token)
	}
	if instance != mock.instance {
		t.Fatalf("stored instance = %q, want %q", instance, mock.instance)
	}
	if !strings.Contains(account, "alice@example.org") {
		t.Fatalf("account not cached: %q", account)
	}

	// The state row is consumed: a second completion with the same state
	// must fail (single use), and the table is empty.
	if _, err := CompleteOAuth(context.Background(), db, mock.validCode, res.State); err == nil {
		t.Fatal("reusing a consumed state must fail")
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM ct_mastodon_oauth`).Scan(&n); err != nil {
		t.Fatalf("count oauth rows: %v", err)
	}
	if n != 0 {
		t.Fatalf("oauth table must be empty after completion, got %d rows", n)
	}
}

func TestOAuthFlowKeepsExistingPollMinutes(t *testing.T) {
	mock := newMockMastodon(t)
	db := newTestDB(t)
	noteID := createNote(t, db, "Masto")
	saveConfig(t, db, noteID, `{"instance":"`+mock.instance+`","poll_minutes":60}`)

	res := startOAuthViaAction(t, &Plugin{}, db, noteID, `{"redirect_base":"https://app.example.org"}`)
	if _, err := CompleteOAuth(context.Background(), db, mock.validCode, res.State); err != nil {
		t.Fatalf("CompleteOAuth: %v", err)
	}
	var poll int
	if err := db.QueryRow(`SELECT poll_minutes FROM ct_mastodon_config WHERE note_id = ?`, noteID).Scan(&poll); err != nil {
		t.Fatalf("poll: %v", err)
	}
	if poll != 60 {
		t.Fatalf("poll_minutes must survive the oauth token store, got %d", poll)
	}
}

func TestOAuthFlowStartErrors(t *testing.T) {
	mock := newMockMastodon(t)
	p := &Plugin{}
	db := newTestDB(t)
	noteID := createNote(t, db, "Masto")

	cases := map[string]struct {
		params  string
		wantErr string
	}{
		"no redirect base": {
			params:  `{"instance":"` + mock.instance + `"}`,
			wantErr: "redirect_base",
		},
		"redirect base with path": {
			params:  `{"instance":"` + mock.instance + `","redirect_base":"https://app.example.org/sub"}`,
			wantErr: "origin without a path",
		},
		"redirect base with query": {
			params:  `{"instance":"` + mock.instance + `","redirect_base":"https://app.example.org?x=1"}`,
			wantErr: "origin without a path",
		},
		"bad scheme": {
			params:  `{"instance":"` + mock.instance + `","redirect_base":"ftp://app.example.org"}`,
			wantErr: "http(s) origin",
		},
		"no instance anywhere": {
			params:  `{"redirect_base":"https://app.example.org"}`,
			wantErr: "instance",
		},
	}
	for name, tc := range cases {
		tc := tc
		t.Run(name, func(t *testing.T) {
			_, err := p.HandleAction(context.Background(), db, 0, noteID, "start_oauth", json.RawMessage(tc.params))
			if err == nil {
				t.Fatal("expected an error")
			}
			var bre *notetype.BadRequestError
			if !errors.As(err, &bre) {
				t.Fatalf("want a BadRequestError, got %T: %v", err, err)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %q must mention %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestOAuthRedirectBasePrefersConfiguredPublicURL(t *testing.T) {
	mock := newMockMastodon(t)
	db := newTestDB(t)
	noteID := createNote(t, db, "Masto")

	// With public_base_url configured, it wins over the tab origin — a
	// port-forwarded or proxy-redirected tab sitting on http://localhost:8080
	// must NOT register localhost as the OAuth bounce URL.
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().Server.PublicBaseURL = "https://notes.example.org"

	res := startOAuthViaAction(t, &Plugin{}, db, noteID,
		`{"instance":"`+mock.instance+`","redirect_base":"http://localhost:8080"}`)
	if !strings.Contains(res.AuthorizeURL,
		"redirect_uri=https%3A%2F%2Fnotes.example.org%2Foauth%2Fmastodon%2Fcallback") {
		t.Fatalf("configured public_base_url must win, authorize URL: %s", res.AuthorizeURL)
	}
	if res.RedirectBase != "https://notes.example.org" {
		t.Fatalf("redirect_base = %q, want the configured public URL", res.RedirectBase)
	}

	var ruri string
	if err := db.QueryRow(`SELECT redirect_uri FROM ct_mastodon_oauth WHERE note_id = ?`, noteID).
		Scan(&ruri); err != nil {
		t.Fatalf("oauth row: %v", err)
	}
	if ruri != "https://notes.example.org/oauth/mastodon/callback" {
		t.Fatalf("stored redirect_uri = %q, want the configured public URL", ruri)
	}

	// Unset → the frontend-supplied tab origin is the fallback.
	config.Reset()
	res = startOAuthViaAction(t, &Plugin{}, db, noteID,
		`{"instance":"`+mock.instance+`","redirect_base":"http://192.168.1.5:8080"}`)
	if !strings.Contains(res.AuthorizeURL, "redirect_uri=http%3A%2F%2F192.168.1.5%3A8080") {
		t.Fatalf("unset public_base_url must fall back to the tab origin: %s", res.AuthorizeURL)
	}
	if res.RedirectBase != "http://192.168.1.5:8080" {
		t.Fatalf("redirect_base = %q, want the tab origin fallback", res.RedirectBase)
	}
}

// TestOAuthClientIdentity pins the customizable app identity: the name
// shown under posts ("via <name>") and the website it links to. Both come
// from the action params or the saved config; empty values fall back to the
// defaults. The identity is fixed per app registration, so the values used
// are whatever start_oauth resolved at that moment.
func TestOAuthClientIdentity(t *testing.T) {
	mock := newMockMastodon(t)
	db := newTestDB(t)
	noteID := createNote(t, db, "Masto")
	p := &Plugin{}

	registeredApps := func() []url.Values {
		mock.mu.Lock()
		defer mock.mu.Unlock()
		return append([]url.Values(nil), mock.apps...)
	}

	// Custom name + website straight through the action params.
	startOAuthViaAction(t, p, db, noteID,
		`{"instance":"`+mock.instance+`","redirect_base":"https://notes.example.org",`+
			`"client_name":"My Notes App","client_website":"https://my-site.example"}`)
	apps := registeredApps()
	if len(apps) != 1 {
		t.Fatalf("expected one app registration, got %d", len(apps))
	}
	if apps[0].Get("client_name") != "My Notes App" {
		t.Fatalf("registered client_name = %q, want the custom name", apps[0].Get("client_name"))
	}
	if apps[0].Get("website") != "https://my-site.example" {
		t.Fatalf("registered website = %q, want the custom website", apps[0].Get("website"))
	}

	// The saved config is the fallback when the params omit the fields.
	saveConfig(t, db, noteID,
		`{"instance":"`+mock.instance+`","poll_minutes":15,"client_name":"Configured App","client_website":"https://configured.example"}`)
	startOAuthViaAction(t, p, db, noteID, `{"redirect_base":"https://notes.example.org"}`)
	apps = registeredApps()
	if len(apps) != 2 {
		t.Fatalf("expected two app registrations, got %d", len(apps))
	}
	if apps[1].Get("client_name") != "Configured App" {
		t.Fatalf("registered client_name = %q, want the configured name", apps[1].Get("client_name"))
	}
	if apps[1].Get("website") != "https://configured.example" {
		t.Fatalf("registered website = %q, want the configured website", apps[1].Get("website"))
	}

	// An invalid website is rejected before anything is registered.
	before := len(registeredApps())
	if _, err := p.HandleAction(context.Background(), db, 0, noteID, "start_oauth", json.RawMessage(
		`{"instance":"`+mock.instance+`","redirect_base":"https://notes.example.org","client_website":"javascript:alert(1)"}`)); err == nil {
		t.Fatal("an executable-scheme client_website must be rejected")
	}
	if len(registeredApps()) != before {
		t.Fatal("a rejected start_oauth must not register an app")
	}
}

func TestOAuthCompleteErrors(t *testing.T) {
	mock := newMockMastodon(t)
	db := newTestDB(t)
	noteID := createNote(t, db, "Masto")

	// Unknown state.
	if _, err := CompleteOAuth(context.Background(), db, "code-ok", "no-such-state"); err == nil {
		t.Fatal("unknown state must fail")
	}

	// Happy start, then a bad code: the exchange fails and the state row
	// survives (the user can retry the callback with a good code only in
	// practice; Mastodon codes are single-use too, but the row stays
	// deletable via a fresh start_oauth).
	res := startOAuthViaAction(t, &Plugin{}, db, noteID,
		`{"instance":"`+mock.instance+`","redirect_base":"https://app.example.org"}`)
	if _, err := CompleteOAuth(context.Background(), db, "wrong-code", res.State); err == nil {
		t.Fatal("bad authorization code must fail")
	}

	// Missing params.
	if _, err := CompleteOAuth(context.Background(), db, "", res.State); err == nil {
		t.Fatal("missing code must fail")
	}

	// A stale state row expires and is consumed.
	stale := time.Now().UTC().Add(-30 * time.Minute).Format("2006-01-02T15:04:05.000Z")
	if _, err := db.Exec(`
		UPDATE ct_mastodon_oauth SET created_at = ? WHERE note_id = ?`, stale, noteID); err != nil {
		t.Fatalf("age the state: %v", err)
	}
	if _, err := CompleteOAuth(context.Background(), db, "code-ok", res.State); err == nil {
		t.Fatal("expired state must fail")
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM ct_mastodon_oauth`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 0 {
		t.Fatalf("expired state row must be consumed, got %d rows", n)
	}

	// No token must have been stored by any of the failures above.
	var tok string
	if err := db.QueryRow(`SELECT access_token FROM ct_mastodon_config WHERE note_id = ?`, noteID).Scan(&tok); err == nil && tok != "" {
		t.Fatalf("failed flows must not store a token, got %q", tok)
	}
}
