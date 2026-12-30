package llm

import (
	"testing"

	"github.com/i5heu/MentisEterna/internal/config"
)

// The high_private contract is "a remote LLM provider never receives content
// of a high_private note". BaseURLIsRemote draws the local/remote line for
// config.toml-built clients.
func TestBaseURLIsRemote(t *testing.T) {
	cases := []struct {
		baseURL string
		remote  bool
	}{
		{"http://localhost:8080", false},
		{"http://localhost:11434/v1", false},
		{"http://foo.localhost:8080", false},
		{"http://127.0.0.1:8080", false},
		{"http://[::1]:8080", false},
		{"http://192.168.1.10:8080", false},    // LAN — operator's own infrastructure
		{"http://10.0.0.5:8080", false},        // RFC 1918
		{"http://100.64.0.5:8080", false},      // CGNAT/Tailscale
		{"http://169.254.1.1:8080", false},     // link-local
		{"http://8.8.8.8:8080", true},          // public IP literal
		{"https://api.openrouter.ai/v1", true}, // hosted provider hostname
		{"https://api.mistral.ai/v1", true},
		{"https://llm.example.com/v1", true}, // unverifiable hostname fails closed
		{"http://musicbrainz.org:8080", true},
		{"", true},        // empty fails closed
		{"://bad", true},  // unparseable fails closed
		{"http://", true}, // no host fails closed
	}
	for _, tc := range cases {
		if got := BaseURLIsRemote(tc.baseURL); got != tc.remote {
			t.Errorf("BaseURLIsRemote(%q) = %v, want %v", tc.baseURL, got, tc.remote)
		}
	}
}

func TestClientEndpointIsRemote(t *testing.T) {
	// Real config-built clients expose their endpoint.
	if !ClientEndpointIsRemote(NewChatClient("https://api.example.com/v1", "m")) {
		t.Error("remote ChatClient must report remote")
	}
	if ClientEndpointIsRemote(NewChatClient("http://127.0.0.1:8080/v1", "m")) {
		t.Error("loopback ChatClient must report local")
	}
	// Mocks and nil are treated as local (in-process).
	if ClientEndpointIsRemote(nil) {
		t.Error("nil client must report local")
	}
	if ClientEndpointIsRemote(struct{}{}) {
		t.Error("non-exposing client must report local")
	}
}

// Regression (security M-19): [llm] tls_insecure documents "skip TLS
// verification for the LLM backend" but previously disabled certificate
// verification for EVERY provider client — a MITM on api.openrouter.ai would
// harvest the stored API key. The skip must apply only to the configured
// backend's host:port.
func TestTLSInsecureForScopedToConfiguredBackend(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().LLM.BaseURL = "https://llm.lan:8443"
	config.Get().LLM.TLSInsecure = true

	if !tlsInsecureFor("https://llm.lan:8443/v1") {
		t.Error("the configured backend itself must keep the insecure skip")
	}
	if tlsInsecureFor("https://api.openrouter.ai/v1") {
		t.Error("a remote provider must NOT inherit the insecure skip")
	}
	if tlsInsecureFor("https://llm.lan:9999/v1") {
		t.Error("a different port on the same host must NOT inherit the skip")
	}
	if tlsInsecureFor("https://other.lan:8443/v1") {
		t.Error("a different host must NOT inherit the skip")
	}

	config.Get().LLM.TLSInsecure = false
	if tlsInsecureFor("https://llm.lan:8443/v1") {
		t.Error("flag off must disable the skip everywhere")
	}
}
