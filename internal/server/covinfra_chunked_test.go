package server

// Coverage tests for chunked_upload.go: route dispatch, session lifecycle
// handlers, finalization claim/await machinery, and the small helpers.
// Existing chunked_*_race_test.go and notes_test.go cover the happy-path
// flow and the finish race; these tests target the error paths and the
// direct helper functions.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// covinfraSessionOpts configures a direct-inserted upload_sessions row.
type covinfraSessionOpts struct {
	filename         string
	mime             string
	totalSize        int64
	chunkSize        int64
	totalChunks      int
	fileSHA256       *string
	inline           bool
	chunksDone       string
	status           string
	placeholderToken *string
	finishResult     *string
	expiresAt        time.Time
	createdAt        time.Time
}

// covinfraInsertSession inserts an upload_sessions row with explicit state.
// Whole-second timestamps are used so the DATETIME->string scan round-trip
// (RFC3339Nano) stays parseable by parseTime.
func covinfraInsertSession(t *testing.T, s *Server, noteID int64, uploadID string, o covinfraSessionOpts) {
	t.Helper()
	if o.filename == "" {
		o.filename = "blob.bin"
	}
	if o.mime == "" {
		o.mime = "application/octet-stream"
	}
	if o.totalSize == 0 {
		o.totalSize = 11
	}
	if o.chunkSize == 0 {
		o.chunkSize = 1 << 20
	}
	if o.totalChunks == 0 {
		o.totalChunks = 1
	}
	if o.chunksDone == "" {
		o.chunksDone = "[]"
	}
	if o.status == "" {
		o.status = "uploading"
	}
	if o.expiresAt.IsZero() {
		o.expiresAt = time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	}
	inlineVal := 0
	if o.inline {
		inlineVal = 1
	}
	created := o.createdAt
	if created.IsZero() {
		created = time.Now().UTC().Truncate(time.Second)
	}
	_, err := s.db.Exec(`INSERT INTO upload_sessions
		(upload_id, note_id, filename, mime_type, total_size, chunk_size, total_chunks, file_sha256, inline, chunks_done, status, finish_result, placeholder_token, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		uploadID, noteID, o.filename, o.mime, o.totalSize, o.chunkSize, o.totalChunks,
		o.fileSHA256, inlineVal, o.chunksDone, o.status, o.finishResult, o.placeholderToken,
		created.UTC().Format("2006-01-02T15:04:05.000Z"), o.expiresAt.UTC().Format("2006-01-02T15:04:05.000Z"))
	if err != nil {
		t.Fatalf("insert session %s: %v", uploadID, err)
	}
	t.Cleanup(func() {
		if err := s.cleanupUploadSession(uploadID); err != nil {
			t.Errorf("cleanup upload session %s: %v", uploadID, err)
		}
	})
}

// covinfraCreateNoteDirect inserts a note row directly and returns its id.
func covinfraCreateNoteDirect(t *testing.T, s *Server, title string) int64 {
	t.Helper()
	res, err := s.db.Exec(`INSERT INTO notes (title) VALUES (?)`, title)
	if err != nil {
		t.Fatalf("insert note: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("note id: %v", err)
	}
	return id
}

// covinfraWriteChunkFile writes one chunk file into the session's temp dir.
func covinfraWriteChunkFile(t *testing.T, uploadID string, index int, data []byte) {
	t.Helper()
	dir := chunksDir(uploadID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatalf("mkdir chunks: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.chunk", index)), data, 0600); err != nil {
		t.Fatalf("write chunk: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
}

// covinfraSessionStatus reads back the status column of a session.
func covinfraSessionStatus(t *testing.T, s *Server, uploadID string) string {
	t.Helper()
	var status string
	if err := s.db.QueryRow(`SELECT status FROM upload_sessions WHERE upload_id = ?`, uploadID).Scan(&status); err != nil {
		t.Fatalf("read status of %s: %v", uploadID, err)
	}
	return status
}

// covinfraChunkRequest builds a multipart chunk-upload request with the
// index (and optional sha256) passed as query parameters.
func covinfraChunkRequest(t *testing.T, method, target, fieldName string, chunk []byte, query map[string]string) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if fieldName != "" {
		part, err := mw.CreateFormFile(fieldName, "chunk")
		if err != nil {
			t.Fatalf("create form file: %v", err)
		}
		if _, err := part.Write(chunk); err != nil {
			t.Fatalf("write chunk: %v", err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	req := httptest.NewRequest(method, target, &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	q := req.URL.Query()
	for k, v := range query {
		q.Set(k, v)
	}
	req.URL.RawQuery = q.Encode()
	return req
}

// --- Route dispatcher ---

// TestCovinfraHandleChunkedRoute covers every dispatch branch of the
// /notes/:id/chunked/... router, which no existing test exercises directly.
func TestCovinfraHandleChunkedRoute(t *testing.T) {
	s := newTestServer(t) // no media service: start/chunk/finish answer 503

	cases := map[string]struct {
		method     string
		path       string
		wantStatus int
	}{
		"no chunked segment":    {method: http.MethodPost, path: "/notes/1/other", wantStatus: http.StatusBadRequest},
		"non-numeric note id":   {method: http.MethodPost, path: "/notes/abc/chunked/start", wantStatus: http.StatusBadRequest},
		"zero note id":          {method: http.MethodPost, path: "/notes/0/chunked/start", wantStatus: http.StatusBadRequest},
		"missing upload id":     {method: http.MethodGet, path: "/notes/1/chunked/", wantStatus: http.StatusBadRequest},
		"dispatch start":        {method: http.MethodPost, path: "/notes/1/chunked/start", wantStatus: http.StatusServiceUnavailable},
		"dispatch pending":      {method: http.MethodGet, path: "/notes/1/chunked/pending", wantStatus: http.StatusOK},
		"dispatch status":       {method: http.MethodGet, path: "/notes/1/chunked/abc", wantStatus: http.StatusOK},
		"dispatch chunk":        {method: http.MethodPost, path: "/notes/1/chunked/abc/chunk", wantStatus: http.StatusServiceUnavailable},
		"dispatch finish":       {method: http.MethodPost, path: "/notes/1/chunked/abc/finish", wantStatus: http.StatusServiceUnavailable},
		"dispatch cancel":       {method: http.MethodPost, path: "/notes/1/chunked/abc/cancel", wantStatus: http.StatusNotFound},
		"unknown action":        {method: http.MethodPost, path: "/notes/1/chunked/abc/bogus", wantStatus: http.StatusNotFound},
		"unknown nested action": {method: http.MethodPost, path: "/notes/1/chunked/abc/x/y", wantStatus: http.StatusNotFound},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			s.handleChunkedRoute(w, httptest.NewRequest(tc.method, tc.path, nil))
			if w.Code != tc.wantStatus {
				t.Fatalf("%s %s: status = %d, want %d (body %s)", tc.method, tc.path, w.Code, tc.wantStatus, w.Body.String())
			}
		})
	}
}

// --- Start ---

// TestCovinfraHandleChunkedStartErrors covers start's validation branches.
func TestCovinfraHandleChunkedStartErrors(t *testing.T) {
	t.Run("media not configured", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handleChunkedStart(w, httptest.NewRequest(http.MethodPost, "/notes/1/chunked/start", strings.NewReader(`{}`)), 1)
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", w.Code)
		}
	})

	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "chunked-start")

	cases := map[string]struct {
		method     string
		noteID     int64
		body       string
		wantStatus int
	}{
		"wrong method": {
			method: http.MethodGet, noteID: noteID, body: `{}`, wantStatus: http.StatusMethodNotAllowed,
		},
		"note not found": {
			// Failure mode prevented: sessions for phantom notes would
			// orphan uploads (FK would catch it, but the handler must 404
			// before inserting anything).
			method: http.MethodPost, noteID: 999999, body: `{"total_size":1,"chunk_size":1,"total_chunks":1}`, wantStatus: http.StatusNotFound,
		},
		"invalid json": {
			method: http.MethodPost, noteID: noteID, body: `{not json`, wantStatus: http.StatusBadRequest,
		},
		"zero total_size": {
			method: http.MethodPost, noteID: noteID, body: `{"total_size":0,"chunk_size":1,"total_chunks":1}`, wantStatus: http.StatusBadRequest,
		},
		"negative chunk_size": {
			method: http.MethodPost, noteID: noteID, body: `{"total_size":1,"chunk_size":-5,"total_chunks":1}`, wantStatus: http.StatusBadRequest,
		},
		"zero total_chunks": {
			method: http.MethodPost, noteID: noteID, body: `{"total_size":1,"chunk_size":1,"total_chunks":0}`, wantStatus: http.StatusBadRequest,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, fmt.Sprintf("/notes/%d/chunked/start", tc.noteID), strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			s.handleChunkedStart(w, req, tc.noteID)
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", w.Code, tc.wantStatus, w.Body.String())
			}
		})
	}

	t.Run("exceeds upload limit", func(t *testing.T) {
		s.cfg.MaxUploadBytes = 100
		defer func() { s.cfg.MaxUploadBytes = 8 << 20 }()
		body := `{"total_size":101,"chunk_size":10,"total_chunks":11}`
		req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/notes/%d/chunked/start", noteID), strings.NewReader(body))
		w := httptest.NewRecorder()
		s.handleChunkedStart(w, req, noteID)
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413", w.Code)
		}
	})
	t.Run("inline uses the inline limit", func(t *testing.T) {
		// Failure mode prevented: inline uploads bypassing the smaller
		// inline cap would let editors blow up note bodies with huge files.
		s.cfg.MaxUploadBytes = 1 << 20
		s.cfg.MaxInlineUploadBytes = 100
		defer func() { s.cfg.MaxUploadBytes, s.cfg.MaxInlineUploadBytes = 8<<20, 8<<20 }()
		body := `{"total_size":101,"chunk_size":10,"total_chunks":11,"inline":true}`
		req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/notes/%d/chunked/start", noteID), strings.NewReader(body))
		w := httptest.NewRecorder()
		s.handleChunkedStart(w, req, noteID)
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413", w.Code)
		}
	})
}

// TestCovinfraHandleChunkedStartIdempotency covers the placeholder-token and
// file-hash resume paths plus the empty-filename default.
func TestCovinfraHandleChunkedStartIdempotency(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "chunked-idem")
	otherNote := covinfraCreateNoteDirect(t, s, "chunked-idem-other")

	start := func(noteID int64, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/notes/%d/chunked/start", noteID), strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.handleChunkedStart(w, req, noteID)
		return w
	}
	uploadIDOf := func(w *httptest.ResponseRecorder) string {
		var resp struct {
			UploadID string `json:"upload_id"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode start response: %v", err)
		}
		return resp.UploadID
	}

	t.Run("empty filename defaults to untitled", func(t *testing.T) {
		w := start(noteID, `{"total_size":1,"chunk_size":1,"total_chunks":1}`)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
		}
		var filename string
		if err := s.db.QueryRow(`SELECT filename FROM upload_sessions WHERE upload_id = ?`, uploadIDOf(w)).Scan(&filename); err != nil {
			t.Fatalf("load session: %v", err)
		}
		if filename != "untitled" {
			t.Fatalf("filename = %q, want untitled", filename)
		}
	})

	t.Run("placeholder token resumes existing session", func(t *testing.T) {
		// Failure mode prevented: a browser reload re-POSTing start with
		// the same placeholder must not create a duplicate upload.
		body := `{"filename":"a.bin","total_size":1,"chunk_size":1,"total_chunks":1,"placeholder_token":"tok-1"}`
		first := start(noteID, body)
		second := start(noteID, body)
		if first.Code != http.StatusOK || second.Code != http.StatusOK {
			t.Fatalf("codes = %d, %d", first.Code, second.Code)
		}
		if uploadIDOf(first) != uploadIDOf(second) {
			t.Fatalf("placeholder resume created a second session: %s vs %s", uploadIDOf(first), uploadIDOf(second))
		}
	})

	t.Run("placeholder resume of done session returns stored result", func(t *testing.T) {
		body := `{"filename":"b.bin","total_size":1,"chunk_size":1,"total_chunks":1,"placeholder_token":"tok-2"}`
		first := start(noteID, body)
		id := uploadIDOf(first)
		blob := `{"file":{"id":7}}`
		if _, err := s.db.Exec(`UPDATE upload_sessions SET status='done', finish_result=? WHERE upload_id=?`, blob, id); err != nil {
			t.Fatalf("complete session: %v", err)
		}
		second := start(noteID, body)
		if second.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", second.Code)
		}
		var resp map[string]any
		if err := json.Unmarshal(second.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp["upload_id"] != id {
			t.Fatalf("upload_id = %v, want %s", resp["upload_id"], id)
		}
		if _, ok := resp["result"]; !ok {
			t.Fatalf("done session resume lost its stored result: %v", resp)
		}
	})

	t.Run("file hash resumes unfinished session", func(t *testing.T) {
		body := `{"filename":"c.bin","total_size":1,"chunk_size":1,"total_chunks":1,"file_sha256":"hash-1"}`
		first := start(noteID, body)
		second := start(noteID, body)
		if uploadIDOf(first) != uploadIDOf(second) {
			t.Fatalf("hash resume created a second session: %s vs %s", uploadIDOf(first), uploadIDOf(second))
		}
	})

	t.Run("file hash does not cross notes", func(t *testing.T) {
		// Failure mode prevented: resuming another note's upload would
		// attach the file to the wrong note.
		body := `{"filename":"d.bin","total_size":1,"chunk_size":1,"total_chunks":1,"file_sha256":"hash-2"}`
		first := start(noteID, body)
		second := start(otherNote, body)
		if uploadIDOf(first) == uploadIDOf(second) {
			t.Fatal("hash resume crossed note boundary")
		}
	})

	t.Run("terminal session is not resumed by hash", func(t *testing.T) {
		body := `{"filename":"e.bin","total_size":1,"chunk_size":1,"total_chunks":1,"file_sha256":"hash-3"}`
		first := start(noteID, body)
		id := uploadIDOf(first)
		if _, err := s.db.Exec(`UPDATE upload_sessions SET status='failed' WHERE upload_id=?`, id); err != nil {
			t.Fatalf("fail session: %v", err)
		}
		second := start(noteID, body)
		if uploadIDOf(second) == id {
			t.Fatal("failed session was resumed by hash")
		}
	})
}

