package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/media"
)

// --- shared helpers (covbak-prefixed to avoid collisions) ---

// covbakTarEntry is one file inside a hand-built bundle stream.
type covbakTarEntry struct {
	name string
	body []byte
}

// covbakBundleBytes builds a bundle stream: magic prefix followed by a tar
// archive with the given entries in order.
func covbakBundleBytes(t *testing.T, entries ...covbakTarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString(bundleMagic)
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		hdr := &tar.Header{Name: e.name, Mode: 0o600, Size: int64(len(e.body))}
		if strings.HasSuffix(e.name, "/") {
			// Tar directory entries carry no body.
			hdr.Typeflag = tar.TypeDir
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar header %s: %v", e.name, err)
		}
		if hdr.Size > 0 {
			if _, err := tw.Write(e.body); err != nil {
				t.Fatalf("tar body %s: %v", e.name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	return buf.Bytes()
}

func covbakManifestJSON(t *testing.T, m bundleManifest) []byte {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	return b
}

func covbakSha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// covbakDBPath creates a plain SQLite database with the given statements and
// returns its path.
func covbakDBPath(t *testing.T, stmts ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "payload.db")
	raw, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("open payload db: %v", err)
	}
	defer func() { _ = raw.Close() }()
	for _, stmt := range stmts {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatalf("payload statement: %v\n%s", err, stmt)
		}
	}
	return path
}

// covbakDBBytes is covbakDBPath plus reading the file back.
func covbakDBBytes(t *testing.T, stmts ...string) []byte {
	t.Helper()
	path := covbakDBPath(t, stmts...)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read payload db: %v", err)
	}
	return data
}

// covbakFailStore wraps the package's fake store with per-endpoint failure
// injection and custom Get readers.
type covbakFailStore struct {
	*fakeBackupStore
	putErr         map[string]error
	getErr         map[string]error
	deleteErr      map[string]error
	listErr        map[string]error
	listObjectsErr map[string]error
	getReader      map[string]io.ReadCloser
}

func newCovBAKFailStore() *covbakFailStore {
	return &covbakFailStore{fakeBackupStore: newFakeBackupStore()}
}

func (s *covbakFailStore) Put(ctx context.Context, ep media.EndpointConfig, key string, src io.Reader, size int64) (string, error) {
	if err := s.putErr[ep.ID]; err != nil {
		return "", err
	}
	return s.fakeBackupStore.Put(ctx, ep, key, src, size)
}

func (s *covbakFailStore) Get(ctx context.Context, ep media.EndpointConfig, key string) (io.ReadCloser, error) {
	if err := s.getErr[ep.ID]; err != nil {
		return nil, err
	}
	if r := s.getReader[ep.ID]; r != nil {
		return r, nil
	}
	return s.fakeBackupStore.Get(ctx, ep, key)
}

func (s *covbakFailStore) Delete(ctx context.Context, ep media.EndpointConfig, key string) error {
	if err := s.deleteErr[ep.ID]; err != nil {
		return err
	}
	return s.fakeBackupStore.Delete(ctx, ep, key)
}

func (s *covbakFailStore) List(ctx context.Context, ep media.EndpointConfig, prefix string) ([]string, error) {
	if err := s.listErr[ep.ID]; err != nil {
		return nil, err
	}
	return s.fakeBackupStore.List(ctx, ep, prefix)
}

func (s *covbakFailStore) ListObjects(ctx context.Context, ep media.EndpointConfig, prefix string) ([]media.S3ObjectInfo, error) {
	if err := s.listObjectsErr[ep.ID]; err != nil {
		return nil, err
	}
	return s.fakeBackupStore.ListObjects(ctx, ep, prefix)
}

// covbakErrReadCloser is a Get response body that fails on read and/or close.
type covbakErrReadCloser struct {
	data     []byte
	readErr  error
	closeErr error
}

func (r *covbakErrReadCloser) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		if r.readErr != nil {
			return 0, r.readErr
		}
		return 0, io.EOF
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

func (r *covbakErrReadCloser) Close() error { return r.closeErr }

// --- RestorePayload error paths ---

