package recipeoverview

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
	"github.com/i5heu/MentisEterna/pkg/notetype/recipe"
)

// TestCovro_BuildView_Empty verifies BuildView on a database without recipes
// returns empty (non-nil) collections and no error. Failure mode prevented:
// fresh overview notes crashing or returning null payloads.
func TestCovro_BuildView_Empty(t *testing.T) {
	d := plugintest.DB(t, &RecipeOverviewPlugin{})
	defer func() { _ = d.Close() }()
	if err := (&recipe.RecipePlugin{}).InitSchema(d.DB); err != nil {
		t.Fatalf("recipe InitSchema: %v", err)
	}
	overviewNote := covroOverviewNote(t, d, "Overview")

	result, err := (&RecipeOverviewPlugin{}).BuildView(context.Background(), d.DB, 0, overviewNote)
	if err != nil {
		t.Fatalf("BuildView: %v", err)
	}
	data, ok := result.(*OverviewData)
	if !ok {
		t.Fatalf("expected *OverviewData, got %T", result)
	}
	if data.Recipes == nil || data.GroceryLists == nil || data.UnvalidIngredients == nil {
		t.Fatalf("expected non-nil empty slices, got %+v", data)
	}
	if len(data.Recipes) != 0 || len(data.GroceryLists) != 0 || len(data.UnvalidIngredients) != 0 {
		t.Fatalf("expected empty view, got %+v", data)
	}
}

