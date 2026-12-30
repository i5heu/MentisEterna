package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"
	"pgregory.net/rapid"
)

func TestServiceRunRestoreRoundTripIntegrity(t *testing.T) {
	ctx := context.Background()
	d := openBackupTestDB(t)
	store := newFakeBackupStore()
	endpoints := backupTestEndpoints()
	key := bytes.Repeat([]byte{0x5a}, 32)

	res, err := d.Exec(`INSERT INTO notes (title) VALUES (?)`, "round-trip note")
	if err != nil {
		t.Fatalf("insert note: %v", err)
	}
	noteID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("note id: %v", err)
	}
	if _, err := d.Exec(`INSERT INTO updates (note_id, body) VALUES (?, ?)`, noteID, "body survives the bundle ✓"); err != nil {
		t.Fatalf("insert update: %v", err)
	}
	// More than 5 MiB forces multiple 128-page SQLite backup steps and more
	// than one 4 MiB encryption chunk, covering the new streaming loops rather
	// than only the small-database fast path.
	largePayload := bytes.Repeat([]byte("0123456789abcdef"), (5<<20)/16)
	if _, err := d.Exec(`CREATE TABLE roundtrip_payload (id INTEGER PRIMARY KEY, data BLOB NOT NULL)`); err != nil {
		t.Fatalf("create payload table: %v", err)
	}
	if _, err := d.Exec(`INSERT INTO roundtrip_payload (id, data) VALUES (1, ?)`, largePayload); err != nil {
		t.Fatalf("insert large payload: %v", err)
	}
	rec := createAttachmentForBackup(t, d, store, endpoints)

	svc := NewService(d.DB, store, endpoints, key)
	remoteKey, err := svc.Run(ctx)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	encrypted, ok := store.objects["primary/"+remoteKey]
	if !ok {
		t.Fatalf("stored bundle %q is missing", remoteKey)
	}

	bundlePath := filepath.Join(t.TempDir(), "decrypted.bundle")
	if err := DecryptToPath(ctx, bytes.NewReader(encrypted), key, bundlePath); err != nil {
		t.Fatalf("DecryptToPath: %v", err)
	}
	bundleFile, err := os.Open(bundlePath)
	if err != nil {
		t.Fatalf("open decrypted bundle: %v", err)
	}
	defer func() { _ = bundleFile.Close() }()

	restoreStore := newFakeBackupStore()
	outputPath := filepath.Join(t.TempDir(), "restored.db")
	restoreResult, err := RestorePayload(ctx, bundleFile, outputPath, restoreStore, endpoints)
	if err != nil {
		t.Fatalf("RestorePayload: %v", err)
	}
	if restoreResult.Format != "bundle-v1" || restoreResult.DBBytes <= 5<<20 || restoreResult.MediaFiles != 1 || restoreResult.MediaCopies != len(endpoints) {
		t.Fatalf("unexpected restore result (the DB must exceed one crypto chunk): %+v", restoreResult)
	}

	restoredDB, err := sql.Open("sqlite3", outputPath)
	if err != nil {
		t.Fatalf("open restored database: %v", err)
	}
	restoredDB.SetMaxOpenConns(1)
	defer func() { _ = restoredDB.Close() }()

	var integrity string
	if err := restoredDB.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil {
		t.Fatalf("integrity_check: %v", err)
	}
	if integrity != "ok" {
		t.Fatalf("integrity_check = %q, want ok", integrity)
	}

	var gotPayload []byte
	if err := restoredDB.QueryRow(`SELECT data FROM roundtrip_payload WHERE id = 1`).Scan(&gotPayload); err != nil {
		t.Fatalf("query restored large payload: %v", err)
	}
	wantPayloadHash := sha256.Sum256(largePayload)
	gotPayloadHash := sha256.Sum256(gotPayload)
	if diff := cmp.Diff(wantPayloadHash, gotPayloadHash); diff != "" {
		t.Errorf("restored large payload hash mismatch (-want +got):\n%s", diff)
	}

	var gotNote struct {
		Title string
		Body  string
	}
	if err := restoredDB.QueryRow(`SELECT n.title, u.body FROM notes n JOIN updates u ON u.note_id = n.id WHERE n.id = ?`, noteID).Scan(&gotNote.Title, &gotNote.Body); err != nil {
		t.Fatalf("query restored note: %v", err)
	}
	wantNote := struct {
		Title string
		Body  string
	}{Title: "round-trip note", Body: "body survives the bundle ✓"}
	if diff := cmp.Diff(wantNote, gotNote); diff != "" {
		t.Errorf("restored note mismatch (-want +got):\n%s", diff)
	}

	var gotFile struct {
		StorageKey string
		Replicas   int
	}
	if err := restoredDB.QueryRow(`SELECT f.storage_key, (SELECT COUNT(*) FROM file_s3 WHERE file_id = f.id AND state = 'uploaded') FROM files f WHERE f.id = ?`, rec.ID).Scan(&gotFile.StorageKey, &gotFile.Replicas); err != nil {
		t.Fatalf("query restored file: %v", err)
	}
	wantFile := struct {
		StorageKey string
		Replicas   int
	}{StorageKey: rec.StorageKey, Replicas: len(endpoints)}
	if diff := cmp.Diff(wantFile, gotFile); diff != "" {
		t.Errorf("restored file metadata mismatch (-want +got):\n%s", diff)
	}

	originalCiphertext := store.objects["primary/"+rec.StorageKey]
	for _, ep := range endpoints {
		restoredCiphertext, ok := restoreStore.objects[ep.ID+"/"+rec.StorageKey]
		if !ok {
			t.Errorf("restored media is missing on %s", ep.ID)
			continue
		}
		if diff := cmp.Diff(originalCiphertext, restoredCiphertext); diff != "" {
			t.Errorf("restored media mismatch on %s (-want +got):\n%s", ep.ID, diff)
		}
	}
}

