// Package table implements a "table" note type: a spreadsheet-like grid of
// columns and rows. Columns define the headers; each row stores its cell
// values as a JSON object keyed by column key. The note body stays user
// markdown — all grid data lives in the plugin tables.
package table

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/i5heu/MentisEterna/pkg/notetype"
)

// PluginID is the unique note-type identifier.
const PluginID = "table"

// maxColumns caps the number of columns per table to keep payloads sane.
const maxColumns = 50

// maxRows caps the number of rows per table.
const maxRows = 500

// maxCellLength caps a single cell's text length.
const maxCellLength = 10000

// Column describes one column header in the grid.
type Column struct {
	Key  string `json:"key"`
	Name string `json:"name"`
}

// Row describes one data row. Cells maps column keys to cell values.
type Row struct {
	Key   string            `json:"key"`
	Cells map[string]string `json:"cells"`
}

// Payload is the JSON config structure of a table note.
type Payload struct {
	Columns []Column `json:"columns"`
	Rows    []Row    `json:"rows"`
}

// TablePlugin is the note-type plugin instance.
type TablePlugin struct{}

func init() {
	notetype.Register(&TablePlugin{})
}

func (p *TablePlugin) ID() string { return PluginID }

func (p *TablePlugin) InitSchema(db notetype.SchemaDB) error {
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS ct_table_columns (
			id         INTEGER PRIMARY KEY AUTOINCREMENT,
			note_id    INTEGER NOT NULL,
			col_key    TEXT    NOT NULL,
			name       TEXT    NOT NULL DEFAULT '',
			sort_order INTEGER NOT NULL DEFAULT 0,
			FOREIGN KEY(note_id) REFERENCES notes(id) ON DELETE CASCADE
		);
		CREATE INDEX IF NOT EXISTS idx_ct_table_columns_note
			ON ct_table_columns(note_id);
	`); err != nil {
		return err
	}
	_, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS ct_table_rows (
			id         INTEGER PRIMARY KEY AUTOINCREMENT,
			note_id    INTEGER NOT NULL,
			row_key    TEXT    NOT NULL,
			sort_order INTEGER NOT NULL DEFAULT 0,
			cells      TEXT    NOT NULL DEFAULT '{}',
			FOREIGN KEY(note_id) REFERENCES notes(id) ON DELETE CASCADE
		);
		CREATE INDEX IF NOT EXISTS idx_ct_table_rows_note
			ON ct_table_rows(note_id);
	`)
	return err
}

func (p *TablePlugin) CronJobs() []notetype.CronJob {
	return nil // no background jobs for tables
}

func (p *TablePlugin) Manifest() notetype.Manifest {
	return notetype.Manifest{
		ID:            PluginID,
		Label:         "Table",
		Description:   "A spreadsheet-like grid with customizable columns and rows",
		Category:      "General",
		SortOrder:     150,
		DefaultConfig: json.RawMessage(`{"columns":[{"key":"c1","name":"Column 1"},{"key":"c2","name":"Column 2"}],"rows":[]}`),
		Editor:        notetype.EditorMeta{Mode: "custom"},
		Viewer:        notetype.ViewerMeta{Mode: "custom"},
		HasConfig:     true,
		HasView:       false,
		HasActions:    false,
	}
}

// ValidateConfig implements notetype.ConfigValidator.
func (p *TablePlugin) ValidateConfig(config json.RawMessage) error {
	if len(config) == 0 {
		return nil // optional
	}
	var payload Payload
	if err := json.Unmarshal(config, &payload); err != nil {
		return fmt.Errorf("table: invalid payload: %w", err)
	}
	if len(payload.Columns) > maxColumns {
		return fmt.Errorf("table: too many columns (max %d)", maxColumns)
	}
	if len(payload.Rows) > maxRows {
		return fmt.Errorf("table: too many rows (max %d)", maxRows)
	}

	// Column keys must be non-empty and unique.
	seenCols := make(map[string]bool, len(payload.Columns))
	for i, col := range payload.Columns {
		key := strings.TrimSpace(col.Key)
		if key == "" {
			return fmt.Errorf("table: column %d: key is required", i+1)
		}
		if seenCols[key] {
			return fmt.Errorf("table: column %d: duplicate key %q", i+1, key)
		}
		seenCols[key] = true
	}

	// Row keys must be non-empty and unique.
	seenRows := make(map[string]bool, len(payload.Rows))
	for i, row := range payload.Rows {
		key := strings.TrimSpace(row.Key)
		if key == "" {
			return fmt.Errorf("table: row %d: key is required", i+1)
		}
		if seenRows[key] {
			return fmt.Errorf("table: row %d: duplicate key %q", i+1, key)
		}
		seenRows[key] = true

		// Cell values must not exceed the length cap (counted in runes,
		// not bytes — a multi-byte cell under the char cap must pass).
		for colKey, val := range row.Cells {
			if utf8.RuneCountInString(val) > maxCellLength {
				return fmt.Errorf("table: row %d column %q: cell too long (max %d chars)", i+1, colKey, maxCellLength)
			}
		}
	}
	return nil
}

