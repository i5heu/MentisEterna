package server

// Coverage tests for ingest.go: the audio/handwritten ingest endpoints'
// remaining error paths, the enqueue helpers, appendNoteText,
// finalizeIngestNote, and the two ingest job tasks. Existing ingest_test.go
// covers the primary happy paths and the STT/OCR-failure sketches.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/internal/llm"
	"github.com/i5heu/MentisEterna/internal/media"
)

// covinfraGeneratorFunc adapts a function to llm.Generator so tests can give
// GenerateTitle side effects (e.g. deleting the note mid-finalize).
type covinfraGeneratorFunc func(string) (string, error)

func (f covinfraGeneratorFunc) GenerateTitle(s string) (string, error) { return f(s) }

// --- Audio ingest handler error paths ---

// TestCovinfraHandleAudioIngestErrorPaths covers the branches
// ingest_test.go misses: method guard, STT-not-configured, missing file
// field, oversized body, and form-sourced parent_id validation.
func TestCovinfraHandleAudioIngestErrorPaths(t *testing.T) {
	t.Run("wrong method", func(t *testing.T) {
		s, _ := newTestServerWithMedia(t)
		s.ingestToken = "secret"
		s.sttClient = mockSTT{text: "x"}
		req := httptest.NewRequest(http.MethodGet, "/ingest/audio", nil)
		req.Header.Set("Authorization", "Bearer secret")
		w := httptest.NewRecorder()
		s.handleAudioIngest(w, req)
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", w.Code)
		}
	})
	t.Run("media service not configured", func(t *testing.T) {
		// Failure mode prevented: without a media service the ingest would
		// create a note it can never attach audio to.
		s := newTestServer(t)
		s.ingestToken = "secret"
		s.sttClient = mockSTT{text: "x"}
		ct, body := ingestMultipartBody("recording.m4a", fakeM4A(), nil)
		req := httptest.NewRequest(http.MethodPost, "/ingest/audio", body)
		req.Header.Set("Content-Type", ct)
		req.Header.Set("Authorization", "Bearer secret")
		w := httptest.NewRecorder()
		s.handleAudioIngest(w, req)
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", w.Code)
		}
	})
	t.Run("stt client not configured", func(t *testing.T) {
		s, _ := newTestServerWithMedia(t)
		s.ingestToken = "secret"
		ct, body := ingestMultipartBody("recording.m4a", fakeM4A(), nil)
		req := httptest.NewRequest(http.MethodPost, "/ingest/audio", body)
		req.Header.Set("Content-Type", ct)
		req.Header.Set("Authorization", "Bearer secret")
		w := httptest.NewRecorder()
		s.handleAudioIngest(w, req)
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", w.Code)
		}
	})

	s, _ := newTestServerWithMedia(t)
	s.ingestToken = "secret"
	s.sttClient = mockSTT{text: "x"}

	t.Run("missing file field", func(t *testing.T) {
		ct, body := ingestMultipartBodyWrongField("recording.m4a", fakeM4A())
		req := httptest.NewRequest(http.MethodPost, "/ingest/audio", body)
		req.Header.Set("Content-Type", ct)
		req.Header.Set("Authorization", "Bearer secret")
		w := httptest.NewRecorder()
		s.handleAudioIngest(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 (body %s)", w.Code, w.Body.String())
		}
	})
	t.Run("oversized body", func(t *testing.T) {
		s.cfg.MaxUploadBytes = 64
		defer func() { s.cfg.MaxUploadBytes = 8 << 20 }()
		ct, body := ingestMultipartBody("recording.m4a", make([]byte, 4096), nil)
		req := httptest.NewRequest(http.MethodPost, "/ingest/audio", body)
		req.Header.Set("Content-Type", ct)
		req.Header.Set("Authorization", "Bearer secret")
		w := httptest.NewRecorder()
		s.handleAudioIngest(w, req)
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413 (body %s)", w.Code, w.Body.String())
		}
	})
	t.Run("invalid parent_id from form", func(t *testing.T) {
		// Failure mode prevented: a non-numeric parent must be rejected
		// before any note is created.
		ct, body := ingestMultipartBody("recording.m4a", fakeM4A(), map[string]string{"parent_id": "abc"})
		req := httptest.NewRequest(http.MethodPost, "/ingest/audio", body)
		req.Header.Set("Content-Type", ct)
		req.Header.Set("Authorization", "Bearer secret")
		w := httptest.NewRecorder()
		s.handleAudioIngest(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 (body %s)", w.Code, w.Body.String())
		}
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM notes`).Scan(&n); err != nil {
			t.Fatalf("count notes: %v", err)
		}
		if n != 0 {
			t.Fatalf("notes created despite invalid parent_id: %d", n)
		}
	})
	t.Run("negative parent_id from form", func(t *testing.T) {
		ct, body := ingestMultipartBody("recording.m4a", fakeM4A(), map[string]string{"parent_id": "-3"})
		req := httptest.NewRequest(http.MethodPost, "/ingest/audio", body)
		req.Header.Set("Content-Type", ct)
		req.Header.Set("Authorization", "Bearer secret")
		w := httptest.NewRecorder()
		s.handleAudioIngest(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", w.Code)
		}
	})
}

// ingestMultipartBodyWrongField builds a multipart body whose file field is
// not named "file" (exercises the missing-file branch).
func ingestMultipartBodyWrongField(filename string, data []byte) (string, *strings.Reader) {
	var buf strings.Builder
	buf.WriteString("--x\r\nContent-Disposition: form-data; name=\"wrong\"; filename=\"" + filename + "\"\r\n\r\n")
	buf.Write(data)
	buf.WriteString("\r\n--x--\r\n")
	return "multipart/form-data; boundary=x", strings.NewReader(buf.String())
}

// TestCovinfraHandleAudioIngestFormFields covers the form-sourced title and
// parent_id happy paths.
func TestCovinfraHandleAudioIngestFormFields(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	s.ingestToken = "secret"
	s.sttClient = mockSTT{text: "x"}

	parentID := covinfraCreateNoteDirect(t, s, "ingest-parent")

	ct, body := ingestMultipartBody("recording.m4a", fakeM4A(), map[string]string{
		"title":     "My Recording",
		"parent_id": fmt.Sprintf("%d", parentID),
	})
	req := httptest.NewRequest(http.MethodPost, "/ingest/audio", body)
	req.Header.Set("Content-Type", ct)
	req.Header.Set("Authorization", "Bearer secret")
	w := httptest.NewRecorder()
	s.handleAudioIngest(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 (body %s)", w.Code, w.Body.String())
	}
	var resp struct {
		Note NoteDetail `json:"note"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Note.Title != "My Recording" {
		t.Fatalf("title = %q, want 'My Recording'", resp.Note.Title)
	}
	if resp.Note.ParentID == nil || *resp.Note.ParentID != parentID {
		t.Fatalf("parent_id = %v, want %d", resp.Note.ParentID, parentID)
	}
}

// --- Handwritten ingest handler error paths ---

// TestCovinfraHandleHandwrittenIngestErrorPaths mirrors the audio error
// paths for the OCR ingest endpoint.
func TestCovinfraHandleHandwrittenIngestErrorPaths(t *testing.T) {
	t.Run("wrong method", func(t *testing.T) {
		s, _ := newTestServerWithMedia(t)
		s.ingestToken = "secret"
		s.ocrClient = mockOCR{text: "x"}
		req := httptest.NewRequest(http.MethodGet, "/ingest/handwritten", nil)
		req.Header.Set("Authorization", "Bearer secret")
		w := httptest.NewRecorder()
		s.handleHandwrittenIngest(w, req)
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", w.Code)
		}
	})
	t.Run("media service not configured", func(t *testing.T) {
		s := newTestServer(t)
		s.ingestToken = "secret"
		s.ocrClient = mockOCR{text: "x"}
		ct, body := ingestMultipartBody("note.png", fakePNG(), nil)
		req := httptest.NewRequest(http.MethodPost, "/ingest/handwritten", body)
		req.Header.Set("Content-Type", ct)
		req.Header.Set("Authorization", "Bearer secret")
		w := httptest.NewRecorder()
		s.handleHandwrittenIngest(w, req)
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", w.Code)
		}
	})

	s, _ := newTestServerWithMedia(t)
	s.ingestToken = "secret"
	s.ocrClient = mockOCR{text: "x"}

	t.Run("missing file field", func(t *testing.T) {
		ct, wrongBody := ingestMultipartBodyWrongField("note.png", fakePNG())
		req := httptest.NewRequest(http.MethodPost, "/ingest/handwritten", wrongBody)
		req.Header.Set("Content-Type", ct)
		req.Header.Set("Authorization", "Bearer secret")
		w := httptest.NewRecorder()
		s.handleHandwrittenIngest(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 (body %s)", w.Code, w.Body.String())
		}
	})
	t.Run("oversized body", func(t *testing.T) {
		s.cfg.MaxUploadBytes = 64
		defer func() { s.cfg.MaxUploadBytes = 8 << 20 }()
		ct, body := ingestMultipartBody("note.png", make([]byte, 4096), nil)
		req := httptest.NewRequest(http.MethodPost, "/ingest/handwritten", body)
		req.Header.Set("Content-Type", ct)
		req.Header.Set("Authorization", "Bearer secret")
		w := httptest.NewRecorder()
		s.handleHandwrittenIngest(w, req)
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413", w.Code)
		}
	})
	t.Run("invalid parent_id from form", func(t *testing.T) {
		ct, body := ingestMultipartBody("note.png", fakePNG(), map[string]string{"parent_id": "0"})
		req := httptest.NewRequest(http.MethodPost, "/ingest/handwritten", body)
		req.Header.Set("Content-Type", ct)
		req.Header.Set("Authorization", "Bearer secret")
		w := httptest.NewRecorder()
		s.handleHandwrittenIngest(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", w.Code)
		}
	})
}

