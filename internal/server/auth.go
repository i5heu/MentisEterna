package server

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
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
	ipKey := throttleKeyIP(s.clientIP(r))
	// Auth #3 residual: the block check and the password-verification slot
	// reservation are one atomic step (allowReserve), so a concurrent burst
	// cannot pass the check more times than there are argon2 slots. The slot
	// is released by recordFailure/recordSuccess or an explicit releaseSlot
	// on the error path.
	wait, allowResult := s.loginThrottle.allowReserve(usernameKey, ipKey)
	switch allowResult {
	case loginAllowBlocked:
		w.Header().Set("Retry-After", formatRetryAfter(wait))
		http.Error(w, "invalid credentials", http.StatusTooManyRequests)
		return
	case loginAllowNoSlot:
		// Bound concurrent argon2id verifications (64 MiB each): excess
		// attempts are answered 429 before any KDF work runs.
		w.Header().Set("Retry-After", "1")
		http.Error(w, "invalid credentials", http.StatusTooManyRequests)
		return
	}

	ok, err := s.db.CheckPassword(in.Username, in.Password)
	if err != nil {
		s.loginThrottle.releaseSlot()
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
	token := sessionTokenFromRequest(r)
	username := ""
	if token != "" {
		// Resolve the owner BEFORE deleting the row: revoking a session must
		// terminate its open websockets too (L10), and the hub keys
		// connections by username.
		if name, err := s.db.ValidateSession(token); err == nil {
			username = name
		}
		if err := s.db.DeleteSession(token); err != nil && !errors.Is(err, db.ErrNotFound) {
			writeErr(w, err)
			return
		}
	}
	if username != "" && s.liveHub != nil {
		s.liveHub.CloseUser(username)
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
		strings.HasPrefix(p, "/account/") ||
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

// clientIP returns the effective client IP for throttling. When the immediate
// peer is a trusted proxy (cfg.TrustedProxies, fix 15 / there 3.2), the
// X-Forwarded-For chain is honored: walking from the right (the side the
// trusted proxy appended to), the first entry that is not itself a trusted
// proxy is the client — entries further left are client-supplied and
// spoofable, so they are never trusted. Without trusted proxies configured,
// or when the peer is not one, this is exactly clientIPFromRequest.
func (s *Server) clientIP(r *http.Request) string {
	remote := clientIPFromRequest(r)
	if s == nil || len(s.cfg.TrustedProxies) == 0 {
		return remote
	}
	remoteAddr, err := netip.ParseAddr(strings.Trim(remote, "[]"))
	if err != nil || !s.isTrustedProxy(remoteAddr) {
		return remote
	}
	xff := r.Header.Get("X-Forwarded-For")
	if strings.TrimSpace(xff) == "" {
		return remote
	}
	entries := strings.Split(xff, ",")
	for i := len(entries) - 1; i >= 0; i-- {
		candidate := strings.TrimSpace(entries[i])
		addr, err := netip.ParseAddr(strings.Trim(candidate, "[]"))
		if err != nil {
			// Unparseable entry: fail closed to the immediate peer rather
			// than letting a client-controlled string become a rotatable
			// throttle key.
			return remote
		}
		if !s.isTrustedProxy(addr) {
			return candidate
		}
	}
	// Every entry is a trusted proxy: the left-most is the original client.
	return strings.TrimSpace(entries[0])
}

// isTrustedProxy reports whether addr matches one of the configured trusted
// proxy prefixes.
func (s *Server) isTrustedProxy(addr netip.Addr) bool {
	for _, p := range s.cfg.TrustedProxies {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// sessionTokenHash mirrors internal/db's unexported hashSessionToken
// (SHA-256, hex-encoded; L-4): the sessions table stores digests only, so
// server-side session maintenance must hash tokens the same way.
func sessionTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// minPasswordLen is the minimum accepted password length, matching the
// MENTIS_INITIAL_PASSWORD boot requirement.
const minPasswordLen = 12

// handleAccountPassword rotates the account password (there 3.15 residual:
// no rotation path existed). Session-authenticated and origin-checked like
// other mutations (the route is registered behind requireAuth, and cookie
// mutations go through validateTrustedOrigin). It verifies the current
// password, enforces the minimum length, rehashes with the current argon2
// parameters, deletes every other session (the current one survives), and
// closes the other sessions' open websockets.
func (s *Server) handleAccountPassword(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	username, token, err := s.sessionUsername(r)
	if errors.Is(err, db.ErrNotFound) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if !s.decodeJSONBody(w, r, &in) {
		return
	}
	if in.CurrentPassword == "" || in.NewPassword == "" {
		http.Error(w, "current_password and new_password required", http.StatusBadRequest)
		return
	}
	if len(in.NewPassword) < minPasswordLen {
		http.Error(w, "new_password must be at least 12 characters", http.StatusBadRequest)
		return
	}
	ok, err := s.db.CheckPassword(username, in.CurrentPassword)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !ok {
		http.Error(w, "current password is incorrect", http.StatusUnauthorized)
		return
	}
	// Single-account invariant (L-22): the only auth row is 'admin', and
	// SetAdminPassword is the exported rehash path — it hashes with the
	// current argon2 parameters.
	if err := s.db.SetAdminPassword(in.NewPassword); err != nil {
		writeErr(w, fmt.Errorf("rotate password: %w", err))
		return
	}
	// Delete every other session; the current one survives the rotation.
	if _, err := s.db.Exec(`DELETE FROM sessions WHERE username = ? AND token != ?`, username, sessionTokenHash(token)); err != nil {
		writeErr(w, fmt.Errorf("rotate password: delete other sessions: %w", err))
		return
	}
	// The deleted sessions may still hold open websockets; close them now
	// (the hub janitor would also catch them on its next revalidation tick).
	if s.liveHub != nil {
		s.liveHub.CloseOtherUserSessions(username, token)
	}
	writeJSON(w, http.StatusOK, map[string]any{"rotated": true})
}
