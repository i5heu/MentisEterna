package media

// Coverage tests for ocr.go: RunOCRForFile across cache hit/miss, replica
// fallback, decrypt failures and model errors, plus the OCR query helpers.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/i5heu/MentisEterna/internal/config"
	"github.com/i5heu/MentisEterna/internal/llm"
)

// covmediaFakeOCRer is a scripted llm.OCRer.
type covmediaFakeOCRer struct {
	mu      sync.Mutex
	text    string
	err     error
	calls   int
	gotData [][]byte
}

func (f *covmediaFakeOCRer) RunOCR(imageData []byte) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.gotData = append(f.gotData, append([]byte(nil), imageData...))
	return f.text, f.err
}

func (f *covmediaFakeOCRer) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// covmediaCreateNote inserts a note row and returns its ID.
func covmediaCreateNote(t *testing.T, svc *Service, title string) int64 {
	t.Helper()
	res, err := svc.DB.Exec(`INSERT INTO notes (title) VALUES (?)`, title)
	if err != nil {
		t.Fatalf("insert note: %v", err)
	}
	id, _ := res.LastInsertId()
	return id
}

// covmediaPNG is a minimal PNG-header payload that sniffs as image/png.
var covmediaPNG = []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x01, 0x02, 0x03}

// covmediaRemoveStoreObjects deletes every fake-store object whose key
// contains the given storage key.
func covmediaRemoveStoreObjects(store *fakeReplicaStore, storageKey string) {
	store.mu.Lock()
	defer store.mu.Unlock()
	for k := range store.objects {
		if strings.Contains(k, storageKey) {
			delete(store.objects, k)
		}
	}
}

func TestCovmediaRunOCRFileNotFound(t *testing.T) {
	svc, _ := newTestService(t)
	_, err := svc.RunOCRForFile(context.Background(), 99999, &covmediaFakeOCRer{})
	if err == nil || !strings.Contains(err.Error(), "ocr: load file") {
		t.Errorf("err = %v, want 'ocr: load file'", err)
	}
}

func TestCovmediaRunOCRUnsupportedMIME(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "ocr note")

	rec, _, err := svc.CreateAttachment(ctx, noteID, "blob.bin", "application/octet-stream", bytes.NewReader([]byte{0, 1, 2, 3, 4, 5}))
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	if rec.MimeType != "application/octet-stream" {
		t.Fatalf("sniffed mime = %q, want application/octet-stream", rec.MimeType)
	}

	fake := &covmediaFakeOCRer{text: "should never be returned"}
	res, err := svc.RunOCRForFile(ctx, rec.ID, fake)
	if err != nil {
		t.Fatalf("RunOCRForFile: %v", err)
	}
	wantErr := "unsupported MIME type for OCR: " + rec.MimeType
	if !strings.Contains(res.Error, wantErr) {
		t.Errorf("result.Error = %q, want %q", res.Error, wantErr)
	}
	if res.Model != "GLM-OCR-GGUF" {
		t.Errorf("default model = %q, want GLM-OCR-GGUF", res.Model)
	}
	if fake.callCount() != 0 {
		t.Errorf("OCR model must not be called for unsupported MIME, got %d calls", fake.callCount())
	}
	// The unsupported-MIME result is returned directly, not persisted.
	if _, err := svc.GetOCRResult(rec.ID); err == nil {
		t.Error("unsupported-MIME result must not be persisted to files_ocr")
	}
}

