package db

import (
	"database/sql"
	"fmt"
	"strings"
)

const attachmentTextTriggerVersion = "mentis_attachment_text_v2"

// ensureContentFTS creates exact-match indexes for note bodies and attachment
// text. These are separate from notes_fts so existing title/tag indexes keep
// their schema and migration behavior.
func (d *DB) ensureContentFTS() error {
	if _, err := d.Exec(`
		CREATE VIRTUAL TABLE IF NOT EXISTS note_body_fts USING fts4(
			note_id UNINDEXED,
			body,
			tokenize = unicode61
		);

		CREATE VIRTUAL TABLE IF NOT EXISTS attachment_text_fts USING fts4(
			file_id UNINDEXED,
			content,
			tokenize = unicode61
		);
	`); err != nil {
		return fmt.Errorf("create content FTS tables: %w", err)
	}

	// Attachment triggers now retain last good text when an error is recorded.
	// Replace only missing or legacy definitions; healthy triggers are left
	// untouched on subsequent opens.
	attachmentTriggersChanged := false
	for _, name := range []string{
		"attachment_text_fts_ocr_ai",
		"attachment_text_fts_ocr_au",
		"attachment_text_fts_ocr_ad",
		"attachment_text_fts_stt_ai",
		"attachment_text_fts_stt_au",
		"attachment_text_fts_stt_ad",
	} {
		var definition sql.NullString
		err := d.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'trigger' AND name = ?`, name).Scan(&definition)
		if err == sql.ErrNoRows {
			attachmentTriggersChanged = true
			continue
		}
		if err != nil {
			return fmt.Errorf("inspect content FTS trigger: %w", err)
		}
		if definition.Valid && strings.Contains(definition.String, attachmentTextTriggerVersion) {
			continue
		}
		attachmentTriggersChanged = true
		if _, err := d.Exec(`DROP TRIGGER IF EXISTS ` + name); err != nil {
			return fmt.Errorf("drop content FTS trigger: %w", err)
		}
	}
	if attachmentTriggersChanged {
		if _, err := d.Exec(`
			DELETE FROM attachment_text_fts
			WHERE file_id IN (
				SELECT file_id FROM files_ocr WHERE error IS NOT NULL
				UNION
				SELECT file_id FROM files_stt WHERE error IS NOT NULL
			)
		`); err != nil {
			return fmt.Errorf("refresh errored content FTS rows: %w", err)
		}
	}

	if _, err := d.Exec(`
		DELETE FROM note_body_fts WHERE note_id NOT IN (SELECT id FROM notes);

		INSERT INTO note_body_fts(note_id, body)
		SELECT n.id,
		       COALESCE((
		         SELECT u.body FROM updates u
		         WHERE u.note_id = n.id ORDER BY u.id DESC LIMIT 1
		       ), '')
		FROM notes n
		WHERE NOT EXISTS (SELECT 1 FROM note_body_fts f WHERE f.note_id = n.id);

		DELETE FROM attachment_text_fts WHERE file_id NOT IN (SELECT id FROM files);

		INSERT INTO attachment_text_fts(file_id, content)
		SELECT f.id,
		       TRIM(
		         COALESCE((SELECT ocr_text FROM files_ocr WHERE file_id = f.id), '') ||
		         ' ' ||
		         COALESCE((SELECT stt_text FROM files_stt WHERE file_id = f.id), '')
		       )
		FROM files f
		WHERE NOT EXISTS (SELECT 1 FROM attachment_text_fts aft WHERE aft.file_id = f.id)
		  AND (
		    COALESCE((SELECT ocr_text FROM files_ocr WHERE file_id = f.id), '') != '' OR
		    COALESCE((SELECT stt_text FROM files_stt WHERE file_id = f.id), '') != ''
		  );
	`); err != nil {
		return fmt.Errorf("backfill content FTS tables: %w", err)
	}

	attachmentRefresh := func(idExpr string) string {
		return `/* ` + attachmentTextTriggerVersion + ` */ DELETE FROM attachment_text_fts WHERE file_id = ` + idExpr + `;
			INSERT INTO attachment_text_fts(file_id, content)
			VALUES (` + idExpr + `, TRIM(
				COALESCE((SELECT ocr_text FROM files_ocr WHERE file_id = ` + idExpr + `), '') ||
				' ' ||
				COALESCE((SELECT stt_text FROM files_stt WHERE file_id = ` + idExpr + `), '')
			));`
	}

	triggers := []string{
		`CREATE TRIGGER IF NOT EXISTS note_body_fts_notes_ai AFTER INSERT ON notes BEGIN
			INSERT INTO note_body_fts(note_id, body) VALUES (new.id, '');
		END`,
		`CREATE TRIGGER IF NOT EXISTS note_body_fts_notes_ad AFTER DELETE ON notes BEGIN
			DELETE FROM note_body_fts WHERE note_id = old.id;
		END`,
		`CREATE TRIGGER IF NOT EXISTS note_body_fts_updates_ai AFTER INSERT ON updates BEGIN
			DELETE FROM note_body_fts WHERE note_id = new.note_id;
			INSERT INTO note_body_fts(note_id, body) VALUES (new.note_id, new.body);
		END`,
		`CREATE TRIGGER IF NOT EXISTS attachment_text_fts_ocr_ai AFTER INSERT ON files_ocr BEGIN
			` + attachmentRefresh("new.file_id") + `
		END`,
		`CREATE TRIGGER IF NOT EXISTS attachment_text_fts_ocr_au AFTER UPDATE OF ocr_text, error ON files_ocr BEGIN
			` + attachmentRefresh("new.file_id") + `
		END`,
		`CREATE TRIGGER IF NOT EXISTS attachment_text_fts_ocr_ad AFTER DELETE ON files_ocr BEGIN
			` + attachmentRefresh("old.file_id") + `
		END`,
		`CREATE TRIGGER IF NOT EXISTS attachment_text_fts_stt_ai AFTER INSERT ON files_stt BEGIN
			` + attachmentRefresh("new.file_id") + `
		END`,
		`CREATE TRIGGER IF NOT EXISTS attachment_text_fts_stt_au AFTER UPDATE OF stt_text, error ON files_stt BEGIN
			` + attachmentRefresh("new.file_id") + `
		END`,
		`CREATE TRIGGER IF NOT EXISTS attachment_text_fts_stt_ad AFTER DELETE ON files_stt BEGIN
			` + attachmentRefresh("old.file_id") + `
		END`,
		`CREATE TRIGGER IF NOT EXISTS attachment_text_fts_files_ad AFTER DELETE ON files BEGIN
			DELETE FROM attachment_text_fts WHERE file_id = old.id;
		END`,
	}
	for _, stmt := range triggers {
		if _, err := d.Exec(stmt); err != nil {
			return fmt.Errorf("create content FTS trigger: %w", err)
		}
	}
	return nil
}
