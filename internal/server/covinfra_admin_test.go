package server

// Coverage tests for admin.go: backup trigger/purge, maintenance reindex
// handlers, printer/AI status, S3 leftover cleanup, and /system/stats.
// Focus: the error paths and conditional branches existing tests miss.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/i5heu/MentisEterna/internal/backup"
	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/internal/media"
)

// covinfraAttachMedia wires a media service backed by the in-memory fake
// store into a server built by newTestServer (which has none), and returns
// the fake store so tests can seed objects.
func covinfraAttachMedia(t *testing.T, s *Server) *fakeMediaStore {
	t.Helper()
	cfg := media.Config{
		CacheDir: filepath.Join(t.TempDir(), "media-cache"),
		Endpoints: []media.EndpointConfig{
			{ID: "primary", Bucket: "test", Endpoint: "http://localhost:9000", AccessKeyID: "k", SecretAccessKey: "s", Region: "us-east-1", ForcePathStyle: true},
		},
	}
	svc := media.NewService(s.db, cfg)
	store := newFakeMediaStore()
	svc.Store = store
	svc.EnqueueFunc = s.jobManager.Enqueue
	s.mediaService = svc
	return store
}

// covinfraRegisterJob registers a no-op ad-hoc job definition so Enqueue
// succeeds for it.
func covinfraRegisterJob(t *testing.T, s *Server, pluginID, name string) {
	t.Helper()
	err := s.jobManager.RegisterAdHoc(pluginID, []jobs.CronJob{{
		Name: name,
		Task: func(context.Context, *jobs.RunContext) (string, error) { return "ok", nil },
	}})
	if err != nil {
		t.Fatalf("register %s/%s: %v", pluginID, name, err)
	}
}

// covinfraCountRuns returns how many job_runs rows exist for a job name in
// the given status ("" = any status).
func covinfraCountRuns(t *testing.T, s *Server, jobName, status string) int {
	t.Helper()
	var n int
	var err error
	if status == "" {
		err = s.db.QueryRow(`SELECT COUNT(*) FROM job_runs jr JOIN job_definitions jd ON jd.id = jr.job_id WHERE jd.name = ?`, jobName).Scan(&n)
	} else {
		err = s.db.QueryRow(`SELECT COUNT(*) FROM job_runs jr JOIN job_definitions jd ON jd.id = jr.job_id WHERE jd.name = ? AND jr.status = ?`, jobName, status).Scan(&n)
	}
	if err != nil {
		t.Fatalf("count runs for %s: %v", jobName, err)
	}
	return n
}