// --- Chunk upload ---

// TestCovinfraHandleChunkedChunkErrors covers the chunk endpoint's guards.
func TestCovinfraHandleChunkedChunkErrors(t *testing.T) {
	t.Run("media not configured", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handleChunkedChunk(w, httptest.NewRequest(http.MethodPost, "/notes/1/chunked/x/chunk?index=0", nil), 1, "x")
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", w.Code)
		}
	})

	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "chunked-chunk")

	t.Run("wrong method", func(t *testing.T) {
		w := httptest.NewRecorder()
		s.handleChunkedChunk(w, httptest.NewRequest(http.MethodGet, "/x", nil), noteID, "x")
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", w.Code)
		}
	})
	t.Run("session not found", func(t *testing.T) {
		w := httptest.NewRecorder()
		s.handleChunkedChunk(w, httptest.NewRequest(http.MethodPost, "/x?index=0", nil), noteID, "no-such-session")
		if w.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", w.Code)
		}
	})
	t.Run("session expired", func(t *testing.T) {
		// Failure mode prevented: uploading into an expired session would
		// resurrect garbage the janitor already forgot about.
		uploadID := uuid.NewString()
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{
			expiresAt: time.Now().UTC().Add(-time.Hour).Truncate(time.Second),
		})
		req := covinfraChunkRequest(t, http.MethodPost, "/x?index=0", "chunk", []byte("data"), nil)
		w := httptest.NewRecorder()
		s.handleChunkedChunk(w, req, noteID, uploadID)
		if w.Code != http.StatusGone {
			t.Fatalf("status = %d, want 410 (body %s)", w.Code, w.Body.String())
		}
	})

	uploadID := uuid.NewString()
	covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{totalChunks: 2, chunkSize: 4})

	cases := map[string]struct {
		query      map[string]string
		field      string
		chunk      []byte
		wantStatus int
	}{
		"non-numeric index":   {query: map[string]string{"index": "abc"}, field: "chunk", chunk: []byte("d"), wantStatus: http.StatusBadRequest},
		"negative index":      {query: map[string]string{"index": "-1"}, field: "chunk", chunk: []byte("d"), wantStatus: http.StatusBadRequest},
		"index out of range":  {query: map[string]string{"index": "2"}, field: "chunk", chunk: []byte("d"), wantStatus: http.StatusBadRequest},
		"missing index":       {query: map[string]string{}, field: "chunk", chunk: []byte("d"), wantStatus: http.StatusBadRequest},
		"missing chunk field": {query: map[string]string{"index": "0"}, field: "wrong", chunk: []byte("d"), wantStatus: http.StatusBadRequest},
		"chunk exceeds chunk_size": {
			// Failure mode prevented: an oversized chunk would corrupt the
			// assembled file layout (offsets are implicit by index).
			query: map[string]string{"index": "0"}, field: "chunk", chunk: []byte("0123456789"), wantStatus: http.StatusRequestEntityTooLarge,
		},
		"sha256 mismatch": {
			query: map[string]string{"index": "0", "sha256": "deadbeef"}, field: "chunk", chunk: []byte("abcd"), wantStatus: http.StatusBadRequest,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			req := covinfraChunkRequest(t, http.MethodPost, "/x", tc.field, tc.chunk, tc.query)
			w := httptest.NewRecorder()
			s.handleChunkedChunk(w, req, noteID, uploadID)
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", w.Code, tc.wantStatus, w.Body.String())
			}
		})
	}
}

