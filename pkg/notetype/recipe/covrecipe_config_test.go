package recipe

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/pkg/notetype"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
)

// TestCovrecipe_ValidateConfig_Branches exercises the uncovered ValidateConfig
// branches: empty payload, malformed JSON, rating bounds, blank ingredient
// names, metric/non-metric unit validation and the comma decimal separator.
// Failure mode prevented: invalid configs silently persisting bad units or
// out-of-range ratings that break grocery-list aggregation downstream.
func TestCovrecipe_ValidateConfig_Branches(t *testing.T) {
	plugin := &RecipePlugin{}
	cases := map[string]struct {
		payload string
		wantErr string // empty means the config must be accepted
	}{
		// Empty payload is explicitly optional and must be accepted.
		"empty payload": {payload: ``},
		// Boundary ratings 0 and 10 are valid; only outside [0,10] fails.
		"rating lower bound 0":  {payload: `{"ingredients":[],"rating":0}`},
		"rating upper bound 10": {payload: `{"ingredients":[],"rating":10}`},
		"rating below zero":     {payload: `{"ingredients":[],"rating":-1}`, wantErr: "rating"},
		"rating above ten":      {payload: `{"ingredients":[],"rating":11}`, wantErr: "rating"},
		// Malformed JSON must be rejected, not silently stored.
		"malformed json": {payload: `{"ingredients":[`, wantErr: "invalid payload"},
		// A whitespace-only ingredient name must be rejected (TrimSpace check).
		"blank ingredient name":   {payload: `{"ingredients":[{"name":"   "}]}`, wantErr: "name is required"},
		"missing ingredient name": {payload: `{"ingredients":[{"amount":"2","unit":"g"}]}`, wantErr: "name is required"},
		// Amount without a valid unit is rejected; unit is validated whenever
		// amount OR unit is set.
		"amount with invalid unit": {payload: `{"ingredients":[{"name":"Flour","amount":"2","unit":"cups"}]}`, wantErr: "not a valid metric unit"},
		"unit without amount":      {payload: `{"ingredients":[{"name":"Flour","unit":"stone"}]}`, wantErr: "not a valid metric unit"},
		"amount without unit":      {payload: `{"ingredients":[{"name":"Flour","amount":"2"}]}`, wantErr: "not a valid metric unit"},
		// Comma decimal separators break numeric parsing later on.
		"comma decimal amount": {payload: `{"ingredients":[{"name":"Flour","amount":"1,5","unit":"kg"}]}`, wantErr: "comma"},
		// Non-metric units are validated whenever non-metric amount OR unit is set.
		"invalid non-metric unit":        {payload: `{"ingredients":[{"name":"Sugar","non_metric_amount":"1","non_metric_unit":"pinch"}]}`, wantErr: "non-metric unit"},
		"non-metric unit without amount": {payload: `{"ingredients":[{"name":"Sugar","non_metric_unit":"pinch"}]}`, wantErr: "non-metric unit"},
		// Valid combinations that must keep passing.
		"name only ingredient":       {payload: `{"ingredients":[{"name":"Salt"}]}`},
		"valid metric amount":        {payload: `{"ingredients":[{"name":"Flour","amount":"2","unit":"kg"}]}`},
		"valid non-metric amount":    {payload: `{"ingredients":[{"name":"Sugar","non_metric_amount":"1","non_metric_unit":"teaspoon"}]}`},
		"all valid units":            {payload: `{"ingredients":[{"name":"A","amount":"1","unit":"mg"},{"name":"B","amount":"1","unit":"g"},{"name":"C","amount":"1","unit":"kg"},{"name":"D","amount":"1","unit":"ml"},{"name":"E","amount":"1","unit":"l"},{"name":"F","amount":"1","unit":"pcs"}]}`},
		"all valid non-metric units": {payload: `{"ingredients":[{"name":"A","non_metric_amount":"1","non_metric_unit":"teaspoon"},{"name":"B","non_metric_amount":"1","non_metric_unit":"tablespoon"},{"name":"C","non_metric_amount":"1","non_metric_unit":"cup"}]}`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := plugin.ValidateConfig(json.RawMessage(tc.payload))
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("expected config to be accepted, got: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got: %v", tc.wantErr, err)
			}
		})
	}
}