// SaveConfig implements notetype.ConfigSaver.
func (p *TablePlugin) SaveConfig(ctx context.Context, tx *sql.Tx, userID int, noteID int64, config json.RawMessage) error {
	if len(config) == 0 {
		return nil
	}
	var payload Payload
	if err := json.Unmarshal(config, &payload); err != nil {
		return fmt.Errorf("table: unmarshal payload: %w", err)
	}

	// Delete old data and insert fresh (per plugin conventions).
	if _, err := tx.Exec(`DELETE FROM ct_table_columns WHERE note_id = ?`, noteID); err != nil {
		return fmt.Errorf("table: delete old columns: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM ct_table_rows WHERE note_id = ?`, noteID); err != nil {
		return fmt.Errorf("table: delete old rows: %w", err)
	}

	for i, col := range payload.Columns {
		if _, err := tx.Exec(
			`INSERT INTO ct_table_columns (note_id, col_key, name, sort_order) VALUES (?, ?, ?, ?)`,
			noteID, strings.TrimSpace(col.Key), strings.TrimSpace(col.Name), i,
		); err != nil {
			return fmt.Errorf("table: insert column %d: %w", i, err)
		}
	}

	for i, row := range payload.Rows {
		cellsJSON, err := json.Marshal(row.Cells)
		if err != nil {
			return fmt.Errorf("table: marshal cells for row %d: %w", i, err)
		}
		if _, err := tx.Exec(
			`INSERT INTO ct_table_rows (note_id, row_key, sort_order, cells) VALUES (?, ?, ?, ?)`,
			noteID, strings.TrimSpace(row.Key), i, string(cellsJSON),
		); err != nil {
			return fmt.Errorf("table: insert row %d: %w", i, err)
		}
	}
	return nil
}

// LoadConfig implements notetype.ConfigLoader.
func (p *TablePlugin) LoadConfig(ctx context.Context, db *sql.DB, userID int, noteID int64) (json.RawMessage, error) {
	// Load columns.
	colRows, err := db.Query(
		`SELECT col_key, name FROM ct_table_columns WHERE note_id = ? ORDER BY sort_order, id`,
		noteID,
	)
	if err != nil {
		return nil, fmt.Errorf("table: load columns: %w", err)
	}
	defer func() { _ = colRows.Close() }()

	columns := []Column{}
	for colRows.Next() {
		var col Column
		if err := colRows.Scan(&col.Key, &col.Name); err != nil {
			return nil, fmt.Errorf("table: scan column: %w", err)
		}
		columns = append(columns, col)
	}
	if err := colRows.Err(); err != nil {
		return nil, err
	}

	// Load rows.
	rowRows, err := db.Query(
		`SELECT row_key, cells FROM ct_table_rows WHERE note_id = ? ORDER BY sort_order, id`,
		noteID,
	)
	if err != nil {
		return nil, fmt.Errorf("table: load rows: %w", err)
	}
	defer func() { _ = rowRows.Close() }()

	rows := []Row{}
	for rowRows.Next() {
		var row Row
		var cellsJSON string
		if err := rowRows.Scan(&row.Key, &cellsJSON); err != nil {
			return nil, fmt.Errorf("table: scan row: %w", err)
		}
		row.Cells = map[string]string{}
		if cellsJSON != "" && cellsJSON != "{}" {
			if err := json.Unmarshal([]byte(cellsJSON), &row.Cells); err != nil {
				return nil, fmt.Errorf("table: unmarshal cells for row %q: %w", row.Key, err)
			}
		}
		rows = append(rows, row)
	}
	if err := rowRows.Err(); err != nil {
		return nil, err
	}

	result, err := json.Marshal(Payload{Columns: columns, Rows: rows})
	if err != nil {
		return nil, fmt.Errorf("table: marshal payload: %w", err)
	}
	return json.RawMessage(result), nil
}
