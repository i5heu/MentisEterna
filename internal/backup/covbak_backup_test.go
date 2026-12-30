package backup

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// --- Stats ---

func TestCovBAKStats(t *testing.T) {
	ctx := context.Background()
	endpoints := backupTestEndpoints()
	key := covbakTestKey(31)

	t.Run("deduplicates keys across endpoints", func(t *testing.T) {
		store := newFakeBackupStore()
		// Same logical backup on both endpoints counts once; a second
		// backup exists only on the secondary.
		store.objects["primary/backups/a"] = []byte("aaa")
		store.objects["secondary/backups/a"] = []byte("aaa")
		store.objects["secondary/backups/b"] = []byte("bbbbb")
		svc := NewService(nil, store, endpoints, key)

		stats, err := svc.Stats(ctx)
		if err != nil {
			t.Fatalf("Stats: %v", err)
		}
		if stats.Count != 2 {
			t.Errorf("Count = %d, want 2 (deduplicated by key)", stats.Count)
		}
		if stats.TotalSizeBytes != 3+5 {
			t.Errorf("TotalSizeBytes = %d, want 8", stats.TotalSizeBytes)
		}
	})

	t.Run("list failure on one endpoint is tolerated", func(t *testing.T) {
		store := newCovBAKFailStore()
		store.listObjectsErr = map[string]error{"primary": errors.New("list boom")}
		store.objects["secondary/backups/a"] = []byte("aaa")
		svc := NewService(nil, store, endpoints, key)

		stats, err := svc.Stats(ctx)
		if err != nil {
			t.Fatalf("Stats: %v", err)
		}
		if stats.Count != 1 || stats.TotalSizeBytes != 3 {
			t.Errorf("stats = %+v, want {1 3}", stats)
		}
	})

	t.Run("no endpoints", func(t *testing.T) {
		svc := NewService(nil, newFakeBackupStore(), nil, key)
		stats, err := svc.Stats(ctx)
		if err != nil {
			t.Fatalf("Stats: %v", err)
		}
		if stats.Count != 0 || stats.TotalSizeBytes != 0 {
			t.Errorf("stats = %+v, want zero", stats)
		}
	})
}

// --- Purge ---

func TestCovBAKPurgeErrorPaths(t *testing.T) {
	ctx := context.Background()
	endpoints := backupTestEndpoints()
	key := covbakTestKey(32)
	oldKey := "backups/mentis-2020-01-01T00-00-00.db.enc"
	newKey := "backups/mentis-2026-01-01T00-00-00.db.enc"

	t.Run("list failure reported per endpoint", func(t *testing.T) {
		store := newCovBAKFailStore()
		store.listErr = map[string]error{"primary": errors.New("list boom")}
		store.objects["secondary/"+oldKey] = []byte("old")
		store.objects["secondary/"+newKey] = []byte("new")
		svc := NewService(nil, store, endpoints, key)

		summary, err := svc.Purge(ctx)
		if err != nil {
			t.Fatalf("Purge: %v", err)
		}
		if !strings.Contains(summary, "primary: list error") {
			t.Errorf("summary should report the list error, got %q", summary)
		}
		// The healthy endpoint still gets cleaned up.
		if _, ok := store.objects["secondary/"+oldKey]; ok {
			t.Error("secondary: outdated backup was not purged")
		}
	})

	t.Run("endpoint with no backups", func(t *testing.T) {
		store := newFakeBackupStore()
		store.objects["primary/"+newKey] = []byte("new")
		// secondary holds nothing at all.
		svc := NewService(nil, store, endpoints, key)

		summary, err := svc.Purge(ctx)
		if err != nil {
			t.Fatalf("Purge: %v", err)
		}
		if !strings.Contains(summary, "secondary: 0 found, 0 deleted") {
			t.Errorf("summary should report the empty endpoint, got %q", summary)
		}
	})

	t.Run("delete failure is tolerated and counted", func(t *testing.T) {
		store := newCovBAKFailStore()
		store.deleteErr = map[string]error{"primary": errors.New("delete boom")}
		for _, ep := range endpoints {
			store.objects[ep.ID+"/"+oldKey] = []byte("old")
			store.objects[ep.ID+"/"+newKey] = []byte("new")
		}
		svc := NewService(nil, store, endpoints, key)

		summary, err := svc.Purge(ctx)
		if err != nil {
			t.Fatalf("Purge: %v", err)
		}
		// primary's delete failed: the object survives and the summary
		// reports 0 deleted there; secondary deleted normally.
		if _, ok := store.objects["primary/"+oldKey]; !ok {
			t.Error("primary: backup was deleted despite the injected delete failure")
		}
		if !strings.Contains(summary, "primary: 2 found, 0 deleted") {
			t.Errorf("summary should report 0 deleted on primary, got %q", summary)
		}
		if _, ok := store.objects["secondary/"+oldKey]; ok {
			t.Error("secondary: outdated backup was not purged")
		}
	})
}

// --- Run ---

