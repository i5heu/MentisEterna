package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	_ "github.com/i5heu/MentisEterna/pkg/notetype/builtins"

	"github.com/i5heu/MentisEterna/internal/config"
	"github.com/i5heu/MentisEterna/internal/mcp"
	"github.com/i5heu/MentisEterna/pkg/notetype"
)

// covauthMCPServer returns a test server with the task plugin schema
// initialized and a valid session token.
func covauthMCPServer(t *testing.T) (*Server, string) {
	t.Helper()
	config.Reset()
	t.Cleanup(config.Reset)
	s := newTestServer(t)
	plugin, ok := notetype.Registry["task"]
	if !ok {
		t.Fatal("task plugin must be registered (builtins import)")
	}
	if err := plugin.InitSchema(s.db.DB); err != nil {
		t.Fatalf("init task schema: %v", err)
	}
	return s, createTestSession(t, s)
}

// covauthMCPPerform posts a single JSON-RPC request to /mcp.
func covauthMCPPerform(t *testing.T, s *Server, auth, method, params string) *httptest.ResponseRecorder {
	t.Helper()
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q`, method)
	if params != "" {
		body += `,"params":` + params
	}
	body += `}`
	r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	if auth != "" {
		r.Header.Set("Authorization", "Bearer "+auth)
	}
	w := httptest.NewRecorder()
	s.handleMCP(w, r)
	return w
}

type covauthMCPError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// covauthMCPToolCall invokes a tool and returns its text content, the
// isError flag, and any protocol-level error.
func covauthMCPToolCall(t *testing.T, s *Server, auth, tool, args string) (text string, isToolError bool, rpcErr *covauthMCPError) {
	t.Helper()
	w := covauthMCPPerform(t, s, auth, "tools/call", fmt.Sprintf(`{"name":%q,"arguments":%s}`, tool, args))
	if w.Code != http.StatusOK {
		t.Fatalf("tools/call %s: HTTP %d: %s", tool, w.Code, w.Body.String())
	}
	var env struct {
		Result json.RawMessage  `json:"result"`
		Error  *covauthMCPError `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("tools/call %s: decode response: %v", tool, err)
	}
	if env.Error != nil {
		return "", false, env.Error
	}
	var result struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(env.Result, &result); err != nil {
		t.Fatalf("tools/call %s: decode tool result: %v", tool, err)
	}
	if len(result.Content) == 0 {
		t.Fatalf("tools/call %s: no content block", tool)
	}
	return result.Content[0].Text, result.IsError, nil
}

// covauthAddTodo creates one task via add_todo and returns its note ID.
func covauthAddTodo(t *testing.T, s *Server, auth, args string) int64 {
	t.Helper()
	text, isErr, rpcErr := covauthMCPToolCall(t, s, auth, "add_todo", args)
	if rpcErr != nil || isErr {
		t.Fatalf("add_todo %s failed: rpc=%+v isErr=%v text=%s", args, rpcErr, isErr, text)
	}
	var parsed struct {
		Task struct {
			NoteID int64 `json:"note_id"`
		} `json:"task"`
	}
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		t.Fatalf("decode add_todo result %q: %v", text, err)
	}
	return parsed.Task.NoteID
}

func TestCovauthMCPHandleMCPBodyTooLarge(t *testing.T) {
	s, token := covauthMCPServer(t)
	s.cfg.MaxJSONBodyBytes = 16

	body := `{"jsonrpc":"2.0","id":1,"method":"ping","params":{}}` // > 16 bytes
	r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	s.handleMCP(w, r)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized /mcp body: expected 413, got %d: %s", w.Code, w.Body.String())
	}
}

func TestCovauthMCPAuthorizedDirect(t *testing.T) {
	t.Setenv("MCP_TOKEN", "covauth-static-token")
	s, sessionToken := covauthMCPServer(t)

	// Static token via bearer.
	r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	r.Header.Set("Authorization", "Bearer covauth-static-token")
	if !s.mcpAuthorized(r) {
		t.Fatal("static MCP token must authorize")
	}

	// Wrong static token, no session -> refused.
	r = httptest.NewRequest(http.MethodPost, "/mcp", nil)
	r.Header.Set("Authorization", "Bearer wrong")
	if s.mcpAuthorized(r) {
		t.Fatal("wrong token must not authorize")
	}

	// Session token via bearer still works alongside a static token.
	r = httptest.NewRequest(http.MethodPost, "/mcp", nil)
	r.Header.Set("Authorization", "Bearer "+sessionToken)
	if !s.mcpAuthorized(r) {
		t.Fatal("session token must authorize")
	}

	// Session token via cookie.
	r = httptest.NewRequest(http.MethodPost, "/mcp", nil)
	r.AddCookie(&http.Cookie{Name: authCookieName, Value: sessionToken})
	if !s.mcpAuthorized(r) {
		t.Fatal("session cookie must authorize")
	}

	// Nothing at all.
	r = httptest.NewRequest(http.MethodPost, "/mcp", nil)
	if s.mcpAuthorized(r) {
		t.Fatal("anonymous request must not authorize")
	}
}

