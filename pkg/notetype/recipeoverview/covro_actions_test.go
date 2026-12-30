package recipeoverview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/pkg/notetype"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
	"github.com/i5heu/MentisEterna/pkg/notetype/recipe"
)

// covroGenParams builds generate_grocery_list params.
func covroGenParams(recipeIDs []int64, preCookIDs []int64, numDays, numPeople int) json.RawMessage {
	params, _ := json.Marshal(map[string]any{
		"recipe_ids":          recipeIDs,
		"pre_cook_recipe_ids": preCookIDs,
		"num_days":            numDays,
		"num_people":          numPeople,
	})
	return params
}

// TestCovro_GenerateGroceryList_RequestErrors covers the generate action's
// validation branches. Failure mode prevented: empty selections or malformed
// params creating empty/garbage grocery lists.
func TestCovro_GenerateGroceryList_RequestErrors(t *testing.T) {
	d := plugintest.DB(t, &RecipeOverviewPlugin{})
	defer func() { _ = d.Close() }()
	overviewNote := covroOverviewNote(t, d, "Overview")

	cases := map[string]struct {
		params  json.RawMessage
		wantErr string
	}{
		"invalid params json":   {params: json.RawMessage(`{"recipe_ids":`), wantErr: "invalid params"},
		"wrong param type":      {params: json.RawMessage(`{"recipe_ids":"x"}`), wantErr: "invalid params"},
		"no recipes nil params": {params: nil, wantErr: "at least one recipe"},
		"no recipes empty":      {params: json.RawMessage(`{}`), wantErr: "at least one recipe"},
		"empty id slices":       {params: covroGenParams([]int64{}, []int64{}, 8, 2), wantErr: "at least one recipe"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := generateGroceryList(d.DB, overviewNote, tc.params)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got: %v", tc.wantErr, err)
			}
		})
	}
}

// TestCovro_GenerateGroceryList_UnknownRecipe verifies that selecting a
// nonexistent recipe fails the whole generation. Failure mode prevented:
// grocery lists silently missing recipes the user selected.
func TestCovro_GenerateGroceryList_UnknownRecipe(t *testing.T) {
	d := plugintest.DB(t, &RecipeOverviewPlugin{})
	defer func() { _ = d.Close() }()
	if err := (&recipe.RecipePlugin{}).InitSchema(d.DB); err != nil {
		t.Fatalf("recipe InitSchema: %v", err)
	}
	overviewNote := covroOverviewNote(t, d, "Overview")

	_, err := generateGroceryList(d.DB, overviewNote, covroGenParams([]int64{999999}, nil, 8, 1))
	if err == nil || !strings.Contains(err.Error(), "recipe 999999") {
		t.Fatalf("expected unknown-recipe error, got: %v", err)
	}
}

