package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSecurityHeadersMiddlewareSetsAppHeaders(t *testing.T) {
	s := newTestServer(t)
	h := s.withSecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	r := httptest.NewRequest(http.MethodGet, "/notes", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("expected nosniff, got %q", got)
	}
	if got := w.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Fatalf("expected DENY, got %q", got)
	}
	if got := w.Header().Get("Referrer-Policy"); got != "strict-origin-when-cross-origin" {
		t.Fatalf("expected strict-origin-when-cross-origin, got %q", got)
	}
	if got := w.Header().Get("Cross-Origin-Opener-Policy"); got != "same-origin" {
		t.Fatalf("expected same-origin COOP, got %q", got)
	}
	if got := w.Header().Get("Permissions-Policy"); got == "" {
		t.Fatal("expected permissions policy to be set")
	}
	// Regression: the pairing QR scanner captures the camera in the SPA's
	// top-level document — camera=() broke getUserMedia with a
	// permissions-policy violation before the browser even prompted.
	if got := w.Header().Get("Permissions-Policy"); !strings.Contains(got, "camera=(self)") {
		t.Fatalf("app pages must allow camera=(self) for the QR scanner, got %q", got)
	}
	if got := w.Header().Get("Permissions-Policy"); strings.Contains(got, "microphone=(self)") {
		t.Fatalf("app pages must NOT allow microphone (only /recordaudio/ does), got %q", got)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("expected no-store cache control, got %q", got)
	}
	if got := w.Header().Get("Content-Security-Policy"); !strings.Contains(got, "connect-src 'self'") || strings.Contains(got, "ws: wss:") {
		t.Fatalf("expected scoped app CSP (no bare ws:/wss: schemes), got %q", got)
	}
}

func TestSecurityHeadersMiddlewareSetsHSTSWhenSecure(t *testing.T) {
	s := newTestServer(t)
	s.cfg.CookieSecure = true
	h := s.withSecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	r := httptest.NewRequest(http.MethodGet, "/notes", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	if got := w.Header().Get("Strict-Transport-Security"); got != "max-age=63072000; includeSubDomains" {
		t.Fatalf("expected HSTS, got %q", got)
	}
}

func TestSecurityHeadersMiddlewareSetsNoStoreOnLogin(t *testing.T) {
	s := newTestServer(t)
	h := s.withSecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	r := httptest.NewRequest(http.MethodPost, "/login", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("expected no-store cache control for login, got %q", got)
	}
}

func TestRequireTrustedRequestRejectsUntrustedHost(t *testing.T) {
	s := newTestServer(t)
	s.cfg.EnforceTrustedHost = true
	s.cfg.TrustedHosts = map[string]struct{}{"notes.example.com": {}}

	h := s.requireTrustedRequest(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	r := httptest.NewRequest(http.MethodGet, "/notes", nil)
	r.Host = "evil.example.com"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

func TestRequireTrustedRequestRejectsCrossSiteCookieMutation(t *testing.T) {
	s := newTestServer(t)
	s.cfg.TrustedOrigins = map[string]struct{}{"https://notes.example.com": {}}

	h := s.requireTrustedRequest(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	r := httptest.NewRequest(http.MethodPost, "/notes/1/pin", nil)
	r.Header.Set("Origin", "https://evil.example.com")
	r.AddCookie(&http.Cookie{Name: authCookieName, Value: "cookie-session"})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", w.Code)
	}
}

func TestRequireTrustedRequestAllowsBearerMutationWithoutOrigin(t *testing.T) {
	s := newTestServer(t)
	s.cfg.TrustedOrigins = map[string]struct{}{"https://notes.example.com": {}}

	h := s.requireTrustedRequest(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	r := httptest.NewRequest(http.MethodPost, "/notes/1/pin", nil)
	r.Header.Set("Authorization", "Bearer test-token")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	if w.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d", w.Code)
	}
}

func TestRequireTrustedRequestRejectsCrossSiteCookieMutationOnArbitraryPath(t *testing.T) {
	s := newTestServer(t)
	s.cfg.TrustedOrigins = map[string]struct{}{"https://notes.example.com": {}}

	h := s.requireTrustedRequest(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	r := httptest.NewRequest(http.MethodPost, "/exports/full", nil)
	r.Header.Set("Origin", "https://evil.example.com")
	r.AddCookie(&http.Cookie{Name: authCookieName, Value: "cookie-session"})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", w.Code)
	}
}

// Regression (security L-15/§3.26): the app CSP previously carried bare
// `ws: wss:` scheme sources, allowing WebSocket connections to ANY host — a
// ready-made exfiltration channel for any future XSS. connect-src must be
// scoped to 'self' plus the config-derived trusted hosts only.
func TestAppCSPScopesConnectSrcToTrustedHosts(t *testing.T) {
	s := newTestServer(t)
	s.cfg.TrustedHosts = map[string]struct{}{"notes.example.com:8443": {}, "localhost:8080": {}}

	csp := s.appCSP()
	// No bare scheme sources may remain once the valid ws://host / wss://host
	// sources are stripped ("ws:" is a prefix of "ws://", so strip first).
	stripped := strings.ReplaceAll(csp, "ws://", "")
	stripped = strings.ReplaceAll(stripped, "wss://", "")
	if strings.Contains(stripped, "ws:") {
		t.Fatalf("bare ws:/wss: scheme sources must be gone, got %q", csp)
	}
	if !strings.Contains(csp, "connect-src 'self'") {
		t.Fatalf("connect-src must keep 'self', got %q", csp)
	}
	for _, want := range []string{"ws://notes.example.com:8443", "wss://notes.example.com:8443", "ws://localhost:8080", "wss://localhost:8080"} {
		if !strings.Contains(csp, want) {
			t.Errorf("scoped CSP missing %q: %q", want, csp)
		}
	}
	if strings.Contains(csp, "ws://evil.example.com") {
		t.Fatalf("untrusted host leaked into CSP: %q", csp)
	}

	// Bracketed IPv6 literals are not valid CSP host-sources (Chromium
	// ignores them), so they must be skipped rather than emitted.
	s.cfg.TrustedHosts = map[string]struct{}{"[::1]:8080": {}, "localhost:8080": {}}
	csp = s.appCSP()
	if strings.Contains(csp, "[::1]") {
		t.Fatalf("bracketed IPv6 literal must not be emitted into connect-src, got %q", csp)
	}
	if !strings.Contains(csp, "ws://localhost:8080") {
		t.Fatalf("hostname source must still be emitted alongside the skipped IPv6 literal, got %q", csp)
	}

	// No trusted hosts → base policy unchanged.
	s.cfg.TrustedHosts = map[string]struct{}{}
	if got := s.appCSP(); got != appContentSecurityPolicy {
		t.Fatalf("empty trusted hosts must yield the base policy, got %q", got)
	}
}
