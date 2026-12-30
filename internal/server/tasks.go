package server

// The job-system task bridge: task functions executed by the jobs manager
// (VSS indexing, title generation, backups, OCR/STT, auto tags) plus the
// enqueue helpers the HTTP handlers call to schedule them.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"unicode/utf8"

	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/internal/llm"
	"github.com/i5heu/MentisEterna/internal/media"
	"github.com/i5heu/MentisEterna/internal/searchindex"
	internaltags "github.com/i5heu/MentisEterna/internal/tags"
)

// syncEmbeddingTask is the job task handler for vector embedding generation.
// It re-reads the current note state so title/path/tag changes are indexed too.
func (s *Server) syncEmbeddingTask(ctx context.Context, rt *jobs.RunContext) (string, error) {
	db, payload := rt.DB, rt.Payload
	if s.llm == nil {
		return "", fmt.Errorf("vss_index: no embedding client configured")
	}
	var p struct {
		NoteID int64 `json:"note_id"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return "", fmt.Errorf("vss_index: invalid payload: %w", err)
	}
	if p.NoteID <= 0 {
		return "", fmt.Errorf("vss_index: invalid note_id")
	}
	// Privacy guard: a high_private note's content is not embedded by a
	// remote embedding endpoint (it stays out of the vector index until a
	// local endpoint is configured).
	if s.noteContentBlockedFromClient(ctx, db, p.NoteID, s.llm) {
		return fmt.Sprintf("Skipped indexing note %d: high_private and the embedding endpoint is remote", p.NoteID), nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	// Ancestor privacy: when the embedding endpoint is remote, titles of
	// high_private ANCESTORS must not reach it through this note's path
	// segments (the note itself is already guarded above). Local endpoints
	// keep the unfiltered document (nil filter).
	doc, err := searchindex.LoadDocumentContextFiltered(ctx, db, p.NoteID, s.ancestorFilterForEmbedding(ctx, db))
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Sprintf("Skipped note %d: deleted before indexing", p.NoteID), nil
	}
	if err != nil {
		return "", fmt.Errorf("load note document: %w", err)
	}
	chunkCount, err := searchindex.ReplaceNoteIndexContext(ctx, db, s.llm, doc)
	if err != nil {
		return "", fmt.Errorf("replace note search index: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// Clean up any legacy whole-note vector row (best-effort, as before).
	_, _ = db.ExecContext(ctx, `DELETE FROM vss_notes WHERE rowid = ?`, p.NoteID)
	return fmt.Sprintf("Indexed note %d (%d search chunks)", p.NoteID, chunkCount), nil
}

func vssIndexJobPayload(noteID int64) []byte {
	payload, _ := json.Marshal(map[string]interface{}{"note_id": noteID})
	return payload
}

// ancestorFilterForEmbedding returns the ancestor-title privacy filter for
// the embedding task: nil for local endpoints (unfiltered document), and for
// remote endpoints a filter that excludes high_private ancestors from the
// document's path segments. A filter query error aborts the document load
// (fail closed).
func (s *Server) ancestorFilterForEmbedding(ctx context.Context, db *sql.DB) searchindex.AncestorFilter {
	if !llm.ClientEndpointIsRemote(s.llm) {
		return nil
	}
	return func(ancestorID int64) (bool, error) {
		var private int
		err := db.QueryRowContext(ctx, `SELECT high_private FROM notes WHERE id = ?`, ancestorID).Scan(&private)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return private != 0, nil
	}
}

func titleGenerationJobPayload(noteID int64) []byte {
	// The payload carries ONLY the note id: the task loads the current body
	// itself. Embedding the body here put full note content (including
	// high_private notes) into job_runs, the GET /jobs API, and log previews.
	payload, _ := json.Marshal(map[string]interface{}{"note_id": noteID})
	return payload
}

func autoTagGenerationJobPayload(noteID int64) []byte {
	payload, _ := json.Marshal(map[string]interface{}{"note_id": noteID})
	return payload
}

// enqueueVSSIndex enqueues a vss_index job for the given note.
func (s *Server) enqueueVSSIndex(noteID int64) {
	if s.jobManager == nil {
		return
	}
	// The _system embedding jobs (vss_index, sync_*_embedding) are only
	// registered when the embedding client AND the vec0 extension are
	// available (see registerJobs). On a VSS-less server the enqueue
	// would fail with "definition not found" for every single note/file —
	// skip silently instead of spamming the log.
	if s.llm == nil || !s.db.VSSAvailable() {
		return
	}
	payload := vssIndexJobPayload(noteID)
	if _, err := s.jobManager.Enqueue("_system", "vss_index", payload); err != nil {
		log.Printf("vss: enqueue index for note %d: %v", noteID, err)
	}
}

// maxGeneratedTitleRunes caps auto-generated note titles. The cap is in
// runes, not bytes: the previous byte-based cut (title[:60]) could split a
// multi-byte UTF-8 encoding mid-rune and store invalid UTF-8 in notes.title.
const maxGeneratedTitleRunes = 60

// truncateRunes shortens s to at most max runes. It never splits a UTF-8
// encoding, so the result is always valid UTF-8 even when the cut point
// falls inside a multi-byte character.
func truncateRunes(s string, max int) string {
	if max < 0 {
		max = 0
	}
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max])
}

// generateTitleForNote generates a title from the given body via the title
// model, updates the note, and refreshes its search index. It returns the
// generated title ("" when the model produced nothing usable).
//
// This is the compatibility wrapper for callers without a context (the
// ingest path); job runs use generateTitleForNoteContext so cancellation
// propagates.
func (s *Server) generateTitleForNote(db *sql.DB, noteID int64, body string) (string, error) {
	return s.generateTitleForNoteContext(context.Background(), db, noteID, body)
}

// generateTitleForNoteContext is the ctx-aware variant of
// generateTitleForNote. The title model call goes through
// llm.GenerateTitleContext: with the production *llm.ChatClient a canceled
// run aborts the in-flight HTTP request; with plain llm.Generator mocks the
// call runs to completion but a run canceled while the model was thinking
// is still detected immediately after the call returns — the late result is
// discarded and no title update, re-index, or broadcast happens.
func (s *Server) generateTitleForNoteContext(ctx context.Context, db *sql.DB, noteID int64, body string) (string, error) {
	if s.titleClient == nil {
		return "", fmt.Errorf("generate_title: no chat client configured")
	}
	// Privacy guard: a high_private note's body never goes to a remote title
	// endpoint (the flag's documented contract). Local/LAN endpoints are
	// unaffected.
	if s.noteContentBlockedFromClient(ctx, db, noteID, s.titleClient) {
		log.Printf("title: skipping generation for high_private note %d (remote title endpoint)", noteID)
		return "", errPrivateNoteRemoteEndpoint
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	release := llm.BeginBackendUse(s.titleClient)
	defer release()
	title, err := llm.GenerateTitleContext(ctx, s.titleClient, body)
	if err != nil {
		return "", fmt.Errorf("generate title: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return "", nil
	}
	title = truncateRunes(title, maxGeneratedTitleRunes)
	if _, err := db.ExecContext(ctx, `UPDATE notes SET title = ? WHERE id = ?`, title, noteID); err != nil {
		return "", fmt.Errorf("update title: %w", err)
	}
	s.enqueueVSSIndex(noteID)
	s.notifyNotesChanged("title_generated", noteID)
	return title, nil
}

// generateTitleTask is the job task handler for auto-generating a note title.
// The payload carries only {"note_id": N}; the current body is loaded here so
// note content never sits in job_runs, the jobs API, or log previews.
func (s *Server) generateTitleTask(ctx context.Context, rt *jobs.RunContext) (string, error) {
	db, payload := rt.DB, rt.Payload
	if s.titleClient == nil {
		return "", fmt.Errorf("generate_title: no chat client configured")
	}
	var p struct {
		NoteID int64 `json:"note_id"`
		// Body is accepted for backward compatibility with payloads enqueued
		// by older servers, but ignored: the current body is loaded below.
		Body string `json:"body"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return "", fmt.Errorf("generate_title: invalid payload: %w", err)
	}
	if p.NoteID <= 0 {
		return "", fmt.Errorf("generate_title: missing note_id")
	}
	var body string
	err := db.QueryRowContext(ctx, `
		SELECT COALESCE(u.body, '')
		FROM notes n
		LEFT JOIN updates u ON u.id = (
			SELECT id FROM updates WHERE note_id = n.id ORDER BY id DESC LIMIT 1
		)
		WHERE n.id = ?
	`, p.NoteID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Sprintf("Skipped title generation for missing note %d", p.NoteID), nil
	}
	if err != nil {
		return "", fmt.Errorf("generate_title: load body: %w", err)
	}
	title, err := s.generateTitleForNoteContext(ctx, db, p.NoteID, body)
	if errors.Is(err, errPrivateNoteRemoteEndpoint) {
		return fmt.Sprintf("Skipped title generation for high_private note %d (remote endpoint)", p.NoteID), nil
	}
	if err != nil {
		return "", err
	}
	if title == "" {
		return "Empty title generated, keeping Untitled", nil
	}
	return fmt.Sprintf("Generated title for note %d: %q", p.NoteID, title), nil
}

