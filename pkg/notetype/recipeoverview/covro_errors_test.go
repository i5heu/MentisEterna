package recipeoverview

import (
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
	"github.com/i5heu/MentisEterna/pkg/notetype/recipe"
)

// TestCovro_InitSchema_ErrorBranches forces InitSchema's error returns.
// Failure mode prevented: partial schema installation being reported as
// success at server startup.
func TestCovro_InitSchema_ErrorBranches(t *testing.T) {
	plugin := &RecipeOverviewPlugin{}

	t.Run("grocery lists table exec fails", func(t *testing.T) {
		d := plugintest.DB(t, plugin)
		defer func() { _ = d.Close() }()
		if _, err := d.Exec(`DROP TABLE ct_recipe_overview_grocery_lists`); err != nil {
			t.Fatalf("drop: %v", err)
		}
		// A conflicting view makes the CREATE INDEX inside the first Exec fail.
		if _, err := d.Exec(`CREATE VIEW ct_recipe_overview_grocery_lists AS SELECT 1 AS id, 1 AS note_id`); err != nil {
			t.Fatalf("create view: %v", err)
		}
		if err := plugin.InitSchema(d.DB); err == nil {
			t.Fatal("expected InitSchema to fail with conflicting view")
		}
	})

	t.Run("rename column fails with non-tolerated error", func(t *testing.T) {
		d := plugintest.DB(t, plugin)
		defer func() { _ = d.Close() }()
		if _, err := d.Exec(`DROP TABLE ct_recipe_overview_grocery_lists`); err != nil {
			t.Fatalf("drop: %v", err)
		}
		// Legacy-shaped table that already has BOTH days and num_days: the
		// rename then fails with "duplicate column name", which — unlike
		// "no such column" — is not tolerated.
		if _, err := d.Exec(`CREATE TABLE ct_recipe_overview_grocery_lists (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			note_id INTEGER NOT NULL,
			generated_at DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
			days INTEGER NOT NULL DEFAULT 8,
			num_days INTEGER NOT NULL DEFAULT 8,
			num_people INTEGER NOT NULL DEFAULT 1,
			items_json TEXT NOT NULL DEFAULT '[]'
		)`); err != nil {
			t.Fatalf("create legacy table: %v", err)
		}
		if err := plugin.InitSchema(d.DB); err == nil {
			t.Fatal("expected InitSchema to fail on duplicate-column rename")
		} else if strings.Contains(err.Error(), "no such column") {
			t.Fatalf("expected a non-tolerated error, got: %v", err)
		}
	})

	t.Run("junction table exec fails", func(t *testing.T) {
		d := plugintest.DB(t, plugin)
		defer func() { _ = d.Close() }()
		if _, err := d.Exec(`DROP TABLE ct_recipe_overview_grocery_list_recipes`); err != nil {
			t.Fatalf("drop: %v", err)
		}
		if _, err := d.Exec(`CREATE VIEW ct_recipe_overview_grocery_list_recipes AS SELECT 1 AS grocery_list_id, 1 AS recipe_note_id`); err != nil {
			t.Fatalf("create view: %v", err)
		}
		if err := plugin.InitSchema(d.DB); err == nil {
			t.Fatal("expected InitSchema to fail with conflicting junction view")
		}
	})
}

