package llm

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// setAllowPrivateHosts flips the SSRF-guard escape hatch for the duration of
// a test (production leaves it false; the env var sets it at startup).
func setAllowPrivateHosts(t *testing.T, v bool) {
	t.Helper()
	old := AllowPrivateHosts
	AllowPrivateHosts = v
	t.Cleanup(func() { AllowPrivateHosts = old })
}

func TestIsPublicIP(t *testing.T) {
	cases := []struct {
		ip   string
		want bool
	}{
		{"127.0.0.1", false},          // loopback
		{"10.0.0.5", false},           // RFC1918
		{"172.16.0.1", false},         // RFC1918
		{"192.168.1.20", false},       // RFC1918
		{"169.254.169.254", false},    // link-local (cloud metadata)
		{"100.64.0.1", false},         // CGNAT range start
		{"100.96.0.1", false},         // CGNAT mid-range (Tailscale space)
		{"100.127.255.254", false},    // CGNAT range end
		{"224.0.0.1", false},          // multicast
		{"0.0.0.0", false},            // unspecified
		{"::1", false},                // IPv6 loopback
		{"fc00::1", false},            // IPv6 ULA (private)
		{"fe80::1", false},            // IPv6 link-local
		{"ff02::1", false},            // IPv6 multicast
		{"::", false},                 // IPv6 unspecified
		{"::ffff:127.0.0.1", false},   // v4-mapped loopback
		{"::ffff:192.168.1.1", false}, // v4-mapped private
		{"8.8.8.8", true},
		{"1.1.1.1", true},
		{"203.0.113.9", true}, // TEST-NET-3 documentation range
		{"2606:4700:4700::1111", true},
	}
	for _, c := range cases {
		ip := net.ParseIP(c.ip)
		if ip == nil {
			t.Fatalf("ParseIP(%q) failed", c.ip)
		}
		if got := IsPublicIP(ip); got != c.want {
			t.Errorf("IsPublicIP(%s) = %v, want %v", c.ip, got, c.want)
		}
	}
	if IsPublicIP(nil) {
		t.Error("IsPublicIP(nil) must be false")
	}
}

// okChatServer answers one OpenAI-compatible chat completion.
func okChatServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"OK"}}]}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestGuardedChatClientRefusesNonPublicDial(t *testing.T) {
	srv := okChatServer(t)

	t.Run("guard refuses loopback", func(t *testing.T) {
		setAllowPrivateHosts(t, false)
		c := NewGuardedChatClientWithKey(srv.URL, "m", "k")
		if !c.ssrfGuarded {
			t.Fatal("guarded constructor must mark the client")
		}
		_, err := c.Complete([]ChatMessage{{Role: "user", Content: "hi"}})
		if err == nil || !strings.Contains(err.Error(), "SSRF guard") {
			t.Fatalf("dial to loopback must be refused by the guard, got %v", err)
		}
	})

	t.Run("escape hatch allows loopback", func(t *testing.T) {
		setAllowPrivateHosts(t, true)
		c := NewGuardedChatClientWithKey(srv.URL, "m", "k")
		reply, err := c.Complete([]ChatMessage{{Role: "user", Content: "hi"}})
		if err != nil || reply != "OK" {
			t.Fatalf("with the hatch the dial must succeed, got reply=%q err=%v", reply, err)
		}
	})

	t.Run("plain constructor stays unguarded", func(t *testing.T) {
		// config.toml-sourced clients keep the operator-trusted transport.
		setAllowPrivateHosts(t, false)
		c := NewChatClientWithKey(srv.URL, "m", "k")
		if c.ssrfGuarded {
			t.Fatal("plain constructor must not mark the client")
		}
		if _, err := c.Complete([]ChatMessage{{Role: "user", Content: "hi"}}); err != nil {
			t.Fatalf("unguarded client must dial loopback freely, got %v", err)
		}
	})
}

func TestNewGuardedHTTPClientRefusesNonPublicDial(t *testing.T) {
	srv := okChatServer(t)

	setAllowPrivateHosts(t, false)
	c := NewGuardedHTTPClient(5 * time.Second)
	if _, err := c.Get(srv.URL); err == nil || !strings.Contains(err.Error(), "SSRF guard") {
		t.Fatalf("guarded plain client must refuse loopback, got %v", err)
	}

	setAllowPrivateHosts(t, true)
	c2 := NewGuardedHTTPClient(5 * time.Second)
	resp, err := c2.Get(srv.URL)
	if err != nil {
		t.Fatalf("with the hatch the dial must succeed, got %v", err)
	}
	_ = resp.Body.Close()
}

func TestNewBatchClientFromChatInheritsGuard(t *testing.T) {
	srv := okChatServer(t)
	setAllowPrivateHosts(t, false)

	guarded := NewBatchClientFromChat(NewGuardedChatClientWithKey(srv.URL, "m", "k"))
	if _, err := guarded.http.Get(srv.URL); err == nil || !strings.Contains(err.Error(), "SSRF guard") {
		t.Fatalf("batch client derived from a guarded chat client must refuse loopback, got %v", err)
	}

	plain := NewBatchClientFromChat(NewChatClientWithKey(srv.URL, "m", "k"))
	resp, err := plain.http.Get(srv.URL)
	if err != nil {
		t.Fatalf("batch client derived from a plain chat client must dial freely, got %v", err)
	}
	_ = resp.Body.Close()
}
