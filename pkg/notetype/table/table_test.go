package table

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
)

func TestTablePlugin(t *testing.T) {
	plugintest.Run(t, &TablePlugin{}, plugintest.TestData{
		ValidPayload: `{"columns":[{"key":"c1","name":"Name"},{"key":"c2","name":"Value"}],"rows":[{"key":"r1","cells":{"c1":"foo","c2":"42"}},{"key":"r2","cells":{"c1":"bar","c2":"99"}}]}`,
		InvalidPayload: `{"columns":[{"key":"","name":"Bad"}],"rows":[]}`,
	})
}

func TestValidateConfig(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		payload string
		wantErr bool
	}{
		"valid empty":          {payload: `{"columns":[],"rows":[]}`},
		"valid with data":      {payload: `{"columns":[{"key":"c1","name":"A"}],"rows":[{"key":"r1","cells":{"c1":"x"}}]}`},
		"empty payload ok":     {payload: ``},
		"null payload ok":      {payload: `null`},
		"empty object ok":      {payload: `{}`},
		"missing column key":   {payload: `{"columns":[{"key":"","name":"A"}],"rows":[]}`, wantErr: true},
		"duplicate column key": {payload: `{"columns":[{"key":"c1","name":"A"},{"key":"c1","name":"B"}],"rows":[]}`, wantErr: true},
		"missing row key":      {payload: `{"columns":[],"rows":[{"key":"","cells":{}}]}`, wantErr: true},
		"duplicate row key":    {payload: `{"columns":[],"rows":[{"key":"r1","cells":{}},{"key":"r1","cells":{}}]}`, wantErr: true},
		"malformed json":       {payload: `{`, wantErr: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := (&TablePlugin{}).ValidateConfig(json.RawMessage(tc.payload))
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateConfig(%s) error = %v, wantErr = %v", tc.payload, err, tc.wantErr)
			}
		})
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	t.Parallel()
	d := plugintest.DB(t, &TablePlugin{})
	noteID := plugintest.CreateNote(t, d, "Round Trip", &TablePlugin{})
	p := &TablePlugin{}
	ctx := context.Background()

	payload := Payload{
		Columns: []Column{
			{Key: "c1", Name: "Name"},
			{Key: "c2", Name: "Amount"},
			{Key: "c3", Name: "Notes"},
		},
		Rows: []Row{
			{Key: "r1", Cells: map[string]string{"c1": "Apples", "c2": "5", "c3": "organic"}},
			{Key: "r2", Cells: map[string]string{"c1": "Oranges", "c2": "3"}},
			{Key: "r3", Cells: map[string]string{}},
		},
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := p.ValidateConfig(raw); err != nil {
		t.Fatalf("ValidateConfig: %v", err)
	}

	// Save.
	tx, err := d.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := p.SaveConfig(ctx, tx, 0, noteID, raw); err != nil {
		_ = tx.Rollback()
		t.Fatalf("SaveConfig: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	// Load.
	loaded, err := p.LoadConfig(ctx, d.DB, 0, noteID)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	var got Payload
	if err := json.Unmarshal(loaded, &got); err != nil {
		t.Fatalf("unmarshal loaded: %v", err)
	}
	if diff := cmp.Diff(payload, got); diff != "" {
		t.Errorf("round trip mismatch (-want +got):\n%s", diff)
	}

	// Loaded config must re-validate.
	if err := p.ValidateConfig(loaded); err != nil {
		t.Errorf("loaded config fails ValidateConfig: %v", err)
	}
}

func TestSaveConfigReplacesExisting(t *testing.T) {
	t.Parallel()
	d := plugintest.DB(t, &TablePlugin{})
	noteID := plugintest.CreateNote(t, d, "Replace", &TablePlugin{})
	p := &TablePlugin{}
	ctx := context.Background()

	// First save.
	first := Payload{
		Columns: []Column{{Key: "c1", Name: "A"}, {Key: "c2", Name: "B"}},
		Rows:    []Row{{Key: "r1", Cells: map[string]string{"c1": "x", "c2": "y"}}},
	}
	raw1, _ := json.Marshal(first)
	tx, _ := d.Begin()
	if err := p.SaveConfig(ctx, tx, 0, noteID, raw1); err != nil {
		t.Fatalf("first SaveConfig: %v", err)
	}
	_ = tx.Commit()

	// Second save with different data — must fully replace.
	second := Payload{
		Columns: []Column{{Key: "c9", Name: "Z"}},
		Rows:    []Row{{Key: "r9", Cells: map[string]string{"c9": "w"}}},
	}
	raw2, _ := json.Marshal(second)
	tx2, _ := d.Begin()
	if err := p.SaveConfig(ctx, tx2, 0, noteID, raw2); err != nil {
		t.Fatalf("second SaveConfig: %v", err)
	}
	_ = tx2.Commit()

	loaded, err := p.LoadConfig(ctx, d.DB, 0, noteID)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	var got Payload
	if err := json.Unmarshal(loaded, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if diff := cmp.Diff(second, got); diff != "" {
		t.Errorf("replace mismatch (-want +got):\n%s", diff)
	}
}

func TestLoadConfigEmptyNote(t *testing.T) {
	t.Parallel()
	d := plugintest.DB(t, &TablePlugin{})
	noteID := plugintest.CreateNote(t, d, "Empty", &TablePlugin{})
	p := &TablePlugin{}

	loaded, err := p.LoadConfig(context.Background(), d.DB, 0, noteID)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	var got Payload
	if err := json.Unmarshal(loaded, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got.Columns) != 0 || len(got.Rows) != 0 {
		t.Errorf("expected empty payload, got %+v", got)
	}
}

// --- Validation limit tests ---

func TestValidateConfigTooManyColumns(t *testing.T) {
	t.Parallel()
	cols := make([]Column, maxColumns+1)
	for i := range cols {
		cols[i] = Column{Key: fmt.Sprintf("c%d", i), Name: "X"}
	}
	payload := Payload{Columns: cols, Rows: []Row{}}
	raw, _ := json.Marshal(payload)
	err := (&TablePlugin{}).ValidateConfig(raw)
	if err == nil {
		t.Fatal("expected error for too many columns")
	}
	if !strings.Contains(err.Error(), "too many columns") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestValidateConfigTooManyRows(t *testing.T) {
	t.Parallel()
	rows := make([]Row, maxRows+1)
	for i := range rows {
		rows[i] = Row{Key: fmt.Sprintf("r%d", i), Cells: map[string]string{}}
	}
	payload := Payload{Columns: []Column{}, Rows: rows}
	raw, _ := json.Marshal(payload)
	err := (&TablePlugin{}).ValidateConfig(raw)
	if err == nil {
		t.Fatal("expected error for too many rows")
	}
	if !strings.Contains(err.Error(), "too many rows") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestValidateConfigCellTooLong(t *testing.T) {
	t.Parallel()
	longVal := strings.Repeat("x", maxCellLength+1)
	payload := Payload{
		Columns: []Column{{Key: "c1", Name: "A"}},
		Rows:    []Row{{Key: "r1", Cells: map[string]string{"c1": longVal}}},
	}
	raw, _ := json.Marshal(payload)
	err := (&TablePlugin{}).ValidateConfig(raw)
	if err == nil {
		t.Fatal("expected error for cell too long")
	}
	if !strings.Contains(err.Error(), "cell too long") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestValidateConfigCellLengthCountsRunesNotBytes(t *testing.T) {
	t.Parallel()
	p := &TablePlugin{}
	mkPayload := func(cell string) json.RawMessage {
		raw, _ := json.Marshal(Payload{
			Columns: []Column{{Key: "c1", Name: "A"}},
			Rows:    []Row{{Key: "r1", Cells: map[string]string{"c1": cell}}},
		})
		return raw
	}

	// 6000 two-byte runes = 12000 bytes: over the byte cap but well under
	// the character cap — must be accepted.
	if err := p.ValidateConfig(mkPayload(strings.Repeat("é", 6000))); err != nil {
		t.Errorf("6000-char multi-byte cell rejected (byte counting?): %v", err)
	}
	// 4000 four-byte runes = 16000 bytes, 4000 chars — accepted.
	if err := p.ValidateConfig(mkPayload(strings.Repeat("\U00010000", 4000))); err != nil {
		t.Errorf("4000-char four-byte-rune cell rejected (byte counting?): %v", err)
	}
	// maxCellLength+1 runes of multi-byte text — must still be rejected.
	if err := p.ValidateConfig(mkPayload(strings.Repeat("é", maxCellLength+1))); err == nil {
		t.Error("expected error for cell over the rune cap")
	}
}

// --- SaveConfig error path tests ---

func TestSaveConfigEmptyConfig(t *testing.T) {
	t.Parallel()
	d := plugintest.DB(t, &TablePlugin{})
	noteID := plugintest.CreateNote(t, d, "EmptyConfig", &TablePlugin{})
	p := &TablePlugin{}

	tx, err := d.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	// Empty config should be a no-op.
	if err := p.SaveConfig(context.Background(), tx, 0, noteID, json.RawMessage(``)); err != nil {
		t.Errorf("SaveConfig with empty config: %v", err)
	}
}

func TestSaveConfigInvalidJSON(t *testing.T) {
	t.Parallel()
	d := plugintest.DB(t, &TablePlugin{})
	noteID := plugintest.CreateNote(t, d, "BadJSON", &TablePlugin{})
	p := &TablePlugin{}

	tx, err := d.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	err = p.SaveConfig(context.Background(), tx, 0, noteID, json.RawMessage(`{invalid`))
	if err == nil {
		t.Fatal("expected error for invalid JSON")
	}
	if !strings.Contains(err.Error(), "unmarshal payload") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestSaveConfigDBError(t *testing.T) {
	t.Parallel()
	// Use a DB without the plugin tables to trigger DELETE errors.
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = d.Close() }()

	// Only create the notes table, not the plugin tables.
	if _, err := d.Exec(`CREATE TABLE IF NOT EXISTS notes (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		title TEXT NOT NULL,
		type TEXT NOT NULL DEFAULT 'standard'
	)`); err != nil {
		t.Fatalf("create notes: %v", err)
	}

	p := &TablePlugin{}
	tx, err := d.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	payload := Payload{
		Columns: []Column{{Key: "c1", Name: "A"}},
		Rows:    []Row{},
	}
	raw, _ := json.Marshal(payload)
	err = p.SaveConfig(context.Background(), tx, 0, 1, raw)
	if err == nil {
		t.Fatal("expected error when plugin tables don't exist")
	}
	if !strings.Contains(err.Error(), "delete old columns") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestSaveConfigInsertColumnError(t *testing.T) {
	t.Parallel()
	// Create the tables but drop the columns table before insert.
	d := plugintest.DB(t, &TablePlugin{})
	noteID := plugintest.CreateNote(t, d, "InsertErr", &TablePlugin{})

	// Drop the columns table to force an insert error.
	if _, err := d.Exec(`DROP TABLE ct_table_columns`); err != nil {
		t.Fatalf("drop table: %v", err)
	}
	// Re-create it without the note_id column to cause a different error.
	if _, err := d.Exec(`CREATE TABLE ct_table_columns (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatalf("recreate table: %v", err)
	}

	p := &TablePlugin{}
	tx, err := d.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	payload := Payload{
		Columns: []Column{{Key: "c1", Name: "A"}},
		Rows:    []Row{},
	}
	raw, _ := json.Marshal(payload)
	err = p.SaveConfig(context.Background(), tx, 0, noteID, raw)
	if err == nil {
		t.Fatal("expected error on column insert")
	}
}

// --- LoadConfig error path tests ---

func TestLoadConfigDBError(t *testing.T) {
	t.Parallel()
	// DB without plugin tables.
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = d.Close() }()

	p := &TablePlugin{}
	_, err = p.LoadConfig(context.Background(), d.DB, 0, 1)
	if err == nil {
		t.Fatal("expected error when plugin tables don't exist")
	}
	if !strings.Contains(err.Error(), "load columns") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestLoadConfigCorruptCellsJSON(t *testing.T) {
	t.Parallel()
	d := plugintest.DB(t, &TablePlugin{})
	noteID := plugintest.CreateNote(t, d, "CorruptCells", &TablePlugin{})

	// Insert a column and a row with invalid JSON in cells.
	if _, err := d.Exec(
		`INSERT INTO ct_table_columns (note_id, col_key, name, sort_order) VALUES (?, ?, ?, ?)`,
		noteID, "c1", "A", 0,
	); err != nil {
		t.Fatalf("insert column: %v", err)
	}
	if _, err := d.Exec(
		`INSERT INTO ct_table_rows (note_id, row_key, sort_order, cells) VALUES (?, ?, ?, ?)`,
		noteID, "r1", 0, `{invalid json`,
	); err != nil {
		t.Fatalf("insert row: %v", err)
	}

	p := &TablePlugin{}
	_, err := p.LoadConfig(context.Background(), d.DB, 0, noteID)
	if err == nil {
		t.Fatal("expected error for corrupt cells JSON")
	}
	if !strings.Contains(err.Error(), "unmarshal cells") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestLoadConfigEmptyCellsJSON(t *testing.T) {
	t.Parallel()
	d := plugintest.DB(t, &TablePlugin{})
	noteID := plugintest.CreateNote(t, d, "EmptyCells", &TablePlugin{})

	// Insert a row with empty string cells (edge case).
	if _, err := d.Exec(
		`INSERT INTO ct_table_columns (note_id, col_key, name, sort_order) VALUES (?, ?, ?, ?)`,
		noteID, "c1", "A", 0,
	); err != nil {
		t.Fatalf("insert column: %v", err)
	}
	if _, err := d.Exec(
		`INSERT INTO ct_table_rows (note_id, row_key, sort_order, cells) VALUES (?, ?, ?, ?)`,
		noteID, "r1", 0, "",
	); err != nil {
		t.Fatalf("insert row: %v", err)
	}

	p := &TablePlugin{}
	loaded, err := p.LoadConfig(context.Background(), d.DB, 0, noteID)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	var got Payload
	if err := json.Unmarshal(loaded, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got.Rows) != 1 {
		t.Fatalf("expected 1 row, got %d", len(got.Rows))
	}
	if len(got.Rows[0].Cells) != 0 {
		t.Errorf("expected empty cells map, got %v", got.Rows[0].Cells)
	}
}

func TestLoadConfigEmptyObjectCellsJSON(t *testing.T) {
	t.Parallel()
	d := plugintest.DB(t, &TablePlugin{})
	noteID := plugintest.CreateNote(t, d, "EmptyObjCells", &TablePlugin{})

	if _, err := d.Exec(
		`INSERT INTO ct_table_columns (note_id, col_key, name, sort_order) VALUES (?, ?, ?, ?)`,
		noteID, "c1", "A", 0,
	); err != nil {
		t.Fatalf("insert column: %v", err)
	}
	// Insert with literal "{}" cells.
	if _, err := d.Exec(
		`INSERT INTO ct_table_rows (note_id, row_key, sort_order, cells) VALUES (?, ?, ?, ?)`,
		noteID, "r1", 0, "{}",
	); err != nil {
		t.Fatalf("insert row: %v", err)
	}

	p := &TablePlugin{}
	loaded, err := p.LoadConfig(context.Background(), d.DB, 0, noteID)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	var got Payload
	if err := json.Unmarshal(loaded, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got.Rows) != 1 {
		t.Fatalf("expected 1 row, got %d", len(got.Rows))
	}
	if len(got.Rows[0].Cells) != 0 {
		t.Errorf("expected empty cells map, got %v", got.Rows[0].Cells)
	}
}

// --- InitSchema error path test ---

func TestInitSchemaError(t *testing.T) {
	t.Parallel()
	// Close the DB before calling InitSchema to force an error.
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	_ = d.Close()

	p := &TablePlugin{}
	err = p.InitSchema(d.DB)
	if err == nil {
		t.Fatal("expected error on closed DB")
	}
}

// TestSaveConfigDeleteRowsError covers the path where the columns table
// exists but the rows table does not.
func TestSaveConfigDeleteRowsError(t *testing.T) {
	t.Parallel()
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = d.Close() }()

	// Create notes + columns table, but NOT the rows table.
	if _, err := d.Exec(`CREATE TABLE IF NOT EXISTS notes (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		title TEXT NOT NULL,
		type TEXT NOT NULL DEFAULT 'standard'
	)`); err != nil {
		t.Fatalf("create notes: %v", err)
	}
	if _, err := d.Exec(`CREATE TABLE IF NOT EXISTS ct_table_columns (
		id         INTEGER PRIMARY KEY AUTOINCREMENT,
		note_id    INTEGER NOT NULL,
		col_key    TEXT    NOT NULL,
		name       TEXT    NOT NULL DEFAULT '',
		sort_order INTEGER NOT NULL DEFAULT 0
	)`); err != nil {
		t.Fatalf("create columns: %v", err)
	}

	p := &TablePlugin{}
	tx, err := d.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	payload := Payload{Columns: []Column{}, Rows: []Row{}}
	raw, _ := json.Marshal(payload)
	err = p.SaveConfig(context.Background(), tx, 0, 1, raw)
	if err == nil {
		t.Fatal("expected error when rows table doesn't exist")
	}
	if !strings.Contains(err.Error(), "delete old rows") {
		t.Errorf("unexpected error: %v", err)
	}
}

// TestLoadConfigLoadRowsError covers the path where the columns table
// exists but the rows table does not.
func TestLoadConfigLoadRowsError(t *testing.T) {
	t.Parallel()
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = d.Close() }()

	// Create only the columns table, not the rows table.
	if _, err := d.Exec(`CREATE TABLE IF NOT EXISTS ct_table_columns (
		id         INTEGER PRIMARY KEY AUTOINCREMENT,
		note_id    INTEGER NOT NULL,
		col_key    TEXT    NOT NULL,
		name       TEXT    NOT NULL DEFAULT '',
		sort_order INTEGER NOT NULL DEFAULT 0
	)`); err != nil {
		t.Fatalf("create columns: %v", err)
	}

	p := &TablePlugin{}
	_, err = p.LoadConfig(context.Background(), d.DB, 0, 1)
	if err == nil {
		t.Fatal("expected error when rows table doesn't exist")
	}
	if !strings.Contains(err.Error(), "load rows") {
		t.Errorf("unexpected error: %v", err)
	}
}


