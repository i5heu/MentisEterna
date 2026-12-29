package server

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/backup"
	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/internal/llm"
	"github.com/i5heu/MentisEterna/internal/media"
)

// Task-bridge tests for tasks.go: the job task handlers (VSS indexing,
// title generation, backup/purge, OCR/STT + their embeddings, auto tags)
// and the enqueue helpers. All backends are stubs or in-memory fakes.

// covnotesStubGenerator is a controllable llm.Generator (title client).
type covnotesStubGenerator struct {
	title string
	err   error
	calls int
}

func (g *covnotesStubGenerator) GenerateTitle(string) (string, error) {
	g.calls++
	return g.title, g.err
}

// covnotesBackupStore is an in-memory media.ReplicaStore with injectable
// failures, used for the backup/purge task tests.
type covnotesBackupStore struct {
	objects map[string][]byte
	putErr  error
	listErr error
}

func newCovnotesBackupStore() *covnotesBackupStore {
	return &covnotesBackupStore{objects: make(map[string][]byte)}
}

func (f *covnotesBackupStore) Put(_ context.Context, ep media.EndpointConfig, key string, src io.Reader, _ int64) (string, error) {
	if f.putErr != nil {
		return "", f.putErr
	}
	data, _ := io.ReadAll(src)
	f.objects[ep.ID+"/"+key] = data
	return "etag", nil
}

