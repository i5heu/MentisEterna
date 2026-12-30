// Package recipe implements a "recipe" note type that stores a recipe as
// multiple ingredient rows (name, amount, unit) in its own table.
package recipe

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"strings"

	"github.com/i5heu/MentisEterna/pkg/notetype"
	"github.com/i5heu/MentisEterna/pkg/printer"
)

const pluginID = "recipe"

var validUnits = map[string]bool{
	"mg":  true,
	"g":   true,
	"kg":  true,
	"ml":  true,
	"l":   true,
	"pcs": true,
}

var validNonMetricUnits = map[string]bool{
	"teaspoon":   true,
	"tablespoon": true,
	"cup":        true,
}

// IngredientRow represents a single ingredient in a recipe.
type IngredientRow struct {
	ID                    int64  `json:"id"`
	Name                  string `json:"name"`
	Prepare               string `json:"prepare"`
	Amount                string `json:"amount"` // stored as string to support "1-2", "to taste", etc.
	Unit                  string `json:"unit"`
	NonMetricAmount       string `json:"non_metric_amount"`
	NonMetricUnit         string `json:"non_metric_unit"`
	MetricValidated       bool   `json:"metric_validated"`
	GroceryCategory       string `json:"grocery_category,omitempty"`
	GroceryCategoryManual bool   `json:"grocery_category_manual,omitempty"`
	SortOrder             int    `json:"-"`
}

// Payload is the JSON structure the frontend sends for a recipe note.
type Payload struct {
	Ingredients           []IngredientRow `json:"ingredients"`
	IngredientOrderManual bool            `json:"ingredient_order_manual,omitempty"`
	Servings              string          `json:"servings"`
	AttentionTime         string          `json:"attention_time"`
	TotalTime             string          `json:"total_time"`
	GramsPerServing       string          `json:"grams_per_serving"`
	KcalPerServing        string          `json:"kcal_per_serving"`
	Rating                int             `json:"rating"`
	Freezable             bool            `json:"freezable"`
	PreCookServings       string          `json:"pre_cook_servings"`
}

type RecipePlugin struct{}

func init() {
	notetype.Register(&RecipePlugin{})
}

func (p *RecipePlugin) ID() string { return pluginID }

