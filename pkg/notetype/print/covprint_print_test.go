package print

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/config"
	internaldb "github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
	"github.com/i5heu/MentisEterna/pkg/notetype/recipe"
)

// covprintNewDB opens a print-plugin DB with the recipe schema alongside (the
// print plugin formats recipe notes via the recipe plugin's tables).
func covprintNewDB(t *testing.T) (*internaldb.DB, *PrintPlugin) {
	t.Helper()
	p := &PrintPlugin{}
	d := plugintest.DB(t, p)
	if err := (&recipe.RecipePlugin{}).InitSchema(d.DB); err != nil {
		t.Fatalf("recipe InitSchema: %v", err)
	}
	return d, p
}

// covprintSeedRecipe writes a minimal recipe config row set directly.
func covprintSeedRecipe(t *testing.T, d *internaldb.DB, noteID int64) {
	t.Helper()
	if _, err := d.Exec(`INSERT INTO ct_recipe_ingredients (note_id, name, amount, unit, sort_order) VALUES (?, 'Flour', '2', 'cups', 0), (?, 'Sugar', '100', 'g', 1)`, noteID, noteID); err != nil {
		t.Fatalf("seed ingredients: %v", err)
	}
	if _, err := d.Exec(`INSERT INTO ct_recipe_meta (note_id, servings, total_time, rating) VALUES (?, '4', '30 min', 5)`, noteID); err != nil {
		t.Fatalf("seed meta: %v", err)
	}
}

// covprintSetBody appends a body revision for a note.
func covprintSetBody(t *testing.T, d *internaldb.DB, noteID int64, body string) {
	t.Helper()
	if _, err := d.Exec(`INSERT INTO updates (note_id, body) VALUES (?, ?)`, noteID, body); err != nil {
		t.Fatalf("insert update: %v", err)
	}
}

// covprintParams builds the print action params for a target note.
func covprintParams(t *testing.T, targetID int64) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(PrintRequest{TargetNoteID: targetID})
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	return raw
}

// TestCovprintPrintTarget_Validation covers the input-validation branches of
// the print action.
func TestCovprintPrintTarget_Validation(t *testing.T) {
	// NOTE: no t.Parallel — these tests reset the process-wide printer config.
	config.Reset()
	t.Cleanup(config.Reset)

	ctx := context.Background()

	cases := map[string]struct {
		params  string
		wantErr string
	}{
		// Malformed JSON must be rejected before any DB work; failure would print unintended targets.
		"malformed json": {params: `{"target_note_id":`, wantErr: "invalid params"},
		// Wrong JSON type must be rejected.
		"wrong type": {params: `{"target_note_id":"42"}`, wantErr: "invalid params"},
		// A missing target must be rejected; failure would target note id 0.
		"missing target": {params: `{}`, wantErr: "target_note_id is required"},
		// A zero target must be rejected like a missing one.
		"zero target": {params: `{"target_note_id":0}`, wantErr: "target_note_id is required"},
		// A negative target must be rejected.
		"negative target": {params: `{"target_note_id":-3}`, wantErr: "target_note_id is required"},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			d, p := covprintNewDB(t)
			noteID := plugintest.CreateNote(t, d, "Print", p)
			_, err := p.HandleAction(ctx, d.DB, 0, noteID, "print", json.RawMessage(tc.params))
			if err == nil {
				t.Fatalf("HandleAction print(%s) = nil, want error containing %q", tc.params, tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %q, want it to contain %q", err.Error(), tc.wantErr)
			}
		})
	}

	t.Run("NonexistentTargetNote", func(t *testing.T) {
		// Printing a note id that does not exist must wrap sql.ErrNoRows; failure would send a blank page to the printer.
		d, p := covprintNewDB(t)
		noteID := plugintest.CreateNote(t, d, "Print", p)
		_, err := p.HandleAction(ctx, d.DB, 0, noteID, "print", covprintParams(t, 999999))
		if !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("error = %v, want errors.Is(err, sql.ErrNoRows)", err)
		}
	})
}