func TestLegacyEncryptedDatabaseRoundTripIntegrity(t *testing.T) {
	ctx := context.Background()
	key := bytes.Repeat([]byte{0xa5}, 32)
	sourcePath := covbakDBPath(t,
		`CREATE TABLE notes (id INTEGER PRIMARY KEY, title TEXT NOT NULL)`,
		`CREATE TABLE updates (id INTEGER PRIMARY KEY, note_id INTEGER NOT NULL, body TEXT NOT NULL)`,
		`INSERT INTO notes (id, title) VALUES (7, 'legacy note')`,
		`INSERT INTO updates (id, note_id, body) VALUES (9, 7, 'legacy body')`,
	)
	plaintext, err := os.ReadFile(sourcePath)
	if err != nil {
		t.Fatalf("read legacy source database: %v", err)
	}
	encrypted, err := Encrypt(plaintext, key)
	if err != nil {
		t.Fatalf("Encrypt legacy database: %v", err)
	}

	decryptedPath := filepath.Join(t.TempDir(), "legacy.bundle")
	if err := DecryptToPath(ctx, bytes.NewReader(encrypted), key, decryptedPath); err != nil {
		t.Fatalf("DecryptToPath legacy database: %v", err)
	}
	decryptedFile, err := os.Open(decryptedPath)
	if err != nil {
		t.Fatalf("open decrypted legacy database: %v", err)
	}
	defer func() { _ = decryptedFile.Close() }()

	outputPath := filepath.Join(t.TempDir(), "legacy-restored.db")
	result, err := RestorePayload(ctx, decryptedFile, outputPath, newFakeBackupStore(), backupTestEndpoints())
	if err != nil {
		t.Fatalf("RestorePayload legacy database: %v", err)
	}
	wantResult := RestoreResult{Format: "legacy-db", DBBytes: len(plaintext)}
	if diff := cmp.Diff(wantResult, result); diff != "" {
		t.Errorf("legacy restore result mismatch (-want +got):\n%s", diff)
	}
	restoredBytes, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatalf("read legacy output: %v", err)
	}
	if diff := cmp.Diff(plaintext, restoredBytes); diff != "" {
		t.Errorf("legacy database bytes mismatch (-want +got):\n%s", diff)
	}

	restoredDB, err := sql.Open("sqlite3", outputPath)
	if err != nil {
		t.Fatalf("open restored legacy database: %v", err)
	}
	defer func() { _ = restoredDB.Close() }()
	var integrity string
	if err := restoredDB.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil {
		t.Fatalf("legacy integrity_check: %v", err)
	}
	if integrity != "ok" {
		t.Fatalf("legacy integrity_check = %q, want ok", integrity)
	}
	var got struct {
		Title string
		Body  string
	}
	if err := restoredDB.QueryRow(`SELECT n.title, u.body FROM notes n JOIN updates u ON u.note_id = n.id WHERE n.id = 7`).Scan(&got.Title, &got.Body); err != nil {
		t.Fatalf("query restored legacy content: %v", err)
	}
	want := struct {
		Title string
		Body  string
	}{Title: "legacy note", Body: "legacy body"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("legacy content mismatch (-want +got):\n%s", diff)
	}
}

func TestChunkedEncryptionRoundTripProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// Property: arbitrary binary plaintext, including empty input, must
		// decrypt to exactly the same bytes; this prevents chunk framing from
		// dropping, duplicating, or corrupting data at read boundaries.
		plaintext := drawStreamPlaintext(rt)
		key := bytes.Repeat([]byte{0x3c}, 32)
		var encrypted bytes.Buffer
		if err := EncryptToWriterStream(bytes.NewReader(plaintext), &encrypted, key); err != nil {
			rt.Fatalf("EncryptToWriterStream: %v", err)
		}
		var decrypted bytes.Buffer
		if err := decryptStreamToWriter(context.Background(), bytes.NewReader(encrypted.Bytes()), key, &decrypted); err != nil {
			rt.Fatalf("decryptStreamToWriter: %v", err)
		}
		// Compare fixed-size digests rather than asking go-cmp to walk
		// multi-megabyte random byte slices; the invariant remains exact.
		wantHash := sha256.Sum256(plaintext)
		gotHash := sha256.Sum256(decrypted.Bytes())
		if diff := cmp.Diff(wantHash, gotHash); diff != "" {
			rt.Fatalf("chunked round trip hash mismatch (-want +got):\n%s", diff)
		}
	})
}
