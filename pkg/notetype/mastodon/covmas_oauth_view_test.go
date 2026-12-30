package mastodon

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/config"
	"github.com/i5heu/MentisEterna/pkg/notetype"
)

// TestCovmasRandomState pins the OAuth state token: 256 bits of randomness,
// hex-encoded, unique per call (a repeated state would break the single-use
// lookup by state).
func TestCovmasRandomState(t *testing.T) {
	s1, err := randomState()
	if err != nil {
		t.Fatalf("randomState: %v", err)
	}
	s2, err := randomState()
	if err != nil {
		t.Fatalf("randomState: %v", err)
	}
	if len(s1) != 64 {
		t.Errorf("state length = %d, want 64 hex chars (32 bytes)", len(s1))
	}
	if _, err := hex.DecodeString(s1); err != nil {
		t.Errorf("state not hex: %v", err)
	}
	if s1 == s2 {
		t.Error("two states must never collide")
	}
}

// TestCovmasConfiguredRedirectBaseEdges pins the public_base_url resolution:
// a configured canonical origin wins, an unparseable or path-carrying value
// is ignored (falling back to the tab origin), and unset means unset.
func TestCovmasConfiguredRedirectBaseEdges(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)

	if got := configuredRedirectBase(); got != "" {
		t.Errorf("unset public_base_url = %q, want empty", got)
	}
	// A path-carrying value is not an origin: ignored, not registered.
	config.Get().Server.PublicBaseURL = "https://notes.example.org/sub"
	if got := configuredRedirectBase(); got != "" {
		t.Errorf("path-carrying public_base_url = %q, want empty (ignored)", got)
	}
	// A non-http scheme is ignored too.
	config.Get().Server.PublicBaseURL = "ftp://notes.example.org"
	if got := configuredRedirectBase(); got != "" {
		t.Errorf("ftp public_base_url = %q, want empty (ignored)", got)
	}
	// A valid origin is normalized (trailing slash dropped).
	config.Get().Server.PublicBaseURL = "https://notes.example.org/"
	if got := configuredRedirectBase(); got != "https://notes.example.org" {
		t.Errorf("valid public_base_url = %q", got)
	}
}