// TestCovrecipe_SaveConfig_EmptyAndInvalid verifies SaveConfig's early
// returns. Failure mode prevented: empty/invalid configs corrupting existing
// rows or panicking instead of returning errors.
func TestCovrecipe_SaveConfig_EmptyAndInvalid(t *testing.T) {
	d := plugintest.DB(t, &RecipePlugin{})
	defer func() { _ = d.Close() }()
	noteID := plugintest.CreateNote(t, d, "Recipe", &RecipePlugin{})
	plugin := &RecipePlugin{}

	// Empty config must be a no-op success.
	tx, err := d.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := plugin.SaveConfig(context.Background(), tx, 0, noteID, json.RawMessage(``)); err != nil {
		t.Fatalf("empty config should be accepted, got: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback: %v", err)
	}

	// Malformed JSON must surface an error, not a silent partial write.
	tx, err = d.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	err = plugin.SaveConfig(context.Background(), tx, 0, noteID, json.RawMessage(`{"ingredients":[`))
	_ = tx.Rollback()
	if err == nil {
		t.Fatal("expected malformed JSON to fail SaveConfig")
	}
	if !strings.Contains(err.Error(), "unmarshal") {
		t.Fatalf("expected unmarshal error, got: %v", err)
	}
}

// TestCovrecipe_SaveConfig_TrimsAndNormalizes verifies that SaveConfig trims
// whitespace and normalizes grocery categories on write. Failure mode
// prevented: untrimmed/differently-cased categories fragmenting grocery-list
// aggregation groups.
func TestCovrecipe_SaveConfig_TrimsAndNormalizes(t *testing.T) {
	d := plugintest.DB(t, &RecipePlugin{})
	defer func() { _ = d.Close() }()
	noteID := plugintest.CreateNote(t, d, "Recipe", &RecipePlugin{})
	plugin := &RecipePlugin{}

	cfg := json.RawMessage(`{"ingredients":[{"name":"  Milk  ","prepare":"  cold ","amount":" 1 ","unit":" l ","grocery_category":"  DAIRY "},{"name":"Mystery","grocery_category":"not-a-category"}],"servings":" 4 ","freezable":true,"ingredient_order_manual":true}`)
	tx, err := d.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := plugin.SaveConfig(context.Background(), tx, 0, noteID, cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	rows, err := d.Query(`SELECT name, prepare, amount, unit, grocery_category FROM ct_recipe_ingredients WHERE note_id = ? ORDER BY sort_order`, noteID)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer func() { _ = rows.Close() }()
	type row struct {
		name, prepare, amount, unit, category string
	}
	var got []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.name, &r.prepare, &r.amount, &r.unit, &r.category); err != nil {
			t.Fatalf("scan: %v", err)
		}
		got = append(got, r)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 ingredients, got %d", len(got))
	}
	if got[0] != (row{name: "Milk", prepare: "cold", amount: "1", unit: "l", category: "dairy"}) {
		t.Fatalf("expected trimmed+normalized first row, got %+v", got[0])
	}
	if got[1].category != OtherIngredientCategory {
		t.Fatalf("unknown category should normalize to %q, got %q", OtherIngredientCategory, got[1].category)
	}

	var servings string
	var freezable, manual int
	if err := d.QueryRow(`SELECT servings, freezable, ingredient_order_manual FROM ct_recipe_meta WHERE note_id = ?`, noteID).Scan(&servings, &freezable, &manual); err != nil {
		t.Fatalf("query meta: %v", err)
	}
	if servings != "4" || freezable != 1 || manual != 1 {
		t.Fatalf("meta not persisted trimmed: servings=%q freezable=%d manual=%d", servings, freezable, manual)
	}
}

