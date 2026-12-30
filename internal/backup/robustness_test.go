package backup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/i5heu/MentisEterna/internal/media"
)

func robustnessGlob(t *testing.T, pattern string) []string {
	t.Helper()
	matches, err := filepath.Glob(pattern)
	if err != nil {
		t.Fatalf("glob %s: %v", pattern, err)
	}
	return matches
}

func TestSnapshotCancellationRemovesTempFile(t *testing.T) {
	before := robustnessGlob(t, filepath.Join(os.TempDir(), "mentis-backup-*.db"))
	d := openBackupTestDB(t)
	svc := NewService(d.DB, newFakeBackupStore(), backupTestEndpoints(), covbakTestKey(0x61))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Cancellation while acquiring the source connection must remove the
	// already-created destination temp file instead of leaking it.
	path, err := svc.snapshot(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("snapshot error = %v, want context.Canceled", err)
	}
	if path != "" {
		t.Errorf("canceled snapshot returned path %q", path)
	}
	after := robustnessGlob(t, filepath.Join(os.TempDir(), "mentis-backup-*.db"))
	if diff := cmp.Diff(before, after); diff != "" {
		t.Errorf("snapshot temp files changed (-before +after):\n%s", diff)
	}
}

func TestEncryptFileCancellationRemovesTempFile(t *testing.T) {
	sourcePath := filepath.Join(t.TempDir(), "plain.bundle")
	if err := os.WriteFile(sourcePath, bytes.Repeat([]byte("payload"), 4096), 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}
	before := robustnessGlob(t, filepath.Join(os.TempDir(), "mentis-backup-enc-*"))
	svc := NewService(nil, nil, nil, covbakTestKey(0x62))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// A canceled encryption must not leave its partially written destination
	// behind or report a usable encrypted path.
	path, err := svc.encryptFileToPathContext(ctx, sourcePath)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("encrypt error = %v, want context.Canceled", err)
	}
	if path != "" {
		t.Errorf("canceled encryption returned path %q", path)
	}
	after := robustnessGlob(t, filepath.Join(os.TempDir(), "mentis-backup-enc-*"))
	if diff := cmp.Diff(before, after); diff != "" {
		t.Errorf("encrypted temp files changed (-before +after):\n%s", diff)
	}
}

type cancelAfterPutStore struct {
	*fakeBackupStore
	cancel   context.CancelFunc
	putCalls int
}

func (s *cancelAfterPutStore) Put(ctx context.Context, ep media.EndpointConfig, key string, src io.Reader, size int64) (string, error) {
	etag, err := s.fakeBackupStore.Put(ctx, ep, key, src, size)
	s.putCalls++
	s.cancel()
	return etag, err
}

func TestRunCancellationPreservesCompletedReplica(t *testing.T) {
	before := robustnessGlob(t, filepath.Join(os.TempDir(), "mentis-backup-*"))
	d := openBackupTestDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	store := &cancelAfterPutStore{fakeBackupStore: newFakeBackupStore(), cancel: cancel}
	endpoints := backupTestEndpoints()
	svc := NewService(d.DB, store, endpoints, covbakTestKey(0x63))

	// Cancel immediately after the first durable replica. Run must stop before
	// the second upload, return the preserved key and context error, and clean
	// all snapshot/bundle/encryption spool files.
	remoteKey, err := svc.Run(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run error = %v, want context.Canceled", err)
	}
	if remoteKey == "" {
		t.Fatal("canceled partial run must return the completed replica's key")
	}
	if store.putCalls != 1 {
		t.Errorf("Put calls = %d, want 1", store.putCalls)
	}
	if _, ok := store.objects["primary/"+remoteKey]; !ok {
		t.Error("completed primary replica was not preserved")
	}
	if _, ok := store.objects["secondary/"+remoteKey]; ok {
		t.Error("secondary upload ran after cancellation")
	}
	after := robustnessGlob(t, filepath.Join(os.TempDir(), "mentis-backup-*"))
	if diff := cmp.Diff(before, after); diff != "" {
		t.Errorf("backup temp files changed (-before +after):\n%s", diff)
	}
}

type cancelAfterReader struct {
	reader    io.Reader
	cancel    context.CancelFunc
	remaining int
}

func (r *cancelAfterReader) Read(p []byte) (int, error) {
	if r.remaining <= 0 {
		r.cancel()
		return 0, context.Canceled
	}
	if len(p) > r.remaining {
		p = p[:r.remaining]
	}
	n, err := r.reader.Read(p)
	r.remaining -= n
	if r.remaining == 0 {
		r.cancel()
	}
	return n, err
}

func TestRestoreCancellationIsAtomicAndCleansTemp(t *testing.T) {
	manifest := covbakManifestJSON(t, bundleManifest{Version: bundleVersion, DBPath: bundleDBPath})
	// The cancellation threshold lies inside this large DB entry, after the
	// manifest and tar headers, so the test exercises the DB spool loop rather
	// than only rejecting an already-canceled context at function entry.
	dbPayload := bytes.Repeat([]byte("streamed-database-payload-"), 16*1024)
	data := covbakBundleBytes(t,
		covbakTarEntry{bundleManifestPath, manifest},
		covbakTarEntry{bundleDBPath, dbPayload},
	)
	ctx, cancel := context.WithCancel(context.Background())
	reader := &cancelAfterReader{reader: bytes.NewReader(data), cancel: cancel, remaining: 128 * 1024}
	outputDir := t.TempDir()
	outputPath := filepath.Join(outputDir, "restored.db")
	oldContents := []byte("existing output must survive")
	if err := os.WriteFile(outputPath, oldContents, 0o600); err != nil {
		t.Fatalf("write old output: %v", err)
	}
	before := robustnessGlob(t, filepath.Join(os.TempDir(), "mentis-restore-db-*"))

	_, err := RestorePayload(ctx, reader, outputPath, newFakeBackupStore(), backupTestEndpoints())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("RestorePayload error = %v, want context.Canceled", err)
	}
	gotContents, readErr := os.ReadFile(outputPath)
	if readErr != nil {
		t.Fatalf("read existing output: %v", readErr)
	}
	if diff := cmp.Diff(oldContents, gotContents); diff != "" {
		t.Errorf("canceled restore replaced output (-want +got):\n%s", diff)
	}
	after := robustnessGlob(t, filepath.Join(os.TempDir(), "mentis-restore-db-*"))
	if diff := cmp.Diff(before, after); diff != "" {
		t.Errorf("restore DB temp files changed (-before +after):\n%s", diff)
	}
	if leftovers := robustnessGlob(t, filepath.Join(outputDir, ".restore-tmp-*")); len(leftovers) != 0 {
		t.Errorf("atomic output temp files leaked: %v", leftovers)
	}
}

func TestRestorePayloadRejectsOversizedManifest(t *testing.T) {
	// A declared manifest larger than the fixed metadata cap must be rejected
	// from its tar header, preventing unbounded metadata reads and allocations.
	data := covbakBundleWithTruncatedEntry(t, nil, bundleManifestPath, maxBundleManifestBytes+1, nil)
	outputPath := filepath.Join(t.TempDir(), "out.db")
	_, err := RestorePayload(context.Background(), bytes.NewReader(data), outputPath, newFakeBackupStore(), backupTestEndpoints())
	if !errors.Is(err, errBundleManifestTooLarge) {
		t.Fatalf("RestorePayload error = %v, want errBundleManifestTooLarge", err)
	}
	if _, statErr := os.Stat(outputPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("oversized manifest created an output file; stat error = %v", statErr)
	}
}
