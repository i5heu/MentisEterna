package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
)

const (
	// appContentSecurityPolicy is the BASE app policy. connect-src is 'self'
	// only here; the server scopes in explicit ws:// / wss:// sources for its
	// trusted hosts (see Server.appCSP). The previous bare `ws: wss:` scheme
	// sources matched EVERY host — a ready-made WebSocket exfiltration channel
	// for any future XSS.
	appContentSecurityPolicy  = "default-src 'self'; base-uri 'self'; frame-ancestors 'none'; object-src 'none'; img-src 'self' data: blob:; media-src 'self' blob:; style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self'; font-src 'self' data:; form-action 'self'"
	fileContentSecurityPolicy = "default-src 'none'; base-uri 'none'; form-action 'none'"
)

// appCSP returns the app Content-Security-Policy with connect-src scoped to
// the server's config-derived trusted hosts. 'self' covers same-origin
// fetches (and same-origin WebSocket on CSP3 browsers); the explicit
// ws://host / wss://host sources keep the app's own /ws socket working on
// browsers that do not map ws to 'self' — without opening WebSocket
// connections to arbitrary hosts.
func (s *Server) appCSP() string {
	hosts := make([]string, 0, len(s.cfg.TrustedHosts))
	for h := range s.cfg.TrustedHosts {
		hosts = append(hosts, h)
	}
	sort.Strings(hosts)
	if len(hosts) == 0 {
		return appContentSecurityPolicy
	}
	var b strings.Builder
	for _, h := range hosts {
		// Chromium rejects bracketed IPv6 literals in CSP host-sources
		// ("ws://[::1]:port" is ignored as an invalid source), so emit only
		// hostname/IPv4 hosts here (IPv6 entries all start with "[").
		// 'self' already covers same-origin WebSocket connections, and the
		// Host-header enforcement uses the full trusted set independently
		// of the CSP.
		if strings.HasPrefix(h, "[") {
			continue
		}
		fmt.Fprintf(&b, " ws://%s wss://%s", h, h)
	}
	return strings.Replace(appContentSecurityPolicy, "connect-src 'self'", "connect-src 'self'"+b.String(), 1)
}

// isRecordaudioPath reports whether a cleaned request path is the in-app
// recorder page. Real recorder URLs carry a parent id ("/recordaudio/123",
// "/recordaudio/123/date"); the bare prefix is matched too because
// cleanRequestPath strips trailing slashes.
func isRecordaudioPath(cleanedPath string) bool {
	return cleanedPath == "/recordaudio" || strings.HasPrefix(cleanedPath, "/recordaudio/")
}