// TestCovprintPrintTarget_PreviewPath runs the full print action against notes
// of different types. With no printer attached (the test environment), the
// action must degrade to a preview response instead of an error.
func TestCovprintPrintTarget_PreviewPath(t *testing.T) {
	// NOTE: no t.Parallel — these tests reset the process-wide printer config.
	config.Reset()
	t.Cleanup(config.Reset)

	ctx := context.Background()

	t.Run("GenericNoteWithBody", func(t *testing.T) {
		// A standard note must format through the generic fallback and return a preview containing title and body; failure would break printing of non-recipe notes.
		d, p := covprintNewDB(t)
		noteID := plugintest.CreateNote(t, d, "Print", p)
		targetID := covprintInsertNote(t, d, "Shopping list", "standard")
		covprintSetBody(t, d, targetID, "Milk\nEggs")

		res, err := p.HandleAction(ctx, d.DB, 0, noteID, "print", covprintParams(t, targetID))
		if err != nil {
			t.Fatalf("HandleAction: %v", err)
		}
		resp, ok := res.(*PrintResponse)
		if !ok {
			t.Fatalf("result type = %T, want *PrintResponse", res)
		}
		if resp.Printed {
			t.Fatal("Printed = true, want false (no printer attached in tests)")
		}
		if resp.Error == "" {
			t.Fatal("Error is empty, want the printer discovery failure reason")
		}
		if !strings.Contains(resp.Preview, "Shopping list") {
			t.Fatalf("preview missing title:\n%s", resp.Preview)
		}
		if !strings.Contains(resp.Preview, "Milk") || !strings.Contains(resp.Preview, "Eggs") {
			t.Fatalf("preview missing body lines:\n%s", resp.Preview)
		}
	})

	t.Run("GenericNoteWithoutBody", func(t *testing.T) {
		// A note with no body must print a "(no content)" placeholder rather than failing; failure would error on empty notes.
		d, p := covprintNewDB(t)
		noteID := plugintest.CreateNote(t, d, "Print", p)
		targetID := covprintInsertNote(t, d, "Empty note", "standard")

		res, err := p.HandleAction(ctx, d.DB, 0, noteID, "print", covprintParams(t, targetID))
		if err != nil {
			t.Fatalf("HandleAction: %v", err)
		}
		resp := res.(*PrintResponse)
		if !strings.Contains(resp.Preview, "(no content)") {
			t.Fatalf("preview missing (no content) placeholder:\n%s", resp.Preview)
		}
	})

	t.Run("RecipeNote", func(t *testing.T) {
		// A recipe note must format through the recipe formatter with its ingredients and details; failure would break the primary print use case.
		d, p := covprintNewDB(t)
		noteID := plugintest.CreateNote(t, d, "Print", p)
		targetID := covprintInsertNote(t, d, "Pancakes", "recipe")
		covprintSeedRecipe(t, d, targetID)
		covprintSetBody(t, d, targetID, "Mix everything.")

		res, err := p.HandleAction(ctx, d.DB, 0, noteID, "print", covprintParams(t, targetID))
		if err != nil {
			t.Fatalf("HandleAction: %v", err)
		}
		resp := res.(*PrintResponse)
		if resp.Printed {
			t.Fatal("Printed = true, want false (no printer attached in tests)")
		}
		for _, want := range []string{"Pancakes", "Ingredients", "Flour", "Sugar", "Servings: 4", "Mix everything."} {
			if !strings.Contains(resp.Preview, want) {
				t.Fatalf("preview missing %q:\n%s", want, resp.Preview)
			}
		}
	})

	t.Run("RecipeNoteWithBrokenSchema", func(t *testing.T) {
		// A recipe note whose recipe tables are broken must surface a formatting error, not a silent blank preview.
		d, p := covprintNewDB(t)
		noteID := plugintest.CreateNote(t, d, "Print", p)
		targetID := covprintInsertNote(t, d, "Pancakes", "recipe")
		if _, err := d.Exec(`DROP TABLE ct_recipe_ingredients`); err != nil {
			t.Fatalf("drop table: %v", err)
		}

		_, err := p.HandleAction(ctx, d.DB, 0, noteID, "print", covprintParams(t, targetID))
		if err == nil {
			t.Fatal("print of recipe with dropped ingredients table = nil, want error")
		}
		if !strings.Contains(err.Error(), "format recipe note") {
			t.Fatalf("error = %q, want it to contain %q", err.Error(), "format recipe note")
		}
	})
}

