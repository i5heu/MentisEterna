package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCovauthRequiresTrustedOriginMatrix(t *testing.T) {
	s := newTestServer(t)

	cases := []struct {
		name    string
		method  string
		path    string
		cookie  *http.Cookie
		bearer  string
		origin  string
		referer string
		want    bool
	}{
		{"GET is always exempt", http.MethodGet, "/notes/1", nil, "", "https://evil.example", "", false},
		{"HEAD is always exempt", http.MethodHead, "/notes/1", nil, "", "https://evil.example", "", false},
		{"OPTIONS is always exempt", http.MethodOptions, "/notes/1", nil, "", "https://evil.example", "", false},
		{"login route is exempt", http.MethodPost, "/login", &http.Cookie{Name: authCookieName, Value: "x"}, "", "https://evil.example", "", false},
		{"webauthn login route is exempt", http.MethodPost, "/webauthn/login/finish", &http.Cookie{Name: authCookieName, Value: "x"}, "", "https://evil.example", "", false},
		{"auth cookie forces check", http.MethodPost, "/notes/1/pin", &http.Cookie{Name: authCookieName, Value: "x"}, "", "", "", true},
		{"webauthn cookie forces check", http.MethodPost, "/webauthn/register/finish", &http.Cookie{Name: webAuthnSessionCookie, Value: "x"}, "", "", "", true},
		{"bearer token exempts", http.MethodPost, "/notes/1/pin", nil, "tok", "https://evil.example", "", false},
		{"bearer wins over cookie-less sensitive path", http.MethodPost, "/notes", nil, "tok", "", "", false},
		{"non-sensitive path without cookies is exempt", http.MethodPost, "/static/app.js", nil, "", "https://evil.example", "", false},
		{"sensitive path with origin needs check", http.MethodPost, "/notes", nil, "", "https://evil.example", "", true},
		{"sensitive path with referer needs check", http.MethodPost, "/notes", nil, "", "", "https://evil.example/x", true},
		{"sensitive path without origin/referer is exempt", http.MethodPost, "/notes", nil, "", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.path, nil)
			if tc.cookie != nil {
				r.AddCookie(tc.cookie)
			}
			if tc.bearer != "" {
				r.Header.Set("Authorization", "Bearer "+tc.bearer)
			}
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			if tc.referer != "" {
				r.Header.Set("Referer", tc.referer)
			}
			if got := s.requiresTrustedOrigin(r); got != tc.want {
				t.Fatalf("requiresTrustedOrigin() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCovauthValidateTrustedOrigin(t *testing.T) {
	s := newTestServer(t)
	s.cfg.TrustedOrigins = map[string]struct{}{
		"https://notes.example.com": {},
		"http://localhost:8080":     {},
	}

	// Trusted origin passes (default port + case are normalized).
	r := httptest.NewRequest(http.MethodPost, "/notes", nil)
	r.Header.Set("Origin", "https://notes.example.com")
	if err := s.validateTrustedOrigin(r); err != nil {
		t.Fatalf("trusted origin rejected: %v", err)
	}
	r = httptest.NewRequest(http.MethodPost, "/notes", nil)
	r.Header.Set("Origin", "HTTPS://NOTES.EXAMPLE.COM:443")
	if err := s.validateTrustedOrigin(r); err != nil {
		t.Fatalf("normalized trusted origin rejected: %v", err)
	}

	// Untrusted origin.
	r = httptest.NewRequest(http.MethodPost, "/notes", nil)
	r.Header.Set("Origin", "https://evil.example.com")
	if err := s.validateTrustedOrigin(r); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("untrusted origin: err = %v", err)
	}

	// Malformed origin.
	r = httptest.NewRequest(http.MethodPost, "/notes", nil)
	r.Header.Set("Origin", "not a url")
	if err := s.validateTrustedOrigin(r); err == nil || !strings.Contains(err.Error(), "untrusted origin") {
		t.Fatalf("malformed origin: err = %v", err)
	}

	// No origin: fall back to Referer.
	r = httptest.NewRequest(http.MethodPost, "/notes", nil)
	r.Header.Set("Referer", "https://notes.example.com/some/page")
	if err := s.validateTrustedOrigin(r); err != nil {
		t.Fatalf("trusted referer rejected: %v", err)
	}
	r = httptest.NewRequest(http.MethodPost, "/notes", nil)
	r.Header.Set("Referer", "https://evil.example.com/page")
	if err := s.validateTrustedOrigin(r); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("untrusted referer: err = %v", err)
	}
	r = httptest.NewRequest(http.MethodPost, "/notes", nil)
	r.Header.Set("Referer", "://bad-url")
	if err := s.validateTrustedOrigin(r); err == nil || !strings.Contains(err.Error(), "invalid referer") {
		t.Fatalf("malformed referer: err = %v", err)
	}

	// Neither origin nor referer.
	r = httptest.NewRequest(http.MethodPost, "/notes", nil)
	if err := s.validateTrustedOrigin(r); err == nil || !strings.Contains(err.Error(), "required") {
		t.Fatalf("missing origin/referer: err = %v", err)
	}
}

func TestCovauthRequireTrustedRequestHostAllowlist(t *testing.T) {
	s := newTestServer(t)
	s.cfg.EnforceTrustedHost = true
	s.cfg.TrustedHosts = map[string]struct{}{"notes.example.com": {}, "notes.example.com:8443": {}}

	h := s.requireTrustedRequest(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	// Trusted host (case-insensitive, default port normalization).
	r := httptest.NewRequest(http.MethodGet, "/notes", nil)
	r.Host = "Notes.Example.COM"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNoContent {
		t.Fatalf("trusted host: expected 204, got %d", w.Code)
	}

	// Untrusted host.
	r = httptest.NewRequest(http.MethodGet, "/notes", nil)
	r.Host = "evil.example.com"
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("untrusted host: expected 400, got %d", w.Code)
	}
}

func TestCovauthRequireTrustedRequestOriginOutcomes(t *testing.T) {
	s := newTestServer(t)
	s.cfg.TrustedOrigins = map[string]struct{}{"https://notes.example.com": {}}
	h := s.requireTrustedRequest(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	// Cookie mutation with a trusted origin passes.
	r := httptest.NewRequest(http.MethodPost, "/notes/1/pin", nil)
	r.Header.Set("Origin", "https://notes.example.com")
	r.AddCookie(&http.Cookie{Name: authCookieName, Value: "x"})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNoContent {
		t.Fatalf("trusted origin: expected 204, got %d: %s", w.Code, w.Body.String())
	}

	// Cookie mutation with no origin/referer at all is rejected (the check
	// triggers on the cookie alone and validation then demands proof).
	r = httptest.NewRequest(http.MethodPost, "/notes/1/pin", nil)
	r.AddCookie(&http.Cookie{Name: authCookieName, Value: "x"})
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("cookie mutation without origin: expected 403, got %d", w.Code)
	}

	// WebAuthn ceremony cookie triggers the same protection.
	r = httptest.NewRequest(http.MethodPost, "/webauthn/register/finish", nil)
	r.Header.Set("Origin", "https://evil.example.com")
	r.AddCookie(&http.Cookie{Name: webAuthnSessionCookie, Value: "x"})
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("webauthn cookie cross-site: expected 403, got %d", w.Code)
	}

	// Login route stays reachable cross-site (the login form posts there).
	r = httptest.NewRequest(http.MethodPost, "/login", nil)
	r.Header.Set("Origin", "https://evil.example.com")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNoContent {
		t.Fatalf("login route must be exempt: expected 204, got %d", w.Code)
	}
}

