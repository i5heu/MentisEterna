package db

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

// HasAdminPassword reports whether the 'admin' row exists and has a non-empty hash.
func (d *DB) HasAdminPassword() (bool, error) {
	var hash string
	err := d.QueryRow(`SELECT password_hash FROM auth WHERE username = 'admin'`).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return hash != "", nil
}

// HasLegacyPasswordHash reports whether any auth row still carries a legacy
// unsalted single-iteration SHA-512 hash — trivially crackable offline if the
// DB file ever leaks. Successful logins upgrade rows in place; this exists so
// the server can warn loudly at boot while any legacy row remains.
func (d *DB) HasLegacyPasswordHash() (bool, error) {
	rows, err := d.Query(`SELECT password_hash FROM auth`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return false, err
		}
		if isLegacySHA512Hash(h) {
			return true, nil
		}
	}
	return false, rows.Err()
}

// SetAdminPassword stores a modern password hash for 'admin'.
func (d *DB) SetAdminPassword(plaintext string) error {
	hash, err := hashPassword(plaintext)
	if err != nil {
		return err
	}
	_, err = d.Exec(`
		INSERT INTO auth (username, password_hash) VALUES ('admin', ?)
		ON CONFLICT(username) DO UPDATE SET password_hash = excluded.password_hash`,
		hash,
	)
	return err
}

// NonAdminAccounts returns the usernames of every auth row that is not the
// single built-in 'admin' account. MentisEterna is single-account by
// construction (there is no user-creation route); any other row means the
// database was hand-edited or restored from a foreign bundle, and the latent
// multi-user gaps (account-blind live broadcast/replay, the global device
// registry) would activate. The server refuses to boot while any exist
// (L-22).
func (d *DB) NonAdminAccounts() ([]string, error) {
	rows, err := d.Query(`SELECT username FROM auth WHERE username != 'admin' ORDER BY username`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// CheckPassword returns true if plaintext matches the stored password hash for username.
// Legacy SHA-512 hashes are upgraded in-place after a successful login.
// Unknown usernames verify against a dummy hash so the timing side channel
// does not enumerate valid usernames.
func (d *DB) CheckPassword(username, plaintext string) (bool, error) {
	var stored string
	err := d.QueryRow(`SELECT password_hash FROM auth WHERE username = ?`, username).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		if h := dummyPasswordHash(); h != "" {
			_, _, _ = verifyPasswordHash(h, plaintext)
		}
		return false, nil
	}
	if err != nil {
		return false, err
	}
	ok, legacy, err := verifyPasswordHash(stored, plaintext)
	if err != nil {
		return false, err
	}
	if ok && legacy {
		if err := d.rehashPassword(username, plaintext); err != nil {
			return false, err
		}
	}
	return ok, nil
}

func (d *DB) rehashPassword(username, plaintext string) error {
	hash, err := hashPassword(plaintext)
	if err != nil {
		return fmt.Errorf("rehash password: %w", err)
	}
	_, err = d.Exec(`UPDATE auth SET password_hash = ? WHERE username = ?`, hash, username)
	return err
}

// CreateSession generates a secure random token, persists a new session for the
// user, and returns it with its expiry. Multiple concurrent sessions per user
// are allowed (same user may be signed in on several devices at once); each
// session is independent until it expires or is explicitly deleted.
func (d *DB) CreateSession(username string) (token string, expiresAt time.Time, err error) {
	raw := make([]byte, 32)
	if _, err = rand.Read(raw); err != nil {
		return "", time.Time{}, fmt.Errorf("generate token: %w", err)
	}
	token = hex.EncodeToString(raw)
	expiresAt = time.Now().UTC().Add(24 * time.Hour)

	if _, err = d.Exec(
		`INSERT INTO sessions (token, username, expires_at) VALUES (?, ?, ?)`,
		token, username, expiresAt.Format(time.RFC3339),
	); err != nil {
		return "", time.Time{}, fmt.Errorf("insert session: %w", err)
	}
	return token, expiresAt, nil
}

func (d *DB) DeleteSession(token string) error {
	res, err := d.Exec(`DELETE FROM sessions WHERE token = ?`, token)
	if err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete session rows affected: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// GetUserID returns the id for a given username.
func (d *DB) GetUserID(username string) (int64, error) {
	var id int64
	err := d.QueryRow(`SELECT id FROM auth WHERE username = ?`, username).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	return id, err
}

// GetUsernameByID returns the username for a given auth.id.
func (d *DB) GetUsernameByID(id int64) (string, error) {
	var username string
	err := d.QueryRow(`SELECT username FROM auth WHERE id = ?`, id).Scan(&username)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return username, err
}

// ValidateSession looks up the token and returns the username if it is valid and not expired.
func (d *DB) ValidateSession(token string) (username string, err error) {
	var expiresAt string
	err = d.QueryRow(
		`SELECT username, expires_at FROM sessions WHERE token = ?`, token,
	).Scan(&username, &expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}

	exp, err := time.Parse(time.RFC3339, expiresAt)
	if err != nil {
		return "", fmt.Errorf("parse expires_at: %w", err)
	}
	if time.Now().UTC().After(exp) {
		// Clean up expired token opportunistically.
		_, _ = d.Exec(`DELETE FROM sessions WHERE token = ?`, token)
		return "", ErrNotFound
	}
	return username, nil
}
