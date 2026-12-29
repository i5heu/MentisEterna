package server

import (
	"fmt"
	"log"
	"net"
	"net/url"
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
		TrustedHosts:         buildTrustedHosts(parsed),
		EnforceTrustedHost:   !isLocalhostHost(parsed.Hostname()),
		MaxUploadBytes:       maxUploadBytes,
		MaxInlineUploadBytes: maxInlineUploadBytes,
		MaxJSONBodyBytes:     maxJSONBodyBytes,
		TLSCertFile:          certFile,
		TLSKeyFile:           keyFile,
	}, nil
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
