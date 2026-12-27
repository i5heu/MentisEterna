package recipe

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/pkg/notetype"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
)

// covrecipeImportParams builds the action params for import_recipes_json.
func covrecipeImportParams(t *testing.T, importJSON string) json.RawMessage {
	t.Helper()
	params, err := json.Marshal(map[string]any{"import_json": importJSON})
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	return params
}

// covrecipeRequireBadRequest asserts the error is a *notetype.BadRequestError
// (the 400-class error the server maps to a client mistake). Failure mode
// prevented: caller input errors surfacing as 500s.
func covrecipeRequireBadRequest(t *testing.T, err error, wantSubstr string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected BadRequestError containing %q, got nil", wantSubstr)
	}
	var badReq *notetype.BadRequestError
	if !errors.As(err, &badReq) {
		t.Fatalf("expected *notetype.BadRequestError, got %T: %v", err, err)
	}
	if wantSubstr != "" && !strings.Contains(err.Error(), wantSubstr) {
		t.Fatalf("expected error containing %q, got: %v", wantSubstr, err)
	}
}

// TestCovrecipe_ImportRecipesJSON_RequestErrors covers the import action's
// request-validation branches. Failure mode prevented: malformed import
// documents partially modifying notes instead of being rejected up front.
func TestCovrecipe_ImportRecipesJSON_RequestErrors(t *testing.T) {
	ctx := context.Background()
	plugin := &RecipePlugin{}

	cases := map[string]struct {
		params     json.RawMessage
		wantSubstr string
	}{
		// Invalid params JSON must be a bad request, not a panic.
		"invalid params json":    {params: json.RawMessage(`{"import_json":`), wantSubstr: "invalid JSON"},
		"empty import json":      {params: json.RawMessage(`{}`), wantSubstr: "Paste a JSON document"},
		"whitespace import json": {params: covrecipeImportParams(t, "   "), wantSubstr: "Paste a JSON document"},
		// Syntax errors get a helpful position-bearing message.
		"syntax error": {params: covrecipeImportParams(t, `{"recipes":[`), wantSubstr: "invalid near character"},
		// Valid JSON of the wrong shape hits the generic helpful-error branch.
		"json string doc":         {params: covrecipeImportParams(t, `"just a string"`), wantSubstr: "not valid JSON"},
		"missing recipes":         {params: covrecipeImportParams(t, `{"foo":1}`), wantSubstr: "non-empty recipes array"},
		"recipes not array":       {params: covrecipeImportParams(t, `{"recipes":{}}`), wantSubstr: "non-empty recipes array"},
		"recipes empty":           {params: covrecipeImportParams(t, `{"recipes":[]}`), wantSubstr: "non-empty recipes array"},
		"recipe not object":       {params: covrecipeImportParams(t, `{"recipes":[42]}`), wantSubstr: "must be a JSON object"},
		"recipe empty":            {params: covrecipeImportParams(t, `{"recipes":[{}]}`), wantSubstr: "is empty"},
		"ingredients not array":   {params: covrecipeImportParams(t, `{"recipes":[{"title":"T","ingredients":{}}]}`), wantSubstr: "ingredients must be an array"},
		"ingredient not object":   {params: covrecipeImportParams(t, `{"recipes":[{"title":"T","ingredients":[7]}]}`), wantSubstr: "must be an object"},
		"ingredient missing name": {params: covrecipeImportParams(t, `{"recipes":[{"title":"T","ingredients":[{"amount":"2"}]}]}`), wantSubstr: "missing a name"},
		"rating not integer":      {params: covrecipeImportParams(t, `{"recipes":[{"title":"T","rating":"high"}]}`), wantSubstr: "rating must be an integer"},
		"rating bool":             {params: covrecipeImportParams(t, `{"recipes":[{"title":"T","rating":true}]}`), wantSubstr: "rating must be an integer"},
		"rating out of range":     {params: covrecipeImportParams(t, `{"recipes":[{"title":"T","rating":42}]}`), wantSubstr: "rating"},
		"ingredient invalid unit": {params: covrecipeImportParams(t, `{"recipes":[{"title":"T","ingredients":[{"name":"A","amount":"1","unit":"stone"}]}]}`), wantSubstr: "Recipe 1"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			d := plugintest.DB(t, &RecipePlugin{})
			defer func() { _ = d.Close() }()
			noteID := plugintest.CreateNote(t, d, "Target", &RecipePlugin{})
			_, err := plugin.HandleAction(ctx, d.DB, 0, noteID, "import_recipes_json", tc.params)
			covrecipeRequireBadRequest(t, err, tc.wantSubstr)
		})
	}
}

