package media

// Coverage tests for service.go: job tasks (repair/delete/sweep/cleanup),
// replica repair and deletion, enqueue helpers, ref lifecycle edge cases,
// and the ReadFile/CanReadFile fallback paths.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/internal/jobs"
)

// covmediaNewServiceWithStore builds a Service around a custom ReplicaStore.
func covmediaNewServiceWithStore(t *testing.T, store ReplicaStore) *Service {
	t.Helper()
	d := openTestMediaDB(t)
	cacheDir := filepath.Join(t.TempDir(), "media-cache")
	return &Service{
		DB:     d,
		Cache:  Cache{Root: cacheDir},
		Config: testMediaConfig(cacheDir),
		Store:  store,
	}
}

// covmediaStoreWrapper adds failure injection to the shared fake store.
type covmediaStoreWrapper struct {
	*fakeReplicaStore
	failDelete map[string]bool
	failList   map[string]bool
	errGetBody map[string]bool // Get returns a body that fails mid-read
}

func newCovmediaStoreWrapper() *covmediaStoreWrapper {
	return &covmediaStoreWrapper{
		fakeReplicaStore: newFakeReplicaStore(),
		failDelete:       map[string]bool{},
		failList:         map[string]bool{},
		errGetBody:       map[string]bool{},
	}
}

func (w *covmediaStoreWrapper) Delete(ctx context.Context, ep EndpointConfig, key string) error {
	if w.failDelete[ep.ID] {
		return fmt.Errorf("simulated delete failure for %s", ep.ID)
	}
	return w.fakeReplicaStore.Delete(ctx, ep, key)
}

func (w *covmediaStoreWrapper) List(ctx context.Context, ep EndpointConfig, prefix string) ([]string, error) {
	if w.failList[ep.ID] {
		return nil, fmt.Errorf("simulated list failure for %s", ep.ID)
	}
	return w.fakeReplicaStore.List(ctx, ep, prefix)
}

func (w *covmediaStoreWrapper) Get(ctx context.Context, ep EndpointConfig, key string) (io.ReadCloser, error) {
	if w.errGetBody[ep.ID] {
		return io.NopCloser(&covmediaErrReader{err: errors.New("connection reset mid-body")}), nil
	}
	return w.fakeReplicaStore.Get(ctx, ep, key)
}

// covmediaEnqueueRecorder records EnqueueFunc invocations.
type covmediaEnqueueRecorder struct {
	calls []covmediaEnqueueCall
	err   error
}

type covmediaEnqueueCall struct {
	pluginID string
	jobName  string
	payload  string
}

func (r *covmediaEnqueueRecorder) fn(pluginID, jobName string, payload []byte) (int64, error) {
	r.calls = append(r.calls, covmediaEnqueueCall{pluginID, jobName, string(payload)})
	if r.err != nil {
		return 0, r.err
	}
	return 1, nil
}

func TestCovmediaNewService(t *testing.T) {
	d := openTestMediaDB(t)
	cacheDir := filepath.Join(t.TempDir(), "cache")
	cfg := testMediaConfig(cacheDir)
	svc := NewService(d, cfg)
	if svc.DB != d {
		t.Error("DB not carried through")
	}
	if svc.Cache.Root != cacheDir {
		t.Errorf("Cache.Root = %q, want %q", svc.Cache.Root, cacheDir)
	}
	if svc.Config.CacheDir != cacheDir {
		t.Errorf("Config.CacheDir = %q", svc.Config.CacheDir)
	}
	if _, ok := svc.Store.(*S3Store); !ok {
		t.Errorf("Store = %T, want *S3Store", svc.Store)
	}
	if svc.EnqueueFunc != nil {
		t.Error("EnqueueFunc must default to nil")
	}
}

func TestCovmediaUpdateFileMIMEType(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "mime note")

	rec, _, err := svc.CreateAttachment(ctx, noteID, "rec.webm", "video/webm", strings.NewReader("webm bytes"))
	if err != nil {
		t.Fatal(err)
	}

	if err := svc.UpdateFileMIMEType(ctx, rec.ID, "audio/webm"); err != nil {
		t.Fatalf("UpdateFileMIMEType: %v", err)
	}
	var mime string
	if err := svc.DB.QueryRow(`SELECT mime_type FROM files WHERE id = ?`, rec.ID).Scan(&mime); err != nil {
		t.Fatal(err)
	}
	if mime != "audio/webm" {
		t.Errorf("mime_type = %q, want audio/webm", mime)
	}

	// Error path: cancelled context.
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := svc.UpdateFileMIMEType(cancelCtx, rec.ID, "audio/webm"); err == nil ||
		!strings.Contains(err.Error(), "update file") {
		t.Errorf("err = %v, want 'update file'", err)
	}
}

// --- RepairReplicaTask / repairReplica ---