func TestCovBAKRestorePayloadErrors(t *testing.T) {
	ctx := context.Background()
	endpoints := backupTestEndpoints()
	goodDB := covbakDBBytes(t, covbakFileS3Schema)
	manifestV1 := func(media ...bundleMediaEntry) []byte {
		return covbakManifestJSON(t, bundleManifest{Version: bundleVersion, DBPath: bundleDBPath, Media: media})
	}

	t.Run("legacy output write failure", func(t *testing.T) {
		// Payload longer than the magic but not matching it -> legacy path,
		// and the output directory does not exist.
		payload := goodDB
		out := filepath.Join(t.TempDir(), "no-such-dir", "out.db")
		_, err := RestorePayload(ctx, bytes.NewReader(payload), out, newFakeBackupStore(), endpoints)
		if err == nil {
			t.Fatal("expected write error for legacy restore into missing directory")
		}
	})

	t.Run("corrupt tar after magic", func(t *testing.T) {
		data := append([]byte(bundleMagic), []byte("this is not a tar archive at all")...)
		out := filepath.Join(t.TempDir(), "out.db")
		_, err := RestorePayload(ctx, bytes.NewReader(data), out, newFakeBackupStore(), endpoints)
		if err == nil {
			t.Fatal("expected tar read error")
		}
		if !strings.Contains(err.Error(), "read bundle entry") {
			t.Errorf("unexpected error: %v", err)
		}
	})

	t.Run("manifest invalid json", func(t *testing.T) {
		data := covbakBundleBytes(t, covbakTarEntry{bundleManifestPath, []byte("not json")})
		out := filepath.Join(t.TempDir(), "out.db")
		_, err := RestorePayload(ctx, bytes.NewReader(data), out, newFakeBackupStore(), endpoints)
		if err == nil || !strings.Contains(err.Error(), "parse bundle manifest") {
			t.Fatalf("expected manifest parse error, got %v", err)
		}
	})

	t.Run("manifest unsupported version", func(t *testing.T) {
		data := covbakBundleBytes(t,
			covbakTarEntry{bundleManifestPath, covbakManifestJSON(t, bundleManifest{Version: 99})},
		)
		out := filepath.Join(t.TempDir(), "out.db")
		_, err := RestorePayload(ctx, bytes.NewReader(data), out, newFakeBackupStore(), endpoints)
		if err == nil || !strings.Contains(err.Error(), "unsupported bundle version") {
			t.Fatalf("expected version error, got %v", err)
		}
	})

	t.Run("media entry before manifest", func(t *testing.T) {
		data := covbakBundleBytes(t,
			covbakTarEntry{bundleMediaPrefix + "k", []byte("body")},
			covbakTarEntry{bundleManifestPath, manifestV1()},
		)
		out := filepath.Join(t.TempDir(), "out.db")
		_, err := RestorePayload(ctx, bytes.NewReader(data), out, newFakeBackupStore(), endpoints)
		if err == nil || !strings.Contains(err.Error(), "before manifest") {
			t.Fatalf("expected before-manifest error, got %v", err)
		}
	})

	t.Run("media entry not declared in manifest", func(t *testing.T) {
		data := covbakBundleBytes(t,
			covbakTarEntry{bundleManifestPath, manifestV1()},
			covbakTarEntry{bundleMediaPrefix + "k", []byte("body")},
		)
		out := filepath.Join(t.TempDir(), "out.db")
		_, err := RestorePayload(ctx, bytes.NewReader(data), out, newFakeBackupStore(), endpoints)
		if err == nil || !strings.Contains(err.Error(), "not declared in manifest") {
			t.Fatalf("expected not-declared error, got %v", err)
		}
	})

	t.Run("bundled media hash mismatch", func(t *testing.T) {
		entry := bundleMediaEntry{FileID: 1, StorageKey: "k", CiphertextSHA256: covbakSha256Hex([]byte("expected"))}
		data := covbakBundleBytes(t,
			covbakTarEntry{bundleManifestPath, manifestV1(entry)},
			covbakTarEntry{bundleMediaPrefix + "k", []byte("actual")},
		)
		out := filepath.Join(t.TempDir(), "out.db")
		_, err := RestorePayload(ctx, bytes.NewReader(data), out, newFakeBackupStore(), endpoints)
		if err == nil || !strings.Contains(err.Error(), "hash mismatch") {
			t.Fatalf("expected hash mismatch error, got %v", err)
		}
	})

	t.Run("media upload failure", func(t *testing.T) {
		body := []byte("media body")
		entry := bundleMediaEntry{FileID: 1, StorageKey: "k", CiphertextSHA256: covbakSha256Hex(body)}
		data := covbakBundleBytes(t,
			covbakTarEntry{bundleManifestPath, manifestV1(entry)},
			covbakTarEntry{bundleDBPath, goodDB},
			covbakTarEntry{bundleMediaPrefix + "k", body},
		)
		store := newCovBAKFailStore()
		store.putErr = map[string]error{"primary": errors.New("put boom")}
		out := filepath.Join(t.TempDir(), "out.db")
		_, err := RestorePayload(ctx, bytes.NewReader(data), out, store, endpoints)
		if err == nil || !strings.Contains(err.Error(), "restore media") {
			t.Fatalf("expected media upload error, got %v", err)
		}
	})

	t.Run("missing manifest", func(t *testing.T) {
		data := covbakBundleBytes(t, covbakTarEntry{bundleDBPath, goodDB})
		out := filepath.Join(t.TempDir(), "out.db")
		_, err := RestorePayload(ctx, bytes.NewReader(data), out, newFakeBackupStore(), endpoints)
		if err == nil || !strings.Contains(err.Error(), "missing manifest") {
			t.Fatalf("expected missing-manifest error, got %v", err)
		}
	})

	t.Run("missing database payload", func(t *testing.T) {
		data := covbakBundleBytes(t, covbakTarEntry{bundleManifestPath, manifestV1()})
		out := filepath.Join(t.TempDir(), "out.db")
		_, err := RestorePayload(ctx, bytes.NewReader(data), out, newFakeBackupStore(), endpoints)
		if err == nil || !strings.Contains(err.Error(), "missing database payload") {
			t.Fatalf("expected missing-database error, got %v", err)
		}
	})

	t.Run("missing media payload", func(t *testing.T) {
		entry := bundleMediaEntry{FileID: 1, StorageKey: "k", CiphertextSHA256: covbakSha256Hex([]byte("body"))}
		data := covbakBundleBytes(t,
			covbakTarEntry{bundleManifestPath, manifestV1(entry)},
			covbakTarEntry{bundleDBPath, goodDB},
		)
		out := filepath.Join(t.TempDir(), "out.db")
		_, err := RestorePayload(ctx, bytes.NewReader(data), out, newFakeBackupStore(), endpoints)
		if err == nil || !strings.Contains(err.Error(), "missing media payload") {
			t.Fatalf("expected missing-media error, got %v", err)
		}
	})

	t.Run("output write failure after successful uploads", func(t *testing.T) {
		body := []byte("media body")
		entry := bundleMediaEntry{FileID: 1, StorageKey: "k", CiphertextSHA256: covbakSha256Hex(body)}
		data := covbakBundleBytes(t,
			covbakTarEntry{bundleManifestPath, manifestV1(entry)},
			covbakTarEntry{bundleDBPath, goodDB},
			covbakTarEntry{bundleMediaPrefix + "k", body},
		)
		store := newFakeBackupStore()
		out := filepath.Join(t.TempDir(), "no-such-dir", "out.db")
		_, err := RestorePayload(ctx, bytes.NewReader(data), out, store, endpoints)
		if err == nil {
			t.Fatal("expected output write error")
		}
		// The media uploads happened before the database write failed.
		if len(store.objects) == 0 {
			t.Error("expected media uploads to have happened before the output failure")
		}
	})

	t.Run("replica state sync failure", func(t *testing.T) {
		// The bundled database has no file_s3 table, so normalizing the
		// replica state after the restore fails.
		dbBytes := covbakDBBytes(t,
			`CREATE TABLE files (id INTEGER PRIMARY KEY, deleted_at DATETIME)`,
		)
		body := []byte("media body")
		entry := bundleMediaEntry{FileID: 1, StorageKey: "k", CiphertextSHA256: covbakSha256Hex(body)}
		data := covbakBundleBytes(t,
			covbakTarEntry{bundleManifestPath, manifestV1(entry)},
			covbakTarEntry{bundleDBPath, dbBytes},
			covbakTarEntry{bundleMediaPrefix + "k", body},
		)
		out := filepath.Join(t.TempDir(), "out.db")
		_, err := RestorePayload(ctx, bytes.NewReader(data), out, newFakeBackupStore(), endpoints)
		if err == nil || !strings.Contains(err.Error(), "replica") {
			t.Fatalf("expected replica sync error, got %v", err)
		}
	})
}

