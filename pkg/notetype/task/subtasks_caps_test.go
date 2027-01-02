package task

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
)

// M-24: SaveConfig caps stored subtask fields (and their count) — the same
// columns the LLM generate path writes must stay bounded for every writer.
func TestSaveConfigCapsSubtaskFields(t *testing.T) {
	p := &TaskPlugin{}
	ctx := context.Background()
	d := plugintest.DB(t, p)
	noteID := plugintest.CreateNote(t, d, "Task", p)

	subtasks := make([]map[string]any, 0, maxStoredSubtasks+50)
	for i := 0; i < maxStoredSubtasks+50; i++ {
		subtasks = append(subtasks, map[string]any{
			"label":       fmt.Sprintf("step %d %s", i, strings.Repeat("L", maxSubtaskLabelRunes)),
			"description": strings.Repeat("D", maxSubtaskDescriptionRunes+100),
		})
	}
	cfg, err := json.Marshal(map[string]any{"status": "todo", "subtasks": subtasks})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := d.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := p.SaveConfig(ctx, tx, 0, noteID, cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	var count int
	if err := d.QueryRow(`SELECT COUNT(*) FROM ct_task_subtasks WHERE note_id = ?`, noteID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != maxStoredSubtasks {
		t.Fatalf("stored subtasks = %d, want cap %d", count, maxStoredSubtasks)
	}
	rows, err := d.Query(`SELECT label, description FROM ct_task_subtasks WHERE note_id = ?`, noteID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var label, description string
		if err := rows.Scan(&label, &description); err != nil {
			t.Fatal(err)
		}
		if n := utf8.RuneCountInString(label); n > maxSubtaskLabelRunes {
			t.Errorf("label runes = %d, want <= %d", n, maxSubtaskLabelRunes)
		}
		if n := utf8.RuneCountInString(description); n > maxSubtaskDescriptionRunes {
			t.Errorf("description runes = %d, want <= %d", n, maxSubtaskDescriptionRunes)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}
