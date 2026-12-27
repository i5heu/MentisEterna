package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// covbakBundleWithTruncatedEntry builds a bundle whose final tar entry
// declares more bytes than it actually contains. The tar writer is
// deliberately never closed: the stream ends mid-entry, so readers see
// io.ErrUnexpectedEOF while reading that entry's body.
func covbakBundleWithTruncatedEntry(t *testing.T, complete []covbakTarEntry, truncName string, declared int64, actual []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString(bundleMagic)
	tw := tar.NewWriter(&buf)
	for _, e := range complete {
		hdr := &tar.Header{Name: e.name, Mode: 0o600, Size: int64(len(e.body))}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar header %s: %v", e.name, err)
		}
		if _, err := tw.Write(e.body); err != nil {
			t.Fatalf("tar body %s: %v", e.name, err)
		}
	}
	hdr := &tar.Header{Name: truncName, Mode: 0o600, Size: declared}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatalf("tar header %s: %v", truncName, err)
	}
	if _, err := tw.Write(actual); err != nil {
		t.Fatalf("tar body %s: %v", truncName, err)
	}
	// No tw.Close(): the last entry is intentionally truncated.
	return buf.Bytes()
}

func TestCovBAKRestorePayloadTruncatedEntries(t *testing.T) {
	ctx := context.Background()
	endpoints := backupTestEndpoints()
	manifest := covbakManifestJSON(t, bundleManifest{Version: bundleVersion, DBPath: bundleDBPath})

	t.Run("manifest body", func(t *testing.T) {
		data := covbakBundleWithTruncatedEntry(t, nil, bundleManifestPath, 100, []byte("short"))
		out := filepath.Join(t.TempDir(), "out.db")
		_, err := RestorePayload(ctx, bytes.NewReader(data), out, newFakeBackupStore(), endpoints)
		if err == nil || !strings.Contains(err.Error(), "read bundle manifest") {
			t.Fatalf("expected manifest read error, got %v", err)
		}
	})

	t.Run("database body", func(t *testing.T) {
		data := covbakBundleWithTruncatedEntry(t,
			[]covbakTarEntry{{bundleManifestPath, manifest}},
			bundleDBPath, 100, []byte("short"),
		)
		out := filepath.Join(t.TempDir(), "out.db")
		_, err := RestorePayload(ctx, bytes.NewReader(data), out, newFakeBackupStore(), endpoints)
		if err == nil || !strings.Contains(err.Error(), "read bundled database") {
			t.Fatalf("expected database read error, got %v", err)
		}
	})

	t.Run("media body", func(t *testing.T) {
		entry := bundleMediaEntry{FileID: 1, StorageKey: "k", CiphertextSHA256: covbakSha256Hex([]byte("full body"))}
		manifestWithMedia := covbakManifestJSON(t, bundleManifest{
			Version: bundleVersion, DBPath: bundleDBPath,
			Media: []bundleMediaEntry{entry},
		})
		data := covbakBundleWithTruncatedEntry(t,
			[]covbakTarEntry{
				{bundleManifestPath, manifestWithMedia},
				{bundleDBPath, []byte("db")},
			},
			bundleMediaPrefix+"k", 100, []byte("short"),
		)
		out := filepath.Join(t.TempDir(), "out.db")
		_, err := RestorePayload(ctx, bytes.NewReader(data), out, newFakeBackupStore(), endpoints)
		if err == nil || !strings.Contains(err.Error(), "read bundled media") {
			t.Fatalf("expected media read error, got %v", err)
		}
	})
}

func TestCovBAKWriteTarFileBodyError(t *testing.T) {
	// The 512-byte header write succeeds; the body write fails.
	boom := errors.New("boom")
	w := &covbakErrWriter{remaining: 512, err: boom}
	tw := tar.NewWriter(w)
	err := writeTarFile(tw, "x", []byte("yyyy"))
	if err == nil || !strings.Contains(err.Error(), "write tar body") {
		t.Fatalf("expected tar body write error, got %v", err)
	}
}

func TestCovBAKBuildBundleManifestScanError(t *testing.T) {
	// A NULL storage_key cannot be scanned into a string.
	snapshot := covbakDBBytes(t,
		`CREATE TABLE files (
			id                INTEGER PRIMARY KEY,
			storage_key       TEXT,
			ciphertext_sha256 TEXT,
			deleted_at        DATETIME
		)`,
		`INSERT INTO files (id, storage_key, ciphertext_sha256) VALUES (1, NULL, 'sha')`,
	)
	_, err := buildBundleManifest(snapshot)
	if err == nil || !strings.Contains(err.Error(), "scan backup media manifest") {
		t.Fatalf("expected scan error, got %v", err)
	}
}

