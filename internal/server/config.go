package server

import (
	"fmt"
	"log"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strings"

	"github.com/i5heu/MentisEterna/internal/config"
)

const (
	defaultPublicHTTPBaseURL  = "http://localhost:8080"
	defaultPublicHTTPSBaseURL = "https://localhost:8080"
	defaultMaxJSONBodyBytes   = 1 << 20
)

type serverConfig struct {
	PublicBaseURL        string
	CookieSecure         bool
	WebAuthnRPID         string
	WebAuthnOrigins      []string
	TrustedOrigins       map[string]struct{}
	TrustedHosts         map[string]struct{}
	EnforceTrustedHost   bool
	// TrustedProxies lists the reverse proxies allowed to speak for clients
	// via X-Forwarded-For (throttle keying behind a reverse proxy). Empty =
	// RemoteAddr only (spoof-proof default). Sourced from
	// MENTIS_TRUSTED_PROXIES and the [server] trusted_proxies TOML key
	// (internal/config ServerConfig.TrustedProxies).
	TrustedProxies []netip.Prefix
	MaxUploadBytes       int64
	MaxInlineUploadBytes int64
	MaxJSONBodyBytes     int64
	TLSCertFile          string
	TLSKeyFile           string
}

func loadServerConfig(addr string) (serverConfig, error) {
	return loadServerConfigWith(addr, config.Get())
}

func loadServerConfigWith(addr string, cfg *config.Config) (serverConfig, error) {
	if cfg == nil {
		cfg = config.Get()
	}
	certFile := strings.TrimSpace(cfg.Server.TLSCertFile)
	keyFile := strings.TrimSpace(cfg.Server.TLSKeyFile)
	switch {
	case certFile == "" && keyFile == "":
		// TLS disabled
	case certFile == "" || keyFile == "":
		return serverConfig{}, fmt.Errorf("server: tls_cert_file and tls_key_file must both be set to enable HTTPS (config.toml [server])")
	}
	tlsEnabled := certFile != "" && keyFile != ""

	// B.4 / there 3.18 residual: an explicitly non-loopback listen addr
	// without a configured public_base_url would serve plaintext HTTP on a
	// foreign interface with host-only non-Secure cookies and no derived
	// public identity. Refuse to boot and tell the operator what to set.
	// Wildcard (":8080", "0.0.0.0") and loopback addrs keep working: the
	// derived public host is localhost for those (see
	// normalizeDefaultPublicAddr), so they are loopback deployments by
	// construction. (Refusing wildcard addrs too would break the default
	// config and the test harness, which boots on ":0"; the container
	// hardening — binding 127.0.0.1 in config.container.toml — is an
	// integrator follow-up.)
	if strings.TrimSpace(cfg.Server.PublicBaseURL) == "" {
		if host := explicitListenHost(addr); host != "" && !isUnspecifiedHost(host) && !isLocalhostHost(host) {
			return serverConfig{}, fmt.Errorf("server: listen addr %q binds a non-loopback interface but [server] public_base_url is unset; set public_base_url (https://) together with tls_cert_file/tls_key_file, or bind a loopback address", strings.TrimSpace(addr))
		}
	}

	baseURL := strings.TrimSpace(cfg.Server.PublicBaseURL)
	if baseURL == "" {
		baseURL = defaultPublicBaseURL(addr, tlsEnabled)
	}

	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		fallbackBaseURL := defaultPublicBaseURL(addr, tlsEnabled)
		log.Printf("server: invalid public_base_url=%q, falling back to %s", baseURL, fallbackBaseURL)
		parsed, _ = url.Parse(fallbackBaseURL)
	}
	parsed.Path = ""
	parsed.RawPath = ""
	parsed.RawQuery = ""
	parsed.Fragment = ""
	baseURL = strings.TrimRight(parsed.String(), "/")

	cookieSecure := parsed.Scheme == "https"
	if !cookieSecure && !isLocalhostHost(parsed.Hostname()) {
		return serverConfig{}, fmt.Errorf("server: public_base_url=%q must use https:// for non-localhost deployments", baseURL)
	}

	rpID := strings.TrimSpace(cfg.Auth.WebAuthnRPID)
	if rpID == "" {
		rpID = parsed.Hostname()
	}
	if rpID == "" {
		rpID = "localhost"
	}

	origins := cfg.Auth.WebAuthnRPOrigins
	if len(origins) == 0 {
		origins = []string{baseURL}
	}

	maxUploadBytes := cfg.Server.MaxUploadBytes
	maxInlineUploadBytes := cfg.Server.MaxInlineUploadBytes
	if maxInlineUploadBytes > maxUploadBytes {
		maxInlineUploadBytes = maxUploadBytes
	}

	maxJSONBodyBytes := cfg.Server.MaxJSONBodyBytes

	return serverConfig{
		PublicBaseURL:        baseURL,
		CookieSecure:         cookieSecure,
		WebAuthnRPID:         rpID,
		WebAuthnOrigins:      origins,
		TrustedOrigins:       buildTrustedOrigins(baseURL, origins),
		TrustedHosts:         buildTrustedHostSet(addr, parsed),
		EnforceTrustedHost:   !isLocalhostHost(parsed.Hostname()),
		TrustedProxies: parseTrustedProxies(strings.Join(
			append([]string{os.Getenv("MENTIS_TRUSTED_PROXIES")}, cfg.Server.TrustedProxies...), ",")),
		MaxUploadBytes:       maxUploadBytes,
		MaxInlineUploadBytes: maxInlineUploadBytes,
		MaxJSONBodyBytes:     maxJSONBodyBytes,
		TLSCertFile:          certFile,
		TLSKeyFile:           keyFile,
	}, nil
}