// TestCovinfraHandleChunkedChunkSuccess covers the accept paths: correct
// sha256 (case-insensitive), re-upload short-circuit, and persistence.
func TestCovinfraHandleChunkedChunkSuccess(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "chunked-chunk-ok")

	t.Run("accepts chunk with matching sha256", func(t *testing.T) {
		uploadID := uuid.NewString()
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{totalChunks: 2, chunkSize: 16})
		chunk := []byte("abcd")
		sum := sha256.Sum256(chunk)
		// Uppercase hex: verification must be case-insensitive.
		req := covinfraChunkRequest(t, http.MethodPost, "/x", "chunk", chunk,
			map[string]string{"index": "0", "sha256": strings.ToUpper(hex.EncodeToString(sum[:]))})
		w := httptest.NewRecorder()
		s.handleChunkedChunk(w, req, noteID, uploadID)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
		}
		var resp struct {
			Index    int  `json:"index"`
			Received bool `json:"received"`
			Meta     struct {
				ChunksDone  int `json:"chunks_done"`
				TotalChunks int `json:"total_chunks"`
			} `json:"_meta"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.Index != 0 || !resp.Received || resp.Meta.ChunksDone != 1 || resp.Meta.TotalChunks != 2 {
			t.Fatalf("unexpected chunk response: %+v", resp)
		}
		// Chunk persisted to disk and recorded in chunks_done.
		if _, err := os.Stat(filepath.Join(chunksDir(uploadID), "0.chunk")); err != nil {
			t.Fatalf("chunk file not written: %v", err)
		}
		var done string
		if err := s.db.QueryRow(`SELECT chunks_done FROM upload_sessions WHERE upload_id = ?`, uploadID).Scan(&done); err != nil {
			t.Fatalf("read chunks_done: %v", err)
		}
		if done != "[0]" {
			t.Fatalf("chunks_done = %s, want [0]", done)
		}
	})

	t.Run("re-upload of a done chunk short-circuits", func(t *testing.T) {
		// Failure mode prevented: a retried chunk POST must not rewrite the
		// chunk file or double-count chunks_done.
		uploadID := uuid.NewString()
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{totalChunks: 2, chunksDone: "[0]"})
		covinfraWriteChunkFile(t, uploadID, 0, []byte("data"))
		// No multipart body at all: the short-circuit must fire before the
		// form is parsed when the recorded chunk data is actually present.
		req := httptest.NewRequest(http.MethodPost, "/x?index=0", nil)
		w := httptest.NewRecorder()
		s.handleChunkedChunk(w, req, noteID, uploadID)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
		}
		var done string
		if err := s.db.QueryRow(`SELECT chunks_done FROM upload_sessions WHERE upload_id = ?`, uploadID).Scan(&done); err != nil {
			t.Fatalf("read chunks_done: %v", err)
		}
		if done != "[0]" {
			t.Fatalf("chunks_done = %s, want unchanged [0]", done)
		}
	})
}

// --- Status ---

// TestCovinfraHandleChunkedStatus covers the status endpoint: method guard,
// the soft not_found answer, full state, and the embedded finish result.
func TestCovinfraHandleChunkedStatus(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "chunked-status")

	t.Run("wrong method", func(t *testing.T) {
		w := httptest.NewRecorder()
		s.handleChunkedStatus(w, httptest.NewRequest(http.MethodPost, "/x", nil), noteID, "x")
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", w.Code)
		}
	})
	t.Run("unknown session answers 200 not_found", func(t *testing.T) {
		// Failure mode prevented: the frontend poller must not log 404
		// errors for sessions cleaned up concurrently with finishing.
		w := httptest.NewRecorder()
		s.handleChunkedStatus(w, httptest.NewRequest(http.MethodGet, "/x", nil), noteID, "no-such")
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
		var resp map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp["status"] != "not_found" {
			t.Fatalf("status field = %v, want not_found", resp["status"])
		}
	})
	t.Run("active session state", func(t *testing.T) {
		uploadID := uuid.NewString()
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{
			filename: "pic.png", mime: "image/png", totalChunks: 3, chunksDone: "[0,2]", inline: true,
		})
		w := httptest.NewRecorder()
		s.handleChunkedStatus(w, httptest.NewRequest(http.MethodGet, "/x", nil), noteID, uploadID)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
		var resp struct {
			UploadID    string `json:"upload_id"`
			Filename    string `json:"filename"`
			TotalChunks int    `json:"total_chunks"`
			ChunksDone  []int  `json:"chunks_done"`
			Inline      bool   `json:"inline"`
			MimeType    string `json:"mime_type"`
			Status      string `json:"status"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.UploadID != uploadID || resp.Filename != "pic.png" || resp.TotalChunks != 3 ||
			resp.Inline != true || resp.MimeType != "image/png" || resp.Status != "uploading" {
			t.Fatalf("unexpected status response: %+v", resp)
		}
		if len(resp.ChunksDone) != 2 || resp.ChunksDone[0] != 0 || resp.ChunksDone[1] != 2 {
			t.Fatalf("chunks_done = %v, want [0 2]", resp.ChunksDone)
		}
	})
	t.Run("done session embeds finish result", func(t *testing.T) {
		uploadID := uuid.NewString()
		blob := `{"file":{"id":42},"markdown":"![x](/file/1/42)"}`
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{status: "done", finishResult: &blob})
		w := httptest.NewRecorder()
		s.handleChunkedStatus(w, httptest.NewRequest(http.MethodGet, "/x", nil), noteID, uploadID)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
		var resp map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		result, ok := resp["result"].(map[string]any)
		if !ok {
			t.Fatalf("result missing or not an object: %v", resp)
		}
		if _, ok := result["file"]; !ok {
			t.Fatalf("result lost its file payload: %v", result)
		}
	})
}

