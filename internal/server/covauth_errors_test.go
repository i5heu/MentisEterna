package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/config"
	"github.com/i5heu/MentisEterna/internal/mcp"
)

// covauthErrReader fails every Read with a non-MaxBytesError error.
type covauthErrReader struct{}

func (covauthErrReader) Read([]byte) (int, error) { return 0, errors.New("covauth: read boom") }

func TestCovauthMCPHandleMCPBodyReadError(t *testing.T) {
	s, token := covauthMCPServer(t)

	// A body whose Read fails with a generic error (not a size overflow)
	// must be answered with 400, not 413.
	r := httptest.NewRequest(http.MethodPost, "/mcp", covauthErrReader{})
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	s.handleMCP(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("read-error body: expected 400, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "invalid request body") {
		t.Fatalf("body = %q", w.Body.String())
	}
}

func TestCovauthMCPToolDBErrorPaths(t *testing.T) {
	s, token := covauthMCPServer(t)
	noteID := covauthAddTodo(t, s, token, `{"title":"T","subtasks":[{"label":"step"}]}`)
	if err := s.db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}

	// mcpListTodos: the query itself fails.
	if _, err := s.mcpListTodos(context.Background(), json.RawMessage(`{}`)); err == nil {
		t.Fatal("mcpListTodos on a closed DB must fail")
	}

	// mcpGetTodo: the privacy pre-check query fails.
	if _, err := s.mcpGetTodo(context.Background(), json.RawMessage(`{"note_id":1}`)); err == nil {
		t.Fatal("mcpGetTodo on a closed DB must fail")
	}

	// mcpLoadTodo: the load query fails with a non-NoRows error.
	if _, err := s.mcpLoadTodo(noteID); err == nil {
		t.Fatal("mcpLoadTodo on a closed DB must fail")
	}

	// mcpToggleSubtask: the subtask lookup fails.
	if _, err := s.mcpToggleSubtask(context.Background(), json.RawMessage(`{"subtask_id":1,"checked":true}`)); err == nil {
		t.Fatal("mcpToggleSubtask on a closed DB must fail")
	}

	// mcpTaskAction: the note-type lookup fails.
	_, err := s.mcpTaskAction(context.Background(), noteID, "set_status", json.RawMessage(`{"status":"done"}`))
	if err == nil {
		t.Fatal("mcpTaskAction on a closed DB must fail")
	}
	var invalid *mcp.InvalidParamsError
	var pub *mcp.PublicError
	if errors.As(err, &invalid) || errors.As(err, &pub) {
		t.Fatalf("DB errors must stay internal, got %T (%v)", err, err)
	}
}

// TestCovauthMCPTaskActionInternalError stays internal: a plugin failure
// that is NOT a deliberate BadRequestError must not reach the caller as a
// caller-safe message.
func TestCovauthMCPTaskActionInternalError(t *testing.T) {
	s, token := covauthMCPServer(t)
	noteID := covauthAddTodo(t, s, token, `{"title":"T"}`)

	// Break the plugin's storage in this test's own throwaway DB: the
	// set_status action now fails with a wrapped SQL error.
	if _, err := s.db.Exec(`DROP TABLE ct_task_config`); err != nil {
		t.Fatalf("drop table: %v", err)
	}

	_, err := s.mcpTaskAction(context.Background(), noteID, "set_status", json.RawMessage(`{"status":"done"}`))
	if err == nil {
		t.Fatal("expected the action to fail")
	}
	var pub *mcp.PublicError
	var invalid *mcp.InvalidParamsError
	if errors.As(err, &pub) || errors.As(err, &invalid) {
		t.Fatalf("internal plugin errors must not be mapped to caller-safe errors, got %T (%v)", err, err)
	}
}

func TestCovauthHandleLoginDBError(t *testing.T) {
	s := newTestServer(t)
	if err := s.db.SetAdminPassword("pass123"); err != nil {
		t.Fatalf("set password: %v", err)
	}
	if err := s.db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}

	// CheckPassword fails on the closed DB -> 500 via writeErr.
	r := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(`{"username":"admin","password":"pass123"}`))
	w := httptest.NewRecorder()
	s.handleLogin(w, r)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("login on closed DB: expected 500, got %d", w.Code)
	}
}