func (p *RecipePlugin) InitSchema(db notetype.SchemaDB) error {
	var err error
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS ct_recipe_ingredients (
			id                      INTEGER PRIMARY KEY AUTOINCREMENT,
			note_id                 INTEGER NOT NULL,
			name                    TEXT    NOT NULL,
			prepare                 TEXT    NOT NULL DEFAULT '',
			amount                  TEXT    NOT NULL DEFAULT '',
			unit                    TEXT    NOT NULL DEFAULT '',
			non_metric_amount       TEXT    NOT NULL DEFAULT '',
			non_metric_unit         TEXT    NOT NULL DEFAULT '',
			metric_validated        INTEGER NOT NULL DEFAULT 0,
			grocery_category        TEXT    NOT NULL DEFAULT '',
			grocery_category_manual INTEGER NOT NULL DEFAULT 0,
			sort_order              INTEGER NOT NULL DEFAULT 0,
			FOREIGN KEY(note_id) REFERENCES notes(id) ON DELETE CASCADE
		);
		CREATE INDEX IF NOT EXISTS idx_ct_recipe_ingredients_note
			ON ct_recipe_ingredients(note_id);
	`); err != nil {
		return err
	}
	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS ct_recipe_meta (
			id                      INTEGER PRIMARY KEY AUTOINCREMENT,
			note_id                 INTEGER NOT NULL UNIQUE,
			servings                TEXT    NOT NULL DEFAULT '',
			attention_time          TEXT    NOT NULL DEFAULT '',
			total_time              TEXT    NOT NULL DEFAULT '',
			grams_per_serving       TEXT    NOT NULL DEFAULT '',
			kcal_per_serving        TEXT    NOT NULL DEFAULT '',
			rating                  INTEGER NOT NULL DEFAULT 0,
			freezable               INTEGER NOT NULL DEFAULT 0,
			pre_cook_servings       TEXT    NOT NULL DEFAULT '',
			ingredient_order_manual INTEGER NOT NULL DEFAULT 0,
			FOREIGN KEY(note_id) REFERENCES notes(id) ON DELETE CASCADE
		);
		CREATE INDEX IF NOT EXISTS idx_ct_recipe_meta_note
			ON ct_recipe_meta(note_id);
	`)
	if err != nil {
		return err
	}
	// Migrations for databases created before newer columns existed.
	if err := notetype.ExecAddColumn(db, `ALTER TABLE ct_recipe_meta ADD COLUMN pre_cook_servings TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := notetype.ExecAddColumn(db, `ALTER TABLE ct_recipe_meta ADD COLUMN rating INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := notetype.ExecAddColumn(db, `ALTER TABLE ct_recipe_meta ADD COLUMN ingredient_order_manual INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := notetype.ExecAddColumn(db, `ALTER TABLE ct_recipe_ingredients ADD COLUMN prepare TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := notetype.ExecAddColumn(db, `ALTER TABLE ct_recipe_ingredients ADD COLUMN non_metric_amount TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := notetype.ExecAddColumn(db, `ALTER TABLE ct_recipe_ingredients ADD COLUMN non_metric_unit TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := notetype.ExecAddColumn(db, `ALTER TABLE ct_recipe_ingredients ADD COLUMN metric_validated INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := notetype.ExecAddColumn(db, `ALTER TABLE ct_recipe_ingredients ADD COLUMN grocery_category TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := notetype.ExecAddColumn(db, `ALTER TABLE ct_recipe_ingredients ADD COLUMN grocery_category_manual INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	return nil
}

func (p *RecipePlugin) CronJobs() []notetype.CronJob {
	return nil // no background jobs for individual recipes
}

func (p *RecipePlugin) Manifest() notetype.Manifest {
	return notetype.Manifest{
		ID:            "recipe",
		Label:         "Recipe",
		Description:   "A recipe with ingredients, servings, and timing info",
		Category:      "Cooking",
		SortOrder:     200,
		DefaultConfig: json.RawMessage(`{"ingredients":[],"ingredient_order_manual":false,"servings":"","attention_time":"","total_time":"","grams_per_serving":"","kcal_per_serving":"","rating":0,"freezable":false,"pre_cook_servings":""}`),
		Editor: notetype.EditorMeta{Mode: "custom", Schema: json.RawMessage(`[
	{
		"$el": "h3",
		"children": "Ingredients"
	},
	{
		"$formkit": "list",
		"name": "ingredients",
		"children": [
			{
				"$formkit": "text",
				"name": "name",
				"label": "Name",
				"validation": "required"
			},
			{
				"$formkit": "text",
				"name": "prepare",
				"label": "Prepare"
			},
			{
				"$formkit": "text",
				"name": "amount",
				"label": "Amount"
			},
			{
				"$formkit": "text",
				"name": "unit",
				"label": "Unit"
			},
			{
				"$formkit": "text",
				"name": "non_metric_amount",
				"label": "Non-Metric Amount"
			},
			{
				"$formkit": "text",
				"name": "non_metric_unit",
				"label": "Non-Metric Unit"
			},
			{
				"$formkit": "checkbox",
				"name": "metric_validated",
				"label": "Metric Validated"
			}
		]
	},
	{
		"$el": "h3",
		"children": "Details"
	},
	{
		"$formkit": "text",
		"name": "servings",
		"label": "Servings"
	},
	{
		"$formkit": "text",
		"name": "attention_time",
		"label": "Attention Time"
	},
	{
		"$formkit": "text",
		"name": "total_time",
		"label": "Total Time"
	},
	{
		"$formkit": "text",
		"name": "grams_per_serving",
		"label": "Grams per Serving"
	},
	{
		"$formkit": "text",
		"name": "kcal_per_serving",
		"label": "Kcal per Serving"
	},
	{
		"$formkit": "range",
		"name": "rating",
		"label": "Rating",
		"min": "0",
		"max": "10",
		"step": "1"
	},
	{
		"$formkit": "checkbox",
		"name": "freezable",
		"label": "Freezable"
	},
	{
		"$el": "h3",
		"children": "Meal Prep (freezable only)"
	},
	{
		"$formkit": "text",
		"name": "pre_cook_servings",
		"label": "Pre-Cook Servings"
	}
]`)},
		Viewer:     notetype.ViewerMeta{Mode: "custom"},
		HasConfig:  true,
		HasView:    false,
		HasActions: true,
		Actions: []notetype.ActionMeta{
			{
				ID:              "print_recipe",
				Label:           "Print Recipe",
				Description:     "Format and print this recipe on the thermal receipt printer",
				ParamsSchema:    json.RawMessage(`{"type":"object","properties":{"device_path":{"type":"string","description":"Optional printer device node (allowlisted: /dev/usb/lpN, /dev/lpN, /dev/usblpN, or the configured [printer] device)"},"display_servings":{"oneOf":[{"type":"string"},{"type":"number"}],"description":"Optional serving count used to scale printed ingredient amounts."}},"additionalProperties":false}`),
				Dangerous:       true,
				RefreshStrategy: "none",
				SuccessMessage:  "Recipe printed",
			},
			{
				ID:              "import_recipes_json",
				Label:           "Import Recipes JSON",
				Description:     "Replace this recipe with the first imported recipe and create additional recipe notes for the remaining items",
				ParamsSchema:    json.RawMessage(`{"type":"object","properties":{"import_json":{"type":"string","description":"JSON document containing a top-level recipes array"}},"required":["import_json"],"additionalProperties":false}`),
				Dangerous:       false,
				RefreshStrategy: "reload",
				SuccessMessage:  "Recipes imported",
			},
		},
	}
}

func (p *RecipePlugin) ValidateConfig(payload json.RawMessage) error {
	if len(payload) == 0 {
		return nil // optional
	}
	var pld Payload
	if err := json.Unmarshal(payload, &pld); err != nil {
		return fmt.Errorf("recipe: invalid payload: %w", err)
	}
	if pld.Rating < 0 || pld.Rating > 10 {
		return fmt.Errorf("recipe: rating must be between 0 and 10")
	}
	for i, ing := range pld.Ingredients {
		if strings.TrimSpace(ing.Name) == "" {
			return fmt.Errorf("recipe: ingredient %d: name is required", i+1)
		}

		amount := strings.TrimSpace(ing.Amount)
		unit := strings.TrimSpace(ing.Unit)
		if amount != "" || unit != "" {
			if !validUnits[unit] {
				return fmt.Errorf("recipe: ingredient %d: unit %q is not a valid metric unit (use mg, g, kg, ml, l, pcs)", i+1, unit)
			}
			if strings.Contains(amount, ",") {
				return fmt.Errorf("recipe: ingredient %d: amount must use dot as decimal separator, not comma", i+1)
			}
		}

		nonMetricAmount := strings.TrimSpace(ing.NonMetricAmount)
		nonMetricUnit := strings.TrimSpace(ing.NonMetricUnit)
		if nonMetricAmount != "" || nonMetricUnit != "" {
			if !validNonMetricUnits[nonMetricUnit] {
				return fmt.Errorf("recipe: ingredient %d: non-metric unit %q is not valid (use teaspoon, tablespoon, cup)", i+1, nonMetricUnit)
			}
		}
	}
	return nil
}

func (p *RecipePlugin) SaveConfig(ctx context.Context, tx *sql.Tx, userID int, noteID int64, config json.RawMessage) error {
	if len(config) == 0 {
		return nil
	}
	var payload Payload
	if err := json.Unmarshal(config, &payload); err != nil {
		return fmt.Errorf("recipe: unmarshal payload: %w", err)
	}

	// Delete old ingredients and insert new ones (simpler than diffing).
	if _, err := tx.Exec(`DELETE FROM ct_recipe_ingredients WHERE note_id = ?`, noteID); err != nil {
		return fmt.Errorf("recipe: delete old ingredients: %w", err)
	}

	for i, ing := range payload.Ingredients {
		metricValidated := 0
		if ing.MetricValidated {
			metricValidated = 1
		}
		groceryCategoryManual := 0
		if ing.GroceryCategoryManual {
			groceryCategoryManual = 1
		}
		if _, err := tx.Exec(
			`INSERT INTO ct_recipe_ingredients (note_id, name, prepare, amount, unit, non_metric_amount, non_metric_unit, metric_validated, grocery_category, grocery_category_manual, sort_order) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			noteID,
			strings.TrimSpace(ing.Name),
			strings.TrimSpace(ing.Prepare),
			strings.TrimSpace(ing.Amount),
			strings.TrimSpace(ing.Unit),
			strings.TrimSpace(ing.NonMetricAmount),
			strings.TrimSpace(ing.NonMetricUnit),
			metricValidated,
			NormalizeIngredientCategory(ing.GroceryCategory),
			groceryCategoryManual,
			i,
		); err != nil {
			return fmt.Errorf("recipe: insert ingredient %d: %w", i, err)
		}
	}

	// Upsert recipe metadata.
	freezableInt := 0
	if payload.Freezable {
		freezableInt = 1
	}
	ingredientOrderManualInt := 0
	if payload.IngredientOrderManual {
		ingredientOrderManualInt = 1
	}
	if _, err := tx.Exec(`
		INSERT INTO ct_recipe_meta (note_id, servings, attention_time, total_time, grams_per_serving, kcal_per_serving, rating, freezable, pre_cook_servings, ingredient_order_manual)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(note_id) DO UPDATE SET
			servings                = excluded.servings,
			attention_time          = excluded.attention_time,
			total_time              = excluded.total_time,
			grams_per_serving       = excluded.grams_per_serving,
			kcal_per_serving        = excluded.kcal_per_serving,
			rating                  = excluded.rating,
			freezable               = excluded.freezable,
			pre_cook_servings       = excluded.pre_cook_servings,
			ingredient_order_manual = excluded.ingredient_order_manual`,
		noteID,
		strings.TrimSpace(payload.Servings),
		strings.TrimSpace(payload.AttentionTime),
		strings.TrimSpace(payload.TotalTime),
		strings.TrimSpace(payload.GramsPerServing),
		strings.TrimSpace(payload.KcalPerServing),
		payload.Rating,
		freezableInt,
		strings.TrimSpace(payload.PreCookServings),
		ingredientOrderManualInt,
	); err != nil {
		return fmt.Errorf("recipe: upsert meta: %w", err)
	}

	return nil
}

// HandleAction implements the notetype.ActionHandler interface.
func (p *RecipePlugin) HandleAction(ctx context.Context, db *sql.DB, userID int, noteID int64, actionID string, params json.RawMessage) (any, error) {
	switch actionID {
	case "print_recipe":
		if db == nil {
			return nil, fmt.Errorf("no database available")
		}
		return p.printRecipe(ctx, db, userID, noteID, params)
	case "import_recipes_json":
		if db == nil {
			return nil, fmt.Errorf("no database available")
		}
		return p.importRecipesJSON(ctx, db, userID, noteID, params)
	default:
		return nil, fmt.Errorf("%w: %s", notetype.ErrUnknownAction, actionID)
	}
}

// printRecipeParams is the JSON body for the print_recipe action.
type printRecipeParams struct {
	DevicePath      string `json:"device_path"`
	DisplayServings string `json:"display_servings"`
}

// printRecipe loads the recipe config + note title, formats it for the
// thermal printer, and sends it to the device.
func (p *RecipePlugin) printRecipe(ctx context.Context, db *sql.DB, userID int, noteID int64, params json.RawMessage) (any, error) {
	var pr printRecipeParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &pr); err != nil {
			return nil, fmt.Errorf("recipe: invalid print params: %w", err)
		}
	}

	// Load the recipe payload.
	config, err := p.LoadConfig(ctx, db, userID, noteID)
	if err != nil {
		return nil, fmt.Errorf("recipe: load config for print: %w", err)
	}

	var payload Payload
	if err := json.Unmarshal(config, &payload); err != nil {
		return nil, fmt.Errorf("recipe: unmarshal config for print: %w", err)
	}
	payload = ScalePayloadForServings(payload, pr.DisplayServings)

	// Get the note title and latest body.
	var title, body string
	if err := db.QueryRow(`SELECT title FROM notes WHERE id = ?`, noteID).Scan(&title); err != nil {
		return nil, fmt.Errorf("recipe: get title for print: %w", err)
	}
	// Latest body from the updates table.
	_ = db.QueryRow(`SELECT body FROM updates WHERE note_id = ? ORDER BY id DESC LIMIT 1`, noteID).Scan(&body)

	// Build the ESC/POS buffer.
	buf := FormatRecipeReceiptWithImages(payload, title, body, func(b *printer.Buf, fileID int64) error {
		return PrintNoteImage(ctx, b, db, fileID)
	})

	// Connect to the printer. A client-supplied device_path is allowlisted to
	// real printer device nodes (or the operator-configured device): without
	// this check the parameter was an arbitrary-file-overwrite primitive.
	var prDev printer.Printer
	if pr.DevicePath != "" {
		if err := printer.ValidateDevicePath(pr.DevicePath); err != nil {
			return nil, err
		}
		prDev, err = printer.NewFilePrinter(pr.DevicePath)
	} else {
		prDev, err = printer.FindPrinter()
	}
	if err != nil {
		// If printer isn't available, return a plain-text preview instead.
		preview := RecipeTextPrint(payload, title, body)
		log.Printf("printer not available (%v), returning preview", err)
		return map[string]any{
			"printed": false,
			"preview": preview,
			"error":   err.Error(),
		}, nil
	}

	// Send and cut.
	if err := printer.SendAndCut(prDev, buf); err != nil {
		return nil, fmt.Errorf("recipe: send to printer: %w", err)
	}

	return map[string]any{
		"printed": true,
		"device":  pr.DevicePath,
	}, nil
}