func (f *covnotesBackupStore) Get(_ context.Context, ep media.EndpointConfig, key string) (io.ReadCloser, error) {
	data, ok := f.objects[ep.ID+"/"+key]
	if !ok {
		return nil, fmt.Errorf("not found")
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (f *covnotesBackupStore) Delete(_ context.Context, ep media.EndpointConfig, key string) error {
	delete(f.objects, ep.ID+"/"+key)
	return nil
}

func (f *covnotesBackupStore) List(_ context.Context, ep media.EndpointConfig, prefix string) ([]string, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	var keys []string
	full := ep.ID + "/" + prefix
	for k := range f.objects {
		if strings.HasPrefix(k, full) {
			keys = append(keys, strings.TrimPrefix(k, ep.ID+"/"))
		}
	}
	return keys, nil
}

func (f *covnotesBackupStore) ListObjects(_ context.Context, ep media.EndpointConfig, prefix string) ([]media.S3ObjectInfo, error) {
	keys, err := f.List(context.Background(), ep, prefix)
	if err != nil {
		return nil, err
	}
	out := make([]media.S3ObjectInfo, 0, len(keys))
	for _, k := range keys {
		out = append(out, media.S3ObjectInfo{Key: k, Size: int64(len(f.objects[ep.ID+"/"+k]))})
	}
	return out, nil
}

// covnotesWireMedia attaches a media service backed by the shared fake
// store to a server (the pattern Start() uses, minus the job wiring).
func covnotesWireMedia(t *testing.T, s *Server) *media.Service {
	t.Helper()
	cfg := media.Config{
		CacheDir: filepath.Join(t.TempDir(), "media-cache"),
		Endpoints: []media.EndpointConfig{
			{ID: "primary", Bucket: "test", Endpoint: "http://localhost:9000", AccessKeyID: "k", SecretAccessKey: "s", Region: "us-east-1", ForcePathStyle: true},
		},
	}
	svc := media.NewService(s.db, cfg)
	svc.Store = newFakeMediaStore() // existing in-package fake (files_test.go)
	s.mediaService = svc
	return svc
}

// covnotesJobRunCount counts planned/running runs of a job definition.
func covnotesJobRunCount(t *testing.T, s *Server, jobName string) int {
	t.Helper()
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM job_runs jr JOIN job_definitions jd ON jd.id = jr.job_id WHERE jd.name = ?`, jobName).Scan(&count); err != nil {
		t.Fatalf("count job runs: %v", err)
	}
	return count
}

func TestCovnotesSyncEmbeddingTask(t *testing.T) {
	// Why: syncEmbeddingTask re-indexes a note's chunks; every payload
	// guard must fail cleanly and a deleted note must skip, not error.
	cases := map[string]struct {
		payload    string
		noLLM      bool
		wantErr    string
		wantResult string
	}{
		"no embedding client":   {`{"note_id":1}`, true, "no embedding client", ""},
		"invalid JSON payload":  {`{bad`, false, "invalid payload", ""},
		"zero note id":          {`{"note_id":0}`, false, "invalid note_id", ""},
		"negative note id":      {`{"note_id":-3}`, false, "invalid note_id", ""},
		"missing note id field": {`{}`, false, "invalid note_id", ""},
	}
	for name, tc := range cases {
		// Why: each row pins one payload-validation branch of the task.
		t.Run(name, func(t *testing.T) {
			s := newTestServerWithEmbedder(t)
			if tc.noLLM {
				s.llm = nil
			}
			_, err := s.syncEmbeddingTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(tc.payload)})
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.wantErr)
			}
		})
	}

	// Missing note → skip message, no error.
	s := newTestServerWithEmbedder(t)
	result, err := s.syncEmbeddingTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(`{"note_id":999999}`)})
	if err != nil {
		t.Fatalf("missing note: %v", err)
	}
	if result != "Skipped note 999999: deleted before indexing" {
		t.Fatalf("result = %q, want the skip message", result)
	}

	// Success → chunks indexed and reported.
	n := helperCreateNoteRaw(t, s, `{"title":"Idx","body":"first para\n\nsecond para"}`)
	result, err = s.syncEmbeddingTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(fmt.Sprintf(`{"note_id":%d}`, n.ID))})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if !strings.HasPrefix(result, fmt.Sprintf("Indexed note %d (", n.ID)) {
		t.Fatalf("result = %q, want the indexed message", result)
	}
	// The chunks are actually queryable.
	var chunks int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM note_search_chunks WHERE note_id = ?`, n.ID).Scan(&chunks); err != nil {
		t.Fatalf("count chunks: %v", err)
	}
	if chunks < 2 { // title chunk + at least one body chunk
		t.Fatalf("indexed chunks = %d, want >= 2", chunks)
	}
}

func TestCovnotesGenerateTitleForNote(t *testing.T) {
	// Why: title generation writes to the notes table and notifies; the
	// empty/long/error branches must not corrupt the stored title.
	s := newTestServer(t)
	n := helperCreateNoteRaw(t, s, `{"title":"Original","body":"b"}`)

	// No client configured → error.
	if _, err := s.generateTitleForNote(s.db.DB, n.ID, "body"); err == nil {
		t.Fatal("no title client must error")
	}

	gen := &covnotesStubGenerator{}
	s.titleClient = gen

	// Generator error → wrapped error, title untouched.
	gen.err = errors.New("model down")
	if _, err := s.generateTitleForNote(s.db.DB, n.ID, "body"); err == nil || !strings.Contains(err.Error(), "model down") {
		t.Fatalf("generator error = %v, want wrapped cause", err)
	}
	var title string
	if err := s.db.QueryRow(`SELECT title FROM notes WHERE id = ?`, n.ID).Scan(&title); err != nil {
		t.Fatalf("load title: %v", err)
	}
	if title != "Original" {
		t.Fatalf("title changed on error: %q", title)
	}

	// Empty generated title → ("", nil), title untouched.
	gen.err = nil
	gen.title = "   "
	got, err := s.generateTitleForNote(s.db.DB, n.ID, "body")
	if err != nil || got != "" {
		t.Fatalf("empty title = (%q, %v), want (\"\", nil)", got, err)
	}

	// Long title is truncated to 60 bytes.
	gen.title = strings.Repeat("a", 100)
	got, err = s.generateTitleForNote(s.db.DB, n.ID, "body")
	if err != nil {
		t.Fatalf("long title: %v", err)
	}
	if len(got) != 60 {
		t.Fatalf("truncated title length = %d, want 60", len(got))
	}
	if err := s.db.QueryRow(`SELECT title FROM notes WHERE id = ?`, n.ID).Scan(&title); err != nil {
		t.Fatalf("load title: %v", err)
	}
	if title != got {
		t.Fatalf("stored title = %q, want the generated %q", title, got)
	}

	// Normal title persists and is returned.
	gen.title = "  Generated Title  "
	got, err = s.generateTitleForNote(s.db.DB, n.ID, "body")
	if err != nil {
		t.Fatalf("normal title: %v", err)
	}
	if got != "Generated Title" {
		t.Fatalf("title = %q, want trimmed %q", got, "Generated Title")
	}
}

func TestCovnotesGenerateTitleTask(t *testing.T) {
	// Why: generateTitleTask is the job entry point; its result messages
	// are what the job log and UI show.
	s := newTestServer(t)
	n := helperCreateNoteRaw(t, s, `{"title":"Original","body":"b"}`)

	// No client → error.
	if _, err := s.generateTitleTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(`{"note_id":1,"body":"b"}`)}); err == nil {
		t.Fatal("no title client must error")
	}

	gen := &covnotesStubGenerator{title: "Task Title"}
	s.titleClient = gen

	// Invalid payload → error.
	if _, err := s.generateTitleTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(`{bad`)}); err == nil {
		t.Fatal("invalid payload must error")
	}

	// Empty generated title → keep-Untitled message.
	gen.title = ""
	result, err := s.generateTitleTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(fmt.Sprintf(`{"note_id":%d,"body":"b"}`, n.ID))})
	if err != nil {
		t.Fatalf("empty title task: %v", err)
	}
	if result != "Empty title generated, keeping Untitled" {
		t.Fatalf("result = %q, want the keep-Untitled message", result)
	}

	// Success → message names the note and title.
	gen.title = "Task Title"
	result, err = s.generateTitleTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(fmt.Sprintf(`{"note_id":%d,"body":"b"}`, n.ID))})
	if err != nil {
		t.Fatalf("task: %v", err)
	}
	want := fmt.Sprintf("Generated title for note %d: %q", n.ID, "Task Title")
	if result != want {
		t.Fatalf("result = %q, want %q", result, want)
	}
}

