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
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/i5heu/MentisEterna/internal/media"
)

// Chunked upload temporary directory under os.TempDir().
const chunkTempDirName = "mentis-chunked"
const uploadSessionTTL = 12 * time.Hour
const uploadLockStripes = 64
const maxChunkedUploadChunks = 10000

// maxChunkedUploadChunkSize caps a single declared chunk independently of
// max_upload_bytes (see validateChunkedUploadDeclaration).
const maxChunkedUploadChunkSize = 64 << 20

// maxActiveChunkedUploadSessionsPerNote caps concurrently open upload
// sessions per note (each can pin up to max_upload_bytes in temp storage).
const maxActiveChunkedUploadSessionsPerNote = 32

// maxActiveChunkedUploadSessionsGlobal caps concurrently open upload sessions
// across ALL notes (audit finding L20 residual: the per-note cap alone lets a
// client fan sessions out over many notes and pin unbounded temp storage).
const maxActiveChunkedUploadSessionsGlobal = 128

// chunkedStartGlobalMu serializes every chunked-upload start in the process
// so the global active-session count in handleChunkedStart is atomic across
// notes — the per-note start lock alone cannot see other notes' starts. It is
// a dedicated mutex (not an uploadLock stripe): a stripe shared with
// chunkedStartLock could collide on the same RWMutex and self-deadlock.
// Lock order is always global first, then the per-note lock, and no other
// path takes chunkedStartGlobalMu, so no lock cycle is possible.
var chunkedStartGlobalMu sync.Mutex

const uploadStatusFinishFailed = "finish_failed"
const uploadStatusCancelled = "cancelled"

// A post-file resolution failure keeps its small session row until the client
// retries, cancels, or deletes the note. Once finish_result durably contains
// the file ID, chunk directories are removed immediately and by the janitor.
// Pre-file retries instead use uploadSessionTTL because their chunks are needed.
const retryableUploadExpiry = "9999-12-31T23:59:59.000Z"

var uploadHeartbeatInterval = 5 * time.Minute

var (
	errInvalidChunkedUploadDeclaration = stderrors.New("invalid chunked upload declaration")
	errChunkedUploadTooLarge           = stderrors.New("chunked upload exceeds configured limit")
	errChunkedPlaceholderResolution    = stderrors.New("upload placeholder resolution failed; retry finish")
	errChunkedUploadFinishRetryable    = stderrors.New("upload finish incomplete; retry")
	errChunkedUploadIncomplete         = stderrors.New("upload is missing chunks; upload them and retry finish")
	errChunkedAssembledSizeMismatch    = stderrors.New("assembled upload size mismatch")
)

func validateChunkedUploadDeclaration(totalSize, chunkSize, totalChunks, maxBytes int64) error {
	if totalSize <= 0 || chunkSize <= 0 || totalChunks <= 0 {
		return fmt.Errorf("%w: total_size, chunk_size, and total_chunks must be positive", errInvalidChunkedUploadDeclaration)
	}
	if totalSize > maxBytes || chunkSize > maxBytes {
		return fmt.Errorf("%w: total_size and chunk_size must not exceed %d bytes", errChunkedUploadTooLarge, maxBytes)
	}
	// Absolute per-chunk cap independent of max_upload_bytes: each chunk POST
	// buffers row.ChunkSize bytes in RAM, so a deployment with a multi-GB
	// max_upload_bytes would otherwise allow a single multi-GB allocation per
	// request. The frontend uses 1 MiB chunks; 64 MiB is far above any
	// legitimate chunk.
	if chunkSize > maxChunkedUploadChunkSize {
		return fmt.Errorf("%w: chunk_size must not exceed %d bytes", errChunkedUploadTooLarge, maxChunkedUploadChunkSize)
	}
	if totalChunks > maxChunkedUploadChunks {
		return fmt.Errorf("%w: total_chunks exceeds %d", errInvalidChunkedUploadDeclaration, maxChunkedUploadChunks)
	}
	// For positive values, 1+(totalSize-1)/chunkSize is ceil(totalSize/chunkSize)
	// without the overflow possible in totalSize+chunkSize-1.
	expectedChunks := int64(1) + (totalSize-1)/chunkSize
	if totalChunks != expectedChunks {
		return fmt.Errorf("%w: total_chunks=%d, want %d for total_size=%d and chunk_size=%d",
			errInvalidChunkedUploadDeclaration, totalChunks, expectedChunks, totalSize, chunkSize)
	}
	return nil
}

// chunkedUploadLocks lets chunk writes and finalization share an upload while
// excluding cleanup and cancellation. Striping bounds lock memory without
// serializing unrelated uploads except during rare hash collisions.
type chunkedUploadLocks struct {
	stripes [uploadLockStripes]sync.RWMutex
}

func (l *chunkedUploadLocks) forID(uploadID string) *sync.RWMutex {
	hash := uint32(2166136261)
	for i := 0; i < len(uploadID); i++ {
		hash ^= uint32(uploadID[i])
		hash *= 16777619
	}
	return &l.stripes[hash%uploadLockStripes]
}

func (s *Server) uploadLock(uploadID string) *sync.RWMutex {
	return s.uploadLocks.forID(uploadID)
}

func (s *Server) chunkedStartLock(noteID int64) *sync.RWMutex {
	// Idempotency has two keys (placeholder and file hash), so the critical
	// section is per note rather than per upload ID or per individual key.
	// This lock is process-local only; multiple server processes sharing a DB
	// would still require a database uniqueness constraint for idempotency.
	return s.uploadLock(fmt.Sprintf("chunked-start-note-%d", noteID))
}

func nextUploadExpiry() string {
	return time.Now().UTC().Add(uploadSessionTTL).Format("2006-01-02T15:04:05.000Z")
}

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
	FileID           *int64  // durable media identity, linked before replica I/O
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
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	// Verify note exists.
	var exists bool
	if err := s.db.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM notes WHERE id = ?)`, noteID).Scan(&exists); err != nil || !exists {
		http.Error(w, "note not found", http.StatusNotFound)
		return
	}

	var req struct {
		Filename         string `json:"filename"`
		MimeType         string `json:"mime_type"`
		TotalSize        int64  `json:"total_size"`
		ChunkSize        int64  `json:"chunk_size"`
		TotalChunks      int64  `json:"total_chunks"`
		FileSHA256       string `json:"file_sha256,omitempty"`
		Inline           bool   `json:"inline"`
		PlaceholderToken string `json:"placeholder_token,omitempty"`
	}
	// Body cap: this endpoint previously decoded with a raw json.Decoder —
	// the only JSON endpoint without http.MaxBytesReader — so a single
	// authenticated request with a multi-GB string field OOM-killed the
	// process (live-proven at +1.16 GB for a 500 MB body).
	if !s.decodeJSONBody(w, r, &req) {
		return
	}
	// Field-length caps: oversized declarations were persisted and replayed
	// in every pending/status poll.
	if len(req.Filename) > 255 || len(req.MimeType) > 128 || len(req.FileSHA256) > 64 || len(req.PlaceholderToken) > 128 {
		http.Error(w, "filename, mime_type, file_sha256 or placeholder_token too long", http.StatusBadRequest)
		return
	}
	if req.Filename == "" {
		req.Filename = "untitled"
	}
	// Validate both configured byte limits and the chunk geometry before any
	// session state is created. The expected-count formula is overflow-safe.
	maxBytes := s.cfg.MaxUploadBytes
	if req.Inline {
		maxBytes = s.cfg.MaxInlineUploadBytes
	}
	if err := validateChunkedUploadDeclaration(req.TotalSize, req.ChunkSize, req.TotalChunks, maxBytes); err != nil {
		status := http.StatusBadRequest
		if stderrors.Is(err, errChunkedUploadTooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		http.Error(w, err.Error(), status)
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

	// The global mutex is taken before the per-note lock (the only order used
	// anywhere) so the global count-then-insert below is atomic process-wide.
	chunkedStartGlobalMu.Lock()
	defer chunkedStartGlobalMu.Unlock()

	lock := s.chunkedStartLock(noteID)
	lock.Lock()
	defer lock.Unlock()
	if err := r.Context().Err(); err != nil {
		writeErr(w, err)
		return
	}

	// Strong idempotency: if this exact placeholder token already has a live or
	// successfully completed upload session, return it. Cancelled sessions are
	// not resumed; an explicit new start may create a fresh upload instead.
	// This prevents stale IndexedDB resume entries from re-uploading a file
	// after the browser or server restarts.
	if placeholderToken != nil && *placeholderToken != "" {
		existing, err := s.loadUploadSessionByPlaceholderContext(r.Context(), noteID, *placeholderToken)
		if err != nil {
			writeErr(w, err)
			return
		}
		if existing != nil {
			writeJSON(w, http.StatusOK, buildChunkedStartResponse(existing))
			return
		}
	}

	// Fallback idempotency for unfinished sessions matched by file hash.
	if fileSHA256 != nil && *fileSHA256 != "" {
		existing, err := s.loadUploadSessionByHashContext(r.Context(), noteID, *fileSHA256)
		if err != nil {
			writeErr(w, err)
			return
		}
		if existing != nil {
			writeJSON(w, http.StatusOK, buildChunkedStartResponse(existing))
			return
		}
	}

	// Concurrency cap: each open session can pin up to max_upload_bytes in
	// os.TempDir plus a DB row, and the janitor only collects EXPIRED rows —
	// without a cap, hundreds of sessions pin hundreds of GB in minutes.
	// The per-note start lock held above makes the count-then-insert atomic
	// against other starts for the same note.
	var activeSessions int
	if err := s.db.QueryRowContext(r.Context(), `
		SELECT COUNT(*) FROM upload_sessions
		WHERE note_id = ? AND status IN ('', 'uploading', 'finish_failed')
		  AND expires_at > strftime('%Y-%m-%dT%H:%M:%fZ','now')`, noteID).Scan(&activeSessions); err != nil {
		writeErr(w, err)
		return
	}
	if activeSessions >= maxActiveChunkedUploadSessionsPerNote {
		http.Error(w, "too many active upload sessions for this note", http.StatusTooManyRequests)
		return
	}

	// Global cap across all notes: without it a client could pin unbounded
	// temp storage by opening the per-note maximum on many notes at once.
	// chunkedStartGlobalMu (held above) makes this count-then-insert atomic
	// against every other start in the process; multiple server processes
	// sharing one DB would still need a database-level constraint, same as
	// the per-note cap.
	var activeSessionsGlobal int
	if err := s.db.QueryRowContext(r.Context(), `
		SELECT COUNT(*) FROM upload_sessions
		WHERE status IN ('', 'uploading', 'finish_failed')
		  AND expires_at > strftime('%Y-%m-%dT%H:%M:%fZ','now')`).Scan(&activeSessionsGlobal); err != nil {
		writeErr(w, err)
		return
	}
	if activeSessionsGlobal >= maxActiveChunkedUploadSessionsGlobal {
		http.Error(w, "too many active upload sessions", http.StatusTooManyRequests)
		return
	}

	uploadID := uuid.New().String()
	expiresAt := nextUploadExpiry()
	inlineVal := 0
	if req.Inline {
		inlineVal = 1
	}

	_, err := s.db.ExecContext(r.Context(),
		`INSERT INTO upload_sessions (upload_id, note_id, filename, mime_type, total_size, chunk_size, total_chunks, file_sha256, inline, expires_at, placeholder_token)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		uploadID, noteID, req.Filename, req.MimeType, req.TotalSize, req.ChunkSize, req.TotalChunks,
		fileSHA256, inlineVal, expiresAt, placeholderToken,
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
	addChunkedFinishResult(resp, row)
	return resp
}