// TestCovrecipe_SaveConfig_ReplacesIngredients verifies the delete+insert
// upsert convention: re-saving must replace old rows, not append. Failure
// mode prevented: stale ingredients duplicating across saves and inflating
// grocery lists.
func TestCovrecipe_SaveConfig_ReplacesIngredients(t *testing.T) {
	d := plugintest.DB(t, &RecipePlugin{})
	defer func() { _ = d.Close() }()
	noteID := plugintest.CreateNote(t, d, "Recipe", &RecipePlugin{})
	plugin := &RecipePlugin{}

	save := func(cfg string) {
		t.Helper()
		tx, err := d.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback() }()
		if err := plugin.SaveConfig(context.Background(), tx, 0, noteID, json.RawMessage(cfg)); err != nil {
			t.Fatalf("SaveConfig: %v", err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("commit: %v", err)
		}
	}
	save(`{"ingredients":[{"name":"A"},{"name":"B"}],"servings":"2","rating":3}`)
	save(`{"ingredients":[{"name":"C"}],"servings":"6","rating":9}`)

	var names []string
	rows, err := d.Query(`SELECT name FROM ct_recipe_ingredients WHERE note_id = ?`, noteID)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatalf("scan: %v", err)
		}
		names = append(names, n)
	}
	if len(names) != 1 || names[0] != "C" {
		t.Fatalf("expected ingredients to be replaced with [C], got %v", names)
	}

	// Meta upsert must keep a single row with the latest values.
	var count int
	if err := d.QueryRow(`SELECT COUNT(*) FROM ct_recipe_meta WHERE note_id = ?`, noteID).Scan(&count); err != nil {
		t.Fatalf("count meta: %v", err)
	}
	if count != 1 {
		t.Fatalf("expected exactly 1 meta row, got %d", count)
	}
	var servings string
	var rating int
	if err := d.QueryRow(`SELECT servings, rating FROM ct_recipe_meta WHERE note_id = ?`, noteID).Scan(&servings, &rating); err != nil {
		t.Fatalf("query meta: %v", err)
	}
	if servings != "6" || rating != 9 {
		t.Fatalf("expected updated meta servings=6 rating=9, got %q/%d", servings, rating)
	}
}

// TestCovrecipe_SaveConfig_DatabaseErrors forces the delete/insert/upsert
// error branches by breaking the schema after InitSchema. Failure mode
// prevented: database errors being swallowed and reported as success.
func TestCovrecipe_SaveConfig_DatabaseErrors(t *testing.T) {
	ctx := context.Background()
	plugin := &RecipePlugin{}

	t.Run("delete old ingredients fails", func(t *testing.T) {
		d := plugintest.DB(t, &RecipePlugin{})
		defer func() { _ = d.Close() }()
		noteID := plugintest.CreateNote(t, d, "Recipe", &RecipePlugin{})
		if _, err := d.Exec(`DROP TABLE ct_recipe_ingredients`); err != nil {
			t.Fatalf("drop: %v", err)
		}
		tx, err := d.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback() }()
		err = plugin.SaveConfig(ctx, tx, 0, noteID, json.RawMessage(`{"ingredients":[{"name":"A"}]}`))
		if err == nil || !strings.Contains(err.Error(), "delete old ingredients") {
			t.Fatalf("expected delete error, got: %v", err)
		}
	})

	t.Run("insert ingredient fails", func(t *testing.T) {
		d := plugintest.DB(t, &RecipePlugin{})
		defer func() { _ = d.Close() }()
		noteID := plugintest.CreateNote(t, d, "Recipe", &RecipePlugin{})
		// Replace the table with one missing the inserted columns so the
		// DELETE succeeds but the INSERT fails.
		if _, err := d.Exec(`DROP TABLE ct_recipe_ingredients`); err != nil {
			t.Fatalf("drop: %v", err)
		}
		if _, err := d.Exec(`CREATE TABLE ct_recipe_ingredients (id INTEGER PRIMARY KEY, note_id INTEGER)`); err != nil {
			t.Fatalf("recreate: %v", err)
		}
		tx, err := d.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback() }()
		err = plugin.SaveConfig(ctx, tx, 0, noteID, json.RawMessage(`{"ingredients":[{"name":"A"}]}`))
		if err == nil || !strings.Contains(err.Error(), "insert ingredient") {
			t.Fatalf("expected insert error, got: %v", err)
		}
	})

	t.Run("upsert meta fails", func(t *testing.T) {
		d := plugintest.DB(t, &RecipePlugin{})
		defer func() { _ = d.Close() }()
		noteID := plugintest.CreateNote(t, d, "Recipe", &RecipePlugin{})
		if _, err := d.Exec(`DROP TABLE ct_recipe_meta`); err != nil {
			t.Fatalf("drop: %v", err)
		}
		tx, err := d.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback() }()
		err = plugin.SaveConfig(ctx, tx, 0, noteID, json.RawMessage(`{"ingredients":[]}`))
		if err == nil || !strings.Contains(err.Error(), "upsert meta") {
			t.Fatalf("expected upsert meta error, got: %v", err)
		}
	})
}