// covinfraInsertFileRowFull inserts a files row with explicit mime and
// deleted flag for the reindex handlers' WHERE clauses.
func covinfraInsertFileRowFull(t *testing.T, s *Server, filename, mime string, deleted bool) int64 {
	t.Helper()
	var deletedAt any
	if deleted {
		deletedAt = "2026-01-01T00:00:00.000Z"
	}
	res, err := s.db.Exec(`INSERT INTO files
		(storage_key, filename, mime_type, size_bytes, ciphertext_sha256, aes_key, aes_nonce, deleted_at)
		VALUES (?, ?, ?, 3, ?, ?, ?, ?)`,
		"covinfra/admin/"+filename, filename, mime,
		fmt.Sprintf("%064d", len(filename)), []byte("0123456789ab"), []byte("0123456789ab"), deletedAt)
	if err != nil {
		t.Fatalf("insert file %s: %v", filename, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("file id: %v", err)
	}
	return id
}

// --- Backup handlers ---

// TestCovinfraHandleBackupTrigger covers all four branches: method guard,
// backups-disabled 503, enqueue failure 500, and the accepted 202.
func TestCovinfraHandleBackupTrigger(t *testing.T) {
	t.Run("wrong method", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handleBackupTrigger(w, httptest.NewRequest(http.MethodGet, "/backup/trigger", nil))
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", w.Code)
		}
	})
	t.Run("backups not enabled", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handleBackupTrigger(w, httptest.NewRequest(http.MethodPost, "/backup/trigger", nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", w.Code)
		}
	})
	t.Run("enqueue failure", func(t *testing.T) {
		// Failure mode prevented: a missing job definition must surface as
		// 500, not a silent 202 that never runs a backup.
		s := newTestServer(t)
		s.backupService = backup.NewService(s.db.DB, newFakeMediaStore(), nil, make([]byte, 32))
		w := httptest.NewRecorder()
		s.handleBackupTrigger(w, httptest.NewRequest(http.MethodPost, "/backup/trigger", nil))
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500 (body %s)", w.Code, w.Body.String())
		}
	})
	t.Run("enqueued", func(t *testing.T) {
		s := newTestServer(t)
		s.backupService = backup.NewService(s.db.DB, newFakeMediaStore(), nil, make([]byte, 32))
		covinfraRegisterJob(t, s, "_backup", "encrypted_backup")
		w := httptest.NewRecorder()
		s.handleBackupTrigger(w, httptest.NewRequest(http.MethodPost, "/backup/trigger", nil))
		if w.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want 202 (body %s)", w.Code, w.Body.String())
		}
		var resp struct {
			Status string `json:"status"`
			RunID  int64  `json:"run_id"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.Status != "queued" || resp.RunID <= 0 {
			t.Fatalf("unexpected response: %+v", resp)
		}
	})
}

// TestCovinfraHandleBackupPurge mirrors the trigger tests for retention purge.
func TestCovinfraHandleBackupPurge(t *testing.T) {
	t.Run("wrong method", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handleBackupPurge(w, httptest.NewRequest(http.MethodGet, "/backup/purge", nil))
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", w.Code)
		}
	})
	t.Run("backups not enabled", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handleBackupPurge(w, httptest.NewRequest(http.MethodPost, "/backup/purge", nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", w.Code)
		}
	})
	t.Run("enqueue failure", func(t *testing.T) {
		s := newTestServer(t)
		s.backupService = backup.NewService(s.db.DB, newFakeMediaStore(), nil, make([]byte, 32))
		w := httptest.NewRecorder()
		s.handleBackupPurge(w, httptest.NewRequest(http.MethodPost, "/backup/purge", nil))
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", w.Code)
		}
	})
	t.Run("enqueued", func(t *testing.T) {
		s := newTestServer(t)
		s.backupService = backup.NewService(s.db.DB, newFakeMediaStore(), nil, make([]byte, 32))
		covinfraRegisterJob(t, s, "_backup", "retention_purge")
		w := httptest.NewRecorder()
		s.handleBackupPurge(w, httptest.NewRequest(http.MethodPost, "/backup/purge", nil))
		if w.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want 202 (body %s)", w.Code, w.Body.String())
		}
	})
}

// --- Recalculate recipe categories ---

func TestCovinfraHandleRecalculateRecipeIngredientCategories(t *testing.T) {
	t.Run("wrong method", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handleRecalculateRecipeIngredientCategories(w, httptest.NewRequest(http.MethodGet, "/maintenance/recalculate-recipe-categories", nil))
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", w.Code)
		}
	})
	t.Run("no embedding client", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handleRecalculateRecipeIngredientCategories(w, httptest.NewRequest(http.MethodPost, "/maintenance/recalculate-recipe-categories", nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", w.Code)
		}
	})
	t.Run("enqueue failure", func(t *testing.T) {
		s := newTestServer(t)
		s.llm = newMockEmbedder()
		w := httptest.NewRecorder()
		s.handleRecalculateRecipeIngredientCategories(w, httptest.NewRequest(http.MethodPost, "/maintenance/recalculate-recipe-categories", nil))
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500 (body %s)", w.Code, w.Body.String())
		}
	})
	t.Run("enqueued", func(t *testing.T) {
		s := newTestServer(t)
		s.llm = newMockEmbedder()
		covinfraRegisterJob(t, s, "_system", "recalculate_recipe_ingredient_categories")
		w := httptest.NewRecorder()
		s.handleRecalculateRecipeIngredientCategories(w, httptest.NewRequest(http.MethodPost, "/maintenance/recalculate-recipe-categories", nil))
		if w.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want 202 (body %s)", w.Code, w.Body.String())
		}
	})
}

// --- Delete search leftovers ---

// TestCovinfraHandleDeleteSearchLeftovers covers the method guard, the
// VSS-less 503, and the destructive happy path including orphan removal.
func TestCovinfraHandleDeleteSearchLeftovers(t *testing.T) {
	t.Run("wrong method", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handleDeleteSearchLeftovers(w, httptest.NewRequest(http.MethodGet, "/maintenance/delete-search-leftovers", nil))
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", w.Code)
		}
	})
	t.Run("vss not available", func(t *testing.T) {
		// Failure mode prevented: on a server without sqlite-vec the vss_*
		// tables do not exist; the handler must 503 instead of 500ing on
		// "no such table".
		s := newTestServer(t)
		if !s.db.VSSAvailable() {
			t.Skip("test requires a VSS-capable base DB to wrap")
		}
		// Wrap the same underlying *sql.DB in a db.DB whose vssAvailable
		// flag is false (the flag is unexported and defaults to false).
		s.db = &db.DB{DB: s.db.DB}
		w := httptest.NewRecorder()
		s.handleDeleteSearchLeftovers(w, httptest.NewRequest(http.MethodPost, "/maintenance/delete-search-leftovers", nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503 (body %s)", w.Code, w.Body.String())
		}
	})
	t.Run("removes orphaned rows", func(t *testing.T) {
		s := newTestServer(t)
		if !s.db.VSSAvailable() {
			t.Skip("sqlite-vec extension not available")
		}
		// Seed an orphaned chunk row referencing a nonexistent note. FK
		// enforcement is disabled on one pinned connection to simulate the
		// legacy/restore scenarios this endpoint exists to clean up.
		ctx := context.Background()
		conn, err := s.db.Conn(ctx)
		if err != nil {
			t.Fatalf("pin conn: %v", err)
		}
		defer func() { _ = conn.Close() }()
		if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys=OFF`); err != nil {
			t.Fatalf("disable fk: %v", err)
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO note_search_chunks (note_id, field, content) VALUES (999999, 'body', 'orphan')`); err != nil {
			t.Fatalf("insert orphan chunk: %v", err)
		}
		// A legitimate chunk must survive the sweep.
		res, err := s.db.Exec(`INSERT INTO notes (title) VALUES ('keep-me')`)
		if err != nil {
			t.Fatalf("insert note: %v", err)
		}
		noteID, _ := res.LastInsertId()
		if _, err := s.db.Exec(`INSERT INTO note_search_chunks (note_id, field, content) VALUES (?, 'body', 'legit')`, noteID); err != nil {
			t.Fatalf("insert legit chunk: %v", err)
		}

		w := httptest.NewRecorder()
		s.handleDeleteSearchLeftovers(w, httptest.NewRequest(http.MethodPost, "/maintenance/delete-search-leftovers", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
		}
		var resp map[string]int64
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		for _, key := range []string{"vss_note_search_orphaned", "note_search_chunks_orphaned", "vss_notes_orphaned", "vss_files_ocr_orphaned", "vss_files_stt_orphaned"} {
			if _, ok := resp[key]; !ok {
				t.Errorf("response missing key %q: %v", key, resp)
			}
		}
		if resp["note_search_chunks_orphaned"] != 1 {
			t.Errorf("note_search_chunks_orphaned = %d, want 1", resp["note_search_chunks_orphaned"])
		}
		var remaining int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM note_search_chunks WHERE note_id = ?`, noteID).Scan(&remaining); err != nil {
			t.Fatalf("count legit chunks: %v", err)
		}
		if remaining != 1 {
			t.Errorf("legitimate chunk was deleted — sweep is too aggressive")
		}
	})
}

