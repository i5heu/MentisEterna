package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/internal/db"
)

func TestCovauthInitAdminPasswordGeneratesOnce(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	t.Setenv("MENTIS_INITIAL_PASSWORD", "test-initial-password-123")

	has, err := d.HasAdminPassword()
	if err != nil || has {
		t.Fatalf("fresh db must have no admin password: has=%v err=%v", has, err)
	}

	// First call stores the password from MENTIS_INITIAL_PASSWORD (§3.15).
	if err := initAdminPassword(d); err != nil {
		t.Fatalf("initAdminPassword: %v", err)
	}
	has, err = d.HasAdminPassword()
	if err != nil || !has {
		t.Fatalf("after initAdminPassword: has=%v err=%v", has, err)
	}

	// Second call is a no-op: the stored hash must not change.
	var hash1 string
	if err := d.QueryRow(`SELECT password_hash FROM auth WHERE username = 'admin'`).Scan(&hash1); err != nil {
		t.Fatalf("read hash: %v", err)
	}
	if err := initAdminPassword(d); err != nil {
		t.Fatalf("initAdminPassword: %v", err)
	}
	var hash2 string
	if err := d.QueryRow(`SELECT password_hash FROM auth WHERE username = 'admin'`).Scan(&hash2); err != nil {
		t.Fatalf("read hash: %v", err)
	}
	if hash1 != hash2 {
		t.Fatal("initAdminPassword must not overwrite an existing password")
	}
	var count int
	if err := d.QueryRow(`SELECT COUNT(*) FROM auth`).Scan(&count); err != nil {
		t.Fatalf("count auth rows: %v", err)
	}
	if count != 1 {
		t.Fatalf("auth rows = %d, want exactly 1", count)
	}
}