// TestCovrecipe_LoadConfig_NoMetaRow verifies LoadConfig tolerates a missing
// meta row (sql.ErrNoRows) and returns zero-value metadata. Failure mode
// prevented: fresh recipe notes (ingredients only) failing to load.
func TestCovrecipe_LoadConfig_NoMetaRow(t *testing.T) {
	d := plugintest.DB(t, &RecipePlugin{})
	defer func() { _ = d.Close() }()
	noteID := plugintest.CreateNote(t, d, "Recipe", &RecipePlugin{})
	if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, amount, unit, sort_order) VALUES (?, 'Eggs', '3', 'pcs', 0)`, noteID); err != nil {
		t.Fatalf("insert: %v", err)
	}

	cfg, err := (&RecipePlugin{}).LoadConfig(context.Background(), d.DB, 0, noteID)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	var payload Payload
	if err := json.Unmarshal(cfg, &payload); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(payload.Ingredients) != 1 || payload.Ingredients[0].Name != "Eggs" {
		t.Fatalf("expected 1 ingredient, got %+v", payload.Ingredients)
	}
	if payload.Servings != "" || payload.Rating != 0 || payload.Freezable || payload.IngredientOrderManual {
		t.Fatalf("expected zero-value meta, got %+v", payload)
	}
}

// TestCovrecipe_LoadConfig_NormalizesStoredCategory verifies that legacy or
// hand-edited rows with invalid categories are normalized on read. Failure
// mode prevented: invalid categories breaking category-ordered sorting.
func TestCovrecipe_LoadConfig_NormalizesStoredCategory(t *testing.T) {
	d := plugintest.DB(t, &RecipePlugin{})
	defer func() { _ = d.Close() }()
	noteID := plugintest.CreateNote(t, d, "Recipe", &RecipePlugin{})
	if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, grocery_category, sort_order) VALUES (?, 'Mystery', 'not-a-category', 0)`, noteID); err != nil {
		t.Fatalf("insert: %v", err)
	}

	cfg, err := (&RecipePlugin{}).LoadConfig(context.Background(), d.DB, 0, noteID)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	var payload Payload
	if err := json.Unmarshal(cfg, &payload); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if payload.Ingredients[0].GroceryCategory != OtherIngredientCategory {
		t.Fatalf("expected category normalized to %q, got %q", OtherIngredientCategory, payload.Ingredients[0].GroceryCategory)
	}
}

// TestCovrecipe_LoadConfig_DatabaseErrors forces the ingredient-query and
// meta-query error branches. Failure mode prevented: schema drift surfacing
// as silent empty configs instead of errors.
func TestCovrecipe_LoadConfig_DatabaseErrors(t *testing.T) {
	plugin := &RecipePlugin{}
	ctx := context.Background()

	t.Run("ingredients query fails", func(t *testing.T) {
		d := plugintest.DB(t, &RecipePlugin{})
		defer func() { _ = d.Close() }()
		noteID := plugintest.CreateNote(t, d, "Recipe", &RecipePlugin{})
		if _, err := d.Exec(`DROP TABLE ct_recipe_ingredients`); err != nil {
			t.Fatalf("drop: %v", err)
		}
		_, err := plugin.LoadConfig(ctx, d.DB, 0, noteID)
		if err == nil || !strings.Contains(err.Error(), "load ingredients") {
			t.Fatalf("expected load ingredients error, got: %v", err)
		}
	})

	t.Run("meta query fails", func(t *testing.T) {
		d := plugintest.DB(t, &RecipePlugin{})
		defer func() { _ = d.Close() }()
		noteID := plugintest.CreateNote(t, d, "Recipe", &RecipePlugin{})
		if _, err := d.Exec(`DROP TABLE ct_recipe_meta`); err != nil {
			t.Fatalf("drop: %v", err)
		}
		_, err := plugin.LoadConfig(ctx, d.DB, 0, noteID)
		if err == nil || !strings.Contains(err.Error(), "load meta") {
			t.Fatalf("expected load meta error, got: %v", err)
		}
	})
}