func TestCovBAKRestorePayloadIgnoresUnknownEntries(t *testing.T) {
	ctx := context.Background()
	endpoints := backupTestEndpoints()
	dbBytes := covbakDBBytes(t, `CREATE TABLE notes (id INTEGER PRIMARY KEY, title TEXT NOT NULL)`)
	data := covbakBundleBytes(t,
		covbakTarEntry{bundleManifestPath, covbakManifestJSON(t, bundleManifest{Version: bundleVersion, DBPath: bundleDBPath})},
		covbakTarEntry{bundleDBPath, dbBytes},
		covbakTarEntry{"random.txt", []byte("ignored")},
		covbakTarEntry{bundleMediaPrefix, []byte("exact prefix is ignored too")},
	)
	out := filepath.Join(t.TempDir(), "out.db")
	result, err := RestorePayload(ctx, bytes.NewReader(data), out, newFakeBackupStore(), endpoints)
	if err != nil {
		t.Fatalf("RestorePayload: %v", err)
	}
	if result.Format != "bundle-v1" {
		t.Errorf("format = %q, want bundle-v1", result.Format)
	}
	if result.DBBytes != len(dbBytes) {
		t.Errorf("DBBytes = %d, want %d", result.DBBytes, len(dbBytes))
	}
	if result.MediaFiles != 0 || result.MediaCopies != 0 {
		t.Errorf("expected no media, got %+v", result)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	if !bytes.Equal(got, dbBytes) {
		t.Error("restored database bytes mismatch")
	}
}

// --- writeFileAtomic ---

func TestCovBAKWriteFileAtomic(t *testing.T) {
	t.Run("success sets restrictive permissions", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "out.db")
		n, err := writeFileAtomic(out, strings.NewReader("hello"))
		if err != nil {
			t.Fatalf("writeFileAtomic: %v", err)
		}
		if n != 5 {
			t.Errorf("n = %d, want 5", n)
		}
		got, err := os.ReadFile(out)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if string(got) != "hello" {
			t.Errorf("contents = %q, want hello", got)
		}
		st, err := os.Stat(out)
		if err != nil {
			t.Fatalf("stat: %v", err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Errorf("mode = %o, want 600", st.Mode().Perm())
		}
	})

	t.Run("source read error cleans up temp file", func(t *testing.T) {
		dir := t.TempDir()
		out := filepath.Join(dir, "out.db")
		boom := errors.New("boom")
		src := &covbakErrReader{data: []byte("ab"), err: boom}
		if _, err := writeFileAtomic(out, src); err == nil {
			t.Fatal("expected copy error")
		}
		matches, err := filepath.Glob(filepath.Join(dir, ".restore-tmp-*"))
		if err != nil {
			t.Fatalf("glob: %v", err)
		}
		if len(matches) != 0 {
			t.Errorf("temp files leaked: %v", matches)
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) {
			t.Error("output file should not exist after failed write")
		}
	})

	t.Run("create temp failure in missing directory", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "no-such-dir", "out.db")
		if _, err := writeFileAtomic(out, strings.NewReader("x")); err == nil {
			t.Fatal("expected create temp error")
		}
	})

	t.Run("rename failure when target is a directory", func(t *testing.T) {
		// Renaming a file onto an existing directory fails on Linux.
		target := t.TempDir()
		if _, err := writeFileAtomic(target, strings.NewReader("x")); err == nil {
			t.Fatal("expected rename error")
		}
	})
}