// --- Reindex notes ---

// TestCovinfraHandleReindexNotes covers the guards, the enqueue-failure
// skip branch, and the count semantics (only notes without chunks).
func TestCovinfraHandleReindexNotes(t *testing.T) {
	t.Run("wrong method", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handleReindexNotes(w, httptest.NewRequest(http.MethodGet, "/maintenance/reindex", nil))
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", w.Code)
		}
	})
	t.Run("no embedding client", func(t *testing.T) {
		// llm == nil must 503 even when VSS is available.
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handleReindexNotes(w, httptest.NewRequest(http.MethodPost, "/maintenance/reindex", nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", w.Code)
		}
	})
	t.Run("enqueue failure skips note but still 202", func(t *testing.T) {
		// Failure mode prevented: a missing vss_index definition must not
		// turn the whole maintenance call into a 500; the note is skipped
		// and counted honestly.
		s := newTestServer(t)
		if !s.db.VSSAvailable() {
			t.Skip("sqlite-vec extension not available")
		}
		s.llm = newMockEmbedder()
		if _, err := s.db.Exec(`INSERT INTO notes (title) VALUES ('n1')`); err != nil {
			t.Fatalf("insert note: %v", err)
		}
		w := httptest.NewRecorder()
		s.handleReindexNotes(w, httptest.NewRequest(http.MethodPost, "/maintenance/reindex", nil))
		if w.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want 202 (body %s)", w.Code, w.Body.String())
		}
		var resp struct {
			Count int `json:"count"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.Count != 0 {
			t.Fatalf("count = %d, want 0 when enqueue fails", resp.Count)
		}
	})
	t.Run("enqueues only notes missing chunks", func(t *testing.T) {
		s := newTestServer(t)
		if !s.db.VSSAvailable() {
			t.Skip("sqlite-vec extension not available")
		}
		s.llm = newMockEmbedder()
		covinfraRegisterJob(t, s, "_system", "vss_index")
		res1, _ := s.db.Exec(`INSERT INTO notes (title) VALUES ('needs-index')`)
		noteNeeds, _ := res1.LastInsertId()
		res2, _ := s.db.Exec(`INSERT INTO notes (title) VALUES ('has-index')`)
		noteHas, _ := res2.LastInsertId()
		if _, err := s.db.Exec(`INSERT INTO note_search_chunks (note_id, field, content) VALUES (?, 'body', 'chunk')`, noteHas); err != nil {
			t.Fatalf("insert chunk: %v", err)
		}

		w := httptest.NewRecorder()
		s.handleReindexNotes(w, httptest.NewRequest(http.MethodPost, "/maintenance/reindex", nil))
		if w.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want 202 (body %s)", w.Code, w.Body.String())
		}
		var resp struct {
			Count int `json:"count"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.Count != 1 {
			t.Fatalf("count = %d, want 1 (only the chunk-less note)", resp.Count)
		}
		var payload string
		if err := s.db.QueryRow(`SELECT jr.payload FROM job_runs jr JOIN job_definitions jd ON jd.id = jr.job_id WHERE jd.name = 'vss_index'`).Scan(&payload); err != nil {
			t.Fatalf("load vss_index run: %v", err)
		}
		if payload != fmt.Sprintf(`{"note_id":%d}`, noteNeeds) {
			t.Fatalf("vss_index payload = %s, want note %d", payload, noteNeeds)
		}
	})
}

// --- Reindex OCR / STT ---