// TestCovrecipe_SortRecipeIngredients_TieBreaks covers the comparator
// tie-break branches (equal sort order, equal names) that the happy-path
// tests never reach. Failure mode prevented: nondeterministic ingredient
// ordering for rows with identical sort keys.
func TestCovrecipe_SortRecipeIngredients_TieBreaks(t *testing.T) {
	t.Run("manual order ties break by ID then name", func(t *testing.T) {
		ings := []IngredientRow{
			{ID: 3, Name: "b", SortOrder: 1},
			{ID: 1, Name: "z", SortOrder: 1},
			{ID: 2, Name: "a", SortOrder: 1},
		}
		sortRecipeIngredients(ings, true)
		// Same SortOrder → lowest ID first.
		if ings[0].ID != 1 || ings[1].ID != 2 || ings[2].ID != 3 {
			t.Fatalf("expected ID tie-break order [1 2 3], got [%d %d %d]", ings[0].ID, ings[1].ID, ings[2].ID)
		}
	})

	t.Run("manual order identical IDs fall back to name", func(t *testing.T) {
		ings := []IngredientRow{
			{ID: 1, Name: "Beta", SortOrder: 0},
			{ID: 1, Name: "alpha", SortOrder: 0},
		}
		sortRecipeIngredients(ings, true)
		if ings[0].Name != "alpha" {
			t.Fatalf("expected normalized-name tie-break, got %q first", ings[0].Name)
		}
	})

	t.Run("automatic order ties break by sort order then ID", func(t *testing.T) {
		ings := []IngredientRow{
			{ID: 5, Name: "Milk", GroceryCategory: "dairy", SortOrder: 2},
			{ID: 4, Name: "milk", GroceryCategory: "dairy", SortOrder: 1},
			{ID: 6, Name: "Milk", GroceryCategory: "dairy", SortOrder: 1},
		}
		sortRecipeIngredients(ings, false)
		// Same category + same normalized name → SortOrder, then ID.
		if ings[0].ID != 4 || ings[1].ID != 6 || ings[2].ID != 5 {
			t.Fatalf("expected order [4 6 5], got [%d %d %d]", ings[0].ID, ings[1].ID, ings[2].ID)
		}
	})

	t.Run("fewer than two ingredients is a no-op", func(t *testing.T) {
		ings := []IngredientRow{{ID: 1, Name: "Solo"}}
		sortRecipeIngredients(ings, false)
		sortRecipeIngredients(ings, true)
		if ings[0].Name != "Solo" {
			t.Fatalf("single ingredient changed: %+v", ings[0])
		}
		var empty []IngredientRow
		sortRecipeIngredients(empty, false) // must not panic
	})
}

// TestCovrecipe_InitSchema_DatabaseError verifies InitSchema surfaces
// database errors instead of panicking. Failure mode prevented: schema
// setup failures at startup going unnoticed.
func TestCovrecipe_InitSchema_DatabaseError(t *testing.T) {
	d := plugintest.DB(t, &RecipePlugin{})
	if err := d.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := (&RecipePlugin{}).InitSchema(d.DB); err == nil {
		t.Fatal("expected InitSchema on a closed database to fail")
	}
}

// TestCovrecipe_InitSchema_ConflictingView forces the second schema Exec
// (ct_recipe_meta + its index) to fail via a conflicting view name. Failure
// mode prevented: partial schema installation being reported as success.
func TestCovrecipe_InitSchema_ConflictingView(t *testing.T) {
	d := plugintest.DB(t, &RecipePlugin{})
	defer func() { _ = d.Close() }()
	if _, err := d.Exec(`DROP TABLE ct_recipe_meta`); err != nil {
		t.Fatalf("drop: %v", err)
	}
	if _, err := d.Exec(`CREATE VIEW ct_recipe_meta AS SELECT 1 AS id`); err != nil {
		t.Fatalf("create view: %v", err)
	}
	if err := (&RecipePlugin{}).InitSchema(d.DB); err == nil {
		t.Fatal("expected InitSchema to fail with a conflicting view")
	}
}

// TestCovrecipe_HandleAction_Dispatch covers the action dispatcher's error
// branches. Failure mode prevented: unknown actions or missing databases
// panicking instead of returning catchable errors.
func TestCovrecipe_HandleAction_Dispatch(t *testing.T) {
	plugin := &RecipePlugin{}
	ctx := context.Background()

	t.Run("unknown action wraps ErrUnknownAction", func(t *testing.T) {
		_, err := plugin.HandleAction(ctx, nil, 0, 0, "does_not_exist", nil)
		if !errors.Is(err, notetype.ErrUnknownAction) {
			t.Fatalf("expected ErrUnknownAction, got: %v", err)
		}
	})

	for _, action := range []string{"print_recipe", "import_recipes_json"} {
		t.Run(action+" requires db", func(t *testing.T) {
			_, err := plugin.HandleAction(ctx, nil, 0, 0, action, nil)
			if err == nil || !strings.Contains(err.Error(), "no database") {
				t.Fatalf("expected no-database error, got: %v", err)
			}
		})
	}
}
