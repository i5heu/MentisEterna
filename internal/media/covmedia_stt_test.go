package media

// Coverage tests for stt.go: RunSTTForFile across cache hit/miss, replica
// fallback, decrypt failures and model errors, plus the STT query helpers.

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

// covmediaFakeSTTer is a scripted llm.STTer.
type covmediaFakeSTTer struct {
	mu    sync.Mutex
	text  string
	err   error
	calls []covmediaSTTCall
}

type covmediaSTTCall struct {
	data     []byte
	filename string
}

func (f *covmediaFakeSTTer) RunSTT(audioData []byte, filename string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, covmediaSTTCall{data: append([]byte(nil), audioData...), filename: filename})
	return f.text, f.err
}

func (f *covmediaFakeSTTer) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// covmediaInsertAudioFile inserts a files row with an explicit MIME type (the
// createFile sniffing path would classify synthetic bytes as text), encrypts
// the plaintext, and caches the ciphertext. It returns the file ID, the
// ciphertext SHA, and the ciphertext bytes (for planting into a fake store).
func covmediaInsertAudioFile(t *testing.T, svc *Service, storageKey, filename, mime string, plaintext []byte) (int64, string, []byte) {
	t.Helper()
	key, err := GenerateFileKey()
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	nonce, err := GenerateBaseNonce()
	if err != nil {
		t.Fatalf("generate nonce: %v", err)
	}

	cipherFile, err := os.CreateTemp(t.TempDir(), "covmedia-stt-*.enc")
	if err != nil {
		t.Fatalf("create cipher file: %v", err)
	}
	cipherSHA, _, _, err := EncryptToFile(bytes.NewReader(plaintext), cipherFile, key, nonce)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	cipherData, err := os.ReadFile(cipherFile.Name())
	if err != nil {
		t.Fatalf("read cipher file: %v", err)
	}
	_ = cipherFile.Close()

	res, err := svc.DB.Exec(
		`INSERT INTO files (storage_key, filename, mime_type, size_bytes, ciphertext_sha256, aes_key, aes_nonce)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		storageKey, filename, mime, int64(len(plaintext)), cipherSHA, key, nonce,
	)
	if err != nil {
		t.Fatalf("insert file: %v", err)
	}
	fileID, _ := res.LastInsertId()

	if err := svc.Cache.Put(fileID, cipherSHA, bytes.NewReader(cipherData)); err != nil {
		t.Fatalf("cache put: %v", err)
	}
	return fileID, cipherSHA, cipherData
}

// covmediaPlantStore puts ciphertext into every endpoint of the fake store.
// Each endpoint gets its own copy so tests can corrupt one replica without
// affecting the others (slices share backing arrays otherwise).
func covmediaPlantStore(store *fakeReplicaStore, svc *Service, storageKey string, cipherData []byte) {
	store.mu.Lock()
	defer store.mu.Unlock()
	for _, ep := range svc.Config.Endpoints {
		store.objects[ep.ID+"/"+storageKey] = append([]byte(nil), cipherData...)
	}
}

func TestCovmediaRunSTTFileNotFound(t *testing.T) {
	svc, _ := newTestService(t)
	_, err := svc.RunSTTForFile(context.Background(), 99999, &covmediaFakeSTTer{})
	if err == nil || !strings.Contains(err.Error(), "stt: load file") {
		t.Errorf("err = %v, want 'stt: load file'", err)
	}
}

func TestCovmediaRunSTTUnsupportedMIME(t *testing.T) {
	svc, _ := newTestService(t)
	fileID, _, _ := covmediaInsertAudioFile(t, svc, "stt-unsupported", "doc.txt", "text/plain", []byte("not audio"))

	fake := &covmediaFakeSTTer{text: "unreachable"}
	res, err := svc.RunSTTForFile(context.Background(), fileID, fake)
	if err != nil {
		t.Fatalf("RunSTTForFile: %v", err)
	}
	if !strings.Contains(res.Error, "unsupported MIME type for STT: text/plain") {
		t.Errorf("result.Error = %q, want unsupported MIME", res.Error)
	}
	if res.Model != "vibevoice-cpp-asr" {
		t.Errorf("model = %q, want default vibevoice-cpp-asr", res.Model)
	}
	if fake.callCount() != 0 {
		t.Errorf("STT model must not be called for unsupported MIME, got %d calls", fake.callCount())
	}
}

// TestCovmediaRunSTTCacheHitSuccess uses non-media plaintext: chunked
// transcription (when ffmpeg is present) fails at the probe/cut stage and
// falls back to exactly one whole-file request — deterministic with or
// without ffmpeg on PATH.
func TestCovmediaRunSTTCacheHitSuccess(t *testing.T) {
	svc, _ := newTestService(t)
	plaintext := []byte("definitely not parseable audio data")
	fileID, _, _ := covmediaInsertAudioFile(t, svc, "stt-ok", "clip.mpeg", "audio/mpeg", plaintext)

	fake := &covmediaFakeSTTer{text: "transcribed words"}
	res, err := svc.RunSTTForFile(context.Background(), fileID, fake)
	if err != nil {
		t.Fatalf("RunSTTForFile: %v", err)
	}
	if res.STTText != "transcribed words" || res.Error != "" {
		t.Errorf("result = %+v", res)
	}
	if res.Model != "vibevoice-cpp-asr" {
		t.Errorf("model = %q", res.Model)
	}
	if fake.callCount() != 1 {
		t.Fatalf("expected exactly 1 whole-file STT call, got %d", fake.callCount())
	}
	fake.mu.Lock()
	call := fake.calls[0]
	fake.mu.Unlock()
	if !bytes.Equal(call.data, plaintext) {
		t.Errorf("STT model got %d bytes, want the %d-byte plaintext", len(call.data), len(plaintext))
	}
	if call.filename != "clip.mpeg" {
		t.Errorf("filename = %q, want clip.mpeg", call.filename)
	}

	stored, err := svc.GetSTTResult(fileID)
	if err != nil {
		t.Fatalf("GetSTTResult: %v", err)
	}
	if stored.STTText != "transcribed words" || stored.Error != "" {
		t.Errorf("stored = %+v", stored)
	}
}

func TestCovmediaRunSTTCacheDecryptFailure(t *testing.T) {
	svc, _ := newTestService(t)
	fileID, cipherSHA, _ := covmediaInsertAudioFile(t, svc, "stt-corrupt", "clip.mpeg", "audio/mpeg", []byte("audio"))

	cachePath := svc.Cache.PathFor(fileID, cipherSHA)
	if err := os.WriteFile(cachePath, []byte("garbage ciphertext"), 0o600); err != nil {
		t.Fatal(err)
	}

	fake := &covmediaFakeSTTer{text: "unreachable"}
	res, err := svc.RunSTTForFile(context.Background(), fileID, fake)
	if err != nil {
		t.Fatalf("RunSTTForFile: %v", err)
	}
	if !strings.Contains(res.Error, "decrypt") {
		t.Errorf("result.Error = %q, want decrypt failure", res.Error)
	}
	if fake.callCount() != 0 {
		t.Error("STT model must not be called when decryption fails")
	}
	stored, err := svc.GetSTTResult(fileID)
	if err != nil {
		t.Fatalf("GetSTTResult: %v", err)
	}
	if !strings.Contains(stored.Error, "decrypt") {
		t.Errorf("stored.Error = %q", stored.Error)
	}
}

func TestCovmediaRunSTTReplicaFallback(t *testing.T) {
	svc, store := newTestService(t)
	plaintext := []byte("replica audio bytes")
	fileID, cipherSHA, cipherData := covmediaInsertAudioFile(t, svc, "stt-replica", "clip.mpeg", "audio/mpeg", plaintext)
	covmediaPlantStore(store, svc, "stt-replica", cipherData)

	// Force the replica path.
	if err := svc.Cache.Delete(fileID, cipherSHA); err != nil {
		t.Fatal(err)
	}

	fake := &covmediaFakeSTTer{text: "from replica"}
	res, err := svc.RunSTTForFile(context.Background(), fileID, fake)
	if err != nil {
		t.Fatalf("RunSTTForFile: %v", err)
	}
	if res.STTText != "from replica" {
		t.Errorf("result = %+v", res)
	}
	if _, err := os.Stat(svc.Cache.PathFor(fileID, cipherSHA)); err != nil {
		t.Errorf("cache not repopulated after replica fetch: %v", err)
	}
}

func TestCovmediaRunSTTNoReplicaAvailable(t *testing.T) {
	svc, _ := newTestService(t)
	fileID, cipherSHA, _ := covmediaInsertAudioFile(t, svc, "stt-nowhere", "clip.mpeg", "audio/mpeg", []byte("audio"))
	if err := svc.Cache.Delete(fileID, cipherSHA); err != nil {
		t.Fatal(err)
	}
	// Nothing planted in the fake store: every replica Get fails.

	fake := &covmediaFakeSTTer{}
	res, err := svc.RunSTTForFile(context.Background(), fileID, fake)
	if err != nil {
		t.Fatalf("RunSTTForFile: %v", err)
	}
	if !strings.Contains(res.Error, "unavailable from any replica") {
		t.Errorf("result.Error = %q, want unavailable", res.Error)
	}
	if fake.callCount() != 0 {
		t.Error("STT model must not be called when no replica is available")
	}
}

func TestCovmediaRunSTTModelError(t *testing.T) {
	svc, _ := newTestService(t)
	fileID, _, _ := covmediaInsertAudioFile(t, svc, "stt-model-err", "clip.mpeg", "audio/mpeg", []byte("audio"))

	fake := &covmediaFakeSTTer{err: errors.New("stt exploded")}
	res, err := svc.RunSTTForFile(context.Background(), fileID, fake)
	if err != nil {
		t.Fatalf("RunSTTForFile: %v", err)
	}
	if !strings.Contains(res.Error, "model error") || !strings.Contains(res.Error, "stt exploded") {
		t.Errorf("result.Error = %q, want model error", res.Error)
	}
	stored, err := svc.GetSTTResult(fileID)
	if err != nil {
		t.Fatalf("GetSTTResult: %v", err)
	}
	if !strings.Contains(stored.Error, "stt exploded") {
		t.Errorf("stored.Error = %q", stored.Error)
	}
	if stored.STTText != "" {
		t.Errorf("stored.STTText = %q, want empty on error", stored.STTText)
	}
}

func TestCovmediaGetSTTResultNotFound(t *testing.T) {
	svc, _ := newTestService(t)
	if _, err := svc.GetSTTResult(99999); err == nil {
		t.Error("expected error for non-existent STT result")
	}
}

func TestCovmediaSaveSTTResultUpsert(t *testing.T) {
	svc, _ := newTestService(t)
	fileID, _, _ := covmediaInsertAudioFile(t, svc, "stt-upsert", "clip.mpeg", "audio/mpeg", []byte("audio"))

	if _, err := svc.saveSTTResult(fileID, "first pass", "model-v1"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.saveSTTResult(fileID, "second pass", "model-v2"); err != nil {
		t.Fatal(err)
	}
	got, err := svc.GetSTTResult(fileID)
	if err != nil {
		t.Fatal(err)
	}
	if got.STTText != "second pass" || got.Model != "model-v2" {
		t.Errorf("got = %+v, want second pass / model-v2", got)
	}
	var count int
	if err := svc.DB.QueryRow(`SELECT COUNT(*) FROM files_stt WHERE file_id = ?`, fileID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("expected 1 row after upsert, got %d", count)
	}
}

func TestCovmediaGetSTTTextForNoteFiles(t *testing.T) {
	svc, _ := newTestService(t)
	noteID := covmediaCreateNote(t, svc, "note A")
	otherNoteID := covmediaCreateNote(t, svc, "note B")

	// Files referenced by note A via inline refs (direct inserts keep the
	// MIME explicit; refs are what the aggregate query joins on).
	mkFile := func(key string) int64 {
		id, _, _ := covmediaInsertAudioFile(t, svc, key, key+".mpeg", "audio/mpeg", []byte("audio"))
		if _, err := svc.DB.Exec(`INSERT INTO files_refs (note_id, file_id, ref_kind) VALUES (?, ?, 'inline')`, noteID, id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	f1 := mkFile("stt-agg-1")
	f2 := mkFile("stt-agg-2")
	f3 := mkFile("stt-agg-3") // will hold an error
	f4 := mkFile("stt-agg-4") // will hold empty text

	otherFile, _, _ := covmediaInsertAudioFile(t, svc, "stt-agg-other", "other.mpeg", "audio/mpeg", []byte("audio"))
	if _, err := svc.DB.Exec(`INSERT INTO files_refs (note_id, file_id, ref_kind) VALUES (?, ?, 'inline')`, otherNoteID, otherFile); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.saveSTTResult(f1, "stt one", "m"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.saveSTTResult(f2, "stt two", "m"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.saveSTTError(f3, "m", errors.New("stt failed")); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.saveSTTResult(f4, "", "m"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.saveSTTResult(otherFile, "other note text", "m"); err != nil {
		t.Fatal(err)
	}

	got, err := svc.GetSTTTextForNoteFiles(noteID)
	if err != nil {
		t.Fatalf("GetSTTTextForNoteFiles: %v", err)
	}
	parts := strings.Split(got, "\n")
	if len(parts) != 2 {
		t.Fatalf("got %q, want exactly the two usable texts", got)
	}
	seen := map[string]bool{parts[0]: true, parts[1]: true}
	if !seen["stt one"] || !seen["stt two"] {
		t.Errorf("got %q, want {stt one, stt two}", got)
	}

	emptyNoteID := covmediaCreateNote(t, svc, "empty note")
	got, err = svc.GetSTTTextForNoteFiles(emptyNoteID)
	if err != nil {
		t.Fatalf("GetSTTTextForNoteFiles (empty): %v", err)
	}
	if got != "" {
		t.Errorf("got %q, want empty string", got)
	}
}

func TestCovmediaSaveSTTErrorPreservesLastGoodText(t *testing.T) {
	svc, _ := newTestService(t)
	noteID := covmediaCreateNote(t, svc, "preserved STT note")
	fileID, _, _ := covmediaInsertAudioFile(t, svc, "preserved-stt", "clip.mpeg", "audio/mpeg", []byte("audio"))
	if _, err := svc.DB.Exec(`INSERT INTO files_refs (note_id, file_id, ref_kind) VALUES (?, ?, 'attachment')`, noteID, fileID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.saveSTTResult(fileID, "last good transcript", "model-v1"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.saveSTTError(fileID, "model-v2", errors.New("temporary failure")); err != nil {
		t.Fatal(err)
	}

	got, err := svc.GetSTTResult(fileID)
	if err != nil {
		t.Fatal(err)
	}
	if got.STTText != "last good transcript" || got.Error == "" {
		t.Fatalf("stored result = %+v, want preserved text and error", got)
	}
	text, err := svc.GetSTTTextForNoteFiles(noteID)
	if err != nil {
		t.Fatal(err)
	}
	if text != "last good transcript" {
		t.Fatalf("aggregate text = %q, want preserved text", text)
	}
}

func TestCovmediaEnqueueSTT(t *testing.T) {
	svc, _ := newTestService(t)

	// Nil EnqueueFunc: no-op, must not panic.
	svc.EnqueueSTT(42)

	type call struct {
		pluginID, jobName, payload string
	}
	var calls []call
	svc.EnqueueFunc = func(pluginID, jobName string, payload []byte) (int64, error) {
		calls = append(calls, call{pluginID, jobName, string(payload)})
		return 1, nil
	}
	svc.EnqueueSTT(42)
	if len(calls) != 1 {
		t.Fatalf("expected 1 enqueue call, got %d", len(calls))
	}
	if calls[0].pluginID != "_media" || calls[0].jobName != "stt_file" || calls[0].payload != `{"file_id":42}` {
		t.Errorf("enqueue call = %+v", calls[0])
	}

	svc.EnqueueFunc = func(pluginID, jobName string, payload []byte) (int64, error) {
		return 0, errors.New("queue full")
	}
	svc.EnqueueSTT(42)
}

func TestCovmediaSTTMIMETypeList(t *testing.T) {
	want := "'audio/mpeg','audio/mp3','audio/wav','audio/wave','audio/x-wav','audio/ogg','audio/mp4','audio/m4a','audio/webm','audio/flac','audio/aac'"
	if got := STTMIMETypeList(); got != want {
		t.Errorf("STTMIMETypeList() = %q, want %q", got, want)
	}
}

func TestCovmediaIsSTTable(t *testing.T) {
	for _, mime := range []string{
		"audio/mpeg", "audio/mp3", "audio/wav", "audio/wave", "audio/x-wav",
		"audio/ogg", "audio/mp4", "audio/m4a", "audio/webm", "audio/flac", "audio/aac",
	} {
		if !IsSTTable(mime) {
			t.Errorf("IsSTTable(%q) = false, want true", mime)
		}
	}
	for _, mime := range []string{"video/mp4", "text/plain", "image/png", "audio/aiff", ""} {
		if IsSTTable(mime) {
			t.Errorf("IsSTTable(%q) = true, want false", mime)
		}
	}
}

// TestCovmediaRunSTTRealClient covers the *llm.STTClient model-name branch and
// the multipart HTTP round trip against a stubbed transcription endpoint.
func TestCovmediaRunSTTRealClient(t *testing.T) {
	oldStop := config.Get().LLM.StopBackendOnIdle
	config.Get().LLM.StopBackendOnIdle = false
	t.Cleanup(func() { config.Get().LLM.StopBackendOnIdle = oldStop })

	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/v1/audio/transcriptions") {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"text":"hello from stt server"}`)
	}))
	defer server.Close()

	svc, _ := newTestService(t)
	fileID, _, _ := covmediaInsertAudioFile(t, svc, "stt-real", "clip.mpeg", "audio/mpeg", []byte("not parseable audio"))

	client := llm.NewSTTClient(server.URL, "whisper-test", "")
	res, err := svc.RunSTTForFile(context.Background(), fileID, client)
	if err != nil {
		t.Fatalf("RunSTTForFile: %v", err)
	}
	if res.Model != "whisper-test" {
		t.Errorf("model = %q, want the STTClient's model name", res.Model)
	}
	if res.STTText != "hello from stt server" {
		t.Errorf("STTText = %q, want server response", res.STTText)
	}
	if requests != 1 {
		t.Errorf("expected 1 HTTP request to the STT backend, got %d", requests)
	}
}
