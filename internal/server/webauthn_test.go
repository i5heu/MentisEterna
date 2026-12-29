package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/i5heu/MentisEterna/internal/config"
)

func TestWebAuthnRegisterBeginAcceptsAuthCookieAndSetsSecureSessionCookie(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().Server.PublicBaseURL = "https://notes.example.com"
	s := newTestServer(t)
	token := createTestSession(t, s)

	r := httptest.NewRequest(http.MethodGet, "/webauthn/register/begin", nil)
	r.AddCookie(&http.Cookie{Name: authCookieName, Value: token})
	w := httptest.NewRecorder()
	s.handleWebAuthnRegisterBegin(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	cookies := w.Result().Cookies()
	for _, c := range cookies {
		if c.Name == webAuthnSessionCookie {
			if !c.Secure {
				t.Fatal("expected WebAuthn session cookie to be Secure for HTTPS base URL")
			}
			return
		}
	}
	t.Fatal("expected WebAuthn session cookie to be set")
}

// TestWebAuthnDisabledServerKeepsServing pins the graceful-degrade contract
// required by go-webauthn v0.18+ (which validates the RP ID as a domain
// string): a server booted with an IP-literal public_base_url must stay
// alive and answer every WebAuthn endpoint with a clean 503 instead of
// nil-panicking, while a domain base URL keeps passkeys fully enabled.
func TestWebAuthnDisabledServerKeepsServing(t *testing.T) {
	tests := map[string]struct {
		publicBaseURL string
		wantEnabled   bool
	}{
		// Domain host → valid RP ID → passkeys enabled. Guards against the
		// degrade path ever firing for a legitimate hostname (a false
		// disable would silently kill passkeys on a working deployment).
		"domain base URL keeps passkeys enabled": {
			publicBaseURL: "https://notes.example.com",
			wantEnabled:   true,
		},
		// IP-literal host → invalid RP ID (refused by go-webauthn's domain
		// validation) → passkeys disabled, server still boots. Before the
		// graceful degrade this was log.Fatalf: every IP-hosted self-hosted
		// instance would die at startup on the v0.18 upgrade.
		"https base URL with an IP host disables passkeys but not the server": {
			publicBaseURL: "https://192.168.1.5:8443",
			wantEnabled:   false,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			config.Reset()
			t.Cleanup(config.Reset)
			config.Get().Server.PublicBaseURL = tc.publicBaseURL

			// The boot itself is the regression test: with the old
			// log.Fatalf this call terminated the whole test binary.
			s := newTestServer(t)

			if got := s.passkeysEnabled(); got != tc.wantEnabled {
				t.Fatalf("passkeysEnabled() = %v, want %v", got, tc.wantEnabled)
			}
			if tc.wantEnabled {
				return
			}

			// Password/session auth must be unaffected by the disabled
			// passkey feature: createTestSession exercises the db-backed
			// session path end to end (admin password + session row).
			token := createTestSession(t, s)

			registerBegin := httptest.NewRequest(http.MethodGet, "/webauthn/register/begin", nil)
			registerBegin.AddCookie(&http.Cookie{Name: authCookieName, Value: token})
			endpoints := map[string]struct {
				handler func(http.ResponseWriter, *http.Request)
				req     *http.Request
			}{
				// register/begin generates the creation challenge — a
				// missing guard nil-panics inside BeginRegistration.
				"register/begin": {handler: s.handleWebAuthnRegisterBegin, req: registerBegin},
				// register/finish parses the ceremony cookie before using
				// the instance; the guard must fire first so callers see the
				// honest 503 instead of a misleading "session not found".
				"register/finish": {handler: s.handleWebAuthnRegisterFinish, req: httptest.NewRequest(http.MethodPost, "/webauthn/register/finish", nil)},
				// login/begin is the unauthenticated passwordless entry
				// point — it must degrade to the same 503, never a 500.
				"login/begin": {handler: s.handleWebAuthnLoginBegin, req: httptest.NewRequest(http.MethodGet, "/webauthn/login/begin", nil)},
				// login/finish reads the ceremony cookie first; guard-first
				// keeps the diagnostic honest here too.
				"login/finish": {handler: s.handleWebAuthnLoginFinish, req: httptest.NewRequest(http.MethodPost, "/webauthn/login/finish", nil)},
			}
			for endpoint, ep := range endpoints {
				w := httptest.NewRecorder()
				ep.handler(w, ep.req)
				if w.Code != http.StatusServiceUnavailable {
					t.Fatalf("%s: expected %d, got %d: %s", endpoint, http.StatusServiceUnavailable, w.Code, w.Body.String())
				}
				// The response payload is the contract the frontend
				// surfaces to the user; it must explain the outage.
				if !strings.Contains(w.Body.String(), "passkeys are disabled") {
					t.Fatalf("%s: response must explain the disable, got %q", endpoint, w.Body.String())
				}
			}
		})
	}
}

// TestNewWebAuthnDomainRPIDsAlwaysEnabled is the property pin for one side
// of the validation boundary: every syntactically valid domain host must
// yield a usable WebAuthn instance — the graceful degrade may never fire
// for a legitimate hostname, whatever the label.
func TestNewWebAuthnDomainRPIDsAlwaysEnabled(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	rapid.Check(t, func(rt *rapid.T) {
		label := rapid.StringMatching(`[a-z][a-z0-9]{0,11}`).Draw(rt, "label")
		host := label + ".example.com"

		config.Reset()
		config.Get().Server.PublicBaseURL = "https://" + host
		w, err := newWebAuthn(mustServerConfig(t, ":0"))
		if err != nil || w == nil {
			rt.Fatalf("valid domain RP ID %q must keep passkeys enabled (err=%v, w=%v)", host, err, w)
		}
	})
}

// TestNewWebAuthnIPRPIDsAlwaysDisabled pins the other side of the boundary:
// every IPv4-literal public_base_url host derives an RP ID that
// net.ParseIP accepts — exactly what go-webauthn's domain validation
// refuses — so the server must deterministically take the
// passkeys-disabled path, whatever the address.
func TestNewWebAuthnIPRPIDsAlwaysDisabled(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	rapid.Check(t, func(rt *rapid.T) {
		o1 := rapid.Uint8().Draw(rt, "octet1")
		o2 := rapid.Uint8().Draw(rt, "octet2")
		o3 := rapid.Uint8().Draw(rt, "octet3")
		o4 := rapid.Uint8().Draw(rt, "octet4")
		ip := fmt.Sprintf("%d.%d.%d.%d", o1, o2, o3, o4)

		config.Reset()
		config.Get().Server.PublicBaseURL = "https://" + ip
		w, err := newWebAuthn(mustServerConfig(t, ":0"))
		if err == nil || w != nil {
			rt.Fatalf("IP-literal RP ID %q must disable passkeys (err=%v, w=%v)", ip, err, w)
		}
	})
}
