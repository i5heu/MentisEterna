package recipe

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
)

// covrecipeEmbedder is a deterministic stub embedder: one-hot vectors for
// categories, configurable vectors for ingredient names, and configurable
// failures. It avoids colliding with the existing categoryTestEmbedder.
type covrecipeEmbedder struct {
	vectors map[string][]float64
	failOn  map[string]bool
}

func covrecipeOneHot(size, index int) []float64 {
	vec := make([]float64, size)
	if index >= 0 && index < size {
		vec[index] = 1
	}
	return vec
}

// newCovrecipeEmbedder builds an embedder where every category has a one-hot
// vector and the given ingredient names map onto the given categories.
func newCovrecipeEmbedder(ingredients map[string]string) *covrecipeEmbedder {
	categories := IngredientCategoryList()
	vectors := make(map[string][]float64, len(categories)+len(ingredients))
	for idx, category := range categories {
		vectors[category] = covrecipeOneHot(len(categories), idx)
	}
	for name, category := range ingredients {
		for idx, c := range categories {
			if c == category {
				vectors[strings.ToLower(name)] = covrecipeOneHot(len(categories), idx)
			}
		}
	}
	return &covrecipeEmbedder{vectors: vectors, failOn: map[string]bool{}}
}

func (e *covrecipeEmbedder) GenerateEmbedding(text string) ([]float64, error) {
	key := strings.ToLower(strings.TrimSpace(text))
	if e.failOn[key] {
		return nil, fmt.Errorf("stub embed failure for %q", key)
	}
	vec, ok := e.vectors[key]
	if !ok {
		return nil, fmt.Errorf("stub: no vector for %q", key)
	}
	out := make([]float64, len(vec))
	copy(out, vec)
	return out, nil
}

