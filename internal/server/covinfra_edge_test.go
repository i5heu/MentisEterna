package server

// Round-2 coverage tests: fault-injection branches (dropped tables, closed
// DBs, RAISE(FAIL) triggers, broken media services) across admin.go,
// chunked_upload.go, ingest.go, live.go, and live_device_queue.go.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/internal/config"
	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/internal/mcptunnel"
	"github.com/i5heu/MentisEterna/internal/media"
)

// --- admin.go: handleDeleteSearchLeftovers error branches ---

// TestCovinfraHandleDeleteSearchLeftoversErrorBranches forces each DELETE to
// fail in turn (closed DB / dropped tables) and asserts the honest 500.
func TestCovinfraHandleDeleteSearchLeftoversErrorBranches(t *testing.T) {
	newVSSServer := func(t *testing.T) *Server {
		s := newTestServer(t)
		if !s.db.VSSAvailable() {
			t.Skip("sqlite-vec extension not available")
		}
		return s
	}
	post := func(s *Server) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		s.handleDeleteSearchLeftovers(w, httptest.NewRequest(http.MethodPost, "/maintenance/delete-search-leftovers", nil))
		return w
	}

	t.Run("first delete fails on closed DB", func(t *testing.T) {
		s := newVSSServer(t)
		if err := s.db.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		w := post(s)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "vss_note_search") {
			t.Fatalf("status = %d body %s, want 500 mentioning vss_note_search", w.Code, w.Body.String())
		}
	})
	t.Run("notes table dropped fails the chunks delete", func(t *testing.T) {
		// The vss_note_search delete does not reference notes, so it
		// succeeds; the note_search_chunks delete's subquery then fails.
		s := newVSSServer(t)
		if _, err := s.db.Exec(`DROP TABLE notes`); err != nil {
			t.Fatalf("drop notes: %v", err)
		}
		w := post(s)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "note_search_chunks") {
			t.Fatalf("status = %d body %s, want 500 mentioning note_search_chunks", w.Code, w.Body.String())
		}
	})
	t.Run("vss_notes dropped", func(t *testing.T) {
		s := newVSSServer(t)
		if _, err := s.db.Exec(`DROP TABLE vss_notes`); err != nil {
			t.Fatalf("drop vss_notes: %v", err)
		}
		w := post(s)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "vss_notes") {
			t.Fatalf("status = %d body %s, want 500 mentioning vss_notes", w.Code, w.Body.String())
		}
	})
	t.Run("vss_files_ocr dropped", func(t *testing.T) {
		s := newVSSServer(t)
		if _, err := s.db.Exec(`DROP TABLE vss_files_ocr`); err != nil {
			t.Fatalf("drop vss_files_ocr: %v", err)
		}
		w := post(s)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "vss_files_ocr") {
			t.Fatalf("status = %d body %s, want 500 mentioning vss_files_ocr", w.Code, w.Body.String())
		}
	})
	t.Run("vss_files_stt dropped", func(t *testing.T) {
		s := newVSSServer(t)
		if _, err := s.db.Exec(`DROP TABLE vss_files_stt`); err != nil {
			t.Fatalf("drop vss_files_stt: %v", err)
		}
		w := post(s)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "vss_files_stt") {
			t.Fatalf("status = %d body %s, want 500 mentioning vss_files_stt", w.Code, w.Body.String())
		}
	})
}

// --- admin.go: reindex query-error branches ---

// TestCovinfraHandleReindexNotesQueryError covers the 500 on a failing
// notes query (closed DB).
func TestCovinfraHandleReindexNotesQueryError(t *testing.T) {
	s := newTestServer(t)
	if !s.db.VSSAvailable() {
		t.Skip("sqlite-vec extension not available")
	}
	s.llm = newMockEmbedder()
	if err := s.db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	w := httptest.NewRecorder()
	s.handleReindexNotes(w, httptest.NewRequest(http.MethodPost, "/maintenance/reindex", nil))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 (body %s)", w.Code, w.Body.String())
	}
}