// --- Finalization claim ---

// TestCovinfraClaimChunkedUploadFinalization covers every branch of the
// claim state machine, including the reload-after-lost-race paths.
func TestCovinfraClaimChunkedUploadFinalization(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "chunked-claim")

	t.Run("nil row", func(t *testing.T) {
		if err := s.claimChunkedUploadFinalization(noteID, "x", nil); !errors.Is(err, errChunkedUploadNotFound) {
			t.Fatalf("err = %v, want errChunkedUploadNotFound", err)
		}
	})

	cases := map[string]struct {
		status  string
		wantErr error
		// wantTerminal matches the generic "terminal state" error.
		wantTerminal bool
	}{
		"processing is finalizing": {status: "processing", wantErr: errChunkedUploadAlreadyFinalizing},
		"assembling is finalizing": {status: "assembling", wantErr: errChunkedUploadAlreadyFinalizing},
		"verifying is finalizing":  {status: "verifying", wantErr: errChunkedUploadAlreadyFinalizing},
		"done is completed":        {status: "done", wantErr: errChunkedUploadAlreadyCompleted},
		"cancelled is terminal":    {status: "cancelled", wantTerminal: true},
		"failed is terminal":       {status: "failed", wantTerminal: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			uploadID := uuid.NewString()
			covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{status: tc.status})
			row, err := s.loadUploadSession(uploadID, noteID)
			if err != nil {
				t.Fatalf("load session: %v", err)
			}
			err = s.claimChunkedUploadFinalization(noteID, uploadID, row)
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if tc.wantTerminal && (err == nil || !strings.Contains(err.Error(), "terminal state")) {
				t.Fatalf("err = %v, want terminal-state error", err)
			}
		})
	}

	t.Run("successful claim flips to assembling", func(t *testing.T) {
		uploadID := uuid.NewString()
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{})
		row, err := s.loadUploadSession(uploadID, noteID)
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		if err := s.claimChunkedUploadFinalization(noteID, uploadID, row); err != nil {
			t.Fatalf("claim: %v", err)
		}
		if got := covinfraSessionStatus(t, s, uploadID); got != "assembling" {
			t.Fatalf("status = %q, want assembling", got)
		}
	})

	t.Run("lost race reloads and reports finalizing", func(t *testing.T) {
		// Failure mode prevented: two concurrent finishers must not both
		// assemble — the loser re-reads the row and backs off.
		uploadID := uuid.NewString()
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{})
		stale, err := s.loadUploadSession(uploadID, noteID)
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		// Another claimant wins between our read and our UPDATE.
		if _, err := s.db.Exec(`UPDATE upload_sessions SET status='assembling' WHERE upload_id=?`, uploadID); err != nil {
			t.Fatalf("rival claim: %v", err)
		}
		if err := s.claimChunkedUploadFinalization(noteID, uploadID, stale); !errors.Is(err, errChunkedUploadAlreadyFinalizing) {
			t.Fatalf("err = %v, want errChunkedUploadAlreadyFinalizing", err)
		}
	})

	t.Run("lost race reloads and reports completed", func(t *testing.T) {
		uploadID := uuid.NewString()
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{})
		stale, _ := s.loadUploadSession(uploadID, noteID)
		if _, err := s.db.Exec(`UPDATE upload_sessions SET status='done' WHERE upload_id=?`, uploadID); err != nil {
			t.Fatalf("rival finish: %v", err)
		}
		if err := s.claimChunkedUploadFinalization(noteID, uploadID, stale); !errors.Is(err, errChunkedUploadAlreadyCompleted) {
			t.Fatalf("err = %v, want errChunkedUploadAlreadyCompleted", err)
		}
	})

	t.Run("lost race reloads and reports terminal", func(t *testing.T) {
		uploadID := uuid.NewString()
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{})
		stale, _ := s.loadUploadSession(uploadID, noteID)
		if _, err := s.db.Exec(`UPDATE upload_sessions SET status='cancelled' WHERE upload_id=?`, uploadID); err != nil {
			t.Fatalf("rival cancel: %v", err)
		}
		err := s.claimChunkedUploadFinalization(noteID, uploadID, stale)
		if err == nil || !strings.Contains(err.Error(), "terminal state") {
			t.Fatalf("err = %v, want terminal-state error", err)
		}
	})

	t.Run("session vanished entirely", func(t *testing.T) {
		// A hand-built row for a nonexistent session: the guarded UPDATE
		// affects nothing and the reload fails -> not found.
		row := &uploadSessionRow{UploadID: "vanished", NoteID: noteID, Status: "uploading"}
		if err := s.claimChunkedUploadFinalization(noteID, "vanished", row); !errors.Is(err, errChunkedUploadNotFound) {
			t.Fatalf("err = %v, want errChunkedUploadNotFound", err)
		}
	})
}

// --- Finalize ---

