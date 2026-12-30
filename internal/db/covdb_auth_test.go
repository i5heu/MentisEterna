package db

import (
	"crypto/sha512"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestCovDBHasAdminPasswordEmptyHash(t *testing.T) {
	d := openTestDB(t)
	// An admin row with an empty hash counts as "no password set".
	if _, err := d.Exec(`INSERT INTO auth (username, password_hash) VALUES ('admin', '')`); err != nil {
		t.Fatalf("insert admin: %v", err)
	}
	has, err := d.HasAdminPassword()
	if err != nil {
		t.Fatalf("HasAdminPassword: %v", err)
	}
	if has {
		t.Error("expected has=false for empty password hash")
	}
}

func TestCovDBCheckPasswordMalformedStoredHash(t *testing.T) {
	d := openTestDB(t)
	if _, err := d.Exec(`INSERT INTO auth (username, password_hash) VALUES ('mallory', 'not-a-hash')`); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	ok, err := d.CheckPassword("mallory", "whatever")
	if err == nil {
		t.Fatal("expected error for malformed stored hash")
	}
	if ok {
		t.Error("expected ok=false for malformed stored hash")
	}
}

// TestCovDBCheckPasswordLegacyRejected pins L-5/L-16: legacy SHA-512 hashes
// are rejected outright — there is no in-place upgrade path anymore.
func TestCovDBCheckPasswordLegacyRejected(t *testing.T) {
	d := openTestDB(t)
	legacyHash := fmt.Sprintf("%x", sha512.Sum512([]byte("right")))
	if _, err := d.Exec(`INSERT INTO auth (username, password_hash) VALUES ('legacy2', ?)`, legacyHash); err != nil {
		t.Fatalf("insert user: %v", err)
	}

	// Both correct and wrong passwords are rejected with an error.
	ok, err := d.CheckPassword("legacy2", "right")
	if err == nil {
		t.Error("expected error for legacy hash with correct password")
	}
	if ok {
		t.Error("legacy hash must not validate with correct password")
	}

	ok, err = d.CheckPassword("legacy2", "wrong")
	if err == nil {
		t.Error("expected error for legacy hash with wrong password")
	}
	if ok {
		t.Error("legacy hash must not validate with wrong password")
	}

	// The stored hash must be unchanged.
	var stored string
	if err := d.QueryRow(`SELECT password_hash FROM auth WHERE username = 'legacy2'`).Scan(&stored); err != nil {
		t.Fatalf("read stored hash: %v", err)
	}
	if stored != legacyHash {
		t.Error("legacy hash was modified")
	}
}

// TestCovDBValidateSessionGarbageExpiry documents the driver quirk: SQLite
// DATETIME columns are coerced to time.Time by the driver, and an
// unparseable stored value becomes the zero time — which ValidateSession
// then treats as expired (ErrNotFound + opportunistic cleanup), never as a
// parse error.
func TestCovDBValidateSessionGarbageExpiry(t *testing.T) {
	d := openTestDB(t)
	tokenHash := hashSessionToken("bad-ts")
	if _, err := d.Exec(`INSERT INTO sessions (token, username, expires_at) VALUES (?, 'admin', 'not-a-timestamp')`, tokenHash); err != nil {
		t.Fatalf("insert session: %v", err)
	}
	username, err := d.ValidateSession("bad-ts")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for garbage expiry, got username %q, err %v", username, err)
	}
	// The garbage row is cleaned up like any expired session.
	var count int
	if err := d.QueryRow(`SELECT COUNT(*) FROM sessions WHERE token = ?`, tokenHash).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 0 {
		t.Error("expected garbage-expiry session to be deleted")
	}
}

func TestCovDBDeleteSessionNotFound(t *testing.T) {
	d := openTestDB(t)
	if err := d.DeleteSession("no-such-token"); !errors.Is(err, ErrNotFound) {
		t.Errorf("DeleteSession(unknown) = %v, want ErrNotFound", err)
	}
}