func TestCovmediaRunOCRCacheHitSuccess(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "ocr note")

	rec, _, err := svc.CreateAttachment(ctx, noteID, "scan.png", "image/png", bytes.NewReader(covmediaPNG))
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}

	fake := &covmediaFakeOCRer{text: "extracted text"}
	res, err := svc.RunOCRForFile(ctx, rec.ID, fake)
	if err != nil {
		t.Fatalf("RunOCRForFile: %v", err)
	}
	if res.OCRText != "extracted text" || res.Error != "" {
		t.Errorf("result = %+v", res)
	}
	if res.Model != "GLM-OCR-GGUF" {
		t.Errorf("model = %q, want default GLM-OCR-GGUF for non-*llm.OCRClient", res.Model)
	}
	// The model must have received the DECRYPTED plaintext.
	fake.mu.Lock()
	got := fake.gotData[0]
	fake.mu.Unlock()
	if !bytes.Equal(got, covmediaPNG) {
		t.Errorf("OCR model got %d bytes, want the %d-byte plaintext", len(got), len(covmediaPNG))
	}

	// Result persisted.
	stored, err := svc.GetOCRResult(rec.ID)
	if err != nil {
		t.Fatalf("GetOCRResult: %v", err)
	}
	if stored.OCRText != "extracted text" || stored.Error != "" {
		t.Errorf("stored = %+v", stored)
	}
}

func TestCovmediaRunOCRCacheDecryptFailure(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "ocr note")

	rec, _, err := svc.CreateAttachment(ctx, noteID, "scan.png", "image/png", bytes.NewReader(covmediaPNG))
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}

	// Poison the cache entry.
	cachePath := svc.Cache.PathFor(rec.ID, rec.CiphertextSHA256)
	if err := os.WriteFile(cachePath, []byte("garbage ciphertext"), 0o600); err != nil {
		t.Fatal(err)
	}

	fake := &covmediaFakeOCRer{text: "unreachable"}
	res, err := svc.RunOCRForFile(ctx, rec.ID, fake)
	if err != nil {
		t.Fatalf("RunOCRForFile: %v", err)
	}
	if !strings.Contains(res.Error, "decrypt") {
		t.Errorf("result.Error = %q, want decrypt failure", res.Error)
	}
	if fake.callCount() != 0 {
		t.Error("OCR model must not be called when decryption fails")
	}
	// The error is persisted via saveOCRError.
	stored, err := svc.GetOCRResult(rec.ID)
	if err != nil {
		t.Fatalf("GetOCRResult: %v", err)
	}
	if !strings.Contains(stored.Error, "decrypt") {
		t.Errorf("stored.Error = %q", stored.Error)
	}
}

func TestCovmediaRunOCRDirectTextCacheDecryptFailure(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "direct text decrypt failure")
	rec, _, err := svc.CreateAttachment(ctx, noteID, "notes.txt", "text/plain", strings.NewReader("partial text"))
	if err != nil {
		t.Fatal(err)
	}
	cachePath := svc.Cache.PathFor(rec.ID, rec.CiphertextSHA256)
	if err := os.WriteFile(cachePath, []byte("garbage ciphertext"), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := svc.RunOCRForFile(ctx, rec.ID, nil)
	if err != nil {
		t.Fatalf("RunOCRForFile: %v", err)
	}
	if !strings.Contains(res.Error, "decrypt") {
		t.Fatalf("result.Error = %q, want decrypt failure", res.Error)
	}
	stored, err := svc.GetOCRResult(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stored.Error, "decrypt") || stored.OCRText != "" {
		t.Fatalf("stored = %+v, want error without partial text", stored)
	}
}

func TestCovmediaRunOCRReplicaFallback(t *testing.T) {
	svc, store := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "ocr note")

	rec, _, err := svc.CreateAttachment(ctx, noteID, "scan.png", "image/png", bytes.NewReader(covmediaPNG))
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}

	// Force the replica path.
	if err := svc.Cache.Delete(rec.ID, rec.CiphertextSHA256); err != nil {
		t.Fatal(err)
	}

	fake := &covmediaFakeOCRer{text: "from replica"}
	res, err := svc.RunOCRForFile(ctx, rec.ID, fake)
	if err != nil {
		t.Fatalf("RunOCRForFile: %v", err)
	}
	if res.OCRText != "from replica" {
		t.Errorf("result = %+v", res)
	}
	// The fetched ciphertext is cached for future use.
	if _, err := os.Stat(svc.Cache.PathFor(rec.ID, rec.CiphertextSHA256)); err != nil {
		t.Errorf("cache not repopulated after replica fetch: %v", err)
	}
	_ = store
}

