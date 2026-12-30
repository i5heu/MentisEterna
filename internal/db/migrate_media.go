package db

func (d *DB) ensureMediaTables() error {
	_, err := d.Exec(`
		CREATE TABLE IF NOT EXISTS files (
			id                     INTEGER PRIMARY KEY AUTOINCREMENT,
			original_note_id       INTEGER REFERENCES notes(id) ON DELETE SET NULL,
			pending_inline_note_id INTEGER REFERENCES notes(id) ON DELETE CASCADE,
			pending_inline_at      DATETIME,
			storage_key            TEXT    NOT NULL UNIQUE,
			filename               TEXT    NOT NULL,
			mime_type              TEXT    NOT NULL,
			size_bytes             INTEGER NOT NULL,
			plaintext_sha256       TEXT,
			ciphertext_sha256      TEXT    NOT NULL,
			aes_key                BLOB    NOT NULL,
			aes_nonce              BLOB    NOT NULL,
			created_at             DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
			deleted_at             DATETIME
		);

		CREATE TABLE IF NOT EXISTS file_s3 (
			file_id           INTEGER NOT NULL REFERENCES files(id) ON DELETE CASCADE,
			endpoint_id       TEXT    NOT NULL,
			state             TEXT    NOT NULL,
			remote_key        TEXT    NOT NULL,
			etag              TEXT,
			ciphertext_size   INTEGER,
			last_error        TEXT,
			retry_count       INTEGER NOT NULL DEFAULT 0,
			last_attempt_at   DATETIME,
			last_success_at   DATETIME,
			next_retry_at     DATETIME,
			updated_at        DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
			PRIMARY KEY (file_id, endpoint_id)
		);

		CREATE TABLE IF NOT EXISTS files_refs (
			note_id      INTEGER NOT NULL REFERENCES notes(id) ON DELETE CASCADE,
			file_id      INTEGER NOT NULL REFERENCES files(id) ON DELETE CASCADE,
			ref_kind     TEXT    NOT NULL,
			created_at   DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
			updated_at   DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
			PRIMARY KEY (note_id, file_id, ref_kind)
		);

		CREATE INDEX IF NOT EXISTS idx_files_pending_inline_note_id ON files(pending_inline_note_id);
		CREATE INDEX IF NOT EXISTS idx_files_pending_inline_at ON files(pending_inline_at);
		CREATE INDEX IF NOT EXISTS idx_files_deleted_at ON files(deleted_at);
		CREATE INDEX IF NOT EXISTS idx_file_s3_next_retry ON file_s3(state, next_retry_at);
		CREATE INDEX IF NOT EXISTS idx_files_refs_file_id ON files_refs(file_id);
	`)
	return err
}

func (d *DB) ensureUploadSessions() error {
	_, err := d.Exec(`
		CREATE TABLE IF NOT EXISTS upload_sessions (
			upload_id   TEXT PRIMARY KEY,
			note_id     INTEGER NOT NULL REFERENCES notes(id) ON DELETE CASCADE,
			filename    TEXT NOT NULL,
			mime_type   TEXT NOT NULL DEFAULT '',
			total_size  INTEGER NOT NULL,
			chunk_size  INTEGER NOT NULL,
			total_chunks INTEGER NOT NULL,
			file_sha256 TEXT,
			inline      INTEGER NOT NULL DEFAULT 0,
			chunks_done TEXT NOT NULL DEFAULT '[]',
			status      TEXT NOT NULL DEFAULT 'uploading',
			finish_result TEXT DEFAULT NULL,
			file_id     INTEGER REFERENCES files(id) ON DELETE SET NULL,
			placeholder_token TEXT DEFAULT NULL,
			created_at  DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
			expires_at  DATETIME NOT NULL
		);
	`)
	if err != nil {
		return err
	}

	// Migration: add columns that may not exist in older DBs.
	cols, err := d.tableColumns("upload_sessions")
	if err != nil {
		return err
	}
	if !cols["status"] {
		_, err = d.Exec(`ALTER TABLE upload_sessions ADD COLUMN status TEXT NOT NULL DEFAULT 'uploading'`)
		if err != nil {
			return err
		}
	}
	if !cols["finish_result"] {
		_, err = d.Exec(`ALTER TABLE upload_sessions ADD COLUMN finish_result TEXT DEFAULT NULL`)
		if err != nil {
			return err
		}
	}
	if !cols["placeholder_token"] {
		_, err = d.Exec(`ALTER TABLE upload_sessions ADD COLUMN placeholder_token TEXT DEFAULT NULL`)
		if err != nil {
			return err
		}
	}
	if !cols["file_id"] {
		_, err = d.Exec(`ALTER TABLE upload_sessions ADD COLUMN file_id INTEGER REFERENCES files(id) ON DELETE SET NULL`)
		if err != nil {
			return err
		}
	}
	if _, err = d.Exec(`CREATE INDEX IF NOT EXISTS idx_upload_sessions_file_id ON upload_sessions(file_id)`); err != nil {
		return err
	}
	return nil
}

func (d *DB) ensureOCRTables() error {
	_, err := d.Exec(`
		CREATE TABLE IF NOT EXISTS files_ocr (
			file_id    INTEGER PRIMARY KEY REFERENCES files(id) ON DELETE CASCADE,
			ocr_text   TEXT    NOT NULL DEFAULT '',
			model      TEXT    NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
			updated_at DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
			error      TEXT
		);
	`)
	return err
}

// ensureSTTTables ensures the files_stt table exists.
func (d *DB) ensureSTTTables() error {
	_, err := d.Exec(`
		CREATE TABLE IF NOT EXISTS files_stt (
			file_id    INTEGER PRIMARY KEY REFERENCES files(id) ON DELETE CASCADE,
			stt_text   TEXT    NOT NULL DEFAULT '',
			model      TEXT    NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
			updated_at DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
			error      TEXT
		);
	`)
	return err
}
