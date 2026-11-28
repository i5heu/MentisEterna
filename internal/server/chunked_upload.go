package server

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/i5heu/MentisEterna/internal/media"
)

// Chunked upload temporary directory under os.TempDir().
const chunkTempDirName = "mentis-chunked"

// uploadSessionRow mirrors a row in the upload_sessions table.
type uploadSessionRow struct {
	UploadID         string
	NoteID           int64
	Filename         string
	MimeType         string
	TotalSize        int64
	ChunkSize        int64
	TotalChunks      int
	FileSHA256       *string
	Inline           bool
	ChunksDone       string // JSON array of ints
	Status           string
	FinishResult     *string // JSON result blob when status=done
	PlaceholderToken *string // client-generated token for body replacement
	CreatedAt        string
	ExpiresAt        string
}

// chunksDir returns the temp directory for a given upload session.
func chunksDir(uploadID string) string {
	return filepath.Join(os.TempDir(), chunkTempDirName, uploadID)
}

// --- Route dispatcher ---

// handleChunkedRoute dispatches chunked upload requests based on the URL path.
// Called from the /notes/ dispatcher when the path contains "/chunked/".
func (s *Server) handleChunkedRoute(w http.ResponseWriter, r *http.Request) {
	// Extract note ID from path like "/notes/{noteID}/chunked/..."
	path := strings.TrimPrefix(r.URL.Path, "/notes/")
	idx := strings.Index(path, "/chunked/")
	if idx < 0 {
		http.Error(w, "invalid chunked upload path", http.StatusBadRequest)
		return
	}
	noteID, err := strconv.ParseInt(path[:idx], 10, 64)
	if err != nil || noteID <= 0 {
		http.Error(w, "invalid note id", http.StatusBadRequest)
		return
	}

	// Remaining path after "/notes/{noteID}/chunked"
	path = strings.TrimPrefix(path[idx+len("/chunked"):], "/")

	if path == "start" {
		s.handleChunkedStart(w, r, noteID)
		return
	}

	if path == "pending" {
		s.handleChunkedPending(w, r, noteID)
		return
	}

	// Parse "/{uploadID}" or "/{uploadID}/chunk" or "/{uploadID}/finish" or "/{uploadID}/cancel"
	parts := strings.SplitN(path, "/", 2)
	if len(parts) < 1 || parts[0] == "" {
		http.Error(w, "missing upload id", http.StatusBadRequest)
		return
	}
	uploadID := parts[0]
	action := ""
	if len(parts) > 1 {
		action = parts[1]
	}

	switch action {
	case "":
		// GET /notes/{id}/chunked/{uploadID} — get session state
		s.handleChunkedStatus(w, r, noteID, uploadID)
	case "chunk":
		s.handleChunkedChunk(w, r, noteID, uploadID)
	case "finish":
		s.handleChunkedFinish(w, r, noteID, uploadID)
	case "cancel":
		s.handleChunkedCancel(w, r, noteID, uploadID)
	default:
		http.Error(w, "unknown chunked action", http.StatusNotFound)
	}
}

// --- Handlers ---