// --- writeIngestResponse ---

// TestCovinfraWriteIngestResponseError pins the scanSummary failure branch:
// a note that vanished before the response is built must produce a 500, not
// a half-written 201.
func TestCovinfraWriteIngestResponseError(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	w := httptest.NewRecorder()
	s.writeIngestResponse(w, 999999, media.FileRecord{ID: 1, Filename: "x.m4a", MimeType: "audio/mp4", SizeBytes: 3}, nil)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", w.Code)
	}
}

// --- insertIngestNote ---

// TestCovinfraInsertIngestNote covers the parent/no-parent shapes and the
// DB-failure error return.
func TestCovinfraInsertIngestNote(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	parentID := covinfraCreateNoteDirect(t, s, "ingest-insert-parent")

	t.Run("without parent", func(t *testing.T) {
		id, err := s.insertIngestNote(context.Background(), "plain", nil, false)
		if err != nil {
			t.Fatalf("insert: %v", err)
		}
		var title string
		var parent any
		if err := s.db.QueryRow(`SELECT title, parent_id FROM notes WHERE id = ?`, id).Scan(&title, &parent); err != nil {
			t.Fatalf("load: %v", err)
		}
		if title != "plain" || parent != nil {
			t.Fatalf("note = (%q, %v), want ('plain', NULL)", title, parent)
		}
		// The empty body update must exist (appendNoteText builds on it).
		var bodyCount int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM updates WHERE note_id = ?`, id).Scan(&bodyCount); err != nil {
			t.Fatalf("count updates: %v", err)
		}
		if bodyCount != 1 {
			t.Fatalf("updates = %d, want 1 empty body row", bodyCount)
		}
	})
	t.Run("with parent", func(t *testing.T) {
		id, err := s.insertIngestNote(context.Background(), "child", &parentID, false)
		if err != nil {
			t.Fatalf("insert: %v", err)
		}
		var gotParent int64
		if err := s.db.QueryRow(`SELECT parent_id FROM notes WHERE id = ?`, id).Scan(&gotParent); err != nil {
			t.Fatalf("load: %v", err)
		}
		if gotParent != parentID {
			t.Fatalf("parent_id = %d, want %d", gotParent, parentID)
		}
	})
	t.Run("db failure returns error", func(t *testing.T) {
		s2, _ := newTestServerWithMedia(t)
		if err := s2.db.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		if _, err := s2.insertIngestNote(context.Background(), "x", nil, false); err == nil {
			t.Fatal("expected error on closed DB")
		}
	})
}

// --- enqueue helpers ---

// TestCovinfraEnqueueToNoteHelpers covers the nil-guard no-ops, the success
// enqueue, and the logged enqueue failure of enqueueSTTToNote/enqueueOCRToNote.
func TestCovinfraEnqueueToNoteHelpers(t *testing.T) {
	t.Run("nil jobManager is a no-op", func(t *testing.T) {
		// newTestServerWithMedia builds the Server literal without a
		// jobManager — the guards must keep this panic-free.
		s, _ := newTestServerWithMedia(t)
		s.sttClient = mockSTT{text: "x"}
		s.ocrClient = mockOCR{text: "x"}
		s.enqueueSTTToNote(1, 2, "")
		s.enqueueOCRToNote(1, 2, "")
	})
	t.Run("nil mediaService is a no-op", func(t *testing.T) {
		s := newTestServer(t)
		s.sttClient = mockSTT{text: "x"}
		s.ocrClient = mockOCR{text: "x"}
		s.enqueueSTTToNote(1, 2, "")
		s.enqueueOCRToNote(1, 2, "")
	})
	t.Run("nil stt/ocr client is a no-op", func(t *testing.T) {
		s := newTestServer(t)
		covinfraAttachMedia(t, s)
		s.enqueueSTTToNote(1, 2, "")
		s.enqueueOCRToNote(1, 2, "")
	})
	t.Run("success enqueues with full payload", func(t *testing.T) {
		s := newTestServer(t)
		covinfraAttachMedia(t, s)
		s.sttClient = mockSTT{text: "x"}
		s.ocrClient = mockOCR{text: "x"}
		covinfraRegisterJob(t, s, "_media", "stt_to_note")
		covinfraRegisterJob(t, s, "_media", "ocr_to_note")

		s.enqueueSTTToNote(11, 22, "01-02-03")
		s.enqueueOCRToNote(33, 44, "")

		var payload string
		if err := s.db.QueryRow(`SELECT jr.payload FROM job_runs jr JOIN job_definitions jd ON jd.id = jr.job_id WHERE jd.name = 'stt_to_note'`).Scan(&payload); err != nil {
			t.Fatalf("load stt_to_note run: %v", err)
		}
		var p struct {
			FileID     int64  `json:"file_id"`
			NoteID     int64  `json:"note_id"`
			DatePrefix string `json:"date_prefix"`
		}
		if err := json.Unmarshal([]byte(payload), &p); err != nil {
			t.Fatalf("decode payload: %v", err)
		}
		if p.FileID != 11 || p.NoteID != 22 || p.DatePrefix != "01-02-03" {
			t.Fatalf("payload = %+v, want file 11 note 22 prefix 01-02-03", p)
		}
		if n := covinfraCountRuns(t, s, "ocr_to_note", jobs.StatusPlanned); n != 1 {
			t.Fatalf("ocr_to_note runs = %d, want 1", n)
		}
	})
	t.Run("unregistered definition logs and swallows", func(t *testing.T) {
		// Failure mode prevented: a missing job definition must not crash
		// the request path that triggered the ingest.
		s := newTestServer(t)
		covinfraAttachMedia(t, s)
		s.sttClient = mockSTT{text: "x"}
		s.ocrClient = mockOCR{text: "x"}
		s.enqueueSTTToNote(1, 2, "")
		s.enqueueOCRToNote(1, 2, "")
		if n := covinfraCountRuns(t, s, "stt_to_note", ""); n != 0 {
			t.Fatalf("stt_to_note runs = %d, want 0", n)
		}
	})
}

// --- appendNoteText ---

// TestCovinfraAppendNoteText covers the no-op, create, append, and FK-error
// branches of appendNoteText.
func TestCovinfraAppendNoteText(t *testing.T) {
	s, _ := newTestServerWithMedia(t)

	t.Run("empty text is a no-op", func(t *testing.T) {
		noteID := covinfraCreateNoteDirect(t, s, "append-empty")
		if err := s.appendNoteTextContext(context.Background(), noteID, "   "); err != nil {
			t.Fatalf("append: %v", err)
		}
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM updates WHERE note_id = ?`, noteID).Scan(&n); err != nil {
			t.Fatalf("count: %v", err)
		}
		if n != 0 {
			t.Fatalf("updates = %d, want 0 for empty text", n)
		}
	})
	t.Run("first text becomes the body", func(t *testing.T) {
		noteID := covinfraCreateNoteDirect(t, s, "append-first")
		if err := s.appendNoteTextContext(context.Background(), noteID, "hello"); err != nil {
			t.Fatalf("append: %v", err)
		}
		var body string
		if err := s.db.QueryRow(`SELECT body FROM updates WHERE note_id = ? ORDER BY id DESC LIMIT 1`, noteID).Scan(&body); err != nil {
			t.Fatalf("load: %v", err)
		}
		if body != "hello" {
			t.Fatalf("body = %q, want 'hello'", body)
		}
	})
	t.Run("second text appends with blank line", func(t *testing.T) {
		// Failure mode prevented: transcripts must accumulate, not
		// overwrite each other.
		noteID := covinfraCreateNoteDirect(t, s, "append-second")
		if _, err := s.db.Exec(`INSERT INTO updates (note_id, body) VALUES (?, ?)`, noteID, "first\n\n"); err != nil {
			t.Fatalf("seed: %v", err)
		}
		if err := s.appendNoteTextContext(context.Background(), noteID, "second"); err != nil {
			t.Fatalf("append: %v", err)
		}
		var body string
		if err := s.db.QueryRow(`SELECT body FROM updates WHERE note_id = ? ORDER BY id DESC LIMIT 1`, noteID).Scan(&body); err != nil {
			t.Fatalf("load: %v", err)
		}
		if body != "first\n\nsecond" {
			t.Fatalf("body = %q, want 'first\\n\\nsecond' (trailing newlines trimmed)", body)
		}
	})
	t.Run("missing note returns the FK error", func(t *testing.T) {
		if err := s.appendNoteTextContext(context.Background(), 999999, "text"); err == nil {
			t.Fatal("expected error appending to a nonexistent note")
		}
	})
}