// TestCovrecipe_ImportRecipesJSON_MissingTargetNote verifies the import
// fails cleanly when the target note does not exist. Failure mode prevented:
// imports into deleted notes silently succeeding without persisting anything.
func TestCovrecipe_ImportRecipesJSON_MissingTargetNote(t *testing.T) {
	d := plugintest.DB(t, &RecipePlugin{})
	defer func() { _ = d.Close() }()
	plugin := &RecipePlugin{}
	params := covrecipeImportParams(t, `{"recipes":[{"title":"T"}]}`)
	_, err := plugin.HandleAction(context.Background(), d.DB, 0, 999999, "import_recipes_json", params)
	if err == nil || !strings.Contains(err.Error(), "load target note") {
		t.Fatalf("expected load target note error, got: %v", err)
	}
}

// TestCovrecipe_ImportRecipesJSON_PrimaryTitleFallback verifies that a
// primary recipe without a title keeps the target note's current title, and
// that a single-recipe import creates no additional notes. Failure mode
// prevented: imports blanking out existing note titles.
func TestCovrecipe_ImportRecipesJSON_PrimaryTitleFallback(t *testing.T) {
	d := plugintest.DB(t, &RecipePlugin{})
	defer func() { _ = d.Close() }()
	noteID := plugintest.CreateNote(t, d, "Original Title", &RecipePlugin{})
	plugin := &RecipePlugin{}

	// Primary recipe has a body (content) but no title.
	params := covrecipeImportParams(t, `{"recipes":[{"body":"New body","ingredients":[{"name":"Salt","amount":"1","unit":"pcs"}]}]}`)
	result, err := plugin.HandleAction(context.Background(), d.DB, 0, noteID, "import_recipes_json", params)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	out, ok := result.(importRecipesJSONResult)
	if !ok {
		t.Fatalf("expected importRecipesJSONResult, got %T", result)
	}
	if out.ImportedCount != 1 || len(out.CreatedNoteIDs) != 0 {
		t.Fatalf("expected 1 imported / 0 created, got %+v", out)
	}

	var title string
	if err := d.QueryRow(`SELECT title FROM notes WHERE id = ?`, noteID).Scan(&title); err != nil {
		t.Fatalf("query title: %v", err)
	}
	if title != "Original Title" {
		t.Fatalf("expected title preserved as %q, got %q", "Original Title", title)
	}
}

// TestCovrecipe_ImportRecipesJSON_NoParent verifies created notes get a NULL
// parent when the target note has no parent (nullableParentID invalid
// branch). Failure mode prevented: imports under root notes failing on a
// NOT-NULL parent constraint or attaching to the wrong parent.
func TestCovrecipe_ImportRecipesJSON_NoParent(t *testing.T) {
	d := plugintest.DB(t, &RecipePlugin{})
	defer func() { _ = d.Close() }()
	noteID := plugintest.CreateNote(t, d, "Root Recipe", &RecipePlugin{})
	plugin := &RecipePlugin{}

	params := covrecipeImportParams(t, `{"recipes":[{"title":"First"},{"title":"Second","body":"B"}]}`)
	result, err := plugin.HandleAction(context.Background(), d.DB, 0, noteID, "import_recipes_json", params)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	out := result.(importRecipesJSONResult)
	if len(out.CreatedNoteIDs) != 1 {
		t.Fatalf("expected 1 created note, got %+v", out)
	}
	var parentID sql.NullInt64
	if err := d.QueryRow(`SELECT parent_id FROM notes WHERE id = ?`, out.CreatedNoteIDs[0]).Scan(&parentID); err != nil {
		t.Fatalf("query parent: %v", err)
	}
	if parentID.Valid {
		t.Fatalf("expected NULL parent, got %d", parentID.Int64)
	}
}