// TestCovprintPrintTarget_PrinterPaths covers the printer-attached branches of
// printTarget using a file-backed printer (temp file) and a failing sink
// (/dev/full) — no real hardware involved.
func TestCovprintPrintTarget_PrinterPaths(t *testing.T) {
	// NOTE: no t.Parallel — these tests mutate the process-wide printer config.
	config.Reset()
	t.Cleanup(config.Reset)

	ctx := context.Background()

	t.Run("FilePrinterSucceeds", func(t *testing.T) {
		// With a configured device file, the action must write the receipt and report Printed=true; failure would leave the flagship path unverified.
		d, p := covprintNewDB(t)
		noteID := plugintest.CreateNote(t, d, "Print", p)
		targetID := covprintInsertNote(t, d, "Shopping list", "standard")
		covprintSetBody(t, d, targetID, "Milk")

		devPath := t.TempDir() + "/printer.out"
		if err := os.WriteFile(devPath, nil, 0o600); err != nil {
			t.Fatalf("create device file: %v", err)
		}
		config.Get().Printer.Device = devPath
		// A single-chunk write avoids the inter-chunk throttle delay entirely.
		config.Get().Printer.WriteChunkBytes = 1 << 20

		res, err := p.HandleAction(ctx, d.DB, 0, noteID, "print", covprintParams(t, targetID))
		if err != nil {
			t.Fatalf("HandleAction: %v", err)
		}
		resp, ok := res.(*PrintResponse)
		if !ok {
			t.Fatalf("result type = %T, want *PrintResponse", res)
		}
		if !resp.Printed {
			t.Fatalf("Printed = false, want true (resp: %+v)", resp)
		}

		written, err := os.ReadFile(devPath)
		if err != nil {
			t.Fatalf("read device file: %v", err)
		}
		if len(written) == 0 {
			t.Fatal("device file is empty, want ESC/POS bytes")
		}
		if !strings.Contains(string(written), "Shopping list") {
			t.Fatalf("printed bytes missing title: %q", written)
		}
	})

	t.Run("FailingPrinterErrors", func(t *testing.T) {
		// A printer that fails mid-write must surface a send error, not a false success.
		if _, err := os.Stat("/dev/full"); err != nil {
			t.Skip("/dev/full not available on this system")
		}
		d, p := covprintNewDB(t)
		noteID := plugintest.CreateNote(t, d, "Print", p)
		targetID := covprintInsertNote(t, d, "Shopping list", "standard")
		covprintSetBody(t, d, targetID, "Milk")

		config.Get().Printer.Device = "/dev/full"
		config.Get().Printer.WriteChunkBytes = 1 << 20

		_, err := p.HandleAction(ctx, d.DB, 0, noteID, "print", covprintParams(t, targetID))
		if err == nil {
			t.Fatal("print to /dev/full = nil, want write error")
		}
		if !strings.Contains(err.Error(), "send to printer") {
			t.Fatalf("error = %q, want it to contain %q", err.Error(), "send to printer")
		}
	})
}

// TestCovprintFormatNote covers the type-based dispatcher directly.
func TestCovprintFormatNote(t *testing.T) {
	t.Parallel()

	t.Run("RecipeBranch", func(t *testing.T) {
		// The recipe type must route to the recipe formatter; failure would print recipes as generic text.
		d, _ := covprintNewDB(t)
		targetID := covprintInsertNote(t, d, "Pancakes", "recipe")
		covprintSeedRecipe(t, d, targetID)

		buf, preview, err := formatNote(context.Background(), d.DB, "recipe", targetID, "Pancakes")
		if err != nil {
			t.Fatalf("formatNote: %v", err)
		}
		if buf == nil {
			t.Fatal("buf is nil")
		}
		if !strings.Contains(preview, "Flour") {
			t.Fatalf("preview missing ingredient:\n%s", preview)
		}
	})

	t.Run("DefaultBranchWithBody", func(t *testing.T) {
		// Unknown types must fall back to the generic formatter with the latest body; failure would drop note content.
		d, _ := covprintNewDB(t)
		targetID := covprintInsertNote(t, d, "Plain", "standard")
		covprintSetBody(t, d, targetID, "first revision")
		covprintSetBody(t, d, targetID, "latest revision")

		buf, preview, err := formatNote(context.Background(), d.DB, "standard", targetID, "Plain")
		if err != nil {
			t.Fatalf("formatNote: %v", err)
		}
		if buf == nil {
			t.Fatal("buf is nil")
		}
		if !strings.Contains(preview, "latest revision") {
			t.Fatalf("preview must use the latest body revision:\n%s", preview)
		}
		if strings.Contains(preview, "first revision") {
			t.Fatalf("preview must not contain the superseded revision:\n%s", preview)
		}
	})

	t.Run("DefaultBranchWithoutBody", func(t *testing.T) {
		// A note with no updates rows must still format (empty body), not error on the missing row.
		d, _ := covprintNewDB(t)
		targetID := covprintInsertNote(t, d, "Plain", "standard")

		_, preview, err := formatNote(context.Background(), d.DB, "standard", targetID, "Plain")
		if err != nil {
			t.Fatalf("formatNote: %v", err)
		}
		if !strings.Contains(preview, "(no content)") {
			t.Fatalf("preview missing (no content) placeholder:\n%s", preview)
		}
	})
}