// TestCovinfraFinalizeChunkedUploadSessionErrors covers finalize's failure
// branches and their status transitions.
func TestCovinfraFinalizeChunkedUploadSessionErrors(t *testing.T) {
	t.Run("media not configured", func(t *testing.T) {
		s := newTestServer(t)
		_, _, err := s.finalizeChunkedUploadSession(1, "x")
		if err == nil || !strings.Contains(err.Error(), "media not configured") {
			t.Fatalf("err = %v, want media-not-configured", err)
		}
	})

	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "chunked-finalize-err")

	t.Run("session not found", func(t *testing.T) {
		_, _, err := s.finalizeChunkedUploadSession(noteID, "no-such")
		if !errors.Is(err, errChunkedUploadNotFound) {
			t.Fatalf("err = %v, want errChunkedUploadNotFound", err)
		}
	})
	t.Run("session expired", func(t *testing.T) {
		uploadID := uuid.NewString()
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{
			expiresAt: time.Now().UTC().Add(-time.Hour).Truncate(time.Second),
		})
		_, _, err := s.finalizeChunkedUploadSession(noteID, uploadID)
		if !errors.Is(err, errChunkedUploadExpired) {
			t.Fatalf("err = %v, want errChunkedUploadExpired", err)
		}
	})
	t.Run("already completed", func(t *testing.T) {
		uploadID := uuid.NewString()
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{status: "done"})
		_, _, err := s.finalizeChunkedUploadSession(noteID, uploadID)
		if !errors.Is(err, errChunkedUploadAlreadyCompleted) {
			t.Fatalf("err = %v, want errChunkedUploadAlreadyCompleted", err)
		}
	})
	t.Run("not all chunks received remains retryable", func(t *testing.T) {
		// Failure mode prevented: finishing with missing chunks must return a
		// conflict without assembling or terminally poisoning the session.
		uploadID := uuid.NewString()
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{totalChunks: 2, chunksDone: "[0]"})
		covinfraWriteChunkFile(t, uploadID, 0, []byte("hello "))
		_, _, err := s.finalizeChunkedUploadSession(noteID, uploadID)
		if err == nil || !strings.Contains(err.Error(), "not all chunks received: 1/2") {
			t.Fatalf("err = %v, want not-all-chunks", err)
		}
		if got := covinfraSessionStatus(t, s, uploadID); got != "uploading" {
			t.Fatalf("status = %q, want uploading", got)
		}
	})
	t.Run("missing chunk file remains retryable", func(t *testing.T) {
		uploadID := uuid.NewString()
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{totalChunks: 2, chunksDone: "[0,1]"})
		covinfraWriteChunkFile(t, uploadID, 0, []byte("hello ")) // chunk 1 deliberately absent
		_, _, err := s.finalizeChunkedUploadSession(noteID, uploadID)
		if err == nil || !strings.Contains(err.Error(), "missing chunk 1") {
			t.Fatalf("err = %v, want missing-chunk", err)
		}
		if got := covinfraSessionStatus(t, s, uploadID); got != "uploading" {
			t.Fatalf("status = %q, want uploading", got)
		}
	})
	t.Run("whole-file sha256 mismatch marks failed", func(t *testing.T) {
		// Failure mode prevented: a corrupted assembly must never be
		// persisted as a file — the hash check is the integrity gate.
		uploadID := uuid.NewString()
		wrong := strings.Repeat("0", 64)
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{
			totalChunks: 1, chunksDone: "[0]", fileSHA256: &wrong,
		})
		covinfraWriteChunkFile(t, uploadID, 0, []byte("hello world"))
		_, _, err := s.finalizeChunkedUploadSession(noteID, uploadID)
		if err == nil || !strings.Contains(err.Error(), "file sha256 mismatch") {
			t.Fatalf("err = %v, want sha-mismatch", err)
		}
		if got := covinfraSessionStatus(t, s, uploadID); got != "failed" {
			t.Fatalf("status = %q, want failed", got)
		}
	})
}