// TestCovinfraHandleReindexOCRErrorBranches covers the query-error 500 and
// the sync_ocr_embedding enqueue-failure skip.
func TestCovinfraHandleReindexOCRErrorBranches(t *testing.T) {
	t.Run("query error", func(t *testing.T) {
		s := newTestServer(t)
		covinfraAttachMedia(t, s)
		s.ocrClient = mockOCR{text: "x"}
		if err := s.db.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		w := httptest.NewRecorder()
		s.handleReindexOCR(w, httptest.NewRequest(http.MethodPost, "/maintenance/reindex-ocr", nil))
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500 (body %s)", w.Code, w.Body.String())
		}
	})
	t.Run("embedding enqueue failure skips the file", func(t *testing.T) {
		// Failure mode prevented: a missing sync_ocr_embedding definition
		// must skip just that file (logged), not fail the whole sweep or
		// count a job that was never enqueued.
		s := newTestServer(t)
		if !s.db.VSSAvailable() {
			t.Skip("sqlite-vec extension not available")
		}
		covinfraAttachMedia(t, s)
		s.ocrClient = mockOCR{text: "x"}
		// Deliberately NOT registering _system/sync_ocr_embedding.
		fileID := covinfraInsertFileRowFull(t, s, "no-emb.png", "image/png", false)
		if _, err := s.db.Exec(`INSERT INTO files_ocr (file_id, ocr_text, model) VALUES (?, 'text', 'm')`, fileID); err != nil {
			t.Fatalf("insert files_ocr: %v", err)
		}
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
		if resp.Count != 0 {
			t.Fatalf("count = %d, want 0 (enqueue failed, file skipped)", resp.Count)
		}
	})
}

// TestCovinfraHandleReindexSTTErrorBranches mirrors the OCR error branches
// for STT.
func TestCovinfraHandleReindexSTTErrorBranches(t *testing.T) {
	t.Run("query error", func(t *testing.T) {
		s := newTestServer(t)
		covinfraAttachMedia(t, s)
		s.sttClient = mockSTT{text: "x"}
		if err := s.db.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		w := httptest.NewRecorder()
		s.handleReindexSTT(w, httptest.NewRequest(http.MethodPost, "/maintenance/reindex-stt", nil))
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500 (body %s)", w.Code, w.Body.String())
		}
	})
	t.Run("embedding enqueue failure skips the file", func(t *testing.T) {
		s := newTestServer(t)
		if !s.db.VSSAvailable() {
			t.Skip("sqlite-vec extension not available")
		}
		covinfraAttachMedia(t, s)
		s.sttClient = mockSTT{text: "x"}
		fileID := covinfraInsertFileRowFull(t, s, "no-emb.m4a", "audio/mp4", false)
		if _, err := s.db.Exec(`INSERT INTO files_stt (file_id, stt_text, model) VALUES (?, 'text', 'm')`, fileID); err != nil {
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
		if resp.Count != 0 {
			t.Fatalf("count = %d, want 0 (enqueue failed, file skipped)", resp.Count)
		}
	})
}

// TestCovinfraHandleReindexAllQueryErrors covers the 500 branches of the
// reindex-all handlers on a failing query.
func TestCovinfraHandleReindexAllQueryErrors(t *testing.T) {
	t.Run("ocr", func(t *testing.T) {
		s := newTestServer(t)
		covinfraAttachMedia(t, s)
		s.ocrClient = mockOCR{text: "x"}
		if err := s.db.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		w := httptest.NewRecorder()
		s.handleReindexAllOCR(w, httptest.NewRequest(http.MethodPost, "/maintenance/reindex-ocr-all", nil))
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", w.Code)
		}
	})
	t.Run("stt", func(t *testing.T) {
		s := newTestServer(t)
		covinfraAttachMedia(t, s)
		s.sttClient = mockSTT{text: "x"}
		if err := s.db.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		w := httptest.NewRecorder()
		s.handleReindexAllSTT(w, httptest.NewRequest(http.MethodPost, "/maintenance/reindex-stt-all", nil))
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", w.Code)
		}
	})
}

// --- admin.go: printer status connected branch ---

