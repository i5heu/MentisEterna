package server

import (
	"os"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/db"
)

// TestInitAdminPasswordRequiresEnvVar pins §3.15: the initial admin password
// is never generated and printed to stdout. The operator supplies it via
// MENTIS_INITIAL_PASSWORD; without it, boot refuses with a clear instruction.
func TestInitAdminPasswordRequiresEnvVar(t *testing.T) {
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = d.Close() }()

	// Ensure the env var is unset.
	if err := os.Unsetenv("MENTIS_INITIAL_PASSWORD"); err != nil {
		t.Fatalf("unset env: %v", err)
	}

	err = initAdminPassword(d)
	if err == nil {
		t.Fatal("expected error when MENTIS_INITIAL_PASSWORD is unset")
	}
	if !strings.Contains(err.Error(), "MENTIS_INITIAL_PASSWORD") {
		t.Fatalf("error should mention MENTIS_INITIAL_PASSWORD, got: %v", err)
	}
}

// TestInitAdminPasswordFromEnvVar verifies the password is set from the env
// var on first boot.
func TestInitAdminPasswordFromEnvVar(t *testing.T) {
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = d.Close() }()

	t.Setenv("MENTIS_INITIAL_PASSWORD", "my-secure-password-123")

	if err := initAdminPassword(d); err != nil {
		t.Fatalf("initAdminPassword: %v", err)
	}

	// The password must work for login.
	ok, err := d.CheckPassword("admin", "my-secure-password-123")
	if err != nil {
		t.Fatalf("CheckPassword: %v", err)
	}
	if !ok {
		t.Fatal("password from MENTIS_INITIAL_PASSWORD must validate")
	}
}

// TestInitAdminPasswordEnvVarTooShort verifies the minimum length enforcement.
func TestInitAdminPasswordEnvVarTooShort(t *testing.T) {
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = d.Close() }()

	t.Setenv("MENTIS_INITIAL_PASSWORD", "short")

	err = initAdminPassword(d)
	if err == nil {
		t.Fatal("expected error for short password")
	}
	if !strings.Contains(err.Error(), "12") {
		t.Fatalf("error should mention minimum length, got: %v", err)
	}
}

// TestInitAdminPasswordDoesNotOverwrite verifies an existing password is
// never overwritten by the env var.
func TestInitAdminPasswordDoesNotOverwrite(t *testing.T) {
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = d.Close() }()

	if err := d.SetAdminPassword("existing-password"); err != nil {
		t.Fatalf("SetAdminPassword: %v", err)
	}

	t.Setenv("MENTIS_INITIAL_PASSWORD", "new-password-should-not-apply")

	if err := initAdminPassword(d); err != nil {
		t.Fatalf("initAdminPassword: %v", err)
	}

	// The original password must still work.
	ok, err := d.CheckPassword("admin", "existing-password")
	if err != nil || !ok {
		t.Fatal("existing password must be preserved")
	}
}

// TestInitAdminPasswordRejectsLegacyHash pins L-5/L-16: boot refuses while a
// legacy SHA-512 hash exists.
func TestInitAdminPasswordRejectsLegacyHash(t *testing.T) {
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = d.Close() }()

	// Insert a legacy SHA-512 hash directly.
	legacyHash := "ab" + strings.Repeat("cd", 63) // 128 hex chars
	if _, err := d.Exec(`INSERT INTO auth (username, password_hash) VALUES ('admin', ?)`, legacyHash); err != nil {
		t.Fatalf("insert legacy hash: %v", err)
	}

	t.Setenv("MENTIS_INITIAL_PASSWORD", "some-password-123")

	err = initAdminPassword(d)
	if err == nil {
		t.Fatal("expected error for legacy SHA-512 hash")
	}
	if !strings.Contains(err.Error(), "legacy") {
		t.Fatalf("error should mention legacy hash, got: %v", err)
	}
}
