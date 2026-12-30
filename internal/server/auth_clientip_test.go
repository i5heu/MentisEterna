package server

// Regression tests for the trusted-proxy X-Forwarded-For handling
// (auth #2 / there 3.2 residual, fix 15).

import (
	"net/http/httptest"
	"testing"
)

func clientIPProbe(s *Server, remoteAddr, xff string) string {
	r := httptest.NewRequest("GET", "/notes", nil)
	r.RemoteAddr = remoteAddr
	if xff != "" {
		r.Header.Set("X-Forwarded-For", xff)
	}
	return s.clientIP(r)
}

func TestClientIPDefaultIgnoresForwardedFor(t *testing.T) {
	s := newTestServer(t) // no trusted proxies configured
	if got := clientIPProbe(s, "203.0.113.9:1234", "1.2.3.4"); got != "203.0.113.9" {
		t.Fatalf("no trusted proxies: clientIP = %q, want the RemoteAddr host", got)
	}
}

func TestClientIPUntrustedPeerIgnoresForwardedFor(t *testing.T) {
	s := newTestServer(t)
	s.cfg.TrustedProxies = parseTrustedProxies("127.0.0.1")
	// Peer is not a trusted proxy: the header is client-supplied spoofing.
	if got := clientIPProbe(s, "203.0.113.9:1234", "1.2.3.4"); got != "203.0.113.9" {
		t.Fatalf("untrusted peer: clientIP = %q, want RemoteAddr host (XFF ignored)", got)
	}
}

func TestClientIPTrustedPeerHonorsForwardedFor(t *testing.T) {
	s := newTestServer(t)
	s.cfg.TrustedProxies = parseTrustedProxies("127.0.0.1, 10.0.0.0/8")

	if got := clientIPProbe(s, "127.0.0.1:8080", "1.2.3.4"); got != "1.2.3.4" {
		t.Fatalf("trusted peer, single XFF entry: clientIP = %q, want 1.2.3.4", got)
	}
	// CIDR-matched proxy.
	if got := clientIPProbe(s, "10.1.2.3:9000", "5.6.7.8"); got != "5.6.7.8" {
		t.Fatalf("CIDR trusted peer: clientIP = %q, want 5.6.7.8", got)
	}
	// Trusted peer but no header: fall back to the peer address.
	if got := clientIPProbe(s, "127.0.0.1:8080", ""); got != "127.0.0.1" {
		t.Fatalf("trusted peer without XFF: clientIP = %q, want 127.0.0.1", got)
	}
}

func TestClientIPWalksChainFromTheTrustedSide(t *testing.T) {
	s := newTestServer(t)
	s.cfg.TrustedProxies = parseTrustedProxies("127.0.0.1")

	// The client injected a spoofed left-most entry; the trusted proxy
	// appended the real client IP on the right. Walking from the trusted
	// side must yield the real client, never the spoofed entry.
	if got := clientIPProbe(s, "127.0.0.1:8080", "6.6.6.6, 1.2.3.4"); got != "1.2.3.4" {
		t.Fatalf("spoofed left-most entry: clientIP = %q, want 1.2.3.4 (right-most untrusted)", got)
	}
	// Chain through another trusted proxy: skip trusted entries.
	s.cfg.TrustedProxies = parseTrustedProxies("127.0.0.1, 10.0.0.0/8")
	if got := clientIPProbe(s, "127.0.0.1:8080", "1.2.3.4, 10.1.2.3"); got != "1.2.3.4" {
		t.Fatalf("chain with trusted intermediate: clientIP = %q, want 1.2.3.4", got)
	}
	// Every entry is a trusted proxy: the left-most is the original client.
	if got := clientIPProbe(s, "127.0.0.1:8080", "10.1.2.3, 10.4.5.6"); got != "10.1.2.3" {
		t.Fatalf("all-trusted chain: clientIP = %q, want left-most 10.1.2.3", got)
	}
}