// TestCovinfraFinalizeChunkedUploadSessionSuccess covers both finalize
// success shapes: plain attachment and inline with placeholder resolution.
func TestCovinfraFinalizeChunkedUploadSessionSuccess(t *testing.T) {
	s, _ := newTestServerWithMedia(t)

	t.Run("attachment finalize", func(t *testing.T) {
		noteID := covinfraCreateNoteDirect(t, s, "chunked-fin-attach")
		uploadID := uuid.NewString()
		content := []byte("hello world")
		sum := sha256.Sum256(content)
		sumHex := hex.EncodeToString(sum[:])
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{
			filename: "doc.bin", totalChunks: 1, chunksDone: "[0]", fileSHA256: &sumHex,
		})
		covinfraWriteChunkFile(t, uploadID, 0, content)

		resp, nf, err := s.finalizeChunkedUploadSession(noteID, uploadID)
		if err != nil {
			t.Fatalf("finalize: %v", err)
		}
		if nf == nil || nf.Filename != "doc.bin" {
			t.Fatalf("file record = %+v", nf)
		}
		if _, hasMarkdown := resp["markdown"]; hasMarkdown {
			t.Fatal("attachment finalize must not return markdown")
		}
		if got := covinfraSessionStatus(t, s, uploadID); got != "done" {
			t.Fatalf("status = %q, want done", got)
		}
		// Finish result persisted for idempotent re-finishes.
		var finishResult string
		if err := s.db.QueryRow(`SELECT finish_result FROM upload_sessions WHERE upload_id = ?`, uploadID).Scan(&finishResult); err != nil {
			t.Fatalf("read finish_result: %v", err)
		}
		if !strings.Contains(finishResult, "doc.bin") {
			t.Fatalf("finish_result = %s, want it to mention the file", finishResult)
		}
		// Attachment ref recorded.
		var refs int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM files_refs WHERE note_id = ? AND file_id = ? AND ref_kind = 'attachment'`, noteID, nf.ID).Scan(&refs); err != nil {
			t.Fatalf("count refs: %v", err)
		}
		if refs != 1 {
			t.Fatalf("attachment refs = %d, want 1", refs)
		}
		// Chunk temp dir cleaned up after success.
		if _, err := os.Stat(chunksDir(uploadID)); !os.IsNotExist(err) {
			t.Fatalf("chunk dir still exists after finalize: %v", err)
		}
	})

	t.Run("inline finalize resolves placeholder", func(t *testing.T) {
		// Failure mode prevented: an inline upload whose placeholder never
		// gets replaced leaves the note body pointing at a dead token.
		noteID := covinfraCreateNoteDirect(t, s, "chunked-fin-inline")
		if _, err := s.db.Exec(`INSERT INTO updates (note_id, body) VALUES (?, ?)`, noteID, "before ![pic](__upload__:tok-9) after"); err != nil {
			t.Fatalf("seed body: %v", err)
		}
		uploadID := uuid.NewString()
		token := "tok-9"
		content := fakePNG()
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{
			filename: "pic.png", mime: "image/png", totalSize: int64(len(content)), totalChunks: 1, chunksDone: "[0]",
			inline: true, placeholderToken: &token,
		})
		covinfraWriteChunkFile(t, uploadID, 0, content)

		resp, nf, err := s.finalizeChunkedUploadSession(noteID, uploadID)
		if err != nil {
			t.Fatalf("finalize: %v", err)
		}
		markdown, ok := resp["markdown"].(string)
		if !ok || markdown == "" {
			t.Fatalf("inline finalize lost markdown: %v", resp)
		}
		if !strings.HasPrefix(markdown, "![") {
			t.Fatalf("image markdown = %q, want image embed syntax", markdown)
		}
		if nf == nil || !nf.IsImage {
			t.Fatalf("file record = %+v, want image", nf)
		}
		var body string
		if err := s.db.QueryRow(`SELECT body FROM updates WHERE note_id = ? ORDER BY id DESC LIMIT 1`, noteID).Scan(&body); err != nil {
			t.Fatalf("read body: %v", err)
		}
		if strings.Contains(body, "__upload__:tok-9") {
			t.Fatalf("placeholder not resolved in body: %s", body)
		}
		if !strings.Contains(body, fmt.Sprintf("/file/%d/%d", noteID, nf.ID)) {
			t.Fatalf("body missing real file URL: %s", body)
		}
	})
}

// --- Auto-finish trigger ---

// TestCovinfraMaybeAutoFinishChunkedUpload covers both sides of the trigger:
// incomplete sessions are left alone, complete ones finalize in background.
func TestCovinfraMaybeAutoFinishChunkedUpload(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "chunked-autofinish")

	t.Run("incomplete session untouched", func(t *testing.T) {
		uploadID := uuid.NewString()
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{totalChunks: 2, chunksDone: "[0]"})
		s.maybeAutoFinishChunkedUpload(noteID, uploadID, 1, 2)
		if got := covinfraSessionStatus(t, s, uploadID); got != "uploading" {
			t.Fatalf("status = %q, want uploading (no auto-finish for incomplete session)", got)
		}
	})
	t.Run("complete session finalizes", func(t *testing.T) {
		uploadID := uuid.NewString()
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{totalChunks: 1, chunksDone: "[0]"})
		covinfraWriteChunkFile(t, uploadID, 0, []byte("hello world"))
		s.maybeAutoFinishChunkedUpload(noteID, uploadID, 1, 1)
		waitForChunkedUploadDone(t, s, uploadID) // deadline-bounded poll
	})
}

// --- Await finish ---

// TestCovinfraAwaitChunkedUploadFinish covers the await loop's outcomes:
// not-found, done with/without a usable result blob, failed, and timeout.
func TestCovinfraAwaitChunkedUploadFinish(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "chunked-await")

	// Shrink the poll budget for the timeout case; restored via Cleanup.
	prevPoll, prevTimeout := chunkedFinishAwaitPoll, chunkedFinishAwaitTimeout
	chunkedFinishAwaitPoll = time.Millisecond
	chunkedFinishAwaitTimeout = 30 * time.Millisecond
	t.Cleanup(func() { chunkedFinishAwaitPoll, chunkedFinishAwaitTimeout = prevPoll, prevTimeout })

	t.Run("unknown session", func(t *testing.T) {
		_, err := s.awaitChunkedUploadFinish(noteID, "no-such")
		if !errors.Is(err, errChunkedUploadNotFound) {
			t.Fatalf("err = %v, want errChunkedUploadNotFound", err)
		}
	})
	t.Run("done with result", func(t *testing.T) {
		uploadID := uuid.NewString()
		blob := `{"file":{"id":5},"markdown":"m"}`
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{status: "done", finishResult: &blob})
		resp, err := s.awaitChunkedUploadFinish(noteID, uploadID)
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if resp == nil || resp["markdown"] != "m" {
			t.Fatalf("resp = %v, want the persisted blob", resp)
		}
	})
	t.Run("done without result falls back to conflict", func(t *testing.T) {
		uploadID := uuid.NewString()
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{status: "done"})
		resp, err := s.awaitChunkedUploadFinish(noteID, uploadID)
		if err != nil || resp != nil {
			t.Fatalf("resp = %v, err = %v; want (nil, nil)", resp, err)
		}
	})
	t.Run("done with corrupt result falls back to conflict", func(t *testing.T) {
		uploadID := uuid.NewString()
		blob := `{not json`
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{status: "done", finishResult: &blob})
		resp, err := s.awaitChunkedUploadFinish(noteID, uploadID)
		if err != nil || resp != nil {
			t.Fatalf("resp = %v, err = %v; want (nil, nil)", resp, err)
		}
	})
	t.Run("failed surfaces the winner's error", func(t *testing.T) {
		uploadID := uuid.NewString()
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{status: "failed"})
		_, err := s.awaitChunkedUploadFinish(noteID, uploadID)
		if err == nil || !strings.Contains(err.Error(), "upload finalize failed") {
			t.Fatalf("err = %v, want finalize-failed", err)
		}
	})
	t.Run("still finalizing past the budget", func(t *testing.T) {
		uploadID := uuid.NewString()
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{status: "assembling"})
		resp, err := s.awaitChunkedUploadFinish(noteID, uploadID)
		if err != nil || resp != nil {
			t.Fatalf("resp = %v, err = %v; want (nil, nil) on timeout", resp, err)
		}
	})
}

// --- Finish handler error mapping ---

// TestCovinfraHandleChunkedFinishErrors covers the handler's status-code
// mapping for each finalize failure class.
func TestCovinfraHandleChunkedFinishErrors(t *testing.T) {
	t.Run("media not configured", func(t *testing.T) {
		s := newTestServer(t)
		w := httptest.NewRecorder()
		s.handleChunkedFinish(w, httptest.NewRequest(http.MethodPost, "/x", nil), 1, "x")
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", w.Code)
		}
	})

	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "chunked-finish-err")

	t.Run("wrong method", func(t *testing.T) {
		w := httptest.NewRecorder()
		s.handleChunkedFinish(w, httptest.NewRequest(http.MethodGet, "/x", nil), noteID, "x")
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", w.Code)
		}
	})

	cases := map[string]struct {
		opts       covinfraSessionOpts
		writeChunk bool
		wantStatus int
		wantBody   string
	}{
		"unknown session": {
			opts: covinfraSessionOpts{}, wantStatus: http.StatusNotFound, wantBody: "upload session not found",
		},
		"expired session": {
			opts:       covinfraSessionOpts{expiresAt: time.Now().UTC().Add(-time.Hour).Truncate(time.Second)},
			wantStatus: http.StatusGone, wantBody: "upload session expired",
		},
		"not all chunks": {
			opts:       covinfraSessionOpts{totalChunks: 2, chunksDone: "[0]"},
			writeChunk: true, wantStatus: http.StatusConflict, wantBody: "not all chunks received",
		},
		"missing chunk file": {
			opts:       covinfraSessionOpts{totalChunks: 2, chunksDone: "[0,1]"},
			writeChunk: true, wantStatus: http.StatusConflict, wantBody: "missing chunk 1",
		},
		"sha256 mismatch": {
			opts: func() covinfraSessionOpts {
				wrong := strings.Repeat("0", 64)
				return covinfraSessionOpts{totalChunks: 1, chunksDone: "[0]", fileSHA256: &wrong}
			}(),
			writeChunk: true, wantStatus: http.StatusBadRequest, wantBody: "file sha256 mismatch",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			uploadID := uuid.NewString()
			if name == "unknown session" {
				uploadID = "no-such-session"
			} else {
				covinfraInsertSession(t, s, noteID, uploadID, tc.opts)
			}
			if tc.writeChunk {
				covinfraWriteChunkFile(t, uploadID, 0, []byte("hello world"))
			}
			w := httptest.NewRecorder()
			s.handleChunkedFinish(w, httptest.NewRequest(http.MethodPost, "/x", nil), noteID, uploadID)
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", w.Code, tc.wantStatus, w.Body.String())
			}
			if !strings.Contains(w.Body.String(), tc.wantBody) {
				t.Fatalf("body %q missing %q", w.Body.String(), tc.wantBody)
			}
		})
	}
}

// --- Cancel ---

// TestCovinfraHandleChunkedCancel covers the cancel endpoint including
// verification that both the DB row and the chunk directory are removed.
func TestCovinfraHandleChunkedCancel(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "chunked-cancel")

	t.Run("wrong method", func(t *testing.T) {
		w := httptest.NewRecorder()
		s.handleChunkedCancel(w, httptest.NewRequest(http.MethodGet, "/x", nil), noteID, "x")
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", w.Code)
		}
	})
	t.Run("unknown session", func(t *testing.T) {
		w := httptest.NewRecorder()
		s.handleChunkedCancel(w, httptest.NewRequest(http.MethodPost, "/x", nil), noteID, "no-such")
		if w.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", w.Code)
		}
	})
	t.Run("cancel removes row and chunks", func(t *testing.T) {
		// Failure mode prevented: a cancelled upload leaving its chunk
		// files behind would leak disk space until the temp dir is wiped.
		uploadID := uuid.NewString()
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{})
		covinfraWriteChunkFile(t, uploadID, 0, []byte("data"))

		w := httptest.NewRecorder()
		s.handleChunkedCancel(w, httptest.NewRequest(http.MethodPost, "/x", nil), noteID, uploadID)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
		}
		var resp map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp["status"] != "cancelled" {
			t.Fatalf("status field = %q, want cancelled", resp["status"])
		}
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM upload_sessions WHERE upload_id = ?`, uploadID).Scan(&n); err != nil {
			t.Fatalf("count sessions: %v", err)
		}
		if n != 0 {
			t.Fatal("session row still present after cancel")
		}
		if _, err := os.Stat(chunksDir(uploadID)); !os.IsNotExist(err) {
			t.Fatalf("chunk dir still present after cancel: %v", err)
		}
	})
}