func TestCovnotesBackupTask(t *testing.T) {
	// Why: backupTask wraps the backup service for the job system; the
	// not-configured and upload-failure branches must surface as errors.
	// Not configured → error.
	s := newTestServer(t)
	if _, err := s.backupTask(context.Background(), &jobs.RunContext{DB: s.db.DB}); err == nil {
		t.Fatal("no backup service must error")
	}

	// Success against a file-backed DB + in-memory store.
	d, err := db.Open(filepath.Join(t.TempDir(), "backup-task.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	store := newCovnotesBackupStore()
	endpoints := []media.EndpointConfig{
		{ID: "primary", Bucket: "test", Endpoint: "http://localhost:9000", AccessKeyID: "k", SecretAccessKey: "s", Region: "us-east-1", ForcePathStyle: true},
	}
	svc := backup.NewService(d.DB, store, endpoints, bytes.Repeat([]byte{7}, 32))
	s2 := &Server{db: d, backupService: svc}

	result, err := s2.backupTask(context.Background(), &jobs.RunContext{DB: d.DB})
	if err != nil {
		t.Fatalf("backupTask: %v", err)
	}
	if !strings.HasPrefix(result, "Backup uploaded to backups/") {
		t.Fatalf("result = %q, want the uploaded message", result)
	}
	// The encrypted bundle actually landed in the store.
	if len(store.objects) != 1 {
		t.Fatalf("store holds %d objects, want 1", len(store.objects))
	}

	// All uploads fail → wrapped error.
	store.putErr = errors.New("s3 unreachable")
	if _, err := s2.backupTask(context.Background(), &jobs.RunContext{DB: d.DB}); err == nil || !strings.Contains(err.Error(), "backup:") {
		t.Fatalf("failing upload error = %v, want wrapped backup error", err)
	}
}

func TestCovnotesPurgeTask(t *testing.T) {
	// Why: purgeTask wraps retention cleanup; it must report the summary
	// and surface the not-configured error.
	s := newTestServer(t)
	if _, err := s.purgeTask(context.Background(), &jobs.RunContext{DB: s.db.DB}); err == nil {
		t.Fatal("no backup service must error")
	}

	store := newCovnotesBackupStore()
	endpoints := []media.EndpointConfig{
		{ID: "primary", Bucket: "test", Endpoint: "http://localhost:9000", AccessKeyID: "k", SecretAccessKey: "s", Region: "us-east-1", ForcePathStyle: true},
	}
	svc := backup.NewService(nil, store, endpoints, bytes.Repeat([]byte{7}, 32)) // Purge needs no DB
	s2 := &Server{backupService: svc}

	// Empty store → summary reports zero found/deleted.
	result, err := s2.purgeTask(context.Background(), &jobs.RunContext{})
	if err != nil {
		t.Fatalf("purgeTask: %v", err)
	}
	if !strings.Contains(result, "Retention purge:") || !strings.Contains(result, "0 found, 0 deleted") {
		t.Fatalf("result = %q, want the empty-store summary", result)
	}

	// A list failure is reported in the summary (not a task error).
	store.listErr = errors.New("list denied")
	result, err = s2.purgeTask(context.Background(), &jobs.RunContext{})
	if err != nil {
		t.Fatalf("purgeTask with list error: %v", err)
	}
	if !strings.Contains(result, "list error") {
		t.Fatalf("result = %q, want the list-error summary", result)
	}
}

func TestCovnotesOCRFileTask(t *testing.T) {
	// Why: ocrFileTask bridges the job system to the media OCR pipeline;
	// configuration guards, payload validation, and result handling all
	// matter for the job log.
	s := newTestServer(t)

	// Neither client nor media service → error.
	if _, err := s.ocrFileTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(`{"file_id":1}`)}); err == nil {
		t.Fatal("unconfigured OCR must error")
	}

	svc := covnotesWireMedia(t, s)
	s.ocrClient = mockOCR{text: "hello ocr world"} // existing mock (ingest_test.go)
	n := helperCreateNoteRaw(t, s, `{"title":"N","body":"b"}`)

	// Invalid payload → error.
	if _, err := s.ocrFileTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(`{bad`)}); err == nil {
		t.Fatal("invalid payload must error")
	}

	// Unknown file → error from the media layer.
	if _, err := s.ocrFileTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(`{"file_id":999999}`)}); err == nil {
		t.Fatal("unknown file must error")
	}

	// Plain text is extracted directly and persisted without calling OCR.
	textRec, _, err := svc.CreateAttachment(context.Background(), n.ID, "notes.txt", "text/plain", strings.NewReader("plain text content"))
	if err != nil {
		t.Fatalf("create text attachment: %v", err)
	}
	result, err := s.ocrFileTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(fmt.Sprintf(`{"file_id":%d}`, textRec.ID))})
	if err != nil {
		t.Fatalf("text extraction: %v", err)
	}
	wantTextResult := fmt.Sprintf("OCR for file %d completed: %d chars", textRec.ID, len("plain text content"))
	if result != wantTextResult {
		t.Fatalf("result = %q, want %q", result, wantTextResult)
	}
	var extracted string
	if err := s.db.QueryRow(`SELECT ocr_text FROM files_ocr WHERE file_id = ?`, textRec.ID).Scan(&extracted); err != nil {
		t.Fatalf("load extracted text: %v", err)
	}
	if extracted != "plain text content" {
		t.Fatalf("extracted text = %q", extracted)
	}

	// Image file → success message with the char count; result persisted.
	imgRec, _, err := svc.CreateAttachment(context.Background(), n.ID, "scan.png", "image/png", bytes.NewReader(fakePNG()))
	if err != nil {
		t.Fatalf("create image attachment: %v", err)
	}
	result, err = s.ocrFileTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(fmt.Sprintf(`{"file_id":%d}`, imgRec.ID))})
	if err != nil {
		t.Fatalf("image OCR: %v", err)
	}
	want := fmt.Sprintf("OCR for file %d completed: %d chars", imgRec.ID, len("hello ocr world"))
	if result != want {
		t.Fatalf("result = %q, want %q", result, want)
	}
	var ocrText string
	if err := s.db.QueryRow(`SELECT ocr_text FROM files_ocr WHERE file_id = ?`, imgRec.ID).Scan(&ocrText); err != nil {
		t.Fatalf("load files_ocr: %v", err)
	}
	if ocrText != "hello ocr world" {
		t.Fatalf("stored ocr_text = %q", ocrText)
	}

	// Model failure → persisted as an error RESULT (nil task error) so the
	// reindex UI can see and retry it; the task reports "completed with error".
	s.ocrClient = mockOCR{err: errors.New("vision model down")}
	result, err = s.ocrFileTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(fmt.Sprintf(`{"file_id":%d}`, imgRec.ID))})
	if err != nil {
		t.Fatalf("model failure must not error the task, got %v", err)
	}
	if !strings.Contains(result, "completed with error") {
		t.Fatalf("result = %q, want the completed-with-error message", result)
	}
	var errMsg string
	if err := s.db.QueryRow(`SELECT COALESCE(error, '') FROM files_ocr WHERE file_id = ?`, imgRec.ID).Scan(&errMsg); err != nil {
		t.Fatalf("load files_ocr error: %v", err)
	}
	if !strings.Contains(errMsg, "vision model down") {
		t.Fatalf("persisted error = %q, want the model failure recorded", errMsg)
	}
}

