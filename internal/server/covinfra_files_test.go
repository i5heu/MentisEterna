package server

// Coverage tests for files.go: upload/delete/serve handlers and the
// OCR/STT trigger+result endpoints — focused on the error paths and
// branches files_test.go does not reach.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/jobs"
	"pgregory.net/rapid"
)

// covinfraInsertFileRow inserts a minimal files row directly (no replica
// upload) and returns its id. Used where the handler only needs the row to
// exist, not the bytes to be readable.
func covinfraInsertFileRow(t *testing.T, s *Server, filename, mime string) int64 {
	t.Helper()
	res, err := s.db.Exec(`INSERT INTO files
		(original_note_id, storage_key, filename, mime_type, size_bytes, ciphertext_sha256, aes_key, aes_nonce)
		VALUES (NULL, ?, ?, ?, 3, ?, ?, ?)`,
		"covinfra/key/"+filename, filename, mime,
		strings.Repeat("ab", 32), bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 12))
	if err != nil {
		t.Fatalf("insert file row: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("file row id: %v", err)
	}
	return id
}

// covinfraUploadFile uploads content through the real uploadAttachment
// handler and returns the new file id.
func covinfraUploadFile(t *testing.T, s *Server, noteID int64, token, filename, mime string, content []byte) int64 {
	t.Helper()
	ct, body := multipartBody("file", filename, mime, content)
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/notes/%d/files", noteID), body)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", ct)
	w := httptest.NewRecorder()
	s.uploadAttachment(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("upload %s: status %d: %s", filename, w.Code, w.Body.String())
	}
	var fileID int64
	if err := s.db.QueryRow(`SELECT id FROM files WHERE filename = ?`, filename).Scan(&fileID); err != nil {
		t.Fatalf("query uploaded file: %v", err)
	}
	return fileID
}

// TestCovinfraUploadAttachmentErrorPaths covers the uploadAttachment
// branches beyond the happy path: method check, note-id parsing, missing
// note, and a multipart body without the 'file' field.
func TestCovinfraUploadAttachmentErrorPaths(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	noteID, token := createTestNoteWithSession(t, s)

	cases := map[string]struct {
		method     string
		path       string
		body       func() (string, *bytes.Buffer)
		wantStatus int
	}{
		"wrong method": {
			// Failure mode prevented: a GET must not create attachments.
			method: http.MethodGet, path: fmt.Sprintf("/notes/%d/files", noteID),
			body: func() (string, *bytes.Buffer) {
				return multipartBody("file", "a.bin", "application/octet-stream", []byte("x"))
			},
			wantStatus: http.StatusMethodNotAllowed,
		},
		"non-numeric note id": {
			method: http.MethodPost, path: "/notes/abc/files",
			body: func() (string, *bytes.Buffer) {
				return multipartBody("file", "a.bin", "application/octet-stream", []byte("x"))
			},
			wantStatus: http.StatusBadRequest,
		},
		"zero note id": {
			method: http.MethodPost, path: "/notes/0/files",
			body: func() (string, *bytes.Buffer) {
				return multipartBody("file", "a.bin", "application/octet-stream", []byte("x"))
			},
			wantStatus: http.StatusBadRequest,
		},
		"negative note id": {
			method: http.MethodPost, path: "/notes/-3/files",
			body: func() (string, *bytes.Buffer) {
				return multipartBody("file", "a.bin", "application/octet-stream", []byte("x"))
			},
			wantStatus: http.StatusBadRequest,
		},
		"note does not exist": {
			// Failure mode prevented: attaching to a phantom note would
			// orphan the file row.
			method: http.MethodPost, path: "/notes/999999/files",
			body: func() (string, *bytes.Buffer) {
				return multipartBody("file", "a.bin", "application/octet-stream", []byte("x"))
			},
			wantStatus: http.StatusNotFound,
		},
		"missing file field": {
			// Failure mode prevented: a form without 'file' must be a 400,
			// not a nil-pointer panic in CreateAttachment.
			method: http.MethodPost, path: fmt.Sprintf("/notes/%d/files", noteID),
			body: func() (string, *bytes.Buffer) {
				return multipartBody("wrongfield", "a.bin", "application/octet-stream", []byte("x"))
			},
			wantStatus: http.StatusBadRequest,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ct, body := tc.body()
			req := httptest.NewRequest(tc.method, tc.path, body)
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", ct)
			w := httptest.NewRecorder()
			s.uploadAttachment(w, req)
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", w.Code, tc.wantStatus, w.Body.String())
			}
		})
	}
}

