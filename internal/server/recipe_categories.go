package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"

	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/internal/llm"
	recipeplugin "github.com/i5heu/MentisEterna/pkg/notetype/recipe"
)

type recipeImportActionResult struct {
	PrimaryNoteID  int64   `json:"primary_note_id"`
	CreatedNoteIDs []int64 `json:"created_note_ids"`
}

func (s *Server) recipeCategoryWorkerCount() int {
	return s.configOrDefault().Recipe.CategoryWorkers
}

// classifyRecipeIngredientsForNotes enqueues a job to classify recipe
// ingredients for the given notes. Previously this spawned a fire-and-forget
// goroutine with context.Background() (M-15): the work was invisible to the
// job system, uncancellable via POST /jobs/:id/cancel, and exempt from the
// watchdog timeout — a hanging provider pinned goroutines forever.
func (s *Server) classifyRecipeIngredientsForNotes(noteIDs ...int64) {
	if s == nil || s.db == nil || s.llm == nil || s.jobManager == nil || len(noteIDs) == 0 {
		return
	}

	ids := append([]int64(nil), noteIDs...)
	payload, err := json.Marshal(map[string]any{"note_ids": ids})
	if err != nil {
		log.Printf("recipe: marshal classify payload: %v", err)
		return
	}
	if _, err := s.jobManager.Enqueue("_system", "classify_recipe_ingredients", payload); err != nil {
		log.Printf("recipe: enqueue classify_recipe_ingredients for notes %v: %v", ids, err)
	}
}

// filterPrivateRecipeNotes returns the subset of noteIDs whose ingredient
// text may be sent to the given client: high_private notes are dropped when
// the endpoint is remote (their content must not egress). Local/LAN endpoints
// keep the full list, matching the server privacy guard's semantics.
func (s *Server) filterPrivateRecipeNotes(ctx context.Context, db *sql.DB, noteIDs []int64, client any) []int64 {
	if !llm.ClientEndpointIsRemote(client) {
		return noteIDs
	}
	kept := make([]int64, 0, len(noteIDs))
	for _, id := range noteIDs {
		if s.noteContentBlockedFromClient(ctx, db, id, client) {
			log.Printf("recipe: skipping high_private note %d (remote endpoint)", id)
			continue
		}
		kept = append(kept, id)
	}
	return kept
}

// classifyRecipeIngredientsTask is the job task for per-note recipe
// ingredient classification (enqueued after recipe import actions).
func (s *Server) classifyRecipeIngredientsTask(ctx context.Context, rt *jobs.RunContext) (string, error) {
	if s.llm == nil {
		return "", fmt.Errorf("classify_recipe_ingredients: no embedding client configured")
	}
	var p struct {
		NoteIDs []int64 `json:"note_ids"`
	}
	if err := json.Unmarshal(rt.Payload, &p); err != nil {
		return "", fmt.Errorf("classify_recipe_ingredients: invalid payload: %w", err)
	}
	if len(p.NoteIDs) == 0 {
		return "", fmt.Errorf("classify_recipe_ingredients: no note_ids in payload")
	}

	// Privacy guard: a high_private recipe note's ingredient text is not
	// sent to a remote endpoint.
	noteIDs := s.filterPrivateRecipeNotes(ctx, rt.DB, p.NoteIDs, s.llm)
	if len(noteIDs) == 0 {
		return "Skipped recipe ingredient classification: all notes high_private and the endpoint is remote", nil
	}

	release := llm.BeginBackendUse(s.llm)
	defer release()
	if err := recipeplugin.CategorizeIngredientsForNotesWithWorkers(ctx, rt.DB, s.llm, noteIDs, s.recipeCategoryWorkerCount()); err != nil {
		return "", fmt.Errorf("classify_recipe_ingredients: %w", err)
	}
	s.notifyNotesChanged("recipe_categories_updated", noteIDs...)
	return fmt.Sprintf("Classified ingredients for %d recipe notes", len(noteIDs)), nil
}