// TestCovmediaRunOCRSkipsFailingReplicas covers the per-endpoint continue
// paths: first endpoint Get fails, and first endpoint data fails decryption.
func TestCovmediaRunOCRSkipsFailingReplicas(t *testing.T) {
	t.Run("get failure on first endpoint", func(t *testing.T) {
		svc, store := newTestService(t)
		ctx := context.Background()
		noteID := covmediaCreateNote(t, svc, "ocr note")

		rec, _, err := svc.CreateAttachment(ctx, noteID, "scan.png", "image/png", bytes.NewReader(covmediaPNG))
		if err != nil {
			t.Fatalf("CreateAttachment: %v", err)
		}
		_ = svc.Cache.Delete(rec.ID, rec.CiphertextSHA256)

		// Remove only the primary copy: Get fails there, backup serves.
		store.mu.Lock()
		delete(store.objects, "primary/"+rec.StorageKey)
		store.mu.Unlock()

		fake := &covmediaFakeOCRer{text: "via backup"}
		res, err := svc.RunOCRForFile(ctx, rec.ID, fake)
		if err != nil {
			t.Fatalf("RunOCRForFile: %v", err)
		}
		if res.OCRText != "via backup" {
			t.Errorf("result = %+v", res)
		}
	})

	t.Run("decrypt failure on first endpoint", func(t *testing.T) {
		svc, store := newTestService(t)
		ctx := context.Background()
		noteID := covmediaCreateNote(t, svc, "ocr note")

		rec, _, err := svc.CreateAttachment(ctx, noteID, "scan.png", "image/png", bytes.NewReader(covmediaPNG))
		if err != nil {
			t.Fatalf("CreateAttachment: %v", err)
		}
		_ = svc.Cache.Delete(rec.ID, rec.CiphertextSHA256)

		// Corrupt only the primary copy: decryption fails there, backup serves.
		store.mu.Lock()
		data := store.objects["primary/"+rec.StorageKey]
		data[len(data)-1] ^= 0xFF
		store.objects["primary/"+rec.StorageKey] = data
		store.mu.Unlock()

		fake := &covmediaFakeOCRer{text: "via backup after corrupt primary"}
		res, err := svc.RunOCRForFile(ctx, rec.ID, fake)
		if err != nil {
			t.Fatalf("RunOCRForFile: %v", err)
		}
		if res.OCRText != "via backup after corrupt primary" {
			t.Errorf("result = %+v", res)
		}
	})
}

func TestCovmediaRunOCRNoReplicaAvailable(t *testing.T) {
	svc, store := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "ocr note")

	rec, _, err := svc.CreateAttachment(ctx, noteID, "scan.png", "image/png", bytes.NewReader(covmediaPNG))
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	_ = svc.Cache.Delete(rec.ID, rec.CiphertextSHA256)
	covmediaRemoveStoreObjects(store, rec.StorageKey)

	fake := &covmediaFakeOCRer{}
	res, err := svc.RunOCRForFile(ctx, rec.ID, fake)
	if err != nil {
		t.Fatalf("RunOCRForFile: %v", err)
	}
	if !strings.Contains(res.Error, "unavailable from any replica") {
		t.Errorf("result.Error = %q, want unavailable", res.Error)
	}
	if fake.callCount() != 0 {
		t.Error("OCR model must not be called when no replica is available")
	}
}

