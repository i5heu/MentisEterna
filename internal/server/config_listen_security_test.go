package server

// Regression tests for the insecure-listen-addr boot refusal (one B.4 / there
// 3.18 residual) and the trusted-proxy parsing (auth #2 / there 3.2 residual).

import (
	"net/netip"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/config"
)

func TestLoadServerConfigRefusesExplicitNonLoopbackAddrWithoutPublicBaseURL(t *testing.T) {
	cases := []struct {
		name    string
		addr    string
		baseURL string
		wantErr bool
	}{
		{"explicit LAN IP", "192.168.1.5:8080", "", true},
		{"explicit hostname", "notes.example.com:8080", "", true},
		{"hostname without port", "notes.example.com", "", true},
		{"explicit public IP", "203.0.113.7:8080", "", true},
		{"loopback IP", "127.0.0.1:8080", "", false},
		{"loopback v6", "[::1]:8080", "", false},
		{"localhost name", "localhost:8080", "", false},
		{"wildcard", ":8080", "", false},
		{"unspecified v4", "0.0.0.0:8080", "", false},
		{"ephemeral wildcard (test harness)", ":0", "", false},
		{"empty addr", "", "", false},
		{"non-loopback WITH public_base_url", "192.168.1.5:8080", "https://notes.example.com", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			config.Reset()
			t.Cleanup(config.Reset)
			config.Get().Server.PublicBaseURL = tc.baseURL
			_, err := loadServerConfig(tc.addr)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("addr %q with public_base_url=%q: want boot refusal", tc.addr, tc.baseURL)
				}
				if !strings.Contains(err.Error(), "public_base_url") {
					t.Fatalf("error must tell the operator to set public_base_url, got: %v", err)
				}
			} else if err != nil {
				t.Fatalf("addr %q with public_base_url=%q: unexpected error: %v", tc.addr, tc.baseURL, err)
			}
		})
	}
}

func TestParseTrustedProxies(t *testing.T) {
	prefs := parseTrustedProxies("127.0.0.1, 10.0.0.0/8,, ::1/128\n192.168.0.0/16")
	if len(prefs) != 4 {
		t.Fatalf("parsed %d prefixes, want 4: %v", len(prefs), prefs)
	}
	mustAddr := func(s string) netip.Addr {
		a, err := netip.ParseAddr(s)
		if err != nil {
			t.Fatalf("parse %q: %v", s, err)
		}
		return a
	}
	// Plain IPs become single-address prefixes.
	if !prefs[0].Contains(mustAddr("127.0.0.1")) || prefs[0].Contains(mustAddr("127.0.0.2")) {
		t.Errorf("plain IP prefix wrong: %v", prefs[0])
	}
	if !prefs[1].Contains(mustAddr("10.1.2.3")) || prefs[1].Contains(mustAddr("11.0.0.1")) {
		t.Errorf("CIDR prefix wrong: %v", prefs[1])
	}

	// Invalid entries are skipped (fail closed), not fatal.
	prefs = parseTrustedProxies("not-an-ip, 999.1.1.1, 10.0.0.0/33, 127.0.0.1")
	if len(prefs) != 1 {
		t.Fatalf("invalid entries must be skipped, got %v", prefs)
	}

	if got := parseTrustedProxies(""); len(got) != 0 {
		t.Fatalf("empty input must yield no prefixes, got %v", got)
	}
}

func TestLoadServerConfigReadsTrustedProxiesEnv(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	t.Setenv("MENTIS_TRUSTED_PROXIES", "127.0.0.1,10.0.0.0/8")
	cfg := mustServerConfig(t, ":8080")
	if len(cfg.TrustedProxies) != 2 {
		t.Fatalf("TrustedProxies = %v, want 2 prefixes", cfg.TrustedProxies)
	}

	t.Setenv("MENTIS_TRUSTED_PROXIES", "")
	cfg = mustServerConfig(t, ":8080")
	if len(cfg.TrustedProxies) != 0 {
		t.Fatalf("unset env must yield no trusted proxies, got %v", cfg.TrustedProxies)
	}
}