func TestCovauthMCPParseArgs(t *testing.T) {
	var dst struct {
		A int `json:"a"`
	}
	if err := mcpParseArgs(json.RawMessage(`{"a":3}`), &dst); err != nil {
		t.Fatalf("valid args: %v", err)
	}
	if dst.A != 3 {
		t.Fatalf("dst = %+v", dst)
	}

	err := mcpParseArgs(json.RawMessage(`{bad json`), &dst)
	var invalid *mcp.InvalidParamsError
	if !errors.As(err, &invalid) {
		t.Fatalf("invalid JSON must map to *mcp.InvalidParamsError, got %T (%v)", err, err)
	}
}

func TestCovauthMCPListTodosLimitAndStatusFilters(t *testing.T) {
	s, token := covauthMCPServer(t)
	covauthAddTodo(t, s, token, `{"title":"Task A"}`)
	covauthAddTodo(t, s, token, `{"title":"Task B"}`)

	// Limit above the cap is a protocol error.
	_, _, rpcErr := covauthMCPToolCall(t, s, token, "list_todos", `{"limit":201}`)
	if rpcErr == nil || rpcErr.Code != -32602 {
		t.Fatalf("limit 201: rpc=%+v, want -32602", rpcErr)
	}

	// Limit is honored.
	text, isErr, rpcErr := covauthMCPToolCall(t, s, token, "list_todos", `{"limit":1}`)
	if rpcErr != nil || isErr {
		t.Fatalf("limit 1: rpc=%+v isErr=%v text=%s", rpcErr, isErr, text)
	}
	var list struct {
		Count int `json:"count"`
	}
	if err := json.Unmarshal([]byte(text), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if list.Count != 1 {
		t.Fatalf("limit 1: count = %d, want 1", list.Count)
	}

	// A negative limit falls back to the default (no error).
	text, isErr, rpcErr = covauthMCPToolCall(t, s, token, "list_todos", `{"limit":-5}`)
	if rpcErr != nil || isErr {
		t.Fatalf("negative limit: rpc=%+v isErr=%v", rpcErr, isErr)
	}
	if err := json.Unmarshal([]byte(text), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if list.Count != 2 {
		t.Fatalf("negative limit must use the default: count = %d, want 2", list.Count)
	}

	// Status filters: everything is "todo" right now.
	for _, status := range []string{"todo", "open"} {
		text, _, _ = covauthMCPToolCall(t, s, token, "list_todos", fmt.Sprintf(`{"status":%q}`, status))
		if err := json.Unmarshal([]byte(text), &list); err != nil {
			t.Fatalf("decode list: %v", err)
		}
		if list.Count != 2 {
			t.Fatalf("status %q: count = %d, want 2", status, list.Count)
		}
	}
	for _, status := range []string{"in_progress", "done"} {
		text, _, _ = covauthMCPToolCall(t, s, token, "list_todos", fmt.Sprintf(`{"status":%q}`, status))
		if err := json.Unmarshal([]byte(text), &list); err != nil {
			t.Fatalf("decode list: %v", err)
		}
		if list.Count != 0 {
			t.Fatalf("status %q: count = %d, want 0", status, list.Count)
		}
	}

	// Malformed arguments JSON is a protocol error.
	_, _, rpcErr = covauthMCPToolCall(t, s, token, "list_todos", `{"limit":"not-a-number"}`)
	if rpcErr == nil || rpcErr.Code != -32602 {
		t.Fatalf("type-mismatched args: rpc=%+v, want -32602", rpcErr)
	}
}

func TestCovauthMCPGetTodoEdgeCases(t *testing.T) {
	s, token := covauthMCPServer(t)

	// Missing / non-positive note_id.
	for _, args := range []string{`{}`, `{"note_id":0}`, `{"note_id":-3}`} {
		_, _, rpcErr := covauthMCPToolCall(t, s, token, "get_todo", args)
		if rpcErr == nil || rpcErr.Code != -32602 {
			t.Fatalf("get_todo %s: rpc=%+v, want -32602", args, rpcErr)
		}
	}

	// Type-mismatched arguments.
	_, _, rpcErr := covauthMCPToolCall(t, s, token, "get_todo", `{"note_id":"not-a-number"}`)
	if rpcErr == nil || rpcErr.Code != -32602 {
		t.Fatalf("get_todo type-mismatched args: rpc=%+v, want -32602", rpcErr)
	}

	// A non-task note is "not found" through the task-filtered select.
	res, err := s.db.Exec(`INSERT INTO notes (title, type) VALUES ('Plain', 'standard')`)
	if err != nil {
		t.Fatalf("insert standard note: %v", err)
	}
	standardID, _ := res.LastInsertId()
	_, _, rpcErr = covauthMCPToolCall(t, s, token, "get_todo", fmt.Sprintf(`{"note_id":%d}`, standardID))
	if rpcErr == nil || rpcErr.Code != -32602 || !strings.Contains(rpcErr.Message, "not found") {
		t.Fatalf("get_todo standard note: rpc=%+v, want -32602 not-found", rpcErr)
	}

	// Tags round-trip through add_todo -> get_todo.
	noteID := covauthAddTodo(t, s, token, `{"title":"Tagged","tags":["alpha","beta"]}`)
	text, isErr, rpcErr := covauthMCPToolCall(t, s, token, "get_todo", fmt.Sprintf(`{"note_id":%d}`, noteID))
	if rpcErr != nil || isErr {
		t.Fatalf("get_todo tagged: rpc=%+v isErr=%v text=%s", rpcErr, isErr, text)
	}
	var detail struct {
		Tags []string `json:"tags"`
	}
	if err := json.Unmarshal([]byte(text), &detail); err != nil {
		t.Fatalf("decode get_todo: %v", err)
	}
	if len(detail.Tags) != 2 || detail.Tags[0] != "alpha" || detail.Tags[1] != "beta" {
		t.Fatalf("tags = %v, want [alpha beta]", detail.Tags)
	}
}

func TestCovauthMCPNotePrivateDirect(t *testing.T) {
	s, _ := covauthMCPServer(t)

	// Missing note counts as not private (the load produces not-found).
	private, err := s.mcpNotePrivate(424242)
	if err != nil || private {
		t.Fatalf("missing note: private=%v err=%v", private, err)
	}

	res, err := s.db.Exec(`INSERT INTO notes (title, type, high_private) VALUES ('Pub', 'task', 0)`)
	if err != nil {
		t.Fatalf("insert public note: %v", err)
	}
	pubID, _ := res.LastInsertId()
	private, err = s.mcpNotePrivate(pubID)
	if err != nil || private {
		t.Fatalf("public note: private=%v err=%v", private, err)
	}

	res, err = s.db.Exec(`INSERT INTO notes (title, type, high_private) VALUES ('Priv', 'task', 1)`)
	if err != nil {
		t.Fatalf("insert private note: %v", err)
	}
	privID, _ := res.LastInsertId()
	private, err = s.mcpNotePrivate(privID)
	if err != nil || !private {
		t.Fatalf("private note: private=%v err=%v", private, err)
	}
}

func TestCovauthMCPAddTodoEdgeCases(t *testing.T) {
	s, token := covauthMCPServer(t)

	// Subtasks with blank labels are skipped; descriptions are trimmed.
	noteID := covauthAddTodo(t, s, token, `{"title":"T","subtasks":[{"label":"  "},{"label":"  Real step  ","description":"  desc  "}]}`)
	text, isErr, rpcErr := covauthMCPToolCall(t, s, token, "get_todo", fmt.Sprintf(`{"note_id":%d}`, noteID))
	if rpcErr != nil || isErr {
		t.Fatalf("get_todo: rpc=%+v isErr=%v", rpcErr, isErr)
	}
	var detail struct {
		Subtasks []struct {
			Label       string `json:"label"`
			Description string `json:"description"`
		} `json:"subtasks"`
	}
	if err := json.Unmarshal([]byte(text), &detail); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(detail.Subtasks) != 1 || detail.Subtasks[0].Label != "Real step" || detail.Subtasks[0].Description != "desc" {
		t.Fatalf("subtasks = %+v, want one trimmed step", detail.Subtasks)
	}

	// Boundary priorities/difficulties are accepted.
	covauthAddTodo(t, s, token, `{"title":"Min","priority":0,"difficulty":0}`)
	covauthAddTodo(t, s, token, `{"title":"Max","priority":10,"difficulty":10}`)

	// Just past the boundaries are rejected.
	for _, args := range []string{
		`{"title":"T","priority":-1}`,
		`{"title":"T","difficulty":-1}`,
		`{"title":"T","priority":11}`,
		`{"title":"T","difficulty":11}`,
	} {
		_, _, rpcErr := covauthMCPToolCall(t, s, token, "add_todo", args)
		if rpcErr == nil || rpcErr.Code != -32602 {
			t.Fatalf("add_todo %s: rpc=%+v, want -32602", args, rpcErr)
		}
	}

	// Type-mismatched arguments JSON (valid envelope, bad arg types).
	_, _, rpcErr = covauthMCPToolCall(t, s, token, "add_todo", `{"title":123}`)
	if rpcErr == nil || rpcErr.Code != -32602 {
		t.Fatalf("add_todo type-mismatched args: rpc=%+v, want -32602", rpcErr)
	}

	// A title of only whitespace is rejected after trimming.
	_, _, rpcErr = covauthMCPToolCall(t, s, token, "add_todo", `{"title":"   "}`)
	if rpcErr == nil || rpcErr.Code != -32602 {
		t.Fatalf("blank title: rpc=%+v, want -32602", rpcErr)
	}
}

func TestCovauthMCPSetTodoStatusEdgeCases(t *testing.T) {
	s, token := covauthMCPServer(t)

	for _, args := range []string{`{}`, `{"note_id":0,"status":"done"}`, `{"note_id":-1,"status":"done"}`} {
		_, _, rpcErr := covauthMCPToolCall(t, s, token, "set_todo_status", args)
		if rpcErr == nil || rpcErr.Code != -32602 {
			t.Fatalf("set_todo_status %s: rpc=%+v, want -32602", args, rpcErr)
		}
	}

	// Type-mismatched arguments.
	_, _, rpcErr := covauthMCPToolCall(t, s, token, "set_todo_status", `{"note_id":"x","status":"done"}`)
	if rpcErr == nil || rpcErr.Code != -32602 {
		t.Fatalf("set_todo_status type-mismatched args: rpc=%+v, want -32602", rpcErr)
	}

	// Missing status is rejected by the enum switch.
	noteID := covauthAddTodo(t, s, token, `{"title":"T"}`)
	_, _, rpcErr = covauthMCPToolCall(t, s, token, "set_todo_status", fmt.Sprintf(`{"note_id":%d}`, noteID))
	if rpcErr == nil || rpcErr.Code != -32602 {
		t.Fatalf("set_todo_status missing status: rpc=%+v, want -32602", rpcErr)
	}
}

func TestCovauthMCPToggleSubtaskEdgeCases(t *testing.T) {
	s, token := covauthMCPServer(t)

	for _, args := range []string{`{}`, `{"subtask_id":0,"checked":true}`, `{"subtask_id":-2,"checked":true}`} {
		_, _, rpcErr := covauthMCPToolCall(t, s, token, "toggle_subtask", args)
		if rpcErr == nil || rpcErr.Code != -32602 {
			t.Fatalf("toggle_subtask %s: rpc=%+v, want -32602", args, rpcErr)
		}
	}

	// Type-mismatched arguments.
	_, _, rpcErr := covauthMCPToolCall(t, s, token, "toggle_subtask", `{"subtask_id":"x","checked":true}`)
	if rpcErr == nil || rpcErr.Code != -32602 {
		t.Fatalf("toggle_subtask type-mismatched args: rpc=%+v, want -32602", rpcErr)
	}
}

func TestCovauthMCPTaskActionWrongTypeAndMissing(t *testing.T) {
	s, _ := covauthMCPServer(t)

	// Nonexistent note.
	_, err := s.mcpTaskAction(context.Background(), 987654, "set_status", json.RawMessage(`{"status":"done"}`))
	var invalid *mcp.InvalidParamsError
	if !errors.As(err, &invalid) || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing note: err = %T %v", err, err)
	}

	// A note of the wrong type is refused before any plugin dispatch — with
	// the SAME error as a missing note (L-7: no type/existence oracle).
	res, err := s.db.Exec(`INSERT INTO notes (title, type) VALUES ('Plain', 'standard')`)
	if err != nil {
		t.Fatalf("insert standard note: %v", err)
	}
	standardID, _ := res.LastInsertId()
	_, err = s.mcpTaskAction(context.Background(), standardID, "set_status", json.RawMessage(`{"status":"done"}`))
	if !errors.As(err, &invalid) || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("wrong-type note: err = %T %v, want uniform not-found", err, err)
	}
	if strings.Contains(err.Error(), "not task") || strings.Contains(err.Error(), "standard") {
		t.Fatalf("wrong-type note: error discloses the type: %v", err)
	}
}

func TestCovauthMCPAttachSubtasksEmpty(t *testing.T) {
	s, token := covauthMCPServer(t)
	noteID := covauthAddTodo(t, s, token, `{"title":"No checklist"}`)

	todo, err := s.mcpLoadTodo(noteID)
	if err != nil {
		t.Fatalf("mcpLoadTodo: %v", err)
	}
	if err := s.mcpAttachSubtasks(&todo); err != nil {
		t.Fatalf("mcpAttachSubtasks: %v", err)
	}
	if todo.SubtasksTotal != 0 || todo.SubtasksDone != 0 || len(todo.Subtasks) != 0 {
		t.Fatalf("empty checklist: %+v", todo)
	}
}
