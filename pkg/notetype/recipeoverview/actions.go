// Package recipeoverview provides action handlers for generating and managing
// grocery lists.
package recipeoverview

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/i5heu/MentisEterna/pkg/notetype/recipe"
	"github.com/i5heu/MentisEterna/pkg/printer"
)

// handleAction is now implemented directly on RecipeOverviewPlugin via the
// notetype.ActionHandler interface (HandleAction method). These helper
// functions are called by HandleAction.

// generateGroceryListParams is the JSON body for the generate action.
type generateGroceryListParams struct {
	RecipeIDs        []int64 `json:"recipe_ids"`
	PreCookRecipeIDs []int64 `json:"pre_cook_recipe_ids"`
	NumDays          int     `json:"num_days"`
	NumPeople        int     `json:"num_people"`
}

// generateGroceryList collects ingredients from the selected recipes, scales
// each recipe's ingredient amounts by (num_people / recipe_servings), and
// deduplicates by name+unit across all recipes.  Days is ignored — every
// recipe is used exactly once.
//
// Recipes in pre_cook_recipe_ids use their pre_cook_servings value instead
// of the people-based scaling factor. This allows batch-cooking freezable
// recipes at a fixed serving size independent of the current head count.
func generateGroceryList(db *sql.DB, noteID int64, params json.RawMessage) (any, error) {
	var p generateGroceryListParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, fmt.Errorf("invalid params: %w", err)
		}
	}
	if p.NumPeople <= 0 {
		p.NumPeople = 1
	}
	if len(p.RecipeIDs) == 0 && len(p.PreCookRecipeIDs) == 0 {
		return nil, fmt.Errorf("at least one recipe must be selected")
	}

	// Collect all recipe IDs into a single deduplicated set for fetching.
	// pre_cook_recipe_ids is a subset of recipe_ids; each recipe appears once.
	idSet := make(map[int64]bool, len(p.RecipeIDs))
	for _, id := range p.RecipeIDs {
		idSet[id] = true
	}
	for _, id := range p.PreCookRecipeIDs {
		idSet[id] = true
	}
	allIDs := make([]int64, 0, len(idSet))
	for id := range idSet {
		allIDs = append(allIDs, id)
	}

	// Build a set for O(1) lookup.
	preCookSet := make(map[int64]bool, len(p.PreCookRecipeIDs))
	for _, id := range p.PreCookRecipeIDs {
		preCookSet[id] = true
	}

	// Fetch title, servings, and pre_cook_servings for every selected recipe.
	type recipeInfo struct {
		Title           string
		Servings        float64
		PreCookServings float64
	}
	recipes := map[int64]recipeInfo{}
	recipeNames := make([]string, 0, len(p.RecipeIDs)+len(p.PreCookRecipeIDs))

	for _, rid := range allIDs {
		var title string
		var servingsStr sql.NullString
		var preCookStr sql.NullString
		err := db.QueryRow(`
			SELECT n.title, rm.servings, rm.pre_cook_servings
			FROM notes n
			LEFT JOIN ct_recipe_meta rm ON rm.note_id = n.id
			WHERE n.id = ?`, rid,
		).Scan(&title, &servingsStr, &preCookStr)
		if err != nil {
			return nil, fmt.Errorf("recipe %d: %w", rid, err)
		}
		recipeNames = append(recipeNames, title)

		servings := 1.0 // default: 1 serving → no scaling
		if servingsStr.Valid && servingsStr.String != "" {
			if s, err := strconv.ParseFloat(strings.ReplaceAll(servingsStr.String, ",", "."), 64); err == nil && s > 0 {
				servings = s
			}
		}

		preCook := 0.0
		if preCookStr.Valid && preCookStr.String != "" {
			if s, err := strconv.ParseFloat(strings.ReplaceAll(preCookStr.String, ",", "."), 64); err == nil && s > 0 {
				preCook = s
			}
		}

		recipes[rid] = recipeInfo{Title: title, Servings: servings, PreCookServings: preCook}
	}

	// Build IN clause with positional parameters.
	placeholders := make([]string, len(allIDs))
	args := make([]any, len(allIDs))
	for i, id := range allIDs {
		placeholders[i] = "?"
		args[i] = id
	}

	query := fmt.Sprintf(`
		SELECT ri.note_id, ri.name, ri.amount, ri.unit,
			COALESCE(ri.non_metric_amount, ''),
			COALESCE(ri.non_metric_unit, ''),
			COALESCE(ri.metric_validated, 0),
			COALESCE(ri.grocery_category, '')
		FROM ct_recipe_ingredients ri
		JOIN notes n ON n.id = ri.note_id
		WHERE n.type = 'recipe' AND n.id IN (%s)
		ORDER BY ri.name, ri.unit
	`, strings.Join(placeholders, ","))

	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("query ingredients: %w", err)
	}
	defer func() { _ = rows.Close() }()

	// Aggregate: group by category+name+unit, scaling each ingredient by
	// (num_people / recipe_servings) before merging.
	aggregated := map[string]GroceryItem{}
	for rows.Next() {
		var rid int64
		var name, amount, unit, nonMetricAmount, nonMetricUnit, category string
		var metricValidatedInt int
		if err := rows.Scan(&rid, &name, &amount, &unit, &nonMetricAmount, &nonMetricUnit, &metricValidatedInt, &category); err != nil {
			return nil, fmt.Errorf("scan ingredient: %w", err)
		}

		// Scale: pre-cook recipes use pre_cook_servings, others use people / recipe_servings.
		info := recipes[rid]
		var factor float64
		if preCookSet[rid] && info.PreCookServings > 0 {
			factor = info.PreCookServings / info.Servings
		} else {
			factor = float64(p.NumPeople) / info.Servings
		}

		amount, unit = effectiveGroceryListAmountUnit(amount, unit, nonMetricAmount, nonMetricUnit, metricValidatedInt != 0, factor)
		category = recipe.NormalizeIngredientCategory(category)
		name = strings.TrimSpace(name)
		unit = strings.TrimSpace(unit)

		key := strings.ToLower(category) + "|" + strings.ToLower(name) + "|" + strings.ToLower(unit)
		if existing, ok := aggregated[key]; ok {
			existing.Amount = mergeAmounts(existing.Amount, amount)
			aggregated[key] = existing
		} else {
			aggregated[key] = GroceryItem{Category: category, Name: name, Amount: amount, Unit: unit}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	groceryItems := make([]GroceryItem, 0, len(aggregated))
	for _, it := range aggregated {
		it.Amount, it.Unit = normalizeMetricAmount(it.Amount, it.Unit)
		it.Category = recipe.NormalizeIngredientCategory(it.Category)
		groceryItems = append(groceryItems, it)
	}
	sortGroceryItems(groceryItems)

	itemsJSON, err := json.Marshal(groceryItems)
	if err != nil {
		return nil, fmt.Errorf("marshal items: %w", err)
	}

	// Insert the grocery list and its recipe associations in a transaction.
	tx, err := db.Begin()
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// Store pre_cook_recipe_ids in a new column (or as JSON in a text field).
	// For backward compatibility, we store this info in a new column.
	result, err := tx.Exec(
		`INSERT INTO ct_recipe_overview_grocery_lists (note_id, num_days, num_people, items_json) VALUES (?, ?, ?, ?)`,
		noteID, p.NumDays, p.NumPeople, string(itemsJSON),
	)
	if err != nil {
		return nil, fmt.Errorf("insert grocery list: %w", err)
	}

	listID, err := result.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("get list id: %w", err)
	}

	for _, rid := range allIDs {
		if _, err := tx.Exec(
			`INSERT INTO ct_recipe_overview_grocery_list_recipes (grocery_list_id, recipe_note_id) VALUES (?, ?)`,
			listID, rid,
		); err != nil {
			return nil, fmt.Errorf("insert list-recipe link: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}

	// Return the full grocery list object so the frontend can display it.
	return map[string]any{
		"grocery_list": GroceryList{
			ID:          listID,
			NumDays:     p.NumDays,
			NumPeople:   p.NumPeople,
			RecipeIDs:   allIDs,
			RecipeNames: recipeNames,
			Items:       groceryItems,
		},
	}, nil
}

// deleteGroceryListParams is the JSON body for the delete action.
type deleteGroceryListParams struct {
	ListID int64 `json:"list_id"`
}

type updateGroceryListParams struct {
	ListID int64         `json:"list_id"`
	Items  []GroceryItem `json:"items"`
}

type groceryItemGroup struct {
	Category string
	Items    []GroceryItem
}

func sortGroceryItems(items []GroceryItem) {
	sort.Slice(items, func(i, j int) bool {
		leftCategory := recipe.NormalizeIngredientCategory(items[i].Category)
		rightCategory := recipe.NormalizeIngredientCategory(items[j].Category)
		leftIdx := recipe.IngredientCategorySortIndex(leftCategory)
		rightIdx := recipe.IngredientCategorySortIndex(rightCategory)
		if leftIdx != rightIdx {
			return leftIdx < rightIdx
		}

		leftName := strings.ToLower(strings.TrimSpace(items[i].Name))
		rightName := strings.ToLower(strings.TrimSpace(items[j].Name))
		if leftName != rightName {
			return leftName < rightName
		}

		leftUnit := strings.ToLower(strings.TrimSpace(items[i].Unit))
		rightUnit := strings.ToLower(strings.TrimSpace(items[j].Unit))
		if leftUnit != rightUnit {
			return leftUnit < rightUnit
		}

		return strings.ToLower(strings.TrimSpace(items[i].Amount)) < strings.ToLower(strings.TrimSpace(items[j].Amount))
	})
}

func groupGroceryItems(items []GroceryItem) []groceryItemGroup {
	prepared := make([]GroceryItem, len(items))
	copy(prepared, items)
	prepareLoadedGroceryItems(prepared)

	groups := make([]groceryItemGroup, 0)
	currentCategory := ""
	for _, item := range prepared {
		category := recipe.NormalizeIngredientCategory(item.Category)
		item.Category = category
		if len(groups) == 0 || category != currentCategory {
			groups = append(groups, groceryItemGroup{Category: category, Items: []GroceryItem{item}})
			currentCategory = category
			continue
		}
		groups[len(groups)-1].Items = append(groups[len(groups)-1].Items, item)
	}
	return groups
}

func prepareLoadedGroceryItems(items []GroceryItem) {
	for i := range items {
		items[i].Category = recipe.NormalizeIngredientCategory(items[i].Category)
		items[i].Name = strings.TrimSpace(items[i].Name)
		items[i].Amount = strings.TrimSpace(items[i].Amount)
		items[i].Unit = strings.TrimSpace(items[i].Unit)
	}
	sortGroceryItems(items)
}

func normalizeGroceryItems(items []GroceryItem) ([]GroceryItem, error) {
	normalized := make([]GroceryItem, 0, len(items))
	for i, item := range items {
		name := strings.TrimSpace(item.Name)
		amount := strings.TrimSpace(item.Amount)
		unit := strings.TrimSpace(item.Unit)
		if name == "" {
			if amount == "" && unit == "" {
				continue
			}
			return nil, fmt.Errorf("item %d: name is required", i+1)
		}
		normalized = append(normalized, GroceryItem{
			Category: recipe.NormalizeIngredientCategory(item.Category),
			Name:     name,
			Amount:   amount,
			Unit:     unit,
		})
	}
	sortGroceryItems(normalized)
	return normalized, nil
}

func loadGroceryListByID(db *sql.DB, noteID int64, listID int64) (GroceryList, error) {
	var gl GroceryList
	var itemsJSON string

	query := `
		SELECT id, generated_at, num_days, num_people, items_json
		FROM ct_recipe_overview_grocery_lists
		WHERE id = ?
	`
	args := []any{listID}
	if noteID > 0 {
		query += ` AND note_id = ?`
		args = append(args, noteID)
	}

	err := db.QueryRow(query, args...).Scan(&gl.ID, &gl.GeneratedAt, &gl.NumDays, &gl.NumPeople, &itemsJSON)
	if err != nil {
		return gl, err
	}
	if itemsJSON != "" {
		if err := json.Unmarshal([]byte(itemsJSON), &gl.Items); err != nil {
			return gl, fmt.Errorf("unmarshal items: %w", err)
		}
		prepareLoadedGroceryItems(gl.Items)
	}

	rows, err := db.Query(`
		SELECT glr.recipe_note_id, n.title
		FROM ct_recipe_overview_grocery_list_recipes glr
		JOIN notes n ON n.id = glr.recipe_note_id
		WHERE glr.grocery_list_id = ?
		ORDER BY glr.recipe_note_id
	`, listID)
	if err != nil {
		return gl, fmt.Errorf("load list recipes: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var rid int64
		var title string
		if err := rows.Scan(&rid, &title); err != nil {
			return gl, fmt.Errorf("scan list recipe: %w", err)
		}
		gl.RecipeIDs = append(gl.RecipeIDs, rid)
		gl.RecipeNames = append(gl.RecipeNames, title)
	}
	if err := rows.Err(); err != nil {
		return gl, err
	}

	return gl, nil
}

func updateGroceryList(db *sql.DB, noteID int64, params json.RawMessage) (any, error) {
	var p updateGroceryListParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("invalid params: %w", err)
	}
	if p.ListID <= 0 {
		return nil, fmt.Errorf("list_id is required")
	}

	normalized, err := normalizeGroceryItems(p.Items)
	if err != nil {
		return nil, err
	}
	itemsJSON, err := json.Marshal(normalized)
	if err != nil {
		return nil, fmt.Errorf("marshal items: %w", err)
	}

	result, err := db.Exec(`
		UPDATE ct_recipe_overview_grocery_lists
		SET items_json = ?
		WHERE id = ? AND note_id = ?
	`, string(itemsJSON), p.ListID, noteID)
	if err != nil {
		return nil, fmt.Errorf("update grocery list: %w", err)
	}
	if rowsAffected, _ := result.RowsAffected(); rowsAffected == 0 {
		return nil, fmt.Errorf("grocery list %d not found", p.ListID)
	}

	gl, err := loadGroceryListByID(db, noteID, p.ListID)
	if err != nil {
		return nil, fmt.Errorf("load updated grocery list: %w", err)
	}
	return map[string]any{"grocery_list": gl}, nil
}

// deleteGroceryList deletes a grocery list and its recipe associations.
func deleteGroceryList(db *sql.DB, noteID int64, params json.RawMessage) (any, error) {
	var p deleteGroceryListParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("invalid params: %w", err)
	}
	if p.ListID <= 0 {
		return nil, fmt.Errorf("list_id is required")
	}

	// L-5: scope the delete to the acting overview note — a list_id guessed
	// from another overview's history must not delete across notes. CASCADE
	// handles the junction table, so a single DELETE suffices. The delete
	// stays idempotent: a missing or foreign list affects zero rows.
	_, err := db.Exec(`DELETE FROM ct_recipe_overview_grocery_lists WHERE id = ? AND note_id = ?`, p.ListID, noteID)
	if err != nil {
		return nil, fmt.Errorf("delete grocery list: %w", err)
	}
	return map[string]any{"deleted": true}, nil
}

// listGroceryLists returns all past grocery lists for this overview note.
func listGroceryLists(db *sql.DB, noteID int64) (any, error) {
	lists := []GroceryList{}

	rows, err := db.Query(`
		SELECT id, generated_at, num_days, num_people, items_json
		FROM ct_recipe_overview_grocery_lists
		WHERE note_id = ?
		ORDER BY generated_at DESC
	`, noteID)
	if err != nil {
		return nil, fmt.Errorf("query grocery lists: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var gl GroceryList
		var itemsJSON string
		if err := rows.Scan(&gl.ID, &gl.GeneratedAt, &gl.NumDays, &gl.NumPeople, &itemsJSON); err != nil {
			return nil, fmt.Errorf("scan grocery list: %w", err)
		}
		if itemsJSON != "" {
			if err := json.Unmarshal([]byte(itemsJSON), &gl.Items); err != nil {
				return nil, fmt.Errorf("unmarshal items: %w", err)
			}
			prepareLoadedGroceryItems(gl.Items)
		}

		// Load recipe IDs.
		rrows, err := db.Query(`
			SELECT recipe_note_id FROM ct_recipe_overview_grocery_list_recipes
			WHERE grocery_list_id = ?
			ORDER BY recipe_note_id
		`, gl.ID)
		if err != nil {
			return nil, fmt.Errorf("query list recipes: %w", err)
		}
		gl.RecipeIDs = []int64{}
		for rrows.Next() {
			var rid int64
			if err := rrows.Scan(&rid); err != nil {
				_ = rrows.Close()
				return nil, fmt.Errorf("scan list recipe: %w", err)
			}
			gl.RecipeIDs = append(gl.RecipeIDs, rid)
		}
		_ = rrows.Close()

		lists = append(lists, gl)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	return map[string]any{"lists": lists}, nil
}

// mergeAmounts combines two amount strings (e.g. "2" + "3" → "5" or
// "2 cups" + "3 cups" → "5 cups").
func mergeAmounts(a, b string) string {
	// Try numeric merge first.
	aNum, aUnit := splitAmount(a)
	bNum, bUnit := splitAmount(b)
	if aNum >= 0 && bNum >= 0 && aUnit == bUnit {
		return formatAmount(aNum+bNum, aUnit)
	}
	// Fallback: concatenate.
	if a != "" && b != "" {
		return a + " + " + b
	}
	if b != "" {
		return b
	}
	return a
}

// splitAmount tries to parse a numeric prefix and trailing unit from a string.
func splitAmount(s string) (float64, string) {
	s = strings.TrimSpace(s)
	if s == "" {
		return -1, ""
	}
	// Find where the number stops.
	i := 0
	for i < len(s) && (s[i] >= '0' && s[i] <= '9' || s[i] == '.' || s[i] == ',') {
		i++
	}
	if i == 0 {
		return -1, ""
	}
	numStr := strings.ReplaceAll(s[:i], ",", ".")
	num, err := strconv.ParseFloat(numStr, 64)
	if err != nil {
		return -1, ""
	}
	unit := strings.TrimSpace(s[i:])
	return num, unit
}

// formatAmount formats a numeric amount with optional unit (full precision, internal use).
func formatAmount(num float64, unit string) string {
	s := strconv.FormatFloat(num, 'f', -1, 64)
	if unit != "" {
		s += " " + unit
	}
	return s
}

// formatAmountFinal formats a numeric amount rounded to 2 decimal places for display.
func formatAmountFinal(num float64, unit string) string {
	s := strconv.FormatFloat(num, 'f', 2, 64)
	// Strip trailing zeros after decimal for readability (but keep at least 2 places).
	s = strings.TrimRight(s, "0")
	s = strings.TrimRight(s, ".")
	if unit != "" {
		s += " " + unit
	}
	return s
}

func effectiveGroceryListAmountUnit(metricAmount string, metricUnit string, nonMetricAmount string, nonMetricUnit string, metricValidated bool, factor float64) (string, string) {
	hasMetric := strings.TrimSpace(metricAmount) != "" && strings.TrimSpace(metricUnit) != ""
	hasNonMetric := strings.TrimSpace(nonMetricAmount) != "" && strings.TrimSpace(nonMetricUnit) != ""

	switch {
	case hasMetric && (!hasNonMetric || metricValidated):
		metricAmount = scaleAmountFloat(metricAmount, factor)
		return canonicalMetricAmount(metricAmount, metricUnit)
	case hasNonMetric:
		nonMetricAmount = scaleAmountFloat(nonMetricAmount, factor)
		// Round non-metric amounts to 2 decimal places for display.
		num, u := splitAmount(nonMetricAmount)
		if num >= 0 && u == "" {
			nonMetricAmount = formatAmountFinal(num, "")
		}
		return nonMetricAmount, nonMetricUnit
	default:
		return metricAmount, metricUnit
	}
}

// canonicalMetricAmount converts compatible metric units to a shared base unit
// before aggregation so values like 500 mg and 0.5 g merge correctly.
// - mass units are canonicalized to mg
// - volume units are canonicalized to ml
func canonicalMetricAmount(amount string, unit string) (string, string) {
	num, u := splitAmount(amount)
	if num < 0 || u != "" {
		return amount, unit
	}

	switch unit {
	case "mg":
		return formatAmount(num, ""), "mg"
	case "g":
		return formatAmount(num*1000, ""), "mg"
	case "kg":
		return formatAmount(num*1000*1000, ""), "mg"
	case "ml":
		return formatAmount(num, ""), "ml"
	case "l":
		return formatAmount(num*1000, ""), "ml"
	default:
		return amount, unit
	}
}

// normalizeMetricAmount normalizes amounts to the best metric unit.
// - mg >= 1,000,000 → convert to kg
// - mg >= 1000 → convert to g
// - g >= 1000 → convert to kg
// - g > 0 and < 1 → convert to mg
// - kg > 0 and < 1 → convert to g
// - ml >= 1000 → convert to l
// - l > 0 and < 1 → convert to ml
// Otherwise returns the amount and unit as-is.
// All outputs are rounded to 2 decimal places.
func normalizeMetricAmount(amount string, unit string) (string, string) {
	num, u := splitAmount(amount)
	if num < 0 || u != "" {
		return amount, unit // non-numeric or already has embedded unit
	}

	switch unit {
	case "mg":
		if num >= 1000*1000 {
			return formatAmountFinal(num/(1000*1000), ""), "kg"
		}
		if num >= 1000 {
			return formatAmountFinal(num/1000, ""), "g"
		}
	case "g":
		if num >= 1000 {
			return formatAmountFinal(num/1000, ""), "kg"
		}
		if num > 0 && num < 1 {
			return formatAmountFinal(num*1000, ""), "mg"
		}
	case "kg":
		if num > 0 && num < 1 {
			return formatAmountFinal(num*1000, ""), "g"
		}
	case "ml":
		if num >= 1000 {
			return formatAmountFinal(num/1000, ""), "l"
		}
	case "l":
		if num > 0 && num < 1 {
			return formatAmountFinal(num*1000, ""), "ml"
		}
	}
	// No conversion needed — still round to 2 decimal places.
	return formatAmountFinal(num, ""), unit
}

// scaleAmountFloat multiplies a numeric amount by a float64 factor
// (e.g. 0.5 when people=1 and recipe serves 2).
func scaleAmountFloat(amount string, factor float64) string {
	num, unit := splitAmount(amount)
	if num < 0 {
		return amount // non-numeric, leave as-is
	}
	return formatAmount(num*factor, unit)
}

// --- Print action ---

// printGroceryListParams is the JSON body for the print_grocery_list action.
type printGroceryListParams struct {
	ListID int64 `json:"list_id"`
}

// printGroceryListAction loads a grocery list from the DB, formats it for
// the thermal printer, and sends it to the device. L-5: the load is scoped
// to the acting overview note (noteID), so another overview's list_id cannot
// be printed through this note.
func printGroceryListAction(db *sql.DB, noteID int64, params json.RawMessage) (any, error) {
	var p printGroceryListParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("invalid params: %w", err)
	}
	if p.ListID <= 0 {
		return nil, fmt.Errorf("list_id is required")
	}

	gl, err := loadGroceryListByID(db, noteID, p.ListID)
	if err != nil {
		return nil, fmt.Errorf("grocery list %d: %w", p.ListID, err)
	}

	// Format.
	buf := FormatGroceryListReceipt(gl)

	// Connect to printer.
	prDev, err := printer.FindPrinter()
	if err != nil {
		preview := FormatGroceryListText(gl)
		return map[string]any{
			"printed": false,
			"preview": preview,
			"error":   err.Error(),
		}, nil
	}

	if err := printer.SendAndCut(prDev, buf); err != nil {
		return nil, fmt.Errorf("send to printer: %w", err)
	}

	return map[string]any{"printed": true}, nil
}