// TestCovro_GenerateGroceryList_ScalingAndDedup covers serving scaling,
// people defaults, ID deduplication and pre-cook factor branches. Failure
// mode prevented: wrong amounts (double-counted duplicates, ignored
// pre-cook servings) landing on grocery lists.
func TestCovro_GenerateGroceryList_ScalingAndDedup(t *testing.T) {
	d := plugintest.DB(t, &RecipeOverviewPlugin{})
	defer func() { _ = d.Close() }()
	if err := (&recipe.RecipePlugin{}).InitSchema(d.DB); err != nil {
		t.Fatalf("recipe InitSchema: %v", err)
	}
	overviewNote := covroOverviewNote(t, d, "Overview")

	t.Run("num people defaults to one when non-positive", func(t *testing.T) {
		noteID := covroRecipeNote(t, d, "Soup")
		if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, amount, unit, metric_validated, sort_order) VALUES (?, 'Water', '100', 'ml', 1, 0)`, noteID); err != nil {
			t.Fatalf("insert: %v", err)
		}
		// No meta row: servings default to 1 → factor = people/1.
		for _, people := range []int{0, -3} {
			result, err := generateGroceryList(d.DB, overviewNote, covroGenParams([]int64{noteID}, nil, 8, people))
			if err != nil {
				t.Fatalf("people=%d: %v", people, err)
			}
			gl := covroExtractList(t, result)
			if gl.NumPeople != 1 {
				t.Fatalf("people=%d: NumPeople = %d, want 1", people, gl.NumPeople)
			}
			if len(gl.Items) != 1 || gl.Items[0].Amount != "100" || gl.Items[0].Unit != "ml" {
				t.Fatalf("people=%d: unexpected items %+v", people, gl.Items)
			}
		}
	})

	t.Run("scales by people over servings", func(t *testing.T) {
		noteID := covroRecipeNote(t, d, "Bread")
		if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, amount, unit, metric_validated, sort_order) VALUES (?, 'Flour', '100', 'g', 1, 0)`, noteID); err != nil {
			t.Fatalf("insert: %v", err)
		}
		if _, err := d.Exec(`INSERT INTO ct_recipe_meta (note_id, servings) VALUES (?, '2')`, noteID); err != nil {
			t.Fatalf("meta: %v", err)
		}
		// 4 people / 2 servings = factor 2 → 200 g.
		result, err := generateGroceryList(d.DB, overviewNote, covroGenParams([]int64{noteID}, nil, 8, 4))
		if err != nil {
			t.Fatalf("generate: %v", err)
		}
		gl := covroExtractList(t, result)
		if len(gl.Items) != 1 || gl.Items[0].Amount != "200" || gl.Items[0].Unit != "g" {
			t.Fatalf("unexpected items: %+v", gl.Items)
		}
	})

	t.Run("comma servings parse", func(t *testing.T) {
		noteID := covroRecipeNote(t, d, "Cake")
		if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, amount, unit, metric_validated, sort_order) VALUES (?, 'Sugar', '90', 'g', 1, 0)`, noteID); err != nil {
			t.Fatalf("insert: %v", err)
		}
		if _, err := d.Exec(`INSERT INTO ct_recipe_meta (note_id, servings) VALUES (?, '2,5')`, noteID); err != nil {
			t.Fatalf("meta: %v", err)
		}
		// 5 people / 2.5 servings = factor 2 → 180 g.
		result, err := generateGroceryList(d.DB, overviewNote, covroGenParams([]int64{noteID}, nil, 8, 5))
		if err != nil {
			t.Fatalf("generate: %v", err)
		}
		gl := covroExtractList(t, result)
		if len(gl.Items) != 1 || gl.Items[0].Amount != "180" || gl.Items[0].Unit != "g" {
			t.Fatalf("unexpected items: %+v", gl.Items)
		}
	})

	t.Run("unparseable servings default to one", func(t *testing.T) {
		noteID := covroRecipeNote(t, d, "Stew")
		if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, amount, unit, metric_validated, sort_order) VALUES (?, 'Beef', '500', 'g', 1, 0)`, noteID); err != nil {
			t.Fatalf("insert: %v", err)
		}
		if _, err := d.Exec(`INSERT INTO ct_recipe_meta (note_id, servings) VALUES (?, 'many')`, noteID); err != nil {
			t.Fatalf("meta: %v", err)
		}
		// servings unparseable → 1 → factor = 2/1 = 2 → 1000 g → 1 kg.
		result, err := generateGroceryList(d.DB, overviewNote, covroGenParams([]int64{noteID}, nil, 8, 2))
		if err != nil {
			t.Fatalf("generate: %v", err)
		}
		gl := covroExtractList(t, result)
		if len(gl.Items) != 1 || gl.Items[0].Amount != "1" || gl.Items[0].Unit != "kg" {
			t.Fatalf("unexpected items: %+v", gl.Items)
		}
	})

	t.Run("duplicate recipe ids are deduplicated", func(t *testing.T) {
		noteID := covroRecipeNote(t, d, "Salad")
		if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, amount, unit, metric_validated, sort_order) VALUES (?, 'Lettuce', '1', 'pcs', 1, 0)`, noteID); err != nil {
			t.Fatalf("insert: %v", err)
		}
		if _, err := d.Exec(`INSERT INTO ct_recipe_meta (note_id, servings) VALUES (?, '1')`, noteID); err != nil {
			t.Fatalf("meta: %v", err)
		}
		result, err := generateGroceryList(d.DB, overviewNote, covroGenParams([]int64{noteID, noteID, noteID}, nil, 8, 1))
		if err != nil {
			t.Fatalf("generate: %v", err)
		}
		gl := covroExtractList(t, result)
		if len(gl.RecipeIDs) != 1 {
			t.Fatalf("expected 1 deduplicated recipe id, got %v", gl.RecipeIDs)
		}
		// Amount must not be triple-counted.
		if len(gl.Items) != 1 || gl.Items[0].Amount != "1" {
			t.Fatalf("duplicate ids inflated amounts: %+v", gl.Items)
		}
	})

	t.Run("pre-cook servings drive the factor", func(t *testing.T) {
		noteID := covroRecipeNote(t, d, "Freezer Chili")
		if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, amount, unit, metric_validated, sort_order) VALUES (?, 'Beans', '100', 'g', 1, 0)`, noteID); err != nil {
			t.Fatalf("insert: %v", err)
		}
		if _, err := d.Exec(`INSERT INTO ct_recipe_meta (note_id, servings, pre_cook_servings) VALUES (?, '2', '8')`, noteID); err != nil {
			t.Fatalf("meta: %v", err)
		}
		// Pre-cook: factor = 8/2 = 4 (independent of num_people=1) → 400 g.
		result, err := generateGroceryList(d.DB, overviewNote, covroGenParams([]int64{noteID}, []int64{noteID}, 8, 1))
		if err != nil {
			t.Fatalf("generate: %v", err)
		}
		gl := covroExtractList(t, result)
		if len(gl.Items) != 1 || gl.Items[0].Amount != "400" || gl.Items[0].Unit != "g" {
			t.Fatalf("unexpected items: %+v", gl.Items)
		}
		if len(gl.RecipeIDs) != 1 {
			t.Fatalf("pre-cook id must not duplicate the recipe: %v", gl.RecipeIDs)
		}
	})

	t.Run("pre-cook without pre-cook servings falls back to people scaling", func(t *testing.T) {
		noteID := covroRecipeNote(t, d, "Plain Chili")
		if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, amount, unit, metric_validated, sort_order) VALUES (?, 'Beans', '100', 'g', 1, 0)`, noteID); err != nil {
			t.Fatalf("insert: %v", err)
		}
		if _, err := d.Exec(`INSERT INTO ct_recipe_meta (note_id, servings, pre_cook_servings) VALUES (?, '2', '')`, noteID); err != nil {
			t.Fatalf("meta: %v", err)
		}
		// preCook=0 → factor = people/servings = 4/2 = 2 → 200 g.
		result, err := generateGroceryList(d.DB, overviewNote, covroGenParams([]int64{noteID}, []int64{noteID}, 8, 4))
		if err != nil {
			t.Fatalf("generate: %v", err)
		}
		gl := covroExtractList(t, result)
		if len(gl.Items) != 1 || gl.Items[0].Amount != "200" || gl.Items[0].Unit != "g" {
			t.Fatalf("unexpected items: %+v", gl.Items)
		}
	})

	t.Run("pre-cook only selection works without recipe ids", func(t *testing.T) {
		noteID := covroRecipeNote(t, d, "Batch Soup")
		if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, amount, unit, metric_validated, sort_order) VALUES (?, 'Stock', '1', 'l', 1, 0)`, noteID); err != nil {
			t.Fatalf("insert: %v", err)
		}
		if _, err := d.Exec(`INSERT INTO ct_recipe_meta (note_id, servings, pre_cook_servings) VALUES (?, '1', '3')`, noteID); err != nil {
			t.Fatalf("meta: %v", err)
		}
		result, err := generateGroceryList(d.DB, overviewNote, covroGenParams(nil, []int64{noteID}, 8, 1))
		if err != nil {
			t.Fatalf("generate: %v", err)
		}
		gl := covroExtractList(t, result)
		// factor = 3/1 = 3 → 3 l.
		if len(gl.Items) != 1 || gl.Items[0].Amount != "3" || gl.Items[0].Unit != "l" {
			t.Fatalf("unexpected items: %+v", gl.Items)
		}
	})
}

