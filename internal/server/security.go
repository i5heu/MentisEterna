package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
		fmt.Fprintf(&b, " ws://%s wss://%s", h, h)
	}
	return strings.Replace(appContentSecurityPolicy, "connect-src 'self'", "connect-src 'self'"+b.String(), 1)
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
			h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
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
			if strings.HasPrefix(cleanedPath, "/recordaudio/") {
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
		if s.cfg.EnforceTrustedHost {
			host := normalizeHostHeader(r.Host)
			if _, ok := s.cfg.TrustedHosts[host]; !ok {
				http.Error(w, "invalid host", http.StatusBadRequest)
				return
			}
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