func sortRecipeIngredients(ingredients []IngredientRow, manual bool) {
	if len(ingredients) < 2 {
		return
	}

	sort.SliceStable(ingredients, func(i, j int) bool {
		left := ingredients[i]
		right := ingredients[j]
		if manual {
			if left.SortOrder != right.SortOrder {
				return left.SortOrder < right.SortOrder
			}
			if left.ID != right.ID {
				return left.ID < right.ID
			}
			return normalizeIngredientText(left.Name) < normalizeIngredientText(right.Name)
		}

		leftCategory := IngredientCategorySortIndex(left.GroceryCategory)
		rightCategory := IngredientCategorySortIndex(right.GroceryCategory)
		if leftCategory != rightCategory {
			return leftCategory < rightCategory
		}

		leftName := normalizeIngredientText(left.Name)
		rightName := normalizeIngredientText(right.Name)
		if leftName != rightName {
			return leftName < rightName
		}
		if left.SortOrder != right.SortOrder {
			return left.SortOrder < right.SortOrder
		}
		return left.ID < right.ID
	})
}

func (p *RecipePlugin) LoadConfig(ctx context.Context, db *sql.DB, userID int, noteID int64) (json.RawMessage, error) {
	// Load ingredients.
	rows, err := db.Query(
		`SELECT id, name, prepare, amount, unit, non_metric_amount, non_metric_unit, metric_validated, COALESCE(grocery_category, ''), COALESCE(grocery_category_manual, 0), COALESCE(sort_order, 0) FROM ct_recipe_ingredients WHERE note_id = ? ORDER BY sort_order, id`,
		noteID,
	)
	if err != nil {
		return nil, fmt.Errorf("recipe: load ingredients: %w", err)
	}
	defer func() { _ = rows.Close() }()

	ingredients := []IngredientRow{}
	for rows.Next() {
		var ing IngredientRow
		var metricValidatedInt int
		var groceryCategoryManualInt int
		if err := rows.Scan(&ing.ID, &ing.Name, &ing.Prepare, &ing.Amount, &ing.Unit, &ing.NonMetricAmount, &ing.NonMetricUnit, &metricValidatedInt, &ing.GroceryCategory, &groceryCategoryManualInt, &ing.SortOrder); err != nil {
			return nil, fmt.Errorf("recipe: scan ingredient: %w", err)
		}
		ing.MetricValidated = metricValidatedInt != 0
		ing.GroceryCategory = NormalizeIngredientCategory(ing.GroceryCategory)
		ing.GroceryCategoryManual = groceryCategoryManualInt != 0
		ingredients = append(ingredients, ing)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Load metadata.
	payload := Payload{Ingredients: ingredients}
	var freezableInt int
	var ingredientOrderManualInt int
	err = db.QueryRow(
		`SELECT servings, attention_time, total_time, grams_per_serving, kcal_per_serving, rating, freezable, pre_cook_servings, COALESCE(ingredient_order_manual, 0)
		 FROM ct_recipe_meta WHERE note_id = ?`,
		noteID,
	).Scan(
		&payload.Servings,
		&payload.AttentionTime,
		&payload.TotalTime,
		&payload.GramsPerServing,
		&payload.KcalPerServing,
		&payload.Rating,
		&freezableInt,
		&payload.PreCookServings,
		&ingredientOrderManualInt,
	)
	if err != nil && err != sql.ErrNoRows {
		return nil, fmt.Errorf("recipe: load meta: %w", err)
	}
	payload.Freezable = freezableInt != 0
	payload.IngredientOrderManual = ingredientOrderManualInt != 0
	sortRecipeIngredients(payload.Ingredients, payload.IngredientOrderManual)

	result, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("recipe: marshal payload: %w", err)
	}
	return json.RawMessage(result), nil
}
