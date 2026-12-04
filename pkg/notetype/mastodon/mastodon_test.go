package mastodon

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/i5heu/MentisEterna/pkg/notetype"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
	"pgregory.net/rapid"
)

// The SSRF dial guard refuses httptest listeners on 127.0.0.1; the mock
// Mastodon instance below lives on one, so the whole package runs with the
// guard's test seam enabled.
func TestMain(m *testing.M) {
	allowPrivateHosts = true
	m.Run()
}

// TestPluginHarness runs the standard plugin battery.
func TestPluginHarness(t *testing.T) {
	plugintest.Run(t, &Plugin{}, plugintest.TestData{
		ValidPayload:   `{"instance":"https://mastodon.social","poll_minutes":15,"client_name":"My Custom App","client_website":"https://my-site.example"}`,
		InvalidPayload: `{"instance":"https://mastodon.social","client_website":"javascript:alert(1)"}`,
	})
}

// --- mock Mastodon instance ---

// mockMastodon is a minimal Mastodon API double: it records the requests it
// received and serves canned responses.
type mockMastodon struct {
	srv      *httptest.Server
	instance string

	// validCode is the authorization code the /oauth/token endpoint accepts.
	validCode string

	mu    sync.Mutex // guards auths, posts and apps
	auths []string
	posts []map[string]any
	apps  []url.Values
}

func newMockMastodon(t *testing.T) *mockMastodon {
	t.Helper()
	m := &mockMastodon{validCode: "code-ok"}
	mux := http.NewServeMux()

	mux.HandleFunc("/api/v1/apps", m.handleOAuthApps)
	mux.HandleFunc("/oauth/token", m.handleOAuthToken)

	mux.HandleFunc("/api/v1/accounts/verify_credentials", func(w http.ResponseWriter, r *http.Request) {
		m.recordAuth(r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"id":"1","username":"alice","acct":"alice@example.org","display_name":"Alice","url":"https://example.org/@alice","avatar":"https://example.org/a.png"}`)
	})

	mux.HandleFunc("/api/v1/statuses", func(w http.ResponseWriter, r *http.Request) {
		m.recordAuth(r)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		m.mu.Lock()
		m.posts = append(m.posts, body)
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"id":"42","url":"https://example.org/@alice/42","content":"<p>Hello <b>world</b>!</p>","visibility":"public","created_at":"2026-06-01T12:00:00.000Z"}`)
	})

	mux.HandleFunc("/api/v1/notifications", func(w http.ResponseWriter, r *http.Request) {
		m.recordAuth(r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `[
			{"id":"n1","type":"mention","created_at":"2026-06-01T11:00:00.000Z",
			 "account":{"id":"2","username":"bob","acct":"bob@example.org","display_name":"Bob","url":"https://example.org/@bob","avatar":"https://example.org/b.png"},
			 "status":{"id":"7","url":"https://example.org/@bob/7","content":"<p>Hi <span class=\"h-card\">@alice</span> &amp; welcome!</p>","visibility":"public","created_at":"2026-06-01T11:00:00.000Z"}},
			{"id":"n2","type":"follow","created_at":"2026-06-01T10:00:00.000Z",
			 "account":{"id":"3","username":"carol","acct":"carol@example.org","display_name":"Carol","url":"https://example.org/@carol","avatar":"https://example.org/c.png"}}
		]`)
	})

	m.srv = httptest.NewServer(mux)
	t.Cleanup(m.srv.Close)
	m.instance = m.srv.URL
	return m
}

// handleOAuthApps serves POST /api/v1/apps: it records the registration and
// hands out fixed client credentials.
func (m *mockMastodon) handleOAuthApps(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	m.mu.Lock()
	m.apps = append(m.apps, r.PostForm)
	m.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprint(w, `{"id":"999","client_id":"cid-mock","client_secret":"csec-mock","name":"MentisEterna"}`)
}