// TestCovinfraHandleReindexOCR covers guards, the empty case, the full
// ocr_file re-queue branch, and the VSS embedding-sync branch.
func TestCovinfraHandleReindexOCR(t *testing.T) {
	t.Run("wrong method", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handleReindexOCR(w, httptest.NewRequest(http.MethodGet, "/maintenance/reindex-ocr", nil))
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", w.Code)
		}
	})
	t.Run("media not configured", func(t *testing.T) {
		s := newTestServer(t)
		s.ocrClient = mockOCR{text: "x"}
		w := httptest.NewRecorder()
		s.handleReindexOCR(w, httptest.NewRequest(http.MethodPost, "/maintenance/reindex-ocr", nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", w.Code)
		}
		var resp map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode error response: %v", err)
		}
		if resp["error"] != "OCR service not configured" {
			t.Fatalf("error = %q, want OCR service not configured", resp["error"])
		}
	})
	t.Run("text extraction without ocr client", func(t *testing.T) {
		s := newTestServer(t)
		covinfraAttachMedia(t, s)
		covinfraRegisterJob(t, s, "_media", "ocr_file")
		covinfraInsertFileRowFull(t, s, "notes.txt", "text/plain", false)
		w := httptest.NewRecorder()
		s.handleReindexOCR(w, httptest.NewRequest(http.MethodPost, "/maintenance/reindex-ocr", nil))
		if w.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want 202 (body %s)", w.Code, w.Body.String())
		}
		if n := covinfraCountRuns(t, s, "ocr_file", jobs.StatusPlanned); n != 1 {
			t.Fatalf("planned ocr_file runs = %d, want 1", n)
		}
	})
	t.Run("nothing to do", func(t *testing.T) {
		s := newTestServer(t)
		covinfraAttachMedia(t, s)
		s.ocrClient = mockOCR{text: "x"}
		w := httptest.NewRecorder()
		s.handleReindexOCR(w, httptest.NewRequest(http.MethodPost, "/maintenance/reindex-ocr", nil))
		if w.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want 202", w.Code)
		}
		var resp struct {
			Count int `json:"count"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.Count != 0 {
			t.Fatalf("count = %d, want 0", resp.Count)
		}
	})
	t.Run("missing OCR requeued and embedding sync branch", func(t *testing.T) {
		s := newTestServer(t)
		if !s.db.VSSAvailable() {
			t.Skip("sqlite-vec extension not available")
		}
		covinfraAttachMedia(t, s)
		s.ocrClient = mockOCR{text: "x"}
		covinfraRegisterJob(t, s, "_media", "ocr_file")
		covinfraRegisterJob(t, s, "_system", "sync_ocr_embedding")

		// Image with no OCR row at all -> full ocr_file re-queue.
		fileNoOCR := covinfraInsertFileRowFull(t, s, "no-ocr.png", "image/png", false)
		// Image with OCR text but no vss_files_ocr row -> embedding sync only.
		fileNoEmb := covinfraInsertFileRowFull(t, s, "no-emb.png", "image/png", false)
		if _, err := s.db.Exec(`INSERT INTO files_ocr (file_id, ocr_text, model) VALUES (?, 'recognized text', 'm')`, fileNoEmb); err != nil {
			t.Fatalf("insert files_ocr: %v", err)
		}
		// Image with empty OCR text and no error -> NOT selected.
		fileDone := covinfraInsertFileRowFull(t, s, "done.png", "image/png", false)
		if _, err := s.db.Exec(`INSERT INTO files_ocr (file_id, ocr_text, model) VALUES (?, '', 'm')`, fileDone); err != nil {
			t.Fatalf("insert files_ocr: %v", err)
		}
		// Errored OCR with preserved text -> full OCR retry, not embedding-only.
		fileError := covinfraInsertFileRowFull(t, s, "error.png", "image/png", false)
		if _, err := s.db.Exec(`INSERT INTO files_ocr (file_id, ocr_text, model, error) VALUES (?, 'preserved text', 'm', 'temporary')`, fileError); err != nil {
			t.Fatalf("insert errored files_ocr: %v", err)
		}
		// PDF with no extracted text -> full extraction re-queue.
		covinfraInsertFileRowFull(t, s, "doc.pdf", "application/pdf", false)
		// Deleted image -> NOT selected.
		covinfraInsertFileRowFull(t, s, "deleted.png", "image/png", true)

		w := httptest.NewRecorder()
		s.handleReindexOCR(w, httptest.NewRequest(http.MethodPost, "/maintenance/reindex-ocr", nil))
		if w.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want 202 (body %s)", w.Code, w.Body.String())
		}
		var resp struct {
			Count int `json:"count"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.Count != 4 {
			t.Fatalf("count = %d, want 4", resp.Count)
		}
		if n := covinfraCountRuns(t, s, "ocr_file", jobs.StatusPlanned); n != 3 {
			t.Fatalf("planned ocr_file runs = %d, want 3 (missing %d, errored %d, plus PDF)", n, fileNoOCR, fileError)
		}
		if n := covinfraCountRuns(t, s, "sync_ocr_embedding", jobs.StatusPlanned); n != 1 {
			t.Fatalf("planned sync_ocr_embedding runs = %d, want 1 (file %d)", n, fileNoEmb)
		}
		var payload string
		if err := s.db.QueryRow(`SELECT jr.payload FROM job_runs jr JOIN job_definitions jd ON jd.id = jr.job_id WHERE jd.name = 'sync_ocr_embedding'`).Scan(&payload); err != nil {
			t.Fatalf("load sync payload: %v", err)
		}
		if payload != fmt.Sprintf(`{"file_id":%d}`, fileNoEmb) {
			t.Fatalf("sync payload = %q, want ID-only JSON", payload)
		}
	})
}