func TestCovauthLoadServerConfigEmptyHostnameRPIDFallback(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	// A base URL with an empty hostname derives an empty RP ID, which falls
	// back to "localhost". (https keeps the non-localhost http fatal away.)
	config.Get().Server.PublicBaseURL = "https://:8080"

	cfg := mustServerConfig(t, ":0")
	if cfg.WebAuthnRPID != "localhost" {
		t.Fatalf("WebAuthnRPID = %q, want localhost fallback", cfg.WebAuthnRPID)
	}
}

// TestCovauthHandleLoginCreateSessionFailure covers the post-authentication
// session-creation error path: the password check succeeds but the session
// insert fails (simulated with a SQLite trigger on the test's own DB).
func TestCovauthHandleLoginCreateSessionFailure(t *testing.T) {
	s := newTestServer(t)
	if err := s.db.SetAdminPassword("pass123"); err != nil {
		t.Fatalf("set password: %v", err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER covauth_fail_session BEFORE INSERT ON sessions
		BEGIN SELECT RAISE(ABORT, 'covauth: session insert refused'); END`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	r := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(`{"username":"admin","password":"pass123"}`))
	w := httptest.NewRecorder()
	s.handleLogin(w, r)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("login with failing session insert: expected 500, got %d: %s", w.Code, w.Body.String())
	}
}

// TestCovauthHandleLogoutDBError covers logout's writeErr branch: the
// session delete fails with a non-NotFound error (closed DB).
func TestCovauthHandleLogoutDBError(t *testing.T) {
	s := newTestServer(t)
	token := createTestSession(t, s)
	if err := s.db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}

	r := httptest.NewRequest(http.MethodPost, "/logout", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	s.handleLogout(w, r)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("logout on closed DB: expected 500, got %d", w.Code)
	}
}

// TestCovauthMCPAddTodoCreateFailure covers mcpAddTodo's createNoteCore
// error propagation: with the DB gone, note creation fails and the error
// stays internal (not mapped to a caller-safe InvalidParams).
func TestCovauthMCPAddTodoCreateFailure(t *testing.T) {
	s, _ := covauthMCPServer(t)
	if err := s.db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	_, err := s.mcpAddTodo(context.Background(), json.RawMessage(`{"title":"T"}`))
	if err == nil {
		t.Fatal("mcpAddTodo on a closed DB must fail")
	}
	var invalid *mcp.InvalidParamsError
	if errors.As(err, &invalid) {
		t.Fatalf("a DB failure must not map to InvalidParams, got %v", err)
	}
}

// TestCovauthMCPLoadTodoTagsError covers mcpLoadTodo's tag-load error
// branch: the note loads but the tags query fails (dropped table in this
// test's own throwaway DB).
func TestCovauthMCPLoadTodoTagsError(t *testing.T) {
	s, token := covauthMCPServer(t)
	noteID := covauthAddTodo(t, s, token, `{"title":"T","tags":["a"]}`)
	if _, err := s.db.Exec(`DROP TABLE tags_refs`); err != nil {
		t.Fatalf("drop table: %v", err)
	}
	if _, err := s.mcpLoadTodo(noteID); err == nil {
		t.Fatal("mcpLoadTodo must fail when the tags query fails")
	}
}

// TestCovauthNewMCPTunnelResolveError covers newMCPTunnel's token-resolution
// failure branch: proxy_url configured but the secrets table unreadable.
func TestCovauthNewMCPTunnelResolveError(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().MCP.ProxyURL = "wss://relay.example.com/tunnel"
	s := newTestServer(t)
	if err := s.db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	if tunnel := newMCPTunnel(s); tunnel != nil {
		t.Fatal("newMCPTunnel must return nil when the tunnel token cannot be resolved")
	}
}