func TestCovnotesOCRFileTaskKeepsLargeTextOutOfJobPayload(t *testing.T) {
	s := newTestServerWithEmbedder(t)
	svc := covnotesWireMedia(t, s)
	if err := s.jobManager.RegisterAdHoc("_system", []jobs.CronJob{
		{Name: "sync_ocr_embedding", Task: s.syncOCREmbeddingTask},
	}); err != nil {
		t.Fatalf("register embedding job: %v", err)
	}
	note := helperCreateNoteRaw(t, s, `{"title":"Large","body":"b"}`)
	text := strings.Repeat("private-text-", media.MaxExtractedTextBytes/len("private-text-")+1)
	rec, _, err := svc.CreateAttachment(context.Background(), note.ID, "large.txt", "text/plain", strings.NewReader(text))
	if err != nil {
		t.Fatalf("create large attachment: %v", err)
	}
	if _, err := s.ocrFileTask(context.Background(), &jobs.RunContext{
		DB: s.db.DB, Payload: []byte(fmt.Sprintf(`{"file_id":%d}`, rec.ID)),
	}); err != nil {
		t.Fatalf("ocrFileTask: %v", err)
	}

	var payload string
	if err := s.db.QueryRow(`SELECT jr.payload FROM job_runs jr JOIN job_definitions jd ON jd.id = jr.job_id WHERE jd.name = 'sync_ocr_embedding'`).Scan(&payload); err != nil {
		t.Fatalf("load job payload: %v", err)
	}
	if payload != fmt.Sprintf(`{"file_id":%d}`, rec.ID) || strings.Contains(payload, "private-text") {
		t.Fatalf("payload = %q, want only the file id", payload)
	}
	var stored string
	if err := s.db.QueryRow(`SELECT ocr_text FROM files_ocr WHERE file_id = ?`, rec.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if len(stored) != media.MaxExtractedTextBytes {
		t.Fatalf("stored text length = %d, want cap %d", len(stored), media.MaxExtractedTextBytes)
	}
}

func TestCovnotesSTTFileTask(t *testing.T) {
	// Why: sttFileTask mirrors ocrFileTask for audio; the same guards
	// plus the unsupported-MIME result path must behave.
	s := newTestServer(t)
	if _, err := s.sttFileTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(`{"file_id":1}`)}); err == nil {
		t.Fatal("unconfigured STT must error")
	}

	svc := covnotesWireMedia(t, s)
	s.sttClient = mockSTT{text: "transcribed words"} // existing mock (ingest_test.go)
	n := helperCreateNoteRaw(t, s, `{"title":"N","body":"b"}`)

	// Invalid payload → error.
	if _, err := s.sttFileTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(`{bad`)}); err == nil {
		t.Fatal("invalid payload must error")
	}

	// Non-audio file → result.Error → "completed with error".
	textRec, _, err := svc.CreateAttachment(context.Background(), n.ID, "notes.txt", "text/plain", strings.NewReader("plain text content"))
	if err != nil {
		t.Fatalf("create text attachment: %v", err)
	}
	result, err := s.sttFileTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(fmt.Sprintf(`{"file_id":%d}`, textRec.ID))})
	if err != nil {
		t.Fatalf("non-audio STT: %v", err)
	}
	if !strings.Contains(result, "completed with error") {
		t.Fatalf("result = %q, want the completed-with-error message", result)
	}

	// Audio file (M4A content sniffs as audio/mp4) → success.
	audioRec, _, err := svc.CreateAttachment(context.Background(), n.ID, "rec.m4a", "audio/mp4", bytes.NewReader(fakeM4A()))
	if err != nil {
		t.Fatalf("create audio attachment: %v", err)
	}
	result, err = s.sttFileTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(fmt.Sprintf(`{"file_id":%d}`, audioRec.ID))})
	if err != nil {
		t.Fatalf("audio STT: %v", err)
	}
	want := fmt.Sprintf("STT for file %d completed: %d chars", audioRec.ID, len("transcribed words"))
	if result != want {
		t.Fatalf("result = %q, want %q", result, want)
	}
	var sttText string
	if err := s.db.QueryRow(`SELECT stt_text FROM files_stt WHERE file_id = ?`, audioRec.ID).Scan(&sttText); err != nil {
		t.Fatalf("load files_stt: %v", err)
	}
	if sttText != "transcribed words" {
		t.Fatalf("stored stt_text = %q", sttText)
	}

	// Model failure → persisted as an error RESULT (nil task error).
	s.sttClient = mockSTT{err: errors.New("asr down")}
	result, err = s.sttFileTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(fmt.Sprintf(`{"file_id":%d}`, audioRec.ID))})
	if err != nil {
		t.Fatalf("model failure must not error the task, got %v", err)
	}
	if !strings.Contains(result, "completed with error") {
		t.Fatalf("result = %q, want the completed-with-error message", result)
	}
	var errMsg string
	if err := s.db.QueryRow(`SELECT COALESCE(error, '') FROM files_stt WHERE file_id = ?`, audioRec.ID).Scan(&errMsg); err != nil {
		t.Fatalf("load files_stt error: %v", err)
	}
	if !strings.Contains(errMsg, "asr down") {
		t.Fatalf("persisted error = %q, want the model failure recorded", errMsg)
	}
}

