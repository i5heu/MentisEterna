package server

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/i5heu/MentisEterna/internal/db"
)

// WebAuthnUser wraps db.User data to satisfy the webauthn.User interface.
type WebAuthnUser struct {
	ID       int64
	Username string
	db       *db.DB
}

// WebAuthnID returns the user handle as a byte slice.
func (u *WebAuthnUser) WebAuthnID() []byte {
	return db.Int64ToUserHandle(u.ID)
}

// WebAuthnName returns the username.
func (u *WebAuthnUser) WebAuthnName() string {
	return u.Username
}

// WebAuthnDisplayName returns the username (a dedicated display name can be added later).
func (u *WebAuthnUser) WebAuthnDisplayName() string {
	return u.Username
}

// WebAuthnCredentials queries the database and returns all stored credentials for this user.
func (u *WebAuthnUser) WebAuthnCredentials() []webauthn.Credential {
	creds, err := u.db.GetWebAuthnCredentials(u.ID)
	if err != nil {
		log.Printf("webauthn: get credentials for user %d: %v", u.ID, err)
		return nil
	}
	return creds
}

const webAuthnSessionCookie = "wa_sid"

// maxWebAuthnSessions bounds the ceremony store: /webauthn/login/begin is
// public and unthrottled by design, so without a cap an attacker grows the
// map without bound (measured ~0.9 kB per abandoned begin). 1024 entries is
// far beyond what a single-user app ever needs concurrently.
const maxWebAuthnSessions = 1024

// webAuthnSessionStore is an in-memory store for WebAuthn session data.
type webAuthnSessionStore struct {
	mu       sync.Mutex
	sessions map[string]webauthnSessionEntry
}

type webauthnSessionEntry struct {
	Data    webauthn.SessionData
	Expires time.Time
}

func newWebAuthnSessionStore() *webAuthnSessionStore {
	return &webAuthnSessionStore{sessions: make(map[string]webauthnSessionEntry)}
}

func (s *webAuthnSessionStore) Set(token string, data webauthn.SessionData) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	// Sweep expired entries on every insert: the TTL was previously honored
	// only lazily in Get, so abandoned ceremonies were never reclaimed.
	for k, e := range s.sessions {
		if now.After(e.Expires) {
			delete(s.sessions, k)
		}
	}
	if _, ok := s.sessions[token]; !ok && len(s.sessions) >= maxWebAuthnSessions {
		// At capacity: evict the entry that expires soonest.
		oldestKey := ""
		var oldest time.Time
		for k, e := range s.sessions {
			if oldestKey == "" || e.Expires.Before(oldest) {
				oldestKey, oldest = k, e.Expires
			}
		}
		if oldestKey != "" {
			delete(s.sessions, oldestKey)
		}
	}
	s.sessions[token] = webauthnSessionEntry{Data: data, Expires: now.Add(5 * time.Minute)}
}

func (s *webAuthnSessionStore) Get(token string) (webauthn.SessionData, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.sessions[token]
	if !ok || time.Now().After(entry.Expires) {
		if ok {
			delete(s.sessions, token)
		}
		return webauthn.SessionData{}, false
	}
	delete(s.sessions, token) // single-use
	return entry.Data, true
}

// webAuthnBeginLimiter is a fixed-window per-IP rate limiter for the public
// GET /webauthn/login/begin endpoint. The store cap bounds memory, but a
// rate limit additionally keeps an attacker from churning ceremonies (and
// log lines) at line rate. Windows are one minute; the map is capped and
// stale windows are evicted.
type webAuthnBeginLimiter struct {
	mu      sync.Mutex
	now     func() time.Time
	windows map[string]webAuthnBeginWindow
}

type webAuthnBeginWindow struct {
	count       int
	windowStart time.Time
}

const (
	webAuthnBeginWindowSize   = time.Minute
	webAuthnBeginMaxPerWindow = 30
	webAuthnBeginMaxKeys      = 4096
)

func newWebAuthnBeginLimiter() *webAuthnBeginLimiter {
	return &webAuthnBeginLimiter{now: time.Now, windows: make(map[string]webAuthnBeginWindow)}
}