func TestCovmediaRunOCRModelError(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "ocr note")

	rec, _, err := svc.CreateAttachment(ctx, noteID, "scan.png", "image/png", bytes.NewReader(covmediaPNG))
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}

	fake := &covmediaFakeOCRer{err: errors.New("model exploded")}
	res, err := svc.RunOCRForFile(ctx, rec.ID, fake)
	if err != nil {
		t.Fatalf("RunOCRForFile: %v", err)
	}
	if !strings.Contains(res.Error, "model error") || !strings.Contains(res.Error, "model exploded") {
		t.Errorf("result.Error = %q, want model error", res.Error)
	}
	stored, err := svc.GetOCRResult(rec.ID)
	if err != nil {
		t.Fatalf("GetOCRResult: %v", err)
	}
	if !strings.Contains(stored.Error, "model exploded") {
		t.Errorf("stored.Error = %q", stored.Error)
	}
}

// TestCovmediaRunOCRRealClient covers the *llm.OCRClient model-name branch and
// the full HTTP round trip against a stubbed LocalAI vision endpoint.
func TestCovmediaRunOCRRealClient(t *testing.T) {
	// Avoid the idle-stop timer firing against the test server after release.
	oldStop := config.Get().LLM.StopBackendOnIdle
	config.Get().LLM.StopBackendOnIdle = false
	t.Cleanup(func() { config.Get().LLM.StopBackendOnIdle = oldStop })

	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/v1/chat/completions") {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"choices":[{"message":{"content":"server ocr text"}}]}`)
	}))
	defer server.Close()

	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "ocr note")

	rec, _, err := svc.CreateAttachment(ctx, noteID, "scan.png", "image/png", bytes.NewReader(covmediaPNG))
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}

	client := llm.NewOCRClient(server.URL, "glm-ocr-test")
	res, err := svc.RunOCRForFile(ctx, rec.ID, client)
	if err != nil {
		t.Fatalf("RunOCRForFile: %v", err)
	}
	if res.Model != "glm-ocr-test" {
		t.Errorf("model = %q, want the OCRClient's model name", res.Model)
	}
	if res.OCRText != "server ocr text" {
		t.Errorf("OCRText = %q, want server response", res.OCRText)
	}
	if requests != 1 {
		t.Errorf("expected 1 HTTP request to the OCR backend, got %d", requests)
	}
}

