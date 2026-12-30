package llm

import (
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"os"
	"syscall"
	"time"
)

// SSRF guard for note-sourced LLM base URLs.
//
// The llm_inferencer note's base_url (and its per-tier overrides) is
// editable through the app by any session — untrusted input at the same
// trust level as RSS feed URLs and Mastodon instance URLs, which carry the
// same kind of guard (pkg/notetype/rss/fetch.go, pkg/notetype/mastodon/
// client.go). config.toml-sourced clients ([llm] base_url, tiers, features)
// are operator configuration and deliberately stay unguarded: the operator
// may point the local backend at a LAN host or tailnet address.
//
// The guard runs in the dialer's Control hook, which Go calls AFTER DNS
// resolution with the concrete IP — every dial (TLS handshakes and each
// redirect hop included) is checked, so DNS rebinding cannot bypass it.
// Refused addresses: loopback, private (RFC1918 + IPv6 ULA), link-local,
// multicast, unspecified, and the CGNAT/Tailscale shared space
// (100.64.0.0/10, which net.IP.IsPrivate does not cover).
//
// Escape hatch for self-hosters whose provider gateway lives on the
// LAN/tailnet: MENTIS_LLM_ALLOW_PRIVATE_HOSTS=1 (mirrors
// MENTIS_RSS_ALLOW_PRIVATE_HOSTS / MENTIS_MASTODON_ALLOW_PRIVATE_HOSTS).
// Tests flip AllowPrivateHosts directly to reach httptest listeners.
var AllowPrivateHosts = false

func init() {
	if os.Getenv("MENTIS_LLM_ALLOW_PRIVATE_HOSTS") == "1" {
		AllowPrivateHosts = true
	}
}

// cgnatNet is the RFC 6598 shared address space (100.64.0.0/10) — Tailscale
// and carrier-grade NAT live here.
var cgnatNet = mustCIDR("100.64.0.0/10")

func mustCIDR(s string) *net.IPNet {
	_, n, err := net.ParseCIDR(s)
	if err != nil {
		panic("llm: bad CIDR constant " + s)
	}
	return n
}

// IsPublicIP reports whether ip may be dialed by a note-sourced LLM client.
func IsPublicIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	return !cgnatNet.Contains(ip)
}

// guardControl is the dialer Control hook: refuse dials to non-public
// addresses unless the escape hatch is set.
func guardControl(_, address string, _ syscall.RawConn) error {
	if AllowPrivateHosts {
		return nil
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		// Defensive allow, mirroring the RSS guard: the dialer always
		// passes host:port.
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("llm: refuse dial to %s: unparseable address", address)
	}
	if !IsPublicIP(ip) {
		return fmt.Errorf("llm: refuse dial to non-public address %s (SSRF guard for note-configured provider URLs; set MENTIS_LLM_ALLOW_PRIVATE_HOSTS=1 to allow internal providers)", ip)
	}
	return nil
}

// newGuardedBaseTransport clones http.DefaultTransport and installs the
// SSRF-guarded dialer (same timeouts as the default dialer). Proxy is
// deliberately nil: with ProxyFromEnvironment the Control hook would see the
// PROXY's dial, not the target's — the per-dial guard would be bypassed for
// every note-sourced URL whenever HTTP(S)_PROXY is set. Self-hosters have the
// documented MENTIS_LLM_ALLOW_PRIVATE_HOSTS escape hatch instead.
//
// The tls_insecure skip is scoped to the configured [llm] backend host
// (tlsInsecureFor): a note-sourced provider URL must not inherit disabled
// certificate verification merely because the operator set the flag for
// their local backend.
func newGuardedBaseTransport() *http.Transport {
	return newGuardedBaseTransportFor(llmBaseURL())
}

// newGuardedBaseTransportFor is newGuardedBaseTransport for a specific
// endpoint.
func newGuardedBaseTransportFor(baseURL string) *http.Transport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	if tlsInsecureFor(baseURL) {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	dialer := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
		Control:   guardControl,
	}
	tr.DialContext = dialer.DialContext
	return tr
}

// newGuardedLLMHTTPClient mirrors newLLMHTTPClient (throttle transport,
// per-request timeout) but on the guarded base transport.
func newGuardedLLMHTTPClient() *http.Client {
	return newGuardedLLMHTTPClientFor(llmBaseURL())
}

// newGuardedLLMHTTPClientFor is newGuardedLLMHTTPClient for a specific
// endpoint (TLS policy scoped per tlsInsecureFor).
func newGuardedLLMHTTPClientFor(baseURL string) *http.Client {
	return &http.Client{
		Transport: &throttledTransport{base: newGuardedBaseTransportFor(baseURL)},
		Timeout:   llmRequestTimeout(),
	}
}

// newGuardedBatchHTTPClient mirrors newBatchHTTPClient (deliberately no
// retry transport) but on the guarded base transport.
func newGuardedBatchHTTPClient() *http.Client {
	return newGuardedBatchHTTPClientFor(llmBaseURL())
}

// newGuardedBatchHTTPClientFor is newGuardedBatchHTTPClient for a specific
// endpoint.
func newGuardedBatchHTTPClientFor(baseURL string) *http.Client {
	return &http.Client{
		Transport: newGuardedBaseTransportFor(baseURL),
		Timeout:   llmRequestTimeout(),
	}
}

// NewGuardedHTTPClient returns a plain HTTP client whose every dial passes
// the SSRF guard — for note-sourced base URLs used outside the chat/batch
// constructors (e.g. the provider model catalog fetch in llminferencer).
func NewGuardedHTTPClient(timeout time.Duration) *http.Client {
	return NewGuardedHTTPClientFor(llmBaseURL(), timeout)
}

// NewGuardedHTTPClientFor is NewGuardedHTTPClient for a specific endpoint.
func NewGuardedHTTPClientFor(baseURL string, timeout time.Duration) *http.Client {
	return &http.Client{Transport: newGuardedBaseTransportFor(baseURL), Timeout: timeout}
}

// NewGuardedChatClientWithKey is NewChatClientWithKey for base URLs taken
// from note config (the llm_inferencer note) rather than config.toml: every
// dial goes through the SSRF guard (see AllowPrivateHosts). Batch clients
// derived from it via NewBatchClientFromChat inherit the guard.
func NewGuardedChatClientWithKey(baseURL, model, apiKey string) *ChatClient {
	c := NewChatClientWithKey(baseURL, model, apiKey)
	c.http = newGuardedLLMHTTPClientFor(baseURL)
	c.ssrfGuarded = true
	return c
}
