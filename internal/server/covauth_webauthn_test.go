package server

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/i5heu/MentisEterna/internal/db"
)

// covauthWebAuthnServer returns a test server with passkeys enabled (the
// default localhost RP ID is a valid domain for go-webauthn) plus a session.
func covauthWebAuthnServer(t *testing.T) (*Server, string) {
	t.Helper()
	s := newTestServer(t)
	if !s.passkeysEnabled() {
		t.Fatalf("default test config must keep passkeys enabled (rpid=%q)", s.cfg.WebAuthnRPID)
	}
	return s, createTestSession(t, s)
}

// covauthBeginRegisterSession drives register/begin and returns the wa_sid
// ceremony cookie value, so finish-handlers can be exercised past their
// cookie/session gates with a real (single-use) session entry.
func covauthBeginRegisterSession(t *testing.T, s *Server, authToken string) string {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/webauthn/register/begin", nil)
	r.AddCookie(&http.Cookie{Name: authCookieName, Value: authToken})
	w := httptest.NewRecorder()
	s.handleWebAuthnRegisterBegin(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("register/begin: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == webAuthnSessionCookie {
			return c.Value
		}
	}
	t.Fatal("register/begin must set the WebAuthn session cookie")
	return ""
}

func covauthBeginLoginSession(t *testing.T, s *Server) string {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/webauthn/login/begin", nil)
	w := httptest.NewRecorder()
	s.handleWebAuthnLoginBegin(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("login/begin: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == webAuthnSessionCookie {
			return c.Value
		}
	}
	t.Fatal("login/begin must set the WebAuthn session cookie")
	return ""
}

func TestCovauthWebAuthnSessionStoreRoundTripSingleUse(t *testing.T) {
	store := newWebAuthnSessionStore()
	data := webauthn.SessionData{Challenge: "abc", UserID: []byte("user-1")}

	// Unknown token.
	if _, ok := store.Get("nope"); ok {
		t.Fatal("unknown token must not resolve")
	}

	store.Set("tok", data)
	got, ok := store.Get("tok")
	if !ok {
		t.Fatal("stored session must resolve")
	}
	if got.Challenge != "abc" || string(got.UserID) != "user-1" {
		t.Fatalf("session data = %+v, want the stored values", got)
	}

	// Single-use: the second Get fails and drops the entry.
	if _, ok := store.Get("tok"); ok {
		t.Fatal("session data must be single-use")
	}
	if len(store.sessions) != 0 {
		t.Fatalf("consumed session must be deleted, have %d entries", len(store.sessions))
	}
}

func TestCovauthWebAuthnSessionStoreExpiredEntry(t *testing.T) {
	store := newWebAuthnSessionStore()
	store.Set("tok", webauthn.SessionData{Challenge: "abc"})

	// Force the entry into the past (same package: direct field access).
	store.mu.Lock()
	entry := store.sessions["tok"]
	entry.Expires = time.Now().Add(-time.Minute)
	store.sessions["tok"] = entry
	store.mu.Unlock()

	if _, ok := store.Get("tok"); ok {
		t.Fatal("expired session must not resolve")
	}
	// The expired entry is cleaned up on access.
	store.mu.Lock()
	remaining := len(store.sessions)
	store.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("expired session must be deleted on Get, have %d entries", remaining)
	}
}

func TestCovauthGenerateWebAuthnToken(t *testing.T) {
	tok1, err := generateWebAuthnToken()
	if err != nil {
		t.Fatalf("generateWebAuthnToken: %v", err)
	}
	tok2, err := generateWebAuthnToken()
	if err != nil {
		t.Fatalf("generateWebAuthnToken: %v", err)
	}
	if len(tok1) != 64 {
		t.Fatalf("token length = %d, want 64 hex chars", len(tok1))
	}
	if _, err := hex.DecodeString(tok1); err != nil {
		t.Fatalf("token is not hex: %v", err)
	}
	if tok1 == tok2 {
		t.Fatal("two generated tokens must differ")
	}
}