// TestCovprintFormatGenericForPrint covers the generic receipt formatter's
// body and no-body branches directly.
func TestCovprintFormatGenericForPrint(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		body         string
		wantContains []string
	}{
		// A markdown body must be wrapped into the preview; failure would drop content.
		"markdown body": {body: "# Header\nSome text", wantContains: []string{"My title", "Header", "Some text"}},
		// An empty body must render the placeholder.
		"empty body": {body: "", wantContains: []string{"My title", "(no content)"}},
		// A whitespace-only body must render the placeholder, not blank lines.
		"whitespace body": {body: "   \n  ", wantContains: []string{"(no content)"}},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			d, _ := covprintNewDB(t)
			buf, preview, err := formatGenericForPrint(context.Background(), d.DB, "My title", tc.body)
			if err != nil {
				t.Fatalf("formatGenericForPrint: %v", err)
			}
			if buf == nil {
				t.Fatal("buf is nil")
			}
			if len(buf.Bytes()) == 0 {
				t.Fatal("buf is empty, want ESC/POS commands")
			}
			for _, want := range tc.wantContains {
				if !strings.Contains(preview, want) {
					t.Fatalf("preview missing %q:\n%s", want, preview)
				}
			}
		})
	}
}

// TestCovprintFormatRecipeForPrint covers the recipe formatter directly,
// including the empty-recipe and broken-schema branches.
func TestCovprintFormatRecipeForPrint(t *testing.T) {
	t.Parallel()

	t.Run("FullRecipe", func(t *testing.T) {
		// A seeded recipe must render ingredients, details, and body notes; failure would produce an incomplete receipt.
		d, _ := covprintNewDB(t)
		targetID := covprintInsertNote(t, d, "Pancakes", "recipe")
		covprintSeedRecipe(t, d, targetID)
		covprintSetBody(t, d, targetID, "Mix everything.")

		buf, preview, err := formatRecipeForPrint(context.Background(), d.DB, targetID, "Pancakes")
		if err != nil {
			t.Fatalf("formatRecipeForPrint: %v", err)
		}
		if buf == nil || len(buf.Bytes()) == 0 {
			t.Fatal("buf is nil or empty")
		}
		for _, want := range []string{"Pancakes", "Flour", "Sugar", "Servings: 4", "Total time: 30 min", "Rating: 5/10", "Mix everything."} {
			if !strings.Contains(preview, want) {
				t.Fatalf("preview missing %q:\n%s", want, preview)
			}
		}
	})

	t.Run("EmptyRecipe", func(t *testing.T) {
		// A recipe note with no rows must render an empty-ingredients receipt, not an error.
		d, _ := covprintNewDB(t)
		targetID := covprintInsertNote(t, d, "Empty recipe", "recipe")

		_, preview, err := formatRecipeForPrint(context.Background(), d.DB, targetID, "Empty recipe")
		if err != nil {
			t.Fatalf("formatRecipeForPrint: %v", err)
		}
		if !strings.Contains(preview, "(none)") {
			t.Fatalf("preview missing (none) placeholder:\n%s", preview)
		}
	})

	t.Run("BrokenRecipeTable", func(t *testing.T) {
		// A dropped ingredients table must surface a wrapped load error; failure would print a blank receipt silently.
		d, _ := covprintNewDB(t)
		targetID := covprintInsertNote(t, d, "Pancakes", "recipe")
		if _, err := d.Exec(`DROP TABLE ct_recipe_ingredients`); err != nil {
			t.Fatalf("drop table: %v", err)
		}
		_, _, err := formatRecipeForPrint(context.Background(), d.DB, targetID, "Pancakes")
		if err == nil {
			t.Fatal("formatRecipeForPrint with dropped table = nil, want error")
		}
		if !strings.Contains(err.Error(), "load recipe config") {
			t.Fatalf("error = %q, want it to contain %q", err.Error(), "load recipe config")
		}
	})
}