// TestCovrecipe_NormalizeIngredientCategory covers normalization branches.
// Failure mode prevented: case/whitespace variants fragmenting categories.
func TestCovrecipe_NormalizeIngredientCategory(t *testing.T) {
	cases := map[string]struct {
		in   string
		want string
	}{
		"exact":        {in: "vegetables", want: "vegetables"},
		"uppercase":    {in: "DAIRY", want: "dairy"},
		"whitespace":   {in: "  fruit  ", want: "fruit"},
		"mixed":        {in: " Chilled & Deli ", want: "chilled & deli"},
		"unknown":      {in: "not-a-category", want: OtherIngredientCategory},
		"empty":        {in: "", want: OtherIngredientCategory},
		"other itself": {in: "other", want: OtherIngredientCategory},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := NormalizeIngredientCategory(tc.in); got != tc.want {
				t.Fatalf("NormalizeIngredientCategory(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestCovrecipe_IngredientCategorySortIndex covers sort-index branches.
// Failure mode prevented: unknown categories sorting before known ones.
func TestCovrecipe_IngredientCategorySortIndex(t *testing.T) {
	list := IngredientCategoryList()
	if got := IngredientCategorySortIndex("vegetables"); got != 0 {
		t.Fatalf("vegetables index = %d, want 0", got)
	}
	if got := IngredientCategorySortIndex(" FRUIT "); got != 1 {
		t.Fatalf("fruit index = %d, want 1", got)
	}
	// Unknown and empty categories must sort as "other" (the last category).
	wantOther := len(list) - 1
	if list[wantOther] != OtherIngredientCategory {
		t.Fatalf("test assumption broken: last category = %q", list[wantOther])
	}
	for _, in := range []string{"unknown", "", "  "} {
		if got := IngredientCategorySortIndex(in); got != wantOther {
			t.Fatalf("IngredientCategorySortIndex(%q) = %d, want %d", in, got, wantOther)
		}
	}
}

// TestCovrecipe_IngredientCategoryListReturnsCopy verifies callers cannot
// mutate the global category list. Failure mode prevented: one caller
// corrupting category order for the whole process.
func TestCovrecipe_IngredientCategoryListReturnsCopy(t *testing.T) {
	first := IngredientCategoryList()
	first[0] = "mutated"
	second := IngredientCategoryList()
	if second[0] == "mutated" {
		t.Fatal("IngredientCategoryList returned a shared slice; mutation leaked")
	}
}

// TestCovrecipe_CategorizeIngredientsForNotes_NilArgs covers the guard
// clauses of both exported entry points. Failure mode prevented: nil
// dependencies panicking background categorization jobs.
func TestCovrecipe_CategorizeIngredientsForNotes_NilArgs(t *testing.T) {
	ctx := context.Background()
	embedder := newCovrecipeEmbedder(nil)

	if err := CategorizeIngredientsForNotes(ctx, nil, embedder, []int64{1}); err != nil {
		t.Fatalf("nil db should be a no-op, got: %v", err)
	}
	if err := CategorizeIngredientsForNotes(ctx, nil, nil, nil); err != nil {
		t.Fatalf("nil db+embedder should be a no-op, got: %v", err)
	}
	d := plugintest.DB(t, &RecipePlugin{})
	defer func() { _ = d.Close() }()
	if err := CategorizeIngredientsForNotes(ctx, d.DB, nil, []int64{1}); err != nil {
		t.Fatalf("nil embedder should be a no-op, got: %v", err)
	}
	if err := CategorizeIngredientsForNotes(ctx, d.DB, embedder, nil); err != nil {
		t.Fatalf("empty note IDs should be a no-op, got: %v", err)
	}
	if err := CategorizeIngredientsForNotesWithWorkers(ctx, d.DB, embedder, []int64{0, -1, -2}, 2); err != nil {
		t.Fatalf("non-positive note IDs should dedupe to a no-op, got: %v", err)
	}
}

// TestCovrecipe_CategorizeIngredientsForNotes_Wrapper exercises the
// single-worker wrapper end to end. Failure mode prevented: the exported
// convenience wrapper rotting independently of the worker implementation.
func TestCovrecipe_CategorizeIngredientsForNotes_Wrapper(t *testing.T) {
	d := plugintest.DB(t, &RecipePlugin{})
	defer func() { _ = d.Close() }()
	noteID := plugintest.CreateNote(t, d, "Recipe", &RecipePlugin{})
	if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, sort_order) VALUES (?, 'Carrot', 0)`, noteID); err != nil {
		t.Fatalf("insert: %v", err)
	}

	embedder := newCovrecipeEmbedder(map[string]string{"Carrot": "vegetables"})
	if err := CategorizeIngredientsForNotes(context.Background(), d.DB, embedder, []int64{noteID}); err != nil {
		t.Fatalf("CategorizeIngredientsForNotes: %v", err)
	}
	var category string
	if err := d.QueryRow(`SELECT grocery_category FROM ct_recipe_ingredients WHERE note_id = ?`, noteID).Scan(&category); err != nil {
		t.Fatalf("query: %v", err)
	}
	if category != "vegetables" {
		t.Fatalf("expected vegetables, got %q", category)
	}
}

// TestCovrecipe_CategorizeIngredients_DedupesAndSkips covers dedupe of
// repeated/invalid note IDs, notes without ingredients, blank ingredient
// names, and worker-count clamping. Failure mode prevented: duplicate work,
// blank-name rows crashing normalization, or invalid worker counts
// deadlocking the job pipeline.
func TestCovrecipe_CategorizeIngredients_DedupesAndSkips(t *testing.T) {
	ctx := context.Background()

	t.Run("duplicate and invalid ids dedupe", func(t *testing.T) {
		d := plugintest.DB(t, &RecipePlugin{})
		defer func() { _ = d.Close() }()
		noteID := plugintest.CreateNote(t, d, "Recipe", &RecipePlugin{})
		if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, sort_order) VALUES (?, 'Milk', 0)`, noteID); err != nil {
			t.Fatalf("insert: %v", err)
		}
		embedder := newCovrecipeEmbedder(map[string]string{"Milk": "dairy"})
		if err := CategorizeIngredientsForNotesWithWorkers(ctx, d.DB, embedder, []int64{noteID, noteID, 0, -7}, 2); err != nil {
			t.Fatalf("categorize: %v", err)
		}
		var category string
		if err := d.QueryRow(`SELECT grocery_category FROM ct_recipe_ingredients WHERE note_id = ?`, noteID).Scan(&category); err != nil {
			t.Fatalf("query: %v", err)
		}
		if category != "dairy" {
			t.Fatalf("expected dairy, got %q", category)
		}
	})

	t.Run("note without ingredients is a no-op", func(t *testing.T) {
		d := plugintest.DB(t, &RecipePlugin{})
		defer func() { _ = d.Close() }()
		noteID := plugintest.CreateNote(t, d, "Empty", &RecipePlugin{})
		embedder := newCovrecipeEmbedder(nil)
		if err := CategorizeIngredientsForNotesWithWorkers(ctx, d.DB, embedder, []int64{noteID}, 1); err != nil {
			t.Fatalf("expected no-op, got: %v", err)
		}
	})

	t.Run("blank ingredient names are skipped", func(t *testing.T) {
		d := plugintest.DB(t, &RecipePlugin{})
		defer func() { _ = d.Close() }()
		noteID := plugintest.CreateNote(t, d, "Recipe", &RecipePlugin{})
		if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, sort_order) VALUES (?, '   ', 0), (?, 'Carrot', 1)`, noteID, noteID); err != nil {
			t.Fatalf("insert: %v", err)
		}
		embedder := newCovrecipeEmbedder(map[string]string{"Carrot": "vegetables"})
		if err := CategorizeIngredientsForNotesWithWorkers(ctx, d.DB, embedder, []int64{noteID}, 1); err != nil {
			t.Fatalf("categorize: %v", err)
		}
		rows, err := d.Query(`SELECT name, grocery_category FROM ct_recipe_ingredients WHERE note_id = ? ORDER BY sort_order`, noteID)
		if err != nil {
			t.Fatalf("query: %v", err)
		}
		defer func() { _ = rows.Close() }()
		got := map[string]string{}
		for rows.Next() {
			var name, category string
			if err := rows.Scan(&name, &category); err != nil {
				t.Fatalf("scan: %v", err)
			}
			got[name] = category
		}
		if got["   "] != "" {
			t.Fatalf("blank ingredient should keep empty category, got %q", got["   "])
		}
		if got["Carrot"] != "vegetables" {
			t.Fatalf("expected Carrot=vegetables, got %q", got["Carrot"])
		}
	})

	t.Run("worker count clamps below one and above name count", func(t *testing.T) {
		for _, workers := range []int{0, -3, 99} {
			t.Run(fmt.Sprintf("workers=%d", workers), func(t *testing.T) {
				d := plugintest.DB(t, &RecipePlugin{})
				// plugintest.DB also closes via t.Cleanup; the deferred close
				// mirrors the repo's test style. The error is irrelevant here:
				// the in-memory DB is discarded either way.
				defer func() { _ = d.Close() }()
				noteID := plugintest.CreateNote(t, d, "Recipe", &RecipePlugin{})
				if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, sort_order) VALUES (?, 'Paprika', 0)`, noteID); err != nil {
					t.Fatalf("insert: %v", err)
				}
				embedder := newCovrecipeEmbedder(map[string]string{"Paprika": "spices"})
				if err := CategorizeIngredientsForNotesWithWorkers(ctx, d.DB, embedder, []int64{noteID}, workers); err != nil {
					t.Fatalf("categorize: %v", err)
				}
				var category string
				if err := d.QueryRow(`SELECT grocery_category FROM ct_recipe_ingredients WHERE note_id = ?`, noteID).Scan(&category); err != nil {
					t.Fatalf("query: %v", err)
				}
				if category != "spices" {
					t.Fatalf("expected spices, got %q", category)
				}
			})
		}
	})
}

