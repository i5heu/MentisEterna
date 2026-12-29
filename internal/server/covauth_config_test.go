package server

import (
	"net/url"
	"testing"

	"github.com/i5heu/MentisEterna/internal/config"
)

func TestCovauthNormalizeDefaultPublicAddr(t *testing.T) {
	cases := []struct {
		addr     string
		wantHost string
		wantPort string
	}{
		{"", "", ""},
		{"   ", "", ""},
		{":8080", "localhost", "8080"},
		{":0", "localhost", "0"},
		{"127.0.0.1:9000", "127.0.0.1", "9000"},
		{"0.0.0.0:8080", "localhost", "8080"}, // unspecified -> localhost
		{"[::]:8080", "localhost", "8080"},    // unspecified v6 -> localhost
		{"[::1]:8080", "::1", "8080"},
		{"example.com:8080", "example.com", "8080"},
		{"example.com", "example.com", ""}, // no port
		{"0.0.0.0", "localhost", ""},       // unspecified bare host
		{"[::1]", "::1", ""},
		{"  example.com:1234  ", "example.com", "1234"},
	}
	for _, tc := range cases {
		host, port := normalizeDefaultPublicAddr(tc.addr)
		if host != tc.wantHost || port != tc.wantPort {
			t.Errorf("normalizeDefaultPublicAddr(%q) = (%q, %q), want (%q, %q)",
				tc.addr, host, port, tc.wantHost, tc.wantPort)
		}
	}
}

func TestCovauthIsUnspecifiedHost(t *testing.T) {
	cases := []struct {
		host string
		want bool
	}{
		{"0.0.0.0", true},
		{"::", true},
		{" 0.0.0.0 ", true},
		{"127.0.0.1", false},
		{"::1", false},
		{"192.168.1.1", false},
		{"example.com", false}, // not an IP
		{"", false},
	}
	for _, tc := range cases {
		if got := isUnspecifiedHost(tc.host); got != tc.want {
			t.Errorf("isUnspecifiedHost(%q) = %v, want %v", tc.host, got, tc.want)
		}
	}
}

func TestCovauthDefaultPublicBaseURL(t *testing.T) {
	cases := []struct {
		addr string
		tls  bool
		want string
	}{
		{"", false, "http://localhost:8080"},
		{":0", false, "http://localhost:8080"},
		{":0", true, "https://localhost:8080"},
		{":8080", false, "http://localhost:8080"},
		{":80", false, "http://localhost"}, // default port dropped
		{":443", true, "https://localhost"},
		{":443", false, "http://localhost:443"},
		{":8443", true, "https://localhost:8443"},
		{"0.0.0.0:8080", false, "http://localhost:8080"},
		{"127.0.0.1:9000", false, "http://127.0.0.1:9000"},
		{"example.com:8080", false, "http://example.com:8080"},
		{"example.com:80", false, "http://example.com"},
		{"example.com", false, "http://localhost:8080"}, // no port -> fallback
		{"[::1]:8080", false, "http://[::1]:8080"},
		{"[::]:8080", false, "http://localhost:8080"},
	}
	for _, tc := range cases {
		if got := defaultPublicBaseURL(tc.addr, tc.tls); got != tc.want {
			t.Errorf("defaultPublicBaseURL(%q, %v) = %q, want %q", tc.addr, tc.tls, got, tc.want)
		}
	}
}