// --- finalizeIngestNote ---

// TestCovinfraFinalizeIngestNote covers the enrichment matrix: nil clients,
// title failure, empty title, auto-tag failure, tag merge, and the
// note-missing / DB-error returns.
func TestCovinfraFinalizeIngestNote(t *testing.T) {
	ctx := context.Background()

	t.Run("nil clients still force the source tag", func(t *testing.T) {
		s, _ := newTestServerWithMedia(t)
		noteID := covinfraCreateNoteDirect(t, s, "fin-nil-clients")
		if err := s.finalizeIngestNote(ctx, s.db.DB, noteID, "body text", "", audioNoteTag); err != nil {
			t.Fatalf("finalize: %v", err)
		}
		tags, err := loadTags(s.db.DB, noteID)
		if err != nil {
			t.Fatalf("loadTags: %v", err)
		}
		if len(tags) != 1 || tags[0] != audioNoteTag {
			t.Fatalf("tags = %v, want [%s]", tags, audioNoteTag)
		}
	})
	t.Run("title failure is logged not fatal", func(t *testing.T) {
		s, _ := newTestServerWithMedia(t)
		s.titleClient = stubTitleGenerator{err: errors.New("model down")}
		noteID := covinfraCreateNoteDirect(t, s, "fin-title-err")
		if err := s.finalizeIngestNote(ctx, s.db.DB, noteID, "body", "", audioNoteTag); err != nil {
			t.Fatalf("finalize: %v", err)
		}
		var title string
		if err := s.db.QueryRow(`SELECT title FROM notes WHERE id = ?`, noteID).Scan(&title); err != nil {
			t.Fatalf("load: %v", err)
		}
		if title != "fin-title-err" {
			t.Fatalf("title = %q, want unchanged", title)
		}
	})
	t.Run("empty generated title keeps the old one", func(t *testing.T) {
		s, _ := newTestServerWithMedia(t)
		s.titleClient = stubTitleGenerator{title: "   "}
		noteID := covinfraCreateNoteDirect(t, s, "fin-empty-title")
		if err := s.finalizeIngestNote(ctx, s.db.DB, noteID, "body", "01-02-03", audioNoteTag); err != nil {
			t.Fatalf("finalize: %v", err)
		}
		var title string
		if err := s.db.QueryRow(`SELECT title FROM notes WHERE id = ?`, noteID).Scan(&title); err != nil {
			t.Fatalf("load: %v", err)
		}
		if title != "fin-empty-title" {
			t.Fatalf("title = %q, want unchanged (empty generation must not blank it)", title)
		}
	})
	t.Run("auto-tag failure is logged not fatal", func(t *testing.T) {
		s, _ := newTestServerWithMedia(t)
		s.autoTagger = &stubAutoTagGenerator{err: errors.New("tagger down")}
		noteID := covinfraCreateNoteDirect(t, s, "fin-tag-err")
		if err := s.finalizeIngestNote(ctx, s.db.DB, noteID, "body", "", audioNoteTag); err != nil {
			t.Fatalf("finalize: %v", err)
		}
		tags, err := loadTags(s.db.DB, noteID)
		if err != nil {
			t.Fatalf("loadTags: %v", err)
		}
		if len(tags) != 1 || tags[0] != audioNoteTag {
			t.Fatalf("tags = %v, want the forced tag to survive the auto-tag failure", tags)
		}
	})
	t.Run("forced tag merges with existing manual tags", func(t *testing.T) {
		// Failure mode prevented: re-running enrichment must not wipe tags
		// the user added by hand.
		s, _ := newTestServerWithMedia(t)
		noteID := covinfraCreateNoteDirect(t, s, "fin-merge")
		tx, err := s.db.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		if err := saveTags(tx, noteID, []string{"user-tag"}); err != nil {
			t.Fatalf("seed tags: %v", err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("commit: %v", err)
		}
		if err := s.finalizeIngestNote(ctx, s.db.DB, noteID, "body", "", audioNoteTag); err != nil {
			t.Fatalf("finalize: %v", err)
		}
		tags, err := loadTags(s.db.DB, noteID)
		if err != nil {
			t.Fatalf("loadTags: %v", err)
		}
		want := map[string]bool{"user-tag": true, audioNoteTag: true}
		if len(tags) != 2 || !want[tags[0]] || !want[tags[1]] {
			t.Fatalf("tags = %v, want both user-tag and %s", tags, audioNoteTag)
		}
	})
	t.Run("missing note with autoTagger returns errIngestNoteMissing", func(t *testing.T) {
		s, _ := newTestServerWithMedia(t)
		s.autoTagger = &stubAutoTagGenerator{}
		err := s.finalizeIngestNote(ctx, s.db.DB, 999999, "body", "", audioNoteTag)
		if !errors.Is(err, errIngestNoteMissing) {
			t.Fatalf("err = %v, want errIngestNoteMissing", err)
		}
	})
	t.Run("missing note without clients fails the tag save", func(t *testing.T) {
		// loadTags finds nothing (no error), then saveTags hits the FK —
		// the failure must surface, not be swallowed.
		s, _ := newTestServerWithMedia(t)
		err := s.finalizeIngestNote(ctx, s.db.DB, 999999, "body", "", audioNoteTag)
		if err == nil || errors.Is(err, errIngestNoteMissing) {
			t.Fatalf("err = %v, want a tag-save error", err)
		}
		if !strings.Contains(err.Error(), "save tags") {
			t.Fatalf("err = %v, want it to mention save tags", err)
		}
	})
	t.Run("closed DB fails the tag load", func(t *testing.T) {
		s, _ := newTestServerWithMedia(t)
		if err := s.db.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		err := s.finalizeIngestNote(ctx, s.db.DB, 1, "body", "", audioNoteTag)
		if err == nil || !strings.Contains(err.Error(), "load tags") {
			t.Fatalf("err = %v, want a load-tags error", err)
		}
	})
}

// --- ingest job tasks ---

// covinfraUploadAudioFile uploads an M4A through the real attachment handler
// and returns (fileID, noteID).
func covinfraUploadAudioFile(t *testing.T, s *Server) (int64, int64) {
	t.Helper()
	noteID := covinfraCreateNoteDirect(t, s, "ingest-task-note")
	fileID := covinfraUploadFile(t, s, noteID, "", "recording.m4a", "audio/mp4", fakeM4A())
	return fileID, noteID
}

// TestCovinfraIngestSTTToNoteTaskErrors covers the task's guard clauses and
// failure wrapping.
func TestCovinfraIngestSTTToNoteTaskErrors(t *testing.T) {
	t.Run("stt client not configured", func(t *testing.T) {
		s, _ := newTestServerWithMedia(t)
		_, err := s.ingestSTTToNoteTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(`{"file_id":1,"note_id":1}`)})
		if err == nil || !strings.Contains(err.Error(), "not configured") {
			t.Fatalf("err = %v, want not-configured", err)
		}
	})
	t.Run("media service not configured", func(t *testing.T) {
		s := newTestServer(t)
		s.sttClient = mockSTT{text: "x"}
		_, err := s.ingestSTTToNoteTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(`{"file_id":1,"note_id":1}`)})
		if err == nil || !strings.Contains(err.Error(), "not configured") {
			t.Fatalf("err = %v, want not-configured", err)
		}
	})
	t.Run("invalid payload", func(t *testing.T) {
		s, _ := newTestServerWithMedia(t)
		s.sttClient = mockSTT{text: "x"}
		_, err := s.ingestSTTToNoteTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(`{bad`)})
		if err == nil || !strings.Contains(err.Error(), "invalid payload") {
			t.Fatalf("err = %v, want invalid-payload", err)
		}
	})
	t.Run("unknown file returns the pipeline error", func(t *testing.T) {
		s, _ := newTestServerWithMedia(t)
		s.sttClient = mockSTT{text: "x"}
		_, err := s.ingestSTTToNoteTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(`{"file_id":999999,"note_id":1}`)})
		if err == nil {
			t.Fatal("expected error for unknown file")
		}
	})
	t.Run("append failure wraps the note id", func(t *testing.T) {
		// Failure mode prevented: a transcript that cannot be persisted
		// must fail the job (retryable) instead of silently dropping text.
		s, _ := newTestServerWithMedia(t)
		s.sttClient = mockSTT{text: "transcript"}
		fileID, _ := covinfraUploadAudioFile(t, s)
		// note_id 999999 does not exist: appendNoteText hits the FK.
		payload := []byte(fmt.Sprintf(`{"file_id":%d,"note_id":999999}`, fileID))
		_, err := s.ingestSTTToNoteTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: payload})
		if err == nil || !strings.Contains(err.Error(), "append to note 999999") {
			t.Fatalf("err = %v, want append-to-note wrap", err)
		}
	})
	t.Run("note deleted mid-finalize reports the skip", func(t *testing.T) {
		// The title generator deletes the note as a side effect: the
		// auto-tag step then finds it gone and the task must report the
		// benign skip instead of failing the job.
		s, _ := newTestServerWithMedia(t)
		s.sttClient = mockSTT{text: "transcript"}
		fileID, noteID := covinfraUploadAudioFile(t, s)
		s.titleClient = covinfraGeneratorFunc(func(string) (string, error) {
			if _, err := s.db.Exec(`DELETE FROM notes WHERE id = ?`, noteID); err != nil {
				t.Errorf("delete note side effect: %v", err)
			}
			return "generated", nil
		})
		s.autoTagger = &stubAutoTagGenerator{}
		payload := []byte(fmt.Sprintf(`{"file_id":%d,"note_id":%d}`, fileID, noteID))
		msg, err := s.ingestSTTToNoteTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: payload})
		if err != nil {
			t.Fatalf("err = %v, want nil (benign skip)", err)
		}
		if !strings.Contains(msg, "Skipped auto tags for missing note") {
			t.Fatalf("msg = %q, want the missing-note skip", msg)
		}
	})
	t.Run("finalize failure wraps the note id", func(t *testing.T) {
		// Same side effect but no autoTagger: the forced-tag save hits the
		// FK on the deleted note and the task must wrap the failure.
		s, _ := newTestServerWithMedia(t)
		s.sttClient = mockSTT{text: "transcript"}
		fileID, noteID := covinfraUploadAudioFile(t, s)
		s.titleClient = covinfraGeneratorFunc(func(string) (string, error) {
			if _, err := s.db.Exec(`DELETE FROM notes WHERE id = ?`, noteID); err != nil {
				t.Errorf("delete note side effect: %v", err)
			}
			return "generated", nil
		})
		payload := []byte(fmt.Sprintf(`{"file_id":%d,"note_id":%d}`, fileID, noteID))
		_, err := s.ingestSTTToNoteTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: payload})
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("finalize note %d", noteID)) {
			t.Fatalf("err = %v, want finalize-note wrap", err)
		}
	})
}