// TestCovrecipe_CategorizeIngredients_EmbedderErrors covers embedder failure
// handling: category-embedding failure aborts, ingredient-embedding failure
// skips just that ingredient. Failure mode prevented: one unembeddable
// ingredient either killing the whole batch or being silently miscategorized.
func TestCovrecipe_CategorizeIngredients_EmbedderErrors(t *testing.T) {
	ctx := context.Background()

	t.Run("category embedding failure aborts", func(t *testing.T) {
		d := plugintest.DB(t, &RecipePlugin{})
		defer func() { _ = d.Close() }()
		noteID := plugintest.CreateNote(t, d, "Recipe", &RecipePlugin{})
		if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, sort_order) VALUES (?, 'Carrot', 0)`, noteID); err != nil {
			t.Fatalf("insert: %v", err)
		}
		embedder := newCovrecipeEmbedder(map[string]string{"Carrot": "vegetables"})
		embedder.failOn["fruit"] = true
		err := CategorizeIngredientsForNotesWithWorkers(ctx, d.DB, embedder, []int64{noteID}, 1)
		if err == nil || !strings.Contains(err.Error(), "build category embeddings") {
			t.Fatalf("expected category embedding error, got: %v", err)
		}
	})

	t.Run("ingredient embedding failure skips only that ingredient", func(t *testing.T) {
		d := plugintest.DB(t, &RecipePlugin{})
		defer func() { _ = d.Close() }()
		noteID := plugintest.CreateNote(t, d, "Recipe", &RecipePlugin{})
		if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, sort_order) VALUES (?, 'Carrot', 0), (?, 'Mystery', 1)`, noteID, noteID); err != nil {
			t.Fatalf("insert: %v", err)
		}
		// "Mystery" has no stub vector, so its embedding fails.
		embedder := newCovrecipeEmbedder(map[string]string{"Carrot": "vegetables"})
		if err := CategorizeIngredientsForNotesWithWorkers(ctx, d.DB, embedder, []int64{noteID}, 2); err != nil {
			t.Fatalf("expected success despite one failure, got: %v", err)
		}
		rows, err := d.Query(`SELECT name, grocery_category FROM ct_recipe_ingredients WHERE note_id = ? ORDER BY sort_order`, noteID)
		if err != nil {
			t.Fatalf("query: %v", err)
		}
		defer func() { _ = rows.Close() }()
		got := map[string]string{}
		for rows.Next() {
			var name, category string
			if err := rows.Scan(&name, &category); err != nil {
				t.Fatalf("scan: %v", err)
			}
			got[name] = category
		}
		if got["Carrot"] != "vegetables" {
			t.Fatalf("expected Carrot=vegetables, got %q", got["Carrot"])
		}
		if got["Mystery"] != "" {
			t.Fatalf("failed ingredient should keep empty category, got %q", got["Mystery"])
		}
	})
}