func TestCovmediaRepairReplicaTaskBadPayload(t *testing.T) {
	svc, _ := newTestService(t)
	_, err := svc.RepairReplicaTask(context.Background(), &jobs.RunContext{
		DB: svc.DB.DB, Payload: []byte("{not json"),
	})
	if err == nil {
		t.Error("expected error for malformed payload")
	}
}

func TestCovmediaRepairReplicaUnknownEndpoint(t *testing.T) {
	svc, _ := newTestService(t)
	_, err := svc.RepairReplicaTask(context.Background(), &jobs.RunContext{
		DB: svc.DB.DB, Payload: []byte(`{"file_id":1,"endpoint_id":"nope"}`),
	})
	if err == nil || !strings.Contains(err.Error(), "unknown endpoint") {
		t.Errorf("err = %v, want 'unknown endpoint'", err)
	}
}

func TestCovmediaRepairReplicaDeletedFileSkips(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "repair note")

	rec, _, err := svc.CreateAttachment(ctx, noteID, "f.bin", "application/octet-stream", strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	if _, err := svc.DB.Exec(`UPDATE files SET deleted_at = ? WHERE id = ?`, now, rec.ID); err != nil {
		t.Fatal(err)
	}

	out, err := svc.RepairReplicaTask(ctx, &jobs.RunContext{
		DB: svc.DB.DB, Payload: []byte(fmt.Sprintf(`{"file_id":%d,"endpoint_id":"primary"}`, rec.ID)),
	})
	if err != nil {
		t.Fatalf("RepairReplicaTask: %v", err)
	}
	if !strings.Contains(out, "File deleted, skipping repair") {
		t.Errorf("out = %q, want deleted-skip message", out)
	}
}

func TestCovmediaRepairReplicaFromCache(t *testing.T) {
	svc, store := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "repair note")

	// backup fails during create; the ciphertext stays in the cache.
	store.failPut["backup"] = true
	rec, _, err := svc.CreateAttachment(ctx, noteID, "f.bin", "application/octet-stream", strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}
	delete(store.failPut, "backup")

	out, err := svc.RepairReplicaTask(ctx, &jobs.RunContext{
		DB: svc.DB.DB, Payload: []byte(fmt.Sprintf(`{"file_id":%d,"endpoint_id":"backup"}`, rec.ID)),
	})
	if err != nil {
		t.Fatalf("RepairReplicaTask: %v", err)
	}
	if !strings.Contains(out, fmt.Sprintf("Repaired file %d on backup", rec.ID)) {
		t.Errorf("out = %q", out)
	}
	var state string
	if err := svc.DB.QueryRow(`SELECT state FROM file_s3 WHERE file_id = ? AND endpoint_id = 'backup'`, rec.ID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != string(ReplicaStateUploaded) {
		t.Errorf("state = %q, want uploaded", state)
	}
}

func TestCovmediaRepairReplicaFromOtherReplica(t *testing.T) {
	svc, store := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "repair note")

	rec, _, err := svc.CreateAttachment(ctx, noteID, "f.bin", "application/octet-stream", strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}

	// No cache: the repair must source the ciphertext from the healthy primary.
	if err := svc.Cache.Delete(rec.ID, rec.CiphertextSHA256); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.Exec(`UPDATE file_s3 SET state = 'upload_failed' WHERE file_id = ? AND endpoint_id = 'backup'`, rec.ID); err != nil {
		t.Fatal(err)
	}

	out, err := svc.repairReplica(ctx, rec.ID, "backup")
	if err != nil {
		t.Fatalf("repairReplica: %v", err)
	}
	if !strings.Contains(out, "Repaired") {
		t.Errorf("out = %q", out)
	}
	store.mu.Lock()
	_, ok := store.objects["backup/"+rec.StorageKey]
	store.mu.Unlock()
	if !ok {
		t.Error("repaired object missing on backup endpoint")
	}
}

func TestCovmediaRepairReplicaNoSource(t *testing.T) {
	svc, store := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "repair note")

	rec, _, err := svc.CreateAttachment(ctx, noteID, "f.bin", "application/octet-stream", strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}
	_ = svc.Cache.Delete(rec.ID, rec.CiphertextSHA256)
	covmediaRemoveStoreObjects(store, rec.StorageKey)

	_, err = svc.repairReplica(ctx, rec.ID, "backup")
	if err == nil || !strings.Contains(err.Error(), "no source for repair") {
		t.Errorf("err = %v, want 'no source for repair'", err)
	}
}

func TestCovmediaRepairReplicaPutFails(t *testing.T) {
	svc, store := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "repair note")

	rec, _, err := svc.CreateAttachment(ctx, noteID, "f.bin", "application/octet-stream", strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}
	store.failPut["backup"] = true

	_, err = svc.repairReplica(ctx, rec.ID, "backup")
	if err == nil || !strings.Contains(err.Error(), "repair upload") {
		t.Errorf("err = %v, want 'repair upload'", err)
	}
}

