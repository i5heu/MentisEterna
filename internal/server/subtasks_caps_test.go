package server

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/i5heu/MentisEterna/internal/llm"
)

// M-24: LLM-generated subtask labels/descriptions are capped before they are
// persisted — a hostile provider must not store megabyte fields that every
// task view then materializes.
func TestGenerateSubTasksCapsLLMOutput(t *testing.T) {
	gen := &stubSubTaskGenerator{title: "T", suggestion: llm.SubTaskSuggestion{Subtasks: []llm.SubTaskItem{
		{Label: strings.Repeat("L", maxSubtaskLabelRunes+500), Description: strings.Repeat("D", maxSubtaskDescriptionRunes+500)},
	}}}
	s := covnotesTaskSchemaServer(t, gen)
	noteID := covnotesMakeTaskNote(t, s, "T", "body")

	added, err := s.generateAndPersistSubTasks(context.Background(), s.db.DB, noteID)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if added != 1 {
		t.Fatalf("added = %d, want 1", added)
	}
	var label, description string
	if err := s.db.QueryRow(`SELECT label, description FROM ct_task_subtasks WHERE note_id = ?`, noteID).Scan(&label, &description); err != nil {
		t.Fatal(err)
	}
	if n := utf8.RuneCountInString(label); n > maxSubtaskLabelRunes {
		t.Errorf("label runes = %d, want <= %d", n, maxSubtaskLabelRunes)
	}
	if n := utf8.RuneCountInString(description); n > maxSubtaskDescriptionRunes {
		t.Errorf("description runes = %d, want <= %d", n, maxSubtaskDescriptionRunes)
	}
}