func TestCovBAKFileSizeHelpers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.bin")
	if err := os.WriteFile(path, []byte("12345"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if got := fileSize(path); got != 5 {
		t.Errorf("fileSize = %d, want 5", got)
	}
	if got := fileSizeOr(path); got != 5 {
		t.Errorf("fileSizeOr = %d, want 5", got)
	}
	// Unstatable paths report 0 rather than an error.
	missing := filepath.Join(dir, "missing.bin")
	if got := fileSize(missing); got != 0 {
		t.Errorf("fileSize(missing) = %d, want 0", got)
	}
	if got := fileSizeOr(missing); got != 0 {
		t.Errorf("fileSizeOr(missing) = %d, want 0", got)
	}
}

func TestCovBAKManifestMediaHash(t *testing.T) {
	m := bundleManifest{Media: []bundleMediaEntry{
		{FileID: 1, StorageKey: "a", CiphertextSHA256: "sha-a"},
		{FileID: 2, StorageKey: "b", CiphertextSHA256: "sha-b"},
	}}
	if sha, ok := manifestMediaHash(m, "b"); !ok || sha != "sha-b" {
		t.Errorf("manifestMediaHash(b) = %q, %v; want sha-b, true", sha, ok)
	}
	if sha, ok := manifestMediaHash(m, "zzz"); ok || sha != "" {
		t.Errorf("manifestMediaHash(zzz) = %q, %v; want \"\", false", sha, ok)
	}
}

func TestCovBAKWriteTarFileError(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	// Writing to a closed tar writer fails at the header.
	if err := writeTarFile(tw, "x", []byte("y")); err == nil {
		t.Fatal("expected error writing to closed tar writer")
	}
}

// --- buildBundleManifest / buildBundleToPath ---

func TestCovBAKBuildBundleManifestQueryError(t *testing.T) {
	// A valid SQLite database without a files table.
	snapshotPath := covbakDBPath(t, `CREATE TABLE other (id INTEGER)`)
	if _, err := buildBundleManifest(context.Background(), snapshotPath); err == nil {
		t.Fatal("expected query error for snapshot without files table")
	} else if !strings.Contains(err.Error(), "manifest") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestCovBAKBuildBundleManifestExcludesDeleted(t *testing.T) {
	snapshotPath := covbakDBPath(t,
		`CREATE TABLE files (
			id                INTEGER PRIMARY KEY,
			storage_key       TEXT NOT NULL,
			ciphertext_sha256 TEXT NOT NULL,
			deleted_at        DATETIME
		)`,
		`INSERT INTO files (id, storage_key, ciphertext_sha256) VALUES (1, 'active', 'sha1')`,
		`INSERT INTO files (id, storage_key, ciphertext_sha256, deleted_at) VALUES (2, 'deleted', 'sha2', '2026-01-01T00:00:00Z')`,
	)
	manifest, err := buildBundleManifest(context.Background(), snapshotPath)
	if err != nil {
		t.Fatalf("buildBundleManifest: %v", err)
	}
	if manifest.Version != bundleVersion {
		t.Errorf("version = %d, want %d", manifest.Version, bundleVersion)
	}
	if manifest.DBPath != bundleDBPath {
		t.Errorf("db path = %q, want %q", manifest.DBPath, bundleDBPath)
	}
	if len(manifest.Media) != 1 || manifest.Media[0].StorageKey != "active" {
		t.Errorf("media = %+v, want only the active file", manifest.Media)
	}
}

// covbakSnapshotWithFile returns the path of a real database snapshot (via the
// online backup API) containing one active files row with the given storage
// key and ciphertext hash.
func covbakSnapshotWithFile(t *testing.T, storageKey, sha string) string {
	t.Helper()
	d := openBackupTestDB(t)
	if _, err := d.Exec(`INSERT INTO files (storage_key, filename, mime_type, size_bytes, ciphertext_sha256, aes_key, aes_nonce)
		VALUES (?, 'f.txt', 'text/plain', 5, ?, X'00', X'00')`, storageKey, sha); err != nil {
		t.Fatalf("insert file: %v", err)
	}
	svc := NewService(d.DB, newFakeBackupStore(), backupTestEndpoints(), covbakTestKey(21))
	snapshotPath, err := svc.snapshot(context.Background())
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	t.Cleanup(func() { removeDatabaseTemp(snapshotPath) })
	return snapshotPath
}

func TestCovBAKBuildBundleToPathErrors(t *testing.T) {
	ctx := context.Background()
	endpoints := backupTestEndpoints()
	key := covbakTestKey(22)

	t.Run("garbage snapshot", func(t *testing.T) {
		snapshotPath := filepath.Join(t.TempDir(), "garbage.db")
		if err := os.WriteFile(snapshotPath, []byte("not a sqlite database"), 0o600); err != nil {
			t.Fatalf("write garbage snapshot: %v", err)
		}
		svc := NewService(nil, newFakeBackupStore(), endpoints, key)
		if _, _, err := svc.buildBundleToPath(ctx, snapshotPath); err == nil {
			t.Fatal("expected manifest error for garbage snapshot")
		}
	})

	t.Run("media missing on all endpoints", func(t *testing.T) {
		snapshot := covbakSnapshotWithFile(t, "key-missing", covbakSha256Hex([]byte("body")))
		svc := NewService(nil, newFakeBackupStore(), endpoints, key)
		_, _, err := svc.buildBundleToPath(ctx, snapshot)
		if err == nil || !strings.Contains(err.Error(), "key-missing") {
			t.Fatalf("expected missing media error, got %v", err)
		}
	})

	t.Run("media hash mismatch on all endpoints", func(t *testing.T) {
		snapshot := covbakSnapshotWithFile(t, "key-bad", covbakSha256Hex([]byte("expected")))
		store := newFakeBackupStore()
		for _, ep := range endpoints {
			store.objects[ep.ID+"/key-bad"] = []byte("actual bytes differ")
		}
		svc := NewService(nil, store, endpoints, key)
		_, _, err := svc.buildBundleToPath(ctx, snapshot)
		if err == nil || !strings.Contains(err.Error(), "hash mismatch") {
			t.Fatalf("expected hash mismatch error, got %v", err)
		}
	})
}

func TestCovBAKBuildBundleToPathSuccess(t *testing.T) {
	ctx := context.Background()
	endpoints := backupTestEndpoints()
	key := covbakTestKey(23)
	mediaBody := []byte("media ciphertext bytes")
	snapshotPath := covbakSnapshotWithFile(t, "key-ok", covbakSha256Hex(mediaBody))

	store := newFakeBackupStore()
	for _, ep := range endpoints {
		store.objects[ep.ID+"/key-ok"] = mediaBody
	}
	svc := NewService(nil, store, endpoints, key)
	bundlePath, mediaCount, err := svc.buildBundleToPath(ctx, snapshotPath)
	if err != nil {
		t.Fatalf("buildBundleToPath: %v", err)
	}
	defer func() { _ = os.Remove(bundlePath) }()
	if mediaCount != 1 {
		t.Errorf("mediaCount = %d, want 1", mediaCount)
	}

	// Read the bundle back: magic, manifest, database, media entry.
	raw, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatalf("read bundle: %v", err)
	}
	if !bytes.HasPrefix(raw, []byte(bundleMagic)) {
		t.Fatal("bundle does not start with the magic prefix")
	}
	tr := tar.NewReader(bytes.NewReader(raw[len(bundleMagic):]))
	entries := map[string][]byte{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar next: %v", err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("tar read %s: %v", hdr.Name, err)
		}
		entries[hdr.Name] = body
	}
	for _, name := range []string{bundleManifestPath, bundleDBPath, bundleMediaPrefix + "key-ok"} {
		if _, ok := entries[name]; !ok {
			t.Errorf("bundle missing entry %q (has %v)", name, keysOf(entries))
		}
	}
	if !bytes.Equal(entries[bundleMediaPrefix+"key-ok"], mediaBody) {
		t.Error("bundled media content mismatch")
	}
	expectedSnapshot, err := os.ReadFile(snapshotPath)
	if err != nil {
		t.Fatalf("read source snapshot: %v", err)
	}
	if !bytes.Equal(entries[bundleDBPath], expectedSnapshot) {
		t.Error("bundled database does not match the snapshot")
	}
	var manifest bundleManifest
	if err := json.Unmarshal(entries[bundleManifestPath], &manifest); err != nil {
		t.Fatalf("parse bundled manifest: %v", err)
	}
	if len(manifest.Media) != 1 || manifest.Media[0].StorageKey != "key-ok" {
		t.Errorf("bundled manifest media = %+v", manifest.Media)
	}
}

