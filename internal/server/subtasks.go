package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/internal/llm"
)

// M-24: caps for LLM-generated subtask fields (and the shared ct_task_subtasks
// columns). Generous — far above any real subtask text.
const (
	maxSubtaskLabelRunes       = 500
	maxSubtaskDescriptionRunes = 2000
)

// generateSubTasksTask is the job task handler for LLM-planned task subtasks.
// Payload: {"note_id": N}. Generated subtasks are APPENDED to any existing
// ones; nothing existing is deleted.
func (s *Server) generateSubTasksTask(ctx context.Context, rt *jobs.RunContext) (string, error) {
	db, payload := rt.DB, rt.Payload
	if s.subtaskGen == nil {
		return "", fmt.Errorf("generate_subtasks: no subtask generator configured")
	}
	var p struct {
		NoteID int64 `json:"note_id"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return "", fmt.Errorf("generate_subtasks: invalid payload: %w", err)
	}
	if p.NoteID <= 0 {
		return "", fmt.Errorf("generate_subtasks: missing note_id")
	}

	added, err := s.generateAndPersistSubTasks(ctx, db, p.NoteID)
	if errors.Is(err, errPrivateNoteRemoteEndpoint) {
		return fmt.Sprintf("Skipped subtask generation for high_private note %d (remote endpoint)", p.NoteID), nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Sprintf("Skipped subtask generation for missing note %d", p.NoteID), nil
	}
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	s.notifyNotesChanged("subtasks_generated", p.NoteID)
	return fmt.Sprintf("Generated %d subtasks for note %d", added, p.NoteID), nil
}

// generateAndPersistSubTasks runs the subtask generator on the task context
// (title + latest body + task description + existing subtask labels) and
// appends non-duplicate generated rows to ct_task_subtasks. Returns the
// number of rows added.
func (s *Server) generateAndPersistSubTasks(ctx context.Context, db *sql.DB, noteID int64) (int, error) {
	if s.subtaskGen == nil {
		return 0, fmt.Errorf("generate_subtasks: no subtask generator configured")
	}
	// Privacy guard: high_private note content never goes to a remote
	// subtask endpoint.
	if s.noteContentBlockedFromClient(ctx, db, noteID, s.subtaskGen) {
		log.Printf("subtasks: skipping generation for high_private note %d (remote endpoint)", noteID)
		return 0, errPrivateNoteRemoteEndpoint
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	var title, body string
	err := db.QueryRowContext(ctx, `
		SELECT n.title, COALESCE(u.body, '') AS body
		FROM notes n
		LEFT JOIN updates u ON u.id = (
			SELECT id FROM updates WHERE note_id = n.id ORDER BY id DESC LIMIT 1
		)
		WHERE n.id = ?
	`, noteID).Scan(&title, &body)
	if err != nil {
		return 0, err
	}

	var description string
	err = db.QueryRowContext(ctx, `SELECT COALESCE(description, '') FROM ct_task_config WHERE note_id = ?`, noteID).Scan(&description)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("generate_subtasks: load task config: %w", err)
	}

	// Existing subtask labels, normalized for duplicate detection.
	rows, err := db.QueryContext(ctx, `SELECT label FROM ct_task_subtasks WHERE note_id = ?`, noteID)
	if err != nil {
		return 0, fmt.Errorf("generate_subtasks: load existing subtasks: %w", err)
	}
	defer func() { _ = rows.Close() }()
	existing := map[string]bool{}
	existingOrder := []string{}
	for rows.Next() {
		var label string
		if err := rows.Scan(&label); err != nil {
			return 0, fmt.Errorf("generate_subtasks: scan subtask: %w", err)
		}
		key := strings.ToLower(strings.TrimSpace(label))
		if key != "" && !existing[key] {
			existing[key] = true
			existingOrder = append(existingOrder, key)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("generate_subtasks: subtask rows: %w", err)
	}

	release := llm.BeginBackendUse(s.subtaskGen)
	defer release()
	suggestion, err := llm.GenerateSubTasksContext(ctx, s.subtaskGen, llm.SubTaskGenerationInput{
		Title:            title,
		Description:      description,
		Body:             body,
		ExistingSubtasks: existingOrder,
		MaxSubtasks:      10,
	})
	if err != nil {
		return 0, fmt.Errorf("generate_subtasks: generate: %w", err)
	}
	// A run canceled while the model was planning must not persist the late
	// suggestion (plain SubTaskGenerator mocks cannot be interrupted
	// mid-call, so this boundary check is what stops them).
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	added := 0
	for _, item := range suggestion.Subtasks {
		if added >= 20 {
			break
		}
		// M-24: cap LLM output lengths — a hostile provider must not persist
		// megabyte labels/descriptions that every task view then materializes.
		label := truncateRunes(strings.TrimSpace(item.Label), maxSubtaskLabelRunes)
		if label == "" {
			continue
		}
		key := strings.ToLower(label)
		if existing[key] {
			continue
		}
		existing[key] = true
		if _, err := db.ExecContext(ctx,
			`INSERT INTO ct_task_subtasks (note_id, label, checked, description) VALUES (?, ?, 0, ?)`,
			noteID, label, truncateRunes(strings.TrimSpace(item.Description), maxSubtaskDescriptionRunes),
		); err != nil {
			return added, fmt.Errorf("generate_subtasks: insert subtask: %w", err)
		}
		added++
	}
	return added, nil
}