// explicitListenHost returns the host part of a listen addr when the operator
// named one explicitly ("192.168.1.5:8080", "notes.example.com:8080",
// "notes.example.com"). Wildcard addrs (":8080") yield ""; unspecified hosts
// ("0.0.0.0:8080", "::") are returned as-is and filtered by the caller via
// isUnspecifiedHost — both are treated as loopback deployments because the
// derived public host is localhost for them.
func explicitListenHost(addr string) string {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return strings.Trim(strings.TrimSpace(host), "[]")
	}
	if strings.HasPrefix(addr, ":") {
		return ""
	}
	return strings.Trim(addr, "[]")
}

// parseTrustedProxies parses a comma/space-separated list of IPs and CIDRs
// (MENTIS_TRUSTED_PROXIES). Invalid entries are logged and skipped — failing
// closed (their X-Forwarded-For is simply never honored).
func parseTrustedProxies(raw string) []netip.Prefix {
	var out []netip.Prefix
	for _, tok := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' }) {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		if strings.Contains(tok, "/") {
			p, err := netip.ParsePrefix(tok)
			if err != nil {
				log.Printf("server: ignoring invalid trusted proxy prefix %q: %v", tok, err)
				continue
			}
			out = append(out, p.Masked())
			continue
		}
		addr, err := netip.ParseAddr(tok)
		if err != nil {
			log.Printf("server: ignoring invalid trusted proxy address %q: %v", tok, err)
			continue
		}
		out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return out
}

func defaultPublicBaseURL(addr string, tlsEnabled bool) string {
	fallbackBaseURL := defaultPublicHTTPBaseURL
	scheme := "http"
	defaultPort := "80"
	if tlsEnabled {
		fallbackBaseURL = defaultPublicHTTPSBaseURL
		scheme = "https"
		defaultPort = "443"
	}

	host, port := normalizeDefaultPublicAddr(addr)
	if host == "" || port == "" || port == "0" {
		return fallbackBaseURL
	}
	if port == defaultPort {
		return scheme + "://" + canonicalHost(host)
	}
	return scheme + "://" + canonicalHostPort(host, port)
}

func normalizeDefaultPublicAddr(addr string) (host, port string) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return "", ""
	}
	if strings.HasPrefix(addr, ":") {
		return "localhost", strings.TrimPrefix(addr, ":")
	}
	if host, port, err := net.SplitHostPort(addr); err == nil {
		host = strings.TrimSpace(strings.Trim(host, "[]"))
		if host == "" || isUnspecifiedHost(host) {
			host = "localhost"
		}
		return host, strings.TrimSpace(port)
	}

	host = strings.TrimSpace(strings.Trim(addr, "[]"))
	if host == "" || isUnspecifiedHost(host) {
		host = "localhost"
	}
	return host, ""
}