// handleOAuthToken serves POST /oauth/token: it validates the
// authorization-code exchange against the recorded app registration and
// issues the fixed user token.
func (m *mockMastodon) handleOAuthToken(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	m.mu.Lock()
	app := m.lastApp()
	m.mu.Unlock()
	if app == nil {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprint(w, `{"error":"invalid_request","error_description":"no app registered"}`)
		return
	}
	for _, k := range []string{"client_id", "client_secret"} {
		want := "csec-mock"
		if k == "client_id" {
			want = "cid-mock"
		}
		if r.PostForm.Get(k) != want {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintf(w, `{"error":"invalid_grant","error_description":"%s mismatch"}`, k)
			return
		}
	}
	if r.PostForm.Get("redirect_uri") != app.Get("redirect_uris") {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprint(w, `{"error":"invalid_grant","error_description":"redirect_uri mismatch"}`)
		return
	}
	if r.PostForm.Get("grant_type") != "authorization_code" {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprint(w, `{"error":"unsupported_grant_type"}`)
		return
	}
	if r.PostForm.Get("code") != m.validCode {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprint(w, `{"error":"invalid_grant","error_description":"bad code"}`)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprint(w, `{"access_token":"tok-oauth","token_type":"Bearer","scope":"read:accounts read:notifications write:statuses"}`)
}

// lastApp returns the most recent app registration (caller holds m.mu).
func (m *mockMastodon) lastApp() url.Values {
	if len(m.apps) == 0 {
		return nil
	}
	return m.apps[len(m.apps)-1]
}

func (m *mockMastodon) recordAuth(r *http.Request) {
	m.mu.Lock()
	m.auths = append(m.auths, r.Header.Get("Authorization"))
	m.mu.Unlock()
}

// snapshot returns copies of the recorded posts and auth headers.
func (m *mockMastodon) snapshot() (posts []map[string]any, auths []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]map[string]any(nil), m.posts...), append([]string(nil), m.auths...)
}

// --- DB helpers ---

// newTestDB opens an in-memory DB with the notes table + plugin schema.
func newTestDB(t *testing.T) *sql.DB {
	t.Helper()
	return plugintest.DB(t, &Plugin{}).DB
}