// TestCovinfraHandleReindexSTT adds the branches reindex_test.go misses:
// guards, the empty case, and the VSS embedding-sync arm.
func TestCovinfraHandleReindexSTT(t *testing.T) {
	t.Run("wrong method", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handleReindexSTT(w, httptest.NewRequest(http.MethodGet, "/maintenance/reindex-stt", nil))
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", w.Code)
		}
	})
	t.Run("media not configured", func(t *testing.T) {
		s := newTestServer(t)
		s.sttClient = mockSTT{text: "x"}
		w := httptest.NewRecorder()
		s.handleReindexSTT(w, httptest.NewRequest(http.MethodPost, "/maintenance/reindex-stt", nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", w.Code)
		}
	})
	t.Run("stt client not configured", func(t *testing.T) {
		s := newTestServer(t)
		covinfraAttachMedia(t, s)
		w := httptest.NewRecorder()
		s.handleReindexSTT(w, httptest.NewRequest(http.MethodPost, "/maintenance/reindex-stt", nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", w.Code)
		}
	})
	t.Run("missing STT requeued and embedding sync branch", func(t *testing.T) {
		s := newTestServer(t)
		if !s.db.VSSAvailable() {
			t.Skip("sqlite-vec extension not available")
		}
		covinfraAttachMedia(t, s)
		s.sttClient = mockSTT{text: "x"}
		covinfraRegisterJob(t, s, "_media", "stt_file")
		covinfraRegisterJob(t, s, "_system", "sync_stt_embedding")

		fileNoSTT := covinfraInsertFileRowFull(t, s, "no-stt.m4a", "audio/mp4", false)
		fileNoEmb := covinfraInsertFileRowFull(t, s, "no-emb.m4a", "audio/mp4", false)
		if _, err := s.db.Exec(`INSERT INTO files_stt (file_id, stt_text, model) VALUES (?, 'transcript', 'm')`, fileNoEmb); err != nil {
			t.Fatalf("insert files_stt: %v", err)
		}
		// Errored STT with preserved text -> full STT retry, not embedding-only.
		fileError := covinfraInsertFileRowFull(t, s, "error.m4a", "audio/mp4", false)
		if _, err := s.db.Exec(`INSERT INTO files_stt (file_id, stt_text, model, error) VALUES (?, 'preserved transcript', 'm', 'temporary')`, fileError); err != nil {
			t.Fatalf("insert errored files_stt: %v", err)
		}
		// Audio with empty STT text and no error -> NOT selected.
		fileDone := covinfraInsertFileRowFull(t, s, "done.m4a", "audio/mp4", false)
		if _, err := s.db.Exec(`INSERT INTO files_stt (file_id, stt_text, model) VALUES (?, '', 'm')`, fileDone); err != nil {
			t.Fatalf("insert files_stt: %v", err)
		}

		w := httptest.NewRecorder()
		s.handleReindexSTT(w, httptest.NewRequest(http.MethodPost, "/maintenance/reindex-stt", nil))
		if w.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want 202 (body %s)", w.Code, w.Body.String())
		}
		var resp struct {
			Count int `json:"count"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.Count != 3 {
			t.Fatalf("count = %d, want 3", resp.Count)
		}
		if n := covinfraCountRuns(t, s, "stt_file", jobs.StatusPlanned); n != 2 {
			t.Fatalf("planned stt_file runs = %d, want 2 (missing %d and errored %d)", n, fileNoSTT, fileError)
		}
		if n := covinfraCountRuns(t, s, "sync_stt_embedding", jobs.StatusPlanned); n != 1 {
			t.Fatalf("planned sync_stt_embedding runs = %d, want 1 (file %d)", n, fileNoEmb)
		}
		var payload string
		if err := s.db.QueryRow(`SELECT jr.payload FROM job_runs jr JOIN job_definitions jd ON jd.id = jr.job_id WHERE jd.name = 'sync_stt_embedding'`).Scan(&payload); err != nil {
			t.Fatalf("load sync payload: %v", err)
		}
		if payload != fmt.Sprintf(`{"file_id":%d}`, fileNoEmb) {
			t.Fatalf("sync payload = %q, want ID-only JSON", payload)
		}
	})
}

// --- Reindex ALL OCR / STT ---

// TestCovinfraHandleReindexAllOCR covers the reindex-everything variant:
// guards plus the mime/deleted filtering in its query.
func TestCovinfraHandleReindexAllOCR(t *testing.T) {
	t.Run("wrong method", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handleReindexAllOCR(w, httptest.NewRequest(http.MethodGet, "/maintenance/reindex-ocr-all", nil))
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", w.Code)
		}
	})
	t.Run("not configured", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handleReindexAllOCR(w, httptest.NewRequest(http.MethodPost, "/maintenance/reindex-ocr-all", nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", w.Code)
		}
		var resp map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode error response: %v", err)
		}
		if resp["error"] != "OCR service not configured" {
			t.Fatalf("error = %q, want OCR service not configured", resp["error"])
		}
	})
	t.Run("enqueues every live supported file", func(t *testing.T) {
		s := newTestServer(t)
		covinfraAttachMedia(t, s)
		s.ocrClient = mockOCR{text: "x"}
		covinfraRegisterJob(t, s, "_media", "ocr_file")

		covinfraInsertFileRowFull(t, s, "a.png", "image/png", false)
		covinfraInsertFileRowFull(t, s, "b.jpg", "image/jpeg", false)
		covinfraInsertFileRowFull(t, s, "gone.png", "image/png", true)     // deleted: skipped
		covinfraInsertFileRowFull(t, s, "c.pdf", "application/pdf", false) // direct text extraction

		w := httptest.NewRecorder()
		s.handleReindexAllOCR(w, httptest.NewRequest(http.MethodPost, "/maintenance/reindex-ocr-all", nil))
		if w.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want 202 (body %s)", w.Code, w.Body.String())
		}
		var resp struct {
			Count int `json:"count"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.Count != 3 {
			t.Fatalf("count = %d, want 3", resp.Count)
		}
		if n := covinfraCountRuns(t, s, "ocr_file", jobs.StatusPlanned); n != 3 {
			t.Fatalf("planned ocr_file runs = %d, want 3", n)
		}
	})
}

// TestCovinfraHandleReindexAllSTT mirrors the OCR reindex-all tests for audio.
func TestCovinfraHandleReindexAllSTT(t *testing.T) {
	t.Run("wrong method", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handleReindexAllSTT(w, httptest.NewRequest(http.MethodGet, "/maintenance/reindex-stt-all", nil))
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", w.Code)
		}
	})
	t.Run("not configured", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handleReindexAllSTT(w, httptest.NewRequest(http.MethodPost, "/maintenance/reindex-stt-all", nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", w.Code)
		}
	})
	t.Run("enqueues every live audio file", func(t *testing.T) {
		s := newTestServer(t)
		covinfraAttachMedia(t, s)
		s.sttClient = mockSTT{text: "x"}
		covinfraRegisterJob(t, s, "_media", "stt_file")

		covinfraInsertFileRowFull(t, s, "a.m4a", "audio/mp4", false)
		covinfraInsertFileRowFull(t, s, "b.mp3", "audio/mpeg", false)
		covinfraInsertFileRowFull(t, s, "gone.m4a", "audio/mp4", true) // deleted: skipped
		covinfraInsertFileRowFull(t, s, "c.png", "image/png", false)   // not audio: skipped

		w := httptest.NewRecorder()
		s.handleReindexAllSTT(w, httptest.NewRequest(http.MethodPost, "/maintenance/reindex-stt-all", nil))
		if w.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want 202 (body %s)", w.Code, w.Body.String())
		}
		var resp struct {
			Count int `json:"count"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.Count != 2 {
			t.Fatalf("count = %d, want 2", resp.Count)
		}
		if n := covinfraCountRuns(t, s, "stt_file", jobs.StatusPlanned); n != 2 {
			t.Fatalf("planned stt_file runs = %d, want 2", n)
		}
	})
}

// --- Refresh auto tags ---

func TestCovinfraHandleRefreshAllAutoTags(t *testing.T) {
	t.Run("wrong method", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handleRefreshAllAutoTags(w, httptest.NewRequest(http.MethodGet, "/maintenance/refresh-auto-tags", nil))
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", w.Code)
		}
	})
	t.Run("no chat model", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handleRefreshAllAutoTags(w, httptest.NewRequest(http.MethodPost, "/maintenance/refresh-auto-tags", nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", w.Code)
		}
	})
	t.Run("enqueue failure", func(t *testing.T) {
		s := newTestServer(t)
		s.autoTagger = &stubAutoTagGenerator{}
		w := httptest.NewRecorder()
		s.handleRefreshAllAutoTags(w, httptest.NewRequest(http.MethodPost, "/maintenance/refresh-auto-tags", nil))
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500 (body %s)", w.Code, w.Body.String())
		}
	})
	t.Run("enqueued", func(t *testing.T) {
		s := newTestServer(t)
		s.autoTagger = &stubAutoTagGenerator{}
		covinfraRegisterJob(t, s, "_system", "refresh_all_auto_tags")
		w := httptest.NewRecorder()
		s.handleRefreshAllAutoTags(w, httptest.NewRequest(http.MethodPost, "/maintenance/refresh-auto-tags", nil))
		if w.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want 202 (body %s)", w.Code, w.Body.String())
		}
	})
}

// --- Printer / AI status ---

// TestCovinfraHandlePrinterStatus covers the method guard and the
// no-printer response shape. The connected=true branch needs real USB
// hardware and is intentionally not tested hermetically.
func TestCovinfraHandlePrinterStatus(t *testing.T) {
	t.Run("wrong method", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handlePrinterStatus(w, httptest.NewRequest(http.MethodPost, "/system/printer-status", nil))
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", w.Code)
		}
	})
	t.Run("no printer attached", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handlePrinterStatus(w, httptest.NewRequest(http.MethodGet, "/system/printer-status", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
		}
		var resp struct {
			Connected bool     `json:"connected"`
			Error     string   `json:"error"`
			CodePage  string   `json:"code_page"`
			Checked   []string `json:"checked"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		// The test environment has no printer: the endpoint must report
		// connected=false with a non-empty error, not crash.
		if resp.Connected {
			t.Fatal("connected = true, want false in a printer-less test env")
		}
		if resp.Error == "" {
			t.Fatal("error is empty, want the FindPrinter failure reason")
		}
		if len(resp.Checked) == 0 {
			t.Fatal("checked list is empty, want the probed strategies")
		}
	})
}