// Regression: the public /webauthn/login/begin endpoint grew the ceremony
// store without bound (measured ~0.9 kB per abandoned begin, never
// reclaimed). The store must now cap its size and sweep expired entries.
func TestCovauthWebAuthnSessionStoreCappedAndSwept(t *testing.T) {
	store := newWebAuthnSessionStore()
	data := webauthn.SessionData{Challenge: "abc"}

	// Fill far past the cap: the store must never exceed maxWebAuthnSessions.
	for i := 0; i < maxWebAuthnSessions*2; i++ {
		store.Set(fmt.Sprintf("tok-%d", i), data)
	}
	store.mu.Lock()
	n := len(store.sessions)
	store.mu.Unlock()
	if n > maxWebAuthnSessions {
		t.Fatalf("store holds %d entries, cap is %d", n, maxWebAuthnSessions)
	}

	// Expired entries are swept on Set, not only lazily on Get.
	store2 := newWebAuthnSessionStore()
	store2.Set("old", data)
	store2.mu.Lock()
	entry := store2.sessions["old"]
	entry.Expires = time.Now().Add(-time.Minute)
	store2.sessions["old"] = entry
	store2.mu.Unlock()
	store2.Set("new", data)
	store2.mu.Lock()
	_, stillThere := store2.sessions["old"]
	store2.mu.Unlock()
	if stillThere {
		t.Fatal("expired entry must be swept on Set")
	}
}

// Regression: the public begin endpoint needs a per-IP rate limit on top of
// the store cap.
func TestCovauthWebAuthnBeginLimiter(t *testing.T) {
	lim := newWebAuthnBeginLimiter()
	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	lim.now = func() time.Time { return now }

	for i := 0; i < webAuthnBeginMaxPerWindow; i++ {
		if !lim.allow("203.0.113.1") {
			t.Fatalf("request %d within the window must be allowed", i+1)
		}
	}
	if lim.allow("203.0.113.1") {
		t.Fatal("requests beyond the per-window cap must be refused")
	}
	// Other IPs are unaffected.
	if !lim.allow("198.51.100.9") {
		t.Fatal("other IPs must be unaffected")
	}
	// The window resets after its size elapses.
	now = now.Add(webAuthnBeginWindowSize + time.Second)
	if !lim.allow("203.0.113.1") {
		t.Fatal("the window must reset after webAuthnBeginWindowSize")
	}
	// The map itself is capped against IP-spray growth.
	lim2 := newWebAuthnBeginLimiter()
	lim2.now = func() time.Time { return now }
	for i := 0; i < webAuthnBeginMaxKeys*2; i++ {
		lim2.allow(fmt.Sprintf("10.%d.%d.%d", i/65536, (i/256)%256, i%256))
	}
	lim2.mu.Lock()
	n := len(lim2.windows)
	lim2.mu.Unlock()
	if n > webAuthnBeginMaxKeys {
		t.Fatalf("limiter map holds %d keys, cap is %d", n, webAuthnBeginMaxKeys)
	}
}

func TestCovauthWebAuthnUserAccessors(t *testing.T) {
	s := newTestServer(t)
	if err := s.db.SetAdminPassword("testpass"); err != nil {
		t.Fatalf("set password: %v", err)
	}
	userID, err := s.db.GetUserID("admin")
	if err != nil {
		t.Fatalf("get user id: %v", err)
	}
	u := &WebAuthnUser{ID: userID, Username: "admin", db: s.db}

	if got := u.WebAuthnName(); got != "admin" {
		t.Fatalf("WebAuthnName = %q", got)
	}
	if got := u.WebAuthnDisplayName(); got != "admin" {
		t.Fatalf("WebAuthnDisplayName = %q", got)
	}
	if got := u.WebAuthnID(); string(got) != string(db.Int64ToUserHandle(userID)) {
		t.Fatalf("WebAuthnID = %x, want %x", got, db.Int64ToUserHandle(userID))
	}

	// No credentials yet.
	if creds := u.WebAuthnCredentials(); len(creds) != 0 {
		t.Fatalf("fresh user must have no credentials, got %d", len(creds))
	}

	// After inserting one, WebAuthnCredentials returns it.
	cred := &webauthn.Credential{
		ID:              []byte("cred-id-1"),
		PublicKey:       []byte("public-key-1"),
		AttestationType: "none",
	}
	cred.Authenticator.SignCount = 7
	if err := s.db.InsertWebAuthnCredential(userID, cred); err != nil {
		t.Fatalf("insert credential: %v", err)
	}
	creds := u.WebAuthnCredentials()
	if len(creds) != 1 {
		t.Fatalf("credentials = %d, want 1", len(creds))
	}
	if string(creds[0].ID) != "cred-id-1" || creds[0].Authenticator.SignCount != 7 {
		t.Fatalf("credential = %+v", creds[0])
	}
}

