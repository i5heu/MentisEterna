package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// mcpCapsFixture builds an MCP server with one task whose fields far exceed
// the response caps — written directly to the DB so the read-side caps are
// exercised independently of the add_todo input caps.
func mcpCapsFixture(t *testing.T) (*Server, string, int64) {
	t.Helper()
	s, token := newMCPTestServer(t)
	res, err := s.db.Exec(`INSERT INTO notes (title, type) VALUES (?, 'task')`, strings.Repeat("T", 1000))
	if err != nil {
		t.Fatalf("insert note: %v", err)
	}
	id, _ := res.LastInsertId()
	if _, err := s.db.Exec(`INSERT INTO updates (note_id, body) VALUES (?, ?)`, id, strings.Repeat("B", 30000)); err != nil {
		t.Fatalf("insert body: %v", err)
	}
	if _, err := s.db.Exec(`INSERT INTO ct_task_config (note_id, description) VALUES (?, ?)`, id, strings.Repeat("D", 5000)); err != nil {
		t.Fatalf("insert config: %v", err)
	}
	if _, err := s.db.Exec(`INSERT INTO ct_task_subtasks (note_id, label, checked, description) VALUES (?, ?, 0, ?)`,
		id, strings.Repeat("L", 1000), strings.Repeat("S", 5000)); err != nil {
		t.Fatalf("insert subtask: %v", err)
	}
	return s, token, id
}

// M-4: list_todos responses must cap every free-text field.
func TestMCPListTodosCapsFields(t *testing.T) {
	s, token, id := mcpCapsFixture(t)
	text, isErr, rpcErr := mcpToolCall(t, s, token, "list_todos", `{"status":"all"}`)
	if rpcErr != nil || isErr {
		t.Fatalf("list_todos: rpc=%+v isErr=%v", rpcErr, isErr)
	}
	var parsed struct {
		Todos []struct {
			NoteID      int64  `json:"note_id"`
			Title       string `json:"title"`
			Description string `json:"description"`
		} `json:"todos"`
	}
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		t.Fatalf("decode list_todos %q: %v", text, err)
	}
	for _, todo := range parsed.Todos {
		if todo.NoteID != id {
			continue
		}
		if n := utf8.RuneCountInString(todo.Title); n > mcpMaxTitleRunes {
			t.Errorf("title runes = %d, want <= %d", n, mcpMaxTitleRunes)
		}
		if n := utf8.RuneCountInString(todo.Description); n > mcpMaxDescriptionRunes {
			t.Errorf("description runes = %d, want <= %d", n, mcpMaxDescriptionRunes)
		}
		return
	}
	t.Fatal("fixture task missing from list_todos")
}

// M-4: get_todo caps the body and subtask fields.
func TestMCPGetTodoCapsFields(t *testing.T) {
	s, token, id := mcpCapsFixture(t)
	text, isErr, rpcErr := mcpToolCall(t, s, token, "get_todo", fmt.Sprintf(`{"note_id":%d}`, id))
	if rpcErr != nil || isErr {
		t.Fatalf("get_todo: rpc=%+v isErr=%v", rpcErr, isErr)
	}
	var parsed struct {
		Body     string `json:"body"`
		Subtasks []struct {
			Label       string `json:"label"`
			Description string `json:"description"`
		} `json:"subtasks"`
	}
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		t.Fatalf("decode get_todo: %v", err)
	}
	if n := utf8.RuneCountInString(parsed.Body); n > mcpMaxBodyRunes {
		t.Errorf("body runes = %d, want <= %d", n, mcpMaxBodyRunes)
	}
	if len(parsed.Subtasks) != 1 {
		t.Fatalf("subtasks = %d, want 1", len(parsed.Subtasks))
	}
	if n := utf8.RuneCountInString(parsed.Subtasks[0].Label); n > mcpMaxSubtaskLabelRunes {
		t.Errorf("subtask label runes = %d, want <= %d", n, mcpMaxSubtaskLabelRunes)
	}
	if n := utf8.RuneCountInString(parsed.Subtasks[0].Description); n > mcpMaxSubtaskDescRunes {
		t.Errorf("subtask description runes = %d, want <= %d", n, mcpMaxSubtaskDescRunes)
	}
}

// M-4/M-24: add_todo refuses oversized inputs instead of persisting them.
func TestMCPAddTodoInputCaps(t *testing.T) {
	s, token := newMCPTestServer(t)

	manyTags := make([]string, mcpMaxInputTags+1)
	for i := range manyTags {
		manyTags[i] = "t"
	}
	manyTagsJSON, _ := json.Marshal(manyTags)
	manySubtasks := make([]map[string]string, mcpMaxInputSubtasks+1)
	for i := range manySubtasks {
		manySubtasks[i] = map[string]string{"label": "s"}
	}
	manySubtasksJSON, _ := json.Marshal(manySubtasks)

	cases := []struct {
		name string
		args string
		want string
	}{
		{"long title", fmt.Sprintf(`{"title":%q}`, strings.Repeat("T", mcpMaxTitleRunes+1)), "title must be at most"},
		{"long description", fmt.Sprintf(`{"title":"t","description":%q}`, strings.Repeat("D", mcpMaxDescriptionRunes+1)), "description must be at most"},
		{"long body", fmt.Sprintf(`{"title":"t","body":%q}`, strings.Repeat("B", mcpMaxBodyRunes+1)), "body must be at most"},
		{"too many tags", fmt.Sprintf(`{"title":"t","tags":%s}`, manyTagsJSON), "at most 50 tags"},
		{"too many subtasks", fmt.Sprintf(`{"title":"t","subtasks":%s}`, manySubtasksJSON), "at most 100 subtasks"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, rpcErr := mcpToolCall(t, s, token, "add_todo", tc.args)
			if rpcErr == nil || rpcErr.Code != -32602 || !strings.Contains(rpcErr.Message, tc.want) {
				t.Fatalf("rpc=%+v, want -32602 containing %q", rpcErr, tc.want)
			}
		})
	}

	// A well-formed request still succeeds.
	if id := helperAddTodo(t, s, token); id == 0 {
		t.Fatal("add_todo rejected a well-formed request")
	}
}