func isUnspecifiedHost(host string) bool {
	ip := net.ParseIP(strings.TrimSpace(host))
	return ip != nil && ip.IsUnspecified()
}

func (c serverConfig) TLSEnabled() bool {
	return c.TLSCertFile != "" && c.TLSKeyFile != ""
}

func isLocalhostHost(host string) bool {
	host = strings.TrimSpace(strings.ToLower(host))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback()
}

func buildTrustedOrigins(baseURL string, extraOrigins []string) map[string]struct{} {
	trusted := make(map[string]struct{})
	for _, candidate := range append([]string{baseURL}, extraOrigins...) {
		if normalized := normalizeOrigin(candidate); normalized != "" {
			trusted[normalized] = struct{}{}
		}
	}
	return trusted
}

func buildTrustedHosts(u *url.URL) map[string]struct{} {
	trusted := make(map[string]struct{})
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return trusted
	}

	if port := strings.TrimSpace(u.Port()); port != "" {
		trusted[canonicalHostPort(host, port)] = struct{}{}
		return trusted
	}

	trusted[canonicalHost(host)] = struct{}{}
	if defaultPort := defaultPortForScheme(u.Scheme); defaultPort != "" {
		trusted[canonicalHostPort(host, defaultPort)] = struct{}{}
	}
	return trusted
}

// loopbackHostNames are the names a browser uses to reach a loopback
// deployment; all of them must stay trusted so default localhost deployments
// keep working while a rebound Host (evil.com) is refused (M-2).
var loopbackHostNames = []string{"localhost", "127.0.0.1", "::1"}

// buildTrustedHostSet extends the public_base_url-derived hosts with the
// loopback variants of the listen addr — localhost, 127.0.0.1 and ::1 with
// the actual port (from public_base_url and from the listen addr) — so tests
// and operators reaching the server as 127.0.0.1:PORT while public_base_url
// says localhost:PORT are both trusted.
func buildTrustedHostSet(addr string, u *url.URL) map[string]struct{} {
	trusted := buildTrustedHosts(u)
	ports := make(map[string]struct{})
	if p := strings.TrimSpace(u.Port()); p != "" {
		ports[p] = struct{}{}
	} else if d := defaultPortForScheme(u.Scheme); d != "" {
		ports[d] = struct{}{}
	}
	if _, port, err := net.SplitHostPort(strings.TrimSpace(addr)); err == nil {
		if port = strings.TrimSpace(port); port != "" && port != "0" {
			ports[port] = struct{}{}
		}
	}
	for port := range ports {
		for _, host := range loopbackHostNames {
			trusted[canonicalHostPort(host, port)] = struct{}{}
		}
	}
	if len(ports) == 0 {
		for _, host := range loopbackHostNames {
			trusted[canonicalHost(host)] = struct{}{}
		}
	}
	return trusted
}

func normalizeOrigin(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return ""
	}
	port := strings.TrimSpace(u.Port())
	if port == defaultPortForScheme(scheme) {
		port = ""
	}
	if port != "" {
		return scheme + "://" + canonicalHostPort(host, port)
	}
	return scheme + "://" + canonicalHost(host)
}

func normalizeHostHeader(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" {
		return ""
	}
	if host, port, err := net.SplitHostPort(raw); err == nil {
		return canonicalHostPort(strings.Trim(host, "[]"), port)
	}
	if strings.HasPrefix(raw, "[") && strings.HasSuffix(raw, "]") {
		return raw
	}
	return raw
}

func canonicalHost(host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	if strings.Contains(host, ":") {
		return "[" + host + "]"
	}
	return host
}

func canonicalHostPort(host, port string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	port = strings.TrimSpace(port)
	if host == "" || port == "" {
		return ""
	}
	return net.JoinHostPort(host, port)
}

func defaultPortForScheme(scheme string) string {
	switch strings.ToLower(strings.TrimSpace(scheme)) {
	case "http":
		return "80"
	case "https":
		return "443"
	default:
		return ""
	}
}