func TestCovauthWebAuthnCredentialsDBErrorReturnsNil(t *testing.T) {
	s := newTestServer(t)
	u := &WebAuthnUser{ID: 1, Username: "admin", db: s.db}
	// Closing the DB makes the credentials query fail; the accessor must
	// swallow the error and return nil instead of propagating it.
	if err := s.db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	if creds := u.WebAuthnCredentials(); creds != nil {
		t.Fatalf("DB error must yield nil credentials, got %+v", creds)
	}
}

func TestCovauthWebAuthnRegisterBeginMethodAndAuth(t *testing.T) {
	s, token := covauthWebAuthnServer(t)

	// Wrong method.
	r := httptest.NewRequest(http.MethodPost, "/webauthn/register/begin", nil)
	w := httptest.NewRecorder()
	s.handleWebAuthnRegisterBegin(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST register/begin: expected 405, got %d", w.Code)
	}

	// No session.
	r = httptest.NewRequest(http.MethodGet, "/webauthn/register/begin", nil)
	w = httptest.NewRecorder()
	s.handleWebAuthnRegisterBegin(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated register/begin: expected 401, got %d", w.Code)
	}

	// Valid session: 200 + creation options + ceremony cookie.
	r = httptest.NewRequest(http.MethodGet, "/webauthn/register/begin", nil)
	r.AddCookie(&http.Cookie{Name: authCookieName, Value: token})
	w = httptest.NewRecorder()
	s.handleWebAuthnRegisterBegin(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("register/begin: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, `"challenge"`) || !strings.Contains(body, `"rp"`) {
		t.Fatalf("register/begin must return creation options, got: %.200s", body)
	}
	var sawCookie bool
	for _, c := range w.Result().Cookies() {
		if c.Name == webAuthnSessionCookie {
			sawCookie = true
			if c.Path != "/webauthn/" || !c.HttpOnly || c.MaxAge != 300 {
				t.Fatalf("ceremony cookie attributes = %+v", c)
			}
			if c.SameSite != http.SameSiteStrictMode {
				t.Fatalf("ceremony cookie SameSite = %v, want Strict", c.SameSite)
			}
		}
	}
	if !sawCookie {
		t.Fatal("register/begin must set the ceremony cookie")
	}
}

func TestCovauthWebAuthnRegisterBeginUnknownUser(t *testing.T) {
	s := newTestServer(t)
	// A session for a username with no auth row: authentication succeeds but
	// the user lookup fails -> 500 via writeErr.
	ghostToken, _, err := s.db.CreateSession("ghost")
	if err != nil {
		t.Fatalf("create ghost session: %v", err)
	}
	r := httptest.NewRequest(http.MethodGet, "/webauthn/register/begin", nil)
	r.AddCookie(&http.Cookie{Name: authCookieName, Value: ghostToken})
	w := httptest.NewRecorder()
	s.handleWebAuthnRegisterBegin(w, r)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("unknown user register/begin: expected 500, got %d", w.Code)
	}
}