// TestCovro_GenerateGroceryList_MergesAcrossRecipes verifies aggregation
// merges equal name+unit across recipes with per-recipe scaling. Failure mode
// prevented: duplicate grocery items for the same ingredient.
func TestCovro_GenerateGroceryList_MergesAcrossRecipes(t *testing.T) {
	d := plugintest.DB(t, &RecipeOverviewPlugin{})
	defer func() { _ = d.Close() }()
	if err := (&recipe.RecipePlugin{}).InitSchema(d.DB); err != nil {
		t.Fatalf("recipe InitSchema: %v", err)
	}
	overviewNote := covroOverviewNote(t, d, "Overview")

	note1 := covroRecipeNote(t, d, "Recipe One")
	note2 := covroRecipeNote(t, d, "Recipe Two")
	if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, amount, unit, metric_validated, sort_order) VALUES (?, 'Rice', '100', 'g', 1, 0)`, note1); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, amount, unit, metric_validated, sort_order) VALUES (?, 'Rice', '50', 'g', 1, 0)`, note2); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if _, err := d.Exec(`INSERT INTO ct_recipe_meta (note_id, servings) VALUES (?, '1'), (?, '2')`, note1, note2); err != nil {
		t.Fatalf("meta: %v", err)
	}
	// people=2: note1 factor 2 → 200 g; note2 factor 1 → 50 g; merged 250 g.
	result, err := generateGroceryList(d.DB, overviewNote, covroGenParams([]int64{note1, note2}, nil, 8, 2))
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	gl := covroExtractList(t, result)
	if len(gl.Items) != 1 {
		t.Fatalf("expected 1 merged item, got %+v", gl.Items)
	}
	if gl.Items[0].Amount != "250" || gl.Items[0].Unit != "g" {
		t.Fatalf("unexpected merged amount: %+v", gl.Items[0])
	}
	if len(gl.RecipeNames) != 2 {
		t.Fatalf("expected 2 recipe names, got %v", gl.RecipeNames)
	}
}