// TestCovinfraIngestOCRToNoteTaskErrors mirrors the STT task error tests for
// the OCR pipeline.
func TestCovinfraIngestOCRToNoteTaskErrors(t *testing.T) {
	t.Run("ocr client not configured", func(t *testing.T) {
		s, _ := newTestServerWithMedia(t)
		_, err := s.ingestOCRToNoteTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(`{"file_id":1,"note_id":1}`)})
		if err == nil || !strings.Contains(err.Error(), "not configured") {
			t.Fatalf("err = %v, want not-configured", err)
		}
	})
	t.Run("media service not configured", func(t *testing.T) {
		s := newTestServer(t)
		s.ocrClient = mockOCR{text: "x"}
		_, err := s.ingestOCRToNoteTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(`{"file_id":1,"note_id":1}`)})
		if err == nil || !strings.Contains(err.Error(), "not configured") {
			t.Fatalf("err = %v, want not-configured", err)
		}
	})
	t.Run("invalid payload", func(t *testing.T) {
		s, _ := newTestServerWithMedia(t)
		s.ocrClient = mockOCR{text: "x"}
		_, err := s.ingestOCRToNoteTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(`{bad`)})
		if err == nil || !strings.Contains(err.Error(), "invalid payload") {
			t.Fatalf("err = %v, want invalid-payload", err)
		}
	})
	t.Run("unknown file returns the pipeline error", func(t *testing.T) {
		s, _ := newTestServerWithMedia(t)
		s.ocrClient = mockOCR{text: "x"}
		_, err := s.ingestOCRToNoteTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: []byte(`{"file_id":999999,"note_id":1}`)})
		if err == nil {
			t.Fatal("expected error for unknown file")
		}
	})
	t.Run("append failure wraps the note id", func(t *testing.T) {
		s, _ := newTestServerWithMedia(t)
		s.ocrClient = mockOCR{text: "recognized"}
		noteID := covinfraCreateNoteDirect(t, s, "ocr-task-note")
		fileID := covinfraUploadFile(t, s, noteID, "", "scan.png", "image/png", fakePNG())
		payload := []byte(fmt.Sprintf(`{"file_id":%d,"note_id":999999}`, fileID))
		_, err := s.ingestOCRToNoteTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: payload})
		if err == nil || !strings.Contains(err.Error(), "append to note 999999") {
			t.Fatalf("err = %v, want append-to-note wrap", err)
		}
	})
	t.Run("note deleted mid-finalize reports the skip", func(t *testing.T) {
		s, _ := newTestServerWithMedia(t)
		s.ocrClient = mockOCR{text: "recognized"}
		noteID := covinfraCreateNoteDirect(t, s, "ocr-task-skip")
		fileID := covinfraUploadFile(t, s, noteID, "", "scan.png", "image/png", fakePNG())
		s.titleClient = covinfraGeneratorFunc(func(string) (string, error) {
			if _, err := s.db.Exec(`DELETE FROM notes WHERE id = ?`, noteID); err != nil {
				t.Errorf("delete note side effect: %v", err)
			}
			return "generated", nil
		})
		s.autoTagger = &stubAutoTagGenerator{}
		payload := []byte(fmt.Sprintf(`{"file_id":%d,"note_id":%d}`, fileID, noteID))
		msg, err := s.ingestOCRToNoteTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: payload})
		if err != nil {
			t.Fatalf("err = %v, want nil (benign skip)", err)
		}
		if !strings.Contains(msg, "Skipped auto tags for missing note") {
			t.Fatalf("msg = %q, want the missing-note skip", msg)
		}
	})
}

