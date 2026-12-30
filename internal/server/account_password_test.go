package server

// Regression tests for the password rotation endpoint (there 3.15 residual,
// fix 16): POST /account/password verifies the current password, enforces the
// minimum length, rehashes, and invalidates all other sessions.

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/db"
)

func newPasswordRotationServer(t *testing.T) (*Server, string, string) {
	t.Helper()
	s := newTestServer(t)
	if err := s.db.SetAdminPassword("old-password-123"); err != nil {
		t.Fatalf("set admin password: %v", err)
	}
	current, _, err := s.db.CreateSession("admin")
	if err != nil {
		t.Fatalf("create current session: %v", err)
	}
	other, _, err := s.db.CreateSession("admin")
	if err != nil {
		t.Fatalf("create other session: %v", err)
	}
	return s, current, other
}

func rotateRequest(s *Server, method, body, bearer string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/account/password", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	w := httptest.NewRecorder()
	s.handler().ServeHTTP(w, r)
	return w
}

func TestPasswordRotationWrongCurrentPasswordRefused(t *testing.T) {
	s, current, other := newPasswordRotationServer(t)

	w := rotateRequest(s, http.MethodPost, `{"current_password":"wrong","new_password":"new-password-456"}`, current)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("wrong current password: status = %d, want 401 (body %q)", w.Code, w.Body.String())
	}
	// Nothing changed: old password still valid, both sessions alive.
	if ok, _ := s.db.CheckPassword("admin", "old-password-123"); !ok {
		t.Fatal("old password no longer valid after refused rotation")
	}
	if _, err := s.db.ValidateSession(other); err != nil {
		t.Fatalf("other session invalidated by refused rotation: %v", err)
	}
}

func TestPasswordRotationEnforcesMinimumLength(t *testing.T) {
	s, current, _ := newPasswordRotationServer(t)
	w := rotateRequest(s, http.MethodPost, `{"current_password":"old-password-123","new_password":"short"}`, current)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("short new password: status = %d, want 400", w.Code)
	}
	if ok, _ := s.db.CheckPassword("admin", "old-password-123"); !ok {
		t.Fatal("password changed despite too-short new password")
	}
}

func TestPasswordRotationRequiresFields(t *testing.T) {
	s, current, _ := newPasswordRotationServer(t)
	for _, body := range []string{`{}`, `{"current_password":"old-password-123"}`, `{"new_password":"new-password-456"}`} {
		if w := rotateRequest(s, http.MethodPost, body, current); w.Code != http.StatusBadRequest {
			t.Fatalf("body %s: status = %d, want 400", body, w.Code)
		}
	}
}

func TestPasswordRotationSucceedsAndInvalidatesOtherSessions(t *testing.T) {
	s, current, other := newPasswordRotationServer(t)

	w := rotateRequest(s, http.MethodPost, `{"current_password":"old-password-123","new_password":"new-password-456"}`, current)
	if w.Code != http.StatusOK {
		t.Fatalf("rotation: status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}

	// Old password fails, new password verifies (rehashed with current params).
	if ok, err := s.db.CheckPassword("admin", "old-password-123"); err != nil || ok {
		t.Fatalf("old password still verifies: ok=%v err=%v", ok, err)
	}
	if ok, err := s.db.CheckPassword("admin", "new-password-456"); err != nil || !ok {
		t.Fatalf("new password does not verify: ok=%v err=%v", ok, err)
	}
	// The other session is gone; the current one survives.
	if _, err := s.db.ValidateSession(other); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("other session still valid: err = %v, want ErrNotFound", err)
	}
	if username, err := s.db.ValidateSession(current); err != nil || username != "admin" {
		t.Fatalf("current session invalidated: username=%q err=%v", username, err)
	}
	// The new password works for login.
	if ok, _ := s.db.CheckPassword("admin", "new-password-456"); !ok {
		t.Fatal("login with the new password would fail")
	}
}

func TestPasswordRotationRequiresSession(t *testing.T) {
	s, _, _ := newPasswordRotationServer(t)
	w := rotateRequest(s, http.MethodPost, `{"current_password":"old-password-123","new_password":"new-password-456"}`, "")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("no session: status = %d, want 401", w.Code)
	}
}

func TestPasswordRotationMethodEnforced(t *testing.T) {
	s, current, _ := newPasswordRotationServer(t)
	if w := rotateRequest(s, http.MethodGet, "", current); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: status = %d, want 405", w.Code)
	}
}

func TestPasswordRotationOriginCheckedForCookieAuth(t *testing.T) {
	s, current, _ := newPasswordRotationServer(t)
	s.cfg.TrustedOrigins = map[string]struct{}{normalizeOrigin("http://localhost:8080"): {}}

	do := func(origin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/account/password",
			strings.NewReader(`{"current_password":"old-password-123","new_password":"new-password-456"}`))
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: authCookieName, Value: current})
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		s.handler().ServeHTTP(w, r)
		return w
	}

	if w := do("https://evil.example"); w.Code != http.StatusForbidden {
		t.Fatalf("cookie mutation with evil origin: status = %d, want 403", w.Code)
	}
	// Trusted origin: the rotation succeeds (fresh server state per sub-test
	// is unnecessary — the evil-origin attempt changed nothing).
	if w := do("http://localhost:8080"); w.Code != http.StatusOK {
		t.Fatalf("cookie mutation with trusted origin: status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
}