// --- DeleteReplicaTask / deleteReplicas ---

func TestCovmediaDeleteReplicaTaskBadPayload(t *testing.T) {
	svc, _ := newTestService(t)
	_, err := svc.DeleteReplicaTask(context.Background(), &jobs.RunContext{
		DB: svc.DB.DB, Payload: []byte("{not json"),
	})
	if err == nil {
		t.Error("expected error for malformed payload")
	}
}

func TestCovmediaDeleteReplicaTaskSuccess(t *testing.T) {
	svc, store := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "delete note")

	rec, _, err := svc.CreateAttachment(ctx, noteID, "f.bin", "application/octet-stream", strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}
	// Production flow: replica deletion is only enqueued for soft-deleted
	// files (the live-file guard refuses anything else).
	if err := svc.SoftDeleteFiles([]int64{rec.ID}); err != nil {
		t.Fatalf("SoftDeleteFiles: %v", err)
	}

	out, err := svc.DeleteReplicaTask(ctx, &jobs.RunContext{
		DB: svc.DB.DB, Payload: []byte(fmt.Sprintf(`{"file_id":%d}`, rec.ID)),
	})
	if err != nil {
		t.Fatalf("DeleteReplicaTask: %v", err)
	}
	want := fmt.Sprintf("Deleted file %d: 2 replicas removed, 0 failed", rec.ID)
	if out != want {
		t.Errorf("out = %q, want %q", out, want)
	}

	// Cache and both replicas are gone; states recorded.
	if _, err := os.Stat(svc.Cache.PathFor(rec.ID, rec.CiphertextSHA256)); !os.IsNotExist(err) {
		t.Error("cache entry not deleted")
	}
	store.mu.Lock()
	remaining := len(store.objects)
	store.mu.Unlock()
	if remaining != 0 {
		t.Errorf("expected no objects left in fake store, got %d", remaining)
	}
	rows, err := svc.DB.Query(`SELECT endpoint_id, state FROM file_s3 WHERE file_id = ?`, rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	states := map[string]string{}
	for rows.Next() {
		var ep, state string
		_ = rows.Scan(&ep, &state)
		states[ep] = state
	}
	for _, ep := range []string{"primary", "backup"} {
		if states[ep] != string(ReplicaStateDeleted) {
			t.Errorf("endpoint %s state = %q, want deleted", ep, states[ep])
		}
	}
}

func TestCovmediaDeleteReplicaTaskPartialFailure(t *testing.T) {
	wrapper := newCovmediaStoreWrapper()
	svc := covmediaNewServiceWithStore(t, wrapper)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "delete note")

	rec, _, err := svc.CreateAttachment(ctx, noteID, "f.bin", "application/octet-stream", strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SoftDeleteFiles([]int64{rec.ID}); err != nil {
		t.Fatalf("SoftDeleteFiles: %v", err)
	}

	wrapper.failDelete["backup"] = true
	out, err := svc.DeleteReplicaTask(ctx, &jobs.RunContext{
		DB: svc.DB.DB, Payload: []byte(fmt.Sprintf(`{"file_id":%d}`, rec.ID)),
	})
	if err == nil {
		t.Fatal("DeleteReplicaTask must report a partial failure so the job can retry")
	}
	want := fmt.Sprintf("Deleted file %d: 1 replicas removed, 1 failed", rec.ID)
	if out != want {
		t.Errorf("out = %q, want %q", out, want)
	}

	var state, lastErr string
	if err := svc.DB.QueryRow(`SELECT state, COALESCE(last_error, '') FROM file_s3 WHERE file_id = ? AND endpoint_id = 'backup'`, rec.ID).
		Scan(&state, &lastErr); err != nil {
		t.Fatal(err)
	}
	if state != string(ReplicaStateDeleteFailed) {
		t.Errorf("backup state = %q, want delete_failed", state)
	}
	if !strings.Contains(lastErr, "simulated delete failure") {
		t.Errorf("backup last_error = %q", lastErr)
	}
}

func TestCovmediaDeleteReplicaTaskUnknownFile(t *testing.T) {
	svc, _ := newTestService(t)
	_, err := svc.DeleteReplicaTask(context.Background(), &jobs.RunContext{
		DB: svc.DB.DB, Payload: []byte(`{"file_id":99999}`),
	})
	if err == nil || !strings.Contains(err.Error(), "load file") {
		t.Errorf("err = %v, want 'load file'", err)
	}
}

// --- jsonUnmarshal / enqueue helpers ---

func TestCovmediaJsonUnmarshal(t *testing.T) {
	var v struct {
		A int `json:"a"`
	}
	if err := jsonUnmarshal([]byte(`{"a":7}`), &v); err != nil {
		t.Fatalf("jsonUnmarshal: %v", err)
	}
	if v.A != 7 {
		t.Errorf("A = %d, want 7", v.A)
	}
	if err := jsonUnmarshal([]byte("{bad"), &v); err == nil {
		t.Error("expected error for invalid JSON")
	}
}