// TestCovro_DeleteGroceryList covers the delete action's branches. Failure
// mode prevented: invalid input deleting wrong rows, or deletes failing
// silently.
func TestCovro_DeleteGroceryList(t *testing.T) {
	d := plugintest.DB(t, &RecipeOverviewPlugin{})
	defer func() { _ = d.Close() }()
	if err := (&recipe.RecipePlugin{}).InitSchema(d.DB); err != nil {
		t.Fatalf("recipe InitSchema: %v", err)
	}
	overviewNote := covroOverviewNote(t, d, "Overview")

	t.Run("invalid params json", func(t *testing.T) {
		_, err := deleteGroceryList(d.DB, overviewNote, json.RawMessage(`{"list_id":`))
		if err == nil || !strings.Contains(err.Error(), "invalid params") {
			t.Fatalf("expected invalid params error, got: %v", err)
		}
	})

	t.Run("missing list id", func(t *testing.T) {
		// nil params fail JSON unmarshalling (delete unmarshals
		// unconditionally, unlike generate).
		if _, err := deleteGroceryList(d.DB, overviewNote, nil); err == nil || !strings.Contains(err.Error(), "invalid params") {
			t.Fatalf("nil params: expected invalid params error, got: %v", err)
		}
		for _, params := range []json.RawMessage{json.RawMessage(`{}`), json.RawMessage(`{"list_id":0}`), json.RawMessage(`{"list_id":-2}`)} {
			_, err := deleteGroceryList(d.DB, overviewNote, params)
			if err == nil || !strings.Contains(err.Error(), "list_id is required") {
				t.Fatalf("params %s: expected list_id error, got: %v", params, err)
			}
		}
	})

	t.Run("deletes list and cascades junction rows", func(t *testing.T) {
		noteID := covroRecipeNote(t, d, "Soup")
		if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, amount, unit, metric_validated, sort_order) VALUES (?, 'Water', '100', 'ml', 1, 0)`, noteID); err != nil {
			t.Fatalf("insert: %v", err)
		}
		result, err := generateGroceryList(d.DB, overviewNote, covroGenParams([]int64{noteID}, nil, 8, 1))
		if err != nil {
			t.Fatalf("generate: %v", err)
		}
		gl := covroExtractList(t, result)

		res, err := deleteGroceryList(d.DB, overviewNote, json.RawMessage(fmt.Sprintf(`{"list_id":%d}`, gl.ID)))
		if err != nil {
			t.Fatalf("deleteGroceryList: %v", err)
		}
		if res.(map[string]any)["deleted"] != true {
			t.Fatalf("expected deleted=true, got %v", res)
		}
		var listCount, junctionCount int
		if err := d.QueryRow(`SELECT COUNT(*) FROM ct_recipe_overview_grocery_lists WHERE id = ?`, gl.ID).Scan(&listCount); err != nil {
			t.Fatalf("count lists: %v", err)
		}
		if err := d.QueryRow(`SELECT COUNT(*) FROM ct_recipe_overview_grocery_list_recipes WHERE grocery_list_id = ?`, gl.ID).Scan(&junctionCount); err != nil {
			t.Fatalf("count junction: %v", err)
		}
		if listCount != 0 || junctionCount != 0 {
			t.Fatalf("expected list and junction rows gone, got list=%d junction=%d", listCount, junctionCount)
		}
	})

	t.Run("deleting nonexistent list still reports deleted", func(t *testing.T) {
		// The DELETE affects zero rows but is not an error; documents the
		// current idempotent-delete contract.
		res, err := deleteGroceryList(d.DB, overviewNote, json.RawMessage(`{"list_id":424242}`))
		if err != nil {
			t.Fatalf("deleteGroceryList: %v", err)
		}
		if res.(map[string]any)["deleted"] != true {
			t.Fatalf("expected deleted=true, got %v", res)
		}
	})
}

// TestCovro_UpdateGroceryList_ErrorPaths covers the update action's
// validation branches. Failure mode prevented: malformed edits corrupting
// stored lists or cross-note updates succeeding.
func TestCovro_UpdateGroceryList_ErrorPaths(t *testing.T) {
	d := plugintest.DB(t, &RecipeOverviewPlugin{})
	defer func() { _ = d.Close() }()
	if err := (&recipe.RecipePlugin{}).InitSchema(d.DB); err != nil {
		t.Fatalf("recipe InitSchema: %v", err)
	}
	overviewNote := covroOverviewNote(t, d, "Overview")
	otherNote := covroOverviewNote(t, d, "Other Overview")

	noteID := covroRecipeNote(t, d, "Pasta")
	if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, amount, unit, metric_validated, sort_order) VALUES (?, 'Pasta', '200', 'g', 1, 0)`, noteID); err != nil {
		t.Fatalf("insert: %v", err)
	}
	generated, err := generateGroceryList(d.DB, overviewNote, covroGenParams([]int64{noteID}, nil, 8, 1))
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	gl := covroExtractList(t, generated)

	cases := map[string]struct {
		noteID  int64
		params  json.RawMessage
		wantErr string
	}{
		"invalid params json": {noteID: overviewNote, params: json.RawMessage(`{"list_id":`), wantErr: "invalid params"},
		"missing list id":     {noteID: overviewNote, params: json.RawMessage(`{"items":[]}`), wantErr: "list_id is required"},
		"negative list id":    {noteID: overviewNote, params: json.RawMessage(`{"list_id":-1,"items":[]}`), wantErr: "list_id is required"},
		"item missing name":   {noteID: overviewNote, params: json.RawMessage(fmt.Sprintf(`{"list_id":%d,"items":[{"name":"","amount":"2"}]}`, gl.ID)), wantErr: "name is required"},
		"list not found":      {noteID: overviewNote, params: json.RawMessage(`{"list_id":999999,"items":[]}`), wantErr: "not found"},
		// Updating through a different overview note must not cross over.
		"wrong overview note": {noteID: otherNote, params: json.RawMessage(fmt.Sprintf(`{"list_id":%d,"items":[{"name":"X"}]}`, gl.ID)), wantErr: "not found"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := updateGroceryList(d.DB, tc.noteID, tc.params)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got: %v", tc.wantErr, err)
			}
		})
	}
}

