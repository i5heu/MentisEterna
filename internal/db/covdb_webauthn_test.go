package db

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

// covdbCreateUser inserts an auth row directly and returns its id.
func covdbCreateUser(t *testing.T, d *DB, username string) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO auth (username, password_hash) VALUES (?, '')`, username)
	if err != nil {
		t.Fatalf("insert user %q: %v", username, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("last insert id: %v", err)
	}
	return id
}

func covdbTestCredential(idByte byte, signCount uint32) *webauthn.Credential {
	return &webauthn.Credential{
		ID:                []byte{idByte, idByte + 1, idByte + 2},
		PublicKey:         []byte{9, 8, 7, 6},
		AttestationType:   "none",
		AttestationFormat: "none",
		Flags:             webauthn.NewCredentialFlags(protocol.AuthenticatorFlags(0x41)),
		Authenticator:     webauthn.Authenticator{SignCount: signCount},
	}
}

func TestCovDBWebAuthnCredentialRoundTrip(t *testing.T) {
	d := openTestDB(t)
	userID := covdbCreateUser(t, d, "alice")
	cred := covdbTestCredential(1, 42)

	if err := d.InsertWebAuthnCredential(userID, cred); err != nil {
		t.Fatalf("InsertWebAuthnCredential: %v", err)
	}

	creds, err := d.GetWebAuthnCredentials(userID)
	if err != nil {
		t.Fatalf("GetWebAuthnCredentials: %v", err)
	}
	if len(creds) != 1 {
		t.Fatalf("expected 1 credential, got %d", len(creds))
	}
	got := creds[0]
	if !bytes.Equal(got.ID, cred.ID) {
		t.Errorf("credential ID = %v, want %v", got.ID, cred.ID)
	}
	if !bytes.Equal(got.PublicKey, cred.PublicKey) {
		t.Errorf("public key = %v, want %v", got.PublicKey, cred.PublicKey)
	}
	if got.AttestationType != "none" || got.AttestationFormat != "none" {
		t.Errorf("attestation = %q/%q, want none/none", got.AttestationType, got.AttestationFormat)
	}
	if got.Flags.ProtocolValue() != protocol.AuthenticatorFlags(0x41) {
		t.Errorf("flags = %#x, want %#x", got.Flags.ProtocolValue(), protocol.AuthenticatorFlags(0x41))
	}
	if got.Authenticator.SignCount != 42 {
		t.Errorf("sign count = %d, want 42", got.Authenticator.SignCount)
	}

	// A different user must not see alice's credentials.
	otherID := covdbCreateUser(t, d, "bob")
	creds, err = d.GetWebAuthnCredentials(otherID)
	if err != nil {
		t.Fatalf("GetWebAuthnCredentials(other): %v", err)
	}
	if len(creds) != 0 {
		t.Errorf("expected 0 credentials for other user, got %d", len(creds))
	}
}

func TestCovDBWebAuthnCredentialConstraints(t *testing.T) {
	d := openTestDB(t)
	userID := covdbCreateUser(t, d, "carol")
	cred := covdbTestCredential(3, 1)

	if err := d.InsertWebAuthnCredential(userID, cred); err != nil {
		t.Fatalf("insert: %v", err)
	}
	// Duplicate credential_id violates the UNIQUE constraint.
	if err := d.InsertWebAuthnCredential(userID, cred); err == nil {
		t.Error("expected UNIQUE constraint error for duplicate credential id")
	}
	// Unknown user violates the foreign key (foreign_keys=on).
	if err := d.InsertWebAuthnCredential(99999, covdbTestCredential(7, 1)); err == nil {
		t.Error("expected foreign key error for unknown user id")
	}
}

func TestCovDBGetUserByWebAuthnCredential(t *testing.T) {
	d := openTestDB(t)
	userID := covdbCreateUser(t, d, "dave")
	cred := covdbTestCredential(5, 3)
	if err := d.InsertWebAuthnCredential(userID, cred); err != nil {
		t.Fatalf("insert: %v", err)
	}

	gotID, username, err := d.GetUserByWebAuthnCredential(cred.ID)
	if err != nil {
		t.Fatalf("GetUserByWebAuthnCredential: %v", err)
	}
	if gotID != userID || username != "dave" {
		t.Errorf("got (%d, %q), want (%d, %q)", gotID, username, userID, "dave")
	}

	// Unknown credential id maps to ErrNotFound.
	_, _, err = d.GetUserByWebAuthnCredential([]byte{0xEE, 0xEE})
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("expected ErrNotFound for unknown credential, got %v", err)
	}
}

func TestCovDBUpdateWebAuthnSignCount(t *testing.T) {
	d := openTestDB(t)
	userID := covdbCreateUser(t, d, "erin")
	cred := covdbTestCredential(9, 1)
	if err := d.InsertWebAuthnCredential(userID, cred); err != nil {
		t.Fatalf("insert: %v", err)
	}

	newFlags := webauthn.NewCredentialFlags(protocol.AuthenticatorFlags(0x05))
	if err := d.UpdateWebAuthnSignCount(cred.ID, 100, newFlags); err != nil {
		t.Fatalf("UpdateWebAuthnSignCount: %v", err)
	}

	creds, err := d.GetWebAuthnCredentials(userID)
	if err != nil {
		t.Fatalf("GetWebAuthnCredentials: %v", err)
	}
	if len(creds) != 1 {
		t.Fatalf("expected 1 credential, got %d", len(creds))
	}
	if creds[0].Authenticator.SignCount != 100 {
		t.Errorf("sign count = %d, want 100", creds[0].Authenticator.SignCount)
	}
	if creds[0].Flags.ProtocolValue() != protocol.AuthenticatorFlags(0x05) {
		t.Errorf("flags = %#x, want %#x", creds[0].Flags.ProtocolValue(), protocol.AuthenticatorFlags(0x05))
	}

	// Updating an unknown credential id is a no-op, not an error.
	if err := d.UpdateWebAuthnSignCount([]byte{0xEE}, 5, newFlags); err != nil {
		t.Errorf("update of unknown credential should not error, got %v", err)
	}
}

func TestCovDBUserHandleRoundTrip(t *testing.T) {
	ids := []int64{0, 1, 255, 256, 1<<32 + 5, -1, 1 << 62}
	for _, id := range ids {
		handle := Int64ToUserHandle(id)
		if len(handle) != 8 {
			t.Fatalf("Int64ToUserHandle(%d) returned %d bytes, want 8", id, len(handle))
		}
		if binary.BigEndian.Uint64(handle) != uint64(id) {
			t.Errorf("handle for %d does not encode big-endian", id)
		}
		back, err := UserHandleToInt64(handle)
		if err != nil {
			t.Fatalf("UserHandleToInt64(%d): %v", id, err)
		}
		if back != id {
			t.Errorf("round trip %d -> %d", id, back)
		}
	}
}

func TestCovDBUserHandleToInt64Errors(t *testing.T) {
	// Too-short handles are rejected.
	for _, handle := range [][]byte{nil, {}, {1}, {1, 2, 3, 4, 5, 6, 7}} {
		if _, err := UserHandleToInt64(handle); err == nil {
			t.Errorf("expected error for %d-byte handle", len(handle))
		}
	}
	// Longer handles are accepted; only the first 8 bytes are used.
	extended := append(Int64ToUserHandle(7), 0xFF, 0xFF, 0xFF)
	back, err := UserHandleToInt64(extended)
	if err != nil {
		t.Fatalf("UserHandleToInt64(extended): %v", err)
	}
	if back != 7 {
		t.Errorf("extended handle decoded to %d, want 7", back)
	}
}

func TestCovDBGetUserIDAndUsername(t *testing.T) {
	d := openTestDB(t)
	id := covdbCreateUser(t, d, "frank")

	gotID, err := d.GetUserID("frank")
	if err != nil {
		t.Fatalf("GetUserID: %v", err)
	}
	if gotID != id {
		t.Errorf("GetUserID = %d, want %d", gotID, id)
	}

	gotName, err := d.GetUsernameByID(id)
	if err != nil {
		t.Fatalf("GetUsernameByID: %v", err)
	}
	if gotName != "frank" {
		t.Errorf("GetUsernameByID = %q, want %q", gotName, "frank")
	}

	// Unknown lookups map to ErrNotFound.
	if _, err := d.GetUserID("nobody"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetUserID(unknown) = %v, want ErrNotFound", err)
	}
	if _, err := d.GetUsernameByID(99999); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetUsernameByID(unknown) = %v, want ErrNotFound", err)
	}
}