func TestCovnotesSyncOCREmbeddingTask(t *testing.T) {
	s := newTestServer(t)
	s.llm = newMockEmbedder()
	if !s.db.VSSAvailable() {
		t.Skip("sqlite-vec extension not available")
	}
	seed := func(name, text string) int64 {
		t.Helper()
		fileID := covinfraInsertFileRowFull(t, s, name, "image/png", false)
		if _, err := s.db.Exec(`INSERT INTO files_ocr (file_id, ocr_text, model) VALUES (?, ?, 'test')`, fileID, text); err != nil {
			t.Fatalf("seed OCR text: %v", err)
		}
		return fileID
	}
	payload := func(fileID int64) []byte {
		return []byte(fmt.Sprintf(`{"file_id":%d}`, fileID))
	}

	sNoLLM := newTestServer(t)
	if _, err := sNoLLM.syncOCREmbeddingTask(context.Background(), &jobs.RunContext{DB: sNoLLM.db.DB, Payload: []byte(`{"file_id":1}`)}); err == nil {
		t.Fatal("no embedding client must error")
	}
	if _, err := s.syncOCREmbeddingTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(`{bad`)}); err == nil {
		t.Fatal("invalid payload must error")
	}
	if _, err := s.syncOCREmbeddingTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(`{"file_id":0}`)}); err == nil {
		t.Fatal("invalid file id must error")
	}

	emptyID := seed("empty.png", "")
	result, err := s.syncOCREmbeddingTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: payload(emptyID)})
	if err != nil {
		t.Fatalf("empty text: %v", err)
	}
	if result != fmt.Sprintf("Skipped embedding for file %d: empty OCR text", emptyID) {
		t.Fatalf("result = %q, want the skip message", result)
	}

	fileID := seed("success.png", "some ocr text")
	// A legacy/stale text field is ignored; the current database row wins.
	stalePayload := []byte(fmt.Sprintf(`{"file_id":%d,"ocr_text":"stale payload text"}`, fileID))
	result, err = s.syncOCREmbeddingTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: stalePayload})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if result != fmt.Sprintf("Indexed OCR for file %d (%d chars)", fileID, len("some ocr text")) {
		t.Fatalf("result = %q", result)
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM vss_files_ocr WHERE rowid = ?`, fileID).Scan(&count); err != nil {
		t.Fatalf("count vectors: %v", err)
	}
	if count != 1 {
		t.Fatalf("vss_files_ocr rows = %d, want 1", count)
	}

	if _, err := s.db.Exec(`UPDATE files_ocr SET ocr_text = 'new text' WHERE file_id = ?`, fileID); err != nil {
		t.Fatal(err)
	}
	result, err = s.syncOCREmbeddingTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: payload(fileID)})
	if err != nil {
		t.Fatalf("re-sync: %v", err)
	}
	if result != fmt.Sprintf("Indexed OCR for file %d (%d chars)", fileID, len("new text")) {
		t.Fatalf("re-sync result = %q", result)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM vss_files_ocr WHERE rowid = ?`, fileID).Scan(&count); err != nil {
		t.Fatalf("count after re-sync: %v", err)
	}
	if count != 1 {
		t.Fatalf("rows after re-sync = %d, want 1 (replace semantics)", count)
	}

	failureID := seed("failure.png", "x")
	s.llm = covnotesFailEmbedder{err: errors.New("embed down")}
	if _, err := s.syncOCREmbeddingTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: payload(failureID)}); err == nil || !strings.Contains(err.Error(), "generate OCR embedding") {
		t.Fatalf("embed failure error = %v, want wrapped generate error", err)
	}
}