// TestCovro_BuildView_UnvalidIssueTypes covers the remaining issue-classification
// branches. Failure mode prevented: ingredients with partial metric data being
// misclassified or validated ingredients nagging the user.
func TestCovro_BuildView_UnvalidIssueTypes(t *testing.T) {
	d := plugintest.DB(t, &RecipeOverviewPlugin{})
	defer func() { _ = d.Close() }()
	if err := (&recipe.RecipePlugin{}).InitSchema(d.DB); err != nil {
		t.Fatalf("recipe InitSchema: %v", err)
	}
	overviewNote := covroOverviewNote(t, d, "Overview")
	noteID := covroRecipeNote(t, d, "Mix")

	// amount without unit → hasMetric false → missing_metric.
	// complete metric, no non-metric → fully valid → excluded.
	// metric + non-metric + validated → excluded.
	// nothing at all → missing_metric.
	if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, amount, unit, non_metric_amount, non_metric_unit, metric_validated, sort_order) VALUES
		(?, 'AmountOnly', '2', '', '', '', 0, 0),
		(?, 'Complete', '2', 'g', '', '', 0, 1),
		(?, 'Validated', '2', 'g', '1', 'cup', 1, 2),
		(?, 'Nothing', '', '', '', '', 0, 3)`, noteID, noteID, noteID, noteID); err != nil {
		t.Fatalf("insert: %v", err)
	}

	result, err := (&RecipeOverviewPlugin{}).BuildView(context.Background(), d.DB, 0, overviewNote)
	if err != nil {
		t.Fatalf("BuildView: %v", err)
	}
	data := result.(*OverviewData)

	issues := map[string]string{}
	for _, item := range data.UnvalidIngredients {
		issues[item.IngredientName] = item.IssueType
	}
	if issues["AmountOnly"] != "missing_metric" {
		t.Fatalf("AmountOnly issue = %q, want missing_metric (all: %v)", issues["AmountOnly"], issues)
	}
	if issues["Nothing"] != "missing_metric" {
		t.Fatalf("Nothing issue = %q, want missing_metric", issues["Nothing"])
	}
	if _, ok := issues["Complete"]; ok {
		t.Fatalf("Complete ingredient should be excluded: %v", issues)
	}
	if _, ok := issues["Validated"]; ok {
		t.Fatalf("Validated ingredient should be excluded: %v", issues)
	}
}

// TestCovro_ExtractFirstMarkdownImageURL covers the thumbnail extraction
// branches directly. Failure mode prevented: broken image URLs breaking the
// overview cards.
func TestCovro_ExtractFirstMarkdownImageURL(t *testing.T) {
	cases := map[string]struct {
		body string
		want string
	}{
		"empty":                      {body: "", want: ""},
		"blank":                      {body: "   ", want: ""},
		"no image":                   {body: "just text", want: ""},
		"simple":                     {body: "![Alt](/file/1/2)", want: "/file/1/2"},
		"with title":                 {body: `![Alt](/file/1/2 "Title")`, want: "/file/1/2"},
		"angle brackets":             {body: "![Alt](</file/1/2>)", want: "/file/1/2"},
		"first of several":           {body: "![A](/file/1/2) and ![B](/file/1/3)", want: "/file/1/2"},
		"surrounding text":           {body: "before\n\n![A](/file/9/99)\n\nafter", want: "/file/9/99"},
		"external url":               {body: "![A](https://example.com/x.png)", want: "https://example.com/x.png"},
		"javascript scheme dropped":  {body: "![A](javascript:alert(1))", want: ""},
		"data scheme dropped":        {body: "![A](data:image/svg+xml;base64,PHN2Zz4=)", want: ""},
		"protocol-relative dropped":  {body: "![A](//evil.example/pixel.png)", want: ""},
		"arbitrary relative dropped": {body: "![A](images/x.png)", want: ""},
		"control char dropped":       {body: "![A](https://example.com/\x00x.png)", want: ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := extractFirstMarkdownImageURL(tc.body); got != tc.want {
				t.Fatalf("extractFirstMarkdownImageURL(%q) = %q, want %q", tc.body, got, tc.want)
			}
		})
	}
}

// TestCovro_BuildView_ThumbnailPrecedence covers thumbnail source selection:
// body markdown image wins over file attachments, and deleted files are
// ignored. Failure mode prevented: overview cards showing deleted or
// superseded images.
func TestCovro_BuildView_ThumbnailPrecedence(t *testing.T) {
	d := plugintest.DB(t, &RecipeOverviewPlugin{})
	defer func() { _ = d.Close() }()
	if err := (&recipe.RecipePlugin{}).InitSchema(d.DB); err != nil {
		t.Fatalf("recipe InitSchema: %v", err)
	}
	overviewNote := covroOverviewNote(t, d, "Overview")

	t.Run("body image wins over file attachment", func(t *testing.T) {
		noteID := covroRecipeNote(t, d, "Both")
		bodyThumb := fmt.Sprintf("/file/%d/777", noteID)
		if _, err := d.Exec(`INSERT INTO updates (note_id, body) VALUES (?, ?)`, noteID, fmt.Sprintf("![Pic](%s)", bodyThumb)); err != nil {
			t.Fatalf("insert body: %v", err)
		}
		res, err := d.Exec(`INSERT INTO files (original_note_id, storage_key, filename, mime_type, size_bytes, plaintext_sha256, ciphertext_sha256, aes_key, aes_nonce)
			VALUES (?, 'key', 'a.jpg', 'image/jpeg', 1, 'aa', 'bb', x'0001', x'0002')`, noteID)
		if err != nil {
			t.Fatalf("insert file: %v", err)
		}
		fileID, _ := res.LastInsertId()
		if _, err := d.Exec(`INSERT INTO files_refs (note_id, file_id, ref_kind) VALUES (?, ?, 'attachment')`, noteID, fileID); err != nil {
			t.Fatalf("insert ref: %v", err)
		}

		result, err := (&RecipeOverviewPlugin{}).BuildView(context.Background(), d.DB, 0, overviewNote)
		if err != nil {
			t.Fatalf("BuildView: %v", err)
		}
		data := result.(*OverviewData)
		if len(data.Recipes) != 1 {
			t.Fatalf("expected 1 recipe, got %d", len(data.Recipes))
		}
		if data.Recipes[0].ThumbnailURL != bodyThumb {
			t.Fatalf("expected body thumbnail %q to win, got %q", bodyThumb, data.Recipes[0].ThumbnailURL)
		}
	})

	t.Run("deleted file attachment is ignored", func(t *testing.T) {
		noteID := covroRecipeNote(t, d, "Deleted")
		res, err := d.Exec(`INSERT INTO files (original_note_id, storage_key, filename, mime_type, size_bytes, plaintext_sha256, ciphertext_sha256, aes_key, aes_nonce, deleted_at)
			VALUES (?, 'key2', 'b.jpg', 'image/jpeg', 1, 'aa', 'bb', x'0001', x'0002', '2020-01-01T00:00:00.000Z')`, noteID)
		if err != nil {
			t.Fatalf("insert file: %v", err)
		}
		fileID, _ := res.LastInsertId()
		if _, err := d.Exec(`INSERT INTO files_refs (note_id, file_id, ref_kind) VALUES (?, ?, 'attachment')`, noteID, fileID); err != nil {
			t.Fatalf("insert ref: %v", err)
		}

		result, err := (&RecipeOverviewPlugin{}).BuildView(context.Background(), d.DB, 0, overviewNote)
		if err != nil {
			t.Fatalf("BuildView: %v", err)
		}
		data := result.(*OverviewData)
		for _, r := range data.Recipes {
			if r.NoteID == noteID && r.ThumbnailURL != "" {
				t.Fatalf("expected no thumbnail for deleted file, got %q", r.ThumbnailURL)
			}
		}
	})

	t.Run("non-image attachment is ignored", func(t *testing.T) {
		noteID := covroRecipeNote(t, d, "Doc")
		res, err := d.Exec(`INSERT INTO files (original_note_id, storage_key, filename, mime_type, size_bytes, plaintext_sha256, ciphertext_sha256, aes_key, aes_nonce)
			VALUES (?, 'key3', 'c.pdf', 'application/pdf', 1, 'aa', 'bb', x'0001', x'0002')`, noteID)
		if err != nil {
			t.Fatalf("insert file: %v", err)
		}
		fileID, _ := res.LastInsertId()
		if _, err := d.Exec(`INSERT INTO files_refs (note_id, file_id, ref_kind) VALUES (?, ?, 'attachment')`, noteID, fileID); err != nil {
			t.Fatalf("insert ref: %v", err)
		}

		result, err := (&RecipeOverviewPlugin{}).BuildView(context.Background(), d.DB, 0, overviewNote)
		if err != nil {
			t.Fatalf("BuildView: %v", err)
		}
		data := result.(*OverviewData)
		for _, r := range data.Recipes {
			if r.NoteID == noteID && r.ThumbnailURL != "" {
				t.Fatalf("expected no thumbnail for non-image file, got %q", r.ThumbnailURL)
			}
		}
	})
}

// TestCovro_BuildView_WithGroceryLists covers the grocery-list section of
// BuildView: item parsing/normalization/sorting, recipe ID+name loading and
// the 21-day recency flag. Uses the file-backed DB because BuildView runs a
// nested query while iterating list rows (see covroFileDB). Failure mode
// prevented: past lists rendering unsorted/unnormalized or the recency flag
// misfiring.
func TestCovro_BuildView_WithGroceryLists(t *testing.T) {
	d := covroFileDB(t)
	overviewNote := covroOverviewNote(t, d, "Overview")

	noteID := covroRecipeNote(t, d, "Shop Recipe")
	if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, amount, unit, metric_validated, grocery_category, sort_order) VALUES
		(?, 'Milk', '1', 'l', 1, 'dairy', 0),
		(?, 'Carrot', '2', 'pcs', 1, 'vegetables', 1)`, noteID, noteID); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if _, err := d.Exec(`INSERT INTO ct_recipe_meta (note_id, servings) VALUES (?, '1')`, noteID); err != nil {
		t.Fatalf("meta: %v", err)
	}
	if _, err := generateGroceryList(d.DB, overviewNote, covroGenParams([]int64{noteID}, nil, 8, 1)); err != nil {
		t.Fatalf("generate: %v", err)
	}

	// An old list (40 days) linking the same recipe must NOT flag recency.
	oldNote := covroRecipeNote(t, d, "Old Recipe")
	if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, amount, unit, metric_validated, sort_order) VALUES (?, 'Flour', '1', 'kg', 1, 0)`, oldNote); err != nil {
		t.Fatalf("insert: %v", err)
	}
	res, err := d.Exec(`INSERT INTO ct_recipe_overview_grocery_lists (note_id, generated_at, num_days, num_people, items_json)
		VALUES (?, strftime('%Y-%m-%dT%H:%M:%fZ','now','-40 days'), 8, 1, '[]')`, overviewNote)
	if err != nil {
		t.Fatalf("insert old list: %v", err)
	}
	oldListID, _ := res.LastInsertId()
	if _, err := d.Exec(`INSERT INTO ct_recipe_overview_grocery_list_recipes (grocery_list_id, recipe_note_id) VALUES (?, ?)`, oldListID, oldNote); err != nil {
		t.Fatalf("link old list: %v", err)
	}

	result, err := (&RecipeOverviewPlugin{}).BuildView(context.Background(), d.DB, 0, overviewNote)
	if err != nil {
		t.Fatalf("BuildView: %v", err)
	}
	data := result.(*OverviewData)

	// Two lists, newest first.
	if len(data.GroceryLists) != 2 {
		t.Fatalf("expected 2 lists, got %d", len(data.GroceryLists))
	}
	newest := data.GroceryLists[0]
	if len(newest.Items) != 2 {
		t.Fatalf("expected 2 items in newest list, got %+v", newest.Items)
	}
	// Items sorted by category: vegetables before dairy.
	if newest.Items[0].Category != "vegetables" || newest.Items[0].Name != "Carrot" {
		t.Fatalf("unexpected first item: %+v", newest.Items[0])
	}
	if newest.Items[1].Category != "dairy" || newest.Items[1].Name != "Milk" {
		t.Fatalf("unexpected second item: %+v", newest.Items[1])
	}
	if len(newest.RecipeIDs) != 1 || newest.RecipeIDs[0] != noteID {
		t.Fatalf("unexpected recipe ids: %v", newest.RecipeIDs)
	}
	if len(newest.RecipeNames) != 1 || newest.RecipeNames[0] != "Shop Recipe" {
		t.Fatalf("unexpected recipe names: %v", newest.RecipeNames)
	}

	// Recency flags: recent list flags its recipe; 40-day-old list does not.
	byID := map[int64]RecipeSummary{}
	for _, r := range data.Recipes {
		byID[r.NoteID] = r
	}
	if !byID[noteID].InRecentList {
		t.Fatalf("expected recent recipe flagged: %+v", byID[noteID])
	}
	if byID[oldNote].InRecentList {
		t.Fatalf("expected old recipe NOT flagged: %+v", byID[oldNote])
	}
}

// TestCovro_BuildView_CorruptItemsJSON verifies corrupt stored items JSON
// surfaces an error from BuildView. The unmarshal failure precedes the nested
// recipe query, so the in-memory harness is safe. Failure mode prevented:
// one corrupt row breaking the whole overview silently.
func TestCovro_BuildView_CorruptItemsJSON(t *testing.T) {
	d := plugintest.DB(t, &RecipeOverviewPlugin{})
	defer func() { _ = d.Close() }()
	if err := (&recipe.RecipePlugin{}).InitSchema(d.DB); err != nil {
		t.Fatalf("recipe InitSchema: %v", err)
	}
	overviewNote := covroOverviewNote(t, d, "Overview")
	if _, err := d.Exec(`INSERT INTO ct_recipe_overview_grocery_lists (note_id, num_days, num_people, items_json) VALUES (?, 8, 1, '{broken')`, overviewNote); err != nil {
		t.Fatalf("insert: %v", err)
	}
	_, err := (&RecipeOverviewPlugin{}).BuildView(context.Background(), d.DB, 0, overviewNote)
	if err == nil || !strings.Contains(err.Error(), "unmarshal grocery items") {
		t.Fatalf("expected unmarshal error, got: %v", err)
	}
}

// TestCovro_BuildView_RecipeSummaryFields verifies rating/freezable/
// pre-cook fields flow into the summary. Failure mode prevented: meta columns
// being dropped from the overview cards.
func TestCovro_BuildView_RecipeSummaryFields(t *testing.T) {
	d := plugintest.DB(t, &RecipeOverviewPlugin{})
	defer func() { _ = d.Close() }()
	if err := (&recipe.RecipePlugin{}).InitSchema(d.DB); err != nil {
		t.Fatalf("recipe InitSchema: %v", err)
	}
	overviewNote := covroOverviewNote(t, d, "Overview")
	noteID := covroRecipeNote(t, d, "Full Recipe")
	if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, amount, unit, metric_validated, sort_order) VALUES (?, 'A', '1', 'g', 1, 0), (?, 'B', '2', 'g', 1, 1)`, noteID, noteID); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if _, err := d.Exec(`INSERT INTO ct_recipe_meta (note_id, rating, freezable, pre_cook_servings) VALUES (?, 7, 1, '8')`, noteID); err != nil {
		t.Fatalf("meta: %v", err)
	}

	result, err := (&RecipeOverviewPlugin{}).BuildView(context.Background(), d.DB, 0, overviewNote)
	if err != nil {
		t.Fatalf("BuildView: %v", err)
	}
	data := result.(*OverviewData)
	if len(data.Recipes) != 1 {
		t.Fatalf("expected 1 recipe, got %d", len(data.Recipes))
	}
	r := data.Recipes[0]
	if r.IngredientCount != 2 || r.Rating != 7 || !r.Freezable || r.PreCookServings != "8" {
		t.Fatalf("unexpected summary: %+v", r)
	}
	if r.IsPantry {
		t.Fatalf("unexpected pantry flag: %+v", r)
	}
	if r.InRecentList {
		t.Fatalf("unexpected recency flag: %+v", r)
	}
}
