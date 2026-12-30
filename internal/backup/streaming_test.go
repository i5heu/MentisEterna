package backup

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The backup format changed from one-shot GCM (whole backup sealed as one
// blob — OOMs at multi-GB scale) to chunked streaming. These tests pin the
// compatibility and reliability guarantees of that change:
//   - legacy one-shot backup objects still decrypt via the auto-detecting
//     DecryptToPath (restoring a pre-upgrade backup must keep working);
//   - the streaming round-trip decrypts what the streaming encryptor wrote;
//   - Purge never deletes from an endpoint that is behind the newest
//     backup — a flaky endpoint must not be purged down to zero copies.

func TestDecryptToPathSupportsLegacyOneShotObjects(t *testing.T) {
	key := bytes.Repeat([]byte{9}, 32)
	plaintext := []byte("legacy one-shot backup payload")

	legacy, err := Encrypt(plaintext, key)
	if err != nil {
		t.Fatalf("Encrypt legacy: %v", err)
	}

	out := filepath.Join(t.TempDir(), "legacy-decrypted.bin")
	if err := DecryptToPath(context.Background(), bytes.NewReader(legacy), key, out); err != nil {
		t.Fatalf("DecryptToPath legacy: %v", err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, plaintext) {
		t.Fatal("legacy object decrypted to different plaintext")
	}
}

func TestDecryptToPathStreamsNewFormat(t *testing.T) {
	key := bytes.Repeat([]byte{3}, 32)
	// Larger than one chunk to exercise the chunk loop.
	plaintext := bytes.Repeat([]byte("stream-me-"), (streamChunkSize/10)+7)

	var enc bytes.Buffer
	if err := EncryptToWriterStream(bytes.NewReader(plaintext), &enc, key); err != nil {
		t.Fatalf("EncryptToWriterStream: %v", err)
	}
	if !bytes.HasPrefix(enc.Bytes(), []byte(streamMagic)) {
		t.Fatalf("streaming object does not start with %q magic", streamMagic)
	}

	out := filepath.Join(t.TempDir(), "stream-decrypted.bin")
	if err := DecryptToPath(context.Background(), bytes.NewReader(enc.Bytes()), key, out); err != nil {
		t.Fatalf("DecryptToPath: %v", err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, plaintext) {
		t.Fatalf("streaming round-trip mismatch: got %d bytes, want %d", len(got), len(plaintext))
	}
}

func TestDecryptToPathRejectsTamperedStream(t *testing.T) {
	key := bytes.Repeat([]byte{5}, 32)
	plaintext := []byte("authenticity matters")

	var enc bytes.Buffer
	if err := EncryptToWriterStream(bytes.NewReader(plaintext), &enc, key); err != nil {
		t.Fatalf("EncryptToWriterStream: %v", err)
	}
	tampered := append([]byte{}, enc.Bytes()...)
	tampered[len(tampered)-3] ^= 0xFF // flip a bit in the authenticated final marker

	out := filepath.Join(t.TempDir(), "tampered.bin")
	if err := DecryptToPath(context.Background(), bytes.NewReader(tampered), key, out); err == nil {
		t.Fatal("expected GCM authentication failure for tampered stream")
	}
}

func TestPurgeSkipsEndpointBehindNewestBackup(t *testing.T) {
	ctx := context.Background()
	store := newFakeBackupStore()
	endpoints := backupTestEndpoints()
	key := bytes.Repeat([]byte{11}, 32)
	svc := NewService(nil, store, endpoints, key) // DB not needed for Purge

	// Both endpoints have an old backup; only primary has the new one.
	oldKey := "backups/mentis-2020-01-01T00-00-00.db.enc"
	newKey := "backups/mentis-2026-01-01T00-00-00.db.enc"
	for _, ep := range endpoints {
		store.objects[ep.ID+"/"+oldKey] = []byte("old")
	}
	store.objects["primary/"+newKey] = []byte("new")

	summary, err := svc.Purge(ctx)
	if err != nil {
		t.Fatalf("Purge: %v", err)
	}

	// The old backup is far outside retention on BOTH endpoints, but the
	// secondary endpoint missed the newest backup: it must keep the old
	// copy (it is the only one it has) and be reported as skipped.
	if _, ok := store.objects["primary/"+oldKey]; ok {
		t.Error("primary: outdated backup was not purged")
	}
	if _, ok := store.objects["secondary/"+oldKey]; !ok {
		t.Error("secondary: its only backup was purged despite being behind — data-loss path")
	}
	if !strings.Contains(summary, "secondary: skipped") {
		t.Errorf("expected secondary to be reported as skipped, got: %s", summary)
	}
}

func TestPurgeCleansUpToDateEndpoints(t *testing.T) {
	ctx := context.Background()
	store := newFakeBackupStore()
	endpoints := backupTestEndpoints()
	key := bytes.Repeat([]byte{13}, 32)
	svc := NewService(nil, store, endpoints, key)

	// Both endpoints fully caught up: old backups are purgeable.
	oldKey := "backups/mentis-2020-01-01T00-00-00.db.enc"
	newKey := "backups/mentis-2026-01-01T00-00-00.db.enc"
	for _, ep := range endpoints {
		store.objects[ep.ID+"/"+oldKey] = []byte("old")
		store.objects[ep.ID+"/"+newKey] = []byte("new")
	}

	if _, err := svc.Purge(ctx); err != nil {
		t.Fatalf("Purge: %v", err)
	}
	for _, ep := range endpoints {
		if _, ok := store.objects[ep.ID+"/"+oldKey]; ok {
			t.Errorf("%s: outdated backup was not purged on caught-up endpoint", ep.ID)
		}
		if _, ok := store.objects[ep.ID+"/"+newKey]; !ok {
			t.Errorf("%s: newest backup was wrongly purged", ep.ID)
		}
	}
}

// TestRunLeavesNoTempFiles verifies the streaming Run cleans up its spool
// files even though they now outnumber the old in-memory path.
func TestRunLeavesNoTempFiles(t *testing.T) {
	ctx := context.Background()
	before, err := filepath.Glob(filepath.Join(os.TempDir(), "mentis-backup-*"))
	if err != nil {
		t.Fatal(err)
	}

	d := openBackupTestDB(t)
	store := newFakeBackupStore()
	endpoints := backupTestEndpoints()
	createAttachmentForBackup(t, d, store, endpoints)
	key := bytes.Repeat([]byte{17}, 32)

	svc := NewService(d.DB, store, endpoints, key)
	if _, err := svc.Run(ctx); err != nil {
		t.Fatalf("Run: %v", err)
	}

	after, err := filepath.Glob(filepath.Join(os.TempDir(), "mentis-backup-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Errorf("backup Run leaked temp files: before=%d after=%d (%v)", len(before), len(after), after)
	}
}
