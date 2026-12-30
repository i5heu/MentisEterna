package recipeoverview

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
	"github.com/i5heu/MentisEterna/pkg/notetype/recipe"
)

// L-5: delete/print must be scoped to the acting overview note — a list_id
// guessed from another overview's history must not cross notes.
func TestGroceryListActionsScopeToNote(t *testing.T) {
	d := plugintest.DB(t, &RecipeOverviewPlugin{})
	defer func() { _ = d.Close() }()
	if err := (&recipe.RecipePlugin{}).InitSchema(d.DB); err != nil {
		t.Fatalf("recipe InitSchema: %v", err)
	}
	overviewA := covroOverviewNote(t, d, "Overview A")
	overviewB := covroOverviewNote(t, d, "Overview B")

	// A grocery list owned by overview A.
	recipeNote := covroRecipeNote(t, d, "Soup")
	if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, amount, unit, metric_validated, sort_order) VALUES (?, 'Water', '100', 'ml', 1, 0)`, recipeNote); err != nil {
		t.Fatalf("insert: %v", err)
	}
	generated, err := generateGroceryList(d.DB, overviewA, covroGenParams([]int64{recipeNote}, nil, 8, 1))
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	gl := covroExtractList(t, generated)
	params := json.RawMessage(fmt.Sprintf(`{"list_id":%d}`, gl.ID))

	// Overview B cannot delete A's list: the scoped DELETE is an idempotent
	// no-op and the row survives.
	if _, err := deleteGroceryList(d.DB, overviewB, params); err != nil {
		t.Fatalf("cross-note delete: %v", err)
	}
	var count int
	if err := d.QueryRow(`SELECT COUNT(*) FROM ct_recipe_overview_grocery_lists WHERE id = ?`, gl.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("cross-note delete removed the list (count=%d)", count)
	}

	// Overview B cannot print A's list either.
	if _, err := printGroceryListAction(d.DB, overviewB, params); err == nil {
		t.Fatal("cross-note print succeeded, want not-found error")
	}

	// Overview A can still delete its own list.
	if _, err := deleteGroceryList(d.DB, overviewA, params); err != nil {
		t.Fatalf("own-note delete: %v", err)
	}
	if err := d.QueryRow(`SELECT COUNT(*) FROM ct_recipe_overview_grocery_lists WHERE id = ?`, gl.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("own-note delete left the list (count=%d)", count)
	}
}