func chunkedUploadResponseFileID(resp map[string]interface{}) int64 {
	raw, ok := resp["file"]
	if !ok || raw == nil {
		return 0
	}
	if file, ok := raw.(*NoteFile); ok {
		if file == nil {
			return 0
		}
		return file.ID
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return 0
	}
	var identity struct {
		ID int64 `json:"id"`
	}
	if json.Unmarshal(encoded, &identity) != nil {
		return 0
	}
	return identity.ID
}

func chunkedUploadResponseHasFile(resp map[string]interface{}) bool {
	return chunkedUploadResponseFileID(resp) > 0
}

func uploadSessionHasFileResult(row *uploadSessionRow) bool {
	if row == nil || row.FinishResult == nil || *row.FinishResult == "" {
		return false
	}
	var resp map[string]interface{}
	return json.Unmarshal([]byte(*row.FinishResult), &resp) == nil && chunkedUploadResponseHasFile(resp)
}

func uploadSessionFileID(row *uploadSessionRow) int64 {
	if row == nil {
		return 0
	}
	if row.FileID != nil && *row.FileID > 0 {
		return *row.FileID
	}
	if row.FinishResult == nil || *row.FinishResult == "" {
		return 0
	}
	var resp map[string]interface{}
	if json.Unmarshal([]byte(*row.FinishResult), &resp) != nil {
		return 0
	}
	return chunkedUploadResponseFileID(resp)
}

func uploadSessionHasFileIdentity(row *uploadSessionRow) bool {
	return uploadSessionFileID(row) > 0
}

func addChunkedFinishResult(resp map[string]interface{}, row *uploadSessionRow) {
	if row == nil || row.Status == uploadStatusCancelled || row.FinishResult == nil || *row.FinishResult == "" {
		// Cancelled sessions retain their old result only for audit/reference;
		// clients must never consume it as a live file or retry instruction.
		return
	}
	var result json.RawMessage
	if json.Unmarshal([]byte(*row.FinishResult), &result) != nil {
		return
	}
	resp["result"] = result
	var fields map[string]interface{}
	if json.Unmarshal([]byte(*row.FinishResult), &fields) == nil {
		if message, ok := fields["error"]; ok {
			resp["error"] = message
		}
		if retryable, ok := fields["retryable"]; ok {
			resp["retryable"] = retryable
		}
	}
}

func writeChunkedUploadMutationError(w http.ResponseWriter, err error) {
	if stderrors.Is(err, errChunkedUploadCancelled) {
		http.Error(w, errChunkedUploadCancelled.Error(), http.StatusConflict)
		return
	}
	writeErr(w, err)
}

