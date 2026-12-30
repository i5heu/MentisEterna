package server

// Regression tests for the DNS-rebinding Host enforcement (super-deep M-2),
// the websocket CheckOrigin wiring (one L-16 residual), and the recorder-page
// Referrer-Policy (device-frontend #13 residual).
//
// Scope note: the Host allowlist is enforced for every loopback peer (where
// the rebinding attack arrives from) on all routes, and for all peers on
// non-localhost deployments. Non-loopback peers on a localhost-public_base_url
// config remain unchecked, exactly as before — see requireTrustedRequest.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// rebindingProbe wraps a handler in the production trusted-request middleware
// and answers one request with the given Host and peer address.
func rebindingProbe(s *Server, method, path, host, remoteAddr string) *httptest.ResponseRecorder {
	h := s.requireTrustedRequest(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	r := httptest.NewRequest(method, path, nil)
	r.Host = host
	r.RemoteAddr = remoteAddr
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestRebindingHostRefusedFromLoopbackPeerOnAllRoutes(t *testing.T) {
	// Default localhost deployment: public_base_url derived as
	// http://localhost:8080, EnforceTrustedHost false (pinned by
	// TestCovauthLoadServerConfigLocalhostDoesNotEnforceHosts).
	s := newTestServer(t)
	if s.cfg.EnforceTrustedHost {
		t.Fatal("test setup: expected a localhost deployment (EnforceTrustedHost=false)")
	}

	// The M-2 attack: victim's browser rebinds evil.example to 127.0.0.1 and
	// connects from loopback with the attacker's domain in Host. Every route
	// must refuse it — including the origin-exempt /login and /webauthn/*.
	for _, path := range []string{"/", "/login", "/webauthn/login/begin", "/webauthn/login/finish", "/notes", "/session", "/ws", "/mcp"} {
		for _, peer := range []string{"127.0.0.1:55001", "[::1]:55001"} {
			w := rebindingProbe(s, http.MethodPost, path, "evil.example:8080", peer)
			if w.Code != http.StatusBadRequest {
				t.Errorf("POST %s Host=evil.example:8080 peer=%s: status = %d, want 400", path, peer, w.Code)
			}
		}
	}
}

func TestLegitLoopbackHostsAcceptedFromLoopbackPeer(t *testing.T) {
	s := newTestServer(t)
	for _, host := range []string{
		"localhost:8080", "127.0.0.1:8080", "[::1]:8080",
		"localhost:9090", "127.0.0.1:43211", "[::1]:65534", // any port
		"LOCALHOST:8080", // case-insensitive
	} {
		w := rebindingProbe(s, http.MethodGet, "/notes", host, "127.0.0.1:55001")
		if w.Code != http.StatusNoContent {
			t.Errorf("Host=%s from loopback peer: status = %d, want 204", host, w.Code)
		}
	}
}

func TestHostCheckScopeNonLoopbackPeerOnLocalhostConfig(t *testing.T) {
	// Documents the deliberate scope: a non-loopback peer on a localhost
	// deployment is not host-checked (identical to the pre-fix behavior; a
	// direct client can spoof any Host anyway — the allowlist exists against
	// browsers, and browser rebinding against a loopback deployment arrives
	// from loopback).
	s := newTestServer(t)
	w := rebindingProbe(s, http.MethodGet, "/notes", "evil.example:8080", "192.0.2.1:55001")
	if w.Code != http.StatusNoContent {
		t.Fatalf("non-loopback peer on localhost config: status = %d, want 204 (check skipped)", w.Code)
	}
}

func TestHostCheckAppliesToAllPeersOnPublicDeployment(t *testing.T) {
	s := newTestServer(t)
	s.cfg.EnforceTrustedHost = true
	s.cfg.TrustedHosts = map[string]struct{}{"notes.example.com": {}, "notes.example.com:443": {}}

	if w := rebindingProbe(s, http.MethodGet, "/notes", "evil.example", "192.0.2.1:55001"); w.Code != http.StatusBadRequest {
		t.Fatalf("public deployment, remote peer, evil host: status = %d, want 400", w.Code)
	}
	if w := rebindingProbe(s, http.MethodGet, "/notes", "notes.example.com", "192.0.2.1:55001"); w.Code != http.StatusNoContent {
		t.Fatalf("public deployment, remote peer, trusted host: status = %d, want 204", w.Code)
	}
	// Loopback hostnames stay trusted even on public deployments (a rebound
	// attack can never produce a loopback Host).
	if w := rebindingProbe(s, http.MethodGet, "/notes", "localhost:8080", "192.0.2.1:55001"); w.Code != http.StatusNoContent {
		t.Fatalf("public deployment, loopback host: status = %d, want 204", w.Code)
	}
}

func TestBuildTrustedHostSetIncludesLoopbackVariants(t *testing.T) {
	cfg := mustServerConfig(t, ":8080")
	for _, want := range []string{"localhost:8080", "127.0.0.1:8080", "[::1]:8080"} {
		if _, ok := cfg.TrustedHosts[want]; !ok {
			t.Errorf("TrustedHosts missing loopback variant %q: %v", want, cfg.TrustedHosts)
		}
	}
	// The listen-addr port is honored too.
	cfg = mustServerConfig(t, "127.0.0.1:9090")
	for _, want := range []string{"127.0.0.1:9090", "localhost:9090", "[::1]:9090"} {
		if _, ok := cfg.TrustedHosts[want]; !ok {
			t.Errorf("TrustedHosts missing %q for addr 127.0.0.1:9090: %v", want, cfg.TrustedHosts)
		}
	}
}

func TestWSCheckOriginWiring(t *testing.T) {
	s := newTestServer(t)
	s.cfg.TrustedOrigins = map[string]struct{}{normalizeOrigin("http://localhost:8080"): {}}

	mk := func(origin string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/ws", nil)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		return r
	}
	if !s.wsCheckOrigin(mk("")) {
		t.Error("no Origin header (non-browser client): want allowed")
	}
	if !s.wsCheckOrigin(mk("http://localhost:8080")) {
		t.Error("trusted origin: want allowed")
	}
	if s.wsCheckOrigin(mk("http://evil.example")) {
		t.Error("untrusted origin: want refused at upgrade time")
	}
	if s.wsCheckOrigin(mk("://bad")) {
		t.Error("malformed origin: want refused")
	}
}

func TestRecordaudioReferrerPolicyNoReferrer(t *testing.T) {
	s := newTestServer(t)
	h := s.withSecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	// The ingest token transits the initial recorder URL before the
	// client-side scrub: the recorder page must not leak it via Referer.
	// Real recorder URLs carry a parent id; the bare prefix is matched too.
	for _, path := range []string{"/recordaudio/123", "/recordaudio/123/date", "/recordaudio", "/recordaudio/"} {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if got := w.Header().Get("Referrer-Policy"); got != "no-referrer" {
			t.Errorf("%s Referrer-Policy = %q, want no-referrer", path, got)
		}
	}

	// Other paths keep the app default.
	r := httptest.NewRequest(http.MethodGet, "/notes", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if got := w.Header().Get("Referrer-Policy"); got != "strict-origin-when-cross-origin" {
		t.Fatalf("/notes Referrer-Policy = %q, want strict-origin-when-cross-origin", got)
	}

	// A handler-set policy is never overridden.
	h2 := s.withSecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Referrer-Policy", "same-origin")
		w.WriteHeader(http.StatusNoContent)
	}))
	r = httptest.NewRequest(http.MethodGet, "/recordaudio/x", nil)
	w = httptest.NewRecorder()
	h2.ServeHTTP(w, r)
	if got := w.Header().Get("Referrer-Policy"); got != "same-origin" {
		t.Fatalf("handler-set Referrer-Policy overridden: got %q", got)
	}
}

func TestRebindingRefusalBodyHasNoDetail(t *testing.T) {
	s := newTestServer(t)
	w := rebindingProbe(s, http.MethodPost, "/login", "evil.example", "127.0.0.1:55001")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", w.Code)
	}
	if strings.Contains(w.Body.String(), "evil.example") {
		t.Fatalf("refusal body echoes the attacker host: %q", w.Body.String())
	}
}