func TestCovDBSessionExpiryBoundary(t *testing.T) {
	d := openTestDB(t)
	// A session expiring exactly now is already expired.
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := d.Exec(`INSERT INTO sessions (token, username, expires_at) VALUES (?, 'admin', ?)`, hashSessionToken("edge"), now); err != nil {
		t.Fatalf("insert session: %v", err)
	}
	if _, err := d.ValidateSession("edge"); !errors.Is(err, ErrNotFound) {
		t.Errorf("expected ErrNotFound for just-expired session, got %v", err)
	}

	// A session expiring in the future validates.
	future := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	if _, err := d.Exec(`INSERT INTO sessions (token, username, expires_at) VALUES (?, 'admin', ?)`, hashSessionToken("future"), future); err != nil {
		t.Fatalf("insert session: %v", err)
	}
	username, err := d.ValidateSession("future")
	if err != nil {
		t.Fatalf("ValidateSession(future): %v", err)
	}
	if username != "admin" {
		t.Errorf("username = %q, want admin", username)
	}
}

// TestCovDBClosedDBErrors verifies that every public method propagates the
// underlying database error instead of panicking or swallowing it once the
// handle is closed.
func TestCovDBClosedDBErrors(t *testing.T) {
	d := openTestDB(t)
	if err := d.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	if _, err := d.HasAdminPassword(); err == nil {
		t.Error("HasAdminPassword on closed DB: expected error")
	}
	if err := d.SetAdminPassword("x"); err == nil {
		t.Error("SetAdminPassword on closed DB: expected error")
	}
	if _, err := d.CheckPassword("admin", "x"); err == nil {
		t.Error("CheckPassword on closed DB: expected error")
	}
	if _, _, err := d.CreateSession("admin"); err == nil {
		t.Error("CreateSession on closed DB: expected error")
	}
	if err := d.DeleteSession("tok"); err == nil {
		t.Error("DeleteSession on closed DB: expected error")
	}
	if _, err := d.GetUserID("admin"); err == nil {
		t.Error("GetUserID on closed DB: expected error")
	}
	if _, err := d.GetUsernameByID(1); err == nil {
		t.Error("GetUsernameByID on closed DB: expected error")
	}
	if _, err := d.ValidateSession("tok"); err == nil {
		t.Error("ValidateSession on closed DB: expected error")
	}
	if _, err := d.GetSecret("k"); err == nil {
		t.Error("GetSecret on closed DB: expected error")
	}
	if err := d.SetSecret("k", "v"); err == nil {
		t.Error("SetSecret on closed DB: expected error")
	}
	if _, err := d.SetSecretIfAbsent("k", "v"); err == nil {
		t.Error("SetSecretIfAbsent on closed DB: expected error")
	}
	if _, err := d.GetWebAuthnCredentials(1); err == nil {
		t.Error("GetWebAuthnCredentials on closed DB: expected error")
	}
	if _, _, err := d.GetUserByWebAuthnCredential([]byte{1}); err == nil {
		t.Error("GetUserByWebAuthnCredential on closed DB: expected error")
	}
	if err := d.UpdateWebAuthnSignCount([]byte{1}, 1, covdbTestCredential(1, 1).Flags); err == nil {
		t.Error("UpdateWebAuthnSignCount on closed DB: expected error")
	}
	if err := d.InsertWebAuthnCredential(1, covdbTestCredential(1, 1)); err == nil {
		t.Error("InsertWebAuthnCredential on closed DB: expected error")
	}
	if _, err := d.tableColumns("notes"); err == nil {
		t.Error("tableColumns on closed DB: expected error")
	}
}

func TestCovDBSetAdminPasswordEmptyString(t *testing.T) {
	d := openTestDB(t)
	// Boundary: an empty plaintext still produces a valid argon2id hash.
	if err := d.SetAdminPassword(""); err != nil {
		t.Fatalf("SetAdminPassword(\"\"): %v", err)
	}
	ok, err := d.CheckPassword("admin", "")
	if err != nil {
		t.Fatalf("CheckPassword: %v", err)
	}
	if !ok {
		t.Error("expected empty password to verify against its own hash")
	}
	ok, err = d.CheckPassword("admin", "x")
	if err != nil {
		t.Fatalf("CheckPassword: %v", err)
	}
	if ok {
		t.Error("expected non-empty password to be rejected")
	}

	var stored string
	if err := d.QueryRow(`SELECT password_hash FROM auth WHERE username = 'admin'`).Scan(&stored); err != nil {
		t.Fatalf("read hash: %v", err)
	}
	if !strings.HasPrefix(stored, "$argon2id$") {
		t.Errorf("expected argon2id hash, got %q", stored)
	}
}
