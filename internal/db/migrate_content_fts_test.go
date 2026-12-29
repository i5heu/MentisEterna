package db

import (
	"strings"
	"testing"
)

func TestContentFTSBodyTriggers(t *testing.T) {
	d := openTestDB(t)
	res, err := d.Exec(`INSERT INTO notes (title) VALUES ('Body note')`)
	if err != nil {
		t.Fatal(err)
	}
	noteID, _ := res.LastInsertId()
	if _, err := d.Exec(`INSERT INTO updates (note_id, body) VALUES (?, 'first body')`, noteID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO updates (note_id, body) VALUES (?, 'latest body needle')`, noteID); err != nil {
		t.Fatal(err)
	}

	var body string
	var count int
	if err := d.QueryRow(`SELECT body FROM note_body_fts WHERE note_id = ?`, noteID).Scan(&body); err != nil {
		t.Fatalf("load body FTS row: %v", err)
	}
	if body != "latest body needle" {
		t.Fatalf("body = %q, want latest update", body)
	}
	if err := d.QueryRow(`SELECT COUNT(*) FROM note_body_fts WHERE note_id = ?`, noteID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("body FTS rows = %d, want 1", count)
	}

	if _, err := d.Exec(`DELETE FROM notes WHERE id = ?`, noteID); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT COUNT(*) FROM note_body_fts WHERE note_id = ?`, noteID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("body FTS rows after note delete = %d, want 0", count)
	}
}

