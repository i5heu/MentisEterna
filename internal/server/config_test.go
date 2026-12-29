package server

import (
	"context"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/config"
)

func TestLoadServerConfigDefaultsToHTTPWithoutTLS(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)

	cfg := mustServerConfig(t, ":8080")
	if got := cfg.PublicBaseURL; got != "http://localhost:8080" {
		t.Fatalf("PublicBaseURL = %q, want %q", got, "http://localhost:8080")
	}
	if cfg.CookieSecure {
		t.Fatal("expected CookieSecure to be false for default HTTP config")
	}
	if cfg.TLSEnabled() {
		t.Fatal("expected TLS to be disabled by default")
	}
}

func TestLoadServerConfigDefaultsToHTTPSWhenTLSConfigured(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().Server.TLSCertFile = "/tls/server.crt"
	config.Get().Server.TLSKeyFile = "/tls/server.key"

	cfg := mustServerConfig(t, ":8443")
	if got := cfg.PublicBaseURL; got != "https://localhost:8443" {
		t.Fatalf("PublicBaseURL = %q, want %q", got, "https://localhost:8443")
	}
	if !cfg.CookieSecure {
		t.Fatal("expected CookieSecure to be true for HTTPS config")
	}
	if !cfg.TLSEnabled() {
		t.Fatal("expected TLS to be enabled when cert and key are configured")
	}
	if cfg.TLSCertFile != "/tls/server.crt" {
		t.Fatalf("TLSCertFile = %q, want %q", cfg.TLSCertFile, "/tls/server.crt")
	}
	if cfg.TLSKeyFile != "/tls/server.key" {
		t.Fatalf("TLSKeyFile = %q, want %q", cfg.TLSKeyFile, "/tls/server.key")
	}
	if len(cfg.WebAuthnOrigins) != 1 || cfg.WebAuthnOrigins[0] != "https://localhost:8443" {
		t.Fatalf("WebAuthnOrigins = %#v, want [https://localhost:8443]", cfg.WebAuthnOrigins)
	}
}

func TestDefaultPublicBaseURLFallsBackForEphemeralPort(t *testing.T) {
	if got := defaultPublicBaseURL(":0", false); got != "http://localhost:8080" {
		t.Fatalf("defaultPublicBaseURL(:0, false) = %q, want %q", got, "http://localhost:8080")
	}
	if got := defaultPublicBaseURL(":0", true); got != "https://localhost:8080" {
		t.Fatalf("defaultPublicBaseURL(:0, true) = %q, want %q", got, "https://localhost:8080")
	}
}

func TestLoadServerConfigRejectsIncompleteTLS(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().Server.TLSCertFile = "/tls/server.crt"

	_, err := loadServerConfig(":8443")
	if err == nil || !strings.Contains(err.Error(), "tls_cert_file and tls_key_file") {
		t.Fatalf("loadServerConfig error = %v, want incomplete TLS error", err)
	}
}

func TestLoadServerConfigRejectsInsecurePublicURL(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().Server.PublicBaseURL = "http://notes.example.com"

	_, err := loadServerConfig(":8080")
	if err == nil || !strings.Contains(err.Error(), "must use https") {
		t.Fatalf("loadServerConfig error = %v, want HTTPS requirement", err)
	}
}

func TestStartReturnsConfigError(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().Server.TLSCertFile = "/tls/server.crt"
	s := newTestServer(t)

	err := s.Start(context.Background())
	if err == nil || !strings.Contains(err.Error(), "tls_cert_file and tls_key_file") {
		t.Fatalf("Start error = %v, want incomplete TLS error", err)
	}
}
