package server

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/config"
	"github.com/i5heu/MentisEterna/internal/db"
)

// L-22: boot must refuse a database carrying non-admin auth rows — the live
// hub's broadcast/replay log and the device registry are account-blind, so a
// second account would activate latent cross-user gaps.
func TestInitializeRefusesNonAdminAccounts(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	t.Setenv("MENTIS_INITIAL_PASSWORD", "test-password-123")

	d, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	if _, err := d.Exec(`INSERT INTO auth (username, password_hash) VALUES ('mallory', 'x')`); err != nil {
		t.Fatal(err)
	}
	s := New(d, "127.0.0.1:0", nil, nil, nil, nil, nil, nil)
	err = s.initialize(context.Background())
	if err == nil {
		t.Fatal("initialize succeeded with a non-admin auth row, want refusal")
	}
	if !strings.Contains(err.Error(), "single-account") {
		t.Fatalf("error = %q, want single-account refusal", err.Error())
	}
}