// TestCovrecipe_ParseImportedRecipes_ContentDetection covers
// importedRecipeHasContent's branches through the parser: each individual
// field alone must qualify a recipe as non-empty. Failure mode prevented:
// legitimate minimal recipes (e.g. rating-only) being rejected as empty.
func TestCovrecipe_ParseImportedRecipes_ContentDetection(t *testing.T) {
	cases := map[string]struct {
		doc     string
		wantErr bool
	}{
		"title only":                  {doc: `{"recipes":[{"title":"T"}]}`},
		"body only":                   {doc: `{"recipes":[{"body":"B"}]}`},
		"servings only":               {doc: `{"recipes":[{"servings":"4"}]}`},
		"attention only":              {doc: `{"recipes":[{"attention_time":"10m"}]}`},
		"total time only":             {doc: `{"recipes":[{"total_time":"1h"}]}`},
		"grams only":                  {doc: `{"recipes":[{"grams_per_serving":"250"}]}`},
		"kcal only":                   {doc: `{"recipes":[{"kcal_per_serving":"420"}]}`},
		"rating only":                 {doc: `{"recipes":[{"rating":5}]}`},
		"freezable only":              {doc: `{"recipes":[{"freezable":true}]}`},
		"precook only":                {doc: `{"recipes":[{"pre_cook_servings":"8"}]}`},
		"ingredient name":             {doc: `{"recipes":[{"ingredients":[{"name":"Salt"}]}]}`},
		"ingredient prepare":          {doc: `{"recipes":[{"ingredients":[{"name":"Salt","prepare":"fine"}]}]}`},
		"ingredient metric validated": {doc: `{"recipes":[{"ingredients":[{"name":"Salt","metric_validated":true}]}]}`},
		"all empty":                   {doc: `{"recipes":[{"title":"  ","body":" "}]}`, wantErr: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			recipes, err := parseImportedRecipes(tc.doc)
			if tc.wantErr {
				covrecipeRequireBadRequest(t, err, "is empty")
				return
			}
			if err != nil {
				t.Fatalf("expected recipe to count as content, got: %v", err)
			}
			if len(recipes) != 1 {
				t.Fatalf("expected 1 recipe, got %d", len(recipes))
			}
		})
	}
}