// allow reports whether this IP may mint another login-begin ceremony now.
func (l *webAuthnBeginLimiter) allow(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	for k, w := range l.windows {
		if now.Sub(w.windowStart) >= webAuthnBeginWindowSize {
			delete(l.windows, k)
		}
	}
	w, ok := l.windows[ip]
	if !ok {
		if len(l.windows) >= webAuthnBeginMaxKeys {
			// At capacity: refuse new keys rather than grow without bound.
			return false
		}
		w = webAuthnBeginWindow{windowStart: now}
	}
	if now.Sub(w.windowStart) >= webAuthnBeginWindowSize {
		w = webAuthnBeginWindow{windowStart: now}
	}
	if w.count >= webAuthnBeginMaxPerWindow {
		l.windows[ip] = w
		return false
	}
	w.count++
	l.windows[ip] = w
	return true
}

// errPasskeysDisabled is the in-band answer every WebAuthn endpoint gives
// when the server booted without a usable WebAuthn config — go-webauthn
// v0.18+ requires the RP ID to be a valid domain, so an IP-literal
// public_base_url (or a malformed [auth] webauthn_rpid) disables passkeys
// at boot instead of crashing the server.
var errPasskeysDisabled = errors.New("passkeys are disabled on this server: the WebAuthn relying-party ID must be a valid domain (check public_base_url or set [auth] webauthn_rpid in config.toml)")

// passkeysEnabled reports whether WebAuthn could be initialized at boot.
func (s *Server) passkeysEnabled() bool { return s.webauthn != nil }

// writePasskeysDisabled answers a WebAuthn endpoint request with a 503 and
// the human-readable reason passkeys are off (password auth is unaffected).
func (s *Server) writePasskeysDisabled(w http.ResponseWriter) {
	log.Printf("webauthn: %v", errPasskeysDisabled)
	http.Error(w, errPasskeysDisabled.Error(), http.StatusServiceUnavailable)
}

// handleWebAuthnRegisterBegin generates a creation challenge and sends it to the client.
// GET /webauthn/register/begin
func (s *Server) handleWebAuthnRegisterBegin(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}

	if !s.passkeysEnabled() {
		s.writePasskeysDisabled(w)
		return
	}

	username := s.authenticateSession(r)
	if username == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	userID, err := s.db.GetUserID(username)
	if err != nil {
		writeErr(w, err)
		return
	}

	user := &WebAuthnUser{ID: userID, Username: username, db: s.db}

	creation, sessionData, err := s.webauthn.BeginRegistration(user)
	if err != nil {
		log.Printf("webauthn: begin registration: %v", err)
		writeErr(w, err)
		return
	}

	token, err := generateWebAuthnToken()
	if err != nil {
		log.Printf("webauthn: generate token: %v", err)
		writeErr(w, err)
		return
	}
	s.sessionStore.Set(token, *sessionData)
	s.setWebAuthnSessionCookie(w, token)

	writeJSON(w, http.StatusOK, creation.Response)
}

// handleWebAuthnRegisterFinish validates the creation response and persists the credential.
// POST /webauthn/register/finish
func (s *Server) handleWebAuthnRegisterFinish(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	if !s.passkeysEnabled() {
		s.writePasskeysDisabled(w)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, s.maxJSONBodyBytes())

	username := s.authenticateSession(r)
	if username == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	cookie, err := r.Cookie(webAuthnSessionCookie)
	if err != nil {
		http.Error(w, "session not found", http.StatusBadRequest)
		return
	}

	sessionData, ok := s.sessionStore.Get(cookie.Value)
	if !ok {
		http.Error(w, "session expired or invalid", http.StatusBadRequest)
		return
	}

	userID, err := s.db.GetUserID(username)
	if err != nil {
		writeErr(w, err)
		return
	}

	user := &WebAuthnUser{ID: userID, Username: username, db: s.db}

	credential, err := s.webauthn.FinishRegistration(user, sessionData, r)
	if err != nil {
		log.Printf("webauthn: finish registration: %v", err)
		http.Error(w, "registration failed", http.StatusBadRequest)
		return
	}

	if err := s.db.InsertWebAuthnCredential(userID, credential); err != nil {
		writeErr(w, err)
		return
	}

	writeJSON(w, http.StatusCreated, map[string]string{
		"status": "ok",
	})
}

