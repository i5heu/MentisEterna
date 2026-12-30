package recipeoverview

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
	"github.com/i5heu/MentisEterna/pkg/notetype/recipe"
)

// TestCovro_FormatCategoryHeading covers every category heading plus the
// fallback. Failure mode prevented: untranslated or empty category headings
// on printed grocery lists.
func TestCovro_FormatCategoryHeading(t *testing.T) {
	cases := map[string]struct {
		in   string
		want string
	}{
		"vegetables":     {in: "vegetables", want: "Vegetables"},
		"fruit":          {in: "fruit", want: "Fruit"},
		"meat":           {in: "meat", want: "Meat"},
		"dairy":          {in: "dairy", want: "Dairy"},
		"fish":           {in: "fish", want: "Fish"},
		"chilled & deli": {in: "chilled & deli", want: "Chilled & Deli"},
		"frozen":         {in: "frozen", want: "Frozen"},
		"spices":         {in: "spices", want: "Spices"},
		"beverages":      {in: "beverages", want: "Beverages"},
		"household":      {in: "household", want: "Household"},
		"other":          {in: "other", want: "Other"},
		"unknown":        {in: "not-a-category", want: "Other"},
		"empty":          {in: "", want: "Other"},
		"case variant":   {in: " DAIRY ", want: "Dairy"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := formatCategoryHeading(tc.in); got != tc.want {
				t.Fatalf("formatCategoryHeading(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestCovro_FormatGroceryListReceipt_Branches covers the receipt formatter's
// conditional branches. Failure mode prevented: empty lists, missing days or
// long names producing malformed receipts.
func TestCovro_FormatGroceryListReceipt_Branches(t *testing.T) {
	t.Run("empty items and no recipes and no days", func(t *testing.T) {
		buf := FormatGroceryListReceipt(GroceryList{NumPeople: 2})
		out := string(buf.Bytes())
		if !strings.Contains(out, "(none)") {
			t.Fatalf("expected (none) marker, got %q", out)
		}
		if strings.Contains(out, "Recipes:") {
			t.Fatalf("unexpected Recipes section, got %q", out)
		}
		if strings.Contains(out, "days") {
			t.Fatalf("num_days=0 must omit days, got %q", out)
		}
		if !strings.Contains(out, "2 people") {
			t.Fatalf("expected people line, got %q", out)
		}
	})

	t.Run("days and recipe names included", func(t *testing.T) {
		gl := GroceryList{
			NumPeople:   3,
			NumDays:     5,
			RecipeNames: []string{"Soup", "Bread"},
			Items:       []GroceryItem{{Category: "dairy", Name: "Milk", Amount: "1", Unit: "l"}},
		}
		out := string(FormatGroceryListReceipt(gl).Bytes())
		if !strings.Contains(out, "3 people, 5 days") {
			t.Fatalf("expected config line, got %q", out)
		}
		if !strings.Contains(out, "Recipes:") || !strings.Contains(out, "Soup") || !strings.Contains(out, "Bread") {
			t.Fatalf("expected recipe names, got %q", out)
		}
		if !strings.Contains(out, "Dairy") {
			t.Fatalf("expected category heading, got %q", out)
		}
	})

	t.Run("spacer line every third item in a group", func(t *testing.T) {
		items := make([]GroceryItem, 0, 7)
		for i := 0; i < 7; i++ {
			items = append(items, GroceryItem{Category: "vegetables", Name: fmt.Sprintf("Item%d", i), Amount: "1", Unit: "pcs"})
		}
		out := FormatGroceryListText(GroceryList{NumPeople: 1, Items: items})
		lines := strings.Split(out, "\n")
		dashLine := strings.Repeat("-", groceryPrintWidth)
		// spacerAfter reports whether a full-width dash line directly follows
		// the line containing the given item name.
		spacerAfter := func(name string) bool {
			for i, line := range lines {
				if strings.Contains(line, name) && i+1 < len(lines) && lines[i+1] == dashLine {
					return true
				}
			}
			return false
		}
		// Spacer before index 3 and 6 (0-indexed) → after Item2 and Item5.
		if !spacerAfter("Item2") {
			t.Fatalf("expected spacer after Item2, got:\n%s", out)
		}
		if !spacerAfter("Item5") {
			t.Fatalf("expected spacer after Item5, got:\n%s", out)
		}
		if spacerAfter("Item1") || spacerAfter("Item3") {
			t.Fatalf("unexpected spacer position, got:\n%s", out)
		}
	})

	t.Run("long item name truncated and amountless item printed bare", func(t *testing.T) {
		gl := GroceryList{
			NumPeople: 1,
			Items: []GroceryItem{
				{Category: "other", Name: strings.Repeat("x", 60), Amount: "1", Unit: "pcs"},
				{Category: "other", Name: "Salt"},
			},
		}
		text := FormatGroceryListText(gl)
		if strings.Contains(text, strings.Repeat("x", 60)) {
			t.Fatalf("untruncated name in text output:\n%s", text)
		}
		if !strings.Contains(text, "…") {
			t.Fatalf("expected ellipsis in text output:\n%s", text)
		}
		if !strings.Contains(text, " Salt\n") {
			t.Fatalf("expected bare amountless item line:\n%s", text)
		}

		// The ESC/POS buffer encodes … as '.' under PC437; assert truncation
		// via absence of the full name and presence of the amount.
		out := string(FormatGroceryListReceipt(gl).Bytes())
		if strings.Contains(out, strings.Repeat("x", 60)) {
			t.Fatalf("untruncated name in receipt: %q", out)
		}
		if !strings.Contains(out, "1 pcs") {
			t.Fatalf("amount missing from receipt: %q", out)
		}
	})

	t.Run("long recipe name truncated", func(t *testing.T) {
		gl := GroceryList{
			NumPeople:   1,
			RecipeNames: []string{strings.Repeat("y", 80)},
			Items:       []GroceryItem{{Category: "other", Name: "A", Amount: "1", Unit: "pcs"}},
		}
		text := FormatGroceryListText(gl)
		if strings.Contains(text, strings.Repeat("y", 80)) {
			t.Fatalf("untruncated recipe name:\n%s", text)
		}
	})
}

// TestCovro_FormatGroceryListText_Branches covers the plain-text formatter's
// conditional branches (mirror of the receipt ones).
func TestCovro_FormatGroceryListText_Branches(t *testing.T) {
	t.Run("empty list", func(t *testing.T) {
		out := FormatGroceryListText(GroceryList{NumPeople: 1})
		if !strings.Contains(out, "(none)") {
			t.Fatalf("expected (none), got:\n%s", out)
		}
		if !strings.Contains(out, "Grocery List") {
			t.Fatalf("expected title, got:\n%s", out)
		}
	})

	t.Run("group heading and indentation", func(t *testing.T) {
		out := FormatGroceryListText(GroceryList{
			NumPeople: 1,
			Items: []GroceryItem{
				{Category: "fruit", Name: "Apple", Amount: "2", Unit: "pcs"},
				{Category: "fruit", Name: "Banana", Amount: "3", Unit: "pcs"},
			},
		})
		if !strings.Contains(out, "\nFruit\n") {
			t.Fatalf("expected Fruit heading at far left:\n%s", out)
		}
		if !strings.Contains(out, " Apple") || !strings.Contains(out, "2 pcs") {
			t.Fatalf("expected item rows:\n%s", out)
		}
	})
}

// TestCovro_PrintGroceryListAction covers the print action's error, preview
// and success branches hermetically. Failure mode prevented: printer absence
// crashing the action instead of returning a preview, and invalid input being
// silently ignored.
func TestCovro_PrintGroceryListAction(t *testing.T) {
	newDB := func(t *testing.T) (*db.DB, int64) {
		t.Helper()
		d := plugintest.DB(t, &RecipeOverviewPlugin{})
		if err := (&recipe.RecipePlugin{}).InitSchema(d.DB); err != nil {
			t.Fatalf("recipe InitSchema: %v", err)
		}
		overviewNote := covroOverviewNote(t, d, "Overview")
		return d, overviewNote
	}

	t.Run("invalid params json", func(t *testing.T) {
		d, overviewNote := newDB(t)
		defer func() { _ = d.Close() }()
		_, err := printGroceryListAction(d.DB, overviewNote, json.RawMessage(`{"list_id":`))
		if err == nil || !strings.Contains(err.Error(), "invalid params") {
			t.Fatalf("expected invalid params error, got: %v", err)
		}
	})

	t.Run("missing list id", func(t *testing.T) {
		d, overviewNote := newDB(t)
		defer func() { _ = d.Close() }()
		if _, err := printGroceryListAction(d.DB, overviewNote, nil); err == nil || !strings.Contains(err.Error(), "invalid params") {
			t.Fatalf("nil params: expected invalid params error, got: %v", err)
		}
		for _, params := range []json.RawMessage{json.RawMessage(`{}`), json.RawMessage(`{"list_id":0}`)} {
			_, err := printGroceryListAction(d.DB, overviewNote, params)
			if err == nil || !strings.Contains(err.Error(), "list_id is required") {
				t.Fatalf("params %s: expected list_id error, got: %v", params, err)
			}
		}
	})

	t.Run("list not found", func(t *testing.T) {
		d, overviewNote := newDB(t)
		defer func() { _ = d.Close() }()
		_, err := printGroceryListAction(d.DB, overviewNote, json.RawMessage(`{"list_id":999999}`))
		if err == nil || !strings.Contains(err.Error(), "grocery list 999999") {
			t.Fatalf("expected not-found error, got: %v", err)
		}
	})

	t.Run("no printer returns preview", func(t *testing.T) {
		// Hermetic while no printer device is configured and no /dev/usb/lp*
		// nodes exist (verified in the test environment).
		covroSetPrinterDevice(t, "")
		d, overviewNote := newDB(t)
		defer func() { _ = d.Close() }()
		noteID := covroRecipeNote(t, d, "Preview Soup")
		if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, amount, unit, metric_validated, sort_order) VALUES (?, 'Water', '100', 'ml', 1, 0)`, noteID); err != nil {
			t.Fatalf("insert: %v", err)
		}
		generated, err := generateGroceryList(d.DB, overviewNote, covroGenParams([]int64{noteID}, nil, 8, 1))
		if err != nil {
			t.Fatalf("generate: %v", err)
		}
		gl := covroExtractList(t, generated)

		result, err := printGroceryListAction(d.DB, overviewNote, json.RawMessage(fmt.Sprintf(`{"list_id":%d}`, gl.ID)))
		if err != nil {
			t.Fatalf("expected preview fallback, got error: %v", err)
		}
		m := result.(map[string]any)
		if m["printed"] != false {
			t.Fatalf("expected printed=false, got %v", m)
		}
		preview, _ := m["preview"].(string)
		if !strings.Contains(preview, "Grocery List") || !strings.Contains(preview, "Water") {
			t.Fatalf("preview missing content:\n%s", preview)
		}
		if errStr, _ := m["error"].(string); errStr == "" {
			t.Fatalf("expected error detail: %v", m)
		}
	})

	t.Run("prints to configured device file", func(t *testing.T) {
		covroFastPrinterWrite(t)
		devicePath := filepath.Join(t.TempDir(), "printer.dev")
		if err := os.WriteFile(devicePath, nil, 0o600); err != nil {
			t.Fatalf("create device file: %v", err)
		}
		covroSetPrinterDevice(t, devicePath)

		d, overviewNote := newDB(t)
		defer func() { _ = d.Close() }()
		noteID := covroRecipeNote(t, d, "Print Soup")
		if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, amount, unit, metric_validated, sort_order) VALUES (?, 'Water', '100', 'ml', 1, 0)`, noteID); err != nil {
			t.Fatalf("insert: %v", err)
		}
		generated, err := generateGroceryList(d.DB, overviewNote, covroGenParams([]int64{noteID}, nil, 8, 1))
		if err != nil {
			t.Fatalf("generate: %v", err)
		}
		gl := covroExtractList(t, generated)

		result, err := printGroceryListAction(d.DB, overviewNote, json.RawMessage(fmt.Sprintf(`{"list_id":%d}`, gl.ID)))
		if err != nil {
			t.Fatalf("printGroceryListAction: %v", err)
		}
		if result.(map[string]any)["printed"] != true {
			t.Fatalf("expected printed=true, got %v", result)
		}
		written, err := os.ReadFile(devicePath)
		if err != nil {
			t.Fatalf("read device file: %v", err)
		}
		if len(written) == 0 || written[0] != 0x1B || written[1] != '@' {
			t.Fatalf("expected ESC/POS init bytes, got %v", written[:min(len(written), 8)])
		}
		if !strings.Contains(string(written), "Grocery List") || !strings.Contains(string(written), "Water") {
			t.Fatalf("expected list content in printed bytes")
		}
	})
}