func (s *Server) maybePostProcessRecipeAction(noteType string, actionID string, noteID int64, result any) {
	if s == nil || s.db == nil || s.llm == nil {
		return
	}
	if noteType != "recipe" || actionID != "import_recipes_json" {
		return
	}

	data, err := json.Marshal(result)
	if err != nil {
		return
	}
	var out recipeImportActionResult
	if err := json.Unmarshal(data, &out); err != nil {
		return
	}
	ids := []int64{noteID}
	if out.PrimaryNoteID > 0 {
		ids[0] = out.PrimaryNoteID
	}
	ids = append(ids, out.CreatedNoteIDs...)
	s.classifyRecipeIngredientsForNotes(ids...)
}

func (s *Server) classifyAllRecipeIngredients(ctx context.Context, dbConn *sql.DB) (int, int, error) {
	if s == nil || dbConn == nil || s.llm == nil {
		return 0, 0, nil
	}

	rows, err := dbConn.QueryContext(ctx, `SELECT id FROM notes WHERE type = 'recipe' ORDER BY id ASC`)
	if err != nil {
		return 0, 0, fmt.Errorf("load recipe note ids: %w", err)
	}
	defer func() { _ = rows.Close() }()

	noteIDs := make([]int64, 0)
	for rows.Next() {
		var noteID int64
		if err := rows.Scan(&noteID); err != nil {
			return 0, 0, fmt.Errorf("scan recipe note id: %w", err)
		}
		noteIDs = append(noteIDs, noteID)
	}
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}

	// Privacy guard: high_private recipe notes are excluded from the
	// classification batch when the endpoint is remote.
	noteIDs = s.filterPrivateRecipeNotes(ctx, dbConn, noteIDs, s.llm)

	var ingredientCount int
	if err := dbConn.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM ct_recipe_ingredients ri
		JOIN notes n ON n.id = ri.note_id
		WHERE n.type = 'recipe'
	`).Scan(&ingredientCount); err != nil {
		return 0, 0, fmt.Errorf("count recipe ingredients: %w", err)
	}

	release := llm.BeginBackendUse(s.llm)
	defer release()

	const batchSize = 200
	for start := 0; start < len(noteIDs); start += batchSize {
		end := start + batchSize
		if end > len(noteIDs) {
			end = len(noteIDs)
		}
		if err := recipeplugin.CategorizeIngredientsForNotesWithWorkers(ctx, dbConn, s.llm, noteIDs[start:end], s.recipeCategoryWorkerCount()); err != nil {
			return len(noteIDs), ingredientCount, err
		}
	}

	return len(noteIDs), ingredientCount, nil
}

func (s *Server) recipeNoteIDs(ctx context.Context, dbConn *sql.DB) ([]int64, error) {
	rows, err := dbConn.QueryContext(ctx, `SELECT id FROM notes WHERE type = 'recipe' ORDER BY id ASC`)
	if err != nil {
		return nil, fmt.Errorf("load recipe note ids: %w", err)
	}
	defer func() { _ = rows.Close() }()

	noteIDs := make([]int64, 0)
	for rows.Next() {
		var noteID int64
		if err := rows.Scan(&noteID); err != nil {
			return nil, fmt.Errorf("scan recipe note id: %w", err)
		}
		noteIDs = append(noteIDs, noteID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return noteIDs, nil
}

func (s *Server) recalculateRecipeIngredientCategoriesTask(ctx context.Context, rt *jobs.RunContext) (string, error) {
	dbConn := rt.DB
	noteIDs, err := s.recipeNoteIDs(ctx, dbConn)
	if err != nil {
		return "", err
	}
	recipeCount, ingredientCount, err := s.classifyAllRecipeIngredients(ctx, dbConn)
	if err != nil {
		return "", err
	}
	s.notifyNotesChanged("recipe_categories_recalculated", noteIDs...)
	return fmt.Sprintf("Recalculated grocery categories for %d ingredients across %d recipe notes", ingredientCount, recipeCount), nil
}