// handleWebAuthnLoginBegin generates an assertion challenge for discoverable login.
// GET /webauthn/login/begin
func (s *Server) handleWebAuthnLoginBegin(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}

	if !s.passkeysEnabled() {
		s.writePasskeysDisabled(w)
		return
	}

	if s.webauthnBeginLim != nil && !s.webauthnBeginLim.allow(clientIPFromRequest(r)) {
		w.Header().Set("Retry-After", "60")
		http.Error(w, "too many requests", http.StatusTooManyRequests)
		return
	}

	assertion, sessionData, err := s.webauthn.BeginDiscoverableLogin()
	if err != nil {
		log.Printf("webauthn: begin discoverable login: %v", err)
		writeErr(w, err)
		return
	}

	token, err := generateWebAuthnToken()
	if err != nil {
		log.Printf("webauthn: generate token: %v", err)
		writeErr(w, err)
		return
	}
	s.sessionStore.Set(token, *sessionData)
	s.setWebAuthnSessionCookie(w, token)

	writeJSON(w, http.StatusOK, assertion.Response)
}

// handleWebAuthnLoginFinish validates the assertion and issues a session token.
// POST /webauthn/login/finish
func (s *Server) handleWebAuthnLoginFinish(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	if !s.passkeysEnabled() {
		s.writePasskeysDisabled(w)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, s.maxJSONBodyBytes())

	cookie, err := r.Cookie(webAuthnSessionCookie)
	if err != nil {
		http.Error(w, "session not found", http.StatusBadRequest)
		return
	}

	sessionData, ok := s.sessionStore.Get(cookie.Value)
	if !ok {
		http.Error(w, "session expired or invalid", http.StatusBadRequest)
		return
	}

	handler := func(rawID, userHandle []byte) (webauthn.User, error) {
		uid, err := db.UserHandleToInt64(userHandle)
		if err != nil {
			return nil, err
		}
		username, err := s.db.GetUsernameByID(uid)
		if err != nil {
			return nil, err
		}
		return &WebAuthnUser{ID: uid, Username: username, db: s.db}, nil
	}

	user, credential, err := s.webauthn.FinishPasskeyLogin(handler, sessionData, r)
	if err != nil {
		log.Printf("webauthn: finish passkey login: %v", err)
		http.Error(w, "login failed", http.StatusUnauthorized)
		return
	}

	// go-webauthn sets CloneWarning (sign-counter regression) without
	// erroring — the only signal of a cloned authenticator. Log it loudly
	// instead of silently discarding it.
	if credential.Authenticator.CloneWarning {
		log.Printf("webauthn: SECURITY WARNING: authenticator clone detected for credential %x (sign counter regressed); the passkey may be copied — consider revoking it", credential.ID)
	}

	wu, ok := user.(*WebAuthnUser)
	if !ok {
		writeErr(w, errors.New("internal: unexpected user type"))
		return
	}

	if err := s.db.UpdateWebAuthnSignCount(credential.ID, credential.Authenticator.SignCount, credential.Flags); err != nil {
		log.Printf("webauthn: update sign count: %v", err)
	}

	token, expiresAt, err := s.db.CreateSession(wu.Username)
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

func (s *Server) setWebAuthnSessionCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     webAuthnSessionCookie,
		Value:    token,
		Path:     "/webauthn/",
		HttpOnly: true,
		Secure:   s.cfg.CookieSecure,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   300,
	})
}

func extractBearerToken(r *http.Request) string {
	auth := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(auth) >= len(prefix) && auth[:len(prefix)] == prefix {
		return auth[len(prefix):]
	}
	return ""
}

func generateWebAuthnToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}