// TestCovinfraUploadInlineFileErrorPaths mirrors the attachment error paths
// for the inline endpoint, plus its own size limit (MaxInlineUploadBytes).
func TestCovinfraUploadInlineFileErrorPaths(t *testing.T) {
	// Media-less server: the 503 guard must fire before anything else.
	t.Run("media not configured", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.uploadInlineFile(w, httptest.NewRequest(http.MethodPost, "/notes/1/files/inline", nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", w.Code)
		}
	})

	s, _ := newTestServerWithMedia(t)
	noteID, token := createTestNoteWithSession(t, s)

	cases := map[string]struct {
		method     string
		path       string
		field      string
		wantStatus int
	}{
		"wrong method":        {method: http.MethodGet, path: fmt.Sprintf("/notes/%d/files/inline", noteID), field: "file", wantStatus: http.StatusMethodNotAllowed},
		"non-numeric note id": {method: http.MethodPost, path: "/notes/xyz/files/inline", field: "file", wantStatus: http.StatusBadRequest},
		"note does not exist": {method: http.MethodPost, path: "/notes/999999/files/inline", field: "file", wantStatus: http.StatusNotFound},
		"missing file field":  {method: http.MethodPost, path: fmt.Sprintf("/notes/%d/files/inline", noteID), field: "nope", wantStatus: http.StatusBadRequest},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ct, body := multipartBody(tc.field, "a.png", "image/png", []byte{0x89, 0x50, 0x4E, 0x47})
			req := httptest.NewRequest(tc.method, tc.path, body)
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", ct)
			w := httptest.NewRecorder()
			s.uploadInlineFile(w, req)
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", w.Code, tc.wantStatus, w.Body.String())
			}
		})
	}

	// Inline uploads are bounded by MaxInlineUploadBytes, not MaxUploadBytes.
	t.Run("exceeds inline limit", func(t *testing.T) {
		s.cfg.MaxInlineUploadBytes = 64
		ct, body := multipartBody("file", "big.png", "image/png", bytes.Repeat([]byte("A"), 1024))
		req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/notes/%d/files/inline", noteID), body)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", ct)
		w := httptest.NewRecorder()
		s.uploadInlineFile(w, req)
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413 (body %s)", w.Code, w.Body.String())
		}
	})
}

// TestCovinfraDeleteAttachmentErrorPaths covers deleteAttachment's guards:
// media-less 503, method check, malformed paths, and the writeErr branch
// when the media layer fails.
func TestCovinfraDeleteAttachmentErrorPaths(t *testing.T) {
	t.Run("media not configured", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.deleteAttachment(w, httptest.NewRequest(http.MethodDelete, "/notes/1/files/1", nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", w.Code)
		}
	})

	s, _ := newTestServerWithMedia(t)
	noteID, _ := createTestNoteWithSession(t, s)

	cases := map[string]struct {
		method     string
		path       string
		wantStatus int
	}{
		"wrong method":        {method: http.MethodGet, path: fmt.Sprintf("/notes/%d/files/1", noteID), wantStatus: http.StatusMethodNotAllowed},
		"missing file id":     {method: http.MethodDelete, path: fmt.Sprintf("/notes/%d/files", noteID), wantStatus: http.StatusBadRequest},
		"non-numeric note id": {method: http.MethodDelete, path: "/notes/abc/files/1", wantStatus: http.StatusBadRequest},
		"non-numeric file id": {method: http.MethodDelete, path: fmt.Sprintf("/notes/%d/files/xyz", noteID), wantStatus: http.StatusBadRequest},
		"zero file id":        {method: http.MethodDelete, path: fmt.Sprintf("/notes/%d/files/0", noteID), wantStatus: http.StatusBadRequest},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			s.deleteAttachment(w, httptest.NewRequest(tc.method, tc.path, nil))
			if w.Code != tc.wantStatus {
				t.Fatalf("%s %s: status = %d, want %d", tc.method, tc.path, w.Code, tc.wantStatus)
			}
		})
	}

	// Deleting a non-existent ref is a silent success (204): RemoveAttachment
	// treats "nothing to delete" as idempotent success.
	t.Run("unknown file is idempotent 204", func(t *testing.T) {
		w := httptest.NewRecorder()
		s.deleteAttachment(w, httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/notes/%d/files/424242", noteID), nil))
		if w.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want 204 (body %s)", w.Code, w.Body.String())
		}
	})
}

