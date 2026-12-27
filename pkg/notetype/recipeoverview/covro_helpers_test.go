package recipeoverview

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/i5heu/MentisEterna/internal/config"
	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
	"github.com/i5heu/MentisEterna/pkg/notetype/recipe"
)

// covroFileDB opens a file-backed database with both plugin schemas
// installed.
//
// Why not plugintest.DB: plugintest.DB uses db.OpenInMemory, which pins
// SetMaxOpenConns(1). BuildView and listGroceryLists issue a nested query
// (load list recipes) while iterating the grocery-list rows, which deadlocks
// on a single connection as soon as one grocery list exists. A file-backed
// WAL database permits the second connection those code paths need. This is a
// test-harness workaround for a real robustness finding (reported separately);
// the database remains fully hermetic (t.TempDir) and deterministic.
func covroFileDB(t *testing.T) *db.DB {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "covro.db"))
	if err != nil {
		t.Fatalf("open file db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if err := (&RecipeOverviewPlugin{}).InitSchema(d.DB); err != nil {
		t.Fatalf("overview InitSchema: %v", err)
	}
	if err := (&recipe.RecipePlugin{}).InitSchema(d.DB); err != nil {
		t.Fatalf("recipe InitSchema: %v", err)
	}
	return d
}

// covroRecipeNote creates a recipe note (schema already installed on d).
func covroRecipeNote(t *testing.T, d *db.DB, title string) int64 {
	t.Helper()
	return plugintest.CreateNote(t, d, title, &recipe.RecipePlugin{})
}

// covroOverviewNote creates a recipe_overview note (schema already installed).
func covroOverviewNote(t *testing.T, d *db.DB, title string) int64 {
	t.Helper()
	return plugintest.CreateNote(t, d, title, &RecipeOverviewPlugin{})
}

// covroExtractList extracts the GroceryList from an action result map.
func covroExtractList(t *testing.T, result any) GroceryList {
	t.Helper()
	m, ok := result.(map[string]any)
	if !ok {
		t.Fatalf("expected map result, got %T", result)
	}
	raw, ok := m["grocery_list"]
	if !ok {
		t.Fatalf("expected grocery_list key in %v", m)
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("marshal grocery list: %v", err)
	}
	var gl GroceryList
	if err := json.Unmarshal(encoded, &gl); err != nil {
		t.Fatalf("unmarshal grocery list: %v", err)
	}
	return gl
}

// covroFastPrinterWrite makes printer writes single-chunk so print-action
// tests never hit the throttled-write delay. Restores the previous value on
// cleanup. (WriteDelayMS=0 would select the 50ms default, not disable it.)
func covroFastPrinterWrite(t *testing.T) {
	t.Helper()
	old := config.Get().Printer.WriteChunkBytes
	config.Get().Printer.WriteChunkBytes = 1 << 20
	t.Cleanup(func() { config.Get().Printer.WriteChunkBytes = old })
}

// covroSetPrinterDevice points printer discovery at a temp file (or clears
// it) and restores the previous value on cleanup.
func covroSetPrinterDevice(t *testing.T, device string) {
	t.Helper()
	old := config.Get().Printer.Device
	config.Get().Printer.Device = device
	t.Cleanup(func() { config.Get().Printer.Device = old })
}