// TestCovro_UpdateGroceryList_NormalizesItems verifies successful updates
// normalize categories, trim fields, drop empty rows and sort. Failure mode
// prevented: manually edited lists bypassing the normalization generated
// lists get.
func TestCovro_UpdateGroceryList_NormalizesItems(t *testing.T) {
	d := plugintest.DB(t, &RecipeOverviewPlugin{})
	defer func() { _ = d.Close() }()
	if err := (&recipe.RecipePlugin{}).InitSchema(d.DB); err != nil {
		t.Fatalf("recipe InitSchema: %v", err)
	}
	overviewNote := covroOverviewNote(t, d, "Overview")

	noteID := covroRecipeNote(t, d, "Pasta")
	if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, amount, unit, metric_validated, sort_order) VALUES (?, 'Pasta', '200', 'g', 1, 0)`, noteID); err != nil {
		t.Fatalf("insert: %v", err)
	}
	generated, err := generateGroceryList(d.DB, overviewNote, covroGenParams([]int64{noteID}, nil, 8, 1))
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	gl := covroExtractList(t, generated)

	params := json.RawMessage(fmt.Sprintf(`{"list_id":%d,"items":[
		{"name":"  Zucchini ","amount":" 1 ","unit":" pcs ","category":" VEGETABLES "},
		{"name":"Carrot","amount":"2","unit":"pcs","category":"vegetables"},
		{"name":"","amount":"","unit":""},
		{"name":"Mystery","amount":"1","unit":"pcs","category":"not-a-category"}
	]}`, gl.ID))
	result, err := updateGroceryList(d.DB, overviewNote, params)
	if err != nil {
		t.Fatalf("updateGroceryList: %v", err)
	}
	updated := covroExtractList(t, result)
	if len(updated.Items) != 3 {
		t.Fatalf("expected 3 items (empty dropped), got %+v", updated.Items)
	}
	// Sorted: vegetables (Carrot, Zucchini) then other (Mystery).
	if updated.Items[0].Name != "Carrot" || updated.Items[1].Name != "Zucchini" || updated.Items[2].Name != "Mystery" {
		t.Fatalf("unexpected order: %+v", updated.Items)
	}
	if updated.Items[1].Amount != "1" || updated.Items[1].Unit != "pcs" || updated.Items[1].Category != "vegetables" {
		t.Fatalf("item not trimmed/normalized: %+v", updated.Items[1])
	}
	if updated.Items[2].Category != "other" {
		t.Fatalf("unknown category should normalize to other: %+v", updated.Items[2])
	}

	// The stored row must match what the action returned.
	stored, err := loadGroceryListByID(d.DB, overviewNote, gl.ID)
	if err != nil {
		t.Fatalf("loadGroceryListByID: %v", err)
	}
	if len(stored.Items) != 3 || stored.Items[0].Name != "Carrot" {
		t.Fatalf("stored list mismatch: %+v", stored.Items)
	}
}

// TestCovro_ListGroceryLists_Empty covers the empty case on the in-memory
// harness (no lists → no nested query → no deadlock).
func TestCovro_ListGroceryLists_Empty(t *testing.T) {
	d := plugintest.DB(t, &RecipeOverviewPlugin{})
	defer func() { _ = d.Close() }()
	overviewNote := covroOverviewNote(t, d, "Overview")

	result, err := listGroceryLists(d.DB, overviewNote)
	if err != nil {
		t.Fatalf("listGroceryLists: %v", err)
	}
	lists := result.(map[string]any)["lists"].([]GroceryList)
	if len(lists) != 0 {
		t.Fatalf("expected no lists, got %+v", lists)
	}
}

// TestCovro_ListGroceryLists_WithLists covers list loading with items and
// recipe IDs. Uses the file-backed DB because the function runs a nested
// query while iterating list rows (see covroFileDB).
func TestCovro_ListGroceryLists_WithLists(t *testing.T) {
	d := covroFileDB(t)
	overviewNote := covroOverviewNote(t, d, "Overview")

	noteID := covroRecipeNote(t, d, "Soup")
	if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, amount, unit, metric_validated, sort_order) VALUES (?, 'Water', '100', 'ml', 1, 0)`, noteID); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if _, err := generateGroceryList(d.DB, overviewNote, covroGenParams([]int64{noteID}, nil, 8, 2)); err != nil {
		t.Fatalf("generate: %v", err)
	}

	result, err := listGroceryLists(d.DB, overviewNote)
	if err != nil {
		t.Fatalf("listGroceryLists: %v", err)
	}
	lists := result.(map[string]any)["lists"].([]GroceryList)
	if len(lists) != 1 {
		t.Fatalf("expected 1 list, got %d", len(lists))
	}
	gl := lists[0]
	if gl.NumPeople != 2 || gl.NumDays != 8 {
		t.Fatalf("unexpected list meta: %+v", gl)
	}
	if len(gl.Items) != 1 || gl.Items[0].Name != "Water" || gl.Items[0].Amount != "200" || gl.Items[0].Unit != "ml" {
		t.Fatalf("unexpected items: %+v", gl.Items)
	}
	if len(gl.RecipeIDs) != 1 || gl.RecipeIDs[0] != noteID {
		t.Fatalf("unexpected recipe ids: %v", gl.RecipeIDs)
	}
	if gl.GeneratedAt == "" {
		t.Fatal("expected generated_at to be populated")
	}
}