// TestCovinfraHandleAIStatus covers the method guard, the all-clients-missing
// report, and the all-clients-healthy report.
func TestCovinfraHandleAIStatus(t *testing.T) {
	t.Run("wrong method", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handleAIStatus(w, httptest.NewRequest(http.MethodPost, "/system/ai-status", nil))
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", w.Code)
		}
	})
	t.Run("no clients configured", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handleAIStatus(w, httptest.NewRequest(http.MethodGet, "/system/ai-status", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
		}
		var resp struct {
			AllOK     bool `json:"all_ok"`
			Embedding struct {
				OK    bool   `json:"ok"`
				Error string `json:"error"`
			} `json:"embedding"`
			Chat struct {
				OK    bool   `json:"ok"`
				Error string `json:"error"`
			} `json:"chat"`
			OCR struct {
				OK bool `json:"ok"`
			} `json:"ocr"`
			STT struct {
				OK bool `json:"ok"`
			} `json:"stt"`
			VSS struct {
				Available bool `json:"available"`
			} `json:"vss"`
			Tiers    map[string]any `json:"tiers"`
			Features map[string]any `json:"features"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.AllOK {
			t.Fatal("all_ok = true with no clients configured")
		}
		if resp.Embedding.OK || resp.Embedding.Error == "" {
			t.Errorf("embedding = %+v, want ok=false with error", resp.Embedding)
		}
		if resp.Chat.OK || resp.Chat.Error == "" {
			t.Errorf("chat = %+v, want ok=false with error", resp.Chat)
		}
		if resp.OCR.OK || resp.STT.OK {
			t.Errorf("ocr/stt ok with nil clients: %+v %+v", resp.OCR, resp.STT)
		}
		if len(resp.Tiers) != 4 {
			t.Errorf("tiers = %v, want 4 entries", resp.Tiers)
		}
		if len(resp.Features) != 5 {
			t.Errorf("features = %v, want 5 entries", resp.Features)
		}
	})
	t.Run("all clients healthy", func(t *testing.T) {
		s := newTestServer(t)
		s.llm = newMockEmbedder()
		s.titleClient = stubTitleGenerator{title: "T"}
		s.ocrClient = mockOCR{text: "x"}
		s.sttClient = mockSTT{text: "x"}
		w := httptest.NewRecorder()
		s.handleAIStatus(w, httptest.NewRequest(http.MethodGet, "/system/ai-status", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
		}
		var resp struct {
			AllOK     bool `json:"all_ok"`
			Embedding struct {
				OK bool `json:"ok"`
			} `json:"embedding"`
			Chat struct {
				OK bool `json:"ok"`
			} `json:"chat"`
			OCR struct {
				OK bool `json:"ok"`
			} `json:"ocr"`
			STT struct {
				OK bool `json:"ok"`
			} `json:"stt"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if !resp.AllOK || !resp.Embedding.OK || !resp.Chat.OK || !resp.OCR.OK || !resp.STT.OK {
			t.Fatalf("expected all healthy, got %+v", resp)
		}
	})
}