// backupTask is the job task handler for encrypted database backups.
// It performs a safe SQLite snapshot, encrypts it with AES-256-GCM, and
// uploads to all configured S3 endpoints. The job payload is unused — the
// task always performs a full backup.
func (s *Server) backupTask(ctx context.Context, _ *jobs.RunContext) (string, error) {
	if s.backupService == nil {
		return "", fmt.Errorf("backup: service not configured")
	}
	remoteKey, err := s.backupService.Run(ctx)
	if err != nil {
		if remoteKey != "" {
			// Preserve the durable partial result for direct callers; the
			// wrapped error also carries the key for the jobs API.
			return fmt.Sprintf("Backup partially uploaded to %s", remoteKey), fmt.Errorf("backup: %w", err)
		}
		return "", fmt.Errorf("backup: %w", err)
	}
	return fmt.Sprintf("Backup uploaded to %s", remoteKey), nil
}

// purgeTask is the job task handler for backup retention cleanup.
// It lists all backups across all configured S3 endpoints, applies the
// default retention policy, and deletes expired backups.
func (s *Server) purgeTask(ctx context.Context, _ *jobs.RunContext) (string, error) {
	if s.backupService == nil {
		return "", fmt.Errorf("backup/purge: service not configured")
	}
	summary, err := s.backupService.Purge(ctx)
	if err != nil {
		return "", fmt.Errorf("backup/purge: %w", err)
	}
	return summary, nil
}

