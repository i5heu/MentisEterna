package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/pkg/notetype/mastodon"
)

// covauthMastodonOAuthFixture inserts a mastodon-typed note and a pending
// OAuth state row pointing at the given instance URL.
func covauthMastodonOAuthFixture(t *testing.T, s *Server, instance string) (noteID int64, state string) {
	t.Helper()
	if err := (&mastodon.Plugin{}).InitSchema(s.db.DB); err != nil {
		t.Fatalf("mastodon schema: %v", err)
	}
	res, err := s.db.Exec(`INSERT INTO notes (title, type) VALUES ('Masto', 'mastodon')`)
	if err != nil {
		t.Fatalf("insert note: %v", err)
	}
	noteID, err = res.LastInsertId()
	if err != nil {
		t.Fatalf("note id: %v", err)
	}
	state = "covauth-state-" + strconv.FormatInt(noteID, 10)
	_, err = s.db.Exec(`
		INSERT INTO ct_mastodon_oauth (note_id, instance, client_id, client_secret, redirect_uri, state, created_at)
		VALUES (?, ?, 'cid', 'csec', 'https://app.example.org/oauth/mastodon/callback', ?, ?)`,
		noteID, instance, state, time.Now().UTC().Format("2006-01-02T15:04:05.000Z"))
	if err != nil {
		t.Fatalf("insert oauth row: %v", err)
	}
	return noteID, state
}

// covauthMockMastodonInstance returns an httptest instance that completes
// the OAuth code exchange and answers verify_credentials.
func covauthMockMastodonInstance(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /oauth/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse token form: %v", err)
		}
		if r.Form.Get("grant_type") != "authorization_code" || r.Form.Get("code") == "" {
			t.Errorf("unexpected token request form: %v", r.Form)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"access_token":"covauth-token-123","token_type":"Bearer","scope":"read write"}`)
	})
	mux.HandleFunc("GET /api/v1/accounts/verify_credentials", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer covauth-token-123" {
			t.Errorf("verify_credentials authorization = %q", r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"id":"1","username":"tester","acct":"tester@masto.example","display_name":"Tester","url":"https://masto.example/@tester","avatar":""}`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// TestCovauthMastodonOAuthCallbackSuccess drives the full callback against a