// TestCovinfraDeleteAttachmentMediaError pins the writeErr branch: when the
// media layer fails (DB closed underneath), the handler answers 500.
func TestCovinfraDeleteAttachmentMediaError(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	noteID, _ := createTestNoteWithSession(t, s)
	if err := s.db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	w := httptest.NewRecorder()
	s.deleteAttachment(w, httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/notes/%d/files/1", noteID), nil))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", w.Code)
	}
}

// TestCovinfraHandleTriggerSTT covers POST /files/:id/stt: configuration
// guards, id parsing, missing file, and the accepted path.
func TestCovinfraHandleTriggerSTT(t *testing.T) {
	t.Run("media not configured", func(t *testing.T) {
		s := newTestServer(t)
		s.sttClient = mockSTT{text: "x"}
		w := httptest.NewRecorder()
		s.handleTriggerSTT(w, httptest.NewRequest(http.MethodPost, "/files/1/stt", nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", w.Code)
		}
	})
	t.Run("stt client not configured", func(t *testing.T) {
		s, _ := newTestServerWithMedia(t)
		w := httptest.NewRecorder()
		s.handleTriggerSTT(w, httptest.NewRequest(http.MethodPost, "/files/1/stt", nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", w.Code)
		}
	})

	s, _ := newTestServerWithMedia(t)
	s.sttClient = mockSTT{text: "hello"}
	fileID := covinfraInsertFileRow(t, s, "audio.m4a", "audio/mp4")

	cases := map[string]struct {
		path       string
		wantStatus int
	}{
		"non-numeric id": {path: "/files/abc/stt", wantStatus: http.StatusBadRequest},
		"zero id":        {path: "/files/0/stt", wantStatus: http.StatusBadRequest},
		"negative id":    {path: "/files/-2/stt", wantStatus: http.StatusBadRequest},
		"unknown file":   {path: "/files/999999/stt", wantStatus: http.StatusNotFound},
		"success":        {path: fmt.Sprintf("/files/%d/stt", fileID), wantStatus: http.StatusAccepted},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			s.handleTriggerSTT(w, httptest.NewRequest(http.MethodPost, tc.path, nil))
			if w.Code != tc.wantStatus {
				t.Fatalf("%s: status = %d, want %d (body %s)", tc.path, w.Code, tc.wantStatus, w.Body.String())
			}
			if tc.wantStatus == http.StatusAccepted {
				var resp map[string]string
				if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
					t.Fatalf("decode: %v", err)
				}
				if resp["status"] != "queued" {
					t.Fatalf("status field = %q, want queued", resp["status"])
				}
			}
		})
	}
}