func TestCovauthWebAuthnRegisterFinishGates(t *testing.T) {
	s, token := covauthWebAuthnServer(t)

	// Wrong method.
	r := httptest.NewRequest(http.MethodGet, "/webauthn/register/finish", nil)
	w := httptest.NewRecorder()
	s.handleWebAuthnRegisterFinish(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET register/finish: expected 405, got %d", w.Code)
	}

	// No session.
	r = httptest.NewRequest(http.MethodPost, "/webauthn/register/finish", strings.NewReader(`{}`))
	w = httptest.NewRecorder()
	s.handleWebAuthnRegisterFinish(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated register/finish: expected 401, got %d", w.Code)
	}

	// Authenticated but no ceremony cookie.
	r = httptest.NewRequest(http.MethodPost, "/webauthn/register/finish", strings.NewReader(`{}`))
	r.AddCookie(&http.Cookie{Name: authCookieName, Value: token})
	w = httptest.NewRecorder()
	s.handleWebAuthnRegisterFinish(w, r)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "session not found") {
		t.Fatalf("missing ceremony cookie: expected 400/session-not-found, got %d: %s", w.Code, w.Body.String())
	}

	// Unknown ceremony cookie.
	r = httptest.NewRequest(http.MethodPost, "/webauthn/register/finish", strings.NewReader(`{}`))
	r.AddCookie(&http.Cookie{Name: authCookieName, Value: token})
	r.AddCookie(&http.Cookie{Name: webAuthnSessionCookie, Value: "bogus"})
	w = httptest.NewRecorder()
	s.handleWebAuthnRegisterFinish(w, r)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "session expired or invalid") {
		t.Fatalf("unknown ceremony cookie: expected 400/expired, got %d: %s", w.Code, w.Body.String())
	}
}

func TestCovauthWebAuthnRegisterFinishRejectsGarbageCeremony(t *testing.T) {
	s, token := covauthWebAuthnServer(t)
	waSession := covauthBeginRegisterSession(t, s, token)

	// A real ceremony session but a malformed attestation response: the
	// finish must fail cleanly with 400, never panic.
	r := httptest.NewRequest(http.MethodPost, "/webauthn/register/finish", strings.NewReader(`{"id":"x"}`))
	r.AddCookie(&http.Cookie{Name: authCookieName, Value: token})
	r.AddCookie(&http.Cookie{Name: webAuthnSessionCookie, Value: waSession})
	w := httptest.NewRecorder()
	s.handleWebAuthnRegisterFinish(w, r)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "registration failed") {
		t.Fatalf("garbage ceremony: expected 400/registration-failed, got %d: %s", w.Code, w.Body.String())
	}

	// The ceremony session is single-use: replaying it fails at the gate.
	r = httptest.NewRequest(http.MethodPost, "/webauthn/register/finish", strings.NewReader(`{"id":"x"}`))
	r.AddCookie(&http.Cookie{Name: authCookieName, Value: token})
	r.AddCookie(&http.Cookie{Name: webAuthnSessionCookie, Value: waSession})
	w = httptest.NewRecorder()
	s.handleWebAuthnRegisterFinish(w, r)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "session expired or invalid") {
		t.Fatalf("replayed ceremony session: expected 400/expired, got %d: %s", w.Code, w.Body.String())
	}
}

func TestCovauthWebAuthnLoginBegin(t *testing.T) {
	s := newTestServer(t)
	if !s.passkeysEnabled() {
		t.Fatal("default test config must keep passkeys enabled")
	}

	// Wrong method.
	r := httptest.NewRequest(http.MethodPost, "/webauthn/login/begin", nil)
	w := httptest.NewRecorder()
	s.handleWebAuthnLoginBegin(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST login/begin: expected 405, got %d", w.Code)
	}

	// Discoverable login needs no session: 200 + assertion options + cookie.
	r = httptest.NewRequest(http.MethodGet, "/webauthn/login/begin", nil)
	w = httptest.NewRecorder()
	s.handleWebAuthnLoginBegin(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("login/begin: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, `"challenge"`) || !strings.Contains(body, `"rpId":"localhost"`) {
		t.Fatalf("login/begin must return assertion options, got: %.200s", body)
	}
	var sawCookie bool
	for _, c := range w.Result().Cookies() {
		if c.Name == webAuthnSessionCookie {
			sawCookie = true
		}
	}
	if !sawCookie {
		t.Fatal("login/begin must set the ceremony cookie")
	}
}

func TestCovauthWebAuthnLoginFinishGates(t *testing.T) {
	s := newTestServer(t)
	if !s.passkeysEnabled() {
		t.Fatal("default test config must keep passkeys enabled")
	}

	// Wrong method.
	r := httptest.NewRequest(http.MethodGet, "/webauthn/login/finish", nil)
	w := httptest.NewRecorder()
	s.handleWebAuthnLoginFinish(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET login/finish: expected 405, got %d", w.Code)
	}

	// No ceremony cookie.
	r = httptest.NewRequest(http.MethodPost, "/webauthn/login/finish", strings.NewReader(`{}`))
	w = httptest.NewRecorder()
	s.handleWebAuthnLoginFinish(w, r)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "session not found") {
		t.Fatalf("missing ceremony cookie: expected 400/session-not-found, got %d: %s", w.Code, w.Body.String())
	}

	// Unknown ceremony cookie.
	r = httptest.NewRequest(http.MethodPost, "/webauthn/login/finish", strings.NewReader(`{}`))
	r.AddCookie(&http.Cookie{Name: webAuthnSessionCookie, Value: "bogus"})
	w = httptest.NewRecorder()
	s.handleWebAuthnLoginFinish(w, r)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "session expired or invalid") {
		t.Fatalf("unknown ceremony cookie: expected 400/expired, got %d: %s", w.Code, w.Body.String())
	}
}