func TestCovauthSecurityHeadersRecordAudioAndFilePaths(t *testing.T) {
	s := newTestServer(t)
	h := s.withSecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	// The recorder page gets microphone=(self); everything else stays locked.
	// (The real route is /recordaudio/<parentId>[/date] — a bare "/recordaudio/"
	// cleans to "/recordaudio" and is not a recorder page.)
	r := httptest.NewRequest(http.MethodGet, "/recordaudio/123", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if pp := w.Header().Get("Permissions-Policy"); !strings.Contains(pp, "microphone=(self)") {
		t.Fatalf("/recordaudio/123 must allow microphone=(self), got %q", pp)
	}

	// /file/ responses carry no app CSP (they get the restrictive file CSP
	// from the file handler itself) but ARE sensitive API paths (no-store).
	r = httptest.NewRequest(http.MethodGet, "/file/1/42", nil)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if csp := w.Header().Get("Content-Security-Policy"); csp != "" {
		t.Fatalf("/file/ must not get the app CSP from the middleware, got %q", csp)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("/file/ is a sensitive API path: expected no-store, got %q", cc)
	}

	// A non-sensitive SPA path gets the app CSP but no no-store.
	r = httptest.NewRequest(http.MethodGet, "/static/app.js", nil)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "connect-src 'self'") || strings.Contains(csp, "ws: wss:") {
		t.Fatalf("app path must get the scoped app CSP (no bare ws:/wss: schemes), got %q", csp)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "" {
		t.Fatalf("non-sensitive path must not be no-store, got %q", cc)
	}

	// Headers already present when the middleware runs are never
	// overwritten (the middleware only sets headers that are absent).
	inner := s.withSecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	h2 := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Content-Security-Policy", "default-src 'none'")
		inner.ServeHTTP(w, r)
	})
	r = httptest.NewRequest(http.MethodGet, "/notes", nil)
	w = httptest.NewRecorder()
	h2.ServeHTTP(w, r)
	if got := w.Header().Get("X-Frame-Options"); got != "SAMEORIGIN" {
		t.Fatalf("pre-existing X-Frame-Options must survive, got %q", got)
	}
	if got := w.Header().Get("Content-Security-Policy"); got != "default-src 'none'" {
		t.Fatalf("pre-existing CSP must survive, got %q", got)
	}
}