// handleChunkedStart starts a new chunked upload session.
// POST /notes/{id}/chunked/start
func (s *Server) handleChunkedStart(w http.ResponseWriter, r *http.Request, noteID int64) {
	if s.mediaService == nil {
		http.Error(w, "media not configured", http.StatusServiceUnavailable)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Verify note exists.
	var exists bool
	if err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM notes WHERE id = ?)`, noteID).Scan(&exists); err != nil || !exists {
		http.Error(w, "note not found", http.StatusNotFound)
		return
	}

	var req struct {
		Filename         string `json:"filename"`
		MimeType         string `json:"mime_type"`
		TotalSize        int64  `json:"total_size"`
		ChunkSize        int64  `json:"chunk_size"`
		TotalChunks      int    `json:"total_chunks"`
		FileSHA256       string `json:"file_sha256,omitempty"`
		Inline           bool   `json:"inline"`
		PlaceholderToken string `json:"placeholder_token,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if req.Filename == "" {
		req.Filename = "untitled"
	}
	if req.TotalSize <= 0 || req.ChunkSize <= 0 || req.TotalChunks <= 0 {
		http.Error(w, "total_size, chunk_size, and total_chunks must be positive", http.StatusBadRequest)
		return
	}
	// Validate total size against configured limits.
	maxBytes := s.cfg.MaxUploadBytes
	if req.Inline {
		maxBytes = s.cfg.MaxInlineUploadBytes
	}
	if req.TotalSize > maxBytes {
		http.Error(w, "total file size exceeds configured limit", http.StatusRequestEntityTooLarge)
		return
	}

	var fileSHA256 *string
	if req.FileSHA256 != "" {
		fileSHA256 = &req.FileSHA256
	}

	var placeholderToken *string
	if req.PlaceholderToken != "" {
		placeholderToken = &req.PlaceholderToken
	}

	// Strong idempotency: if this exact placeholder token already has a live or
	// completed upload session, return it. This prevents stale IndexedDB resume
	// entries from re-uploading a file after the browser or server restarts.
	if placeholderToken != nil && *placeholderToken != "" {
		existing := s.loadUploadSessionByPlaceholder(noteID, *placeholderToken)
		if existing != nil {
			writeJSON(w, http.StatusOK, buildChunkedStartResponse(existing))
			return
		}
	}

	// Fallback idempotency for unfinished sessions matched by file hash.
	if fileSHA256 != nil && *fileSHA256 != "" {
		existing := s.loadUploadSessionByHash(noteID, *fileSHA256)
		if existing != nil {
			writeJSON(w, http.StatusOK, buildChunkedStartResponse(existing))
			return
		}
	}

	uploadID := uuid.New().String()
	expiresAt := time.Now().UTC().Add(12 * time.Hour)
	inlineVal := 0
	if req.Inline {
		inlineVal = 1
	}

	_, err := s.db.Exec(
		`INSERT INTO upload_sessions (upload_id, note_id, filename, mime_type, total_size, chunk_size, total_chunks, file_sha256, inline, expires_at, placeholder_token)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		uploadID, noteID, req.Filename, req.MimeType, req.TotalSize, req.ChunkSize, req.TotalChunks,
		fileSHA256, inlineVal, expiresAt.UTC().Format("2006-01-02T15:04:05.000Z"), placeholderToken,
	)
	if err != nil {
		writeErr(w, err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"upload_id":   uploadID,
		"chunks_done": []int{},
		"status":      "uploading",
	})
}

func buildChunkedStartResponse(row *uploadSessionRow) map[string]interface{} {
	if row == nil {
		return map[string]interface{}{
			"upload_id":   "",
			"chunks_done": []int{},
			"status":      "",
		}
	}
	var chunksDone []int
	_ = json.Unmarshal([]byte(row.ChunksDone), &chunksDone)
	resp := map[string]interface{}{
		"upload_id":   row.UploadID,
		"chunks_done": chunksDone,
		"status":      row.Status,
	}
	if row.FinishResult != nil && *row.FinishResult != "" {
		var result json.RawMessage
		if json.Unmarshal([]byte(*row.FinishResult), &result) == nil {
			resp["result"] = result
		}
	}
	return resp
}

// handleChunkedChunk uploads a single chunk.
// POST /notes/{id}/chunked/{uploadID}/chunk
func (s *Server) handleChunkedChunk(w http.ResponseWriter, r *http.Request, noteID int64, uploadID string) {
	if s.mediaService == nil {
		http.Error(w, "media not configured", http.StatusServiceUnavailable)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	row, err := s.loadUploadSession(uploadID, noteID)
	if err != nil {
		http.Error(w, "upload session not found", http.StatusNotFound)
		return
	}

	if t := parseTime(row.ExpiresAt); t.IsZero() || time.Now().UTC().After(t) {
		http.Error(w, "upload session expired", http.StatusGone)
		return
	}

	// Parse chunk index from the query string or form value — this does not
	// require reading the multipart body, so we can short-circuit early for
	// chunks that are already done.
	indexStr := r.FormValue("index")
	chunkIndex, err := strconv.Atoi(indexStr)
	if err != nil || chunkIndex < 0 || chunkIndex >= row.TotalChunks {
		http.Error(w, "invalid or out-of-range chunk index", http.StatusBadRequest)
		return
	}

	// Skip re-upload if this chunk is already recorded.
	var chunksDone []int
	_ = json.Unmarshal([]byte(row.ChunksDone), &chunksDone)
	for _, idx := range chunksDone {
		if idx == chunkIndex {
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"index":    chunkIndex,
				"received": true,
				"_meta":    map[string]interface{}{"chunks_done": len(chunksDone), "total_chunks": row.TotalChunks},
			})
			return
		}
	}

	// Read multipart form.
	// The chunk body is limited to chunk_size + some overhead.
	s.setLongWriteDeadline(w)
	limitUploadBody(w, r, row.ChunkSize+1<<20) // allow ~1MB overhead for multipart framing

	chunkReader, _, err := r.FormFile("chunk")
	if err != nil {
		http.Error(w, "missing chunk in form field 'chunk'", http.StatusBadRequest)
		return
	}
	defer func() { _ = chunkReader.Close() }()

	expectedSHA256 := r.FormValue("sha256")

	// Read chunk into memory.
	chunkBytes, err := io.ReadAll(io.LimitReader(chunkReader, row.ChunkSize+1))
	if err != nil {
		writeErr(w, err)
		return
	}
	if int64(len(chunkBytes)) > row.ChunkSize {
		http.Error(w, "chunk exceeds declared chunk_size", http.StatusRequestEntityTooLarge)
		return
	}

	// Verify SHA-256.
	if expectedSHA256 != "" {
		actual := sha256Hex(chunkBytes)
		if !strings.EqualFold(actual, expectedSHA256) {
			http.Error(w, fmt.Sprintf("chunk sha256 mismatch: got %s, expected %s", actual, expectedSHA256), http.StatusBadRequest)
			return
		}
	}

	// Save chunk to disk.
	dir := chunksDir(uploadID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		writeErr(w, fmt.Errorf("create chunk dir: %w", err))
		return
	}
	chunkPath := filepath.Join(dir, fmt.Sprintf("%d.chunk", chunkIndex))
	if err := os.WriteFile(chunkPath, chunkBytes, 0600); err != nil {
		writeErr(w, fmt.Errorf("write chunk: %w", err))
		return
	}

	// Update chunks_done in DB.
	done, err := s.addChunkDone(uploadID, chunkIndex, row.TotalChunks)
	if err != nil {
		writeErr(w, err)
		return
	}

	// Once the final chunk lands, the server can finalize the upload on its own.
	// This makes placeholder replacement robust even if the browser reloads or
	// disappears before it can call /finish.
	s.maybeAutoFinishChunkedUpload(noteID, uploadID, len(done), row.TotalChunks)

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"index":    chunkIndex,
		"received": true,
		"_meta":    map[string]interface{}{"chunks_done": len(done), "total_chunks": row.TotalChunks},
	})
}

// handleChunkedStatus returns the current state of a chunked upload session.
// GET /notes/{id}/chunked/{uploadID}
func (s *Server) handleChunkedStatus(w http.ResponseWriter, r *http.Request, noteID int64, uploadID string) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	row, err := s.loadUploadSession(uploadID, noteID)
	if err != nil {
		// Session may have been cleaned up concurrently (finish handler runs
		// cleanup after writing the response). Return 200 with a terminal
		// status so the frontend poller doesn't log 404 errors.
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"status": "not_found",
		})
		return
	}

	var chunksDone []int
	_ = json.Unmarshal([]byte(row.ChunksDone), &chunksDone)

	resp := map[string]interface{}{
		"upload_id":    row.UploadID,
		"filename":     row.Filename,
		"total_chunks": row.TotalChunks,
		"total_size":   row.TotalSize,
		"chunk_size":   row.ChunkSize,
		"chunks_done":  chunksDone,
		"inline":       row.Inline,
		"mime_type":    row.MimeType,
		"status":       row.Status,
	}
	// Include finish result when the upload is done, so the worker
	// can get the file record even if finish returned 409 (reload scenario).
	if row.FinishResult != nil && *row.FinishResult != "" {
		var result json.RawMessage
		if json.Unmarshal([]byte(*row.FinishResult), &result) == nil {
			resp["result"] = result
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

var (
	errChunkedUploadNotFound          = stderrors.New("upload session not found")
	errChunkedUploadExpired           = stderrors.New("upload session expired")
	errChunkedUploadAlreadyFinalizing = stderrors.New("upload already being finalized")
	errChunkedUploadAlreadyCompleted  = stderrors.New("upload already completed")
)

func (s *Server) claimChunkedUploadFinalization(noteID int64, uploadID string, row *uploadSessionRow) error {
	if row == nil {
		return errChunkedUploadNotFound
	}
	if row.Status == "processing" || row.Status == "assembling" || row.Status == "verifying" {
		return errChunkedUploadAlreadyFinalizing
	}
	if row.Status == "done" {
		return errChunkedUploadAlreadyCompleted
	}
	if row.Status != "" && row.Status != "uploading" {
		return fmt.Errorf("upload session is in terminal state: %s", row.Status)
	}

	res, err := s.db.Exec(
		`UPDATE upload_sessions
		 SET status = 'assembling'
		 WHERE upload_id = ? AND note_id = ? AND (status = 'uploading' OR status = '')`,
		uploadID, noteID,
	)
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected > 0 {
		return nil
	}

	current, err := s.loadUploadSession(uploadID, noteID)
	if err != nil {
		return errChunkedUploadNotFound
	}
	if current.Status == "processing" || current.Status == "assembling" || current.Status == "verifying" {
		return errChunkedUploadAlreadyFinalizing
	}
	if current.Status == "done" {
		return errChunkedUploadAlreadyCompleted
	}
	if current.Status != "" && current.Status != "uploading" {
		return fmt.Errorf("upload session is in terminal state: %s", current.Status)
	}
	return errChunkedUploadAlreadyFinalizing
}

func (s *Server) finalizeChunkedUploadSession(noteID int64, uploadID string) (map[string]interface{}, *NoteFile, error) {
	if s.mediaService == nil {
		return nil, nil, fmt.Errorf("media not configured")
	}

	row, err := s.loadUploadSession(uploadID, noteID)
	if err != nil {
		return nil, nil, errChunkedUploadNotFound
	}
	if t := parseTime(row.ExpiresAt); t.IsZero() || time.Now().UTC().After(t) {
		return nil, nil, errChunkedUploadExpired
	}
	if err := s.claimChunkedUploadFinalization(noteID, uploadID, row); err != nil {
		return nil, nil, err
	}

	var chunksDone []int
	_ = json.Unmarshal([]byte(row.ChunksDone), &chunksDone)
	if len(chunksDone) != row.TotalChunks {
		s.updateUploadStatus(uploadID, "failed")
		return nil, nil, fmt.Errorf("not all chunks received: %d/%d", len(chunksDone), row.TotalChunks)
	}

	dir := chunksDir(uploadID)
	assembledPath := filepath.Join(dir, "assembled")
	out, err := os.Create(assembledPath)
	if err != nil {
		s.updateUploadStatus(uploadID, "failed")
		return nil, nil, fmt.Errorf("create assembled file: %w", err)
	}
	hasher := sha256.New()
	multiWriter := io.MultiWriter(out, hasher)

	for i := 0; i < row.TotalChunks; i++ {
		chunkPath := filepath.Join(dir, fmt.Sprintf("%d.chunk", i))
		chunkData, err := os.ReadFile(chunkPath)
		if err != nil {
			_ = out.Close()
			s.updateUploadStatus(uploadID, "failed")
			return nil, nil, fmt.Errorf("missing chunk %d", i)
		}
		if _, err := multiWriter.Write(chunkData); err != nil {
			_ = out.Close()
			s.updateUploadStatus(uploadID, "failed")
			return nil, nil, fmt.Errorf("assemble chunk %d: %w", i, err)
		}
	}
	if err := out.Close(); err != nil {
		s.updateUploadStatus(uploadID, "failed")
		return nil, nil, fmt.Errorf("close assembled file: %w", err)
	}

	s.updateUploadStatus(uploadID, "verifying")
	if row.FileSHA256 != nil && *row.FileSHA256 != "" {
		actual := hex.EncodeToString(hasher.Sum(nil))
		if !strings.EqualFold(actual, *row.FileSHA256) {
			s.updateUploadStatus(uploadID, "failed")
			return nil, nil, fmt.Errorf("file sha256 mismatch: got %s, expected %s", actual, *row.FileSHA256)
		}
	}

	s.updateUploadStatus(uploadID, "processing")
	f, err := os.Open(assembledPath)
	if err != nil {
		s.updateUploadStatus(uploadID, "failed")
		return nil, nil, fmt.Errorf("open assembled file: %w", err)
	}
	defer func() { _ = f.Close() }()

	bgCtx := context.Background()
	var rec media.FileRecord
	var results []media.ReplicaResult
	if row.Inline {
		rec, results, err = s.mediaService.CreatePendingInline(bgCtx, noteID, row.Filename, row.MimeType, f)
	} else {
		rec, results, err = s.mediaService.CreateAttachment(bgCtx, noteID, row.Filename, row.MimeType, f)
	}
	if err != nil {
		s.updateUploadStatus(uploadID, "failed")
		return nil, nil, err
	}

	s.enqueueOCR(rec.ID)
	s.enqueueSTT(rec.ID)

	url := fmt.Sprintf("/file/%d/%d", noteID, rec.ID)
	nf := &NoteFile{
		ID:        rec.ID,
		Filename:  rec.Filename,
		MimeType:  rec.MimeType,
		SizeBytes: rec.SizeBytes,
		URL:       url,
		IsImage:   media.IsImage(rec.MimeType),
		IsAudio:   media.IsAudio(rec.MimeType),
		IsVideo:   media.IsVideo(rec.MimeType),
	}

	resp := map[string]interface{}{
		"file":    nf,
		"results": results,
	}
	markdown := ""
	if row.Inline {
		if media.AllowsInline(rec.MimeType) && (media.IsImage(rec.MimeType) || media.IsVideo(rec.MimeType) || media.IsAudio(rec.MimeType)) {
			markdown = fmt.Sprintf("![%s](%s)", rec.Filename, url)
		} else {
			markdown = fmt.Sprintf("[%s](%s)", rec.Filename, url)
		}
		resp["markdown"] = markdown
	}

	respBytes, _ := json.Marshal(resp)
	if _, err := s.db.Exec(`UPDATE upload_sessions SET status = 'done', finish_result = ? WHERE upload_id = ?`, string(respBytes), uploadID); err != nil {
		log.Printf("chunked upload: persist finish result for %s: %v", uploadID, err)
	}

	if row.Inline {
		if _, changed, err := s.persistResolvedUploadPlaceholders(noteID); err != nil {
			log.Printf("chunked upload: persist resolved placeholders for note %d: %v", noteID, err)
		} else if changed {
			placeholderToken := ""
			if row.PlaceholderToken != nil {
				placeholderToken = *row.PlaceholderToken
			}
			s.notifyInlineUploadResolved(noteID, placeholderToken, markdown, nf)
		}
	} else {
		s.notifyNotesChanged("attachment_uploaded", noteID)
	}

	_ = os.RemoveAll(dir)
	return resp, nf, nil
}

func (s *Server) maybeAutoFinishChunkedUpload(noteID int64, uploadID string, chunksDone, totalChunks int) {
	if chunksDone != totalChunks {
		return
	}
	go func() {
		if _, _, err := s.finalizeChunkedUploadSession(noteID, uploadID); err != nil &&
			!stderrors.Is(err, errChunkedUploadAlreadyFinalizing) &&
			!stderrors.Is(err, errChunkedUploadAlreadyCompleted) {
			log.Printf("chunked upload: auto-finish %s for note %d: %v", uploadID, noteID, err)
		}
	}()
}

// Tunables for awaitChunkedUploadFinish — tests shrink them.
var (
	chunkedFinishAwaitPoll    = 100 * time.Millisecond
	chunkedFinishAwaitTimeout = 60 * time.Second
)

// awaitChunkedUploadFinish serves the loser of a finalize race: when a
// request hits the finish endpoint while the auto-finish goroutine (or
// another request) is already finalizing the session, the winner
// persists its response blob on the session row. The loser polls for
// that outcome and returns the identical response instead of a 409 —
// finish becomes idempotent. Returns (nil, nil) when the outcome did
// not arrive in time (fall back to the 409) and an error when the
// winner's finalize failed.
func (s *Server) awaitChunkedUploadFinish(noteID int64, uploadID string) (map[string]interface{}, error) {
	deadline := time.Now().Add(chunkedFinishAwaitTimeout)
	for {
		row, err := s.loadUploadSession(uploadID, noteID)
		if err != nil {
			return nil, errChunkedUploadNotFound
		}
		if row.Status == "done" {
			if row.FinishResult == nil || *row.FinishResult == "" {
				return nil, nil // done without a stored result (legacy row): 409
			}
			var resp map[string]interface{}
			if json.Unmarshal([]byte(*row.FinishResult), &resp) != nil {
				return nil, nil // stored blob unparseable: 409
			}
			return resp, nil
		}
		if row.Status == "failed" {
			// The winner's finalize errored — surface it truthfully.
			return nil, fmt.Errorf("upload finalize failed")
		}
		if time.Now().After(deadline) {
			return nil, nil // still finalizing when the budget ran out
		}
		time.Sleep(chunkedFinishAwaitPoll)
	}
}

// handleChunkedFinish assembles all chunks, verifies the whole-file SHA-256 if
// provided, and finalizes the upload via the existing media service.
// POST /notes/{id}/chunked/{uploadID}/finish
func (s *Server) handleChunkedFinish(w http.ResponseWriter, r *http.Request, noteID int64, uploadID string) {
	if s.mediaService == nil {
		http.Error(w, "media not configured", http.StatusServiceUnavailable)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	resp, _, err := s.finalizeChunkedUploadSession(noteID, uploadID)
	if err != nil {
		switch {
		case stderrors.Is(err, errChunkedUploadNotFound):
			http.Error(w, errChunkedUploadNotFound.Error(), http.StatusNotFound)
		case stderrors.Is(err, errChunkedUploadExpired):
			http.Error(w, errChunkedUploadExpired.Error(), http.StatusGone)
		case stderrors.Is(err, errChunkedUploadAlreadyFinalizing), stderrors.Is(err, errChunkedUploadAlreadyCompleted):
			// Lost the finalize race to the auto-finish goroutine (or a
			// concurrent request): the winner persists its response on
			// the session — wait for it and return the identical 201
			// instead of bouncing the client off a 409.
			awaited, awaitErr := s.awaitChunkedUploadFinish(noteID, uploadID)
			if awaitErr == nil && awaited != nil {
				s.setLongWriteDeadline(w)
				writeJSON(w, http.StatusCreated, awaited)
				return
			}
			if awaitErr != nil {
				http.Error(w, awaitErr.Error(), http.StatusConflict)
				return
			}
			http.Error(w, err.Error(), http.StatusConflict)
		case strings.HasPrefix(err.Error(), "not all chunks received:") || strings.HasPrefix(err.Error(), "missing chunk "):
			http.Error(w, err.Error(), http.StatusConflict)
		case strings.HasPrefix(err.Error(), "file sha256 mismatch:"):
			http.Error(w, err.Error(), http.StatusBadRequest)
		default:
			writeErr(w, err)
		}
		return
	}

	s.setLongWriteDeadline(w)
	writeJSON(w, http.StatusCreated, resp)
}

// handleChunkedCancel cancels an upload session and cleans up its chunks.
// POST /notes/{id}/chunked/{uploadID}/cancel
func (s *Server) handleChunkedCancel(w http.ResponseWriter, r *http.Request, noteID int64, uploadID string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	_, err := s.loadUploadSession(uploadID, noteID)
	if err != nil {
		http.Error(w, "upload session not found", http.StatusNotFound)
		return
	}

	s.cleanupUploadSession(uploadID)
	writeJSON(w, http.StatusOK, map[string]string{"status": "cancelled"})
}

// handleChunkedPending returns all unfinished (non-terminal) upload sessions for
// a note so the frontend can resume uploads after tab close or browser crash.
// GET /notes/{id}/chunked/pending
func (s *Server) handleChunkedPending(w http.ResponseWriter, r *http.Request, noteID int64) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	rows, err := s.db.Query(
		`SELECT upload_id, note_id, filename, mime_type, total_size, chunk_size, total_chunks, file_sha256, inline, chunks_done, status, finish_result, placeholder_token, created_at, expires_at
		 FROM upload_sessions
		 WHERE note_id = ? AND expires_at > ?
		   AND status NOT IN ('done', 'failed', 'finished')
		 ORDER BY created_at ASC`,
		noteID, now,
	)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer func() { _ = rows.Close() }()

	type pendingSession struct {
		UploadID    string `json:"upload_id"`
		Filename    string `json:"filename"`
		MimeType    string `json:"mime_type"`
		TotalSize   int64  `json:"total_size"`
		ChunkSize   int64  `json:"chunk_size"`
		TotalChunks int    `json:"total_chunks"`
		FileSHA256  string `json:"file_sha256,omitempty"`
		Inline      bool   `json:"inline"`
		ChunksDone  []int  `json:"chunks_done"`
		Status      string `json:"status"`
	}

	var pending []pendingSession
	for rows.Next() {
		var r uploadSessionRow
		var inlineVal int
		var fileSHA256 sql.NullString
		var finishResult sql.NullString
		var placeholderToken sql.NullString
		if err := rows.Scan(&r.UploadID, &r.NoteID, &r.Filename, &r.MimeType,
			&r.TotalSize, &r.ChunkSize, &r.TotalChunks, &fileSHA256, &inlineVal,
			&r.ChunksDone, &r.Status, &finishResult, &placeholderToken, &r.CreatedAt, &r.ExpiresAt); err != nil {
			writeErr(w, fmt.Errorf("scan pending upload session: %w", err))
			return
		}
		var chunksDone []int
		_ = json.Unmarshal([]byte(r.ChunksDone), &chunksDone)
		ps := pendingSession{
			UploadID:    r.UploadID,
			Filename:    r.Filename,
			MimeType:    r.MimeType,
			TotalSize:   r.TotalSize,
			ChunkSize:   r.ChunkSize,
			TotalChunks: r.TotalChunks,
			Inline:      inlineVal != 0,
			ChunksDone:  chunksDone,
			Status:      r.Status,
		}
		if fileSHA256.Valid {
			ps.FileSHA256 = fileSHA256.String
		}
		pending = append(pending, ps)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, err)
		return
	}
	if pending == nil {
		pending = []pendingSession{}
	}
	writeJSON(w, http.StatusOK, pending)
}

// --- Helpers ---

// loadUploadSession fetches a session row, verifying it belongs to the given note.
func (s *Server) loadUploadSession(uploadID string, noteID int64) (*uploadSessionRow, error) {
	return scanUploadSession(s.db.QueryRow(
		`SELECT upload_id, note_id, filename, mime_type, total_size, chunk_size, total_chunks, file_sha256, inline, chunks_done, status, finish_result, placeholder_token, created_at, expires_at
		 FROM upload_sessions WHERE upload_id = ? AND note_id = ?`,
		uploadID, noteID,
	))
}

// loadUploadSessionByHash finds a non-expired, non-terminal session for a note
// matching the given file_sha256. Returns nil if none found.
func (s *Server) loadUploadSessionByHash(noteID int64, fileSHA256 string) *uploadSessionRow {
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	row, err := scanUploadSession(s.db.QueryRow(
		`SELECT upload_id, note_id, filename, mime_type, total_size, chunk_size, total_chunks, file_sha256, inline, chunks_done, status, finish_result, placeholder_token, created_at, expires_at
		 FROM upload_sessions
		 WHERE note_id = ? AND file_sha256 = ? AND expires_at > ?
		   AND status NOT IN ('done', 'failed', 'finished')
		 ORDER BY created_at DESC LIMIT 1`,
		noteID, fileSHA256, now,
	))
	if err != nil {
		return nil
	}
	return row
}

func (s *Server) loadUploadSessionByPlaceholder(noteID int64, placeholderToken string) *uploadSessionRow {
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	row, err := scanUploadSession(s.db.QueryRow(
		`SELECT upload_id, note_id, filename, mime_type, total_size, chunk_size, total_chunks, file_sha256, inline, chunks_done, status, finish_result, placeholder_token, created_at, expires_at
		 FROM upload_sessions
		 WHERE note_id = ? AND placeholder_token = ? AND expires_at > ?
		   AND status NOT IN ('failed', 'finished')
		 ORDER BY created_at DESC LIMIT 1`,
		noteID, placeholderToken, now,
	))
	if err != nil {
		return nil
	}
	return row
}

// scanUploadSession scans a DB row into an uploadSessionRow.
// scanUploadSession scans an uploadSessionRow from a *sql.Row.
func scanUploadSession(row *sql.Row) (*uploadSessionRow, error) {
	r := &uploadSessionRow{}
	var inlineVal int
	var fileSHA256 sql.NullString
	var finishResult sql.NullString
	var placeholderToken sql.NullString
	err := row.Scan(&r.UploadID, &r.NoteID, &r.Filename, &r.MimeType, &r.TotalSize,
		&r.ChunkSize, &r.TotalChunks, &fileSHA256, &inlineVal,
		&r.ChunksDone, &r.Status, &finishResult, &placeholderToken, &r.CreatedAt, &r.ExpiresAt,
	)
	if err != nil {
		return nil, err
	}
	if fileSHA256.Valid {
		r.FileSHA256 = &fileSHA256.String
	}
	if finishResult.Valid {
		r.FinishResult = &finishResult.String
	}
	if placeholderToken.Valid {
		r.PlaceholderToken = &placeholderToken.String
	}
	r.Inline = inlineVal != 0
	return r, nil
}

// addChunkDone appends a chunk index to the session's chunks_done JSON array.
// It de-duplicates (idempotent for re-uploaded chunks).
// The read-modify-write is serialized by chunkDoneMu so concurrent chunk PUTs
// cannot drop each other's entries.
func (s *Server) addChunkDone(uploadID string, chunkIndex int, totalChunks int) ([]int, error) {
	s.chunkDoneMu.Lock()
	defer s.chunkDoneMu.Unlock()

	var current string
	err := s.db.QueryRow(`SELECT chunks_done FROM upload_sessions WHERE upload_id = ?`, uploadID).Scan(&current)
	if err != nil {
		return nil, err
	}

	var done []int
	if err := json.Unmarshal([]byte(current), &done); err != nil {
		done = []int{}
	}

	// Deduplicate.
	found := false
	for _, idx := range done {
		if idx == chunkIndex {
			found = true
			break
		}
	}
	if !found {
		done = append(done, chunkIndex)
	}

	newJSON, err := json.Marshal(done)
	if err != nil {
		return nil, err
	}

	_, err = s.db.Exec(`UPDATE upload_sessions SET chunks_done = ? WHERE upload_id = ?`, string(newJSON), uploadID)
	return done, err
}

// updateUploadStatus updates the status column of an upload session.
func (s *Server) updateUploadStatus(uploadID, status string) {
	if _, err := s.db.Exec(`UPDATE upload_sessions SET status = ? WHERE upload_id = ?`, status, uploadID); err != nil {
		log.Printf("updateUploadStatus(%q, %q): %v", uploadID, status, err)
	}
}

// cleanupUploadSession removes the upload session row and all its chunk files.
func (s *Server) cleanupUploadSession(uploadID string) {
	dir := chunksDir(uploadID)
	_ = os.RemoveAll(dir)
	_, _ = s.db.Exec(`DELETE FROM upload_sessions WHERE upload_id = ?`, uploadID)
}

// parseTime parses an SQLite datetime string in the format used by the app.
// The app always stores timestamps as UTC with 3-digit millisecond precision
// using Go's time.RFC3339Nano-like format "2006-01-02T15:04:05.000Z".
// If parsing fails, it logs the error and returns the zero time — callers should
// check for zero time and treat as expired.
func parseTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse("2006-01-02T15:04:05.000Z", s)
	if err != nil {
		// Try without fractional seconds as a fallback (e.g. from SQLite defaults).
		t, err = time.Parse("2006-01-02T15:04:05Z", s)
		if err != nil {
			log.Printf("chunked upload: parse time %q: %v", s, err)
			return time.Time{}
		}
	}
	return t
}

// sha256Hex returns the lowercase hex SHA-256 of data.
func sha256Hex(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

// CleanupExpiredUploadSessions removes expired upload sessions and their chunks.
// Call this at startup or periodically.
func (s *Server) CleanupExpiredUploadSessions() {
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	rows, err := s.db.Query(`SELECT upload_id FROM upload_sessions WHERE expires_at < ?`, now)
	if err != nil {
		log.Printf("chunked upload: cleanup query: %v", err)
		return
	}
	defer func() { _ = rows.Close() }()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			log.Printf("chunked upload: cleanup scan: %v", err)
			continue
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		log.Printf("chunked upload: cleanup iterate: %v", err)
	}
	_ = rows.Close()

	for _, id := range ids {
		s.cleanupUploadSession(id)
	}
	if len(ids) > 0 {
		log.Printf("chunked upload: cleaned up %d expired session(s)", len(ids))
	}
}