func TestCovauthWebAuthnLoginFinishRejectsGarbageAssertion(t *testing.T) {
	s := newTestServer(t)
	if !s.passkeysEnabled() {
		t.Fatal("default test config must keep passkeys enabled")
	}
	waSession := covauthBeginLoginSession(t, s)

	// Real ceremony session + malformed assertion -> 401 login failed.
	r := httptest.NewRequest(http.MethodPost, "/webauthn/login/finish", strings.NewReader(`{"id":"x"}`))
	r.AddCookie(&http.Cookie{Name: webAuthnSessionCookie, Value: waSession})
	w := httptest.NewRecorder()
	s.handleWebAuthnLoginFinish(w, r)
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "login failed") {
		t.Fatalf("garbage assertion: expected 401/login-failed, got %d: %s", w.Code, w.Body.String())
	}

	// Single-use replay is stopped at the gate.
	r = httptest.NewRequest(http.MethodPost, "/webauthn/login/finish", strings.NewReader(`{"id":"x"}`))
	r.AddCookie(&http.Cookie{Name: webAuthnSessionCookie, Value: waSession})
	w = httptest.NewRecorder()
	s.handleWebAuthnLoginFinish(w, r)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "session expired or invalid") {
		t.Fatalf("replayed ceremony session: expected 400/expired, got %d: %s", w.Code, w.Body.String())
	}
}

func TestCovauthSetWebAuthnSessionCookieSecureFlag(t *testing.T) {
	// CookieSecure follows the public base URL scheme.
	s := newTestServer(t)
	s.cfg.CookieSecure = true
	w := httptest.NewRecorder()
	s.setWebAuthnSessionCookie(w, "tok")
	cookies := w.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected exactly one cookie, got %d", len(cookies))
	}
	c := cookies[0]
	if c.Name != webAuthnSessionCookie || c.Value != "tok" || c.Path != "/webauthn/" ||
		!c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.MaxAge != 300 {
		t.Fatalf("ceremony cookie = %+v", c)
	}
}

// covauthCraftAssertion builds a parseable (but not cryptographically valid)
// WebAuthn assertion body. go-webauthn invokes the discoverable-user handler
// after parsing and BEFORE challenge/signature verification, so this reaches
// the handler closure inside handleWebAuthnLoginFinish.
func covauthCraftAssertion(rawID, userHandle []byte) string {
	b64 := func(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }
	clientData := b64([]byte(`{"type":"webauthn.get","challenge":"QUJD","origin":"http://localhost:8080"}`))
	authData := b64(make([]byte, 37)) // rpIdHash(32) + flags(0) + signCount(4)
	id := b64(rawID)
	return fmt.Sprintf(`{
		"id": %q,
		"rawId": %q,
		"type": "public-key",
		"response": {
			"clientDataJSON": %q,
			"authenticatorData": %q,
			"signature": %q,
			"userHandle": %q
		}
	}`, id, id, clientData, authData, b64([]byte("sig")), b64(userHandle))
}