func TestCovauthCleanRequestPath(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", "/"},
		{"   ", "/"},
		{"/", "/"},
		{"foo", "/foo"},
		{"/foo", "/foo"},
		{"/foo/", "/foo"},
		{"/foo//bar", "/foo/bar"},
		{"/foo/../bar", "/bar"},
		{"/foo/./bar", "/foo/bar"},
		{"  /notes/1  ", "/notes/1"},
	}
	for _, tc := range cases {
		if got := cleanRequestPath(tc.in); got != tc.want {
			t.Errorf("cleanRequestPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestCovauthIsAPIPathExtended(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{"/ws", true},
		{"/session", true},
		{"/logout", true},
		{"/jobs", true},
		{"/jobs/42", true},
		{"/jobs/stats", true},
		{"/mcp", true},
		{"/mcp/", true},
		{"/webauthn/login/begin", true},
		{"/webauthn/register/finish", true},
		{"/files", true},
		{"/files/9/ocr", true},
		{"/system/stats", true},
		{"/system/ai-status", true},
		{"/backup/trigger", true},
		{"/maintenance/reindex", true},
		{"/tags?q=x", true},
		{"/oauth/mastodon/callback", false}, // not an API path (HTML page)
		{"/login", false},
		{"/recordaudio/", false},
		{"/ingest/audio", true}, // bearer-token endpoints: no-store, never cached
		{"/ingest/web", true},
		{"/devices", true},
		{"/healthz", false},
	}
	for _, tc := range cases {
		if got := isAPIPath(tc.path); got != tc.want {
			t.Errorf("isAPIPath(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

func TestCovauthIsSensitivePath(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{"/login", true},
		{"/webauthn/login/begin", true},
		{"/oauth/mastodon/callback", true},
		{"/notes", true}, // API paths are sensitive
		{"/system/stats", true},
		{"/", false},
		{"/static/app.js", false},
		{"/recordaudio/", false},
		{"/file/1/2", true}, // /file/ is an API path
	}
	for _, tc := range cases {
		if got := isSensitivePath(tc.path); got != tc.want {
			t.Errorf("isSensitivePath(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

func TestCovauthSessionTokenFromRequestPrecedence(t *testing.T) {
	// Bearer wins over cookie.
	r := httptest.NewRequest(http.MethodGet, "/notes", nil)
	r.Header.Set("Authorization", "Bearer bearer-tok")
	r.AddCookie(&http.Cookie{Name: authCookieName, Value: "cookie-tok"})
	if got := sessionTokenFromRequest(r); got != "bearer-tok" {
		t.Fatalf("bearer+cookie: got %q, want bearer-tok", got)
	}

	// Cookie alone.
	r = httptest.NewRequest(http.MethodGet, "/notes", nil)
	r.AddCookie(&http.Cookie{Name: authCookieName, Value: "cookie-tok"})
	if got := sessionTokenFromRequest(r); got != "cookie-tok" {
		t.Fatalf("cookie only: got %q", got)
	}

	// Neither.
	r = httptest.NewRequest(http.MethodGet, "/notes", nil)
	if got := sessionTokenFromRequest(r); got != "" {
		t.Fatalf("no credentials: got %q", got)
	}

	// Non-Bearer authorization scheme is ignored.
	r = httptest.NewRequest(http.MethodGet, "/notes", nil)
	r.Header.Set("Authorization", "Basic dXNlcjpwYXNz")
	if got := sessionTokenFromRequest(r); got != "" {
		t.Fatalf("basic auth must be ignored: got %q", got)
	}
}

func TestCovauthSessionUsernameAndAuthenticateSession(t *testing.T) {
	s := newTestServer(t)
	token := createTestSession(t, s)

	// No token -> ErrNotFound.
	r := httptest.NewRequest(http.MethodGet, "/notes", nil)
	if _, _, err := s.sessionUsername(r); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("no token: err = %v, want ErrNotFound", err)
	}
	if got := s.authenticateSession(r); got != "" {
		t.Fatalf("authenticateSession without token = %q", got)
	}

	// Invalid token -> error, empty username.
	r = httptest.NewRequest(http.MethodGet, "/notes", nil)
	r.Header.Set("Authorization", "Bearer bogus")
	if _, _, err := s.sessionUsername(r); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("bogus token: err = %v, want ErrNotFound", err)
	}
	if got := s.authenticateSession(r); got != "" {
		t.Fatalf("authenticateSession with bogus token = %q", got)
	}

	// Valid token -> username + token back.
	r = httptest.NewRequest(http.MethodGet, "/notes", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	username, tok, err := s.sessionUsername(r)
	if err != nil || username != "admin" || tok != token {
		t.Fatalf("valid token: username=%q tok=%q err=%v", username, tok, err)
	}
	if got := s.authenticateSession(r); got != "admin" {
		t.Fatalf("authenticateSession = %q, want admin", got)
	}
}

func TestCovauthSessionDBErrorPaths(t *testing.T) {
	s := newTestServer(t)
	token := createTestSession(t, s)
	if err := s.db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}

	// requireAuth: a DB error (not ErrNotFound) -> 500 via writeErr.
	handler := s.requireAuth(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	r := httptest.NewRequest(http.MethodGet, "/notes", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("requireAuth on DB error: expected 500, got %d", w.Code)
	}

	// handleSession: same DB error -> 500.
	r = httptest.NewRequest(http.MethodGet, "/session", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	w = httptest.NewRecorder()
	s.handleSession(w, r)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("handleSession on DB error: expected 500, got %d", w.Code)
	}

	// authenticateSession: DB error -> logs and returns "".
	r = httptest.NewRequest(http.MethodGet, "/notes", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	if got := s.authenticateSession(r); got != "" {
		t.Fatalf("authenticateSession on DB error = %q, want empty", got)
	}
}

func TestCovauthHandleSessionMethodsAndAuth(t *testing.T) {
	s := newTestServer(t)
	token := createTestSession(t, s)

	// Wrong method.
	r := httptest.NewRequest(http.MethodPost, "/session", nil)
	w := httptest.NewRecorder()
	s.handleSession(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /session: expected 405, got %d", w.Code)
	}

	// No credentials -> 401.
	r = httptest.NewRequest(http.MethodGet, "/session", nil)
	w = httptest.NewRecorder()
	s.handleSession(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("GET /session without token: expected 401, got %d", w.Code)
	}

	// Bearer token -> 200 + username.
	r = httptest.NewRequest(http.MethodGet, "/session", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	w = httptest.NewRecorder()
	s.handleSession(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /session with bearer: expected 200, got %d", w.Code)
	}
	var resp map[string]any
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp["authenticated"] != true || resp["username"] != "admin" {
		t.Fatalf("session response = %v", resp)
	}
}

func TestCovauthHandleLogoutVariants(t *testing.T) {
	s := newTestServer(t)
	token := createTestSession(t, s)

	// Wrong method.
	r := httptest.NewRequest(http.MethodGet, "/logout", nil)
	w := httptest.NewRecorder()
	s.handleLogout(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /logout: expected 405, got %d", w.Code)
	}

	// No token at all: still 204 + cleared cookie.
	r = httptest.NewRequest(http.MethodPost, "/logout", nil)
	w = httptest.NewRecorder()
	s.handleLogout(w, r)
	if w.Code != http.StatusNoContent {
		t.Fatalf("logout without token: expected 204, got %d", w.Code)
	}
	var cleared bool
	for _, c := range w.Result().Cookies() {
		if c.Name == authCookieName && c.MaxAge == -1 && c.Value == "" {
			cleared = true
		}
	}
	if !cleared {
		t.Fatal("logout without token must still clear the auth cookie")
	}

	// Unknown token: DeleteSession returns ErrNotFound, which is tolerated.
	r = httptest.NewRequest(http.MethodPost, "/logout", nil)
	r.Header.Set("Authorization", "Bearer does-not-exist")
	w = httptest.NewRecorder()
	s.handleLogout(w, r)
	if w.Code != http.StatusNoContent {
		t.Fatalf("logout with unknown token: expected 204, got %d", w.Code)
	}

	// Valid token via bearer: session revoked.
	r = httptest.NewRequest(http.MethodPost, "/logout", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	w = httptest.NewRecorder()
	s.handleLogout(w, r)
	if w.Code != http.StatusNoContent {
		t.Fatalf("logout with valid token: expected 204, got %d", w.Code)
	}
	if _, err := s.db.ValidateSession(token); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("session must be revoked, err = %v", err)
	}
}

func TestCovauthHandleLoginTrimsUsernameAndRejectsUnknownUser(t *testing.T) {
	s := newTestServer(t)
	if err := s.db.SetAdminPassword("pass123"); err != nil {
		t.Fatalf("set password: %v", err)
	}

	// Surrounding whitespace in the username is trimmed.
	r := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(`{"username":"  admin  ","password":"pass123"}`))
	w := httptest.NewRecorder()
	s.handleLogin(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("trimmed username login: expected 200, got %d: %s", w.Code, w.Body.String())
	}

	// Unknown user -> 401 (same as wrong password: no user oracle).
	r = httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(`{"username":"nobody","password":"pass123"}`))
	w = httptest.NewRecorder()
	s.handleLogin(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unknown user: expected 401, got %d", w.Code)
	}
}

func TestCovauthHandleLoginThrottleSetsRetryAfter(t *testing.T) {
	s := newTestServer(t)
	if err := s.db.SetAdminPassword("pass123"); err != nil {
		t.Fatalf("set password: %v", err)
	}
	now := time.Now()
	s.loginThrottle.now = func() time.Time { return now }

	// Exhaust the free failures from one IP.
	for i := 0; i <= loginThrottleFreeFailures; i++ {
		r := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(`{"username":"admin","password":"wrong"}`))
		r.RemoteAddr = "203.0.113.99:1234"
		w := httptest.NewRecorder()
		s.handleLogin(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: expected 401, got %d", i+1, w.Code)
		}
	}

	// The next attempt is throttled: 429 + Retry-After, and the body must
	// not leak whether the credentials were right.
	r := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(`{"username":"admin","password":"pass123"}`))
	r.RemoteAddr = "203.0.113.99:1234"
	w := httptest.NewRecorder()
	s.handleLogin(w, r)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("throttled login: expected 429, got %d", w.Code)
	}
	if ra := w.Header().Get("Retry-After"); ra == "" {
		t.Fatal("429 must carry Retry-After")
	} else if ra != "1" {
		t.Fatalf("Retry-After = %q, want 1 (first backoff step)", ra)
	}
}

func TestCovauthClientIPFromRequest(t *testing.T) {
	cases := []struct {
		remoteAddr string
		want       string
	}{
		{"203.0.113.7:5678", "203.0.113.7"},
		{"203.0.113.7", "203.0.113.7"}, // no port
		{"[::1]:8080", "::1"},
		{"[2001:db8::1]:443", "2001:db8::1"},
		{"", ""},
		{"  203.0.113.7:80  ", "203.0.113.7"},
	}
	for _, tc := range cases {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = tc.remoteAddr
		if got := clientIPFromRequest(r); got != tc.want {
			t.Errorf("clientIPFromRequest(%q) = %q, want %q", tc.remoteAddr, got, tc.want)
		}
	}
}

func TestCovauthAuthCookieAttributes(t *testing.T) {
	s := newTestServer(t)
	expires := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)

	w := httptest.NewRecorder()
	s.setAuthCookie(w, "tok", expires)
	cookies := w.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected 1 cookie, got %d", len(cookies))
	}
	c := cookies[0]
	if c.Name != authCookieName || c.Value != "tok" || c.Path != "/" || !c.HttpOnly ||
		c.SameSite != http.SameSiteLaxMode || c.Secure || !c.Expires.Equal(expires) {
		t.Fatalf("auth cookie = %+v", c)
	}

	// Secure flag follows the config.
	s.cfg.CookieSecure = true
	w = httptest.NewRecorder()
	s.setAuthCookie(w, "tok", expires)
	if !w.Result().Cookies()[0].Secure {
		t.Fatal("CookieSecure=true must set the Secure attribute")
	}

	// clearAuthCookie expires the cookie in the past with MaxAge=-1.
	w = httptest.NewRecorder()
	s.clearAuthCookie(w)
	c = w.Result().Cookies()[0]
	if c.Value != "" || c.MaxAge != -1 || !c.Expires.Before(time.Now()) {
		t.Fatalf("cleared cookie = %+v", c)
	}
}