// TestCovmasStartOAuthEdges pins the start action's remaining guards: nil
// db, over-long client name, invalid instance scheme, and instance
// registration failure all fail as caller-visible errors BEFORE any state is
// persisted.
func TestCovmasStartOAuthEdges(t *testing.T) {
	ctx := context.Background()
	p := &Plugin{}
	requirePublicBaseURL(t, "https://app.example")

	// Nil db: graceful 400.
	if _, err := p.HandleAction(ctx, nil, 0, 1, "start_oauth", json.RawMessage(`{"redirect_base":"https://app.example"}`)); err == nil {
		t.Error("nil db must fail start_oauth")
	} else {
		var bad *notetype.BadRequestError
		if !errors.As(err, &bad) {
			t.Fatalf("nil db must be a BadRequestError, got %T", err)
		}
	}

	d := newTestDB(t)
	noteID := createNote(t, d, "Masto")
	mock := newMockMastodon(t)

	// Over-long client name: rejected before registering anything.
	_, err := p.HandleAction(ctx, d, 0, noteID, "start_oauth", json.RawMessage(fmt.Sprintf(
		`{"instance":%q,"redirect_base":"https://app.example","client_name":%q}`,
		mock.instance, strings.Repeat("n", maxClientNameRunes+1))))
	var bad *notetype.BadRequestError
	if !errors.As(err, &bad) {
		t.Fatalf("over-long client_name must be a BadRequestError, got %T: %v", err, err)
	}

	// Invalid instance scheme.
	if _, err := p.HandleAction(ctx, d, 0, noteID, "start_oauth", json.RawMessage(
		`{"instance":"ftp://example.org","redirect_base":"https://app.example"}`)); err == nil {
		t.Error("ftp instance must fail start_oauth")
	}

	// Instance registration failure (the instance refuses /api/v1/apps):
	// caller-visible 400, and NO oauth state row is persisted.
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprint(w, `{"error":"boom"}`)
	}))
	defer errSrv.Close()
	if _, err := p.HandleAction(ctx, d, 0, noteID, "start_oauth", json.RawMessage(fmt.Sprintf(
		`{"instance":%q,"redirect_base":"https://app.example"}`, errSrv.URL))); err == nil {
		t.Error("registration failure must fail start_oauth")
	} else if !errors.As(err, &bad) {
		t.Fatalf("registration failure must be a BadRequestError, got %T", err)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM ct_mastodon_oauth WHERE note_id = ?`, noteID).Scan(&n); err != nil {
		t.Fatalf("count oauth rows: %v", err)
	}
	if n != 0 {
		t.Errorf("failed starts must not persist oauth state, got %d rows", n)
	}
}

// TestCovmasCompleteOAuthEdges pins the completion's failure tolerance: a
// nil db and missing parameters fail, an unparseable created_at fails closed
// (L-9: a state of unknown age must not be honored), and — critically — a
// failing account lookup must NOT fail the login (the token is already
// stored; the view can live without the cached account).
func TestCovmasCompleteOAuthEdges(t *testing.T) {
	ctx := context.Background()
	requirePublicBaseURL(t, "https://app.example")

	if _, err := CompleteOAuth(ctx, nil, "code", "state"); err == nil {
		t.Error("nil db must fail CompleteOAuth")
	}

	// A mock whose account lookup fails but whose token exchange works.
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/apps", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"client_id":"cid","client_secret":"csec"}`)
	})
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"access_token":"tok-oauth","token_type":"Bearer"}`)
	})
	mux.HandleFunc("/api/v1/accounts/verify_credentials", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprint(w, `{"error":"boom"}`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	d := newTestDB(t)
	noteID := createNote(t, d, "Masto")
	p := &Plugin{}
	startAny, err := p.HandleAction(ctx, d, 0, noteID, "start_oauth", json.RawMessage(fmt.Sprintf(
		`{"instance":%q,"redirect_base":"https://app.example"}`, srv.URL)))
	if err != nil {
		t.Fatalf("start_oauth: %v", err)
	}
	state := startAny.(StartOAuthResult).State

	// The account lookup fails: the login still completes, the token is
	// stored, the state is consumed, and the account is simply absent.
	done, err := CompleteOAuth(ctx, d, "any-code", state)
	if err != nil {
		t.Fatalf("account-lookup failure must not fail the login: %v", err)
	}
	if done.NoteID != noteID {
		t.Errorf("note id = %d, want %d", done.NoteID, noteID)
	}
	if done.Account.Acct != "" {
		t.Errorf("account must be absent when the lookup fails, got %+v", done.Account)
	}
	var token string
	if err := d.QueryRow(`SELECT access_token FROM ct_mastodon_config WHERE note_id = ?`, noteID).Scan(&token); err != nil {
		t.Fatalf("read token: %v", err)
	}
	if token != "tok-oauth" {
		t.Errorf("token = %q, want tok-oauth", token)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM ct_mastodon_oauth`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 0 {
		t.Errorf("state must be consumed, got %d rows", n)
	}

	// An unparseable created_at (legacy/foreign row) fails closed (L-9): the
	// state's age cannot be verified, so the exchange is refused and the row
	// is consumed with the flow it belonged to.
	startAny, err = p.HandleAction(ctx, d, 0, noteID, "start_oauth", json.RawMessage(fmt.Sprintf(
		`{"instance":%q,"redirect_base":"https://app.example"}`, srv.URL)))
	if err != nil {
		t.Fatalf("start_oauth (2): %v", err)
	}
	state = startAny.(StartOAuthResult).State
	if _, err := d.Exec(`UPDATE ct_mastodon_oauth SET created_at = 'garbage' WHERE note_id = ?`, noteID); err != nil {
		t.Fatalf("age row: %v", err)
	}
	if _, err := CompleteOAuth(ctx, d, "any-code", state); err == nil {
		t.Error("unparseable created_at must fail closed, not complete the flow")
	}
	if err := d.QueryRow(`SELECT COUNT(*) FROM ct_mastodon_oauth`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 0 {
		t.Errorf("refused state must be consumed, got %d rows", n)
	}
}