func (s *Server) withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cleanedPath := cleanRequestPath(r.URL.Path)
		h := w.Header()
		if h.Get("X-Content-Type-Options") == "" {
			h.Set("X-Content-Type-Options", "nosniff")
		}
		if h.Get("X-Frame-Options") == "" {
			h.Set("X-Frame-Options", "DENY")
		}
		if h.Get("Referrer-Policy") == "" {
			if isRecordaudioPath(cleanedPath) {
				// Device-frontend #13 residual: the ingest token transits the
				// initial recorder URL before the client-side scrub, so the
				// recorder page must never leak it via a Referer header.
				h.Set("Referrer-Policy", "no-referrer")
			} else {
				h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
			}
		}
		if h.Get("Cross-Origin-Opener-Policy") == "" {
			h.Set("Cross-Origin-Opener-Policy", "same-origin")
		}
		if h.Get("Permissions-Policy") == "" {
			// camera=(self): the device-pairing QR scanner (OptionsView)
			// captures camera frames in the SPA's top-level document —
			// camera=() would make getUserMedia fail with a permissions-
			// policy violation before the browser even shows its prompt.
			// Everything else stays denied; microphone stays locked to the
			// /recordaudio/ page below.
			pp := "accelerometer=(), autoplay=(), camera=(self), geolocation=(), gyroscope=(), magnetometer=(), microphone=(), payment=(), usb=()"
			if isRecordaudioPath(cleanedPath) {
				// The in-app recorder page captures microphone audio, so the
				// top-level document must be allowed to use it. Everything
				// else (cross-origin iframes, other pages) stays blocked.
				pp = "accelerometer=(), autoplay=(), camera=(self), geolocation=(), gyroscope=(), magnetometer=(), microphone=(self), payment=(), usb=()"
			}
			h.Set("Permissions-Policy", pp)
		}
		if s.cfg.CookieSecure && h.Get("Strict-Transport-Security") == "" {
			h.Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains")
		}
		if isSensitivePath(cleanedPath) && h.Get("Cache-Control") == "" {
			h.Set("Cache-Control", "no-store")
		}
		if !strings.HasPrefix(cleanedPath, "/file/") && h.Get("Content-Security-Policy") == "" {
			h.Set("Content-Security-Policy", s.appCSP())
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) requireTrustedRequest(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.hostCheckApplies(r) && !s.hostTrusted(r) {
			http.Error(w, "invalid host", http.StatusBadRequest)
			return
		}

		if !s.requiresTrustedOrigin(r) {
			next.ServeHTTP(w, r)
			return
		}

		if err := s.validateTrustedOrigin(r); err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// hostCheckApplies reports whether the Host allowlist is enforced for r.
//
// M-2 (DNS-rebinding account takeover): on a default localhost deployment the
// attack arrives from the victim's own browser connecting to 127.0.0.1 with
// the attacker's domain in the Host header — i.e. from a LOOPBACK peer — so
// loopback peers are always checked, on every route including /login and
// /webauthn/*. Non-loopback peers are checked when the deployment itself is
// non-localhost (cfg.EnforceTrustedHost). Non-loopback peers on a
// localhost-public_base_url config remain unchecked, exactly as before this
// change; a direct (non-browser) client can spoof any Host anyway, so the
// allowlist's value is against browsers, and browser rebinding against a
// loopback deployment always arrives from loopback.
func (s *Server) hostCheckApplies(r *http.Request) bool {
	if s.cfg.EnforceTrustedHost {
		return true
	}
	return isLoopbackRemoteAddr(r.RemoteAddr)
}

// isLoopbackRemoteAddr reports whether the immediate peer is a loopback IP.
func isLoopbackRemoteAddr(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(remoteAddr))
	if err != nil {
		host = strings.TrimSpace(remoteAddr)
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// hostTrusted reports whether r's Host header is allowed: either explicitly
// trusted (the config-derived set: public_base_url host plus the loopback
// variants of the listen addr) or a loopback hostname (localhost, 127.0.0.1,
// ::1 — any port). A rebound attack always carries the attacker's domain in
// Host, never a loopback name, so trusting loopback names does not reopen
// the vector; it keeps legit localhost/127.0.0.1 access (including
// ephemeral-port test servers) working.
func (s *Server) hostTrusted(r *http.Request) bool {
	host := normalizeHostHeader(r.Host)
	if _, ok := s.cfg.TrustedHosts[host]; ok {
		return true
	}
	return isLocalhostHost(hostNameOnly(host))
}

// hostNameOnly strips the port (and IPv6 brackets) from a normalized Host
// header value.
func hostNameOnly(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return strings.Trim(h, "[]")
	}
	return strings.Trim(hostport, "[]")
}

func (s *Server) requiresTrustedOrigin(r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
		return false
	}
	cleanedPath := cleanRequestPath(r.URL.Path)
	if isLoginRoute(cleanedPath) {
		return false
	}
	if usesAuthCookie(r) || usesWebAuthnSessionCookie(r) {
		return true
	}
	if extractBearerToken(r) != "" {
		return false
	}
	if !isSensitivePath(cleanedPath) {
		return false
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	referer := strings.TrimSpace(r.Header.Get("Referer"))
	return origin != "" || referer != ""
}

func (s *Server) validateTrustedOrigin(r *http.Request) error {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin != "" {
		normalized := normalizeOrigin(origin)
		if normalized == "" {
			return errors.New("untrusted origin")
		}
		if _, ok := s.cfg.TrustedOrigins[normalized]; !ok {
			return fmt.Errorf("origin %q is not allowed", normalized)
		}
		return nil
	}

	referer := strings.TrimSpace(r.Header.Get("Referer"))
	if referer == "" {
		return errors.New("origin or referer required")
	}
	refURL, err := url.Parse(referer)
	if err != nil {
		return errors.New("invalid referer")
	}
	normalized := normalizeOrigin(refURL.Scheme + "://" + refURL.Host)
	if normalized == "" {
		return errors.New("invalid referer")
	}
	if _, ok := s.cfg.TrustedOrigins[normalized]; !ok {
		return fmt.Errorf("referer %q is not allowed", normalized)
	}
	return nil
}

func usesAuthCookie(r *http.Request) bool {
	_, err := r.Cookie(authCookieName)
	return err == nil
}

func usesWebAuthnSessionCookie(r *http.Request) bool {
	_, err := r.Cookie(webAuthnSessionCookie)
	return err == nil
}

func isLoginRoute(path string) bool {
	path = cleanRequestPath(path)
	return path == "/login" || strings.HasPrefix(path, "/webauthn/login/")
}

func (s *Server) decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, s.maxJSONBodyBytes())
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return false
		}
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return false
	}
	if err := ensureJSONEOF(dec); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return false
	}
	return true
}

func (s *Server) decodeOptionalJSONBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	if r.Body == nil || r.Body == http.NoBody {
		return true
	}
	r.Body = http.MaxBytesReader(w, r.Body, s.maxJSONBodyBytes())
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return true
		}
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return false
		}
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return false
	}
	if err := ensureJSONEOF(dec); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return false
	}
	return true
}

func (s *Server) maxJSONBodyBytes() int64 {
	if s.cfg.MaxJSONBodyBytes > 0 {
		return s.cfg.MaxJSONBodyBytes
	}
	return defaultMaxJSONBodyBytes
}

func ensureJSONEOF(dec *json.Decoder) error {
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("extra JSON value")
		}
		return err
	}
	return nil
}