// TestCovinfraHandlePrinterStatusConnected covers the connected=true branch
// by pointing the configured printer device at a plain writable file
// (NewFilePrinter only needs O_WRONLY open to succeed).
func TestCovinfraHandlePrinterStatusConnected(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	dev := filepath.Join(t.TempDir(), "fake-printer.dev")
	if err := os.WriteFile(dev, []byte(""), 0644); err != nil {
		t.Fatalf("write fake device: %v", err)
	}
	config.Get().Printer.Device = dev

	s := newTestServer(t)
	w := httptest.NewRecorder()
	s.handlePrinterStatus(w, httptest.NewRequest(http.MethodGet, "/system/printer-status", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}
	var resp struct {
		Connected bool   `json:"connected"`
		Error     string `json:"error"`
		Method    string `json:"method"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !resp.Connected {
		t.Fatalf("connected = false with a writable configured device: %s", w.Body.String())
	}
	if resp.Error != "" {
		t.Fatalf("error = %q, want empty on success", resp.Error)
	}
}

// --- admin.go: S3 cleanup + server stats error/optional branches ---

// TestCovinfraHandleDeleteUnknownS3FilesError covers the 500 when the
// known-keys query fails.
func TestCovinfraHandleDeleteUnknownS3FilesError(t *testing.T) {
	s := newTestServer(t)
	covinfraAttachMedia(t, s)
	if err := s.db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	w := httptest.NewRecorder()
	s.handleDeleteUnknownS3Files(w, httptest.NewRequest(http.MethodPost, "/maintenance/delete-unknown-s3-files", nil))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 (body %s)", w.Code, w.Body.String())
	}
}

// TestCovinfraHandleServerStatsOptionalBranches covers the db_size stat on an
// existing database file and the mcp_tunnel status block.
func TestCovinfraHandleServerStatsOptionalBranches(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)

	s := newTestServer(t)
	// Point the stats at a real file of known size.
	dbFile := filepath.Join(t.TempDir(), "stats.db")
	if err := os.WriteFile(dbFile, make([]byte, 4096), 0644); err != nil {
		t.Fatalf("write db file: %v", err)
	}
	config.Get().Database.Path = dbFile
	// A constructed (never Run) tunnel client reports enabled + URL.
	s.mcpTunnel = mcptunnel.New(mcptunnel.Config{URL: "wss://relay.example/tunnel", Token: "t"})

	w := httptest.NewRecorder()
	s.handleServerStats(w, httptest.NewRequest(http.MethodGet, "/system/stats", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp["db_size_bytes"].(float64) != 4096 {
		t.Fatalf("db_size_bytes = %v, want 4096", resp["db_size_bytes"])
	}
	tunnel, ok := resp["mcp_tunnel"].(map[string]any)
	if !ok {
		t.Fatalf("mcp_tunnel missing: %v", resp)
	}
	if tunnel["enabled"] != true || tunnel["url"] != "wss://relay.example/tunnel" {
		t.Fatalf("mcp_tunnel = %v, want enabled with the configured URL", tunnel)
	}
	if tunnel["connected"] != false {
		t.Fatalf("mcp_tunnel.connected = %v, want false (never Run)", tunnel["connected"])
	}
}

// --- chunked_upload.go: finalize I/O fault branches ---

// TestCovinfraFinalizeChunkedUploadSessionIOErrors covers the assembled-file
// creation failure and the media-layer failure branches.
func TestCovinfraFinalizeChunkedUploadSessionIOErrors(t *testing.T) {
	t.Run("assembled file cannot be created", func(t *testing.T) {
		// Failure mode prevented: an unwritable chunk directory must fail
		// the session loudly (status=failed) instead of persisting a
		// truncated file.
		s, _ := newTestServerWithMedia(t)
		noteID := covinfraCreateNoteDirect(t, s, "fin-io-err")
		uploadID := "covinfra-io-" + fmt.Sprintf("%d", time.Now().UnixNano())
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{totalChunks: 1, chunksDone: "[0]"})
		// A regular FILE at the chunk-dir path makes os.Create(dir/assembled)
		// fail with ENOTDIR.
		if err := os.MkdirAll(filepath.Dir(chunksDir(uploadID)), 0700); err != nil {
			t.Fatalf("mkdir parent: %v", err)
		}
		if err := os.WriteFile(chunksDir(uploadID), []byte("i am a file"), 0600); err != nil {
			t.Fatalf("write blocker file: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(chunksDir(uploadID)) })

		_, _, err := s.finalizeChunkedUploadSession(noteID, uploadID)
		if err == nil || !strings.Contains(err.Error(), "create assembled file") {
			t.Fatalf("err = %v, want create-assembled-file", err)
		}
		if got := covinfraSessionStatus(t, s, uploadID); got != "failed" {
			t.Fatalf("status = %q, want failed", got)
		}
	})
	t.Run("media layer failure marks failed", func(t *testing.T) {
		s, _ := newTestServerWithMedia(t)
		noteID := covinfraCreateNoteDirect(t, s, "fin-media-err")
		uploadID := "covinfra-media-" + fmt.Sprintf("%d", time.Now().UnixNano())
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{totalChunks: 1, chunksDone: "[0]"})
		covinfraWriteChunkFile(t, uploadID, 0, []byte("hello world"))
		// Swap in a media service whose own DB is closed: the session row
		// loads fine (s.db is open) but CreateAttachment fails.
		broken, err := db.OpenInMemory()
		if err != nil {
			t.Fatalf("open broken db: %v", err)
		}
		if err := broken.Close(); err != nil {
			t.Fatalf("close broken db: %v", err)
		}
		s.mediaService = media.NewService(broken, media.Config{CacheDir: t.TempDir()})

		_, _, err = s.finalizeChunkedUploadSession(noteID, uploadID)
		if err == nil {
			t.Fatal("expected media-layer error")
		}
		if got := covinfraSessionStatus(t, s, uploadID); got != "failed" {
			t.Fatalf("status = %q, want failed", got)
		}
	})
}

// TestCovinfraMaybeAutoFinishFailure covers the auto-finish goroutine's
// error-log branch: a complete session whose chunk file is missing fails
// finalization asynchronously and marks the session failed.
func TestCovinfraMaybeAutoFinishFailure(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "autofinish-fail")
	uploadID := "covinfra-af-" + fmt.Sprintf("%d", time.Now().UnixNano())
	covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{totalChunks: 1, chunksDone: "[0]"})
	// No chunk file on disk: finalize fails with "missing chunk 0".

	s.maybeAutoFinishChunkedUpload(noteID, uploadID, 1, 1)

	deadline := time.Now().Add(5 * time.Second)
	for {
		if got := covinfraSessionStatus(t, s, uploadID); got == "failed" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("auto-finish never marked the session failed")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// --- chunked_upload.go: pending/cleanup query-error branches ---

// TestCovinfraHandleChunkedPendingQueryError covers the 500 on a failing
// session query.
func TestCovinfraHandleChunkedPendingQueryError(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "pending-err")
	if err := s.db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	w := httptest.NewRecorder()
	s.handleChunkedPending(w, httptest.NewRequest(http.MethodGet, "/x", nil), noteID)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 (body %s)", w.Code, w.Body.String())
	}
}

// TestCovinfraCleanupExpiredUploadSessionsQueryError covers the error returned
// on a failing cleanup query.
func TestCovinfraCleanupExpiredUploadSessionsQueryError(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	if err := s.db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := s.CleanupExpiredUploadSessions(); err == nil {
		t.Fatal("expected cleanup query error")
	}
}

// --- ingest.go: insertIngestNote error branches ---

// TestCovinfraInsertIngestNoteErrors covers the notes-insert failure (FK
// violation via bogus parent) and the updates-insert failure (trigger),
// including rollback verification.
func TestCovinfraInsertIngestNoteErrors(t *testing.T) {
	t.Run("bogus parent violates FK", func(t *testing.T) {
		s, _ := newTestServerWithMedia(t)
		bogus := int64(999999)
		if _, err := s.insertIngestNote(context.Background(), "x", &bogus); err == nil {
			t.Fatal("expected FK error for bogus parent")
		}
	})
	t.Run("updates insert failure rolls back the note", func(t *testing.T) {
		// Failure mode prevented: a half-created ingest note (row without
		// its body update) must never persist — the transaction rolls back.
		s, _ := newTestServerWithMedia(t)
		if _, err := s.db.Exec(`CREATE TRIGGER covinfra_fail_updates BEFORE INSERT ON updates BEGIN SELECT RAISE(FAIL, 'boom'); END`); err != nil {
			t.Fatalf("create trigger: %v", err)
		}
		if _, err := s.insertIngestNote(context.Background(), "x", nil); err == nil {
			t.Fatal("expected updates-insert error")
		}
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM notes WHERE title = 'x'`).Scan(&n); err != nil {
			t.Fatalf("count: %v", err)
		}
		if n != 0 {
			t.Fatal("note row persisted despite the failed transaction")
		}
	})
}