// TestCovinfraIngestTasksSuccessMessage pins the success result strings of
// both tasks (the existing tests assert side effects, not the message).
func TestCovinfraIngestTasksSuccessMessage(t *testing.T) {
	t.Run("stt task message", func(t *testing.T) {
		s, _ := newTestServerWithMedia(t)
		s.sttClient = mockSTT{text: "hello"}
		fileID, noteID := covinfraUploadAudioFile(t, s)
		payload := []byte(fmt.Sprintf(`{"file_id":%d,"note_id":%d}`, fileID, noteID))
		msg, err := s.ingestSTTToNoteTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: payload})
		if err != nil {
			t.Fatalf("task: %v", err)
		}
		want := fmt.Sprintf("STT for file %d appended to note %d: 5 chars", fileID, noteID)
		if msg != want {
			t.Fatalf("msg = %q, want %q", msg, want)
		}
	})
	t.Run("ocr task message", func(t *testing.T) {
		s, _ := newTestServerWithMedia(t)
		s.ocrClient = mockOCR{text: "text"}
		noteID := covinfraCreateNoteDirect(t, s, "ocr-task-msg")
		fileID := covinfraUploadFile(t, s, noteID, "", "scan.png", "image/png", fakePNG())
		payload := []byte(fmt.Sprintf(`{"file_id":%d,"note_id":%d}`, fileID, noteID))
		msg, err := s.ingestOCRToNoteTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: payload})
		if err != nil {
			t.Fatalf("task: %v", err)
		}
		want := fmt.Sprintf("OCR for file %d appended to note %d: 4 chars", fileID, noteID)
		if msg != want {
			t.Fatalf("msg = %q, want %q", msg, want)
		}
	})
}

