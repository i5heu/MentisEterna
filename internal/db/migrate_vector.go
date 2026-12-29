package db

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"
)

// ensureVSSDimension ensures the vss_notes virtual table uses the expected
// sqlite-vec schema and embedding dimension. If the table is still using the
// legacy sqlite-vss module or an incompatible dimension/metric, it is dropped
// and recreated (embeddings then need to be regenerated via backfill).
func (d *DB) ensureVSSDimension(expectedDim int) error {
	return d.ensureVecTable("vss_notes", "body_embedding", expectedDim)
}

// ensureVSSNoteSearchDimension ensures the vss_note_search virtual table exists
// with the expected sqlite-vec schema and embedding dimension. rowid =
// note_search_chunks.id for paragraph/title/path/tag embeddings.
func (d *DB) ensureVSSNoteSearchDimension(expectedDim int) error {
	return d.ensureVecTable("vss_note_search", "embedding", expectedDim)
}

// ensureVSSFilesOCR ensures the vss_files_ocr virtual table exists with the
// expected sqlite-vec schema and embedding dimension. rowid = files.id for
// direct file lookup.
func (d *DB) ensureVSSFilesOCR(expectedDim int) error {
	return d.ensureVecTable("vss_files_ocr", "ocr_embedding", expectedDim)
}

// ensureVSSFilesSTT ensures the vss_files_stt virtual table exists with the
// expected sqlite-vec schema and embedding dimension. rowid = files.id for
// direct file lookup.
func (d *DB) ensureVSSFilesSTT(expectedDim int) error {
	return d.ensureVecTable("vss_files_stt", "stt_embedding", expectedDim)
}

func (d *DB) ensureVecTable(tableName, columnName string, expectedDim int) error {
	var tableSQL sql.NullString
	err := d.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name = ?`, tableName).Scan(&tableSQL)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return d.createVecTable(tableName, columnName, expectedDim)
	case err != nil:
		return fmt.Errorf("inspect %s: %w", tableName, err)
	}

	if needsVecTableRecreate(tableSQL.String, columnName, expectedDim) {
		log.Printf("%s uses legacy or incompatible vector schema; recreating table", tableName)
		return d.recreateVecTable(tableName, columnName, expectedDim)
	}

	testRowID := int64(-1)
	// Best-effort cleanup of a probe left by an interrupted older open. The
	// following insert is the actual shape check and recreates the table if
	// this stale row prevents it.
	_, _ = d.Exec(`DELETE FROM `+tableName+` WHERE rowid = ?`, testRowID)
	if _, err := d.Exec(
		`INSERT INTO `+tableName+`(rowid, `+columnName+`) VALUES (?, ?)`,
		testRowID,
		zeroVectorJSON(expectedDim),
	); err != nil {
		log.Printf("%s rejected the expected embedding shape; recreating table", tableName)
		return d.recreateVecTable(tableName, columnName, expectedDim)
	}
	if _, err := d.Exec(`DELETE FROM `+tableName+` WHERE rowid = ?`, testRowID); err != nil {
		return fmt.Errorf("clean up %s probe row: %w", tableName, err)
	}
	return nil
}

func (d *DB) recreateVecTable(tableName, columnName string, expectedDim int) error {
	if _, err := d.Exec(`DROP TABLE IF EXISTS ` + tableName); err != nil {
		return fmt.Errorf("drop %s: %w", tableName, err)
	}
	return d.createVecTable(tableName, columnName, expectedDim)
}

func (d *DB) createVecTable(tableName, columnName string, expectedDim int) error {
	if _, err := d.Exec(`
		CREATE VIRTUAL TABLE ` + tableName + ` USING vec0(
			` + columnName + ` float[` + fmt.Sprintf("%d", expectedDim) + `] distance_metric=cosine
		)
	`); err != nil {
		return fmt.Errorf("create %s: %w", tableName, err)
	}
	return nil
}

func needsVecTableRecreate(tableSQL, columnName string, expectedDim int) bool {
	normalized := normalizeSQL(tableSQL)
	expectedColumn := strings.ToLower(columnName) + ` float[` + fmt.Sprintf("%d", expectedDim) + `]`
	return normalized == "" ||
		!strings.Contains(normalized, `using vec0`) ||
		!strings.Contains(normalized, expectedColumn) ||
		!strings.Contains(normalized, `distance_metric=cosine`)
}

func normalizeSQL(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(s)), " ")
}

func zeroVectorJSON(dim int) string {
	parts := make([]string, dim)
	for i := range parts {
		parts[i] = "0"
	}
	return "[" + strings.Join(parts, ",") + "]"
}