// --- live.go: janitor sweep-error + writeLoop send-closed branches ---

// TestCovinfraStartJanitorSweepError covers the initial-sweep error logging
// branch (queue on a closed DB) — the janitor must keep running, not crash.
func TestCovinfraStartJanitorSweepError(t *testing.T) {
	q, d := covinfraNewQueue(t, deviceQueueConfig{TTL: time.Minute})
	if err := d.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	hub := newLiveHub()
	hub.attachDeviceQueue(q)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hub.startJanitor(ctx) // initial sweep fails and is logged; goroutine lives on
	cancel()
}

// TestCovinfraStartJanitorTicker covers the janitor's 30s-ticker branch. The
// interval is hardcoded (no injection point), so the test starts a janitor on
// a queue whose DB is closed at test end and intentionally leaves the
// goroutine running for the process lifetime: when the ticker fires during
// the remainder of the package run, the sweep fails on the closed DB and both
// ticker branches (fire + error log) execute. The test's own assertions do
// not depend on the ticker, so it passes deterministically in any run.
func TestCovinfraStartJanitorTicker(t *testing.T) {
	q, d := covinfraNewQueue(t, deviceQueueConfig{TTL: time.Minute})
	covinfraInsertQueueRow(t, d, "alice", "devB", "devA", "stale", time.Now().UTC().Add(-time.Hour))

	hub := newLiveHub()
	hub.attachDeviceQueue(q)
	// Deliberately NOT canceled: the janitor is a process-lifetime
	// component (Server.Start runs it the same way). t.Cleanup closes the
	// DB when this test returns; the next ticker tick then exercises the
	// sweep-error log branch.
	hub.startJanitor(context.Background())

	// The initial sweep still happens synchronously in the goroutine. Count
	// RAW rows: pendingAfter already filters expired rows, so it cannot
	// prove the sweep deleted anything.
	deadline := time.Now().Add(3 * time.Second)
	for {
		var n int
		if err := d.QueryRow(`SELECT COUNT(*) FROM device_queue`).Scan(&n); err != nil {
			t.Fatalf("count rows: %v", err)
		}
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("initial sweep never ran (rows still present: %d)", n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestCovinfraWriteLoopSendClosed covers the write loop's send-channel-closed
// branch: it writes a close frame and returns.
func TestCovinfraWriteLoopSendClosed(t *testing.T) {
	hub := newLiveHub()
	conn, _ := covinfraWSDial(t)
	c := &liveClient{hub: hub, conn: conn, send: make(chan liveMessage, 16), stop: make(chan struct{})}
	hub.register(c)
	done := make(chan struct{})
	go func() { c.writeLoop(); close(done) }()

	// The send channel is never closed in production (teardown uses stop);
	// closing it here exercises the defensive ok=false branch.
	close(c.send)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("writeLoop did not return after send channel closed")
	}
}

// --- live_device_queue.go: fault-injection branches ---

// TestCovinfraQueueEnqueueInsertError covers the insert-error wrap via a
// RAISE(FAIL) trigger (sweep and count succeed; only the INSERT fails).
func TestCovinfraQueueEnqueueInsertError(t *testing.T) {
	q, d := covinfraNewQueue(t, deviceQueueConfig{TTL: time.Minute})
	if _, err := d.Exec(`CREATE TRIGGER covinfra_fail_queue_ins BEFORE INSERT ON device_queue BEGIN SELECT RAISE(FAIL, 'boom'); END`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	_, err := q.enqueue("alice", "devA", "devB", "teleport", "", "x")
	if !errors.Is(err, ErrDeviceQueueUnavailable) {
		t.Fatalf("err = %v, want ErrDeviceQueueUnavailable", err)
	}
	if !strings.Contains(err.Error(), "insert") {
		t.Fatalf("err = %v, want it to mention the insert", err)
	}
}

// TestCovinfraListDevicesStatsError covers the pendingStatsFor error
// propagation: the registry query succeeds (device_registry intact) while the
// stats query fails (device_queue dropped).
func TestCovinfraListDevicesStatsError(t *testing.T) {
	q, d := covinfraNewQueue(t, deviceQueueConfig{TTL: time.Minute})
	if err := q.registerSeen("alice", "dev1"); err != nil {
		t.Fatalf("registerSeen: %v", err)
	}
	if _, err := d.Exec(`DROP TABLE device_queue`); err != nil {
		t.Fatalf("drop device_queue: %v", err)
	}
	_, err := q.listDevices("alice")
	if !errors.Is(err, ErrDeviceQueueUnavailable) {
		t.Fatalf("err = %v, want ErrDeviceQueueUnavailable", err)
	}
}
