package server

import (
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	stdpath "path"
	"strings"
	"time"

	"github.com/i5heu/MentisEterna/internal/db"
)

// authCookieName is the name of the cookie used for browser-based auth
// (so that embedded resource requests like <img> can be authenticated).
const authCookieName = "auth_token"

// authCookieSameSite is Lax: the session cookie must ride along on top-level
// GET navigations that arrive from OTHER sites — the mastodon OAuth callback
// is a cross-site redirect from the instance back to the app, and a Strict
// cookie is withheld there (first hit 401s, reload works). Lax still withholds
// the cookie on cross-site POSTs and subresource requests, so cookie-based
// state-changing routes keep their CSRF posture.
const authCookieSameSite = http.SameSiteLaxMode

func (s *Server) setAuthCookie(w http.ResponseWriter, token string, expiresAt time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     authCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.cfg.CookieSecure,
		SameSite: authCookieSameSite,
		Expires:  expiresAt,
	})
}

func (s *Server) clearAuthCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     authCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   s.cfg.CookieSecure,
		SameSite: authCookieSameSite,
		Expires:  time.Unix(0, 0),
		MaxAge:   -1,
	})
}

func initAdminPassword(d *db.DB) error {
	// L-5/L-16: legacy unsalted SHA-512 hashes are no longer accepted at
	// login. Refuse to boot while one exists rather than letting the owner
	// discover the lockout at first login — the fix is a deliberate password
	// reset, not a silent surprise.
	if legacy, err := d.HasLegacyPasswordHash(); err != nil {
		return fmt.Errorf("auth: check legacy password hash: %w", err)
	} else if legacy {
		return fmt.Errorf("security: database contains a legacy unsalted SHA-512 password hash, " +
			"which is no longer accepted (trivially crackable offline); " +
			"set MENTIS_INITIAL_PASSWORD to reset the admin password and boot")
	}
	has, err := d.HasAdminPassword()
	if err != nil {
		return fmt.Errorf("auth: check admin password: %w", err)
	}
	if has {
		return nil
	}

	// §3.15: the initial admin password is never printed to stdout (container
	// logs, journald, and log shippers are routinely broader-read than the
	// host). The operator supplies it via MENTIS_INITIAL_PASSWORD; if unset,
	// boot refuses with a clear instruction instead of minting a secret that
	// lands in logs and cannot be rotated through the API.
	pw := strings.TrimSpace(os.Getenv("MENTIS_INITIAL_PASSWORD"))
	if pw == "" {
		return fmt.Errorf("security: no admin password is set and MENTIS_INITIAL_PASSWORD is unset; " +
			"set MENTIS_INITIAL_PASSWORD to choose the initial admin password (only read on first boot)")
	}
	if len(pw) < 12 {
		return fmt.Errorf("security: MENTIS_INITIAL_PASSWORD must be at least 12 characters")
	}
	if err := d.SetAdminPassword(pw); err != nil {
		return fmt.Errorf("auth: set admin password: %w", err)
	}
	log.Printf("auth: initial admin password set from MENTIS_INITIAL_PASSWORD")
	return nil
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !s.decodeJSONBody(w, r, &in) {
		return
	}
	in.Username = strings.TrimSpace(in.Username)
	if in.Username == "" || in.Password == "" {
		http.Error(w, "username and password required", http.StatusBadRequest)
		return
	}

	usernameKey := throttleKeyUsername(strings.ToLower(in.Username))
	ipKey := throttleKeyIP(clientIPFromRequest(r))
	if wait, allowed := s.loginThrottle.allow(usernameKey, ipKey); !allowed {
		w.Header().Set("Retry-After", formatRetryAfter(wait))
		http.Error(w, "invalid credentials", http.StatusTooManyRequests)
		return
	}

	// Bound concurrent argon2id verifications: each costs 64 MiB, so an
	// unauthenticated concurrent burst must not multiply that without limit.
	// (Nil semaphore = directly-constructed test server: no bound.)
	if s.pwVerifySem != nil {
		select {
		case s.pwVerifySem <- struct{}{}:
			defer func() { <-s.pwVerifySem }()
		default:
			w.Header().Set("Retry-After", "1")
			http.Error(w, "invalid credentials", http.StatusTooManyRequests)
			return
		}
	}

	ok, err := s.db.CheckPassword(in.Username, in.Password)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !ok {
		s.loginThrottle.recordFailure(usernameKey, ipKey)
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
		return
	}

	s.loginThrottle.recordSuccess(usernameKey, ipKey)
	token, expiresAt, err := s.db.CreateSession(in.Username)
	if err != nil {
		writeErr(w, err)
		return
	}
	s.setAuthCookie(w, token, expiresAt)
	writeJSON(w, http.StatusOK, map[string]string{
		"token":      token,
		"expires_at": expiresAt.Format("2006-01-02T15:04:05Z"),
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if token := sessionTokenFromRequest(r); token != "" {
		if err := s.db.DeleteSession(token); err != nil && !errors.Is(err, db.ErrNotFound) {
			writeErr(w, err)
			return
		}
	}
	s.clearAuthCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	username, _, err := s.sessionUsername(r)
	if errors.Is(err, db.ErrNotFound) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": true,
		"username":      username,
	})
}

func cleanRequestPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return stdpath.Clean(p)
}

func isAPIPath(p string) bool {
	p = cleanRequestPath(p)
	return p == "/health" || p == "/session" || p == "/logout" || p == "/ws" || p == "/notes" || strings.HasPrefix(p, "/notes/") ||
		p == "/note-types" ||
		p == "/jobs" || strings.HasPrefix(p, "/jobs/") ||
		p == "/mcp" || strings.HasPrefix(p, "/mcp/") ||
		strings.HasPrefix(p, "/ingest/") || p == "/devices" ||
		strings.HasPrefix(p, "/webauthn/") || strings.HasPrefix(p, "/file/") ||
		p == "/files" || strings.HasPrefix(p, "/files/") ||
		strings.HasPrefix(p, "/system/") || strings.HasPrefix(p, "/backup/") || strings.HasPrefix(p, "/maintenance/") ||
		p == "/tags" || strings.HasPrefix(p, "/tags?")
}

func isSensitivePath(p string) bool {
	p = cleanRequestPath(p)
	// The OAuth callback rides the authorization code in its URL query and
	// its completion page identifies the connected account — never cache it.
	return p == "/login" || strings.HasPrefix(p, "/webauthn/") ||
		strings.HasPrefix(p, "/oauth/") || isAPIPath(p)
}

// requireAuth enforces a valid session for the wrapped handler.
// Public routes should be registered without this middleware.
func (s *Server) requireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _, err := s.sessionUsername(r)
		if errors.Is(err, db.ErrNotFound) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if err != nil {
			writeErr(w, err)
			return
		}

		next.ServeHTTP(w, r)
	})
}

func sessionTokenFromRequest(r *http.Request) string {
	token := extractBearerToken(r)
	if token != "" {
		return token
	}
	if c, err := r.Cookie(authCookieName); err == nil {
		return c.Value
	}
	return ""
}

func (s *Server) sessionUsername(r *http.Request) (string, string, error) {
	token := sessionTokenFromRequest(r)
	if token == "" {
		return "", "", db.ErrNotFound
	}
	username, err := s.db.ValidateSession(token)
	if err != nil {
		return "", token, err
	}
	return username, token, nil
}

func (s *Server) authenticateSession(r *http.Request) string {
	username, _, err := s.sessionUsername(r)
	if errors.Is(err, db.ErrNotFound) {
		return ""
	}
	if err != nil {
		log.Printf("auth session: %v", err)
		return ""
	}
	return username
}

func clientIPFromRequest(r *http.Request) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}