// TestCovmasBuildViewEdges pins the view's uncovered branches: nil db and
// config-less notes yield a valid empty view, legacy multi-note databases
// warn loudly, broken cached account JSON is ignored (not fatal), and a
// broken notifications table degrades to a warning instead of failing the
// whole view.
func TestCovmasBuildViewEdges(t *testing.T) {
	ctx := context.Background()
	p := &Plugin{}

	// Nil db: a valid empty view, no error (harness dry-run path).
	viewAny, err := p.BuildView(ctx, nil, 0, 1)
	if err != nil {
		t.Fatalf("BuildView nil db: %v", err)
	}
	view := viewAny.(View)
	if view.PollMinutes != 15 || view.Notifications == nil || view.Configured {
		t.Errorf("nil-db view = %+v", view)
	}

	d := newTestDB(t)

	// No config row: valid, unconfigured, empty notifications.
	bare := createNote(t, d, "Bare")
	viewAny, err = p.BuildView(ctx, d, 0, bare)
	if err != nil {
		t.Fatalf("BuildView bare: %v", err)
	}
	view = viewAny.(View)
	if view.Configured || view.Instance != "" || view.Notifications == nil || len(view.Notifications) != 0 {
		t.Errorf("bare view = %+v", view)
	}

	// Legacy database with TWO mastodon notes: the singleton violation is
	// surfaced as a warning.
	first := createNote(t, d, "First")
	second := createNote(t, d, "Second")
	saveConfig(t, d, first, `{"instance":"https://a.example","poll_minutes":15}`)
	saveConfig(t, d, second, `{"instance":"https://b.example","poll_minutes":15}`)
	viewAny, err = p.BuildView(ctx, d, 0, first)
	if err != nil {
		t.Fatalf("BuildView multi: %v", err)
	}
	view = viewAny.(View)
	warned := false
	for _, w := range view.Warnings {
		if strings.Contains(w, "limited to one") {
			warned = true
		}
	}
	if !warned {
		t.Errorf("multi-note database must warn, got %v", view.Warnings)
	}

	// Broken cached account JSON: ignored, view still renders.
	if _, err := d.Exec(`UPDATE ct_mastodon_config SET account_json = 'not-json{' WHERE note_id = ?`, first); err != nil {
		t.Fatalf("plant account_json: %v", err)
	}
	viewAny, err = p.BuildView(ctx, d, 0, first)
	if err != nil {
		t.Fatalf("BuildView broken account_json: %v", err)
	}
	if view = viewAny.(View); view.Account != nil {
		t.Errorf("broken account_json must yield no account, got %+v", view.Account)
	}

	// Valid JSON but no acct: also no account (an empty handle renders
	// nothing useful).
	if _, err := d.Exec(`UPDATE ct_mastodon_config SET account_json = '{"id":"1"}' WHERE note_id = ?`, first); err != nil {
		t.Fatalf("plant account_json: %v", err)
	}
	viewAny, err = p.BuildView(ctx, d, 0, first)
	if err != nil {
		t.Fatalf("BuildView acct-less account_json: %v", err)
	}
	if view = viewAny.(View); view.Account != nil {
		t.Errorf("acct-less account_json must yield no account, got %+v", view.Account)
	}

	// A dropped notifications table degrades to a warning, not a failed
	// view (the settings panel must still render).
	if _, err := d.Exec(`DROP TABLE ct_mastodon_notifications`); err != nil {
		t.Fatalf("drop: %v", err)
	}
	viewAny, err = p.BuildView(ctx, d, 0, first)
	if err != nil {
		t.Fatalf("BuildView dropped notifications table: %v", err)
	}
	view = viewAny.(View)
	warned = false
	for _, w := range view.Warnings {
		if strings.Contains(w, "notifications unavailable") {
			warned = true
		}
	}
	if !warned {
		t.Errorf("dropped notifications table must warn, got %v", view.Warnings)
	}
}