func TestContentFTSAttachmentTriggers(t *testing.T) {
	d := openTestDB(t)
	res, err := d.Exec(`INSERT INTO notes (title) VALUES ('Attachment note')`)
	if err != nil {
		t.Fatal(err)
	}
	noteID, _ := res.LastInsertId()
	fileID := insertContentFTSFile(t, d, noteID, "attachment-key")

	if _, err := d.Exec(`INSERT INTO files_ocr (file_id, ocr_text, model) VALUES (?, 'ocr needle', 'test')`, fileID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO files_stt (file_id, stt_text, model) VALUES (?, 'stt needle', 'test')`, fileID); err != nil {
		t.Fatal(err)
	}
	content := loadAttachmentFTSContent(t, d, fileID)
	if !strings.Contains(content, "ocr needle") || !strings.Contains(content, "stt needle") {
		t.Fatalf("attachment content = %q, want OCR and STT text", content)
	}

	if _, err := d.Exec(`UPDATE files_ocr SET error = 'failed' WHERE file_id = ?`, fileID); err != nil {
		t.Fatal(err)
	}
	content = loadAttachmentFTSContent(t, d, fileID)
	if !strings.Contains(content, "ocr needle") || !strings.Contains(content, "stt needle") {
		t.Fatalf("content after OCR error = %q, want preserved text", content)
	}
	if _, err := d.Exec(`UPDATE files_stt SET stt_text = 'replacement transcript' WHERE file_id = ?`, fileID); err != nil {
		t.Fatal(err)
	}
	content = loadAttachmentFTSContent(t, d, fileID)
	if !strings.Contains(content, "replacement transcript") || strings.Contains(content, "stt needle") {
		t.Fatalf("content after STT update = %q", content)
	}
	if _, err := d.Exec(`UPDATE files_stt SET error = 'failed' WHERE file_id = ?`, fileID); err != nil {
		t.Fatal(err)
	}
	content = loadAttachmentFTSContent(t, d, fileID)
	if !strings.Contains(content, "replacement transcript") {
		t.Fatalf("content after STT error = %q, want preserved text", content)
	}

	if _, err := d.Exec(`DELETE FROM files WHERE id = ?`, fileID); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := d.QueryRow(`SELECT COUNT(*) FROM attachment_text_fts WHERE file_id = ?`, fileID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("attachment FTS rows after file delete = %d, want 0", count)
	}
}

func TestContentFTSUpgradeRestoresPreservedErrorText(t *testing.T) {
	d := openTestDB(t)
	res, err := d.Exec(`INSERT INTO notes (title) VALUES ('Upgrade note')`)
	if err != nil {
		t.Fatal(err)
	}
	noteID, _ := res.LastInsertId()
	fileID := insertContentFTSFile(t, d, noteID, "upgrade-key")
	if _, err := d.Exec(`INSERT INTO files_ocr (file_id, ocr_text, model) VALUES (?, 'preserved needle', 'test')`, fileID); err != nil {
		t.Fatal(err)
	}

	// Simulate the old trigger, which removed the FTS row on an error update.
	if _, err := d.Exec(`DROP TRIGGER IF EXISTS attachment_text_fts_ocr_au`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TRIGGER attachment_text_fts_ocr_au AFTER UPDATE OF ocr_text, error ON files_ocr BEGIN
		DELETE FROM attachment_text_fts WHERE file_id = new.file_id;
	END`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE files_ocr SET error = 'failed' WHERE file_id = ?`, fileID); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := d.QueryRow(`SELECT COUNT(*) FROM attachment_text_fts WHERE file_id = ?`, fileID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("legacy trigger left %d FTS rows, want 0", count)
	}

	if err := d.ensureContentFTS(); err != nil {
		t.Fatalf("upgrade migration: %v", err)
	}
	if content := loadAttachmentFTSContent(t, d, fileID); !strings.Contains(content, "preserved needle") {
		t.Fatalf("upgraded content = %q, want restored text", content)
	}
	if _, err := d.Exec(`UPDATE files_ocr SET error = 'still failed' WHERE file_id = ?`, fileID); err != nil {
		t.Fatal(err)
	}
	if content := loadAttachmentFTSContent(t, d, fileID); !strings.Contains(content, "preserved needle") {
		t.Fatalf("content after upgraded trigger = %q, want preserved text", content)
	}
	var rowID int64
	if err := d.QueryRow(`SELECT rowid FROM attachment_text_fts WHERE file_id = ?`, fileID).Scan(&rowID); err != nil {
		t.Fatal(err)
	}
	if err := d.ensureContentFTS(); err != nil {
		t.Fatalf("second migration: %v", err)
	}
	var afterRowID int64
	if err := d.QueryRow(`SELECT rowid FROM attachment_text_fts WHERE file_id = ?`, fileID).Scan(&afterRowID); err != nil {
		t.Fatal(err)
	}
	if afterRowID != rowID {
		t.Fatalf("healthy migration rewrote FTS rowid %d as %d", rowID, afterRowID)
	}
}

func TestContentFTSBackfill(t *testing.T) {
	d := openTestDB(t)
	res, err := d.Exec(`INSERT INTO notes (title) VALUES ('Backfill note')`)
	if err != nil {
		t.Fatal(err)
	}
	noteID, _ := res.LastInsertId()
	if _, err := d.Exec(`INSERT INTO updates (note_id, body) VALUES (?, 'backfill body')`, noteID); err != nil {
		t.Fatal(err)
	}
	fileID := insertContentFTSFile(t, d, noteID, "backfill-key")
	if _, err := d.Exec(`INSERT INTO files_ocr (file_id, ocr_text, model) VALUES (?, 'backfill attachment', 'test')`, fileID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DELETE FROM note_body_fts`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DELETE FROM attachment_text_fts`); err != nil {
		t.Fatal(err)
	}

	if err := d.ensureContentFTS(); err != nil {
		t.Fatalf("ensureContentFTS backfill: %v", err)
	}
	var body string
	if err := d.QueryRow(`SELECT body FROM note_body_fts WHERE note_id = ?`, noteID).Scan(&body); err != nil {
		t.Fatalf("backfilled body: %v", err)
	}
	if body != "backfill body" {
		t.Fatalf("backfilled body = %q", body)
	}
	if content := loadAttachmentFTSContent(t, d, fileID); !strings.Contains(content, "backfill attachment") {
		t.Fatalf("backfilled attachment content = %q", content)
	}
}

func insertContentFTSFile(t *testing.T, d *DB, noteID int64, storageKey string) int64 {
	t.Helper()
	res, err := d.Exec(`
		INSERT INTO files (storage_key, filename, mime_type, size_bytes, ciphertext_sha256, aes_key, aes_nonce)
		VALUES (?, 'file.txt', 'text/plain', 10, 'sha', x'00', x'00')
	`, storageKey)
	if err != nil {
		t.Fatalf("insert file: %v", err)
	}
	fileID, _ := res.LastInsertId()
	if _, err := d.Exec(`INSERT INTO files_refs (note_id, file_id, ref_kind) VALUES (?, ?, 'attachment')`, noteID, fileID); err != nil {
		t.Fatalf("insert file ref: %v", err)
	}
	return fileID
}

func loadAttachmentFTSContent(t *testing.T, d *DB, fileID int64) string {
	t.Helper()
	var content string
	if err := d.QueryRow(`SELECT content FROM attachment_text_fts WHERE file_id = ?`, fileID).Scan(&content); err != nil {
		t.Fatalf("load attachment FTS content: %v", err)
	}
	return content
}