// TestCovrecipe_CategorizeIngredients_CanceledContext verifies a canceled
// context surfaces an error instead of writing partial results. Failure mode
// prevented: shutdown cancellations being swallowed mid-write.
func TestCovrecipe_CategorizeIngredients_CanceledContext(t *testing.T) {
	d := plugintest.DB(t, &RecipePlugin{})
	defer func() { _ = d.Close() }()
	noteID := plugintest.CreateNote(t, d, "Recipe", &RecipePlugin{})
	if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, sort_order) VALUES (?, 'Carrot', 0)`, noteID); err != nil {
		t.Fatalf("insert: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel before the load query runs
	embedder := newCovrecipeEmbedder(map[string]string{"Carrot": "vegetables"})
	if err := CategorizeIngredientsForNotesWithWorkers(ctx, d.DB, embedder, []int64{noteID}, 1); err == nil {
		t.Fatal("expected canceled context to surface an error")
	}
}

// TestCovrecipe_CosineSimilarity covers the degenerate-input branches.
// Failure mode prevented: zero/mismatched vectors producing NaN scores that
// poison category selection.
func TestCovrecipe_CosineSimilarity(t *testing.T) {
	cases := map[string]struct {
		a, b []float64
		want float64
	}{
		"empty a":         {a: []float64{}, b: []float64{1}, want: math.Inf(-1)},
		"length mismatch": {a: []float64{1, 2}, b: []float64{1}, want: math.Inf(-1)},
		"zero norm a":     {a: []float64{0, 0}, b: []float64{1, 1}, want: math.Inf(-1)},
		"zero norm b":     {a: []float64{1, 1}, b: []float64{0, 0}, want: math.Inf(-1)},
		"identical":       {a: []float64{1, 2}, b: []float64{1, 2}, want: 1},
		"orthogonal":      {a: []float64{1, 0}, b: []float64{0, 1}, want: 0},
		"known value":     {a: []float64{1, 1}, b: []float64{1, 0}, want: 1 / math.Sqrt(2)},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := cosineSimilarity(tc.a, tc.b)
			if math.IsInf(tc.want, -1) {
				if !math.IsInf(got, -1) {
					t.Fatalf("cosineSimilarity(%v, %v) = %v, want -Inf", tc.a, tc.b, got)
				}
				return
			}
			if math.Abs(got-tc.want) > 1e-9 {
				t.Fatalf("cosineSimilarity(%v, %v) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

// TestCovrecipe_BestIngredientCategory covers selection edge cases. Failure
// mode prevented: empty/degenerate category embeddings yielding empty
// category strings instead of the "other" fallback.
func TestCovrecipe_BestIngredientCategory(t *testing.T) {
	categories := []categoryEmbedding{
		{Category: "vegetables", Vector: []float64{1, 0}},
		{Category: "dairy", Vector: []float64{0, 1}},
	}
	if got := bestIngredientCategory([]float64{0.9, 0.1}, categories); got != "vegetables" {
		t.Fatalf("expected vegetables, got %q", got)
	}
	if got := bestIngredientCategory([]float64{0.1, 0.9}, categories); got != "dairy" {
		t.Fatalf("expected dairy, got %q", got)
	}
	// No categories at all → fallback.
	if got := bestIngredientCategory([]float64{1}, nil); got != OtherIngredientCategory {
		t.Fatalf("expected %q for empty categories, got %q", OtherIngredientCategory, got)
	}
	// All-degenerate vectors (zero norms → -Inf scores) → fallback, not "".
	zeroCats := []categoryEmbedding{{Category: "dairy", Vector: []float64{0, 0}}}
	if got := bestIngredientCategory([]float64{1, 1}, zeroCats); got != OtherIngredientCategory {
		t.Fatalf("expected %q for zero vectors, got %q", OtherIngredientCategory, got)
	}
	// Mismatched dimensions → fallback.
	if got := bestIngredientCategory([]float64{1, 2, 3}, categories); got != OtherIngredientCategory {
		t.Fatalf("expected %q for dimension mismatch, got %q", OtherIngredientCategory, got)
	}
}