// TestCovro_ListGroceryLists_CorruptItemsJSON verifies corrupt stored JSON
// surfaces an error. The unmarshal failure happens before the nested recipe
// query, so the in-memory harness is safe here.
func TestCovro_ListGroceryLists_CorruptItemsJSON(t *testing.T) {
	d := plugintest.DB(t, &RecipeOverviewPlugin{})
	defer func() { _ = d.Close() }()
	overviewNote := covroOverviewNote(t, d, "Overview")
	if _, err := d.Exec(`INSERT INTO ct_recipe_overview_grocery_lists (note_id, num_days, num_people, items_json) VALUES (?, 8, 1, '{broken')`, overviewNote); err != nil {
		t.Fatalf("insert: %v", err)
	}
	_, err := listGroceryLists(d.DB, overviewNote)
	if err == nil || !strings.Contains(err.Error(), "unmarshal items") {
		t.Fatalf("expected unmarshal error, got: %v", err)
	}
}

// TestCovro_LoadGroceryListByID_ErrorPaths covers the loader's error
// branches. Failure mode prevented: missing/corrupt lists crashing print or
// update actions instead of returning errors.
func TestCovro_LoadGroceryListByID_ErrorPaths(t *testing.T) {
	d := plugintest.DB(t, &RecipeOverviewPlugin{})
	defer func() { _ = d.Close() }()
	overviewNote := covroOverviewNote(t, d, "Overview")
	otherNote := covroOverviewNote(t, d, "Other")

	t.Run("not found", func(t *testing.T) {
		_, err := loadGroceryListByID(d.DB, overviewNote, 999999)
		if err == nil {
			t.Fatal("expected not-found error")
		}
	})

	t.Run("note filter excludes other notes lists", func(t *testing.T) {
		res, err := d.Exec(`INSERT INTO ct_recipe_overview_grocery_lists (note_id, num_days, num_people, items_json) VALUES (?, 8, 1, '[]')`, overviewNote)
		if err != nil {
			t.Fatalf("insert: %v", err)
		}
		listID, _ := res.LastInsertId()
		// noteID > 0 adds the note filter; the list belongs to another note.
		if _, err := loadGroceryListByID(d.DB, otherNote, listID); err == nil {
			t.Fatal("expected note-filtered lookup to fail")
		}
		// noteID = 0 disables the filter and finds it.
		if _, err := loadGroceryListByID(d.DB, 0, listID); err != nil {
			t.Fatalf("unfiltered lookup: %v", err)
		}
	})

	t.Run("corrupt items json", func(t *testing.T) {
		res, err := d.Exec(`INSERT INTO ct_recipe_overview_grocery_lists (note_id, num_days, num_people, items_json) VALUES (?, 8, 1, '{broken')`, overviewNote)
		if err != nil {
			t.Fatalf("insert: %v", err)
		}
		listID, _ := res.LastInsertId()
		_, err = loadGroceryListByID(d.DB, overviewNote, listID)
		if err == nil || !strings.Contains(err.Error(), "unmarshal items") {
			t.Fatalf("expected unmarshal error, got: %v", err)
		}
	})
}