// cleanupExpiredUploadSessionsTask removes expired chunked upload sessions
// and their temporary chunk files. The framework ctx reaches the cleanup
// loop via CleanupExpiredUploadSessionsContext: a canceled or timed-out run
// starts no new session deletions.
func (s *Server) cleanupExpiredUploadSessionsTask(ctx context.Context, _ *jobs.RunContext) (string, error) {
	count, err := s.CleanupExpiredUploadSessionsContext(ctx)
	if err != nil {
		return "", err
	}
	if count == 0 {
		return "No expired chunked upload sessions to clean up", nil
	}
	return fmt.Sprintf("Cleaned up %d expired chunked upload session(s)", count), nil
}

// ocrFileTask is the job task handler for OCR on uploaded files.
// It accepts a JSON payload with "file_id" field.
func (s *Server) ocrFileTask(ctx context.Context, rt *jobs.RunContext) (string, error) {
	payload := rt.Payload
	if s.mediaService == nil {
		return "", fmt.Errorf("ocr_file: media service not configured")
	}
	var p struct {
		FileID int64 `json:"file_id"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return "", fmt.Errorf("ocr_file: invalid payload: %w", err)
	}

	// Privacy guard: file content of a high_private note is not sent to a
	// remote OCR backend.
	if s.fileContentBlockedFromClient(ctx, rt.DB, p.FileID, s.ocrClient) {
		return fmt.Sprintf("Skipped OCR for file %d: high_private note and remote OCR endpoint", p.FileID), nil
	}

	if err := ctx.Err(); err != nil {
		return "", err
	}
	result, err := s.mediaService.RunOCRForFile(ctx, p.FileID, s.ocrClient)
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if result == nil {
		return "", fmt.Errorf("ocr_file: media service returned no result")
	}
	if result.Error != "" {
		return fmt.Sprintf("OCR for file %d completed with error: %s", p.FileID, result.Error), nil
	}

	// OCR succeeded: generate and store the embedding for this OCR text.
	s.enqueueOCREmbedding(p.FileID)

	suffix := ""
	if result.Truncated {
		suffix = " (truncated)"
	}
	return fmt.Sprintf("OCR for file %d completed: %d chars%s", p.FileID, len(result.OCRText), suffix), nil
}

// enqueueOCR enqueues image OCR or direct text extraction for the given file.
// Plain text and PDFs do not require an OCR client; image jobs still do.
func (s *Server) enqueueOCR(fileID int64) {
	if s.jobManager == nil || s.mediaService == nil {
		return
	}
	if s.ocrClient == nil {
		var mimeType string
		err := s.db.QueryRow(`SELECT mime_type FROM files WHERE id = ? AND deleted_at IS NULL`, fileID).Scan(&mimeType)
		if err != nil || !media.IsTextExtractable(mimeType) {
			return
		}
	}
	s.mediaService.EnqueueOCR(fileID)
}

// syncOCREmbeddingTask generates a vector embedding for the current OCR text
// and stores it in vss_files_ocr (rowid = file_id). The payload contains only
// {"file_id": N}; reading the text here avoids stale snapshots and keeps full
// document text out of job_runs and the jobs API.
func (s *Server) syncOCREmbeddingTask(ctx context.Context, rt *jobs.RunContext) (string, error) {
	db, payload := rt.DB, rt.Payload
	if s.llm == nil {
		return "", fmt.Errorf("ocr_embedding: no embedding client configured")
	}
	var p struct {
		FileID int64 `json:"file_id"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return "", fmt.Errorf("ocr_embedding: invalid payload: %w", err)
	}
	if p.FileID <= 0 {
		return "", fmt.Errorf("ocr_embedding: invalid file_id")
	}
	// Privacy guard: OCR text of a file attached to a high_private note is
	// not embedded by a remote endpoint.
	if s.fileContentBlockedFromClient(ctx, db, p.FileID, s.llm) {
		return fmt.Sprintf("Skipped OCR embedding for file %d: high_private note and remote embedding endpoint", p.FileID), nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var ocrText string
	err := db.QueryRowContext(ctx, `SELECT ocr_text FROM files_ocr WHERE file_id = ?`, p.FileID).Scan(&ocrText)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("load OCR text: %w", err)
	}
	if ocrText == "" {
		return fmt.Sprintf("Skipped embedding for file %d: empty OCR text", p.FileID), nil
	}

	release := llm.BeginBackendUse(s.llm)
	defer release()

	text := llm.TruncateForEmbedding(ocrText)
	vec, err := llm.GenerateEmbeddingContext(ctx, s.llm, text)
	if err != nil {
		return "", fmt.Errorf("generate OCR embedding: %w", err)
	}
	// A run canceled while the embedding was in flight must not persist the
	// late vector (plain Embedder mocks cannot be interrupted mid-call, so
	// this boundary check is what stops them).
	if err := ctx.Err(); err != nil {
		return "", err
	}
	vecJSON := llm.EmbeddingToJSON(vec)
	// Refresh atomically: the delete and the insert share one transaction so
	// a failed insert (e.g. a provider dimension mismatch) cannot leave the
	// file without its previous vector.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("begin OCR embedding refresh: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM vss_files_ocr WHERE rowid = ?`, p.FileID); err != nil {
		return "", fmt.Errorf("delete old OCR embedding: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO vss_files_ocr(rowid, ocr_embedding) VALUES (?, ?)`,
		p.FileID, vecJSON,
	); err != nil {
		return "", fmt.Errorf("insert OCR embedding: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("commit OCR embedding refresh: %w", err)
	}
	return fmt.Sprintf("Indexed OCR for file %d (%d chars)", p.FileID, len(ocrText)), nil
}

// enqueueOCREmbedding enqueues a sync_ocr_embedding job for the given file.
func (s *Server) enqueueOCREmbedding(fileID int64) {
	if s.jobManager == nil {
		return
	}
	// The _system embedding jobs (vss_index, sync_*_embedding) are only
	// registered when the embedding client AND the vec0 extension are
	// available (see registerJobs). On a VSS-less server the enqueue
	// would fail with "definition not found" for every single note/file —
	// skip silently instead of spamming the log.
	if s.llm == nil || !s.db.VSSAvailable() {
		return
	}
	payload, _ := json.Marshal(map[string]interface{}{
		"file_id": fileID,
	})
	if _, err := s.jobManager.Enqueue("_system", "sync_ocr_embedding", payload); err != nil {
		log.Printf("ocr: enqueue embedding for file %d: %v", fileID, err)
	}
}

// sttFileTask is the job task handler for STT on uploaded audio files.
// It accepts a JSON payload with "file_id" field.
func (s *Server) sttFileTask(ctx context.Context, rt *jobs.RunContext) (string, error) {
	payload := rt.Payload
	if s.sttClient == nil || s.mediaService == nil {
		return "", fmt.Errorf("stt_file: STT client or media service not configured")
	}
	var p struct {
		FileID int64 `json:"file_id"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return "", fmt.Errorf("stt_file: invalid payload: %w", err)
	}

	// Privacy guard: file content of a high_private note is not sent to a
	// remote STT backend.
	if s.fileContentBlockedFromClient(ctx, rt.DB, p.FileID, s.sttClient) {
		return fmt.Sprintf("Skipped STT for file %d: high_private note and remote STT endpoint", p.FileID), nil
	}

	if err := ctx.Err(); err != nil {
		return "", err
	}
	result, err := s.mediaService.RunSTTForFile(ctx, p.FileID, s.sttClient)
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if result == nil {
		return "", fmt.Errorf("stt_file: media service returned no result")
	}
	if result.Error != "" {
		return fmt.Sprintf("STT for file %d completed with error: %s", p.FileID, result.Error), nil
	}

	// STT succeeded: generate and store the embedding for this STT text.
	s.enqueueSTTEmbedding(p.FileID)

	truncated := ""
	if result.Truncated {
		truncated = " (truncated)"
	}
	return fmt.Sprintf("STT for file %d completed: %d chars%s", p.FileID, len(result.STTText), truncated), nil
}

// enqueueSTT enqueues an STT job for the given file ID, if it's an audio type.
func (s *Server) enqueueSTT(fileID int64) {
	if s.jobManager == nil || s.mediaService == nil || s.sttClient == nil {
		return
	}
	s.mediaService.EnqueueSTT(fileID)
}

// syncSTTEmbeddingTask generates a vector embedding for the current STT text
// and stores it in vss_files_stt (rowid = file_id). The payload contains only
// {"file_id": N}; reading the text here avoids stale snapshots and keeps full
// document text out of job_runs and the jobs API.
func (s *Server) syncSTTEmbeddingTask(ctx context.Context, rt *jobs.RunContext) (string, error) {
	db, payload := rt.DB, rt.Payload
	if s.llm == nil {
		return "", fmt.Errorf("stt_embedding: no embedding client configured")
	}
	var p struct {
		FileID int64 `json:"file_id"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return "", fmt.Errorf("stt_embedding: invalid payload: %w", err)
	}
	if p.FileID <= 0 {
		return "", fmt.Errorf("stt_embedding: invalid file_id")
	}
	// Privacy guard: STT text of a file attached to a high_private note is
	// not embedded by a remote endpoint.
	if s.fileContentBlockedFromClient(ctx, db, p.FileID, s.llm) {
		return fmt.Sprintf("Skipped STT embedding for file %d: high_private note and remote embedding endpoint", p.FileID), nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var sttText string
	err := db.QueryRowContext(ctx, `SELECT stt_text FROM files_stt WHERE file_id = ?`, p.FileID).Scan(&sttText)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("load STT text: %w", err)
	}
	if sttText == "" {
		return fmt.Sprintf("Skipped embedding for file %d: empty STT text", p.FileID), nil
	}

	release := llm.BeginBackendUse(s.llm)
	defer release()

	text := llm.TruncateForEmbedding(sttText)
	vec, err := llm.GenerateEmbeddingContext(ctx, s.llm, text)
	if err != nil {
		return "", fmt.Errorf("generate STT embedding: %w", err)
	}
	// A run canceled while the embedding was in flight must not persist the
	// late vector (plain Embedder mocks cannot be interrupted mid-call, so
	// this boundary check is what stops them).
	if err := ctx.Err(); err != nil {
		return "", err
	}
	vecJSON := llm.EmbeddingToJSON(vec)
	// Refresh atomically: the delete and the insert share one transaction so
	// a failed insert cannot leave the file without its previous vector.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("begin STT embedding refresh: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM vss_files_stt WHERE rowid = ?`, p.FileID); err != nil {
		return "", fmt.Errorf("delete old STT embedding: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO vss_files_stt(rowid, stt_embedding) VALUES (?, ?)`,
		p.FileID, vecJSON,
	); err != nil {
		return "", fmt.Errorf("insert STT embedding: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("commit STT embedding refresh: %w", err)
	}
	return fmt.Sprintf("Indexed STT for file %d (%d chars)", p.FileID, len(sttText)), nil
}

// enqueueSTTEmbedding enqueues a sync_stt_embedding job for the given file.
func (s *Server) enqueueSTTEmbedding(fileID int64) {
	if s.jobManager == nil {
		return
	}
	// The _system embedding jobs (vss_index, sync_*_embedding) are only
	// registered when the embedding client AND the vec0 extension are
	// available (see registerJobs). On a VSS-less server the enqueue
	// would fail with "definition not found" for every single note/file —
	// skip silently instead of spamming the log.
	if s.llm == nil || !s.db.VSSAvailable() {
		return
	}
	payload, _ := json.Marshal(map[string]interface{}{
		"file_id": fileID,
	})
	if _, err := s.jobManager.Enqueue("_system", "sync_stt_embedding", payload); err != nil {
		log.Printf("stt: enqueue embedding for file %d: %v", fileID, err)
	}
}

// enqueueTitleGeneration enqueues a generate_title job for the given note.
// The payload carries only the note id; the task loads the body itself.
func (s *Server) enqueueTitleGeneration(noteID int64) {
	if s.jobManager == nil || s.titleClient == nil {
		return
	}
	payload := titleGenerationJobPayload(noteID)
	if _, err := s.jobManager.Enqueue("_system", "generate_title", payload); err != nil {
		log.Printf("title: enqueue generation for note %d: %v", noteID, err)
	}
}

func (s *Server) enqueueAutoTagGeneration(noteID int64) {
	if s.jobManager == nil || s.autoTagger == nil {
		return
	}
	payload := autoTagGenerationJobPayload(noteID)
	if _, err := s.jobManager.Enqueue("_system", "generate_auto_tags", payload); err != nil {
		log.Printf("auto tags: enqueue generation for note %d: %v", noteID, err)
	}
}

func (s *Server) generateAndPersistAutoTags(ctx context.Context, db *sql.DB, noteID int64) ([]string, error) {
	if s.autoTagger == nil {
		return nil, fmt.Errorf("auto tags: no chat client configured")
	}
	release := llm.BeginBackendUse(s.autoTagger)
	defer release()
	return s.generateAndPersistAutoTagsWithActiveLease(ctx, db, noteID)
}

// loadAllKnownTagsForClient returns the global tag vocabulary for the
// auto-tag prompt. When the auto-tag client's endpoint is remote, tag names
// used ONLY by high_private notes are excluded — a private note's unique tag
// must not leak into a remote prompt — while tags shared with at least one
// non-private note stay. Local/LAN endpoints get the unfiltered vocabulary
// (loadAllKnownTags), matching the server privacy guard's semantics.
func loadAllKnownTagsForClient(ctx context.Context, db *sql.DB, client any) ([]string, error) {
	if !llm.ClientEndpointIsRemote(client) {
		return loadAllKnownTags(db)
	}
	rows, err := db.QueryContext(ctx, `
		SELECT DISTINCT t.name
		FROM tags t
		WHERE EXISTS (
			SELECT 1 FROM tags_refs tr
			JOIN notes n ON n.id = tr.note_id
			WHERE tr.tag_id = t.id AND n.high_private = 0
		)
		   OR EXISTS (
			SELECT 1 FROM auto_tags_refs atr
			JOIN notes n ON n.id = atr.note_id
			WHERE atr.tag_id = t.id AND n.high_private = 0
		)
		ORDER BY t.name
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

func (s *Server) generateAndPersistAutoTagsWithActiveLease(ctx context.Context, db *sql.DB, noteID int64) ([]string, error) {
	if s.autoTagger == nil {
		return nil, fmt.Errorf("auto tags: no chat client configured")
	}
	// Privacy guard: high_private note content never goes to a remote
	// auto-tag endpoint.
	if s.noteContentBlockedFromClient(ctx, db, noteID, s.autoTagger) {
		log.Printf("auto tags: skipping generation for high_private note %d (remote endpoint)", noteID)
		return nil, errPrivateNoteRemoteEndpoint
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var title, body string
	err := db.QueryRowContext(ctx, `
		SELECT n.title, COALESCE(u.body, '') AS body
		FROM notes n
		LEFT JOIN updates u ON u.id = (
			SELECT id FROM updates WHERE note_id = n.id ORDER BY id DESC LIMIT 1
		)
		WHERE n.id = ?
	`, noteID).Scan(&title, &body)
	if err != nil {
		return nil, err
	}

	manualTags, err := loadTags(db, noteID)
	if err != nil {
		return nil, fmt.Errorf("auto tags: load manual tags: %w", err)
	}
	if manualTags == nil {
		manualTags = []string{}
	}
	knownTags, err := loadAllKnownTagsForClient(ctx, db, s.autoTagger)
	if err != nil {
		return nil, fmt.Errorf("auto tags: load known tags: %w", err)
	}
	if knownTags == nil {
		knownTags = []string{}
	}
	if len(knownTags) > 200 {
		knownTags = knownTags[:200]
	}

	suggestion, err := llm.SuggestTagsContext(ctx, s.autoTagger, llm.AutoTagSuggestionInput{
		Title:        title,
		Body:         body,
		ExistingTags: knownTags,
		CurrentTags:  manualTags,
		MaxExisting:  8,
		MaxNew:       4,
		MaxTotal:     10,
	})
	if err != nil {
		return nil, fmt.Errorf("auto tags: suggest: %w", err)
	}
	// A run canceled while the model was thinking must not persist the late
	// suggestion (plain AutoTagger mocks cannot be interrupted mid-call, so
	// this boundary check is what stops them).
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	manualSet := make(map[string]bool, len(manualTags))
	for _, tag := range internaltags.NormalizeNames(manualTags) {
		manualSet[tag] = true
	}

	combined := append(append([]string{}, suggestion.ExistingTags...), suggestion.NewTags...)
	normalized := internaltags.NormalizeNames(combined)
	filtered := make([]string, 0, len(normalized))
	for _, tag := range normalized {
		if manualSet[tag] {
			continue
		}
		filtered = append(filtered, tag)
	}
	if len(filtered) > 10 {
		filtered = filtered[:10]
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := saveAutoTags(tx, noteID, filtered); err != nil {
		return nil, fmt.Errorf("auto tags: save: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	autoTags, err := loadAutoTags(db, noteID)
	if err != nil {
		return nil, err
	}
	if autoTags == nil {
		autoTags = []string{}
	}
	return autoTags, nil
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (s *Server) generateAutoTagsTask(ctx context.Context, rt *jobs.RunContext) (string, error) {
	db, payload := rt.DB, rt.Payload
	if s.autoTagger == nil {
		return "", fmt.Errorf("generate_auto_tags: no auto tagger configured")
	}
	var p struct {
		NoteID int64 `json:"note_id"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return "", fmt.Errorf("generate_auto_tags: invalid payload: %w", err)
	}
	if p.NoteID <= 0 {
		return "", fmt.Errorf("generate_auto_tags: missing note_id")
	}

	autoTags, err := s.generateAndPersistAutoTags(ctx, db, p.NoteID)
	if errors.Is(err, errPrivateNoteRemoteEndpoint) {
		return fmt.Sprintf("Skipped auto tags for high_private note %d (remote endpoint)", p.NoteID), nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Sprintf("Skipped auto tags for missing note %d", p.NoteID), nil
	}
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if s.llm != nil {
		s.enqueueVSSIndex(p.NoteID)
	}
	s.notifyNotesChanged("auto_tags_generated", p.NoteID)
	return fmt.Sprintf("Generated %d auto tags for note %d", len(autoTags), p.NoteID), nil
}

func (s *Server) refreshAllAutoTagsTask(ctx context.Context, rt *jobs.RunContext) (string, error) {
	db := rt.DB
	if s.autoTagger == nil {
		return "", fmt.Errorf("refresh_all_auto_tags: no auto tagger configured")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	rows, err := db.QueryContext(ctx, `SELECT id FROM notes ORDER BY id ASC`)
	if err != nil {
		return "", fmt.Errorf("refresh_all_auto_tags: list notes: %w", err)
	}
	var noteIDs []int64
	for rows.Next() {
		var noteID int64
		if err := rows.Scan(&noteID); err != nil {
			_ = rows.Close()
			return "", fmt.Errorf("refresh_all_auto_tags: scan note id: %w", err)
		}
		noteIDs = append(noteIDs, noteID)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return "", fmt.Errorf("refresh_all_auto_tags: iterate notes: %w", err)
	}
	if err := rows.Close(); err != nil {
		return "", fmt.Errorf("refresh_all_auto_tags: close note list: %w", err)
	}

	release := llm.BeginBackendUse(s.autoTagger)
	defer release()

	var total int
	var changed int
	for _, noteID := range noteIDs {
		// Stop between notes so a canceled/timed-out run does not start
		// another model call.
		if err := ctx.Err(); err != nil {
			return "", err
		}
		total++

		before, err := loadAutoTags(db, noteID)
		if err != nil {
			return "", fmt.Errorf("refresh_all_auto_tags: load existing auto tags for note %d: %w", noteID, err)
		}
		if before == nil {
			before = []string{}
		}

		after, err := s.generateAndPersistAutoTagsWithActiveLease(ctx, db, noteID)
		if errors.Is(err, errPrivateNoteRemoteEndpoint) {
			// High-private note with a remote endpoint: leave its tags alone.
			continue
		}
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("refresh_all_auto_tags: note %d: %w", noteID, err)
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if stringSlicesEqual(before, after) {
			continue
		}
		changed++
		if s.llm != nil {
			s.enqueueVSSIndex(noteID)
		}
		s.notifyNotesChanged("auto_tags_generated", noteID)
	}

	return fmt.Sprintf("Refreshed auto tags for %d notes (%d changed)", total, changed), nil
}