func TestCovBAKRunUploadFailures(t *testing.T) {
	ctx := context.Background()
	endpoints := backupTestEndpoints()
	key := covbakTestKey(33)

	t.Run("all uploads fail", func(t *testing.T) {
		d := openBackupTestDB(t)
		store := newCovBAKFailStore()
		store.putErr = map[string]error{
			"primary":   errors.New("put boom"),
			"secondary": errors.New("put boom"),
		}
		svc := NewService(d.DB, store, endpoints, key)
		_, err := svc.Run(ctx)
		if err == nil {
			t.Fatal("expected error when all uploads fail")
		}
		if !strings.Contains(err.Error(), "uploads failed") {
			t.Errorf("unexpected error: %v", err)
		}
	})

	t.Run("partial upload returns key and error", func(t *testing.T) {
		// Why: callers must not report unqualified success when one replica is
		// missing, while the healthy replica and its key must remain usable.
		d := openBackupTestDB(t)
		store := newCovBAKFailStore()
		putErr := errors.New("put boom")
		store.putErr = map[string]error{"secondary": putErr}
		svc := NewService(d.DB, store, endpoints, key)
		remoteKey, err := svc.Run(ctx)
		if !errors.Is(err, putErr) {
			t.Fatalf("expected partial upload error wrapping the endpoint failure, got %v", err)
		}
		if remoteKey == "" {
			t.Fatal("partial upload must return the preserved backup key")
		}
		if _, ok := store.objects["primary/"+remoteKey]; !ok {
			t.Error("primary should hold the backup")
		}
		if _, ok := store.objects["secondary/"+remoteKey]; ok {
			t.Error("secondary upload should have failed")
		}
	})

	t.Run("snapshot failure on closed database", func(t *testing.T) {
		d := openBackupTestDB(t)
		if err := d.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		svc := NewService(d.DB, newFakeBackupStore(), endpoints, key)
		_, err := svc.Run(ctx)
		if err == nil || !strings.Contains(err.Error(), "snapshot") {
			t.Fatalf("expected snapshot error, got %v", err)
		}
	})

	t.Run("encrypt failure on bad key size", func(t *testing.T) {
		d := openBackupTestDB(t)
		svc := NewService(d.DB, newFakeBackupStore(), endpoints, make([]byte, 16))
		_, err := svc.Run(ctx)
		if err == nil || !strings.Contains(err.Error(), "encrypt") {
			t.Fatalf("expected encrypt error, got %v", err)
		}
	})
}

// --- encryptFileToPath ---

func TestCovBAKEncryptFileToPath(t *testing.T) {
	key := covbakTestKey(34)

	t.Run("missing source file", func(t *testing.T) {
		svc := NewService(nil, nil, nil, key)
		_, err := svc.encryptFileToPath(filepath.Join(t.TempDir(), "missing.bin"))
		if err == nil || !strings.Contains(err.Error(), "open plaintext bundle") {
			t.Fatalf("expected open error, got %v", err)
		}
	})

	t.Run("bad key size removes temp file", func(t *testing.T) {
		dir := t.TempDir()
		src := filepath.Join(dir, "plain.bin")
		if err := os.WriteFile(src, []byte("plaintext"), 0o600); err != nil {
			t.Fatalf("write source: %v", err)
		}
		svc := NewService(nil, nil, nil, make([]byte, 16))
		if _, err := svc.encryptFileToPath(src); err == nil {
			t.Fatal("expected encrypt error for 16-byte key")
		}
		// No mentis-backup-enc-* temp file may leak.
		matches, err := filepath.Glob(filepath.Join(os.TempDir(), "mentis-backup-enc-*"))
		if err != nil {
			t.Fatalf("glob: %v", err)
		}
		if len(matches) != 0 {
			t.Errorf("encrypted temp files leaked: %v", matches)
		}
	})

	t.Run("round trip through DecryptToPath", func(t *testing.T) {
		dir := t.TempDir()
		src := filepath.Join(dir, "plain.bin")
		plaintext := bytes.Repeat([]byte("data-"), 1000)
		if err := os.WriteFile(src, plaintext, 0o600); err != nil {
			t.Fatalf("write source: %v", err)
		}
		svc := NewService(nil, nil, nil, key)
		encPath, err := svc.encryptFileToPath(src)
		if err != nil {
			t.Fatalf("encryptFileToPath: %v", err)
		}
		defer func() { _ = os.Remove(encPath) }()

		f, err := os.Open(encPath)
		if err != nil {
			t.Fatalf("open encrypted: %v", err)
		}
		defer func() { _ = f.Close() }()
		out := filepath.Join(dir, "decrypted.bin")
		if err := DecryptToPath(context.Background(), f, key, out); err != nil {
			t.Fatalf("DecryptToPath: %v", err)
		}
		got, err := os.ReadFile(out)
		if err != nil {
			t.Fatalf("read decrypted: %v", err)
		}
		if !bytes.Equal(got, plaintext) {
			t.Error("round trip mismatch")
		}
	})
}

// --- snapshot ---

func TestCovBAKSnapshotClosedSource(t *testing.T) {
	d := openBackupTestDB(t)
	if err := d.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	svc := NewService(d.DB, newFakeBackupStore(), backupTestEndpoints(), covbakTestKey(35))
	if _, err := svc.snapshot(context.Background()); err == nil {
		t.Fatal("expected error snapshotting a closed database")
	}
}

func TestCovBAKSnapshotCapturesCommittedData(t *testing.T) {
	d := openBackupTestDB(t)
	if _, err := d.Exec(`INSERT INTO notes (title) VALUES ('snapshot note')`); err != nil {
		t.Fatalf("insert note: %v", err)
	}
	svc := NewService(d.DB, newFakeBackupStore(), backupTestEndpoints(), covbakTestKey(36))
	snapshotPath, err := svc.snapshot(context.Background())
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	defer func() { _ = os.Remove(snapshotPath) }()
	if fileSize(snapshotPath) == 0 {
		t.Fatal("empty snapshot")
	}
	// The snapshot is a self-contained SQLite database containing the row.
	restored, err := sql.Open("sqlite3", snapshotPath)
	if err != nil {
		t.Fatalf("open snapshot: %v", err)
	}
	defer func() { _ = restored.Close() }()
	var title string
	if err := restored.QueryRow(`SELECT title FROM notes WHERE id = 1`).Scan(&title); err != nil {
		t.Fatalf("query snapshot: %v", err)
	}
	if title != "snapshot note" {
		t.Errorf("title = %q, want %q", title, "snapshot note")
	}
}