// TestCovro_GenerateGroceryList_DatabaseErrors forces the generate action's
// mid-flight database error branches. Failure mode prevented: database
// failures surfacing as successful but empty grocery lists.
func TestCovro_GenerateGroceryList_DatabaseErrors(t *testing.T) {
	setup := func(t *testing.T) (*db.DB, int64, int64) {
		t.Helper()
		d := plugintest.DB(t, &RecipeOverviewPlugin{})
		if err := (&recipe.RecipePlugin{}).InitSchema(d.DB); err != nil {
			t.Fatalf("recipe InitSchema: %v", err)
		}
		overviewNote := covroOverviewNote(t, d, "Overview")
		noteID := covroRecipeNote(t, d, "Soup")
		if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, amount, unit, metric_validated, sort_order) VALUES (?, 'Water', '100', 'ml', 1, 0)`, noteID); err != nil {
			t.Fatalf("insert: %v", err)
		}
		if _, err := d.Exec(`INSERT INTO ct_recipe_meta (note_id, servings) VALUES (?, '1')`, noteID); err != nil {
			t.Fatalf("meta: %v", err)
		}
		return d, overviewNote, noteID
	}

	t.Run("ingredient query fails", func(t *testing.T) {
		d, overviewNote, noteID := setup(t)
		defer func() { _ = d.Close() }()
		if _, err := d.Exec(`DROP TABLE ct_recipe_ingredients`); err != nil {
			t.Fatalf("drop: %v", err)
		}
		_, err := generateGroceryList(d.DB, overviewNote, covroGenParams([]int64{noteID}, nil, 8, 1))
		if err == nil || !strings.Contains(err.Error(), "query ingredients") {
			t.Fatalf("expected query ingredients error, got: %v", err)
		}
	})

	t.Run("insert grocery list fails", func(t *testing.T) {
		d, overviewNote, noteID := setup(t)
		defer func() { _ = d.Close() }()
		if _, err := d.Exec(`DROP TABLE ct_recipe_overview_grocery_lists`); err != nil {
			t.Fatalf("drop: %v", err)
		}
		_, err := generateGroceryList(d.DB, overviewNote, covroGenParams([]int64{noteID}, nil, 8, 1))
		if err == nil || !strings.Contains(err.Error(), "insert grocery list") {
			t.Fatalf("expected insert grocery list error, got: %v", err)
		}
	})

	t.Run("insert list-recipe link fails", func(t *testing.T) {
		d, overviewNote, noteID := setup(t)
		defer func() { _ = d.Close() }()
		if _, err := d.Exec(`DROP TABLE ct_recipe_overview_grocery_list_recipes`); err != nil {
			t.Fatalf("drop: %v", err)
		}
		_, err := generateGroceryList(d.DB, overviewNote, covroGenParams([]int64{noteID}, nil, 8, 1))
		if err == nil || !strings.Contains(err.Error(), "insert list-recipe link") {
			t.Fatalf("expected insert link error, got: %v", err)
		}
	})
}

// TestCovro_ListAndView_NestedQueryErrors forces the nested list-recipe query
// failures in listGroceryLists and BuildView by dropping the junction table
// after a list exists. Both need the file-backed DB (nested queries; see
// covroFileDB). Failure mode prevented: schema drift surfacing as silent
// empty recipe associations.
func TestCovro_ListAndView_NestedQueryErrors(t *testing.T) {
	t.Run("listGroceryLists query list recipes fails", func(t *testing.T) {
		d := covroFileDB(t)
		defer func() { _ = d.Close() }()
		overviewNote := covroOverviewNote(t, d, "Overview")
		noteID := covroRecipeNote(t, d, "Soup")
		if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, amount, unit, metric_validated, sort_order) VALUES (?, 'Water', '100', 'ml', 1, 0)`, noteID); err != nil {
			t.Fatalf("insert: %v", err)
		}
		if _, err := generateGroceryList(d.DB, overviewNote, covroGenParams([]int64{noteID}, nil, 8, 1)); err != nil {
			t.Fatalf("generate: %v", err)
		}
		if _, err := d.Exec(`DROP TABLE ct_recipe_overview_grocery_list_recipes`); err != nil {
			t.Fatalf("drop junction: %v", err)
		}
		_, err := listGroceryLists(d.DB, overviewNote)
		if err == nil || !strings.Contains(err.Error(), "query list recipes") {
			t.Fatalf("expected query list recipes error, got: %v", err)
		}
	})

	// Note: BuildView's "load list recipes" error branch is not forceable via
	// schema manipulation — its first query references the same junction
	// table, so dropping it fails earlier ("load recipes"). BuildView also
	// uses db.Query rather than QueryContext, so context cancellation cannot
	// trigger it either. Left uncovered; see report.
}

// TestCovro_ListGroceryLists_ScanError forces the row-scan error branch by
// recreating the lists table with nullable columns and storing NULL. The
// scan fails before the nested recipe query, so the in-memory harness is
// safe. Failure mode prevented: NULL legacy rows crashing list loading
// without a descriptive error.
func TestCovro_ListGroceryLists_ScanError(t *testing.T) {
	d := plugintest.DB(t, &RecipeOverviewPlugin{})
	defer func() { _ = d.Close() }()
	overviewNote := covroOverviewNote(t, d, "Overview")
	if _, err := d.Exec(`DROP TABLE ct_recipe_overview_grocery_lists`); err != nil {
		t.Fatalf("drop: %v", err)
	}
	if _, err := d.Exec(`CREATE TABLE ct_recipe_overview_grocery_lists (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		note_id INTEGER,
		generated_at DATETIME,
		num_days INTEGER,
		num_people INTEGER,
		items_json TEXT
	)`); err != nil {
		t.Fatalf("recreate: %v", err)
	}
	if _, err := d.Exec(`INSERT INTO ct_recipe_overview_grocery_lists (note_id, generated_at, num_days, num_people, items_json)
		VALUES (?, '2020-01-01T00:00:00.000Z', NULL, 1, '[]')`, overviewNote); err != nil {
		t.Fatalf("insert: %v", err)
	}
	_, err := listGroceryLists(d.DB, overviewNote)
	if err == nil || !strings.Contains(err.Error(), "scan grocery list") {
		t.Fatalf("expected scan error, got: %v", err)
	}
}

// TestCovro_DeleteAndUpdate_DatabaseErrors forces the delete/update Exec
// error branches. Failure mode prevented: database failures being reported as
// successful deletes/updates.
func TestCovro_DeleteAndUpdate_DatabaseErrors(t *testing.T) {
	t.Run("delete exec fails", func(t *testing.T) {
		d := plugintest.DB(t, &RecipeOverviewPlugin{})
		defer func() { _ = d.Close() }()
		if _, err := d.Exec(`DROP TABLE ct_recipe_overview_grocery_lists`); err != nil {
			t.Fatalf("drop: %v", err)
		}
		_, err := deleteGroceryList(d.DB, 0, []byte(`{"list_id":1}`))
		if err == nil || !strings.Contains(err.Error(), "delete grocery list") {
			t.Fatalf("expected delete error, got: %v", err)
		}
	})

	t.Run("update exec fails", func(t *testing.T) {
		d := plugintest.DB(t, &RecipeOverviewPlugin{})
		defer func() { _ = d.Close() }()
		if _, err := d.Exec(`DROP TABLE ct_recipe_overview_grocery_lists`); err != nil {
			t.Fatalf("drop: %v", err)
		}
		_, err := updateGroceryList(d.DB, 1, []byte(`{"list_id":1,"items":[{"name":"A"}]}`))
		if err == nil || !strings.Contains(err.Error(), "update grocery list") {
			t.Fatalf("expected update error, got: %v", err)
		}
	})
}