// handleChunkedChunk uploads a single chunk.
// POST /notes/{id}/chunked/{uploadID}/chunk
func (s *Server) handleChunkedChunk(w http.ResponseWriter, r *http.Request, noteID int64, uploadID string) {
	if s.mediaService == nil {
		http.Error(w, "media not configured", http.StatusServiceUnavailable)
		return
	}
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	lock := s.uploadLock(uploadID)
	// The WRITE lock (not RLock) serializes chunk POSTs of one session for
	// the whole handler: two concurrent same-index POSTs must not interleave
	// into a torn chunk file (audit finding L20). Readers that only inspect
	// state stay lock-free; finalize/cleanup/cancel take the same lock and
	// therefore wait for an in-flight chunk write to finish. The auto-finish
	// kicked off below runs in its own goroutine, so holding the lock here
	// cannot deadlock it.
	lock.Lock()
	defer lock.Unlock()

	row, err := s.loadUploadSession(uploadID, noteID)
	if err != nil {
		http.Error(w, "upload session not found", http.StatusNotFound)
		return
	}

	if t := parseTime(row.ExpiresAt); t.IsZero() || time.Now().UTC().After(t) {
		http.Error(w, "upload session expired", http.StatusGone)
		return
	}
	if row.Status == uploadStatusCancelled {
		http.Error(w, errChunkedUploadCancelled.Error(), http.StatusConflict)
		return
	}
	if row.Status == uploadStatusFinishFailed && uploadSessionHasFileResult(row) {
		// The assembled file identity is durable and its chunks are no longer
		// needed. Retry status/finish instead of recreating temporary data.
		http.Error(w, errChunkedUploadFinishRetryable.Error(), http.StatusServiceUnavailable)
		return
	}
	// Terminal-state guard: chunk POSTs are only accepted while the session
	// is still collecting chunks ("" / uploading, plus the legacy
	// finish_failed retry without a durable file identity handled above).
	// Previously done/failed/processing/assembling/verifying sessions accepted
	// chunks — recreating deleted chunk directories and renewing expires_at,
	// which pinned disk forever (live-proven).
	if row.Status != "" && row.Status != "uploading" && row.Status != uploadStatusFinishFailed {
		http.Error(w, "upload session is not accepting chunks (status: "+row.Status+")", http.StatusConflict)
		return
	}

	// Install the body limit BEFORE any form parsing: r.FormValue triggers
	// ParseMultipartForm, which reads the ENTIRE body (RAM + temp-disk spill)
	// — a limit installed afterwards governs nothing (live-proven: a 200 MB
	// multipart body was fully read before the 413 answer).
	s.setLongWriteDeadline(w)
	limitUploadBody(w, r, row.ChunkSize+1<<20) // allow ~1MB overhead for multipart framing

	// Parse chunk index from the query string or form value (the form parse
	// is now bounded by the limit installed above), so we can short-circuit
	// early for chunks that are already done.
	indexStr := r.URL.Query().Get("index")
	if indexStr == "" {
		indexStr = r.FormValue("index")
	}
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
			chunkPath := filepath.Join(chunksDir(uploadID), fmt.Sprintf("%d.chunk", chunkIndex))
			if _, err := os.Stat(chunkPath); err != nil {
				if !os.IsNotExist(err) {
					writeErr(w, fmt.Errorf("stat completed chunk %d: %w", chunkIndex, err))
					return
				}
				// The DB entry survived but its data did not. Accept the
				// re-upload instead of acknowledging a missing chunk forever.
				continue
			}
			if err := s.touchUploadSession(uploadID); err != nil {
				writeChunkedUploadMutationError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"index":    chunkIndex,
				"received": true,
				"_meta":    map[string]interface{}{"chunks_done": len(chunksDone), "total_chunks": row.TotalChunks},
			})
			return
		}
	}

	// Read multipart form (the body limit was installed above, before any
	// form parsing).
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

	// Save chunk to disk. The chunk is written to a temp file in the same
	// directory and atomically renamed into place, so readers (finalize
	// assembly, status polls, a concurrent same-index re-upload) only ever
	// see the previous complete file or the new complete file — never a
	// partially written chunk (audit finding L20).
	dir := chunksDir(uploadID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		writeErr(w, fmt.Errorf("create chunk dir: %w", err))
		return
	}
	chunkPath := filepath.Join(dir, fmt.Sprintf("%d.chunk", chunkIndex))
	tmp, err := os.CreateTemp(dir, fmt.Sprintf("%d.chunk.tmp-*", chunkIndex))
	if err != nil {
		writeErr(w, fmt.Errorf("create chunk temp: %w", err))
		return
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if _, err := tmp.Write(chunkBytes); err != nil {
		_ = tmp.Close()
		writeErr(w, fmt.Errorf("write chunk: %w", err))
		return
	}
	if err := tmp.Close(); err != nil {
		writeErr(w, fmt.Errorf("close chunk temp: %w", err))
		return
	}
	if err := os.Rename(tmpPath, chunkPath); err != nil {
		writeErr(w, fmt.Errorf("rename chunk into place: %w", err))
		return
	}

	// Update chunks_done in DB.
	done, err := s.addChunkDone(uploadID, chunkIndex, row.TotalChunks)
	if err != nil {
		writeChunkedUploadMutationError(w, err)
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
	if !requireMethod(w, r, http.MethodGet) {
		return
	}

	row, err := s.loadUploadSession(uploadID, noteID)
	if err != nil {
		// Session may have been cleaned up concurrently (finish handler runs
		// cleanup after writing the response). Return 200 with a terminal
		// status so the frontend poller doesn't log 404 errors.
		writeJSON(w, http.StatusOK, map[string]interface{}{"status": "not_found"})
		return
	}

	if row.Status == uploadStatusCancelled {
		writeJSON(w, http.StatusOK, buildChunkedStatusResponse(row))
		return
	}

	// Polling is also a retry path. This is required when the bare
	// auto-finish goroutine failed after creating the file and the browser
	// resumed with all chunks already present (so it never calls /finish).
	if uploadSessionHasFileIdentity(row) &&
		(row.Status == "uploading" || row.Status == uploadStatusFinishFailed || (row.Status == "done" && row.Inline)) {
		_, _, retryErr := s.retryFinishedChunkedUpload(r.Context(), noteID, uploadID)
		if latest, loadErr := s.loadUploadSession(uploadID, noteID); loadErr == nil {
			row = latest
		}
		if row.Status == uploadStatusCancelled {
			// Deletion may have won while an earlier retry was in flight. Its
			// late error must not turn the terminal response back into a 503.
			writeJSON(w, http.StatusOK, buildChunkedStatusResponse(row))
			return
		}
		if retryErr != nil && !stderrors.Is(retryErr, errChunkedUploadAlreadyCompleted) &&
			!stderrors.Is(retryErr, errChunkedUploadAlreadyFinalizing) {
			if stderrors.Is(retryErr, errChunkedUploadFinishRetryable) {
				resp := buildChunkedStatusResponse(row)
				resp["error"] = errChunkedUploadFinishRetryable.Error()
				resp["retryable"] = true
				writeJSON(w, http.StatusServiceUnavailable, resp)
				return
			}
			writeErr(w, retryErr)
			return
		}
	}
	writeJSON(w, http.StatusOK, buildChunkedStatusResponse(row))
}

func buildChunkedStatusResponse(row *uploadSessionRow) map[string]interface{} {
	var chunksDone []int
	if err := json.Unmarshal([]byte(row.ChunksDone), &chunksDone); err != nil {
		chunksDone = []int{}
	}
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
	addChunkedFinishResult(resp, row)
	return resp
}

var (
	errChunkedUploadNotFound          = stderrors.New("upload session not found")
	errChunkedUploadExpired           = stderrors.New("upload session expired")
	errChunkedUploadAlreadyFinalizing = stderrors.New("upload already being finalized")
	errChunkedUploadAlreadyCompleted  = stderrors.New("upload already completed")
	errChunkedUploadCancelled         = stderrors.New("upload session is in terminal state: cancelled")
)

func chunkedUploadClaimable(row *uploadSessionRow) bool {
	if row == nil || uploadSessionHasFileIdentity(row) {
		return false
	}
	return row.Status == "" || row.Status == "uploading" || row.Status == uploadStatusFinishFailed
}

func (s *Server) claimChunkedUploadFinalization(noteID int64, uploadID string, row *uploadSessionRow) error {
	if row == nil {
		return errChunkedUploadNotFound
	}
	if row.Status == uploadStatusCancelled {
		return errChunkedUploadCancelled
	}
	if row.Status == "processing" || row.Status == "assembling" || row.Status == "verifying" {
		return errChunkedUploadAlreadyFinalizing
	}
	if row.Status == "done" {
		return errChunkedUploadAlreadyCompleted
	}
	if uploadSessionHasFileIdentity(row) {
		return errChunkedUploadFinishRetryable
	}
	if !chunkedUploadClaimable(row) {
		return fmt.Errorf("upload session is in terminal state: %s", row.Status)
	}

	// Compare-and-swap the exact state read above. Legacy pre-file
	// finish_failed rows are reclaimable; post-file rows never reassemble.
	res, err := s.db.Exec(
		`UPDATE upload_sessions
		 SET status = 'assembling', expires_at = ?
		 WHERE upload_id = ? AND note_id = ? AND status = ? AND file_id IS NULL
		   AND (NOT json_valid(finish_result) OR json_extract(finish_result, '$.file.id') IS NULL)`,
		nextUploadExpiry(), uploadID, noteID, row.Status,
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
	if current.Status == uploadStatusCancelled {
		return errChunkedUploadCancelled
	}
	if current.Status == "processing" || current.Status == "assembling" || current.Status == "verifying" {
		return errChunkedUploadAlreadyFinalizing
	}
	if current.Status == "done" {
		return errChunkedUploadAlreadyCompleted
	}
	if uploadSessionHasFileIdentity(current) {
		return errChunkedUploadFinishRetryable
	}
	if !chunkedUploadClaimable(current) {
		return fmt.Errorf("upload session is in terminal state: %s", current.Status)
	}
	return errChunkedUploadAlreadyFinalizing
}

// retryChunkedUploadBeforeFile returns a pre-file failure to the bounded,
// resumable uploading state. It is never used after a file identity exists:
// post-file failures must retain finish_result instead of assembling again.
func (s *Server) retryChunkedUploadBeforeFile(ctx context.Context, uploadID string, cause error) error {
	return s.restoreChunkedUploadBeforeFile(ctx, uploadID, cause, false)
}

// restoreChunkedUploadBeforeFile also clears legacy non-file retry results.
// When progress metadata is corrupt, resetChunks requires clients to re-upload
// rather than trusting chunk files whose completeness cannot be established.
// The SQL predicate independently proves that no durable file ID would be lost.
func (s *Server) restoreChunkedUploadBeforeFile(ctx context.Context, uploadID string, cause error, resetChunks bool) error {
	// The request may have caused the failure by being canceled. Bookkeeping
	// still needs to finish so that cancellation does not strand 'assembling'.
	bookCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	query := `
		UPDATE upload_sessions
		SET status = 'uploading', finish_result = NULL, expires_at = ?
		WHERE upload_id = ?
		  AND file_id IS NULL
		  AND status IN ('assembling', 'verifying', 'processing')
		  AND CASE WHEN json_valid(finish_result)
		           THEN json_extract(finish_result, '$.file.id') IS NULL
		           ELSE 1 END`
	if resetChunks {
		query = `
			UPDATE upload_sessions
			SET status = 'uploading', chunks_done = '[]', finish_result = NULL, expires_at = ?
			WHERE upload_id = ?
			  AND status IN ('assembling', 'verifying', 'processing')
			  AND CASE WHEN json_valid(finish_result)
			           THEN json_extract(finish_result, '$.file.id') IS NULL
			           ELSE 1 END`
	}
	result, err := s.db.ExecContext(bookCtx, query, nextUploadExpiry(), uploadID)
	if err != nil {
		return stderrors.Join(cause, fmt.Errorf("restore retryable upload session %s: %w", uploadID, err))
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return stderrors.Join(cause, fmt.Errorf("restore retryable upload session %s: %w", uploadID, err))
	}
	if affected == 0 {
		return stderrors.Join(cause, fmt.Errorf("restore retryable upload session %s: %w", uploadID, s.chunkedUploadWriteBlockedError(uploadID)))
	}
	return cause
}

// chunkedUploadProgressValid rejects metadata that cannot safely describe a
// set of chunk files. Valid but incomplete progress is preserved for resume.
func chunkedUploadProgressValid(chunks []int, totalChunks int) bool {
	if totalChunks <= 0 || len(chunks) > totalChunks {
		return false
	}
	seen := make(map[int]struct{}, len(chunks))
	for _, index := range chunks {
		if index < 0 || index >= totalChunks {
			return false
		}
		if _, duplicate := seen[index]; duplicate {
			return false
		}
		seen[index] = struct{}{}
	}
	return true
}

func (s *Server) finalizeChunkedUploadSession(noteID int64, uploadID string) (map[string]interface{}, *NoteFile, error) {
	return s.finalizeChunkedUploadSessionContext(context.Background(), noteID, uploadID)
}

func (s *Server) finalizeChunkedUploadSessionContext(ctx context.Context, noteID int64, uploadID string) (map[string]interface{}, *NoteFile, error) {
	if s.mediaService == nil {
		return nil, nil, fmt.Errorf("media not configured")
	}

	// A post-create failure is retried from finish_result, never by assembling
	// and creating a second file. Deliberate deletion is terminal and wins over
	// every retry, including one that loaded the old state before the delete.
	if existing, err := s.loadUploadSession(uploadID, noteID); err == nil {
		if existing.Status == uploadStatusCancelled {
			return nil, nil, errChunkedUploadCancelled
		}
		if uploadSessionHasFileIdentity(existing) &&
			(existing.Status == "uploading" || existing.Status == uploadStatusFinishFailed || existing.Status == "done") {
			// A durable file identity always resumes that file. In particular,
			// a linked row whose finish_result was lost on restart must never
			// fall through to assembly and create a duplicate.
			return s.retryFinishedChunkedUpload(ctx, noteID, uploadID)
		}
	}

	var row *uploadSessionRow
	err := func() error {
		lock := s.uploadLock(uploadID)
		lock.RLock()
		defer lock.RUnlock()

		var err error
		row, err = s.loadUploadSession(uploadID, noteID)
		if err != nil {
			return errChunkedUploadNotFound
		}
		if t := parseTime(row.ExpiresAt); t.IsZero() || time.Now().UTC().After(t) {
			return errChunkedUploadExpired
		}
		return s.claimChunkedUploadFinalization(noteID, uploadID, row)
	}()
	if err != nil {
		return nil, nil, err
	}
	stopHeartbeat := s.startUploadHeartbeat(uploadID)
	defer stopHeartbeat()

	// Nonpositive geometry cannot be repaired by resetting progress metadata;
	// require a new client session instead of pretending the upload is resumable.
	if row.TotalSize <= 0 || row.ChunkSize <= 0 || row.TotalChunks <= 0 {
		s.updateUploadStatus(uploadID, "failed")
		return nil, nil, fmt.Errorf("invalid upload session geometry: total_size=%d chunk_size=%d total_chunks=%d", row.TotalSize, row.ChunkSize, row.TotalChunks)
	}
	var chunksDone []int
	if err := json.Unmarshal([]byte(row.ChunksDone), &chunksDone); err != nil {
		cause := fmt.Errorf("%w: invalid completed chunk metadata; re-upload chunks and retry finish: %v", errChunkedUploadIncomplete, err)
		return nil, nil, s.restoreChunkedUploadBeforeFile(ctx, uploadID, cause, true)
	}
	if !chunkedUploadProgressValid(chunksDone, row.TotalChunks) {
		cause := fmt.Errorf("%w: invalid completed chunk metadata; re-upload chunks and retry finish", errChunkedUploadIncomplete)
		return nil, nil, s.restoreChunkedUploadBeforeFile(ctx, uploadID, cause, true)
	}
	if len(chunksDone) != row.TotalChunks {
		cause := fmt.Errorf("%w: not all chunks received: %d/%d", errChunkedUploadIncomplete, len(chunksDone), row.TotalChunks)
		return nil, nil, s.retryChunkedUploadBeforeFile(ctx, uploadID, cause)
	}

	dir := chunksDir(uploadID)
	assembledPath := filepath.Join(dir, "assembled")
	out, err := os.Create(assembledPath)
	if err != nil {
		cause := fmt.Errorf("%w: create assembled file: %w", errChunkedUploadFinishRetryable, err)
		return nil, nil, s.retryChunkedUploadBeforeFile(ctx, uploadID, cause)
	}
	hasher := sha256.New()
	multiWriter := io.MultiWriter(out, hasher)
	var assembledSize int64

	for i := 0; i < row.TotalChunks; i++ {
		chunkPath := filepath.Join(dir, fmt.Sprintf("%d.chunk", i))
		chunkData, err := os.ReadFile(chunkPath)
		if err != nil {
			_ = out.Close()
			cause := fmt.Errorf("%w: missing chunk %d: %w", errChunkedUploadIncomplete, i, err)
			return nil, nil, s.retryChunkedUploadBeforeFile(ctx, uploadID, cause)
		}
		n, err := multiWriter.Write(chunkData)
		assembledSize += int64(n)
		if err != nil {
			_ = out.Close()
			cause := fmt.Errorf("%w: assemble chunk %d: %w", errChunkedUploadFinishRetryable, i, err)
			return nil, nil, s.retryChunkedUploadBeforeFile(ctx, uploadID, cause)
		}
	}
	if err := out.Close(); err != nil {
		cause := fmt.Errorf("%w: close assembled file: %w", errChunkedUploadFinishRetryable, err)
		return nil, nil, s.retryChunkedUploadBeforeFile(ctx, uploadID, cause)
	}
	if assembledSize != row.TotalSize {
		s.updateUploadStatus(uploadID, "failed")
		return nil, nil, fmt.Errorf("%w: got %d bytes, want %d", errChunkedAssembledSizeMismatch, assembledSize, row.TotalSize)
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
		cause := fmt.Errorf("%w: open assembled file: %w", errChunkedUploadFinishRetryable, err)
		return nil, nil, s.retryChunkedUploadBeforeFile(ctx, uploadID, cause)
	}
	defer func() { _ = f.Close() }()

	var rec media.FileRecord
	var results []media.ReplicaResult
	if row.Inline {
		rec, results, err = s.mediaService.CreatePendingInlineForUpload(ctx, uploadID, noteID, row.Filename, row.MimeType, f)
	} else {
		rec, results, err = s.mediaService.CreateAttachmentForUpload(ctx, uploadID, noteID, row.Filename, row.MimeType, f)
	}
	createErr := err
	if createErr != nil && rec.ID == 0 {
		cause := fmt.Errorf("%w: create file: %w", errChunkedUploadFinishRetryable, createErr)
		return nil, nil, s.retryChunkedUploadBeforeFile(ctx, uploadID, cause)
	}
	if rec.ID == 0 {
		cause := fmt.Errorf("%w: create file returned no identity", errChunkedUploadFinishRetryable)
		return nil, nil, s.retryChunkedUploadBeforeFile(ctx, uploadID, cause)
	}

	if createErr == nil {
		s.enqueueOCR(rec.ID)
		s.enqueueSTT(rec.ID)
	}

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
	resp := map[string]interface{}{"file": nf, "results": results}
	markdown := ""
	if row.Inline {
		if media.AllowsInline(rec.MimeType) && (media.IsImage(rec.MimeType) || media.IsVideo(rec.MimeType) || media.IsAudio(rec.MimeType)) {
			markdown = renderResolvedUploadMarkdown(rec.Filename, rec.Filename, url, true)
		} else {
			markdown = renderResolvedUploadMarkdown(rec.Filename, rec.Filename, url, false)
		}
		resp["markdown"] = markdown
	}

	// Persist the client/retry payload before reconciliation. The media
	// transaction has already linked upload_sessions.file_id to the same file,
	// so deletion does not depend on this JSON being written. The JSON remains
	// necessary for client retries, legacy rows, and the existing retry guards.
	if err := s.persistChunkedFinishResult(uploadID, "processing", resp); err != nil {
		return nil, nil, s.failFinishedChunkedUpload(row, resp, fmt.Errorf("persist processing result: %w", err))
	}
	if createErr != nil {
		// The media transaction produced a durable identity despite its later
		// error. Retry from that identity; never assemble a second file.
		return nil, nil, s.failFinishedChunkedUpload(row, resp, fmt.Errorf("create file after commit: %w", createErr))
	}
	changed := false
	if row.Inline {
		changed, err = s.resolveFinishedInlineUpload(ctx, uploadID, noteID, row.PlaceholderToken, nf)
		if err != nil {
			return nil, nil, s.failFinishedChunkedUpload(row, resp, fmt.Errorf("%w: %v", errChunkedPlaceholderResolution, err))
		}
	}
	if err := s.persistChunkedFinishResult(uploadID, "done", resp); err != nil {
		return nil, nil, s.failFinishedChunkedUpload(row, resp, fmt.Errorf("persist done result: %w", err))
	}

	if row.Inline {
		if changed {
			placeholderToken := ""
			if row.PlaceholderToken != nil {
				placeholderToken = *row.PlaceholderToken
			}
			s.notifyInlineUploadResolved(noteID, placeholderToken, markdown, nf)
		}
	} else {
		s.notifyNotesChanged("attachment_uploaded", noteID)
	}
	if err := os.RemoveAll(dir); err != nil {
		log.Printf("chunked upload: ERROR remove completed chunks for %s: %v", uploadID, err)
	}
	return resp, nf, nil
}

// chunkedUploadWriteBlockedError distinguishes deliberate cancellation from a
// missing session after a conditional write affected no rows.
func (s *Server) chunkedUploadWriteBlockedError(uploadID string) error {
	var status string
	var fileID sql.NullInt64
	var finishResult sql.NullString
	if err := s.db.QueryRow(`SELECT status, file_id, finish_result FROM upload_sessions WHERE upload_id = ?`, uploadID).
		Scan(&status, &fileID, &finishResult); err != nil {
		return err
	}
	if status == uploadStatusCancelled {
		return errChunkedUploadCancelled
	}
	row := &uploadSessionRow{Status: status}
	if fileID.Valid {
		row.FileID = &fileID.Int64
	}
	if finishResult.Valid {
		row.FinishResult = &finishResult.String
	}
	if uploadSessionHasFileIdentity(row) {
		return errChunkedUploadFinishRetryable
	}
	return sql.ErrNoRows
}

// cancelChunkedUploadForDeletedFile closes the legacy pre-file_id window:
// even when deletion could not find a session through finish_result, a later
// result write for the deleted file terminally cancels rather than reviving it.
func (s *Server) cancelChunkedUploadForDeletedFile(uploadID string, fileID int64) (bool, error) {
	var deleted bool
	err := s.db.QueryRow(`SELECT deleted_at IS NOT NULL FROM files WHERE id = ?`, fileID).Scan(&deleted)
	if stderrors.Is(err, sql.ErrNoRows) {
		deleted = true
	} else if err != nil {
		return false, err
	}
	if !deleted {
		return false, nil
	}
	result, err := s.db.Exec(`UPDATE upload_sessions
		SET status = ?, expires_at = ?
		WHERE upload_id = ? AND status <> ?`, uploadStatusCancelled, nextUploadExpiry(), uploadID, uploadStatusCancelled)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if affected > 0 {
		return true, nil
	}
	var status string
	if err := s.db.QueryRow(`SELECT status FROM upload_sessions WHERE upload_id = ?`, uploadID).Scan(&status); err != nil {
		return false, err
	}
	return status == uploadStatusCancelled, nil
}

func (s *Server) persistChunkedFinishResult(uploadID, status string, resp map[string]interface{}) error {
	encoded, err := json.Marshal(resp)
	if err != nil {
		return fmt.Errorf("encode finish result: %w", err)
	}
	expiresAt := nextUploadExpiry()
	if status == uploadStatusFinishFailed && chunkedUploadResponseHasFile(resp) {
		// Only a durable post-file identity needs an unbounded retry row.
		// Pre-file retries stay in uploading with the normal bounded TTL.
		expiresAt = retryableUploadExpiry
	}
	fileID := chunkedUploadResponseFileID(resp)
	result, err := s.db.Exec(`UPDATE upload_sessions
		SET status = ?, finish_result = ?, expires_at = ?
		WHERE upload_id = ? AND status <> ?
		  AND (? = 0 OR EXISTS (
		      SELECT 1 FROM files f WHERE f.id = ? AND f.deleted_at IS NULL
		  ))`,
		status, string(encoded), expiresAt, uploadID, uploadStatusCancelled, fileID, fileID)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		// A retry that loaded done/finish_failed before a user delete must not
		// overwrite the terminal decision or disguise it as a retryable 503.
		// The file predicate also covers legacy sessions whose pre-result
		// deletion could not be matched through finish_result JSON.
		if fileID > 0 {
			cancelled, cancelErr := s.cancelChunkedUploadForDeletedFile(uploadID, fileID)
			if cancelErr != nil {
				return cancelErr
			}
			if cancelled {
				return errChunkedUploadCancelled
			}
		}
		return s.chunkedUploadWriteBlockedError(uploadID)
	}
	return nil
}

func (s *Server) failFinishedChunkedUpload(row *uploadSessionRow, resp map[string]interface{}, cause error) error {
	retryResp := make(map[string]interface{}, len(resp)+2)
	for key, value := range resp {
		retryResp[key] = value
	}
	retryResp["error"] = errChunkedUploadFinishRetryable.Error()
	retryResp["retryable"] = true
	persistErr := s.persistChunkedFinishResult(row.UploadID, uploadStatusFinishFailed, retryResp)
	var cleanupErr error
	if persistErr == nil && chunkedUploadResponseHasFile(retryResp) {
		// The file ID is now durable in finish_result. Chunk data and the
		// assembled duplicate are unnecessary and must not live until year 9999.
		cleanupErr = os.RemoveAll(chunksDir(row.UploadID))
	}
	log.Printf("chunked upload: ERROR finish %s for note %d failed: %v; retry state persist error: %v; chunk cleanup error: %v",
		row.UploadID, row.NoteID, cause, persistErr, cleanupErr)
	retryErr := fmt.Errorf("%w: %w", errChunkedUploadFinishRetryable, cause)
	return stderrors.Join(retryErr, persistErr, cleanupErr)
}

func decodeChunkedFinishResult(row *uploadSessionRow) (map[string]interface{}, *NoteFile, error) {
	if row == nil || row.FinishResult == nil || *row.FinishResult == "" {
		return nil, nil, fmt.Errorf("upload has no stored finish result")
	}
	var resp map[string]interface{}
	if err := json.Unmarshal([]byte(*row.FinishResult), &resp); err != nil {
		return nil, nil, fmt.Errorf("decode stored finish result: %w", err)
	}
	rawFile, ok := resp["file"]
	if !ok {
		return nil, nil, fmt.Errorf("stored finish result has no file")
	}
	encodedFile, err := json.Marshal(rawFile)
	if err != nil {
		return nil, nil, fmt.Errorf("encode stored file result: %w", err)
	}
	var nf NoteFile
	if err := json.Unmarshal(encodedFile, &nf); err != nil {
		return nil, nil, fmt.Errorf("decode stored file result: %w", err)
	}
	if nf.ID <= 0 || nf.URL == "" {
		return nil, nil, fmt.Errorf("stored finish result has an invalid file identity")
	}
	return resp, &nf, nil
}

// reconstructChunkedFinishResult rebuilds the retry payload from the durable
// session/file link when a crash happened before finish_result was written.
func (s *Server) reconstructChunkedFinishResult(ctx context.Context, row *uploadSessionRow) (map[string]interface{}, *NoteFile, error) {
	if row == nil || row.FileID == nil || *row.FileID <= 0 {
		return nil, nil, fmt.Errorf("upload has no linked file identity")
	}
	fileID := *row.FileID
	var filename, mime string
	var size int64
	var deleted bool
	err := s.db.QueryRowContext(ctx, `SELECT filename, mime_type, size_bytes, deleted_at IS NOT NULL
		FROM files WHERE id = ?`, fileID).Scan(&filename, &mime, &size, &deleted)
	if stderrors.Is(err, sql.ErrNoRows) {
		deleted = true
	} else if err != nil {
		return nil, nil, err
	}
	if deleted {
		cancelled, cancelErr := s.cancelChunkedUploadForDeletedFile(row.UploadID, fileID)
		if cancelErr != nil {
			return nil, nil, cancelErr
		}
		if cancelled {
			return nil, nil, errChunkedUploadCancelled
		}
		return nil, nil, fmt.Errorf("linked file %d is unavailable", fileID)
	}

	url := fmt.Sprintf("/file/%d/%d", row.NoteID, fileID)
	nf := &NoteFile{
		ID: fileID, Filename: filename, MimeType: mime, SizeBytes: size, URL: url,
		IsImage: media.IsImage(mime), IsAudio: media.IsAudio(mime), IsVideo: media.IsVideo(mime),
	}
	resp := map[string]interface{}{"file": nf, "results": []media.ReplicaResult{}}
	if row.Inline {
		markdown := renderResolvedUploadMarkdown(filename, filename, url, false)
		if media.AllowsInline(mime) && (media.IsImage(mime) || media.IsVideo(mime) || media.IsAudio(mime)) {
			markdown = renderResolvedUploadMarkdown(filename, filename, url, true)
		}
		resp["markdown"] = markdown
	}
	return resp, nf, nil
}

// ensureLinkedFileReadable verifies the durable content or resumes its replica
// upload from the already assembled plaintext. Failure leaves chunks untouched.
func (s *Server) ensureLinkedFileReadable(ctx context.Context, row *uploadSessionRow) error {
	if s.mediaService == nil {
		return fmt.Errorf("%w: media service is unavailable", errChunkedUploadFinishRetryable)
	}
	fileID := *row.FileID
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := s.mediaService.ReadFile(ctx, fileID, io.Discard); err == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	assembled, err := os.Open(filepath.Join(chunksDir(row.UploadID), "assembled"))
	if err != nil {
		return fmt.Errorf("%w: linked file %d is unreadable and its assembled source is unavailable: %v", errChunkedUploadFinishRetryable, fileID, err)
	}
	defer func() { _ = assembled.Close() }()
	if _, _, err := s.mediaService.ResumeFileUpload(ctx, fileID, assembled); err != nil {
		return fmt.Errorf("%w: resume linked file %d: %v", errChunkedUploadFinishRetryable, fileID, err)
	}
	if _, err := s.mediaService.ReadFile(ctx, fileID, io.Discard); err != nil {
		return fmt.Errorf("%w: verify resumed file %d: %v", errChunkedUploadFinishRetryable, fileID, err)
	}
	return nil
}

// ensureChunkedUploadFinishResult makes a linked pre-result row retryable
// without ever assembling or creating a second file.
func (s *Server) ensureChunkedUploadFinishResult(ctx context.Context, row *uploadSessionRow) (*uploadSessionRow, error) {
	if row == nil {
		return nil, errChunkedUploadNotFound
	}
	if row.FileID != nil && *row.FileID > 0 {
		var deleted bool
		err := s.db.QueryRowContext(ctx, `SELECT deleted_at IS NOT NULL FROM files WHERE id = ?`, *row.FileID).Scan(&deleted)
		if stderrors.Is(err, sql.ErrNoRows) {
			deleted = true
		} else if err != nil {
			return nil, err
		}
		if deleted {
			cancelled, cancelErr := s.cancelChunkedUploadForDeletedFile(row.UploadID, *row.FileID)
			if cancelErr != nil {
				return nil, cancelErr
			}
			if cancelled {
				return nil, errChunkedUploadCancelled
			}
			return nil, fmt.Errorf("linked file %d is unavailable", *row.FileID)
		}
	}
	if row.FileID != nil && *row.FileID > 0 && !uploadSessionHasFileResult(row) {
		if err := s.ensureLinkedFileReadable(ctx, row); err != nil {
			return nil, err
		}
	}
	if uploadSessionHasFileResult(row) {
		if row.FileID != nil && *row.FileID > 0 {
			var resp map[string]interface{}
			if json.Unmarshal([]byte(*row.FinishResult), &resp) == nil {
				if id := chunkedUploadResponseFileID(resp); id > 0 && id != *row.FileID {
					return nil, fmt.Errorf("upload session %s links file %d but result references file %d", row.UploadID, *row.FileID, id)
				}
			}
		}
		return row, nil
	}
	if row.FileID == nil || *row.FileID <= 0 {
		return row, nil
	}
	resp, _, err := s.reconstructChunkedFinishResult(ctx, row)
	if err != nil {
		return nil, err
	}
	resp["error"] = errChunkedUploadFinishRetryable.Error()
	resp["retryable"] = true
	if err := s.persistChunkedFinishResult(row.UploadID, uploadStatusFinishFailed, resp); err != nil {
		return nil, err
	}
	return s.loadUploadSessionContext(ctx, row.UploadID, row.NoteID)
}

func (s *Server) retryFinishedChunkedUpload(ctx context.Context, noteID int64, uploadID string) (map[string]interface{}, *NoteFile, error) {
	lock := s.uploadLock(uploadID)
	lock.Lock()
	defer lock.Unlock()

	row, err := s.loadUploadSessionContext(ctx, uploadID, noteID)
	if err != nil {
		return nil, nil, errChunkedUploadNotFound
	}
	if row.Status == uploadStatusCancelled {
		return nil, nil, errChunkedUploadCancelled
	}
	row, err = s.ensureChunkedUploadFinishResult(ctx, row)
	if err != nil {
		return nil, nil, err
	}
	if row.Status != uploadStatusFinishFailed && !(row.Status == "uploading" && uploadSessionHasFileIdentity(row)) {
		if row.Status == "done" && row.Inline && row.FinishResult != nil && *row.FinishResult != "" {
			// Legacy done rows are checked idempotently below; this also
			// repairs a body-write/reference-write split from older versions.
		} else if row.Status == "done" {
			return nil, nil, errChunkedUploadAlreadyCompleted
		} else {
			return nil, nil, errChunkedUploadAlreadyFinalizing
		}
	}
	resp, nf, err := decodeChunkedFinishResult(row)
	if err != nil {
		return nil, nil, err
	}
	// A stored file ID makes chunks unnecessary even if reconciliation fails
	// again. Remove them before every retry; the janitor repeats this for
	// abandoned rows whose clients never poll again.
	if err := os.RemoveAll(chunksDir(uploadID)); err != nil {
		return nil, nil, fmt.Errorf("%w: remove retired chunks for %s: %w", errChunkedUploadFinishRetryable, uploadID, err)
	}

	changed := false
	if row.Inline {
		changed, err = s.resolveFinishedInlineUpload(ctx, uploadID, noteID, row.PlaceholderToken, nf)
		if err != nil {
			return nil, nil, s.failFinishedChunkedUpload(row, resp, fmt.Errorf("%w: %v", errChunkedPlaceholderResolution, err))
		}
	}
	delete(resp, "error")
	delete(resp, "retryable")
	if err := s.persistChunkedFinishResult(uploadID, "done", resp); err != nil {
		return nil, nil, s.failFinishedChunkedUpload(row, resp, fmt.Errorf("persist done result: %w", err))
	}

	if row.Inline {
		if changed {
			placeholderToken := ""
			if row.PlaceholderToken != nil {
				placeholderToken = *row.PlaceholderToken
			}
			markdown, _ := resp["markdown"].(string)
			s.notifyInlineUploadResolved(noteID, placeholderToken, markdown, nf)
		}
	} else {
		s.notifyNotesChanged("attachment_uploaded", noteID)
	}
	if err := os.RemoveAll(chunksDir(uploadID)); err != nil {
		log.Printf("chunked upload: ERROR remove retried chunks for %s: %v", uploadID, err)
	}
	return resp, nf, nil
}

func (s *Server) maybeAutoFinishChunkedUpload(noteID int64, uploadID string, chunksDone, totalChunks int) {
	if chunksDone != totalChunks {
		return
	}
	_ = s.startAutoFinishChunkedUpload(noteID, uploadID)
}

// startAutoFinishChunkedUpload runs the bare background path and returns a
// completion signal for deterministic tests. Production callers intentionally
// ignore the signal; the durable session state is the recovery mechanism.
func (s *Server) startAutoFinishChunkedUpload(noteID int64, uploadID string) <-chan struct{} {
	done := make(chan struct{})
	s.chunkedAutoFinishWG.Add(1)
	go func() {
		defer s.chunkedAutoFinishWG.Done()
		defer close(done)
		if _, _, err := s.finalizeChunkedUploadSession(noteID, uploadID); err != nil &&
			!stderrors.Is(err, errChunkedUploadAlreadyFinalizing) &&
			!stderrors.Is(err, errChunkedUploadAlreadyCompleted) {
			log.Printf("chunked upload: auto-finish %s for note %d: %v", uploadID, noteID, err)
		}
	}()
	return done
}

// Tunables for awaitChunkedUploadFinish — tests shrink them.
var (
	chunkedFinishAwaitPoll       = 100 * time.Millisecond
	chunkedFinishAwaitTimeout    = 60 * time.Second
	awaitChunkedUploadBeforeWait = func() {}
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
	return s.awaitChunkedUploadFinishContext(context.Background(), noteID, uploadID)
}

func (s *Server) awaitChunkedUploadFinishContext(ctx context.Context, noteID int64, uploadID string) (map[string]interface{}, error) {
	poll := chunkedFinishAwaitPoll
	if poll <= 0 {
		poll = time.Nanosecond
	}
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	timeout := time.NewTimer(chunkedFinishAwaitTimeout)
	defer timeout.Stop()

	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		row, err := s.loadUploadSessionContext(ctx, uploadID, noteID)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			return nil, errChunkedUploadNotFound
		}
		if row.Status == uploadStatusCancelled {
			return nil, errChunkedUploadCancelled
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
		if row.Status == uploadStatusFinishFailed {
			return nil, errChunkedUploadFinishRetryable
		}
		if row.Status == "failed" {
			// The winner's finalize errored — surface it truthfully.
			return nil, fmt.Errorf("upload finalize failed")
		}
		awaitChunkedUploadBeforeWait()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timeout.C:
			return nil, nil // still finalizing when the budget ran out
		case <-ticker.C:
		}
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
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	resp, _, err := s.finalizeChunkedUploadSessionContext(r.Context(), noteID, uploadID)
	if err != nil {
		switch {
		case stderrors.Is(err, errChunkedUploadCancelled):
			http.Error(w, errChunkedUploadCancelled.Error(), http.StatusConflict)
		case stderrors.Is(err, errChunkedUploadIncomplete):
			http.Error(w, err.Error(), http.StatusConflict)
		case stderrors.Is(err, errChunkedUploadFinishRetryable):
			http.Error(w, errChunkedUploadFinishRetryable.Error(), http.StatusServiceUnavailable)
		case stderrors.Is(err, errChunkedAssembledSizeMismatch):
			http.Error(w, err.Error(), http.StatusBadRequest)
		case stderrors.Is(err, errChunkedUploadNotFound):
			http.Error(w, errChunkedUploadNotFound.Error(), http.StatusNotFound)
		case stderrors.Is(err, errChunkedUploadExpired):
			http.Error(w, errChunkedUploadExpired.Error(), http.StatusGone)
		case stderrors.Is(err, errChunkedUploadAlreadyFinalizing), stderrors.Is(err, errChunkedUploadAlreadyCompleted):
			// Lost the finalize race to the auto-finish goroutine (or a
			// concurrent request): the winner persists its response on
			// the session — wait for it and return the identical 201
			// instead of bouncing the client off a 409.
			awaited, awaitErr := s.awaitChunkedUploadFinishContext(r.Context(), noteID, uploadID)
			if awaitErr == nil && awaited != nil {
				s.setLongWriteDeadline(w)
				writeJSON(w, http.StatusCreated, awaited)
				return
			}
			if awaitErr != nil {
				if stderrors.Is(awaitErr, context.Canceled) || stderrors.Is(awaitErr, context.DeadlineExceeded) {
					return
				}
				if stderrors.Is(awaitErr, errChunkedUploadFinishRetryable) {
					http.Error(w, errChunkedUploadFinishRetryable.Error(), http.StatusServiceUnavailable)
				} else {
					http.Error(w, awaitErr.Error(), http.StatusConflict)
				}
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
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	lock := s.uploadLock(uploadID)
	lock.Lock()
	defer lock.Unlock()

	row, err := s.loadUploadSession(uploadID, noteID)
	if err != nil {
		http.Error(w, "upload session not found", http.StatusNotFound)
		return
	}
	if uploadFinalizationActive(row.Status) && parseTime(row.ExpiresAt).After(time.Now().UTC()) {
		http.Error(w, errChunkedUploadAlreadyFinalizing.Error(), http.StatusConflict)
		return
	}

	if err := s.cleanupUploadSessionLockedContext(r.Context(), uploadID); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "cancelled"})
}

// handleChunkedPending returns all unfinished (non-terminal) upload sessions for
// a note so the frontend can resume uploads after tab close or browser crash.
// GET /notes/{id}/chunked/pending
func (s *Server) handleChunkedPending(w http.ResponseWriter, r *http.Request, noteID int64) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}

	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	rows, err := s.db.Query(
		`SELECT upload_id, note_id, filename, mime_type, total_size, chunk_size, total_chunks, file_sha256, inline, chunks_done, status, finish_result, file_id, placeholder_token, created_at, expires_at
		 FROM upload_sessions
		 WHERE note_id = ? AND expires_at > ?
		   AND status NOT IN ('done', 'failed', 'finished', 'cancelled')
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
		var fileID sql.NullInt64
		var placeholderToken sql.NullString
		if err := rows.Scan(&r.UploadID, &r.NoteID, &r.Filename, &r.MimeType,
			&r.TotalSize, &r.ChunkSize, &r.TotalChunks, &fileSHA256, &inlineVal,
			&r.ChunksDone, &r.Status, &finishResult, &fileID, &placeholderToken, &r.CreatedAt, &r.ExpiresAt); err != nil {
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
	return s.loadUploadSessionContext(context.Background(), uploadID, noteID)
}

func (s *Server) loadUploadSessionContext(ctx context.Context, uploadID string, noteID int64) (*uploadSessionRow, error) {
	return scanUploadSession(s.db.QueryRowContext(ctx,
		`SELECT upload_id, note_id, filename, mime_type, total_size, chunk_size, total_chunks, file_sha256, inline, chunks_done, status, finish_result, file_id, placeholder_token, created_at, expires_at
		 FROM upload_sessions WHERE upload_id = ? AND note_id = ?`,
		uploadID, noteID,
	))
}

// loadUploadSessionByHash is the compatibility form for older callers. Start
// uses the context form below so a lookup failure cannot turn into an insert.
func (s *Server) loadUploadSessionByHash(noteID int64, fileSHA256 string) *uploadSessionRow {
	row, err := s.loadUploadSessionByHashContext(context.Background(), noteID, fileSHA256)
	if err != nil {
		log.Printf("chunked upload: load by hash for note %d: %v", noteID, err)
	}
	return row
}

func (s *Server) loadUploadSessionByHashContext(ctx context.Context, noteID int64, fileSHA256 string) (*uploadSessionRow, error) {
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	row, err := scanUploadSession(s.db.QueryRowContext(ctx,
		`SELECT upload_id, note_id, filename, mime_type, total_size, chunk_size, total_chunks, file_sha256, inline, chunks_done, status, finish_result, file_id, placeholder_token, created_at, expires_at
		 FROM upload_sessions
		 WHERE note_id = ? AND file_sha256 = ? AND expires_at > ?
		   AND status NOT IN ('done', 'failed', 'finished', 'cancelled')
		 ORDER BY created_at DESC LIMIT 1`,
		noteID, fileSHA256, now,
	))
	if stderrors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load chunked upload by hash for note %d: %w", noteID, err)
	}
	return row, nil
}

// loadUploadSessionByPlaceholder is the compatibility form for older callers.
func (s *Server) loadUploadSessionByPlaceholder(noteID int64, placeholderToken string) *uploadSessionRow {
	row, err := s.loadUploadSessionByPlaceholderContext(context.Background(), noteID, placeholderToken)
	if err != nil {
		log.Printf("chunked upload: load by placeholder for note %d: %v", noteID, err)
	}
	return row
}

func (s *Server) loadUploadSessionByPlaceholderContext(ctx context.Context, noteID int64, placeholderToken string) (*uploadSessionRow, error) {
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	row, err := scanUploadSession(s.db.QueryRowContext(ctx,
		`SELECT upload_id, note_id, filename, mime_type, total_size, chunk_size, total_chunks, file_sha256, inline, chunks_done, status, finish_result, file_id, placeholder_token, created_at, expires_at
		 FROM upload_sessions
		 WHERE note_id = ? AND placeholder_token = ? AND expires_at > ?
		   AND status NOT IN ('failed', 'finished', 'cancelled')
		 ORDER BY created_at DESC LIMIT 1`,
		noteID, placeholderToken, now,
	))
	if stderrors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load chunked upload by placeholder for note %d: %w", noteID, err)
	}
	return row, nil
}

// scanUploadSession scans an uploadSessionRow from a *sql.Row.
func scanUploadSession(row *sql.Row) (*uploadSessionRow, error) {
	r := &uploadSessionRow{}
	var inlineVal int
	var fileSHA256 sql.NullString
	var finishResult sql.NullString
	var fileID sql.NullInt64
	var placeholderToken sql.NullString
	err := row.Scan(&r.UploadID, &r.NoteID, &r.Filename, &r.MimeType, &r.TotalSize,
		&r.ChunkSize, &r.TotalChunks, &fileSHA256, &inlineVal,
		&r.ChunksDone, &r.Status, &finishResult, &fileID, &placeholderToken, &r.CreatedAt, &r.ExpiresAt,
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
	if fileID.Valid {
		r.FileID = &fileID.Int64
	}
	if placeholderToken.Valid {
		r.PlaceholderToken = &placeholderToken.String
	}
	r.Inline = inlineVal != 0
	return r, nil
}

// addChunkDone atomically adds and de-duplicates a chunk index in SQLite.
// A single UPDATE...RETURNING replaces the former global mutex plus Go
// read/modify/write cycle, avoiding both lost updates and O(n^2) JSON copying
// across unrelated uploads. Invalid legacy JSON is normalized to an empty array.
func (s *Server) addChunkDone(uploadID string, chunkIndex int, totalChunks int) ([]int, error) {
	if chunkIndex < 0 || chunkIndex >= totalChunks {
		return nil, fmt.Errorf("chunk index %d out of range for %d chunks", chunkIndex, totalChunks)
	}
	var updated string
	err := s.db.QueryRow(`
		UPDATE upload_sessions
		SET chunks_done = (
			SELECT json_group_array(value) FROM (
				SELECT value FROM json_each(
					CASE WHEN json_valid(upload_sessions.chunks_done)
					     THEN upload_sessions.chunks_done ELSE '[]' END
				) WHERE type = 'integer'
				UNION
				SELECT ?
				ORDER BY value
			)
		), expires_at = CASE
			WHEN status = ? AND json_valid(finish_result)
			     AND json_extract(finish_result, '$.file.id') IS NOT NULL
			THEN ? ELSE ? END
		WHERE upload_id = ? AND status <> ?
		RETURNING chunks_done`, chunkIndex, uploadStatusFinishFailed, retryableUploadExpiry, nextUploadExpiry(), uploadID, uploadStatusCancelled).Scan(&updated)
	if stderrors.Is(err, sql.ErrNoRows) {
		return nil, s.chunkedUploadWriteBlockedError(uploadID)
	}
	if err != nil {
		return nil, err
	}
	var done []int
	if err := json.Unmarshal([]byte(updated), &done); err != nil {
		return nil, fmt.Errorf("decode updated chunks_done: %w", err)
	}
	return done, nil
}

// updateUploadStatus updates the status column of an upload session and
// keeps the session alive through each finalization stage.
func (s *Server) updateUploadStatus(uploadID, status string) {
	result, err := s.db.Exec(`UPDATE upload_sessions
		SET status = ?, expires_at = ?
		WHERE upload_id = ? AND status <> ?`, status, nextUploadExpiry(), uploadID, uploadStatusCancelled)
	if err == nil {
		affected, _ := result.RowsAffected()
		if affected == 0 {
			err = s.chunkedUploadWriteBlockedError(uploadID)
		}
	}
	if err != nil && !stderrors.Is(err, errChunkedUploadCancelled) {
		log.Printf("updateUploadStatus(%q, %q): %v", uploadID, status, err)
	}
}

func (s *Server) touchUploadSession(uploadID string) error {
	result, err := s.db.Exec(`UPDATE upload_sessions
		SET expires_at = CASE
			WHEN status = ? AND json_valid(finish_result)
			     AND json_extract(finish_result, '$.file.id') IS NOT NULL
			THEN ? ELSE ? END
		WHERE upload_id = ? AND status <> ?`, uploadStatusFinishFailed, retryableUploadExpiry, nextUploadExpiry(), uploadID, uploadStatusCancelled)
	if err == nil {
		affected, _ := result.RowsAffected()
		if affected == 0 {
			err = s.chunkedUploadWriteBlockedError(uploadID)
		}
	}
	if err != nil {
		return fmt.Errorf("touch upload session: %w", err)
	}
	return nil
}

// startUploadHeartbeat keeps a live finalization from looking abandoned during
// slow replica writes. Once the process or finalizer dies, expiry stops moving
// and the normal cleanup path can recover the session.
func (s *Server) startUploadHeartbeat(uploadID string) func() {
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(uploadHeartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if err := s.touchUploadSession(uploadID); err != nil {
					if stderrors.Is(err, sql.ErrNoRows) || stderrors.Is(err, errChunkedUploadCancelled) {
						return
					}
					log.Printf("chunked upload: heartbeat for %s: %v", uploadID, err)
				}
			case <-done:
				return
			}
		}
	}()
	return func() {
		close(done)
		wg.Wait()
	}
}

// cleanupUploadSession removes the upload session row and all its chunk files.
func (s *Server) cleanupUploadSession(uploadID string) error {
	lock := s.uploadLock(uploadID)
	lock.Lock()
	defer lock.Unlock()
	return s.cleanupUploadSessionLocked(uploadID)
}

// cleanupUploadSessionLocked requires the caller to hold the upload's write
// lock. Files are removed first; a failure leaves the row for a later retry.
func (s *Server) cleanupUploadSessionLocked(uploadID string) error {
	return s.cleanupUploadSessionLockedContext(context.Background(), uploadID)
}

func (s *Server) cleanupUploadSessionLockedContext(ctx context.Context, uploadID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.RemoveAll(chunksDir(uploadID)); err != nil {
		return fmt.Errorf("remove chunks for upload %s: %w", uploadID, err)
	}
	// RemoveAll cannot be canceled mid-operation. If cancellation arrived
	// during it, retain the row so a later run can finish the cleanup rather
	// than starting another deletion after the caller stopped the work.
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM upload_sessions WHERE upload_id = ?`, uploadID); err != nil {
		return fmt.Errorf("delete upload session %s: %w", uploadID, err)
	}
	return nil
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