// TestCovro_HandleAction_Dispatch covers the overview action dispatcher.
// Failure mode prevented: unknown actions or missing databases panicking
// instead of returning catchable errors.
func TestCovro_HandleAction_Dispatch(t *testing.T) {
	plugin := &RecipeOverviewPlugin{}
	ctx := context.Background()

	t.Run("unknown action wraps ErrUnknownAction", func(t *testing.T) {
		_, err := plugin.HandleAction(ctx, nil, 0, 0, "does_not_exist", nil)
		if !errors.Is(err, notetype.ErrUnknownAction) {
			t.Fatalf("expected ErrUnknownAction, got: %v", err)
		}
	})

	for _, action := range []string{"print_grocery_list", "update_grocery_list"} {
		t.Run(action+" requires db", func(t *testing.T) {
			_, err := plugin.HandleAction(ctx, nil, 0, 0, action, nil)
			if err == nil || !strings.Contains(err.Error(), "no database") {
				t.Fatalf("expected no-database error, got: %v", err)
			}
		})
	}

	t.Run("generate dispatches", func(t *testing.T) {
		d := plugintest.DB(t, &RecipeOverviewPlugin{})
		defer func() { _ = d.Close() }()
		overviewNote := covroOverviewNote(t, d, "Overview")
		// No recipes selected → the generate validation error proves dispatch.
		_, err := plugin.HandleAction(ctx, d.DB, 0, overviewNote, "generate_grocery_list", json.RawMessage(`{}`))
		if err == nil || !strings.Contains(err.Error(), "at least one recipe") {
			t.Fatalf("expected generate validation error, got: %v", err)
		}
	})

	t.Run("delete dispatches", func(t *testing.T) {
		d := plugintest.DB(t, &RecipeOverviewPlugin{})
		defer func() { _ = d.Close() }()
		_, err := plugin.HandleAction(ctx, d.DB, 0, 0, "delete_grocery_list", json.RawMessage(`{}`))
		if err == nil || !strings.Contains(err.Error(), "list_id is required") {
			t.Fatalf("expected delete validation error, got: %v", err)
		}
	})

	t.Run("list dispatches", func(t *testing.T) {
		d := plugintest.DB(t, &RecipeOverviewPlugin{})
		defer func() { _ = d.Close() }()
		overviewNote := covroOverviewNote(t, d, "Overview")
		result, err := plugin.HandleAction(ctx, d.DB, 0, overviewNote, "list_grocery_lists", nil)
		if err != nil {
			t.Fatalf("list_grocery_lists: %v", err)
		}
		if _, ok := result.(map[string]any)["lists"]; !ok {
			t.Fatalf("expected lists key, got %v", result)
		}
	})

	t.Run("update dispatches", func(t *testing.T) {
		d := plugintest.DB(t, &RecipeOverviewPlugin{})
		defer func() { _ = d.Close() }()
		_, err := plugin.HandleAction(ctx, d.DB, 0, 0, "update_grocery_list", json.RawMessage(`{}`))
		if err == nil || !strings.Contains(err.Error(), "list_id is required") {
			t.Fatalf("expected update validation error, got: %v", err)
		}
	})
}