// TestCovinfraHandleFileSTT covers GET /files/:id/stt including the
// no-result 404 and the success payload.
func TestCovinfraHandleFileSTT(t *testing.T) {
	t.Run("media not configured", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handleFileSTT(w, httptest.NewRequest(http.MethodGet, "/files/1/stt", nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", w.Code)
		}
	})

	s, _ := newTestServerWithMedia(t)
	fileID := covinfraInsertFileRow(t, s, "audio.m4a", "audio/mp4")

	cases := map[string]struct {
		method     string
		path       string
		wantStatus int
	}{
		"wrong method":      {method: http.MethodPost, path: fmt.Sprintf("/files/%d/stt", fileID), wantStatus: http.StatusMethodNotAllowed},
		"non-numeric id":    {method: http.MethodGet, path: "/files/abc/stt", wantStatus: http.StatusBadRequest},
		"zero id":           {method: http.MethodGet, path: "/files/0/stt", wantStatus: http.StatusBadRequest},
		"unknown file":      {method: http.MethodGet, path: "/files/999999/stt", wantStatus: http.StatusNotFound},
		"no stt result yet": {method: http.MethodGet, path: fmt.Sprintf("/files/%d/stt", fileID), wantStatus: http.StatusNotFound},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			s.handleFileSTT(w, httptest.NewRequest(tc.method, tc.path, nil))
			if w.Code != tc.wantStatus {
				t.Fatalf("%s %s: status = %d, want %d (body %s)", tc.method, tc.path, w.Code, tc.wantStatus, w.Body.String())
			}
		})
	}

	t.Run("result returned", func(t *testing.T) {
		if _, err := s.db.Exec(`INSERT INTO files_stt (file_id, stt_text, model) VALUES (?, ?, ?)`, fileID, "hello world", "whisper"); err != nil {
			t.Fatalf("insert stt result: %v", err)
		}
		w := httptest.NewRecorder()
		s.handleFileSTT(w, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/files/%d/stt", fileID), nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
		}
		var resp struct {
			FileID  int64  `json:"file_id"`
			STTText string `json:"stt_text"`
			Model   string `json:"model"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.FileID != fileID || resp.STTText != "hello world" || resp.Model != "whisper" {
			t.Fatalf("unexpected STT response: %+v", resp)
		}
	})
}

// TestCovinfraHandleTriggerOCR mirrors the STT trigger tests for OCR.
func TestCovinfraHandleTriggerOCR(t *testing.T) {
	t.Run("media not configured", func(t *testing.T) {
		s := newTestServer(t)
		s.ocrClient = mockOCR{text: "x"}
		w := httptest.NewRecorder()
		s.handleTriggerOCR(w, httptest.NewRequest(http.MethodPost, "/files/1/ocr", nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", w.Code)
		}
	})
	t.Run("image requires ocr client", func(t *testing.T) {
		s := newTestServer(t)
		covinfraAttachMedia(t, s)
		covinfraRegisterJob(t, s, "_media", "ocr_file")
		fileID := covinfraInsertFileRow(t, s, "scan.png", "image/png")
		w := httptest.NewRecorder()
		s.handleTriggerOCR(w, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/files/%d/ocr", fileID), nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", w.Code)
		}
		if n := covinfraCountRuns(t, s, "ocr_file", jobs.StatusPlanned); n != 0 {
			t.Fatalf("planned ocr_file runs = %d, want 0", n)
		}
	})
	t.Run("text extraction without ocr client", func(t *testing.T) {
		s := newTestServer(t)
		covinfraAttachMedia(t, s)
		covinfraRegisterJob(t, s, "_media", "ocr_file")
		fileID := covinfraInsertFileRow(t, s, "notes.txt", "text/plain")
		w := httptest.NewRecorder()
		s.handleTriggerOCR(w, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/files/%d/ocr", fileID), nil))
		if w.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want 202 (body %s)", w.Code, w.Body.String())
		}
		if n := covinfraCountRuns(t, s, "ocr_file", jobs.StatusPlanned); n != 1 {
			t.Fatalf("planned ocr_file runs = %d, want 1", n)
		}
	})

	s, _ := newTestServerWithMedia(t)
	s.ocrClient = mockOCR{text: "hello"}
	fileID := covinfraInsertFileRow(t, s, "scan.png", "image/png")

	cases := map[string]struct {
		path       string
		wantStatus int
	}{
		"non-numeric id": {path: "/files/abc/ocr", wantStatus: http.StatusBadRequest},
		"zero id":        {path: "/files/0/ocr", wantStatus: http.StatusBadRequest},
		"unknown file":   {path: "/files/999999/ocr", wantStatus: http.StatusNotFound},
		"success":        {path: fmt.Sprintf("/files/%d/ocr", fileID), wantStatus: http.StatusAccepted},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			s.handleTriggerOCR(w, httptest.NewRequest(http.MethodPost, tc.path, nil))
			if w.Code != tc.wantStatus {
				t.Fatalf("%s: status = %d, want %d (body %s)", tc.path, w.Code, tc.wantStatus, w.Body.String())
			}
		})
	}
}

// TestCovinfraServeFileErrorPaths covers serveFile's guards: method check,
// media-less 503, malformed file ids, and the 502 when no replica can
// provide the bytes.
func TestCovinfraServeFileErrorPaths(t *testing.T) {
	t.Run("wrong method", func(t *testing.T) {
		s, _ := newTestServerWithMedia(t)
		w := httptest.NewRecorder()
		s.serveFile(w, httptest.NewRequest(http.MethodPost, "/file/1/1", nil))
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", w.Code)
		}
	})
	t.Run("media not configured", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.serveFile(w, httptest.NewRequest(http.MethodGet, "/file/1/1", nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", w.Code)
		}
	})

	s, _ := newTestServerWithMedia(t)
	cases := map[string]struct {
		path       string
		wantStatus int
	}{
		"missing file id segment": {path: "/file/1", wantStatus: http.StatusBadRequest},
		"non-numeric file id":     {path: "/file/1/abc", wantStatus: http.StatusBadRequest},
		"zero file id":            {path: "/file/1/0", wantStatus: http.StatusBadRequest},
		"negative file id":        {path: "/file/1/-7", wantStatus: http.StatusBadRequest},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			s.serveFile(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
			if w.Code != tc.wantStatus {
				t.Fatalf("%s: status = %d, want %d", tc.path, w.Code, tc.wantStatus)
			}
		})
	}

	// A files row whose bytes exist in no replica (cache miss + store miss)
	// must produce 502 after the brief retry, not a 200 with an empty body.
	t.Run("unavailable from all replicas", func(t *testing.T) {
		fileID := covinfraInsertFileRow(t, s, "ghost.bin", "application/octet-stream")
		w := httptest.NewRecorder()
		s.serveFile(w, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/file/1/%d", fileID), nil))
		if w.Code != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502 (body %s)", w.Code, w.Body.String())
		}
	})
}

// TestCovinfraExtractNoteAndFileID table-drives the path parser's accept and
// reject shapes.
func TestCovinfraExtractNoteAndFileID(t *testing.T) {
	cases := map[string]struct {
		path       string
		wantNoteID int64
		wantFileID int64
		wantOK     bool
	}{
		"valid":                 {path: "/notes/12/files/34", wantNoteID: 12, wantFileID: 34, wantOK: true},
		"valid large ids":       {path: "/notes/999999/files/888888", wantNoteID: 999999, wantFileID: 888888, wantOK: true},
		"missing files segment": {path: "/notes/12/34", wantOK: false},
		"empty file id":         {path: "/notes/12/files/", wantOK: false},
		"non-numeric note":      {path: "/notes/abc/files/34", wantOK: false},
		"non-numeric file":      {path: "/notes/12/files/abc", wantOK: false},
		"zero note":             {path: "/notes/0/files/34", wantOK: false},
		"zero file":             {path: "/notes/12/files/0", wantOK: false},
		"negative note":         {path: "/notes/-1/files/34", wantOK: false},
		"negative file":         {path: "/notes/12/files/-1", wantOK: false},
		"no leading slash":      {path: "notes/12/files/34", wantOK: false}, // TrimPrefix no-op leaves "notes/12" which fails ParseInt
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			noteID, fileID, ok := extractNoteAndFileID(tc.path)
			if ok != tc.wantOK {
				t.Fatalf("extractNoteAndFileID(%q) ok = %v, want %v", tc.path, ok, tc.wantOK)
			}
			if ok && (noteID != tc.wantNoteID || fileID != tc.wantFileID) {
				t.Fatalf("extractNoteAndFileID(%q) = (%d, %d), want (%d, %d)", tc.path, noteID, fileID, tc.wantNoteID, tc.wantFileID)
			}
		})
	}
}

// TestCovinfraExtractFileIDFromPath table-drives the /file/:noteID/:fileID
// parser.
func TestCovinfraExtractFileIDFromPath(t *testing.T) {
	cases := map[string]struct {
		path   string
		wantID int64
		wantOK bool
	}{
		"valid":                          {path: "/file/12/34", wantID: 34, wantOK: true},
		"note id ignored":                {path: "/file/999/34", wantID: 34, wantOK: true}, // noteID is cosmetic
		"non-numeric note id still fine": {path: "/file/abc/34", wantID: 34, wantOK: true},
		"missing second segment":         {path: "/file/12", wantOK: false},
		"empty path":                     {path: "/file/", wantOK: false},
		"non-numeric file id":            {path: "/file/12/abc", wantOK: false},
		"zero file id":                   {path: "/file/12/0", wantOK: false},
		"negative file id":               {path: "/file/12/-3", wantOK: false},
		"trailing junk after id":         {path: "/file/12/34/extra", wantOK: false}, // SplitN(_, 2) leaves "34/extra" which fails ParseInt
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			id, ok := extractFileIDFromPath(tc.path)
			if ok != tc.wantOK {
				t.Fatalf("extractFileIDFromPath(%q) ok = %v, want %v", tc.path, ok, tc.wantOK)
			}
			if ok && id != tc.wantID {
				t.Fatalf("extractFileIDFromPath(%q) = %d, want %d", tc.path, id, tc.wantID)
			}
		})
	}
}

// TestCovinfraExtractPathParsersNeverPanic fuzzes both path parsers with
// arbitrary strings: they must never panic and must only report success
// with a positive id (callers rely on id > 0).
func TestCovinfraExtractPathParsersNeverPanic(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		path := rapid.String().Draw(rt, "path")
		if id, ok := extractFileIDFromPath(path); ok && id <= 0 {
			rt.Fatalf("extractFileIDFromPath(%q) = (%d, true), id must be positive", path, id)
		}
		if n, f, ok := extractNoteAndFileID(path); ok && (n <= 0 || f <= 0) {
			rt.Fatalf("extractNoteAndFileID(%q) = (%d, %d, true), ids must be positive", path, n, f)
		}
		if n, ok := extractNoteIDFromFilesPath(path); ok && n <= 0 {
			rt.Fatalf("extractNoteIDFromFilesPath(%q) = (%d, true), id must be positive", path, n)
		}
	})
}