// TestCovrecipe_StringFromAny covers the scalar coercion branches used by
// the import parser. Failure mode prevented: numeric/bool JSON values being
// dropped or mis-formatted on import (e.g. amount 500 becoming "500.000000").
func TestCovrecipe_StringFromAny(t *testing.T) {
	cases := map[string]struct {
		in   any
		want string
	}{
		"nil":            {in: nil, want: ""},
		"string trimmed": {in: "  hello  ", want: "hello"},
		"integer float":  {in: float64(500), want: "500"},
		"decimal float":  {in: float64(2.5), want: "2.5"},
		"negative float": {in: float64(-3), want: "-3"},
		"bool true":      {in: true, want: "true"},
		"bool false":     {in: false, want: "false"},
		"other type":     {in: []any{1, 2}, want: "[1 2]"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := stringFromAny(tc.in); got != tc.want {
				t.Fatalf("stringFromAny(%v) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestCovrecipe_RatingFromAny covers the rating coercion branches. Failure
// mode prevented: non-integer ratings being truncated silently instead of
// rejected.
func TestCovrecipe_RatingFromAny(t *testing.T) {
	cases := map[string]struct {
		in      any
		want    int
		wantErr bool
	}{
		"nil":               {in: nil, want: 0},
		"empty string":      {in: "", want: 0},
		"whitespace string": {in: "   ", want: 0},
		"numeric string":    {in: " 7 ", want: 7},
		"bad string":        {in: "seven", wantErr: true},
		"integral float":    {in: float64(8), want: 8},
		"decimal float":     {in: float64(7.5), wantErr: true},
		"bool":              {in: true, wantErr: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := ratingFromAny(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %v, got %d", tc.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("ratingFromAny(%v) = %d, want %d", tc.in, got, tc.want)
			}
		})
	}
}

// TestCovrecipe_BoolFromAny covers the boolean coercion branches. Failure
// mode prevented: truthy strings/numbers being misread on import.
func TestCovrecipe_BoolFromAny(t *testing.T) {
	cases := map[string]struct {
		in   any
		want bool
	}{
		"bool true":     {in: true, want: true},
		"bool false":    {in: false, want: false},
		"string true":   {in: "true", want: true},
		"string 1":      {in: "1", want: true},
		"string yes":    {in: " YES ", want: true},
		"string no":     {in: "no", want: false},
		"string other":  {in: "maybe", want: false},
		"float nonzero": {in: float64(3), want: true},
		"float zero":    {in: float64(0), want: false},
		"nil":           {in: nil, want: false},
		"other type":    {in: []any{}, want: false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := boolFromAny(tc.in); got != tc.want {
				t.Fatalf("boolFromAny(%v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

// TestCovrecipe_NullableParentID covers both branches of the parent-ID
// conversion. Failure mode prevented: root-level imports writing 0 instead
// of NULL into parent_id.
func TestCovrecipe_NullableParentID(t *testing.T) {
	if got := nullableParentID(sql.NullInt64{Int64: 42, Valid: true}); got != int64(42) {
		t.Fatalf("valid parent = %v, want 42", got)
	}
	if got := nullableParentID(sql.NullInt64{}); got != nil {
		t.Fatalf("invalid parent = %v, want nil", got)
	}
}

// TestCovrecipe_ImportRecipesJSON_DatabaseErrors forces the transactional
// error branches of the import with triggers and dropped tables. Failure mode
// prevented: mid-import database failures being swallowed, leaving notes
// half-imported without any error surfaced.
func TestCovrecipe_ImportRecipesJSON_DatabaseErrors(t *testing.T) {
	ctx := context.Background()
	plugin := &RecipePlugin{}
	twoRecipes := covrecipeImportParams(t, `{"recipes":[{"title":"First"},{"title":"Second"}]}`)

	t.Run("update primary note fails", func(t *testing.T) {
		d := plugintest.DB(t, &RecipePlugin{})
		defer func() { _ = d.Close() }()
		noteID := plugintest.CreateNote(t, d, "Target", &RecipePlugin{})
		if _, err := d.Exec(`CREATE TRIGGER covrecipe_fail_update BEFORE UPDATE ON notes BEGIN SELECT RAISE(ABORT, 'blocked'); END`); err != nil {
			t.Fatalf("trigger: %v", err)
		}
		_, err := plugin.HandleAction(ctx, d.DB, 0, noteID, "import_recipes_json", twoRecipes)
		if err == nil || !strings.Contains(err.Error(), "update primary note") {
			t.Fatalf("expected update primary note error, got: %v", err)
		}
	})

	t.Run("save primary body fails", func(t *testing.T) {
		d := plugintest.DB(t, &RecipePlugin{})
		defer func() { _ = d.Close() }()
		noteID := plugintest.CreateNote(t, d, "Target", &RecipePlugin{})
		if _, err := d.Exec(`DROP TABLE updates`); err != nil {
			t.Fatalf("drop: %v", err)
		}
		_, err := plugin.HandleAction(ctx, d.DB, 0, noteID, "import_recipes_json", twoRecipes)
		if err == nil || !strings.Contains(err.Error(), "save primary body") {
			t.Fatalf("expected save primary body error, got: %v", err)
		}
	})

	t.Run("save primary config fails", func(t *testing.T) {
		d := plugintest.DB(t, &RecipePlugin{})
		defer func() { _ = d.Close() }()
		noteID := plugintest.CreateNote(t, d, "Target", &RecipePlugin{})
		if _, err := d.Exec(`DROP TABLE ct_recipe_ingredients`); err != nil {
			t.Fatalf("drop: %v", err)
		}
		_, err := plugin.HandleAction(ctx, d.DB, 0, noteID, "import_recipes_json", twoRecipes)
		if err == nil || !strings.Contains(err.Error(), "save primary config") {
			t.Fatalf("expected save primary config error, got: %v", err)
		}
	})

	t.Run("create additional recipe fails", func(t *testing.T) {
		d := plugintest.DB(t, &RecipePlugin{})
		defer func() { _ = d.Close() }()
		noteID := plugintest.CreateNote(t, d, "Target", &RecipePlugin{})
		if _, err := d.Exec(`CREATE TRIGGER covrecipe_fail_insert BEFORE INSERT ON notes BEGIN SELECT RAISE(ABORT, 'blocked'); END`); err != nil {
			t.Fatalf("trigger: %v", err)
		}
		_, err := plugin.HandleAction(ctx, d.DB, 0, noteID, "import_recipes_json", twoRecipes)
		if err == nil || !strings.Contains(err.Error(), "create recipe 2") {
			t.Fatalf("expected create recipe error, got: %v", err)
		}
	})

	t.Run("save additional recipe body fails", func(t *testing.T) {
		d := plugintest.DB(t, &RecipePlugin{})
		defer func() { _ = d.Close() }()
		noteID := plugintest.CreateNote(t, d, "Target", &RecipePlugin{})
		// Fail only the SECOND updates insert (the additional recipe's body):
		// the primary body insert happens first, so count inserts via a trigger
		// on a helper table is overkill — instead drop updates after the
		// primary save is impossible mid-tx, so use a trigger that rejects
		// bodies marked as secondary.
		if _, err := d.Exec(`CREATE TRIGGER covrecipe_fail_body BEFORE INSERT ON updates WHEN NEW.body = 'SecondaryBody' BEGIN SELECT RAISE(ABORT, 'blocked'); END`); err != nil {
			t.Fatalf("trigger: %v", err)
		}
		params := covrecipeImportParams(t, `{"recipes":[{"title":"First"},{"title":"Second","body":"SecondaryBody"}]}`)
		_, err := plugin.HandleAction(ctx, d.DB, 0, noteID, "import_recipes_json", params)
		if err == nil || !strings.Contains(err.Error(), "save recipe 2 body") {
			t.Fatalf("expected save recipe 2 body error, got: %v", err)
		}
	})
}

// TestCovrecipe_ImportRecipesJSON_StringRatingAndCoords verifies string
// ratings and numeric coercion survive a full action round-trip. Failure
// mode prevented: hand-written import documents (ratings as strings,
// amounts as numbers) being rejected or mistranslated.
func TestCovrecipe_ImportRecipesJSON_StringRatingAndCoords(t *testing.T) {
	d := plugintest.DB(t, &RecipePlugin{})
	defer func() { _ = d.Close() }()
	noteID := plugintest.CreateNote(t, d, "Target", &RecipePlugin{})
	plugin := &RecipePlugin{}

	doc := `{"recipes":[{"title":"Coerced","rating":"8","freezable":"yes","servings":4,"ingredients":[{"name":"Flour","amount":500,"unit":"g","metric_validated":1}]}]}`
	result, err := plugin.HandleAction(context.Background(), d.DB, 0, noteID, "import_recipes_json", covrecipeImportParams(t, doc))
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	out := result.(importRecipesJSONResult)
	if out.ImportedCount != 1 {
		t.Fatalf("expected 1 import, got %+v", out)
	}

	var rating int
	var freezable int
	var servings string
	if err := d.QueryRow(`SELECT rating, freezable, servings FROM ct_recipe_meta WHERE note_id = ?`, noteID).Scan(&rating, &freezable, &servings); err != nil {
		t.Fatalf("query meta: %v", err)
	}
	if rating != 8 || freezable != 1 || servings != "4" {
		t.Fatalf("expected rating=8 freezable=1 servings=4, got %d/%d/%q", rating, freezable, servings)
	}

	var amount string
	var validated int
	if err := d.QueryRow(`SELECT amount, metric_validated FROM ct_recipe_ingredients WHERE note_id = ?`, noteID).Scan(&amount, &validated); err != nil {
		t.Fatalf("query ingredient: %v", err)
	}
	if amount != "500" || validated != 1 {
		t.Fatalf("expected amount=500 validated=1, got %q/%d", amount, validated)
	}
}