func TestCovnotesSyncSTTEmbeddingTask(t *testing.T) {
	s := newTestServer(t)
	s.llm = newMockEmbedder()
	if !s.db.VSSAvailable() {
		t.Skip("sqlite-vec extension not available")
	}
	seed := func(name, text string) int64 {
		t.Helper()
		fileID := covinfraInsertFileRowFull(t, s, name, "audio/mp4", false)
		if _, err := s.db.Exec(`INSERT INTO files_stt (file_id, stt_text, model) VALUES (?, ?, 'test')`, fileID, text); err != nil {
			t.Fatalf("seed STT text: %v", err)
		}
		return fileID
	}
	payload := func(fileID int64) []byte {
		return []byte(fmt.Sprintf(`{"file_id":%d}`, fileID))
	}

	sNoLLM := newTestServer(t)
	if _, err := sNoLLM.syncSTTEmbeddingTask(context.Background(), &jobs.RunContext{DB: sNoLLM.db.DB, Payload: []byte(`{"file_id":1}`)}); err == nil {
		t.Fatal("no embedding client must error")
	}
	if _, err := s.syncSTTEmbeddingTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(`{bad`)}); err == nil {
		t.Fatal("invalid payload must error")
	}

	emptyID := seed("empty.m4a", "")
	result, err := s.syncSTTEmbeddingTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: payload(emptyID)})
	if err != nil {
		t.Fatalf("empty text: %v", err)
	}
	if result != fmt.Sprintf("Skipped embedding for file %d: empty STT text", emptyID) {
		t.Fatalf("result = %q, want the skip message", result)
	}

	fileID := seed("success.m4a", "transcribed")
	result, err = s.syncSTTEmbeddingTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: payload(fileID)})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if result != fmt.Sprintf("Indexed STT for file %d (%d chars)", fileID, len("transcribed")) {
		t.Fatalf("result = %q", result)
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM vss_files_stt WHERE rowid = ?`, fileID).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 1 {
		t.Fatalf("vss_files_stt rows = %d, want 1", count)
	}

	failureID := seed("failure.m4a", "x")
	s.llm = covnotesFailEmbedder{err: errors.New("embed down")}
	if _, err := s.syncSTTEmbeddingTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: payload(failureID)}); err == nil || !strings.Contains(err.Error(), "generate STT embedding") {
		t.Fatalf("embed failure error = %v, want wrapped generate error", err)
	}
}

func TestCovnotesEnqueueHelpers(t *testing.T) {
	// Why: the enqueue helpers must stay silent no-ops when their
	// subsystem is unconfigured (VSS-less servers must not log-spam), and
	// must land a job_runs row when everything is wired.
	s := newTestServer(t)

	// All nil-subsystem guards are no-ops (no panic, no job row).
	s.enqueueOCREmbedding(1)
	s.enqueueSTTEmbedding(1)
	s.enqueueTitleGeneration(1, "body")
	s.enqueueOCR(1)
	s.enqueueSTT(1)
	if got := covnotesJobRunCount(t, s, "sync_ocr_embedding"); got != 0 {
		t.Fatalf("unguarded enqueue created %d jobs", got)
	}

	// With embedder + VSS but an UNREGISTERED definition, the enqueue
	// failure is logged and swallowed (no panic).
	s.llm = newMockEmbedder()
	if !s.db.VSSAvailable() {
		t.Skip("sqlite-vec extension not available")
	}
	s.enqueueOCREmbedding(1)
	s.enqueueSTTEmbedding(1)

	// Register the definitions (what Start() does) → enqueues land.
	if err := s.jobManager.RegisterAdHoc("_system", []jobs.CronJob{
		{Name: "sync_ocr_embedding", Task: s.syncOCREmbeddingTask},
		{Name: "sync_stt_embedding", Task: s.syncSTTEmbeddingTask},
		{Name: "generate_title", Task: s.generateTitleTask},
		{Name: "generate_auto_tags", Task: s.generateAutoTagsTask},
	}); err != nil {
		t.Fatalf("register jobs: %v", err)
	}
	s.enqueueOCREmbedding(42)
	s.enqueueSTTEmbedding(43)
	if got := covnotesJobRunCount(t, s, "sync_ocr_embedding"); got != 1 {
		t.Fatalf("sync_ocr_embedding runs = %d, want 1", got)
	}
	if got := covnotesJobRunCount(t, s, "sync_stt_embedding"); got != 1 {
		t.Fatalf("sync_stt_embedding runs = %d, want 1", got)
	}
	// Payloads carry only the file id, never document text.
	var ocrPayload, sttPayload string
	if err := s.db.QueryRow(`SELECT jr.payload FROM job_runs jr JOIN job_definitions jd ON jd.id = jr.job_id WHERE jd.name = 'sync_ocr_embedding'`).Scan(&ocrPayload); err != nil {
		t.Fatalf("load OCR payload: %v", err)
	}
	if err := s.db.QueryRow(`SELECT jr.payload FROM job_runs jr JOIN job_definitions jd ON jd.id = jr.job_id WHERE jd.name = 'sync_stt_embedding'`).Scan(&sttPayload); err != nil {
		t.Fatalf("load STT payload: %v", err)
	}
	if ocrPayload != `{"file_id":42}` || sttPayload != `{"file_id":43}` {
		t.Fatalf("payloads = %q, %q; want ID-only JSON", ocrPayload, sttPayload)
	}

	// Title generation requires a title client.
	s.enqueueTitleGeneration(5, "body")
	if got := covnotesJobRunCount(t, s, "generate_title"); got != 0 {
		t.Fatalf("title enqueue without client created %d jobs", got)
	}
	s.titleClient = &covnotesStubGenerator{title: "T"}
	s.enqueueTitleGeneration(5, "body")
	if got := covnotesJobRunCount(t, s, "generate_title"); got != 1 {
		t.Fatalf("generate_title runs = %d, want 1", got)
	}

	// Auto-tag enqueue requires an autoTagger.
	s.enqueueAutoTagGeneration(5)
	if got := covnotesJobRunCount(t, s, "generate_auto_tags"); got != 0 {
		t.Fatalf("auto-tag enqueue without tagger created %d jobs", got)
	}
	s.autoTagger = &covnotesStubAutoTagger{}
	s.enqueueAutoTagGeneration(5)
	if got := covnotesJobRunCount(t, s, "generate_auto_tags"); got != 1 {
		t.Fatalf("generate_auto_tags runs = %d, want 1", got)
	}
}

func TestCovnotesEnqueueOCRSTTDelegateToMedia(t *testing.T) {
	// Why: enqueueOCR/enqueueSTT delegate to the media service, which
	// no-ops without an EnqueueFunc — the guard chain must hold.
	s := newTestServer(t)
	svc := covnotesWireMedia(t, s)

	// No ocrClient → no-op even with media wired.
	s.enqueueOCR(1)
	s.enqueueSTT(1)

	// With clients but no EnqueueFunc, the media service no-ops.
	s.ocrClient = mockOCR{text: "x"}
	s.sttClient = mockSTT{text: "x"}
	s.enqueueOCR(1)
	s.enqueueSTT(1)

	// With EnqueueFunc set, the media service forwards to it.
	var enqueued []string
	svc.EnqueueFunc = func(pluginID, jobName string, payload []byte) (int64, error) {
		enqueued = append(enqueued, pluginID+"/"+jobName+":"+string(payload))
		return 1, nil
	}
	s.enqueueOCR(11)
	s.enqueueSTT(12)
	if len(enqueued) != 2 {
		t.Fatalf("enqueued = %v, want 2 calls", enqueued)
	}
	if !strings.Contains(enqueued[0], "_media/ocr_file") || !strings.Contains(enqueued[0], `"file_id":11`) {
		t.Fatalf("ocr enqueue = %q", enqueued[0])
	}
	if !strings.Contains(enqueued[1], "_media/stt_file") || !strings.Contains(enqueued[1], `"file_id":12`) {
		t.Fatalf("stt enqueue = %q", enqueued[1])
	}

	// An enqueue error inside the media service is logged, not propagated.
	svc.EnqueueFunc = func(string, string, []byte) (int64, error) { return 0, errors.New("queue full") }
	s.enqueueOCR(13) // must not panic
}

func TestCovnotesStringSlicesEqual(t *testing.T) {
	// Why: refreshAllAutoTagsTask uses this to count changes; a wrong
	// equality would re-index every note on every refresh.
	cases := map[string]struct {
		a, b []string
		want bool
	}{
		"both nil":           {nil, nil, true},
		"both empty":         {[]string{}, []string{}, true},
		"nil vs empty":       {nil, []string{}, true},
		"equal elements":     {[]string{"a", "b"}, []string{"a", "b"}, true},
		"different length":   {[]string{"a"}, []string{"a", "b"}, false},
		"different element":  {[]string{"a", "b"}, []string{"a", "c"}, false},
		"order matters":      {[]string{"a", "b"}, []string{"b", "a"}, false},
		"empty vs non-empty": {[]string{}, []string{"a"}, false},
	}
	for name, tc := range cases {
		// Why: each row pins one equality branch.
		t.Run(name, func(t *testing.T) {
			if got := stringSlicesEqual(tc.a, tc.b); got != tc.want {
				t.Fatalf("stringSlicesEqual(%v, %v) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

func TestCovnotesGenerateAndPersistAutoTagsErrors(t *testing.T) {
	// Why: the auto-tag persistence path must fail cleanly when the
	// tagger is missing, the note is gone, or the model errors.
	s := newTestServer(t)

	// No autoTagger → error from both entry points.
	if _, err := s.generateAndPersistAutoTags(context.Background(), s.db.DB, 1); err == nil {
		t.Fatal("no autoTagger must error")
	}
	if _, err := s.generateAndPersistAutoTagsWithActiveLease(context.Background(), s.db.DB, 1); err == nil {
		t.Fatal("no autoTagger (active lease) must error")
	}

	gen := &covnotesStubAutoTagger{}
	s.autoTagger = gen

	// Missing note → sql.ErrNoRows (callers map it to 404/skip).
	_, err := s.generateAndPersistAutoTags(context.Background(), s.db.DB, 999999)
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing note error = %v, want sql.ErrNoRows", err)
	}

	// Model error → wrapped.
	n := helperCreateNoteRaw(t, s, `{"title":"T","body":"b"}`)
	gen.err = errors.New("tagger down")
	if _, err := s.generateAndPersistAutoTags(context.Background(), s.db.DB, n.ID); err == nil || !strings.Contains(err.Error(), "tagger down") {
		t.Fatalf("model error = %v, want wrapped cause", err)
	}
}

func TestCovnotesGenerateAndPersistAutoTagsFiltering(t *testing.T) {
	// Why: generated tags must exclude manual tags and respect the
	// 10-tag cap — otherwise the tag cloud fills with duplicates.
	s := newTestServer(t)
	gen := &covnotesStubAutoTagger{}
	s.autoTagger = gen
	n := helperCreateNoteRaw(t, s, `{"title":"T","body":"b","tags":["manual"]}`)

	// Manual tags are filtered out of the suggestion.
	gen.suggestion = llm.AutoTagSuggestion{
		ExistingTags: []string{"manual", "keep1"},
		NewTags:      []string{"keep2"},
	}
	tags, err := s.generateAndPersistAutoTags(context.Background(), s.db.DB, n.ID)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	for _, tag := range tags {
		if tag == "manual" {
			t.Fatalf("manual tag leaked into auto tags: %v", tags)
		}
	}
	if len(tags) != 2 {
		t.Fatalf("auto tags = %v, want 2", tags)
	}

	// More than 10 suggested tags are capped at 10.
	many := make([]string, 0, 15)
	for i := 0; i < 15; i++ {
		many = append(many, fmt.Sprintf("tag%02d", i))
	}
	gen.suggestion = llm.AutoTagSuggestion{NewTags: many}
	tags, err = s.generateAndPersistAutoTags(context.Background(), s.db.DB, n.ID)
	if err != nil {
		t.Fatalf("generate many: %v", err)
	}
	if len(tags) != 10 {
		t.Fatalf("capped auto tags = %d, want 10", len(tags))
	}

	// The known-tags vocabulary passed to the model is capped at 200.
	// Seed 205 known tags (each needs a ref to be "known").
	for i := 0; i < 205; i++ {
		if _, err := s.db.Exec(`INSERT INTO tags (name) VALUES (?)`, fmt.Sprintf("known%03d", i)); err != nil {
			t.Fatalf("insert tag: %v", err)
		}
	}
	if _, err := s.db.Exec(`INSERT INTO tags_refs (note_id, tag_id) SELECT ?, id FROM tags WHERE name LIKE 'known%'`, n.ID); err != nil {
		t.Fatalf("ref tags: %v", err)
	}
	gen.suggestion = llm.AutoTagSuggestion{NewTags: []string{"fresh"}}
	if _, err := s.generateAndPersistAutoTags(context.Background(), s.db.DB, n.ID); err != nil {
		t.Fatalf("generate with big vocabulary: %v", err)
	}
	if len(gen.lastInput.ExistingTags) != 200 {
		t.Fatalf("ExistingTags passed to model = %d, want capped at 200", len(gen.lastInput.ExistingTags))
	}
}

func TestCovnotesGenerateAutoTagsTask(t *testing.T) {
	// Why: generateAutoTagsTask is the job entry point; its guards and
	// result messages drive the job log.
	s := newTestServer(t)

	// No autoTagger → error.
	if _, err := s.generateAutoTagsTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(`{"note_id":1}`)}); err == nil {
		t.Fatal("no autoTagger must error")
	}

	gen := &covnotesStubAutoTagger{suggestion: llm.AutoTagSuggestion{NewTags: []string{"auto"}}}
	s.autoTagger = gen

	// Invalid payload → error.
	if _, err := s.generateAutoTagsTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(`{bad`)}); err == nil {
		t.Fatal("invalid payload must error")
	}
	// Missing note_id → error.
	if _, err := s.generateAutoTagsTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(`{}`)}); err == nil {
		t.Fatal("missing note_id must error")
	}
	// Negative note_id → error.
	if _, err := s.generateAutoTagsTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(`{"note_id":-1}`)}); err == nil {
		t.Fatal("negative note_id must error")
	}

	// Missing note → skip message, no error.
	result, err := s.generateAutoTagsTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(`{"note_id":999999}`)})
	if err != nil {
		t.Fatalf("missing note: %v", err)
	}
	if result != "Skipped auto tags for missing note 999999" {
		t.Fatalf("result = %q, want the skip message", result)
	}

	// Success → message with the tag count.
	n := helperCreateNoteRaw(t, s, `{"title":"T","body":"b"}`)
	result, err = s.generateAutoTagsTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(fmt.Sprintf(`{"note_id":%d}`, n.ID))})
	if err != nil {
		t.Fatalf("task: %v", err)
	}
	if result != fmt.Sprintf("Generated 1 auto tags for note %d", n.ID) {
		t.Fatalf("result = %q", result)
	}
}

func TestCovnotesRefreshAllAutoTagsTask(t *testing.T) {
	// Why: refresh_all_auto_tags rewrites every note's auto tags; the
	// changed/unchanged counting drives re-indexing, so it must be exact.
	s := newTestServer(t)

	// No autoTagger → error.
	if _, err := s.refreshAllAutoTagsTask(context.Background(), &jobs.RunContext{DB: s.db.DB}); err == nil {
		t.Fatal("no autoTagger must error")
	}

	gen := &covnotesStubAutoTagger{suggestion: llm.AutoTagSuggestion{NewTags: []string{"steady"}}}
	s.autoTagger = gen

	// Empty database → zero notes processed.
	result, err := s.refreshAllAutoTagsTask(context.Background(), &jobs.RunContext{DB: s.db.DB})
	if err != nil {
		t.Fatalf("empty refresh: %v", err)
	}
	if result != "Refreshed auto tags for 0 notes (0 changed)" {
		t.Fatalf("result = %q", result)
	}

	// Two notes: one already has the suggested tags (unchanged), one
	// has stale tags (changed).
	n1 := helperCreateNoteRaw(t, s, `{"title":"One","body":"b"}`)
	n2 := helperCreateNoteRaw(t, s, `{"title":"Two","body":"b"}`)
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := saveAutoTags(tx, n1.ID, []string{"steady"}); err != nil {
		t.Fatalf("seed n1 tags: %v", err)
	}
	if err := saveAutoTags(tx, n2.ID, []string{"stale"}); err != nil {
		t.Fatalf("seed n2 tags: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	result, err = s.refreshAllAutoTagsTask(context.Background(), &jobs.RunContext{DB: s.db.DB})
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if result != "Refreshed auto tags for 2 notes (1 changed)" {
		t.Fatalf("result = %q, want 2 notes / 1 changed", result)
	}

	// Both notes now carry the suggested tag.
	for _, id := range []int64{n1.ID, n2.ID} {
		tags, err := loadAutoTags(s.db.DB, id)
		if err != nil {
			t.Fatalf("load auto tags: %v", err)
		}
		if len(tags) != 1 || tags[0] != "steady" {
			t.Fatalf("note %d auto tags = %v, want [steady]", id, tags)
		}
	}

	// A note deleted mid-refresh is skipped (ErrNoRows tolerance): delete
	// one note, then refresh again — the remaining note is unchanged.
	if _, err := s.db.Exec(`DELETE FROM notes WHERE id = ?`, n2.ID); err != nil {
		t.Fatalf("delete n2: %v", err)
	}
	result, err = s.refreshAllAutoTagsTask(context.Background(), &jobs.RunContext{DB: s.db.DB})
	if err != nil {
		t.Fatalf("refresh after delete: %v", err)
	}
	if result != "Refreshed auto tags for 1 notes (0 changed)" {
		t.Fatalf("result = %q, want 1 note / 0 changed", result)
	}
}

func TestCovnotesGenerateAndPersistAutoTagsNilResult(t *testing.T) {
	// Why: a suggestion with no tags must persist an empty (non-nil) tag
	// list so responses serialize as [] rather than null.
	s := newTestServer(t)
	gen := &covnotesStubAutoTagger{suggestion: llm.AutoTagSuggestion{}}
	s.autoTagger = gen
	n := helperCreateNoteRaw(t, s, `{"title":"T","body":"b"}`)

	tags, err := s.generateAndPersistAutoTags(context.Background(), s.db.DB, n.ID)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if tags == nil {
		t.Fatal("empty suggestion must yield a non-nil empty slice")
	}
	if len(tags) != 0 {
		t.Fatalf("tags = %v, want empty", tags)
	}
}