// covauthFinishLoginWithAssertion begins a fresh discoverable login (each
// ceremony session is single-use) and posts the crafted assertion.
func covauthFinishLoginWithAssertion(t *testing.T, s *Server, body string) *httptest.ResponseRecorder {
	t.Helper()
	waSession := covauthBeginLoginSession(t, s)
	r := httptest.NewRequest(http.MethodPost, "/webauthn/login/finish", strings.NewReader(body))
	r.AddCookie(&http.Cookie{Name: webAuthnSessionCookie, Value: waSession})
	w := httptest.NewRecorder()
	s.handleWebAuthnLoginFinish(w, r)
	return w
}

// TestCovauthWebAuthnLoginFinishUserHandlerPaths drives the discoverable-user
// handler closure inside handleWebAuthnLoginFinish with crafted assertions:
// a malformed user handle, a handle of a nonexistent user, and a valid
// handle whose owner has no matching credential. All must fail cleanly with
// 401 — never panic, never issue a session.
func TestCovauthWebAuthnLoginFinishUserHandlerPaths(t *testing.T) {
	s := newTestServer(t)
	if !s.passkeysEnabled() {
		t.Fatal("default test config must keep passkeys enabled")
	}
	if err := s.db.SetAdminPassword("testpass"); err != nil {
		t.Fatalf("set password: %v", err)
	}
	adminID, err := s.db.GetUserID("admin")
	if err != nil {
		t.Fatalf("get admin id: %v", err)
	}
	rawID := []byte("covauth-cred-id")

	cases := []struct {
		name       string
		userHandle []byte
	}{
		{"handle too short", []byte{1, 2, 3}},
		{"handle of nonexistent user", db.Int64ToUserHandle(999999)},
		{"valid handle, no matching credential", db.Int64ToUserHandle(adminID)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := covauthFinishLoginWithAssertion(t, s, covauthCraftAssertion(rawID, tc.userHandle))
			if w.Code != http.StatusUnauthorized {
				t.Fatalf("expected 401, got %d: %s", w.Code, w.Body.String())
			}
			if !strings.Contains(w.Body.String(), "login failed") {
				t.Fatalf("body = %q", w.Body.String())
			}
			// No session cookie may be issued on failure.
			for _, c := range w.Result().Cookies() {
				if c.Name == authCookieName && c.Value != "" {
					t.Fatal("failed login must not set an auth cookie")
				}
			}
		})
	}
}

// TestCovauthWebAuthnLoginFinishBlankUserHandle pins the discoverable-login
// guard: an assertion without a user handle is rejected before the handler.
func TestCovauthWebAuthnLoginFinishBlankUserHandle(t *testing.T) {
	s := newTestServer(t)
	if !s.passkeysEnabled() {
		t.Fatal("default test config must keep passkeys enabled")
	}
	body := covauthCraftAssertion([]byte("covauth-cred-id"), nil)
	w := covauthFinishLoginWithAssertion(t, s, body)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d: %s", w.Code, w.Body.String())
	}
}

// TestCovauthWebAuthnRegisterFinishUnknownUser covers the user-lookup
// failure inside register/finish: a valid ceremony session (inserted
// directly into the store) paired with a session whose user has no auth row.
func TestCovauthWebAuthnRegisterFinishUnknownUser(t *testing.T) {
	s := newTestServer(t)
	if !s.passkeysEnabled() {
		t.Fatal("default test config must keep passkeys enabled")
	}
	// A session for a username with no auth row.
	ghostToken, _, err := s.db.CreateSession("ghost")
	if err != nil {
		t.Fatalf("create ghost session: %v", err)
	}
	// A ceremony session inserted directly (register/begin would refuse the
	// ghost earlier, at its own user lookup).
	s.sessionStore.Set("covauth-ghost-ceremony", webauthn.SessionData{Challenge: "QUJD"})

	r := httptest.NewRequest(http.MethodPost, "/webauthn/register/finish", strings.NewReader(`{"id":"x"}`))
	r.AddCookie(&http.Cookie{Name: authCookieName, Value: ghostToken})
	r.AddCookie(&http.Cookie{Name: webAuthnSessionCookie, Value: "covauth-ghost-ceremony"})
	w := httptest.NewRecorder()
	s.handleWebAuthnRegisterFinish(w, r)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("unknown user register/finish: expected 500, got %d: %s", w.Code, w.Body.String())
	}
}