func uploadFinalizationActive(status string) bool {
	switch status {
	case "assembling", "verifying", "processing":
		return true
	default:
		return false
	}
}

// failInterruptedUploadFinalizations resets work interrupted by a restart.
// Every durable file identity resumes that same file; only genuinely pre-file
// work returns to bounded uploading.
func (s *Server) failInterruptedUploadFinalizations() error {
	ctx := context.Background()
	rows, err := s.db.QueryContext(ctx, `SELECT upload_id, note_id FROM upload_sessions
		WHERE status IN ('uploading', 'assembling', 'verifying', 'processing') AND file_id IS NOT NULL
		ORDER BY upload_id`)
	if err != nil {
		return fmt.Errorf("load linked interrupted uploads: %w", err)
	}
	type linkedUpload struct {
		uploadID string
		noteID   int64
	}
	var linked []linkedUpload
	for rows.Next() {
		var id linkedUpload
		if err := rows.Scan(&id.uploadID, &id.noteID); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan linked interrupted upload: %w", err)
		}
		linked = append(linked, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate linked interrupted uploads: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close linked interrupted uploads: %w", err)
	}

	recovered := int64(0)
	deferred := int64(0)
	for _, id := range linked {
		row, err := s.loadUploadSessionContext(ctx, id.uploadID, id.noteID)
		if err != nil {
			return fmt.Errorf("load linked interrupted upload %s: %w", id.uploadID, err)
		}
		row, err = s.ensureChunkedUploadFinishResult(ctx, row)
		if stderrors.Is(err, errChunkedUploadCancelled) {
			recovered++
			continue
		}
		if stderrors.Is(err, errChunkedUploadFinishRetryable) {
			// Processing means "active finalizer" to the production retry
			// paths. Make the deferred row explicitly retryable while retaining
			// its identity and chunks; both status and finish resume via file_id.
			result, updateErr := s.db.ExecContext(ctx, `UPDATE upload_sessions
				SET status = 'uploading', expires_at = ?, finish_result = NULL
				WHERE upload_id = ? AND file_id IS NOT NULL
				  AND status IN ('uploading', 'assembling', 'verifying', 'processing')`,
				nextUploadExpiry(), id.uploadID)
			if updateErr != nil {
				return fmt.Errorf("defer linked interrupted upload %s: %w", id.uploadID, updateErr)
			}
			affected, rowsErr := result.RowsAffected()
			if rowsErr != nil {
				return fmt.Errorf("defer linked interrupted upload %s rows: %w", id.uploadID, rowsErr)
			}
			if affected != 1 {
				return fmt.Errorf("defer linked interrupted upload %s: %w", id.uploadID, sql.ErrNoRows)
			}
			deferred++
			log.Printf("chunked upload: defer linked recovery for %s as uploading; preserving its chunks: %v", id.uploadID, err)
			continue
		}
		if err != nil {
			return fmt.Errorf("recover linked interrupted upload %s: %w", id.uploadID, err)
		}
		if row.Status == "uploading" || uploadFinalizationActive(row.Status) {
			if _, err := s.db.ExecContext(ctx, `UPDATE upload_sessions
				SET status = ?, expires_at = ?
				WHERE upload_id = ? AND status IN ('uploading', 'assembling', 'verifying', 'processing')`,
				uploadStatusFinishFailed, retryableUploadExpiry, id.uploadID); err != nil {
				return fmt.Errorf("mark linked interrupted upload %s retryable: %w", id.uploadID, err)
			}
		}
		recovered++
	}

	// Legacy rows have no file_id column association, so their JSON result is
	// the only durable identity. Keep the historical recovery for those rows.
	retryable, err := s.db.Exec(`UPDATE upload_sessions
		SET status = ?, expires_at = ?
		WHERE status IN ('assembling', 'verifying', 'processing') AND file_id IS NULL
		  AND json_valid(finish_result)
		  AND json_extract(finish_result, '$.file.id') IS NOT NULL`,
		uploadStatusFinishFailed, retryableUploadExpiry)
	if err != nil {
		return fmt.Errorf("reset retryable upload finalizations: %w", err)
	}
	preFile, err := s.db.Exec(`UPDATE upload_sessions
		SET status = 'uploading', expires_at = ?, finish_result = NULL
		WHERE status IN ('assembling', 'verifying', 'processing') AND file_id IS NULL
		  AND (NOT json_valid(finish_result) OR json_extract(finish_result, '$.file.id') IS NULL)`, nextUploadExpiry())
	if err != nil {
		return fmt.Errorf("reset interrupted upload finalizations: %w", err)
	}
	retryCount, _ := retryable.RowsAffected()
	preFileCount, _ := preFile.RowsAffected()
	if recovered+deferred+retryCount+preFileCount > 0 {
		log.Printf("chunked upload: recovered %d linked and %d legacy post-file interrupted finalization(s); deferred %d unreadable linked upload(s); reset %d pre-file",
			recovered, retryCount, deferred, preFileCount)
	}
	return nil
}

