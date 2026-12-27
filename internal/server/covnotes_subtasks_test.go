package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/internal/llm"
	"github.com/i5heu/MentisEterna/pkg/notetype"
)

// Tests for subtasks.go: the generate_subtasks job task and the
// generate-and-persist core. Existing subtasks_test.go covers the happy
// path; these pin the guards, the append cap, and intra-suggestion dedupe.

// covnotesTaskSchemaServer builds a server whose DB has the task plugin
// schema and whose subtask generator is the shared stub.
func covnotesTaskSchemaServer(t *testing.T, gen *stubSubTaskGenerator) *Server {
	t.Helper()
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	s := New(d, ":0", nil, gen, nil, gen, nil, nil)
	if err := notetype.Registry["task"].InitSchema(d.DB); err != nil {
		t.Fatalf("init task schema: %v", err)
	}
	return s
}

// covnotesMakeTaskNote creates a note of type "task" directly in SQL.
func covnotesMakeTaskNote(t *testing.T, s *Server, title, body string) int64 {
	t.Helper()
	res, err := s.db.Exec(`INSERT INTO notes (title, type) VALUES (?, 'task')`, title)
	if err != nil {
		t.Fatalf("insert task note: %v", err)
	}
	id, _ := res.LastInsertId()
	if _, err := s.db.Exec(`INSERT INTO updates (note_id, body) VALUES (?, ?)`, id, body); err != nil {
		t.Fatalf("insert body: %v", err)
	}
	return id
}

func TestCovnotesGenerateSubTasksTaskGuards(t *testing.T) {
	// Why: the job task validates its payload before touching the LLM;
	// each guard must produce an error the job system can record.
	gen := &stubSubTaskGenerator{title: "T"}

	// No generator configured → error.
	sNoGen := newTestServer(t)
	if _, err := sNoGen.generateSubTasksTask(context.Background(), &jobs.RunContext{DB: sNoGen.db.DB, Payload: []byte(`{"note_id":1}`)}); err == nil {
		t.Fatal("no subtask generator must error")
	}

	s := covnotesTaskSchemaServer(t, gen)
	cases := map[string]struct {
		payload string
		wantErr string
	}{
		"invalid JSON":     {`{bad`, "invalid payload"},
		"missing note_id":  {`{}`, "missing note_id"},
		"zero note_id":     {`{"note_id":0}`, "missing note_id"},
		"negative note_id": {`{"note_id":-4}`, "missing note_id"},
	}
	for name, tc := range cases {
		// Why: each row pins one payload-validation branch.
		t.Run(name, func(t *testing.T) {
			_, err := s.generateSubTasksTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(tc.payload)})
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.wantErr)
			}
		})
	}

	// Generator failure propagates as a task error.
	noteID := covnotesMakeTaskNote(t, s, "Task", "body")
	gen.err = errors.New("planner down")
	if _, err := s.generateSubTasksTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(fmt.Sprintf(`{"note_id":%d}`, noteID))}); err == nil || !strings.Contains(err.Error(), "planner down") {
		t.Fatalf("generator error = %v, want wrapped cause", err)
	}
}

