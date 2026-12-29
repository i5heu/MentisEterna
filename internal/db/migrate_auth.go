package db

import "fmt"

// ensureDeviceTables provisions the device-to-device channel's persistence:
// the registry mapping every announced device id to its owning username (so
// the relay can authorize queueing to a device even while it is offline) and
// the pending-message queue (opaque payloads; see internal/server
// live_device_queue.go). Rows are small and bounded by per-device caps, so
// no retention beyond the queue TTL is needed.
func (d *DB) ensureDeviceTables() error {
	_, err := d.Exec(`
		CREATE TABLE IF NOT EXISTS device_registry (
			device_id    TEXT PRIMARY KEY,
			username     TEXT    NOT NULL,
			last_seen_at DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
		);

		CREATE TABLE IF NOT EXISTS device_queue (
			id              INTEGER PRIMARY KEY AUTOINCREMENT,
			username        TEXT    NOT NULL,
			to_device_id    TEXT    NOT NULL,
			from_device_id  TEXT    NOT NULL,
			channel         TEXT    NOT NULL DEFAULT '',
			client_msg_id   TEXT    NOT NULL DEFAULT '',
			data            TEXT    NOT NULL,
			created_at      DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
			expires_at      DATETIME NOT NULL
		);

		CREATE INDEX IF NOT EXISTS idx_device_queue_target
			ON device_queue(username, to_device_id, id);
		CREATE INDEX IF NOT EXISTS idx_device_queue_expires
			ON device_queue(expires_at);
	`)
	return err
}

func (d *DB) ensureAuthTables() error {
	if _, err := d.Exec(`
		CREATE TABLE IF NOT EXISTS auth (
			id            INTEGER PRIMARY KEY AUTOINCREMENT,
			username      TEXT    NOT NULL UNIQUE,
			password_hash TEXT    NOT NULL DEFAULT ''
		);
		CREATE TABLE IF NOT EXISTS sessions (
			token      TEXT     NOT NULL PRIMARY KEY,
			username   TEXT     NOT NULL,
			expires_at DATETIME NOT NULL
		);
		CREATE TABLE IF NOT EXISTS webauthn_credentials (
			id                INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id           INTEGER NOT NULL,
			credential_id     BLOB    NOT NULL UNIQUE,
			public_key        BLOB    NOT NULL,
			attestation_type  TEXT    NOT NULL DEFAULT '',
			attestation_format TEXT   NOT NULL DEFAULT '',
			flags             INTEGER NOT NULL DEFAULT 0,
			sign_count        INTEGER NOT NULL DEFAULT 0,
			FOREIGN KEY(user_id) REFERENCES auth(id) ON DELETE CASCADE
		);
	`); err != nil {
		return fmt.Errorf("create auth tables: %w", err)
	}

	// Migrate existing webauthn_credentials tables that may lack the new columns.
	cols, err := d.tableColumns("webauthn_credentials")
	if err != nil {
		return fmt.Errorf("inspect webauthn_credentials: %w", err)
	}
	if !cols["flags"] {
		if _, err := d.Exec(`ALTER TABLE webauthn_credentials ADD COLUMN flags INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("add webauthn_credentials.flags: %w", err)
		}
	}
	if !cols["attestation_format"] {
		if _, err := d.Exec(`ALTER TABLE webauthn_credentials ADD COLUMN attestation_format TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add webauthn_credentials.attestation_format: %w", err)
		}
	}

	return nil
}