// --- S3 leftover cleanup ---

// TestCovinfraHandleDeleteUnknownS3Files covers the guards and the
// unknown-object deletion against the fake store.
func TestCovinfraHandleDeleteUnknownS3Files(t *testing.T) {
	t.Run("wrong method", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handleDeleteUnknownS3Files(w, httptest.NewRequest(http.MethodGet, "/maintenance/delete-unknown-s3-files", nil))
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", w.Code)
		}
	})
	t.Run("media not enabled", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handleDeleteUnknownS3Files(w, httptest.NewRequest(http.MethodPost, "/maintenance/delete-unknown-s3-files", nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", w.Code)
		}
	})
	t.Run("deletes only unknown objects", func(t *testing.T) {
		s := newTestServer(t)
		store := covinfraAttachMedia(t, s)
		// Known object: referenced by a live files row.
		if _, err := s.db.Exec(`INSERT INTO files (storage_key, filename, mime_type, size_bytes, ciphertext_sha256, aes_key, aes_nonce)
			VALUES ('files/known.bin', 'known.bin', 'application/octet-stream', 3, 'x', ?, ?)`, []byte("k"), []byte("n")); err != nil {
			t.Fatalf("insert known file: %v", err)
		}
		store.objects["primary/files/known.bin"] = []byte("known")
		store.objects["primary/files/unknown.bin"] = []byte("orphan")

		w := httptest.NewRecorder()
		s.handleDeleteUnknownS3Files(w, httptest.NewRequest(http.MethodPost, "/maintenance/delete-unknown-s3-files", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
		}
		var resp struct {
			Deleted int `json:"deleted"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.Deleted != 1 {
			t.Fatalf("deleted = %d, want 1 (only the unknown object)", resp.Deleted)
		}
		if _, ok := store.objects["primary/files/known.bin"]; !ok {
			t.Fatal("known object was deleted — reference check broken")
		}
		if _, ok := store.objects["primary/files/unknown.bin"]; ok {
			t.Fatal("unknown object was not deleted")
		}
	})
}

// --- Server stats ---

// TestCovinfraHandleServerStats covers the method guard, the default report
// shape, aggregate counts, the backup-enabled branch, and the DB-failure
// fallbacks.
func TestCovinfraHandleServerStats(t *testing.T) {
	t.Run("wrong method", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handleServerStats(w, httptest.NewRequest(http.MethodPost, "/system/stats", nil))
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", w.Code)
		}
	})
	t.Run("default report", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handleServerStats(w, httptest.NewRequest(http.MethodGet, "/system/stats", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
		}
		var resp map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		for _, key := range []string{"vss_notes_count", "vss_ocr_count", "vss_stt_count", "vss_available", "total_notes", "db_size_bytes", "media_size_bytes", "mcp_tunnel", "backup_count", "backup_size_bytes", "backup_error"} {
			if _, ok := resp[key]; !ok {
				t.Errorf("response missing key %q", key)
			}
		}
		if resp["total_notes"].(float64) != 0 {
			t.Errorf("total_notes = %v, want 0", resp["total_notes"])
		}
		if resp["backup_error"] != "Backups not enabled" {
			t.Errorf("backup_error = %v, want 'Backups not enabled'", resp["backup_error"])
		}
		tunnel, ok := resp["mcp_tunnel"].(map[string]any)
		if !ok || tunnel["enabled"] != false {
			t.Errorf("mcp_tunnel = %v, want {enabled:false}", resp["mcp_tunnel"])
		}
	})
	t.Run("aggregates notes and media size", func(t *testing.T) {
		s := newTestServer(t)
		if _, err := s.db.Exec(`INSERT INTO notes (title) VALUES ('a')`); err != nil {
			t.Fatalf("insert note: %v", err)
		}
		covinfraInsertFileRowFull(t, s, "sized.bin", "application/octet-stream", false)
		w := httptest.NewRecorder()
		s.handleServerStats(w, httptest.NewRequest(http.MethodGet, "/system/stats", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
		var resp map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp["total_notes"].(float64) != 1 {
			t.Errorf("total_notes = %v, want 1", resp["total_notes"])
		}
		if resp["media_size_bytes"].(float64) != 3 {
			t.Errorf("media_size_bytes = %v, want 3", resp["media_size_bytes"])
		}
	})
	t.Run("backup stats when enabled", func(t *testing.T) {
		s := newTestServer(t)
		store := newFakeMediaStore()
		store.objects["primary/backups/b1.db.enc"] = make([]byte, 100)
		s.backupService = backup.NewService(s.db.DB, store, []media.EndpointConfig{{ID: "primary"}}, make([]byte, 32))
		w := httptest.NewRecorder()
		s.handleServerStats(w, httptest.NewRequest(http.MethodGet, "/system/stats", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
		}
		var resp map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp["backup_count"].(float64) != 1 {
			t.Errorf("backup_count = %v, want 1", resp["backup_count"])
		}
		if resp["backup_size_bytes"].(float64) != 100 {
			t.Errorf("backup_size_bytes = %v, want 100", resp["backup_size_bytes"])
		}
		if _, hasErr := resp["backup_error"]; hasErr {
			t.Errorf("backup_error present on success: %v", resp["backup_error"])
		}
	})
	t.Run("db failure degrades to -1 sentinels", func(t *testing.T) {
		// Failure mode prevented: a broken DB must not 500 the stats page;
		// the UI renders -1 sentinels for the unreachable aggregates.
		s := newTestServer(t)
		if err := s.db.Close(); err != nil {
			t.Fatalf("close db: %v", err)
		}
		w := httptest.NewRecorder()
		s.handleServerStats(w, httptest.NewRequest(http.MethodGet, "/system/stats", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
		}
		var resp map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp["total_notes"].(float64) != -1 {
			t.Errorf("total_notes = %v, want -1 on DB failure", resp["total_notes"])
		}
		if resp["media_size_bytes"].(float64) != -1 {
			t.Errorf("media_size_bytes = %v, want -1 on DB failure", resp["media_size_bytes"])
		}
	})
}
