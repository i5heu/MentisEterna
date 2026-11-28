package media

import (
	"bytes"
	"context"
	"os"
	"testing"
)

// These tests pin the data-integrity guarantees of ReadFile:
//   - a corrupt replica download is rejected by hash and never enters the
//     cache (it would poison every later read otherwise)
//   - a corrupt cache entry is dropped on decrypt failure so the file
//     recovers on the next read instead of being permanently unreadable

func corruptStoredObjects(t *testing.T, store *fakeReplicaStore) {
	t.Helper()
	store.mu.Lock()
	defer store.mu.Unlock()
	for k, data := range store.objects {
		if len(data) == 0 {
			continue
		}
		// Flip a byte near the tail — the kind of damage a cut connection leaves.
		data[len(data)-2] ^= 0xFF
		store.objects[k] = data
	}
}

func TestReadFileRejectsCorruptReplicaAndDoesNotCache(t *testing.T) {
	svc, store := newTestService(t)
	ctx := context.Background()

	res, err := svc.DB.Exec(`INSERT INTO notes (title) VALUES ('test note')`)
	if err != nil {
		t.Fatal(err)
	}
	noteID, _ := res.LastInsertId()

	plaintext := []byte("must survive a corrupt download")
	rec, _, err := svc.CreateAttachment(ctx, noteID, "test.txt", "text/plain", bytes.NewReader(plaintext))
	if err != nil {
		t.Fatal(err)
	}

	// Force the replica path and corrupt every stored copy.
	_ = svc.Cache.Delete(rec.ID, rec.CiphertextSHA256)
	corruptStoredObjects(t, store)

	var decrypted bytes.Buffer
	if _, err := svc.ReadFile(ctx, rec.ID, &decrypted); err == nil {
		t.Fatal("expected ReadFile to fail on hash-mismatched replica")
	}

	// The corrupt download must not have entered the cache.
	if _, err := os.Stat(svc.Cache.PathFor(rec.ID, rec.CiphertextSHA256)); !os.IsNotExist(err) {
		t.Error("corrupt replica was cached: hash verification missing")
	}

	// A fresh upload after the corrupt episode must read back fine —
	// the rejected fetch left no wedge behind.
	plain2 := []byte("healthy after corrupt-fetch episode")
	rec2, _, err := svc.CreateAttachment(ctx, noteID, "test2.txt", "text/plain", bytes.NewReader(plain2))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if _, err := svc.ReadFile(ctx, rec2.ID, &out); err != nil {
		t.Fatalf("ReadFile after corrupt-fetch episode: %v", err)
	}
	if !bytes.Equal(out.Bytes(), plain2) {
		t.Error("decrypted data doesn't match after corrupt-fetch episode")
	}
}

func TestReadFileDropsCorruptCacheEntry(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	res, err := svc.DB.Exec(`INSERT INTO notes (title) VALUES ('test note')`)
	if err != nil {
		t.Fatal(err)
	}
	noteID, _ := res.LastInsertId()

	plaintext := []byte("cache self-heal payload")
	rec, _, err := svc.CreateAttachment(ctx, noteID, "test.txt", "text/plain", bytes.NewReader(plaintext))
	if err != nil {
		t.Fatal(err)
	}

	// Poison the cache entry with garbage that fails to decrypt.
	cachePath := svc.Cache.PathFor(rec.ID, rec.CiphertextSHA256)
	if err := os.WriteFile(cachePath, []byte("garbage not even close to a valid ciphertext"), 0o600); err != nil {
		t.Fatal(err)
	}

	// First read fails (chunked decryption may already have written partial
	// data, so the response cannot be retried) — but the entry is dropped.
	var decrypted bytes.Buffer
	if _, err := svc.ReadFile(ctx, rec.ID, &decrypted); err == nil {
		t.Fatal("expected ReadFile to fail on corrupt cache entry")
	}
	if _, err := os.Stat(cachePath); !os.IsNotExist(err) {
		t.Fatal("corrupt cache entry was not deleted: file stays unreadable forever")
	}

	// Second read refetches a hash-verified replica and succeeds.
	decrypted.Reset()
	if _, err := svc.ReadFile(ctx, rec.ID, &decrypted); err != nil {
		t.Fatalf("ReadFile after cache drop: %v", err)
	}
	if !bytes.Equal(decrypted.Bytes(), plaintext) {
		t.Error("decrypted data doesn't match after cache self-heal")
	}
}
