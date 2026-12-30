package db

import (
	"os"
	"path/filepath"
	"testing"
)

// TestOpenRestrictsFileMode pins §3.6: the database file (all notes, session
// tokens, media keys) must not be readable by other local accounts.
func TestOpenRestrictsFileMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mode.db")
	d, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if _, err := d.Exec(`CREATE TABLE t (id INTEGER)`); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		fi, err := os.Stat(p)
		if err != nil {
			if os.IsNotExist(err) {
				continue // sidecar already checkpointed away
			}
			t.Fatalf("stat %s: %v", p, err)
		}
		if got := fi.Mode().Perm(); got != 0o600 {
			t.Errorf("%s mode = %o, want 600", p, got)
		}
	}
}

// TestOpenTightensPreexistingLooseMode pins that a database file created
// earlier with a loose mode is tightened on open.
func TestOpenTightensPreexistingLooseMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "loose.db")
	if err := os.WriteFile(path, []byte("SQLite format 3\x00"), 0o644); err != nil {
		t.Fatalf("write loose file: %v", err)
	}
	// A garbage file fails to open as a database — but the mode tightening
	// happens before SQLite parses it, which is what this test pins.
	_, _ = Open(path)
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Errorf("pre-existing file mode = %o, want 600", got)
	}
}

// TestOpenSecureDeleteEnabled pins §3.23: deleted content is overwritten
// with zeros on every pooled connection.
func TestOpenSecureDeleteEnabled(t *testing.T) {
	for name, open := range map[string]func() (*DB, error){
		"file": func() (*DB, error) { return Open(filepath.Join(t.TempDir(), "sd.db")) },
		"memory": func() (*DB, error) {
			d, err := OpenInMemory()
			if err == nil {
				d.SetMaxOpenConns(1)
			}
			return d, err
		},
	} {
		t.Run(name, func(t *testing.T) {
			d, err := open()
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			defer func() { _ = d.Close() }()
			var mode int
			if err := d.QueryRow(`PRAGMA secure_delete`).Scan(&mode); err != nil {
				t.Fatalf("pragma: %v", err)
			}
			if mode != 1 {
				t.Errorf("secure_delete = %d, want 1 (on)", mode)
			}
		})
	}
}