// CleanupExpiredUploadSessions is the compatibility wrapper for callers that
// predate contexts. Job and request callers should use the context-aware form.
func (s *Server) CleanupExpiredUploadSessions() (int, error) {
	return s.CleanupExpiredUploadSessionsContext(context.Background())
}

// CleanupExpiredUploadSessionsContext removes expired upload sessions and their
// chunks, returning the number removed. Active requests hold read locks; the
// write lock and second expiry check prevent cleanup from racing them. Once ctx
// is canceled, no new session or orphan-directory deletion is started.
func (s *Server) CleanupExpiredUploadSessionsContext(ctx context.Context) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	nowTime := time.Now().UTC()
	now := nowTime.Format("2006-01-02T15:04:05.000Z")
	rows, err := s.db.QueryContext(ctx, `
		SELECT upload_id FROM upload_sessions
		WHERE (expires_at < ?
		   OR (status = 'finish_failed' AND json_valid(finish_result)
		       AND json_extract(finish_result, '$.file.id') IS NOT NULL))
		  AND (status IN ('cancelled', 'done', 'failed', 'finished') OR file_id IS NULL
		       OR (json_valid(finish_result)
		       AND json_extract(finish_result, '$.file.id') = upload_sessions.file_id))
		ORDER BY upload_id`, now)
	if err != nil {
		return 0, fmt.Errorf("chunked upload cleanup query: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var ids []string
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			_ = rows.Close()
			return 0, err
		}
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("chunked upload cleanup scan: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("chunked upload cleanup iterate: %w", err)
	}
	if err := rows.Close(); err != nil {
		return 0, fmt.Errorf("chunked upload cleanup close: %w", err)
	}

	removed := 0
	var errs []error
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return removed, stderrors.Join(append(errs, err)...)
		}
		cleaned, err := s.cleanupExpiredUploadSessionContext(ctx, id, nowTime)
		if err != nil {
			errs = append(errs, err)
			if ctxErr := ctx.Err(); ctxErr != nil {
				return removed, stderrors.Join(append(errs, ctxErr)...)
			}
			continue
		}
		if cleaned {
			removed++
		}
	}
	if err := ctx.Err(); err != nil {
		return removed, stderrors.Join(append(errs, err)...)
	}
	orphaned, err := s.cleanupOrphanedChunkDirsContext(ctx)
	if err != nil {
		errs = append(errs, err)
	}
	if err := ctx.Err(); err != nil {
		errs = append(errs, err)
	}
	if removed > 0 {
		log.Printf("chunked upload: cleaned up %d expired session(s)", removed)
	}
	if orphaned > 0 {
		noun := "directories"
		if orphaned == 1 {
			noun = "directory"
		}
		log.Printf("chunked upload: cleaned up %d orphaned chunk %s", orphaned, noun)
	}
	return removed, stderrors.Join(errs...)
}