func TestCovmediaEnqueueHelpers(t *testing.T) {
	svc, _ := newTestService(t)

	// Nil EnqueueFunc: all no-ops, must not panic.
	svc.enqueueRepair(1, "ep", "key", 10)
	_ = svc.enqueueDelete(1)

	rec := &covmediaEnqueueRecorder{}
	svc.EnqueueFunc = rec.fn
	svc.enqueueRepair(7, "ep1", "some-key", 100)
	_ = svc.enqueueDelete(8)

	if len(rec.calls) != 2 {
		t.Fatalf("expected 2 enqueue calls, got %d", len(rec.calls))
	}
	if rec.calls[0].pluginID != "_media" || rec.calls[0].jobName != "repair_file_replica" ||
		rec.calls[0].payload != `{"file_id":7,"endpoint_id":"ep1"}` {
		t.Errorf("repair call = %+v", rec.calls[0])
	}
	if rec.calls[1].pluginID != "_media" || rec.calls[1].jobName != "delete_file_replica" ||
		rec.calls[1].payload != `{"file_id":8}` {
		t.Errorf("delete call = %+v", rec.calls[1])
	}

	// Failing EnqueueFunc: logged, not propagated.
	recErr := &covmediaEnqueueRecorder{err: errors.New("queue full")}
	svc.EnqueueFunc = recErr.fn
	svc.enqueueRepair(7, "ep1", "some-key", 100)
	_ = svc.enqueueDelete(8)
}

// --- SoftDeleteFiles / CollectDeletableFilesAfterNoteDelete / RemoveAttachment ---

func TestCovmediaSoftDeleteFiles(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	// Empty input: no-op.
	if err := svc.SoftDeleteFiles(nil); err != nil {
		t.Fatalf("SoftDeleteFiles(nil): %v", err)
	}

	noteID := covmediaCreateNote(t, svc, "soft note")
	rec1, _, err := svc.CreateAttachment(ctx, noteID, "a.bin", "application/octet-stream", strings.NewReader("a"))
	if err != nil {
		t.Fatal(err)
	}
	rec2, _, err := svc.CreateAttachment(ctx, noteID, "b.bin", "application/octet-stream", strings.NewReader("b"))
	if err != nil {
		t.Fatal(err)
	}

	enq := &covmediaEnqueueRecorder{}
	svc.EnqueueFunc = enq.fn
	if err := svc.SoftDeleteFiles([]int64{rec1.ID, rec2.ID}); err != nil {
		t.Fatalf("SoftDeleteFiles: %v", err)
	}

	for _, id := range []int64{rec1.ID, rec2.ID} {
		var deletedAt sql.NullString
		if err := svc.DB.QueryRow(`SELECT deleted_at FROM files WHERE id = ?`, id).Scan(&deletedAt); err != nil {
			t.Fatal(err)
		}
		if !deletedAt.Valid {
			t.Errorf("file %d not soft-deleted", id)
		}
	}
	if len(enq.calls) != 2 {
		t.Errorf("expected 2 delete enqueues, got %d", len(enq.calls))
	}
	for _, c := range enq.calls {
		if c.jobName != "delete_file_replica" {
			t.Errorf("jobName = %q, want delete_file_replica", c.jobName)
		}
	}
}