// --- Pending ---

// TestCovinfraHandleChunkedPending covers the resume-list endpoint: method
// guard, empty list, and the terminal/expired exclusions.
func TestCovinfraHandleChunkedPending(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "chunked-pending")

	t.Run("wrong method", func(t *testing.T) {
		w := httptest.NewRecorder()
		s.handleChunkedPending(w, httptest.NewRequest(http.MethodPost, "/x", nil), noteID)
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", w.Code)
		}
	})
	t.Run("empty list is a JSON array", func(t *testing.T) {
		// Failure mode prevented: a nil slice would serialize as null and
		// break the frontend's resume loop.
		w := httptest.NewRecorder()
		s.handleChunkedPending(w, httptest.NewRequest(http.MethodGet, "/x", nil), noteID)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
		if strings.TrimSpace(w.Body.String()) != "[]" {
			t.Fatalf("body = %q, want []", w.Body.String())
		}
	})
	t.Run("lists only resumable sessions", func(t *testing.T) {
		activeID := uuid.NewString()
		hash := "pending-hash"
		covinfraInsertSession(t, s, noteID, activeID, covinfraSessionOpts{
			filename: "resume.bin", totalChunks: 4, chunksDone: "[0,1]", fileSHA256: &hash,
		})
		covinfraInsertSession(t, s, noteID, uuid.NewString(), covinfraSessionOpts{status: "done"})
		covinfraInsertSession(t, s, noteID, uuid.NewString(), covinfraSessionOpts{status: "failed"})
		covinfraInsertSession(t, s, noteID, uuid.NewString(), covinfraSessionOpts{
			expiresAt: time.Now().UTC().Add(-time.Hour).Truncate(time.Second),
		})
		// Another note's session must not leak into this note's list.
		otherNote := covinfraCreateNoteDirect(t, s, "chunked-pending-other")
		covinfraInsertSession(t, s, otherNote, uuid.NewString(), covinfraSessionOpts{})

		w := httptest.NewRecorder()
		s.handleChunkedPending(w, httptest.NewRequest(http.MethodGet, "/x", nil), noteID)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
		}
		var list []struct {
			UploadID    string `json:"upload_id"`
			Filename    string `json:"filename"`
			TotalChunks int    `json:"total_chunks"`
			ChunksDone  []int  `json:"chunks_done"`
			FileSHA256  string `json:"file_sha256"`
			Status      string `json:"status"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(list) != 1 {
			t.Fatalf("pending list = %+v, want exactly the active session", list)
		}
		entry := list[0]
		if entry.UploadID != activeID || entry.Filename != "resume.bin" || entry.TotalChunks != 4 ||
			entry.FileSHA256 != hash || entry.Status != "uploading" {
			t.Fatalf("unexpected pending entry: %+v", entry)
		}
		if len(entry.ChunksDone) != 2 {
			t.Fatalf("chunks_done = %v, want [0 1]", entry.ChunksDone)
		}
	})
}

// --- Session lookup by hash ---

// TestCovinfraLoadUploadSessionByHash covers the hash-resume lookup's
// filtering: no match, expired, terminal, and newest-first selection.
func TestCovinfraLoadUploadSessionByHash(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "chunked-byhash")

	t.Run("no match", func(t *testing.T) {
		if row := s.loadUploadSessionByHash(noteID, "nope"); row != nil {
			t.Fatalf("row = %+v, want nil", row)
		}
	})
	t.Run("expired session ignored", func(t *testing.T) {
		uploadID := uuid.NewString()
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{
			fileSHA256: covinfraStrPtr("h-exp"),
			expiresAt:  time.Now().UTC().Add(-time.Hour).Truncate(time.Second),
		})
		if row := s.loadUploadSessionByHash(noteID, "h-exp"); row != nil {
			t.Fatalf("expired session returned: %+v", row)
		}
	})
	t.Run("terminal session ignored", func(t *testing.T) {
		uploadID := uuid.NewString()
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{fileSHA256: covinfraStrPtr("h-done"), status: "done"})
		if row := s.loadUploadSessionByHash(noteID, "h-done"); row != nil {
			t.Fatalf("done session returned: %+v", row)
		}
	})
	t.Run("newest matching session wins", func(t *testing.T) {
		older := uuid.NewString()
		newer := uuid.NewString()
		base := time.Now().UTC().Truncate(time.Second)
		covinfraInsertSession(t, s, noteID, older, covinfraSessionOpts{
			fileSHA256: covinfraStrPtr("h-multi"), createdAt: base.Add(-time.Hour),
		})
		covinfraInsertSession(t, s, noteID, newer, covinfraSessionOpts{
			fileSHA256: covinfraStrPtr("h-multi"), createdAt: base,
		})
		row := s.loadUploadSessionByHash(noteID, "h-multi")
		if row == nil {
			t.Fatal("no session found")
		}
		if row.UploadID != newer {
			t.Fatalf("upload_id = %s, want the newer session %s", row.UploadID, newer)
		}
	})
}

// covinfraStrPtr is a tiny local helper for fixture pointers.
func covinfraStrPtr(s string) *string { return &s }

// --- addChunkDone / updateUploadStatus / cleanupUploadSession ---

// TestCovinfraAddChunkDoneEdgeCases covers dedupe, corrupt-JSON recovery,
// and the missing-session error (the concurrency case lives in
// chunked_done_race_test.go).
func TestCovinfraAddChunkDoneEdgeCases(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "chunked-adddone")

	t.Run("deduplicates repeated index", func(t *testing.T) {
		// Failure mode prevented: a retried chunk POST must not record the
		// same index twice (the count drives auto-finish).
		uploadID := uuid.NewString()
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{totalChunks: 3})
		if _, err := s.addChunkDone(uploadID, 1, 3); err != nil {
			t.Fatalf("add: %v", err)
		}
		done, err := s.addChunkDone(uploadID, 1, 3)
		if err != nil {
			t.Fatalf("re-add: %v", err)
		}
		if len(done) != 1 || done[0] != 1 {
			t.Fatalf("done = %v, want [1]", done)
		}
	})
	t.Run("corrupt chunks_done JSON is reset", func(t *testing.T) {
		uploadID := uuid.NewString()
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{totalChunks: 3, chunksDone: "{corrupt"})
		done, err := s.addChunkDone(uploadID, 2, 3)
		if err != nil {
			t.Fatalf("add: %v", err)
		}
		if len(done) != 1 || done[0] != 2 {
			t.Fatalf("done = %v, want [2] after corrupt reset", done)
		}
	})
	t.Run("unknown session errors", func(t *testing.T) {
		if _, err := s.addChunkDone("no-such-session", 0, 1); err == nil {
			t.Fatal("expected error for unknown session")
		}
	})
}

// TestCovinfraUpdateUploadStatus covers both the write and the
// log-and-swallow error path (a closed DB must not panic the caller).
func TestCovinfraUpdateUploadStatus(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "chunked-updatestatus")
	uploadID := uuid.NewString()
	covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{})

	s.updateUploadStatus(uploadID, "verifying")
	if got := covinfraSessionStatus(t, s, uploadID); got != "verifying" {
		t.Fatalf("status = %q, want verifying", got)
	}

	// Error path: the failure is logged, not propagated (no return value).
	// Use an isolated server so this test's session cleanup still has an open DB.
	closed, _ := newTestServerWithMedia(t)
	if err := closed.db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	closed.updateUploadStatus(uploadID, "done") // must not panic
}

// TestCovinfraCleanupUploadSession verifies row + directory removal
// directly (the cancel-handler test covers it through HTTP).
func TestCovinfraCleanupUploadSession(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "chunked-cleanup")
	uploadID := uuid.NewString()
	covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{})
	covinfraWriteChunkFile(t, uploadID, 0, []byte("data"))

	if err := s.cleanupUploadSession(uploadID); err != nil {
		t.Fatalf("cleanup upload session %s: %v", uploadID, err)
	}

	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM upload_sessions WHERE upload_id = ?`, uploadID).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 0 {
		t.Fatal("session row survived cleanup")
	}
	if _, err := os.Stat(chunksDir(uploadID)); !os.IsNotExist(err) {
		t.Fatalf("chunk dir survived cleanup: %v", err)
	}
	// Idempotent: a second cleanup of the same id is a no-op.
	if err := s.cleanupUploadSession(uploadID); err != nil {
		t.Fatalf("cleanup upload session %s: %v", uploadID, err)
	}
}