var cleanupUploadBeforeLock = func(string) {}

func (s *Server) cleanupExpiredUploadSessionContext(ctx context.Context, uploadID string, now time.Time) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	cleanupUploadBeforeLock(uploadID)
	if err := ctx.Err(); err != nil {
		return false, err
	}
	lock := s.uploadLock(uploadID)
	lock.Lock()
	defer lock.Unlock()
	// A mutex wait is not context-aware; check again after acquiring it so a
	// canceled sweep never starts a deletion for the next expired session.
	if err := ctx.Err(); err != nil {
		return false, err
	}

	var expiresAt, status string
	var finishResult sql.NullString
	var fileID sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT expires_at, status, finish_result, file_id FROM upload_sessions WHERE upload_id = ?`, uploadID).
		Scan(&expiresAt, &status, &finishResult, &fileID)
	if stderrors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("recheck upload session %s: %w", uploadID, err)
	}
	retryRow := &uploadSessionRow{Status: status}
	if finishResult.Valid {
		retryRow.FinishResult = &finishResult.String
	}
	if fileID.Valid {
		retryRow.FileID = &fileID.Int64
		terminal := status == uploadStatusCancelled || status == "done" || status == "failed" || status == "finished"
		if !terminal {
			// A nonterminal linked row without a matching durable result may
			// still have its only readable plaintext in chunksDir. Preserve row
			// and chunks until recovery has verified or resumed the file.
			var resp map[string]interface{}
			if !finishResult.Valid || json.Unmarshal([]byte(finishResult.String), &resp) != nil ||
				chunkedUploadResponseFileID(resp) != fileID.Int64 {
				return false, nil
			}
		}
	}
	if parseTime(expiresAt).After(now) {
		if status == uploadStatusFinishFailed && uploadSessionHasFileResult(retryRow) {
			// Preserve the small retry row, but never its unnecessary chunks.
			if err := ctx.Err(); err != nil {
				return false, err
			}
			if err := os.RemoveAll(chunksDir(uploadID)); err != nil {
				return false, fmt.Errorf("remove post-file chunks for %s: %w", uploadID, err)
			}
		}
		return false, nil
	}
	if err := s.cleanupUploadSessionLockedContext(ctx, uploadID); err != nil {
		return false, err
	}
	return true, nil
}

// cleanupOrphanedChunkDirsContext removes directories left without a session
// row by older cleanup races. The per-upload write lock excludes live chunk
// writers, and ctx prevents another directory deletion after cancellation.
func (s *Server) cleanupOrphanedChunkDirsContext(ctx context.Context) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	root := filepath.Join(os.TempDir(), chunkTempDirName)
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read chunk temp directory: %w", err)
	}

	removed := 0
	var errs []error
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return removed, stderrors.Join(append(errs, err)...)
		}
		if !entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			errs = append(errs, fmt.Errorf("inspect chunk directory %s: %w", entry.Name(), err))
			continue
		}
		if err := ctx.Err(); err != nil {
			return removed, stderrors.Join(append(errs, err)...)
		}
		// A missing row can also come from a note-delete cascade. Give any
		// in-flight writer a full TTL to finish before collecting its directory.
		if info.ModTime().Add(uploadSessionTTL).After(time.Now().UTC()) {
			continue
		}
		uploadID := entry.Name()
		lock := s.uploadLock(uploadID)
		lock.Lock()
		if err := ctx.Err(); err != nil {
			lock.Unlock()
			return removed, stderrors.Join(append(errs, err)...)
		}
		var exists bool
		err = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM upload_sessions WHERE upload_id = ?)`, uploadID).Scan(&exists)
		if err == nil && !exists {
			if ctxErr := ctx.Err(); ctxErr != nil {
				lock.Unlock()
				return removed, stderrors.Join(append(errs, ctxErr)...)
			}
			if removeErr := os.RemoveAll(chunksDir(uploadID)); removeErr != nil {
				errs = append(errs, fmt.Errorf("remove orphaned chunks for %s: %w", uploadID, removeErr))
			} else {
				removed++
			}
		} else if err != nil {
			errs = append(errs, fmt.Errorf("check orphaned chunks for %s: %w", uploadID, err))
		}
		lock.Unlock()
		if err := ctx.Err(); err != nil {
			return removed, stderrors.Join(append(errs, err)...)
		}
	}
	return removed, stderrors.Join(errs...)
}