func TestCovmediaGetOCRTextForNoteFiles(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "note A")
	otherNoteID := covmediaCreateNote(t, svc, "note B")

	// Two files with usable OCR text referenced by note A.
	rec1, _, err := svc.CreateAttachment(ctx, noteID, "a.png", "image/png", bytes.NewReader(covmediaPNG))
	if err != nil {
		t.Fatal(err)
	}
	rec2, _, err := svc.CreateAttachment(ctx, noteID, "b.png", "image/png", bytes.NewReader(covmediaPNG))
	if err != nil {
		t.Fatal(err)
	}
	// One file whose OCR failed (excluded), one with empty text (excluded),
	// and one referenced only by note B (excluded from note A's aggregate).
	rec3, _, err := svc.CreateAttachment(ctx, noteID, "c.png", "image/png", bytes.NewReader(covmediaPNG))
	if err != nil {
		t.Fatal(err)
	}
	rec4, _, err := svc.CreateAttachment(ctx, noteID, "d.png", "image/png", bytes.NewReader(covmediaPNG))
	if err != nil {
		t.Fatal(err)
	}
	recOther, _, err := svc.CreateAttachment(ctx, otherNoteID, "e.png", "image/png", bytes.NewReader(covmediaPNG))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := svc.saveOCRResult(rec1.ID, "text one", "m"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.saveOCRResult(rec2.ID, "text two", "m"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.saveOCRError(rec3.ID, "m", errors.New("ocr failed")); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.saveOCRResult(rec4.ID, "", "m"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.saveOCRResult(recOther.ID, "other note text", "m"); err != nil {
		t.Fatal(err)
	}

	got, err := svc.GetOCRTextForNoteFiles(noteID)
	if err != nil {
		t.Fatalf("GetOCRTextForNoteFiles: %v", err)
	}
	parts := strings.Split(got, "\n")
	if len(parts) != 2 {
		t.Fatalf("got %q, want exactly the two usable texts", got)
	}
	seen := map[string]bool{parts[0]: true, parts[1]: true}
	if !seen["text one"] || !seen["text two"] {
		t.Errorf("got %q, want {text one, text two}", got)
	}

	// A note without any files yields an empty string, not an error.
	emptyNoteID := covmediaCreateNote(t, svc, "empty note")
	got, err = svc.GetOCRTextForNoteFiles(emptyNoteID)
	if err != nil {
		t.Fatalf("GetOCRTextForNoteFiles (empty): %v", err)
	}
	if got != "" {
		t.Errorf("got %q, want empty string", got)
	}
}

func TestCovmediaFindNoteIDsByFileID(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteA := covmediaCreateNote(t, svc, "note A")
	noteB := covmediaCreateNote(t, svc, "note B")

	// CreateAttachment sets original_note_id = noteA and an attachment ref.
	rec, _, err := svc.CreateAttachment(ctx, noteA, "shared.png", "image/png", bytes.NewReader(covmediaPNG))
	if err != nil {
		t.Fatal(err)
	}
	// Note B references the same file inline.
	if _, err := svc.DB.Exec(`INSERT INTO files_refs (note_id, file_id, ref_kind) VALUES (?, ?, 'inline')`, noteB, rec.ID); err != nil {
		t.Fatal(err)
	}

	ids, err := svc.FindNoteIDsByFileID(rec.ID)
	if err != nil {
		t.Fatalf("FindNoteIDsByFileID: %v", err)
	}
	// UNION dedupes note A (ref + original_note_id).
	if len(ids) != 2 {
		t.Fatalf("ids = %v, want exactly [A B]", ids)
	}
	seen := map[int64]bool{ids[0]: true, ids[1]: true}
	if !seen[noteA] || !seen[noteB] {
		t.Errorf("ids = %v, want {%d, %d}", ids, noteA, noteB)
	}

	// A file with no refs and no original note yields nothing.
	res, err := svc.DB.Exec(`INSERT INTO files (storage_key, filename, mime_type, size_bytes, ciphertext_sha256, aes_key, aes_nonce)
		VALUES ('orphan-key', 'orphan.bin', 'application/octet-stream', 1, 'sha', x'00', x'00')`)
	if err != nil {
		t.Fatal(err)
	}
	orphanID, _ := res.LastInsertId()
	ids, err = svc.FindNoteIDsByFileID(orphanID)
	if err != nil {
		t.Fatalf("FindNoteIDsByFileID (orphan): %v", err)
	}
	if len(ids) != 0 {
		t.Errorf("orphan file ids = %v, want none", ids)
	}
}

func TestCovmediaEnqueueOCR(t *testing.T) {
	svc, _ := newTestService(t)

	// Nil EnqueueFunc: no-op, must not panic.
	svc.EnqueueOCR(42)

	type call struct {
		pluginID, jobName, payload string
	}
	var calls []call
	svc.EnqueueFunc = func(pluginID, jobName string, payload []byte) (int64, error) {
		calls = append(calls, call{pluginID, jobName, string(payload)})
		return 1, nil
	}
	svc.EnqueueOCR(42)
	if len(calls) != 1 {
		t.Fatalf("expected 1 enqueue call, got %d", len(calls))
	}
	if calls[0].pluginID != "_media" || calls[0].jobName != "ocr_file" || calls[0].payload != `{"file_id":42}` {
		t.Errorf("enqueue call = %+v", calls[0])
	}

	// A failing EnqueueFunc is logged, not propagated (no panic).
	svc.EnqueueFunc = func(pluginID, jobName string, payload []byte) (int64, error) {
		return 0, errors.New("queue full")
	}
	svc.EnqueueOCR(42)
}
