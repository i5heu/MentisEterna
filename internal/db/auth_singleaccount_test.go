package db

import (
	"testing"
)

func TestNonAdminAccounts(t *testing.T) {
	d, err := OpenInMemory()
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = d.Close() }()

	// Empty auth table: no non-admin accounts.
	names, err := d.NonAdminAccounts()
	if err != nil {
		t.Fatalf("empty: %v", err)
	}
	if len(names) != 0 {
		t.Fatalf("empty auth: got %v, want none", names)
	}

	if err := d.SetAdminPassword("pw"); err != nil {
		t.Fatalf("set admin: %v", err)
	}
	names, err = d.NonAdminAccounts()
	if err != nil {
		t.Fatalf("admin only: %v", err)
	}
	if len(names) != 0 {
		t.Fatalf("admin only: got %v, want none", names)
	}

	if _, err := d.Exec(`INSERT INTO auth (username, password_hash) VALUES ('mallory', 'x'), ('bob', 'y')`); err != nil {
		t.Fatal(err)
	}
	names, err = d.NonAdminAccounts()
	if err != nil {
		t.Fatalf("with extras: %v", err)
	}
	if len(names) != 2 || names[0] != "bob" || names[1] != "mallory" {
		t.Fatalf("got %v, want [bob mallory]", names)
	}
}