func TestCovauthNormalizeOrigin(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"https://notes.example.com", "https://notes.example.com"},
		{"https://Notes.Example.COM/", "https://notes.example.com"},
		{"https://notes.example.com:443", "https://notes.example.com"}, // default port dropped
		{"http://notes.example.com:80", "http://notes.example.com"},
		{"http://notes.example.com:8080", "http://notes.example.com:8080"},
		{"https://notes.example.com:8443/path?q=1#frag", "https://notes.example.com:8443"},
		{"http://[::1]:8080", "http://[::1]:8080"},
		{"http://[::1]", "http://[::1]"},
		{"  https://notes.example.com  ", "https://notes.example.com"},
		{"", ""},
		{"notaurl", ""},
		{"https://", ""},
		{"//notes.example.com", ""}, // no scheme
		{"https://:8080", ""},       // no host
	}
	for _, tc := range cases {
		if got := normalizeOrigin(tc.raw); got != tc.want {
			t.Errorf("normalizeOrigin(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestCovauthNormalizeHostHeader(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{"example.com", "example.com"},
		{"Example.COM", "example.com"},
		{"example.com:8080", "example.com:8080"},
		{"Example.COM:8080", "example.com:8080"},
		{"[::1]", "[::1]"},
		{"[::1]:8080", "[::1]:8080"},
	}
	for _, tc := range cases {
		if got := normalizeHostHeader(tc.raw); got != tc.want {
			t.Errorf("normalizeHostHeader(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestCovauthCanonicalHostAndPort(t *testing.T) {
	if got := canonicalHost("Example.COM"); got != "example.com" {
		t.Fatalf("canonicalHost = %q", got)
	}
	if got := canonicalHost("::1"); got != "[::1]" {
		t.Fatalf("canonicalHost v6 = %q", got)
	}
	if got := canonicalHost("  "); got != "" {
		t.Fatalf("canonicalHost blank = %q", got)
	}
	if got := canonicalHostPort("example.com", "8080"); got != "example.com:8080" {
		t.Fatalf("canonicalHostPort = %q", got)
	}
	if got := canonicalHostPort("::1", "8080"); got != "[::1]:8080" {
		t.Fatalf("canonicalHostPort v6 = %q", got)
	}
	if got := canonicalHostPort("", "8080"); got != "" {
		t.Fatalf("canonicalHostPort empty host = %q", got)
	}
	if got := canonicalHostPort("example.com", ""); got != "" {
		t.Fatalf("canonicalHostPort empty port = %q", got)
	}
}

func TestCovauthDefaultPortForScheme(t *testing.T) {
	cases := []struct {
		scheme string
		want   string
	}{
		{"http", "80"},
		{"https", "443"},
		{"HTTP", "80"},
		{" HTTPS ", "443"},
		{"ws", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := defaultPortForScheme(tc.scheme); got != tc.want {
			t.Errorf("defaultPortForScheme(%q) = %q, want %q", tc.scheme, got, tc.want)
		}
	}
}

func TestCovauthBuildTrustedHosts(t *testing.T) {
	// Explicit port: only host:port is trusted.
	u, _ := url.Parse("https://notes.example.com:8443")
	hosts := buildTrustedHosts(u)
	if len(hosts) != 1 {
		t.Fatalf("explicit port: hosts = %v", hosts)
	}
	if _, ok := hosts["notes.example.com:8443"]; !ok {
		t.Fatalf("explicit port: missing notes.example.com:8443 in %v", hosts)
	}

	// No port: bare host + scheme default port.
	u, _ = url.Parse("https://notes.example.com")
	hosts = buildTrustedHosts(u)
	if _, ok := hosts["notes.example.com"]; !ok {
		t.Fatalf("no port: missing bare host in %v", hosts)
	}
	if _, ok := hosts["notes.example.com:443"]; !ok {
		t.Fatalf("no port: missing default-port host in %v", hosts)
	}

	u, _ = url.Parse("http://notes.example.com")
	hosts = buildTrustedHosts(u)
	if _, ok := hosts["notes.example.com:80"]; !ok {
		t.Fatalf("http no port: missing :80 host in %v", hosts)
	}

	// Empty host -> empty set.
	u, _ = url.Parse("https://")
	hosts = buildTrustedHosts(u)
	if len(hosts) != 0 {
		t.Fatalf("empty host: hosts = %v", hosts)
	}
}

func TestCovauthBuildTrustedOriginsSkipsInvalid(t *testing.T) {
	trusted := buildTrustedOrigins("https://notes.example.com", []string{"https://extra.example.com:8443", "not-a-url", ""})
	if _, ok := trusted["https://notes.example.com"]; !ok {
		t.Fatalf("base URL missing: %v", trusted)
	}
	if _, ok := trusted["https://extra.example.com:8443"]; !ok {
		t.Fatalf("extra origin missing: %v", trusted)
	}
	if len(trusted) != 2 {
		t.Fatalf("invalid entries must be skipped: %v", trusted)
	}
}

func TestCovauthLoadServerConfigInvalidBaseURLFallsBack(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().Server.PublicBaseURL = "not a url at all"

	cfg := mustServerConfig(t, ":8080")
	if cfg.PublicBaseURL != "http://localhost:8080" {
		t.Fatalf("invalid public_base_url must fall back, got %q", cfg.PublicBaseURL)
	}
}

func TestCovauthLoadServerConfigStripsPathQueryFragment(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().Server.PublicBaseURL = "https://notes.example.com/some/path/?q=1#frag"

	cfg := mustServerConfig(t, ":0")
	if cfg.PublicBaseURL != "https://notes.example.com" {
		t.Fatalf("path/query/fragment must be stripped, got %q", cfg.PublicBaseURL)
	}
	if !cfg.CookieSecure {
		t.Fatal("https base URL must set CookieSecure")
	}
	if !cfg.EnforceTrustedHost {
		t.Fatal("non-localhost https must enforce trusted hosts")
	}
}

func TestCovauthLoadServerConfigExplicitWebAuthnAndLimits(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().Server.PublicBaseURL = "https://notes.example.com"
	config.Get().Auth.WebAuthnRPID = "login.example.com"
	config.Get().Auth.WebAuthnRPOrigins = []string{"https://login.example.com", "https://alt.example.com"}
	config.Get().Server.MaxUploadBytes = 1000
	config.Get().Server.MaxInlineUploadBytes = 5000 // over the upload cap -> clamped
	config.Get().Server.MaxJSONBodyBytes = 4096

	cfg := mustServerConfig(t, ":0")
	if cfg.WebAuthnRPID != "login.example.com" {
		t.Fatalf("WebAuthnRPID = %q", cfg.WebAuthnRPID)
	}
	if len(cfg.WebAuthnOrigins) != 2 || cfg.WebAuthnOrigins[0] != "https://login.example.com" {
		t.Fatalf("WebAuthnOrigins = %v", cfg.WebAuthnOrigins)
	}
	if cfg.MaxInlineUploadBytes != 1000 {
		t.Fatalf("MaxInlineUploadBytes must clamp to MaxUploadBytes, got %d", cfg.MaxInlineUploadBytes)
	}
	if cfg.MaxJSONBodyBytes != 4096 {
		t.Fatalf("MaxJSONBodyBytes = %d", cfg.MaxJSONBodyBytes)
	}
	// Trusted origins include the base URL and both extra origins.
	for _, want := range []string{"https://notes.example.com", "https://login.example.com", "https://alt.example.com"} {
		if _, ok := cfg.TrustedOrigins[want]; !ok {
			t.Fatalf("TrustedOrigins missing %q: %v", want, cfg.TrustedOrigins)
		}
	}
	if !cfg.EnforceTrustedHost {
		t.Fatal("non-localhost deployment must enforce the trusted-host allowlist")
	}
	if _, ok := cfg.TrustedHosts["notes.example.com"]; !ok {
		t.Fatalf("TrustedHosts missing notes.example.com: %v", cfg.TrustedHosts)
	}
	if _, ok := cfg.TrustedHosts["notes.example.com:443"]; !ok {
		t.Fatalf("TrustedHosts missing notes.example.com:443: %v", cfg.TrustedHosts)
	}
}

func TestCovauthLoadServerConfigLocalhostDoesNotEnforceHosts(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	// Default: http://localhost:8080 derived from the addr.
	cfg := mustServerConfig(t, ":9090")
	if cfg.PublicBaseURL != "http://localhost:9090" {
		t.Fatalf("PublicBaseURL = %q", cfg.PublicBaseURL)
	}
	if cfg.EnforceTrustedHost {
		t.Fatal("localhost deployments must not enforce the host allowlist")
	}
	if cfg.CookieSecure {
		t.Fatal("http localhost must not set CookieSecure")
	}
	if cfg.WebAuthnRPID != "localhost" {
		t.Fatalf("WebAuthnRPID = %q", cfg.WebAuthnRPID)
	}
}

func TestCovauthListenerURL(t *testing.T) {
	cases := []struct {
		addr string
		tls  bool
		want string
	}{
		{":8080", false, "http://localhost:8080"},
		{":8080", true, "https://localhost:8080"},
		{"", false, "http://localhost"},
		{"  ", true, "https://localhost"},
		{"127.0.0.1:9000", false, "http://127.0.0.1:9000"},
		{"notes.example.com:443", true, "https://notes.example.com:443"},
	}
	for _, tc := range cases {
		if got := listenerURL(tc.addr, tc.tls); got != tc.want {
			t.Errorf("listenerURL(%q, %v) = %q, want %q", tc.addr, tc.tls, got, tc.want)
		}
	}
}

func TestCovauthGenerateTokenHex(t *testing.T) {
	tok, err := generateTokenHex(32)
	if err != nil {
		t.Fatalf("generateTokenHex: %v", err)
	}
	if len(tok) != 64 {
		t.Fatalf("token length = %d, want 64", len(tok))
	}
	tok2, err := generateTokenHex(32)
	if err != nil {
		t.Fatalf("generateTokenHex: %v", err)
	}
	if tok == tok2 {
		t.Fatal("two generated tokens must differ")
	}
	empty, err := generateTokenHex(0)
	if err != nil || empty != "" {
		t.Fatalf("generateTokenHex(0) = %q, %v", empty, err)
	}
}

func TestCovauthServerConfigTLSEnabled(t *testing.T) {
	var cfg serverConfig
	if cfg.TLSEnabled() {
		t.Fatal("zero config must not be TLS-enabled")
	}
	cfg.TLSCertFile = "/cert.pem"
	if cfg.TLSEnabled() {
		t.Fatal("cert without key must not be TLS-enabled")
	}
	cfg.TLSKeyFile = "/key.pem"
	if !cfg.TLSEnabled() {
		t.Fatal("cert + key must be TLS-enabled")
	}
}