// saveConfig persists a config payload for a note through the plugin's own
// SaveConfig (the production write path).
func saveConfig(t *testing.T, d *sql.DB, noteID int64, payload string) {
	t.Helper()
	tx, err := d.Begin()
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	if err := (&Plugin{}).SaveConfig(context.Background(), tx, 0, noteID, json.RawMessage(payload)); err != nil {
		_ = tx.Rollback()
		t.Fatalf("SaveConfig: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

// setStoredToken plants an access token the way the OAuth completion does
// (SaveConfig never carries one — login is OAuth-only).
func setStoredToken(t *testing.T, d *sql.DB, noteID int64, token string) {
	t.Helper()
	if _, err := d.Exec(`UPDATE ct_mastodon_config SET access_token = ? WHERE note_id = ?`, token, noteID); err != nil {
		t.Fatalf("set stored token: %v", err)
	}
}

// createNote inserts a mastodon-typed note and returns its id.
func createNote(t *testing.T, d *sql.DB, title string) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO notes (title, type) VALUES (?, ?)`, title, PluginID)
	if err != nil {
		t.Fatalf("insert note: %v", err)
	}
	id, _ := res.LastInsertId()
	return id
}

// --- config validation ---

func TestValidateConfig(t *testing.T) {
	p := &Plugin{}
	cases := map[string]struct {
		payload string
		wantErr bool
	}{
		// Empty payload is a no-op save (defaults apply).
		"empty payload": {payload: ``, wantErr: false},
		// A well-formed instance + poll is the canonical shape (no token —
		// login is OAuth-only).
		"valid": {payload: `{"instance":"https://mastodon.social","poll_minutes":15}`, wantErr: false},
		// Legacy clients may still send an access_token; it is ignored,
		// never stored (tokens only ever arrive via the OAuth callback).
		"legacy token payload": {payload: `{"instance":"https://mastodon.social","access_token":"tok","poll_minutes":15}`, wantErr: false},
		// Trailing slashes are normalized away, not rejected.
		"trailing slash": {payload: `{"instance":"https://mastodon.social/","poll_minutes":30}`, wantErr: false},
		// ftp:// must fail: only http(s) instances exist.
		"bad scheme": {payload: `{"instance":"ftp://mastodon.social"}`, wantErr: true},
		// No host means no API to talk to.
		"no host": {payload: `{"instance":"https://"}`, wantErr: true},
		// The Mastodon REST API lives at the instance ROOT; a path would
		// silently break every API call.
		"instance with path": {payload: `{"instance":"https://example.org/masto"}`, wantErr: true},
		// Poll below the floor would hammer the instance API.
		"poll too small": {payload: `{"instance":"https://mastodon.social","poll_minutes":1}`, wantErr: true},
		// Poll above the ceiling is a misconfiguration.
		"poll too large": {payload: `{"instance":"https://mastodon.social","poll_minutes":10000}`, wantErr: true},
		// client_name (the "via <name>" under posts) is optional…
		"valid client name": {payload: `{"instance":"https://mastodon.social","client_name":"My Notes App"}`, wantErr: false},
		// …may be empty (default app name)…
		"empty client name": {payload: `{"instance":"https://mastodon.social","client_name":""}`, wantErr: false},
		// …but is capped at Mastodon's own app-name limit of 60 chars…
		"client name too long": {payload: `{"instance":"https://mastodon.social","client_name":"` + strings.Repeat("x", 61) + `"}`, wantErr: true},
		// …and must be a string, not a number.
		"client name not a string": {payload: `{"instance":"https://mastodon.social","client_name":42}`, wantErr: true},
		// Control characters in a name shown on every post are a no.
		"client name control char": {payload: `{"instance":"https://mastodon.social","client_name":"bad\u0001name"}`, wantErr: true},
		// The website link (where the "via <name>" attribution points) is
		// optional and must be an absolute http(s) URL…
		"valid client website":    {payload: `{"instance":"https://mastodon.social","client_website":"https://my-site.example/about"}`, wantErr: false},
		"empty client website":    {payload: `{"instance":"https://mastodon.social","client_website":""}`, wantErr: false},
		"client website ftp":      {payload: `{"instance":"https://mastodon.social","client_website":"ftp://my-site.example"}`, wantErr: true},
		"client website relative": {payload: `{"instance":"https://mastodon.social","client_website":"/about"}`, wantErr: true},
		// …and never a script URL: the link is rendered on the instance.
		"client website javascript": {payload: `{"instance":"https://mastodon.social","client_website":"javascript:alert(1)"}`, wantErr: true},
		// A malformed JSON payload must fail loudly, not corrupt the row.
		"invalid json": {payload: `{instance}`, wantErr: true},
	}
	for name, tc := range cases {
		tc := tc
		t.Run(name, func(t *testing.T) {
			err := p.ValidateConfig(json.RawMessage(tc.payload))
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateConfig(%s) error = %v, wantErr %v", tc.payload, err, tc.wantErr)
			}
		})
	}
}

// --- server-side-only token semantics ---

// TestConfigTokenNeverLeavesServer pins the OAuth-only config contract: the
// config payload carries NO token field, the stored token survives config
// saves, LoadConfig only reports access_token_set, and clear_token
// ("Disconnect") is the one way to remove the token.
func TestConfigTokenNeverLeavesServer(t *testing.T) {
	d := newTestDB(t)
	noteID := createNote(t, d, "Masto")
	p := &Plugin{}

	// Configured + a token the way the OAuth completion leaves it.
	saveConfig(t, d, noteID, `{"instance":"https://mastodon.social","poll_minutes":15}`)
	setStoredToken(t, d, noteID, "oauth-secret-token")

	// LoadConfig reports the token exists but never includes one.
	raw, err := p.LoadConfig(context.Background(), d, 0, noteID)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if strings.Contains(string(raw), `"access_token":`) {
		t.Errorf("LoadConfig payload carries a token: %s", raw)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !cfg.AccessTokenSet {
		t.Error("access_token_set = false while a token is stored")
	}

	// The loaded payload must itself validate (the harness round-trip relies
	// on it and the UI re-saves exactly this shape).
	if err := p.ValidateConfig(raw); err != nil {
		t.Errorf("loaded config fails validation: %v", err)
	}

	// Re-saving the loaded payload keeps the stored token.
	saveConfig(t, d, noteID, string(raw))
	row, ok, err := loadConfigRow(d, noteID)
	if err != nil || !ok {
		t.Fatalf("loadConfigRow: %v ok=%v", err, ok)
	}
	if row.Token != "oauth-secret-token" {
		t.Errorf("config save wiped the stored token, got %q", row.Token)
	}

	// clear_token ("Disconnect") removes it.
	if _, err := p.HandleAction(context.Background(), d, 0, noteID, "clear_token", nil); err != nil {
		t.Fatalf("clear_token: %v", err)
	}
	row, _, err = loadConfigRow(d, noteID)
	if err != nil {
		t.Fatalf("loadConfigRow: %v", err)
	}
	if row.Token != "" {
		t.Errorf("clear_token left the token: %q", row.Token)
	}
}

// --- actions against the mock instance ---

func TestActionsPostStatus(t *testing.T) {
	d := newTestDB(t)
	mock := newMockMastodon(t)
	noteID := createNote(t, d, "Masto")
	saveConfig(t, d, noteID, fmt.Sprintf(`{"instance":%q,"poll_minutes":15}`, mock.instance))
	setStoredToken(t, d, noteID, "tok-1")
	p := &Plugin{}

	res, err := p.HandleAction(context.Background(), d, 0, noteID, "post_status",
		json.RawMessage(`{"status":"Hello from MentisEterna!"}`))
	if err != nil {
		t.Fatalf("post_status: %v", err)
	}
	post := res.(PostResult)
	if post.ID != "42" || post.URL == "" {
		t.Errorf("unexpected post result: %+v", post)
	}
	if post.Text != "Hello world!" {
		t.Errorf("post text not flattened from HTML: %q", post.Text)
	}

	posts, auths := mock.snapshot()
	if len(posts) != 1 {
		t.Fatalf("mock received %d posts, want 1", len(posts))
	}
	if posts[0]["status"] != "Hello from MentisEterna!" {
		t.Errorf("server received status %v", posts[0]["status"])
	}
	if posts[0]["visibility"] != "public" {
		t.Errorf("default visibility not applied: %v", posts[0]["visibility"])
	}
	if auths[0] != "Bearer tok-1" {
		t.Errorf("auth header %q", auths[0])
	}
}

func TestActionsPostStatusErrors(t *testing.T) {
	d := newTestDB(t)
	mock := newMockMastodon(t)
	noteID := createNote(t, d, "Masto")
	saveConfig(t, d, noteID, fmt.Sprintf(`{"instance":%q}`, mock.instance))
	setStoredToken(t, d, noteID, "tok-1")
	p := &Plugin{}

	cases := map[string]struct {
		params string
	}{
		// An empty toot is a client error, never an API call.
		"empty status": {params: `{"status":"   "}`},
		// Mastodon only knows these four visibilities.
		"bad visibility": {params: `{"status":"hi","visibility":"friends"}`},
		// Malformed params must 400, not 500.
		"malformed params": {params: `{status}`},
		// Missing params entirely.
		"no params": {params: ``},
	}
	for name, tc := range cases {
		tc := tc
		t.Run(name, func(t *testing.T) {
			_, err := p.HandleAction(context.Background(), d, 0, noteID, "post_status", json.RawMessage(tc.params))
			var bad *notetype.BadRequestError
			if !errors.As(err, &bad) {
				t.Fatalf("post_status(%s) error = %v, want BadRequestError", tc.params, err)
			}
		})
	}

	// Unconfigured note: every API action refuses with a caller-visible 400.
	freshNote := createNote(t, d, "Unconfigured")
	_, err := p.HandleAction(context.Background(), d, 0, freshNote, "post_status", json.RawMessage(`{"status":"hi"}`))
	var bad *notetype.BadRequestError
	if !errors.As(err, &bad) {
		t.Fatalf("unconfigured post_status error = %v, want BadRequestError", err)
	}
}

func TestActionsRefreshAndTestConnection(t *testing.T) {
	d := newTestDB(t)
	mock := newMockMastodon(t)
	noteID := createNote(t, d, "Masto")
	saveConfig(t, d, noteID, fmt.Sprintf(`{"instance":%q,"poll_minutes":15}`, mock.instance))
	setStoredToken(t, d, noteID, "tok-1")
	p := &Plugin{}

	// test_connection caches the account for the view.
	res, err := p.HandleAction(context.Background(), d, 0, noteID, "test_connection", nil)
	if err != nil {
		t.Fatalf("test_connection: %v", err)
	}
	test := res.(TestResult)
	if !test.OK || test.Acct != "alice@example.org" {
		t.Fatalf("unexpected test result: %+v", test)
	}

	// First refresh stores both mock notifications; the second is idempotent.
	res, err = p.HandleAction(context.Background(), d, 0, noteID, "refresh_notifications", nil)
	if err != nil {
		t.Fatalf("refresh_notifications: %v", err)
	}
	if diff := cmp.Diff(RefreshResult{NewCount: 2, Total: 2}, res); diff != "" {
		t.Errorf("first refresh mismatch (-want +got):\n%s", diff)
	}
	res, err = p.HandleAction(context.Background(), d, 0, noteID, "refresh_notifications", nil)
	if err != nil {
		t.Fatalf("refresh_notifications (2nd): %v", err)
	}
	if diff := cmp.Diff(RefreshResult{NewCount: 0, Total: 2}, res); diff != "" {
		t.Errorf("second refresh mismatch (-want +got):\n%s", diff)
	}

	// The view serves the stored notifications (newest first) without any
	// network call and shows the cached account.
	viewAny, err := p.BuildView(context.Background(), d, 0, noteID)
	if err != nil {
		t.Fatalf("BuildView: %v", err)
	}
	view := viewAny.(View)
	if !view.Configured || view.Account == nil || view.Account.Acct != "alice@example.org" {
		t.Errorf("view not configured/account missing: %+v", view)
	}
	if len(view.Notifications) != 2 {
		t.Fatalf("view has %d notifications, want 2", len(view.Notifications))
	}
	first := view.Notifications[0]
	if first.ID != "n1" || first.Type != "mention" || first.Acct != "bob@example.org" {
		t.Errorf("first notification mismatch: %+v", first)
	}
	// HTML content must arrive flattened — the UI never renders raw HTML.
	if strings.Contains(first.StatusText, "<span") || strings.Contains(first.StatusText, "&amp;") {
		t.Errorf("status text still contains markup/entities: %q", first.StatusText)
	}
	if first.StatusText != "Hi @alice & welcome!" {
		t.Errorf("unexpected flattened status text: %q", first.StatusText)
	}
	// A follow notification carries no status — the row must not 500 on it.
	second := view.Notifications[1]
	if second.ID != "n2" || second.StatusText != "" {
		t.Errorf("follow notification mismatch: %+v", second)
	}
}

func TestHandleActionUnknown(t *testing.T) {
	d := newTestDB(t)
	noteID := createNote(t, d, "Masto")
	_, err := (&Plugin{}).HandleAction(context.Background(), d, 0, noteID, "no-such-action", nil)
	if !errors.Is(err, notetype.ErrUnknownAction) {
		t.Fatalf("unknown action error = %v, want ErrUnknownAction", err)
	}
}

// --- cron refresh ---

func TestRefreshDueNotes(t *testing.T) {
	d := newTestDB(t)
	mock := newMockMastodon(t)

	// due: last_refresh long past → refresh.
	due := createNote(t, d, "due")
	saveConfig(t, d, due, fmt.Sprintf(`{"instance":%q,"poll_minutes":15}`, mock.instance))
	setStoredToken(t, d, due, "tok")

	// fresh: last_refresh just stamped → skipped by the throttle.
	fresh := createNote(t, d, "fresh")
	saveConfig(t, d, fresh, fmt.Sprintf(`{"instance":%q,"poll_minutes":15}`, mock.instance))
	setStoredToken(t, d, fresh, "tok")
	if _, err := d.Exec(`UPDATE ct_mastodon_config SET last_refresh = ? WHERE note_id = ?`, nowUTC(), fresh); err != nil {
		t.Fatalf("stamp fresh: %v", err)
	}

	// unconfigured: no instance/token → never listed.
	createNote(t, d, "unconfigured")

	n, err := refreshDueNotes(context.Background(), d, nil)
	if err != nil {
		t.Fatalf("refreshDueNotes: %v", err)
	}
	if n != 1 {
		t.Fatalf("refreshed %d notes, want 1 (the fresh one is throttled)", n)
	}
	total, err := countNotifications(d, due)
	if err != nil || total != 2 {
		t.Fatalf("due note has %d notifications (err %v), want 2", total, err)
	}
	total, err = countNotifications(d, fresh)
	if err != nil || total != 0 {
		t.Fatalf("fresh note has %d notifications (err %v), want 0 — it was not due", total, err)
	}

	// Force payload: the throttled note refreshes anyway.
	n, err = refreshDueNotes(context.Background(), d, marshalNoErr(t, map[string]any{"note_id": fresh, "force": true}))
	if err != nil {
		t.Fatalf("refreshDueNotes (force): %v", err)
	}
	if n != 1 {
		t.Fatalf("forced refresh covered %d notes, want 1", n)
	}
	total, err = countNotifications(d, fresh)
	if err != nil || total != 2 {
		t.Fatalf("forced note has %d notifications (err %v), want 2", total, err)
	}
}

// marshalNoErr is a test helper: json.Marshal with a fatal on error.
func marshalNoErr(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}

// --- pure helpers: property-based tests ---

// Property: htmlToText flattens entity/tag markup the way the UI needs it:
// handled entities never survive, real tags never survive, whitespace
// collapses. (Idempotency is deliberately NOT claimed: a text that decodes
// &lt;script&gt; to <script> is correct display-wise — the UI interpolates
// it as plain text — and re-flattening such text is a use that does not
// exist.)
func TestHTMLToTextProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		raw := rapid.SampledFrom([]string{
			"plain text",
			"<p>hello</p>",
			"<p>a &amp; b</p>",
			"<b>bold</b> <i>italic</i>",
			"  spaced   out  ",
			"&lt;script&gt;alert(1)&lt;/script&gt;",
			"<p>Hi <span class=\"h-card\">@alice</span> &amp; welcome!</p>",
			"",
		}).Draw(rt, "raw")
		got := htmlToText(raw)
		// Failure mode: a surviving entity would display literally
		// ("&amp;" instead of "&").
		for _, ent := range []string{"&amp;", "&lt;", "&gt;", "&quot;", "&#39;", "&#x27;", "&apos;", "&nbsp;"} {
			if strings.Contains(got, ent) {
				t.Fatalf("htmlToText(%q) kept entity %s: %q", raw, ent, got)
			}
		}
		// Failure mode: a surviving tag would leak markup into the UI.
		if strings.Contains(got, "<p>") || strings.Contains(got, "<b>") || strings.Contains(got, "<span") {
			t.Fatalf("htmlToText(%q) kept a tag: %q", raw, got)
		}
		// Failure mode: un-collapsed whitespace runs render as gaps.
		if strings.Contains(got, "  ") || got != strings.TrimSpace(got) {
			t.Fatalf("htmlToText(%q) left uncollapsed whitespace: %q", raw, got)
		}
	})
}

// Property: normalizeInstance is idempotent and slash-insensitive for valid
// instance URLs.
func TestNormalizeInstanceProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		scheme := rapid.SampledFrom([]string{"http", "https"}).Draw(rt, "scheme")
		host := rapid.StringMatching(`^[a-z0-9-]+(\.[a-z0-9-]+)*$`).Draw(rt, "host")
		raw := fmt.Sprintf("%s://%s", scheme, host)
		first, err := normalizeInstance(raw)
		if err != nil {
			t.Fatalf("normalizeInstance(%q) unexpected error: %v", raw, err)
		}
		// Failure mode: a non-canonical first pass would make every later
		// save rewrite the stored instance (dirt churn).
		second, err := normalizeInstance(first)
		if err != nil {
			t.Fatalf("normalizeInstance(%q) second pass error: %v", first, err)
		}
		if first != second {
			t.Fatalf("normalizeInstance not idempotent: %q vs %q", first, second)
		}
		// Failure mode: users paste instance URLs with trailing slashes;
		// both forms must address the same instance.
		withSlash, err := normalizeInstance(raw + "/")
		if err != nil {
			t.Fatalf("normalizeInstance(%q/) error: %v", raw, err)
		}
		if withSlash != first {
			t.Fatalf("trailing slash changed the instance: %q vs %q", withSlash, first)
		}
	})
}

// pollDue: an empty or unparseable stamp is always due; a recent stamp
// within the interval is not.
func TestPollDue(t *testing.T) {
	cases := map[string]struct {
		last string
		mins int
		want bool
	}{
		// A never-refreshed note is due immediately.
		"empty stamp": {last: "", mins: 15, want: true},
		// Garbage stamps (legacy/foreign rows) must not wedge the cron.
		"garbage stamp": {last: "yesterday", mins: 15, want: true},
		// The canonical writer's exact format, long past.
		"old stamp": {last: "2020-01-01T00:00:00.000Z", mins: 15, want: true},
	}
	for name, tc := range cases {
		tc := tc
		t.Run(name, func(t *testing.T) {
			if got := pollDue(tc.last, tc.mins); got != tc.want {
				t.Fatalf("pollDue(%q, %d) = %v, want %v", tc.last, tc.mins, got, tc.want)
			}
		})
	}
}

// --- customizable client (app) name ---

// TestConfigClientNameRoundTrip pins the client_name/client_website config
// contract: both save/load with the same shape, trim to a canonical form,
// and survive re-saving the loaded payload.
func TestConfigClientNameRoundTrip(t *testing.T) {
	d := newTestDB(t)
	noteID := createNote(t, d, "Masto")
	p := &Plugin{}

	saveConfig(t, d, noteID, `{"instance":"https://mastodon.social","poll_minutes":15,"client_name":"  My Notes App  ","client_website":" https://my-site.example/app "}`)
	raw, err := p.LoadConfig(context.Background(), d, 0, noteID)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if cfg.ClientName != "My Notes App" {
		t.Fatalf("client_name = %q, want the trimmed name", cfg.ClientName)
	}
	if cfg.ClientWebsite != "https://my-site.example/app" {
		t.Fatalf("client_website = %q, want the trimmed URL", cfg.ClientWebsite)
	}
	if err := p.ValidateConfig(raw); err != nil {
		t.Errorf("loaded config fails validation: %v", err)
	}

	// Re-saving the loaded payload keeps both.
	saveConfig(t, d, noteID, string(raw))
	row, _, err := loadConfigRow(d, noteID)
	if err != nil {
		t.Fatalf("loadConfigRow: %v", err)
	}
	if row.ClientName != "My Notes App" || row.ClientWebsite != "https://my-site.example/app" {
		t.Fatalf("row = %+v, want name and website preserved", row)
	}

	// Empty values mean "use the defaults" and stay empty.
	saveConfig(t, d, noteID, `{"instance":"https://mastodon.social","poll_minutes":15,"client_name":"","client_website":""}`)
	row, _, err = loadConfigRow(d, noteID)
	if err != nil {
		t.Fatalf("loadConfigRow: %v", err)
	}
	if row.ClientName != "" || row.ClientWebsite != "" {
		t.Fatalf("row = %+v, want empty identity fields (defaults)", row)
	}
}

// TestInitSchemaMigratesOldConfigTable pins the startup migration: a
// database created before the client_name/client_website columns must gain
// them, and the plugin must keep working on it (CREATE TABLE IF NOT EXISTS
// never alters an existing table).
func TestInitSchemaMigratesOldConfigTable(t *testing.T) {
	d := plugintest.DB(t, &Plugin{}).DB
	// Recreate the pre-client_name table shape.
	if _, err := d.Exec(`DROP TABLE ct_mastodon_config`); err != nil {
		t.Fatalf("drop: %v", err)
	}
	if _, err := d.Exec(`
		CREATE TABLE ct_mastodon_config (
			note_id      INTEGER PRIMARY KEY,
			instance     TEXT    NOT NULL DEFAULT '',
			access_token TEXT    NOT NULL DEFAULT '',
			poll_minutes INTEGER NOT NULL DEFAULT 15,
			account_json TEXT    NOT NULL DEFAULT '',
			last_refresh TEXT    NOT NULL DEFAULT '',
			FOREIGN KEY(note_id) REFERENCES notes(id) ON DELETE CASCADE
		)`); err != nil {
		t.Fatalf("create old table: %v", err)
	}

	// InitSchema must add the missing column — twice (idempotent).
	for i := 0; i < 2; i++ {
		if err := (&Plugin{}).InitSchema(d); err != nil {
			t.Fatalf("InitSchema pass %d: %v", i+1, err)
		}
	}

	noteID := createNote(t, d, "Masto")
	saveConfig(t, d, noteID, `{"instance":"https://mastodon.social","poll_minutes":15,"client_name":"Legacy Migrated","client_website":"https://legacy.example"}`)
	row, _, err := loadConfigRow(d, noteID)
	if err != nil {
		t.Fatalf("loadConfigRow: %v", err)
	}
	if row.ClientName != "Legacy Migrated" || row.ClientWebsite != "https://legacy.example" {
		t.Fatalf("row = %+v, want the migrated columns in use", row)
	}
}
