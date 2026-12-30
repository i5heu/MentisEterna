package server

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/pkg/notetype"
)

// Tests for recipe_categories.go: the recipe-ingredient categorization
// bridge (async classify, action post-processing, the recalculation job
// task). The recipe plugin's own tests cover the categorization math;
// these pin the server-side wiring, guards, and job plumbing.

// covnotesRecipeServer builds a server with the recipe plugin schema, a
// mock embedder, and one recipe note with one ingredient. It also registers
// the classify_recipe_ingredients job and starts the job manager, since
// classification now runs through the job system (M-15) rather than a
// fire-and-forget goroutine.
func covnotesRecipeServer(t *testing.T) (*Server, int64, int64) {
	t.Helper()
	s := newTestServer(t)
	s.llm = newMockEmbedder() // existing deterministic mock (notes_test.go)
	if err := notetype.Registry["recipe"].InitSchema(s.db.DB); err != nil {
		t.Fatalf("recipe schema: %v", err)
	}
	// M-15: classification runs through the job system now. Register the job
	// and start the manager so enqueued classification actually executes.
	if err := s.jobManager.RegisterAdHoc("_system", []jobs.CronJob{{
		Name:        "classify_recipe_ingredients",
		MaxParallel: 2,
		Timeout:     30 * time.Minute,
		Task:        s.classifyRecipeIngredientsTask,
	}}); err != nil {
		t.Fatalf("register classify job: %v", err)
	}
	if err := s.jobManager.Start(); err != nil {
		t.Fatalf("start job manager: %v", err)
	}
	t.Cleanup(func() { s.jobManager.Stop() })
	res, err := s.db.Exec(`INSERT INTO notes (title, type) VALUES ('Soup', 'recipe')`)
	if err != nil {
		t.Fatalf("insert recipe note: %v", err)
	}
	noteID, _ := res.LastInsertId()
	res, err = s.db.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, amount, unit) VALUES (?, 'tomato', '2', 'pcs')`, noteID)
	if err != nil {
		t.Fatalf("insert ingredient: %v", err)
	}
	ingID, _ := res.LastInsertId()
	return s, noteID, ingID
}

// covnotesWaitForCategory polls (deadline-bounded) until the ingredient
// has a grocery category — the observable effect of the async classifier.
func covnotesWaitForCategory(t *testing.T, s *Server, ingID int64) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var cat string
		if err := s.db.QueryRow(`SELECT grocery_category FROM ct_recipe_ingredients WHERE id = ?`, ingID).Scan(&cat); err != nil {
			t.Fatalf("load category: %v", err)
		}
		if cat != "" {
			return cat
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for ingredient categorization")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestCovnotesClassifyRecipeIngredientsForNotesGuards(t *testing.T) {
	// Why: the async classifier must be a silent no-op when unconfigured
	// — note saves on LLM-less servers must not spawn failing goroutines.
	var nilServer *Server
	nilServer.classifyRecipeIngredientsForNotes(1) // must not panic

	empty := &Server{}
	empty.classifyRecipeIngredientsForNotes(1) // nil db

	s := newTestServer(t) // nil llm
	s.classifyRecipeIngredientsForNotes(1)

	s.llm = newMockEmbedder()
	s.classifyRecipeIngredientsForNotes() // no note ids
	// Why: all four guard clauses must return without side effects or
	// panics; reaching the end of this test is the assertion.
}

func TestCovnotesClassifyRecipeIngredientsForNotesRuns(t *testing.T) {
	// Why: the happy path must actually categorize in the background and
	// notify — the grocery list depends on it.
	s, _, ingID := covnotesRecipeServer(t)
	noteID := int64(0)
	if err := s.db.QueryRow(`SELECT note_id FROM ct_recipe_ingredients WHERE id = ?`, ingID).Scan(&noteID); err != nil {
		t.Fatalf("load note id: %v", err)
	}

	s.classifyRecipeIngredientsForNotes(noteID)
	cat := covnotesWaitForCategory(t, s, ingID)
	// Any known category proves the pipeline ran end to end.
	if cat == "" {
		t.Fatal("category still empty after classification")
	}
}

func TestCovnotesMaybePostProcessRecipeAction(t *testing.T) {
	// Why: only the recipe import action triggers reclassification; every
	// other action/type/result shape must be ignored without side effects.
	var nilServer *Server
	nilServer.maybePostProcessRecipeAction("recipe", "import_recipes_json", 1, nil) // no panic

	empty := &Server{}
	empty.maybePostProcessRecipeAction("recipe", "import_recipes_json", 1, nil) // nil db

	s, noteID, ingID := covnotesRecipeServer(t)

	// Nil llm → ignored.
	sNoLLM := newTestServer(t)
	sNoLLM.maybePostProcessRecipeAction("recipe", "import_recipes_json", noteID, map[string]any{"primary_note_id": noteID})

	// Wrong note type → ignored.
	s.maybePostProcessRecipeAction("standard", "import_recipes_json", noteID, map[string]any{"primary_note_id": noteID})
	// Wrong action id → ignored.
	s.maybePostProcessRecipeAction("recipe", "other_action", noteID, map[string]any{"primary_note_id": noteID})
	// Unmarshalable result (json.Marshal fails) → ignored.
	s.maybePostProcessRecipeAction("recipe", "import_recipes_json", noteID, func() {})
	// Marshalable but wrong shape (unmarshal into struct fails) → ignored.
	s.maybePostProcessRecipeAction("recipe", "import_recipes_json", noteID, "just a string")
	s.maybePostProcessRecipeAction("recipe", "import_recipes_json", noteID, 42)

	// Why: none of the ignored cases may categorize — the ingredient
	// stays untouched. Give any accidental goroutine a moment to fail.
	time.Sleep(50 * time.Millisecond)
	var cat string
	if err := s.db.QueryRow(`SELECT grocery_category FROM ct_recipe_ingredients WHERE id = ?`, ingID).Scan(&cat); err != nil {
		t.Fatalf("load category: %v", err)
	}
	if cat != "" {
		t.Fatalf("ignored action still triggered categorization: %q", cat)
	}

	// Valid import result → classification runs for the primary note.
	s.maybePostProcessRecipeAction("recipe", "import_recipes_json", noteID, map[string]any{
		"primary_note_id":  noteID,
		"created_note_ids": []int64{},
	})
	covnotesWaitForCategory(t, s, ingID)
}

func TestCovnotesMaybePostProcessRecipeActionFallbackNoteID(t *testing.T) {
	// Why: when the result carries no primary_note_id, the action's own
	// note id is classified instead — the import into an existing note.
	s, noteID, ingID := covnotesRecipeServer(t)
	s.maybePostProcessRecipeAction("recipe", "import_recipes_json", noteID, map[string]any{
		"created_note_ids": []int64{},
	})
	covnotesWaitForCategory(t, s, ingID)
}

func TestCovnotesRecipeNoteIDs(t *testing.T) {
	// Why: recipeNoteIDs selects exactly the recipe notes, in id order —
	// the recalculation job processes precisely this set.
	s := newTestServer(t)
	res, err := s.db.Exec(`INSERT INTO notes (title, type) VALUES ('R1', 'recipe')`)
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	r1, _ := res.LastInsertId()
	if _, err := s.db.Exec(`INSERT INTO notes (title, type) VALUES ('S1', 'standard')`); err != nil {
		t.Fatalf("insert standard: %v", err)
	}
	res, err = s.db.Exec(`INSERT INTO notes (title, type) VALUES ('R2', 'recipe')`)
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	r2, _ := res.LastInsertId()

	ids, err := s.recipeNoteIDs(context.Background(), s.db.DB)
	if err != nil {
		t.Fatalf("recipeNoteIDs: %v", err)
	}
	if len(ids) != 2 || ids[0] != r1 || ids[1] != r2 {
		t.Fatalf("ids = %v, want [%d %d] (recipe only, ascending)", ids, r1, r2)
	}

	// Cancelled context → wrapped error.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.recipeNoteIDs(ctx, s.db.DB); err == nil || !strings.Contains(err.Error(), "load recipe note ids") {
		t.Fatalf("cancelled error = %v, want 'load recipe note ids'", err)
	}
}

func TestCovnotesClassifyAllRecipeIngredients(t *testing.T) {
	// Why: classifyAllRecipeIngredients is the batch entry point; its
	// guards, counts, and error propagation drive the recalculation job.
	// Nil guards → zero values, no error.
	var nilServer *Server
	if n, ing, err := nilServer.classifyAllRecipeIngredients(context.Background(), nil); n != 0 || ing != 0 || err != nil {
		t.Fatalf("nil server = (%d, %d, %v), want zeros", n, ing, err)
	}
	s := newTestServer(t)
	if n, ing, err := s.classifyAllRecipeIngredients(context.Background(), s.db.DB); n != 0 || ing != 0 || err != nil {
		t.Fatalf("nil llm = (%d, %d, %v), want zeros", n, ing, err)
	}
	if n, ing, err := s.classifyAllRecipeIngredients(context.Background(), nil); n != 0 || ing != 0 || err != nil {
		t.Fatalf("nil db = (%d, %d, %v), want zeros", n, ing, err)
	}

	// Full run: counts reported, categories applied.
	s2, _, ingID := covnotesRecipeServer(t)
	// A second recipe note without ingredients must still count as a note.
	if _, err := s2.db.Exec(`INSERT INTO notes (title, type) VALUES ('Salad', 'recipe')`); err != nil {
		t.Fatalf("insert second recipe: %v", err)
	}
	// A standard note must not count.
	if _, err := s2.db.Exec(`INSERT INTO notes (title, type) VALUES ('Plain', 'standard')`); err != nil {
		t.Fatalf("insert standard: %v", err)
	}

	noteCount, ingCount, err := s2.classifyAllRecipeIngredients(context.Background(), s2.db.DB)
	if err != nil {
		t.Fatalf("classifyAll: %v", err)
	}
	if noteCount != 2 {
		t.Fatalf("noteCount = %d, want 2 recipe notes", noteCount)
	}
	if ingCount != 1 {
		t.Fatalf("ingCount = %d, want 1 ingredient", ingCount)
	}
	var cat string
	if err := s2.db.QueryRow(`SELECT grocery_category FROM ct_recipe_ingredients WHERE id = ?`, ingID).Scan(&cat); err != nil {
		t.Fatalf("load category: %v", err)
	}
	if cat == "" {
		t.Fatal("ingredient was not categorized by the batch run")
	}

	// Cancelled context → wrapped load error.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := s2.classifyAllRecipeIngredients(ctx, s2.db.DB); err == nil || !strings.Contains(err.Error(), "load recipe note ids") {
		t.Fatalf("cancelled error = %v", err)
	}

	// Embedder failure → error propagates with the counts.
	s2.llm = covnotesFailEmbedder{err: errors.New("embed down")}
	if _, _, err := s2.classifyAllRecipeIngredients(context.Background(), s2.db.DB); err == nil {
		t.Fatal("embedder failure must propagate")
	}
}

func TestCovnotesRecalculateRecipeIngredientCategoriesTask(t *testing.T) {
	// Why: the job task wires note listing + classification + notification
	// into one result message the job log displays.
	s, _, ingID := covnotesRecipeServer(t)

	result, err := s.recalculateRecipeIngredientCategoriesTask(context.Background(), &jobs.RunContext{DB: s.db.DB})
	if err != nil {
		t.Fatalf("task: %v", err)
	}
	if result != "Recalculated grocery categories for 1 ingredients across 1 recipe notes" {
		t.Fatalf("result = %q", result)
	}
	var cat string
	if err := s.db.QueryRow(`SELECT grocery_category FROM ct_recipe_ingredients WHERE id = ?`, ingID).Scan(&cat); err != nil {
		t.Fatalf("load category: %v", err)
	}
	if cat == "" {
		t.Fatal("task did not categorize the ingredient")
	}

	// Embedder failure → task error.
	s.llm = covnotesFailEmbedder{err: errors.New("embed down")}
	if _, err := s.recalculateRecipeIngredientCategoriesTask(context.Background(), &jobs.RunContext{DB: s.db.DB}); err == nil {
		t.Fatal("embedder failure must error the task")
	}

	// Broken database → task error from the note listing.
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	s2 := New(d, ":0", newMockEmbedder(), nil, nil, nil, nil, nil)
	_ = d.Close()
	if _, err := s2.recalculateRecipeIngredientCategoriesTask(context.Background(), &jobs.RunContext{DB: s2.db.DB}); err == nil {
		t.Fatal("closed DB must error the task")
	}
}

func TestCovnotesRecalculateTaskNoRecipes(t *testing.T) {
	// Why: an app without recipe notes must report zeros, not error.
	s := newTestServer(t)
	s.llm = newMockEmbedder()
	if err := notetype.Registry["recipe"].InitSchema(s.db.DB); err != nil {
		t.Fatalf("recipe schema: %v", err)
	}
	result, err := s.recalculateRecipeIngredientCategoriesTask(context.Background(), &jobs.RunContext{DB: s.db.DB})
	if err != nil {
		t.Fatalf("task: %v", err)
	}
	if result != "Recalculated grocery categories for 0 ingredients across 0 recipe notes" {
		t.Fatalf("result = %q", result)
	}
}