// mock instance: the code is exchanged, the token stored write-only, the
// state consumed, and the completion page names the connected account.
func TestCovauthMastodonOAuthCallbackSuccess(t *testing.T) {
	// The mock instance listens on 127.0.0.1; lift the SSRF dial guard
	// through the seam the mastodon package provides for exactly this.
	mastodon.SetAllowPrivateHostsForTest(true)
	t.Cleanup(func() { mastodon.SetAllowPrivateHostsForTest(false) })

	instance := covauthMockMastodonInstance(t)
	s := newTestServer(t)
	token := createTestSession(t, s)
	noteID, state := covauthMastodonOAuthFixture(t, s, instance.URL)

	r := httptest.NewRequest(http.MethodGet, "/oauth/mastodon/callback?code=authcode123&state="+state, nil)
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	s.handleMastodonOAuthCallback(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("callback: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Fatalf("content type = %q", ct)
	}
	body := w.Body.String()
	for _, want := range []string{
		"Mastodon login complete",
		"Logged in as @tester@masto.example",
		`href="/note/` + strconv.FormatInt(noteID, 10) + `"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("completion page must contain %q, got: %s", want, body)
		}
	}

	// The token is stored on the note's config row.
	var storedToken, storedInstance string
	if err := s.db.QueryRow(`SELECT access_token, instance FROM ct_mastodon_config WHERE note_id = ?`, noteID).
		Scan(&storedToken, &storedInstance); err != nil {
		t.Fatalf("load mastodon config: %v", err)
	}
	if storedToken != "covauth-token-123" {
		t.Fatalf("stored token = %q", storedToken)
	}
	if storedInstance != instance.URL {
		t.Fatalf("stored instance = %q, want %q", storedInstance, instance.URL)
	}

	// The account was cached for the view.
	var accountJSON string
	if err := s.db.QueryRow(`SELECT COALESCE(account_json, '') FROM ct_mastodon_config WHERE note_id = ?`, noteID).
		Scan(&accountJSON); err != nil {
		t.Fatalf("load account json: %v", err)
	}
	if !strings.Contains(accountJSON, "tester@masto.example") {
		t.Fatalf("account_json = %q", accountJSON)
	}

	// The state row is single-use: consumed by the successful login.
	var stateRows int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM ct_mastodon_oauth WHERE note_id = ?`, noteID).Scan(&stateRows); err != nil {
		t.Fatalf("count oauth rows: %v", err)
	}
	if stateRows != 0 {
		t.Fatalf("oauth state must be consumed, have %d rows", stateRows)
	}

	// Replaying the same callback now fails (state unknown) with an error page.
	r = httptest.NewRequest(http.MethodGet, "/oauth/mastodon/callback?code=authcode123&state="+state, nil)
	r.Header.Set("Authorization", "Bearer "+token)
	w = httptest.NewRecorder()
	s.handleMastodonOAuthCallback(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("replayed callback: expected 400, got %d", w.Code)
	}
}

func TestCovauthMastodonOAuthCallbackMissingCodeOrState(t *testing.T) {
	s := newTestServer(t)
	token := createTestSession(t, s)
	if err := (&mastodon.Plugin{}).InitSchema(s.db.DB); err != nil {
		t.Fatalf("mastodon schema: %v", err)
	}

	// No code and no state at all -> CompleteOAuth's bad-request error page.
	r := httptest.NewRequest(http.MethodGet, "/oauth/mastodon/callback", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	s.handleMastodonOAuthCallback(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("empty callback: expected 400, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "missing code or state") {
		t.Fatalf("error page must explain the missing parameters, got: %s", w.Body.String())
	}
}

func TestCovauthServeOAuthDonePageWhoFallbacks(t *testing.T) {
	s := newTestServer(t)

	cases := []struct {
		name string
		acct mastodon.Account
		want string
	}{
		{"acct preferred", mastodon.Account{Acct: "alice@masto.example", DisplayName: "Alice"}, "Logged in as @alice@masto.example"},
		{"leading @ is not doubled", mastodon.Account{Acct: "@alice@masto.example"}, "Logged in as @alice@masto.example"},
		{"display name fallback", mastodon.Account{DisplayName: "Alice"}, "Logged in as @Alice"},
		{"empty account", mastodon.Account{}, "Logged in as your account"},
		{"whitespace acct falls back", mastodon.Account{Acct: "   ", DisplayName: "Bob"}, "Logged in as @Bob"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			s.serveOAuthDonePage(w, 42, tc.acct)
			if w.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d", w.Code)
			}
			if !strings.Contains(w.Body.String(), tc.want) {
				t.Fatalf("done page must contain %q, got: %s", tc.want, w.Body.String())
			}
			if !strings.Contains(w.Body.String(), `href="/note/42"`) {
				t.Fatalf("done page must link back to the note, got: %s", w.Body.String())
			}
		})
	}
}

func TestCovauthServeOAuthErrorPageVariants(t *testing.T) {
	s := newTestServer(t)

	// Without a note id the back-link goes to the app root.
	w := httptest.NewRecorder()
	s.serveOAuthErrorPage(w, fmt.Errorf("boom <b>bold</b>"), 0)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, `href="/"`) {
		t.Fatalf("error page without note must link to /, got: %s", body)
	}
	// The error text is instance-influenced: it must be HTML-escaped.
	if strings.Contains(body, "<b>bold</b>") || !strings.Contains(body, "&lt;b&gt;bold&lt;/b&gt;") {
		t.Fatalf("error page must escape the error text, got: %s", body)
	}

	// With a note id the back-link points at the note.
	w = httptest.NewRecorder()
	s.serveOAuthErrorPage(w, fmt.Errorf("boom"), 77)
	if !strings.Contains(w.Body.String(), `href="/note/77"`) {
		t.Fatalf("error page must link back to note 77, got: %s", w.Body.String())
	}
}