// --- parseTime / sha256Hex ---

// TestCovinfraParseTime table-drives the timestamp parser, including the
// fallback layout and the unparseable-input zero-time contract (callers
// treat zero as expired).
func TestCovinfraParseTime(t *testing.T) {
	cases := map[string]struct {
		in       string
		wantZero bool
		want     time.Time
	}{
		"empty string": {
			in: "", wantZero: true,
			// Failure mode prevented: an empty expires_at must read as
			// expired, not as a zero-value success.
		},
		"millis layout": {
			in:   "2026-03-04T05:06:07.123Z",
			want: time.Date(2026, 3, 4, 5, 6, 7, 123000000, time.UTC),
		},
		"whole-second fallback layout": {
			// SQLite defaults and the DATETIME scan round-trip produce
			// timestamps without fractional seconds.
			in:   "2026-03-04T05:06:07Z",
			want: time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC),
		},
		"garbage is zero": {
			in: "not-a-timestamp", wantZero: true,
		},
		"sqlites space separator is zero": {
			// The app never stores this shape; accepting it silently would
			// mask a format drift.
			in: "2026-03-04 05:06:07", wantZero: true,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := parseTime(tc.in)
			if tc.wantZero {
				if !got.IsZero() {
					t.Fatalf("parseTime(%q) = %v, want zero", tc.in, got)
				}
				return
			}
			if !got.Equal(tc.want) {
				t.Fatalf("parseTime(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

// TestCovinfraSha256Hex pins the helper against the well-known SHA-256
// test vectors (a wrong hash here would silently disable integrity checks).
func TestCovinfraSha256Hex(t *testing.T) {
	cases := map[string]struct {
		in   string
		want string
	}{
		"empty": {in: "", want: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
		"abc":   {in: "abc", want: "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := sha256Hex([]byte(tc.in)); got != tc.want {
				t.Fatalf("sha256Hex(%q) = %s, want %s", tc.in, got, tc.want)
			}
		})
	}
}

// --- Expired session janitor ---

// TestCovinfraCleanupExpiredUploadSessions covers the startup janitor:
// expired sessions (row + chunks) are removed, live ones are kept.
func TestCovinfraCleanupExpiredUploadSessions(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "chunked-janitor")

	expiredID := uuid.NewString()
	covinfraInsertSession(t, s, noteID, expiredID, covinfraSessionOpts{
		expiresAt: time.Now().UTC().Add(-time.Hour).Truncate(time.Second),
	})
	covinfraWriteChunkFile(t, expiredID, 0, []byte("stale"))

	activeID := uuid.NewString()
	covinfraInsertSession(t, s, noteID, activeID, covinfraSessionOpts{
		expiresAt: time.Now().UTC().Add(time.Hour).Truncate(time.Second),
	})
	covinfraWriteChunkFile(t, activeID, 0, []byte("fresh"))

	removed, err := s.CleanupExpiredUploadSessions()
	if err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if removed != 1 {
		t.Fatalf("removed = %d, want 1", removed)
	}

	var expiredCount, activeCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM upload_sessions WHERE upload_id = ?`, expiredID).Scan(&expiredCount); err != nil {
		t.Fatalf("count expired: %v", err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM upload_sessions WHERE upload_id = ?`, activeID).Scan(&activeCount); err != nil {
		t.Fatalf("count active: %v", err)
	}
	if expiredCount != 0 {
		t.Fatal("expired session row survived the janitor")
	}
	if activeCount != 1 {
		t.Fatal("active session was removed by the janitor")
	}
	if _, err := os.Stat(chunksDir(expiredID)); !os.IsNotExist(err) {
		t.Fatalf("expired chunk dir survived: %v", err)
	}
	if _, err := os.Stat(chunksDir(activeID)); err != nil {
		t.Fatalf("active chunk dir removed: %v", err)
	}
}