func TestCovnotesGenerateAndPersistSubTasksEdges(t *testing.T) {
	// Why: the persist core enforces the append-only contract: duplicates
	// (existing or intra-suggestion) are skipped, blank labels dropped,
	// and at most 20 rows are added per run.
	gen := &stubSubTaskGenerator{title: "T"}
	s := covnotesTaskSchemaServer(t, gen)
	noteID := covnotesMakeTaskNote(t, s, "Task", "body context")

	// Missing note → sql.ErrNoRows (the task maps it to a skip message).
	_, err := s.generateAndPersistSubTasks(context.Background(), s.db.DB, 999999)
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing note error = %v, want sql.ErrNoRows", err)
	}

	// The generator receives MaxSubtasks=10 and the existing labels
	// normalized (lowercase, trimmed).
	if _, err := s.db.Exec(`INSERT INTO ct_task_subtasks (note_id, label, checked, description) VALUES (?, '  Existing One  ', 0, '')`, noteID); err != nil {
		t.Fatalf("seed subtask: %v", err)
	}
	gen.suggestion = llm.SubTaskSuggestion{Subtasks: []llm.SubTaskItem{{Label: "New Step"}}}
	added, err := s.generateAndPersistSubTasks(context.Background(), s.db.DB, noteID)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if added != 1 {
		t.Fatalf("added = %d, want 1", added)
	}
	if gen.lastInput.MaxSubtasks != 10 {
		t.Errorf("MaxSubtasks = %d, want 10", gen.lastInput.MaxSubtasks)
	}
	if len(gen.lastInput.ExistingSubtasks) != 1 || gen.lastInput.ExistingSubtasks[0] != "existing one" {
		t.Errorf("ExistingSubtasks = %v, want normalized [existing one]", gen.lastInput.ExistingSubtasks)
	}

	// Intra-suggestion duplicates collapse: the second occurrence of a
	// label (case-insensitive) is skipped.
	gen.suggestion = llm.SubTaskSuggestion{Subtasks: []llm.SubTaskItem{
		{Label: "Dup"},
		{Label: "dup"},
		{Label: "  DUP  "},
		{Label: "Other"},
	}}
	added, err = s.generateAndPersistSubTasks(context.Background(), s.db.DB, noteID)
	if err != nil {
		t.Fatalf("generate dups: %v", err)
	}
	if added != 2 { // "Dup" and "Other"; the two dup variants collapse
		t.Fatalf("added = %d, want 2 (intra-suggestion dedupe)", added)
	}

	// Blank and whitespace-only labels are skipped; descriptions trimmed.
	gen.suggestion = llm.SubTaskSuggestion{Subtasks: []llm.SubTaskItem{
		{Label: ""},
		{Label: "   "},
		{Label: "  Real Step  ", Description: "  desc  "},
	}}
	added, err = s.generateAndPersistSubTasks(context.Background(), s.db.DB, noteID)
	if err != nil {
		t.Fatalf("generate blanks: %v", err)
	}
	if added != 1 {
		t.Fatalf("added = %d, want 1 (blanks skipped)", added)
	}
	var label, desc string
	if err := s.db.QueryRow(`SELECT label, description FROM ct_task_subtasks WHERE note_id = ? ORDER BY id DESC LIMIT 1`, noteID).Scan(&label, &desc); err != nil {
		t.Fatalf("load latest subtask: %v", err)
	}
	if label != "Real Step" || desc != "desc" {
		t.Fatalf("stored label/desc = %q/%q, want trimmed values", label, desc)
	}

	// The 20-row append cap: 25 valid suggestions → exactly 20 added.
	many := make([]llm.SubTaskItem, 0, 25)
	for i := 0; i < 25; i++ {
		many = append(many, llm.SubTaskItem{Label: fmt.Sprintf("cap step %02d", i)})
	}
	gen.suggestion = llm.SubTaskSuggestion{Subtasks: many}
	added, err = s.generateAndPersistSubTasks(context.Background(), s.db.DB, noteID)
	if err != nil {
		t.Fatalf("generate cap: %v", err)
	}
	if added != 20 {
		t.Fatalf("added = %d, want the 20-row cap", added)
	}
}

func TestCovnotesGenerateAndPersistSubTasksSchemaErrors(t *testing.T) {
	// Why: without the task plugin schema the persist core must return
	// descriptive errors, not panic or silently succeed.
	gen := &stubSubTaskGenerator{title: "T", suggestion: llm.SubTaskSuggestion{Subtasks: []llm.SubTaskItem{{Label: "x"}}}}
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	s := New(d, ":0", nil, gen, nil, gen, nil, nil)
	// Deliberately NO InitSchema: ct_task_config does not exist.
	noteID := covnotesMakeTaskNote(t, s, "Task", "body")

	// Why: the config load fails first with a wrapped, descriptive error.
	if _, err := s.generateAndPersistSubTasks(context.Background(), s.db.DB, noteID); err == nil || !strings.Contains(err.Error(), "load task config") {
		t.Fatalf("missing schema error = %v, want 'load task config'", err)
	}

	// With the config table present but the subtasks table dropped, the
	// existing-subtasks load must fail descriptively.
	if err := notetype.Registry["task"].InitSchema(d.DB); err != nil {
		t.Fatalf("init schema: %v", err)
	}
	if _, err := d.Exec(`DROP TABLE ct_task_subtasks`); err != nil {
		t.Fatalf("drop subtasks table: %v", err)
	}
	if _, err := s.generateAndPersistSubTasks(context.Background(), s.db.DB, noteID); err == nil || !strings.Contains(err.Error(), "load existing subtasks") {
		t.Fatalf("missing subtasks table error = %v, want 'load existing subtasks'", err)
	}
}