func TestCovauthDecodeJSONBody(t *testing.T) {
	s := newTestServer(t)

	// Valid body.
	r := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(`{"a":1}`))
	w := httptest.NewRecorder()
	var dst struct {
		A int `json:"a"`
	}
	if !s.decodeJSONBody(w, r, &dst) {
		t.Fatalf("valid body rejected: %d %s", w.Code, w.Body.String())
	}
	if dst.A != 1 {
		t.Fatalf("decoded = %+v", dst)
	}

	// Invalid JSON.
	r = httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(`not json`))
	w = httptest.NewRecorder()
	if s.decodeJSONBody(w, r, &dst) {
		t.Fatal("invalid JSON must be rejected")
	}
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid JSON: expected 400, got %d", w.Code)
	}

	// Trailing extra JSON value.
	r = httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(`{"a":1} {"b":2}`))
	w = httptest.NewRecorder()
	if s.decodeJSONBody(w, r, &dst) {
		t.Fatal("extra JSON value must be rejected")
	}
	if w.Code != http.StatusBadRequest {
		t.Fatalf("extra JSON: expected 400, got %d", w.Code)
	}

	// Trailing garbage after the value.
	r = httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(`{"a":1} garbage`))
	w = httptest.NewRecorder()
	if s.decodeJSONBody(w, r, &dst) {
		t.Fatal("trailing garbage must be rejected")
	}

	// Body over the configured limit -> 413.
	s.cfg.MaxJSONBodyBytes = 8
	r = httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(`{"a":12345}`))
	w = httptest.NewRecorder()
	if s.decodeJSONBody(w, r, &dst) {
		t.Fatal("oversized body must be rejected")
	}
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body: expected 413, got %d", w.Code)
	}
}

