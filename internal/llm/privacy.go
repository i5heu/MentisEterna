package llm

import (
	"net"
	"net/url"
	"strings"
)

// EndpointExposer is implemented by the concrete config.toml-built clients
// (ChatClient, EmbeddingClient, OCRClient, STTClient) so call sites can ask
// where their requests would go. Test mocks do not implement it and are
// treated as local (in-process).
type EndpointExposer interface {
	EndpointBaseURL() string
}

func (c *ChatClient) EndpointBaseURL() string      { return c.BaseURL }
func (c *EmbeddingClient) EndpointBaseURL() string { return c.BaseURL }
func (c *OCRClient) EndpointBaseURL() string       { return c.BaseURL }
func (c *STTClient) EndpointBaseURL() string       { return c.BaseURL }

// Compile-time assertions: every production client type must keep exposing
// its endpoint. The high_private guards treat clients WITHOUT
// EndpointExposer as local (ClientEndpointIsRemote returns false), so a
// future wrapper that hides EndpointBaseURL would silently disable every
// privacy guard at once — these assertions make that a build failure
// instead (audit re-verification note).
var (
	_ EndpointExposer = (*ChatClient)(nil)
	_ EndpointExposer = (*EmbeddingClient)(nil)
	_ EndpointExposer = (*OCRClient)(nil)
	_ EndpointExposer = (*STTClient)(nil)
)

// BaseURLIsRemote reports whether an LLM endpoint base URL lives outside the
// operator's local trust zone. The high_private contract is "a remote LLM
// provider never receives content of a high_private note"; config.toml
// clients are deliberately unguarded because they usually point at a local
// or LAN backend — but the shipped template also supports external hosted
// providers, and then private note content would leave the machine on every
// save with no warning. This predicate draws the line:
//
//   - loopback, private (RFC 1918), CGNAT/Tailscale and link-local addresses
//     are the operator's own infrastructure → local;
//   - public IP literals → remote;
//   - hostnames other than localhost fail CLOSED to remote (they cannot be
//     verified without DNS, which can rebind).
func BaseURLIsRemote(baseURL string) bool {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return true // unparseable → fail closed
	}
	host := u.Hostname()
	if host == "" {
		return true
	}
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		// Literal address: local trust zone = loopback/private/CGNAT/
		// link-local/unspecified; anything public is remote.
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
			ip.IsLinkLocalMulticast() || ip.IsUnspecified() || cgnatNet.Contains(ip) {
			return false
		}
		return true
	}
	// Hostname we cannot verify → fail closed.
	return true
}

// ClientEndpointIsRemote reports whether the given client's endpoint is
// remote per BaseURLIsRemote. Clients that do not expose their endpoint
// (test mocks, wrapped clients) are treated as local.
func ClientEndpointIsRemote(client any) bool {
	if client == nil {
		return false
	}
	ex, ok := client.(EndpointExposer)
	if !ok {
		return false
	}
	return BaseURLIsRemote(ex.EndpointBaseURL())
}
