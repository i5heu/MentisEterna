package server

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/db"
)

func TestCovauthInitAdminPasswordReturnsErrors(t *testing.T) {
	t.Run("closed db", func(t *testing.T) {
		d, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
		if err != nil {
			t.Fatalf("open db: %v", err)
		}
		if err := d.Close(); err != nil {
			t.Fatalf("close db: %v", err)
		}
		err = initAdminPassword(d)
		// HasLegacyPasswordHash runs first on a closed DB.
		if err == nil || !strings.Contains(err.Error(), "auth: check legacy password hash") {
			t.Fatalf("initAdminPassword error = %v, want legacy-hash check error", err)
		}
	})

	t.Run("set fails", func(t *testing.T) {
		d, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
		if err != nil {
			t.Fatalf("open db: %v", err)
		}
		defer func() { _ = d.Close() }()
		t.Setenv("MENTIS_INITIAL_PASSWORD", "test-initial-password-123")
		if _, err := d.Exec(`CREATE TRIGGER covauth_fail_auth BEFORE INSERT ON auth
			BEGIN SELECT RAISE(ABORT, 'covauth: auth insert refused'); END`); err != nil {
			t.Fatalf("create trigger: %v", err)
		}
		err = initAdminPassword(d)
		if err == nil || !strings.Contains(err.Error(), "auth: set admin password") {
			t.Fatalf("initAdminPassword error = %v, want admin-password set error", err)
		}
	})
}