// TestCovBAKTmpDirFailures exercises the os.CreateTemp error branches by
// pointing TMPDIR at a nonexistent directory. Each subtest creates every
// directory it needs BEFORE t.Setenv (t.TempDir itself honours TMPDIR).
func TestCovBAKTmpDirFailures(t *testing.T) {
	key := covbakTestKey(41)
	endpoints := backupTestEndpoints()

	t.Run("encryptFileToPath create temp", func(t *testing.T) {
		dir := t.TempDir()
		src := filepath.Join(dir, "plain.bin")
		if err := os.WriteFile(src, []byte("plaintext"), 0o600); err != nil {
			t.Fatalf("write source: %v", err)
		}
		t.Setenv("TMPDIR", filepath.Join(dir, "missing"))
		svc := NewService(nil, nil, nil, key)
		_, err := svc.encryptFileToPath(src)
		if err == nil || !strings.Contains(err.Error(), "create encrypted temp") {
			t.Fatalf("expected create temp error, got %v", err)
		}
	})

	t.Run("snapshot create temp", func(t *testing.T) {
		d := openBackupTestDB(t)
		dir := t.TempDir()
		t.Setenv("TMPDIR", filepath.Join(dir, "missing"))
		svc := NewService(d.DB, newFakeBackupStore(), endpoints, key)
		_, err := svc.snapshot()
		if err == nil || !strings.Contains(err.Error(), "create temp file") {
			t.Fatalf("expected create temp error, got %v", err)
		}
	})

	t.Run("openSnapshotDB create temp", func(t *testing.T) {
		dir := t.TempDir()
		snapshot := covbakDBBytes(t, `CREATE TABLE files (id INTEGER PRIMARY KEY, storage_key TEXT, ciphertext_sha256 TEXT, deleted_at DATETIME)`)
		t.Setenv("TMPDIR", filepath.Join(dir, "missing"))
		_, err := buildBundleManifest(snapshot)
		if err == nil || !strings.Contains(err.Error(), "create snapshot temp db") {
			t.Fatalf("expected create temp error, got %v", err)
		}
	})

	t.Run("fetchMediaToTempFile create temp", func(t *testing.T) {
		dir := t.TempDir()
		store := newFakeBackupStore()
		store.objects["primary/k"] = []byte("body")
		t.Setenv("TMPDIR", filepath.Join(dir, "missing"))
		svc := NewService(nil, store, endpoints, key)
		_, _, err := svc.fetchMediaToTempFile(context.Background(), "k", covbakSha256Hex([]byte("body")))
		if err == nil || !strings.Contains(err.Error(), "create media temp") {
			t.Fatalf("expected create temp error, got %v", err)
		}
	})

	t.Run("RestorePayload media spool create temp", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "out.db")
		body := []byte("media body")
		entry := bundleMediaEntry{FileID: 1, StorageKey: "k", CiphertextSHA256: covbakSha256Hex(body)}
		data := covbakBundleBytes(t,
			covbakTarEntry{bundleManifestPath, covbakManifestJSON(t, bundleManifest{
				Version: bundleVersion, DBPath: bundleDBPath,
				Media: []bundleMediaEntry{entry},
			})},
			covbakTarEntry{bundleDBPath, []byte("db")},
			covbakTarEntry{bundleMediaPrefix + "k", body},
		)
		t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
		_, err := RestorePayload(context.Background(), bytes.NewReader(data), out, newFakeBackupStore(), endpoints)
		if err == nil || !strings.Contains(err.Error(), "create media temp") {
			t.Fatalf("expected create temp error, got %v", err)
		}
	})
}

func TestCovBAKNormalizeReplicaStateBeginError(t *testing.T) {
	// A garbage file makes db.Begin() fail inside normalizeReplicaState.
	dir := t.TempDir()
	path := filepath.Join(dir, "garbage.db")
	if err := os.WriteFile(path, []byte("this is not a sqlite database at all"), 0o600); err != nil {
		t.Fatalf("write garbage: %v", err)
	}
	entries := []bundleMediaEntry{{FileID: 1, StorageKey: "k", CiphertextSHA256: "sha"}}
	etags := map[string]map[string]string{"k": {"primary": "e", "secondary": "e"}}
	sizes := map[string]int64{"k": 1}
	err := normalizeReplicaState(path, entries, backupTestEndpoints(), etags, sizes)
	if err == nil || !strings.Contains(err.Error(), "begin replica sync transaction") {
		t.Fatalf("expected begin error, got %v", err)
	}
}

// Keep io imported if the helper set changes.
var _ = io.EOF