func TestCovmediaCollectDeletableFilesPendingInline(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteA := covmediaCreateNote(t, svc, "note A")
	noteB := covmediaCreateNote(t, svc, "note B")

	// Pending-inline file owned by note A, no refs: deletable for A.
	pendingRec, _, err := svc.CreatePendingInline(ctx, noteA, "pending.bin", "application/octet-stream", strings.NewReader("p"))
	if err != nil {
		t.Fatal(err)
	}
	deletable, err := svc.CollectDeletableFilesAfterNoteDelete(ctx, noteA)
	if err != nil {
		t.Fatal(err)
	}
	if len(deletable) != 1 || deletable[0] != pendingRec.ID {
		t.Errorf("deletable = %v, want [%d]", deletable, pendingRec.ID)
	}

	// File referenced by note B but pending-inline-owned by note A: NOT
	// deletable for B (another note's pending upload keeps it alive).
	sharedRec, _, err := svc.CreateAttachment(ctx, noteB, "shared.bin", "application/octet-stream", strings.NewReader("s"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.Exec(`UPDATE files SET pending_inline_note_id = ? WHERE id = ?`, noteA, sharedRec.ID); err != nil {
		t.Fatal(err)
	}
	deletable, err = svc.CollectDeletableFilesAfterNoteDelete(ctx, noteB)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range deletable {
		if id == sharedRec.ID {
			t.Errorf("file %d must not be deletable for note B (pending-owned by A)", id)
		}
	}
}

func TestCovmediaRemoveAttachmentKeepsFileWithRemainingRefs(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteA := covmediaCreateNote(t, svc, "note A")
	noteB := covmediaCreateNote(t, svc, "note B")

	rec, _, err := svc.CreateAttachment(ctx, noteA, "shared.bin", "application/octet-stream", strings.NewReader("s"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.Exec(`INSERT INTO files_refs (note_id, file_id, ref_kind) VALUES (?, ?, 'attachment')`, noteB, rec.ID); err != nil {
		t.Fatal(err)
	}

	enq := &covmediaEnqueueRecorder{}
	svc.EnqueueFunc = enq.fn

	// Removing note A's ref must NOT soft-delete the file (note B remains).
	if err := svc.RemoveAttachment(ctx, noteA, rec.ID); err != nil {
		t.Fatalf("RemoveAttachment: %v", err)
	}
	var deletedAt sql.NullString
	if err := svc.DB.QueryRow(`SELECT deleted_at FROM files WHERE id = ?`, rec.ID).Scan(&deletedAt); err != nil {
		t.Fatal(err)
	}
	if deletedAt.Valid {
		t.Error("file must not be soft-deleted while note B still references it")
	}
	if len(enq.calls) != 0 {
		t.Errorf("no delete job must be enqueued while refs remain, got %v", enq.calls)
	}

	// Removing the last ref soft-deletes and enqueues the delete job.
	if err := svc.RemoveAttachment(ctx, noteB, rec.ID); err != nil {
		t.Fatalf("RemoveAttachment (last ref): %v", err)
	}
	if err := svc.DB.QueryRow(`SELECT deleted_at FROM files WHERE id = ?`, rec.ID).Scan(&deletedAt); err != nil {
		t.Fatal(err)
	}
	if !deletedAt.Valid {
		t.Error("file must be soft-deleted after the last ref is removed")
	}
	if len(enq.calls) != 1 || enq.calls[0].jobName != "delete_file_replica" {
		t.Errorf("expected 1 delete enqueue, got %v", enq.calls)
	}
}

// --- CanReadFile / ReadFile / hashFileSHA256 ---

func TestCovmediaCanReadFilePaths(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	// Unknown file.
	if _, err := svc.CanReadFile(ctx, 99999); err == nil || !strings.Contains(err.Error(), "load file") {
		t.Errorf("err = %v, want 'load file'", err)
	}

	noteID := covmediaCreateNote(t, svc, "canread note")
	rec, _, err := svc.CreateAttachment(ctx, noteID, "f.bin", "application/octet-stream", strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}

	// Cache hit.
	got, err := svc.CanReadFile(ctx, rec.ID)
	if err != nil {
		t.Fatalf("CanReadFile (cache): %v", err)
	}
	if got.ID != rec.ID {
		t.Errorf("rec.ID = %d, want %d", got.ID, rec.ID)
	}

	// Cache miss, replica hit.
	if err := svc.Cache.Delete(rec.ID, rec.CiphertextSHA256); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CanReadFile(ctx, rec.ID); err != nil {
		t.Errorf("CanReadFile (replica): %v", err)
	}
}

func TestCovmediaReadFileReplicaDecryptError(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "read note")

	rec, _, err := svc.CreateAttachment(ctx, noteID, "f.bin", "application/octet-stream", strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}
	// Force the replica path, then swap in a different AES key: the fetched
	// ciphertext still matches the recorded SHA-256, but decryption fails.
	if err := svc.Cache.Delete(rec.ID, rec.CiphertextSHA256); err != nil {
		t.Fatal(err)
	}
	otherKey, err := GenerateFileKey()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.Exec(`UPDATE files SET aes_key = ? WHERE id = ?`, otherKey, rec.ID); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	_, err = svc.ReadFile(ctx, rec.ID, &out)
	if err == nil || !strings.Contains(err.Error(), "decrypt replica") {
		t.Errorf("err = %v, want 'decrypt replica'", err)
	}
}

func TestCovmediaReadFileSkipsUnreadableReplicaBody(t *testing.T) {
	wrapper := newCovmediaStoreWrapper()
	svc := covmediaNewServiceWithStore(t, wrapper)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "read note")

	plaintext := []byte("payload across replicas")
	rec, _, err := svc.CreateAttachment(ctx, noteID, "f.bin", "application/octet-stream", bytes.NewReader(plaintext))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Cache.Delete(rec.ID, rec.CiphertextSHA256); err != nil {
		t.Fatal(err)
	}

	// Primary's body fails mid-read; the loop must continue to backup.
	wrapper.errGetBody["primary"] = true

	var out bytes.Buffer
	if _, err := svc.ReadFile(ctx, rec.ID, &out); err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if !bytes.Equal(out.Bytes(), plaintext) {
		t.Error("decrypted data doesn't match plaintext")
	}
}

func TestCovmediaHashFileSHA256(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hashme.bin")
	content := []byte("hash me")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := hashFileSHA256(path)
	if err != nil {
		t.Fatalf("hashFileSHA256: %v", err)
	}
	want := sha256.Sum256(content)
	if got != hex.EncodeToString(want[:]) {
		t.Errorf("hash = %q, want %q", got, hex.EncodeToString(want[:]))
	}

	if _, err := hashFileSHA256(filepath.Join(t.TempDir(), "missing.bin")); err == nil {
		t.Error("expected error for missing file")
	}
}

func TestCovmediaLoadFileRecordFullRow(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "load note")

	// Pending-inline file: exercises pending_inline_* and plaintext_sha256
	// scanning in loadFileRecord (via CanReadFile).
	rec, _, err := svc.CreatePendingInline(ctx, noteID, "p.bin", "application/octet-stream", strings.NewReader("p"))
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := svc.CanReadFile(ctx, rec.ID)
	if err != nil {
		t.Fatalf("CanReadFile: %v", err)
	}
	if loaded.PendingInlineNoteID == nil || *loaded.PendingInlineNoteID != noteID {
		t.Errorf("PendingInlineNoteID = %v", loaded.PendingInlineNoteID)
	}
	if loaded.PendingInlineAt == nil {
		t.Error("PendingInlineAt not scanned")
	}
	if loaded.OriginalNoteID == nil || *loaded.OriginalNoteID != noteID {
		t.Errorf("OriginalNoteID = %v", loaded.OriginalNoteID)
	}
	if loaded.PlaintextSHA256 == "" {
		t.Error("PlaintextSHA256 not scanned")
	}

	// Soft-delete: CanReadFile must refuse (ErrFileDeleted), while the raw
	// row loader still scans deleted_at into DeletedAt.
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	if _, err := svc.DB.Exec(`UPDATE files SET deleted_at = ? WHERE id = ?`, now, rec.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CanReadFile(ctx, rec.ID); !errors.Is(err, ErrFileDeleted) {
		t.Errorf("CanReadFile (deleted) err = %v, want ErrFileDeleted", err)
	}
	loaded, err = svc.loadFileRecord(rec.ID)
	if err != nil {
		t.Fatalf("loadFileRecord (deleted): %v", err)
	}
	if loaded.DeletedAt == nil {
		t.Error("DeletedAt not scanned for soft-deleted file")
	}
}

// --- ReconcileInlineRefs ---

func TestCovmediaReconcileInlineRefsOrphanEnqueue(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "reconcile note")

	kept, _, err := svc.CreatePendingInline(ctx, noteID, "kept.bin", "application/octet-stream", strings.NewReader("k"))
	if err != nil {
		t.Fatal(err)
	}
	orphan, _, err := svc.CreatePendingInline(ctx, noteID, "orphan.bin", "application/octet-stream", strings.NewReader("o"))
	if err != nil {
		t.Fatal(err)
	}

	enq := &covmediaEnqueueRecorder{}
	svc.EnqueueFunc = enq.fn

	body := fmt.Sprintf("see [file](/file/%d/%d)", noteID, kept.ID)
	orphaned, err := svc.ReconcileInlineRefs(ctx, noteID, body)
	if err != nil {
		t.Fatalf("ReconcileInlineRefs: %v", err)
	}
	if len(orphaned) != 1 || orphaned[0] != orphan.ID {
		t.Errorf("orphaned = %v, want [%d]", orphaned, orphan.ID)
	}
	if len(enq.calls) != 1 || enq.calls[0].jobName != "delete_file_replica" ||
		enq.calls[0].payload != fmt.Sprintf(`{"file_id":%d}`, orphan.ID) {
		t.Errorf("enqueue calls = %+v", enq.calls)
	}

	// The orphan is soft-deleted; the kept file's pending state is cleared.
	var orphanDeleted, keptPending sql.NullString
	if err := svc.DB.QueryRow(`SELECT deleted_at FROM files WHERE id = ?`, orphan.ID).Scan(&orphanDeleted); err != nil {
		t.Fatal(err)
	}
	if !orphanDeleted.Valid {
		t.Error("orphaned file not soft-deleted")
	}
	if err := svc.DB.QueryRow(`SELECT pending_inline_note_id FROM files WHERE id = ?`, kept.ID).Scan(&keptPending); err != nil {
		t.Fatal(err)
	}
	if keptPending.Valid {
		t.Error("kept file's pending_inline_note_id not cleared")
	}
}

func TestCovmediaReconcileInlineRefsForeignPendingUntouched(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteA := covmediaCreateNote(t, svc, "note A")
	noteB := covmediaCreateNote(t, svc, "note B")

	// Pending upload owned by note B.
	rec, _, err := svc.CreatePendingInline(ctx, noteB, "foreign.bin", "application/octet-stream", strings.NewReader("f"))
	if err != nil {
		t.Fatal(err)
	}

	// Note A's body references it: an inline ref is created for A, but B's
	// pending ownership must survive (the clear is scoped to the note).
	body := fmt.Sprintf("see [file](/file/%d/%d)", noteA, rec.ID)
	if _, err := svc.ReconcileInlineRefs(ctx, noteA, body); err != nil {
		t.Fatalf("ReconcileInlineRefs: %v", err)
	}
	var pending sql.NullInt64
	if err := svc.DB.QueryRow(`SELECT pending_inline_note_id FROM files WHERE id = ?`, rec.ID).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if !pending.Valid || pending.Int64 != noteB {
		t.Errorf("pending_inline_note_id = %+v, want %d (note B)", pending, noteB)
	}
	var refCount int
	if err := svc.DB.QueryRow(`SELECT COUNT(*) FROM files_refs WHERE note_id = ? AND file_id = ? AND ref_kind = 'inline'`, noteA, rec.ID).
		Scan(&refCount); err != nil {
		t.Fatal(err)
	}
	if refCount != 1 {
		t.Errorf("inline ref for note A = %d, want 1", refCount)
	}
}

// --- PendingInlineCleanupTask ---

func TestCovmediaPendingInlineCleanupGuards(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	rt := &jobs.RunContext{DB: svc.DB.DB}

	// Nothing at all.
	out, err := svc.PendingInlineCleanupTask(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "No abandoned pending-inline files") {
		t.Errorf("out = %q", out)
	}

	noteID := covmediaCreateNote(t, svc, "cleanup note")

	// Recent pending file (< 1h): kept.
	recent, _, err := svc.CreatePendingInline(ctx, noteID, "recent.bin", "application/octet-stream", strings.NewReader("r"))
	if err != nil {
		t.Fatal(err)
	}
	// Old pending file WITH a ref: kept (NOT EXISTS guard).
	referenced, _, err := svc.CreatePendingInline(ctx, noteID, "referenced.bin", "application/octet-stream", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().Add(-2 * time.Hour).Format("2006-01-02T15:04:05.000Z")
	if _, err := svc.DB.Exec(`UPDATE files SET pending_inline_at = ? WHERE id = ?`, old, referenced.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.Exec(`INSERT INTO files_refs (note_id, file_id, ref_kind) VALUES (?, ?, 'inline')`, noteID, referenced.ID); err != nil {
		t.Fatal(err)
	}

	out, err = svc.PendingInlineCleanupTask(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "No abandoned pending-inline files") {
		t.Errorf("out = %q, want no-op (recent + referenced files are guarded)", out)
	}
	for _, id := range []int64{recent.ID, referenced.ID} {
		var deletedAt sql.NullString
		if err := svc.DB.QueryRow(`SELECT deleted_at FROM files WHERE id = ?`, id).Scan(&deletedAt); err != nil {
			t.Fatal(err)
		}
		if deletedAt.Valid {
			t.Errorf("file %d must not be cleaned up", id)
		}
	}
}

// --- RepairSweepTask / rescheduleFailedRepair ---

func TestCovmediaRepairSweepTaskMixedResults(t *testing.T) {
	svc, store := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "sweep note")

	rec, _, err := svc.CreateAttachment(ctx, noteID, "f.bin", "application/octet-stream", strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}
	// Both replicas due; backup's repair will fail (Put error), primary's
	// succeeds from the cache.
	if _, err := svc.DB.Exec(`UPDATE file_s3 SET state = 'upload_failed', next_retry_at = NULL, retry_count = 0 WHERE file_id = ?`, rec.ID); err != nil {
		t.Fatal(err)
	}
	store.failPut["backup"] = true

	out, err := svc.RepairSweepTask(ctx, &jobs.RunContext{DB: svc.DB.DB})
	if err != nil {
		t.Fatalf("RepairSweepTask: %v", err)
	}
	if out != "Repaired 1 replicas" {
		t.Errorf("out = %q, want 'Repaired 1 replicas'", out)
	}

	var primaryState string
	if err := svc.DB.QueryRow(`SELECT state FROM file_s3 WHERE file_id = ? AND endpoint_id = 'primary'`, rec.ID).Scan(&primaryState); err != nil {
		t.Fatal(err)
	}
	if primaryState != string(ReplicaStateUploaded) {
		t.Errorf("primary state = %q, want uploaded", primaryState)
	}

	// The failed repair is rescheduled into the future with backoff.
	var nextRetry time.Time
	var retryCount int
	if err := svc.DB.QueryRow(`SELECT next_retry_at, retry_count FROM file_s3 WHERE file_id = ? AND endpoint_id = 'backup'`, rec.ID).
		Scan(&nextRetry, &retryCount); err != nil {
		t.Fatal(err)
	}
	if retryCount != 1 {
		t.Errorf("backup retry_count = %d, want 1", retryCount)
	}
	if wait := time.Until(nextRetry); wait < 30*time.Second {
		t.Errorf("backup next_retry_at only %s away, want rescheduled", wait)
	}
}

func TestCovmediaRescheduleFailedRepairTruncatesError(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "reschedule note")

	rec, _, err := svc.CreateAttachment(ctx, noteID, "f.bin", "application/octet-stream", strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}

	longErr := errors.New(strings.Repeat("x", 600))
	_ = svc.rescheduleFailedRepair(rec.ID, "primary", 0, longErr)

	var lastErr string
	var retryCount int
	var nextRetry time.Time
	if err := svc.DB.QueryRow(`SELECT last_error, retry_count, next_retry_at FROM file_s3 WHERE file_id = ? AND endpoint_id = 'primary'`, rec.ID).
		Scan(&lastErr, &retryCount, &nextRetry); err != nil {
		t.Fatal(err)
	}
	if len(lastErr) != 500 {
		t.Errorf("last_error length = %d, want truncated to 500", len(lastErr))
	}
	if retryCount != 1 {
		t.Errorf("retry_count = %d, want 1", retryCount)
	}
	// repairBackoff(0+1) = 2 minutes.
	if wait := time.Until(nextRetry); wait < time.Minute || wait > 3*time.Minute {
		t.Errorf("next_retry_at in %s, want ~2m", wait)
	}
}

// --- DeleteUnknownS3Files error paths ---

func TestCovmediaDeleteUnknownS3FilesListError(t *testing.T) {
	wrapper := newCovmediaStoreWrapper()
	svc := covmediaNewServiceWithStore(t, wrapper)
	wrapper.failList["backup"] = true

	result, err := svc.DeleteUnknownS3Files(context.Background())
	if err != nil {
		t.Fatalf("DeleteUnknownS3Files: %v", err)
	}
	if result.Deleted != 0 {
		t.Errorf("Deleted = %d, want 0", result.Deleted)
	}
	if len(result.Errors) != 1 || !strings.Contains(result.Errors[0], "backup: list error") {
		t.Errorf("Errors = %v, want one backup list error", result.Errors)
	}
	var backupResult *EndpointDeleteResult
	for i := range result.ByEndpoint {
		if result.ByEndpoint[i].Endpoint == "backup" {
			backupResult = &result.ByEndpoint[i]
		}
	}
	if backupResult == nil || backupResult.Error == "" {
		t.Errorf("ByEndpoint missing backup error: %+v", result.ByEndpoint)
	}
}

func TestCovmediaDeleteUnknownS3FilesDeleteError(t *testing.T) {
	wrapper := newCovmediaStoreWrapper()
	svc := covmediaNewServiceWithStore(t, wrapper)

	orphanKey := "files/2026/01/01/orphan00000000000000000000000000000000000000000000000000000"
	putFakeS3Object(t, wrapper.fakeReplicaStore, "primary", orphanKey, []byte("orphan"))
	wrapper.failDelete["primary"] = true

	result, err := svc.DeleteUnknownS3Files(context.Background())
	if err != nil {
		t.Fatalf("DeleteUnknownS3Files: %v", err)
	}
	if result.Deleted != 0 {
		t.Errorf("Deleted = %d, want 0 (delete failed)", result.Deleted)
	}
	if len(result.Errors) == 0 || !strings.Contains(result.Errors[0], "primary: delete "+orphanKey) {
		t.Errorf("Errors = %v, want delete error for the orphan", result.Errors)
	}
	// The orphan survives the failed delete.
	wrapper.mu.Lock()
	_, ok := wrapper.objects["primary/"+orphanKey]
	wrapper.mu.Unlock()
	if !ok {
		t.Error("orphan must survive a failed delete")
	}
}

// --- createFile repair enqueue ---

func TestCovmediaCreateFileEnqueuesRepairForFailedReplica(t *testing.T) {
	svc, store := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "enqueue note")

	store.failPut["backup"] = true
	enq := &covmediaEnqueueRecorder{}
	svc.EnqueueFunc = enq.fn

	rec, results, err := svc.CreateAttachment(ctx, noteID, "f.bin", "application/octet-stream", strings.NewReader("payload"))
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("results = %+v", results)
	}

	// Exactly one repair enqueue, for the failed backup endpoint.
	if len(enq.calls) != 1 {
		t.Fatalf("enqueue calls = %+v, want exactly 1 repair", enq.calls)
	}
	c := enq.calls[0]
	if c.pluginID != "_media" || c.jobName != "repair_file_replica" {
		t.Errorf("call = %+v", c)
	}
	wantPayload := fmt.Sprintf(`{"file_id":%d,"endpoint_id":"backup"}`, rec.ID)
	if c.payload != wantPayload {
		t.Errorf("payload = %q, want %q", c.payload, wantPayload)
	}
}