func keysOf(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// --- fetchMediaToTempFile ---

func TestCovBAKFetchMediaToTempFile(t *testing.T) {
	ctx := context.Background()
	endpoints := backupTestEndpoints()
	key := covbakTestKey(24)
	body := []byte("media body")
	sha := covbakSha256Hex(body)

	t.Run("success on first endpoint", func(t *testing.T) {
		store := newFakeBackupStore()
		store.objects["primary/k"] = body
		svc := NewService(nil, store, endpoints, key)
		path, size, err := svc.fetchMediaToTempFile(ctx, "k", sha)
		if err != nil {
			t.Fatalf("fetchMediaToTempFile: %v", err)
		}
		defer func() { _ = os.Remove(path) }()
		if size != int64(len(body)) {
			t.Errorf("size = %d, want %d", size, len(body))
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if !bytes.Equal(got, body) {
			t.Error("fetched content mismatch")
		}
	})

	t.Run("failover to second endpoint", func(t *testing.T) {
		store := newCovBAKFailStore()
		store.getErr = map[string]error{"primary": errors.New("primary down")}
		store.objects["secondary/k"] = body
		svc := NewService(nil, store, endpoints, key)
		path, _, err := svc.fetchMediaToTempFile(ctx, "k", sha)
		if err != nil {
			t.Fatalf("expected failover success, got %v", err)
		}
		_ = os.Remove(path)
	})

	t.Run("hash mismatch on first endpoint then success", func(t *testing.T) {
		store := newFakeBackupStore()
		store.objects["primary/k"] = []byte("wrong bytes")
		store.objects["secondary/k"] = body
		svc := NewService(nil, store, endpoints, key)
		path, _, err := svc.fetchMediaToTempFile(ctx, "k", sha)
		if err != nil {
			t.Fatalf("expected success on second endpoint, got %v", err)
		}
		_ = os.Remove(path)
	})

	t.Run("read error mid-stream", func(t *testing.T) {
		store := newCovBAKFailStore()
		store.getReader = map[string]io.ReadCloser{
			"primary": &covbakErrReadCloser{data: []byte("ab"), readErr: errors.New("read boom")},
		}
		svc := NewService(nil, store, endpoints, key)
		_, _, err := svc.fetchMediaToTempFile(ctx, "k", sha)
		if err == nil {
			t.Fatal("expected error when all endpoints fail")
		}
		if !strings.Contains(err.Error(), "fetch media") {
			t.Errorf("unexpected error: %v", err)
		}
	})

	t.Run("close error", func(t *testing.T) {
		store := newCovBAKFailStore()
		store.getReader = map[string]io.ReadCloser{
			"primary":   &covbakErrReadCloser{data: body, closeErr: errors.New("close boom")},
			"secondary": &covbakErrReadCloser{data: body, closeErr: errors.New("close boom")},
		}
		svc := NewService(nil, store, endpoints, key)
		if _, _, err := svc.fetchMediaToTempFile(ctx, "k", sha); err == nil {
			t.Fatal("expected close error to fail the fetch")
		}
	})

	t.Run("hash mismatch everywhere", func(t *testing.T) {
		store := newFakeBackupStore()
		for _, ep := range endpoints {
			store.objects[ep.ID+"/k"] = []byte("wrong")
		}
		svc := NewService(nil, store, endpoints, key)
		_, _, err := svc.fetchMediaToTempFile(ctx, "k", sha)
		if err == nil || !strings.Contains(err.Error(), "hash mismatch") {
			t.Fatalf("expected hash mismatch error, got %v", err)
		}
	})

	t.Run("no endpoints configured", func(t *testing.T) {
		svc := NewService(nil, newFakeBackupStore(), nil, key)
		_, _, err := svc.fetchMediaToTempFile(ctx, "k", sha)
		if err == nil || !strings.Contains(err.Error(), "not found on any endpoint") {
			t.Fatalf("expected not-found error, got %v", err)
		}
	})
}

// --- normalizeReplicaState ---

const covbakFileS3Schema = `
	CREATE TABLE files (
		id         INTEGER PRIMARY KEY,
		deleted_at DATETIME
	);
	CREATE TABLE file_s3 (
		file_id           INTEGER NOT NULL,
		endpoint_id       TEXT    NOT NULL,
		state             TEXT    NOT NULL,
		remote_key        TEXT    NOT NULL,
		etag              TEXT,
		ciphertext_size   INTEGER,
		retry_count       INTEGER NOT NULL DEFAULT 0,
		last_attempt_at   DATETIME,
		last_success_at   DATETIME,
		next_retry_at     DATETIME,
		updated_at        DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
		PRIMARY KEY (file_id, endpoint_id)
	);
`

func TestCovBAKNormalizeReplicaState(t *testing.T) {
	endpoints := backupTestEndpoints()
	entries := []bundleMediaEntry{{FileID: 1, StorageKey: "k", CiphertextSHA256: "sha"}}
	etags := map[string]map[string]string{"k": {"primary": "etag-p", "secondary": "etag-s"}}
	sizes := map[string]int64{"k": 123}

	t.Run("no media entries is a no-op", func(t *testing.T) {
		// Even a nonexistent database path is fine: the function returns
		// before touching it.
		if err := normalizeReplicaState(filepath.Join(t.TempDir(), "missing.db"), nil, endpoints, nil, nil); err != nil {
			t.Fatalf("expected nil, got %v", err)
		}
	})

	t.Run("missing file_s3 table", func(t *testing.T) {
		path := covbakDBPath(t, `CREATE TABLE files (id INTEGER PRIMARY KEY, deleted_at DATETIME)`)
		err := normalizeReplicaState(path, entries, endpoints, etags, sizes)
		if err == nil || !strings.Contains(err.Error(), "replica") {
			t.Fatalf("expected clear-rows error, got %v", err)
		}
	})

	t.Run("file_s3 with wrong schema fails prepare", func(t *testing.T) {
		path := covbakDBPath(t,
			`CREATE TABLE files (id INTEGER PRIMARY KEY, deleted_at DATETIME)`,
			`CREATE TABLE file_s3 (file_id INTEGER)`,
		)
		err := normalizeReplicaState(path, entries, endpoints, etags, sizes)
		if err == nil || !strings.Contains(err.Error(), "prepare") {
			t.Fatalf("expected prepare error, got %v", err)
		}
	})

	t.Run("unique conflict fails insert", func(t *testing.T) {
		// The pre-existing row belongs to a soft-deleted file, so the clear
		// step does not remove it and the insert collides with it.
		path := covbakDBPath(t,
			covbakFileS3Schema,
			`INSERT INTO files (id, deleted_at) VALUES (1, '2026-01-01T00:00:00Z')`,
			`INSERT INTO file_s3 (file_id, endpoint_id, state, remote_key) VALUES (1, 'primary', 'uploaded', 'k')`,
		)
		err := normalizeReplicaState(path, entries, endpoints[:1], etags, sizes)
		if err == nil || !strings.Contains(err.Error(), "insert restored replica row") {
			t.Fatalf("expected insert error, got %v", err)
		}
	})

	t.Run("success replaces stale rows", func(t *testing.T) {
		path := covbakDBPath(t,
			covbakFileS3Schema,
			`INSERT INTO files (id) VALUES (1)`,
			// Stale row for the active file on a decommissioned endpoint.
			`INSERT INTO file_s3 (file_id, endpoint_id, state, remote_key) VALUES (1, 'old', 'pending', 'k')`,
		)
		if err := normalizeReplicaState(path, entries, endpoints, etags, sizes); err != nil {
			t.Fatalf("normalizeReplicaState: %v", err)
		}
		raw, err := sql.Open("sqlite3", path)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		defer func() { _ = raw.Close() }()

		var count int
		if err := raw.QueryRow(`SELECT COUNT(*) FROM file_s3`).Scan(&count); err != nil {
			t.Fatalf("count: %v", err)
		}
		if count != len(endpoints) {
			t.Errorf("file_s3 rows = %d, want %d (stale row replaced)", count, len(endpoints))
		}
		for _, ep := range endpoints {
			var state, remoteKey, etag string
			var size int64
			err := raw.QueryRow(`SELECT state, remote_key, etag, ciphertext_size FROM file_s3 WHERE file_id = 1 AND endpoint_id = ?`, ep.ID).
				Scan(&state, &remoteKey, &etag, &size)
			if err != nil {
				t.Fatalf("query %s: %v", ep.ID, err)
			}
			if state != string(media.ReplicaStateUploaded) {
				t.Errorf("%s: state = %q, want uploaded", ep.ID, state)
			}
			if remoteKey != "k" {
				t.Errorf("%s: remote_key = %q, want k", ep.ID, remoteKey)
			}
			if etag != etags["k"][ep.ID] {
				t.Errorf("%s: etag = %q, want %q", ep.ID, etag, etags["k"][ep.ID])
			}
			if size != 123 {
				t.Errorf("%s: size = %d, want 123", ep.ID, size)
			}
		}
	})
}

// Ensure fmt stays imported if helpers change.
var _ = fmt.Sprintf