func TestCovauthDecodeOptionalJSONBody(t *testing.T) {
	s := newTestServer(t)
	type payload struct {
		A int `json:"a"`
	}

	// nil body -> ok, untouched destination.
	r := httptest.NewRequest(http.MethodPost, "/x", nil)
	r.Body = nil
	w := httptest.NewRecorder()
	dst := payload{A: 42}
	if !s.decodeOptionalJSONBody(w, r, &dst) {
		t.Fatalf("nil body must be accepted: %d", w.Code)
	}
	if dst.A != 42 {
		t.Fatalf("nil body must not touch the destination, got %+v", dst)
	}

	// http.NoBody -> ok.
	r = httptest.NewRequest(http.MethodPost, "/x", nil)
	w = httptest.NewRecorder()
	if !s.decodeOptionalJSONBody(w, r, &dst) {
		t.Fatalf("NoBody must be accepted: %d", w.Code)
	}

	// Empty (but non-nil) body -> EOF -> ok.
	r = httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(""))
	w = httptest.NewRecorder()
	if !s.decodeOptionalJSONBody(w, r, &dst) {
		t.Fatalf("empty body must be accepted: %d %s", w.Code, w.Body.String())
	}

	// Valid body decodes.
	r = httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(`{"a":7}`))
	w = httptest.NewRecorder()
	dst = payload{}
	if !s.decodeOptionalJSONBody(w, r, &dst) || dst.A != 7 {
		t.Fatalf("valid body: ok=%v dst=%+v", false, dst)
	}

	// Invalid JSON -> 400.
	r = httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(`{bad`))
	w = httptest.NewRecorder()
	if s.decodeOptionalJSONBody(w, r, &dst) {
		t.Fatal("invalid JSON must be rejected")
	}
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid JSON: expected 400, got %d", w.Code)
	}

	// Extra JSON value -> 400.
	r = httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(`{"a":1} {"a":2}`))
	w = httptest.NewRecorder()
	if s.decodeOptionalJSONBody(w, r, &dst) {
		t.Fatal("extra JSON value must be rejected")
	}
	if w.Code != http.StatusBadRequest {
		t.Fatalf("extra JSON: expected 400, got %d", w.Code)
	}

	// Oversized -> 413.
	s.cfg.MaxJSONBodyBytes = 8
	r = httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(`{"a":12345}`))
	w = httptest.NewRecorder()
	if s.decodeOptionalJSONBody(w, r, &dst) {
		t.Fatal("oversized body must be rejected")
	}
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized: expected 413, got %d", w.Code)
	}
}

func TestCovauthEnsureJSONEOF(t *testing.T) {
	// Exactly one value -> nil.
	dec := json.NewDecoder(strings.NewReader(`{"a":1}`))
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if err := ensureJSONEOF(dec); err != nil {
		t.Fatalf("single value must pass ensureJSONEOF: %v", err)
	}

	// Two values -> "extra JSON value".
	dec = json.NewDecoder(strings.NewReader(`1 2`))
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if err := ensureJSONEOF(dec); err == nil || err.Error() != "extra JSON value" {
		t.Fatalf("two values: err = %v", err)
	}

	// Trailing garbage -> the decode error itself.
	dec = json.NewDecoder(strings.NewReader(`1 x`))
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if err := ensureJSONEOF(dec); err == nil || err.Error() == "extra JSON value" {
		t.Fatalf("trailing garbage: err = %v", err)
	}
}

func TestCovauthMaxJSONBodyBytesDefaultAndConfigured(t *testing.T) {
	s := newTestServer(t)
	s.cfg.MaxJSONBodyBytes = 0
	if got := s.maxJSONBodyBytes(); got != defaultMaxJSONBodyBytes {
		t.Fatalf("default maxJSONBodyBytes = %d, want %d", got, defaultMaxJSONBodyBytes)
	}
	s.cfg.MaxJSONBodyBytes = 1234
	if got := s.maxJSONBodyBytes(); got != 1234 {
		t.Fatalf("configured maxJSONBodyBytes = %d, want 1234", got)
	}
}

func TestCovauthIsLoginRoute(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{"/login", true},
		{"/webauthn/login/begin", true},
		{"/webauthn/login/finish", true},
		{"/webauthn/register/begin", false},
		{"/logout", false},
		{"/notes", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := isLoginRoute(tc.path); got != tc.want {
			t.Errorf("isLoginRoute(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}
