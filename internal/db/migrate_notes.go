package db

import (
	"fmt"

	"github.com/i5heu/MentisEterna/internal/llm"
)

func (d *DB) migrateNotes() error {
	cols, err := d.tableColumns("notes")
	if err != nil {
		return err
	}

	if len(cols) == 0 {
		_, err = d.Exec(`
			CREATE TABLE notes (
				id         INTEGER PRIMARY KEY AUTOINCREMENT,
				title      TEXT    NOT NULL,
				parent_id  INTEGER REFERENCES notes(id) ON DELETE SET NULL,
				created_at DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
			)
		`)
		if err != nil {
			return err
		}
	}

	_, err = d.Exec(`
		CREATE TABLE IF NOT EXISTS updates (
			id         INTEGER PRIMARY KEY AUTOINCREMENT,
			note_id    INTEGER NOT NULL,
			body       TEXT    NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
			FOREIGN KEY(note_id) REFERENCES notes(id) ON DELETE CASCADE
		);

		CREATE TABLE IF NOT EXISTS note_search_chunks (
			id         INTEGER PRIMARY KEY AUTOINCREMENT,
			note_id    INTEGER NOT NULL REFERENCES notes(id) ON DELETE CASCADE,
			field      TEXT    NOT NULL,
			ordinal    INTEGER NOT NULL DEFAULT 0,
			content    TEXT    NOT NULL,
			created_at DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
		);

		CREATE INDEX IF NOT EXISTS idx_note_search_chunks_note_id ON note_search_chunks(note_id);
		CREATE INDEX IF NOT EXISTS idx_note_search_chunks_field ON note_search_chunks(field);
	`)
	if err != nil {
		return err
	}

	// Create the vector-search virtual tables if sqlite-vec is available.
	// The dimension is the single source of truth shared with the embedding
	// client's response validation (llm.ExpectedEmbeddingDimensions).
	if d.vssAvailable {
		if err := d.ensureVSSDimension(llm.ExpectedEmbeddingDimensions); err != nil {
			return fmt.Errorf("vss_notes: %w", err)
		}
		if err := d.ensureVSSNoteSearchDimension(llm.ExpectedEmbeddingDimensions); err != nil {
			return fmt.Errorf("vss_note_search: %w", err)
		}
		if err := d.ensureVSSFilesOCR(llm.ExpectedEmbeddingDimensions); err != nil {
			return fmt.Errorf("vss_files_ocr: %w", err)
		}
		if err := d.ensureVSSFilesSTT(llm.ExpectedEmbeddingDimensions); err != nil {
			return fmt.Errorf("vss_files_stt: %w", err)
		}
	}

	// Re-read columns in case table was just created above
	cols, err = d.tableColumns("notes")
	if err != nil {
		return err
	}

	if cols["body"] {
		if _, err = d.Exec(`
			INSERT INTO updates (note_id, body, created_at)
			SELECT id, body, created_at FROM notes WHERE body != ''
		`); err != nil {
			return err
		}
		if _, err = d.Exec(`ALTER TABLE notes DROP COLUMN body`); err != nil {
			return err
		}
	}

	if cols["updated_at"] {
		if _, err = d.Exec(`ALTER TABLE notes DROP COLUMN updated_at`); err != nil {
			return err
		}
	}

	if !cols["parent_id"] {
		if _, err = d.Exec(`ALTER TABLE notes ADD COLUMN parent_id INTEGER REFERENCES notes(id) ON DELETE SET NULL`); err != nil {
			return err
		}
	}

	if !cols["type"] {
		if _, err = d.Exec(`ALTER TABLE notes ADD COLUMN type TEXT NOT NULL DEFAULT 'standard'`); err != nil {
			return err
		}
	}

	if !cols["pinned"] {
		if _, err = d.Exec(`ALTER TABLE notes ADD COLUMN pinned INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}

	// high_private marks a note as highly private: its content must never be
	// sent to a remote LLM provider (llm_inferencer bindings). Call sites that
	// assemble LLM prompts from note content check this flag and downgrade to
	// the local config.toml LLM (or exclude the note) when it is set.
	if !cols["high_private"] {
		if _, err = d.Exec(`ALTER TABLE notes ADD COLUMN high_private INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}

	return nil
}