// TestCovinfraTitleFromFilename table-drives the title derivation edge cases
// beyond the common "recording.m4a" shape.
func TestCovinfraTitleFromFilename(t *testing.T) {
	cases := map[string]struct {
		filename string
		fallback string
		want     string
	}{
		"strips extension":         {filename: "recording.m4a", fallback: "Audio note", want: "recording"},
		"no extension":             {filename: "recording", fallback: "Audio note", want: "recording"},
		"path components removed":  {filename: "/tmp/up/recording.m4a", fallback: "Audio note", want: "recording"},
		"dotfile keeps stem":       {filename: ".m4a", fallback: "Audio note", want: "Audio note"},
		"empty uses fallback":      {filename: "", fallback: "Audio note", want: "Audio note"},
		"blank stem uses fallback": {filename: "  .m4a", fallback: "Handwritten note", want: "Handwritten note"},
		"multiple dots":            {filename: "my.recording.m4a", fallback: "Audio note", want: "my.recording"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := titleFromFilename(tc.filename, tc.fallback); got != tc.want {
				t.Fatalf("titleFromFilename(%q, %q) = %q, want %q", tc.filename, tc.fallback, got, tc.want)
			}
		})
	}
}

// Ensure the llm import is used (Generator interface assertion).
var _ llm.Generator = covinfraGeneratorFunc(nil)
