package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/internal/media"
	"github.com/i5heu/MentisEterna/internal/notebody"
	internaltags "github.com/i5heu/MentisEterna/internal/tags"
)

const (
	// ingestThrottleFreeFailures is the number of wrong ingest-token attempts
	// tolerated per client IP before exponential backoff kicks in.
	ingestThrottleFreeFailures = 5
	// ingestThrottleMaxDelay caps the block window per client IP.
	ingestThrottleMaxDelay = 60 * time.Second
)

var errInvalidHighPrivate = errors.New("invalid high_private")

// parseHighPrivateFormValue parses the optional audio-ingest privacy flag.
// An omitted or empty value preserves the non-private default.
func parseHighPrivateFormValue(raw string) (bool, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false, nil
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return false, errInvalidHighPrivate
	}
	return value, nil
}

// ingestTokenEqual compares a provided ingest token against the configured
// one in constant time WITHOUT leaking the secret's length: both sides are
// hashed to fixed-size digests first, because subtle.ConstantTimeCompare
// returns immediately on a length mismatch (§3.8).
func ingestTokenEqual(provided, configured string) bool {
	if configured == "" {
		return false
	}
	providedSum := sha256.Sum256([]byte(provided))
	configuredSum := sha256.Sum256([]byte(configured))
	return subtle.ConstantTimeCompare(providedSum[:], configuredSum[:]) == 1
}

// authorizeIngest enforces the ingest bearer token with per-IP throttling
// and the length-hiding constant-time compare. It writes the error response
// itself and returns false when the request is not authorized. Callers check
// s.ingestToken != "" (the 503 "not configured" case) before calling.
func (s *Server) authorizeIngest(w http.ResponseWriter, r *http.Request) bool {
	ip := s.clientIP(r)
	if s.ingestThrottle != nil {
		if wait, ok := s.ingestThrottle.allow(ip); !ok {
			w.Header().Set("Retry-After", formatRetryAfter(wait))
			http.Error(w, "too many attempts", http.StatusTooManyRequests)
			return false
		}
	}
	if !ingestTokenEqual(extractBearerToken(r), s.ingestToken) {
		if s.ingestThrottle != nil {
			s.ingestThrottle.recordFailure(ip)
		}
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return false
	}
	if s.ingestThrottle != nil {
		s.ingestThrottle.recordSuccess(ip)
	}
	return true
}

// handleAudioIngest accepts an audio file upload over HTTP, creates a standard
// note, attaches the file, and queues a background job that runs the STT
// pipeline and appends the transcript to the note body. It is secured by a
// secret bearer token (INGEST_TOKEN env) rather than a session, so it bypasses
// the session `protected()` wrapper.
func (s *Server) handleAudioIngest(w http.ResponseWriter, r *http.Request) {
	if s.ingestToken == "" {
		http.Error(w, "audio ingest not configured", http.StatusServiceUnavailable)
		return
	}

	if !s.authorizeIngest(w, r) {
		return
	}

	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	if flag := r.PathValue("flag"); flag != "" && flag != "date" {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	if s.mediaService == nil || s.sttClient == nil {
		http.Error(w, "STT service not configured", http.StatusServiceUnavailable)
		return
	}

	s.setLongWriteDeadline(w)
	limitUploadBody(w, r, s.cfg.MaxUploadBytes)

	file, header, err := r.FormFile("file")
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, "upload exceeds configured size limit", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "missing file in form field 'file'", http.StatusBadRequest)
		return
	}
	defer func() { _ = file.Close() }()

	// Sniff the first bytes and reject non-audio uploads before any side effect.
	var sniff [512]byte
	n, _ := io.ReadFull(file, sniff[:])
	src := io.MultiReader(bytes.NewReader(sniff[:n]), file)
	mime := media.DetectMIME(sniff[:n])
	if mime == "video/webm" {
		// MediaRecorder (Chrome/Firefox) emits EBML WebM; Go's http.DetectContentType
		// labels it video/webm even when it holds only audio. The STT pipeline
		// accepts WebM audio, so normalize before the IsSTTable gate.
		mime = "audio/webm"
	}
	if !media.IsSTTable(mime) {
		http.Error(w, "file is not a supported audio type", http.StatusUnsupportedMediaType)
		return
	}

	filename := header.Filename
	if filename == "" {
		filename = "untitled"
	}

	title := strings.TrimSpace(r.FormValue("title"))
	if title == "" {
		title = titleFromFilename(filename, "Audio note")
	}

	var parentID *int64
	pidSrc := strings.TrimSpace(r.PathValue("parent_id"))
	if pidSrc == "" {
		pidSrc = strings.TrimSpace(r.FormValue("parent_id"))
	}
	if pidSrc != "" {
		pid, convErr := strconv.ParseInt(pidSrc, 10, 64)
		if convErr != nil || pid <= 0 {
			http.Error(w, "invalid parent_id", http.StatusBadRequest)
			return
		}
		parentID = &pid
	}

	highPrivate, privacyErr := parseHighPrivateFormValue(r.FormValue("high_private"))
	if privacyErr != nil {
		http.Error(w, privacyErr.Error(), http.StatusBadRequest)
		return
	}

	noteID, err := s.insertIngestNote(r.Context(), title, parentID, highPrivate)
	if err != nil {
		writeErr(w, err)
		return
	}

	datePrefix := ""
	if r.PathValue("flag") == "date" {
		datePrefix = time.Now().Format("02-01-06") // DD-MM-YY
	}

	rec, results, err := s.mediaService.CreateAttachment(r.Context(), noteID, filename, mime, src)
	if err != nil {
		writeErr(w, err)
		return
	}

	if rec.MimeType == "video/webm" {
		// createFile re-sniffs the content, and the EBML container of
		// MediaRecorder's audio-only WebM sniffs as video/webm. Correct the
		// stored record so the STT pipeline and the response treat it as audio.
		rec.MimeType = "audio/webm"
		if err := s.mediaService.UpdateFileMIMEType(r.Context(), rec.ID, rec.MimeType); err != nil {
			writeErr(w, err)
			return
		}
	}

	s.enqueueSTTToNote(rec.ID, noteID, datePrefix)

	s.writeIngestResponse(w, noteID, rec, results)
}

// writeIngestResponse builds the standard note+file response for an ingested
// upload (audio or handwritten image) and sends it as 201 Created.
func (s *Server) writeIngestResponse(w http.ResponseWriter, noteID int64, rec media.FileRecord, results []media.ReplicaResult) {
	sum, err := scanSummary(s.db.QueryRow(noteSelectSQL+` WHERE n.id = ?`, noteID))
	if err != nil {
		writeErr(w, err)
		return
	}
	note := NoteDetail{
		ID:          sum.ID,
		Title:       sum.Title,
		ParentID:    sum.ParentID,
		Type:        sum.Type,
		Pinned:      sum.Pinned,
		HighPrivate: sum.HighPrivate,
		Body:        sum.Body,
		CreatedAt:   sum.CreatedAt,
		UpdatedAt:   sum.UpdatedAt,
	}
	s.enrichDetail(&note)
	note.Attachments, _ = s.loadNoteAttachments(noteID)

	nf := media.NoteFile{
		ID:        rec.ID,
		Filename:  rec.Filename,
		MimeType:  rec.MimeType,
		SizeBytes: rec.SizeBytes,
		URL:       fmt.Sprintf("/file/%d/%d", noteID, rec.ID),
		IsImage:   media.IsImage(rec.MimeType),
		IsAudio:   media.IsAudio(rec.MimeType),
		IsVideo:   media.IsVideo(rec.MimeType),
	}

	s.notifyNotesChanged("created", noteID)
	writeJSON(w, http.StatusCreated, map[string]interface{}{"note": note, "file": nf, "results": results})
}

// handleIngestToken exposes the ingest bearer token to an authenticated browser
// session so the in-app audio recorder can POST to /ingest/audio. A session can
// already create notes and upload files, so this adds no capability.
func (s *Server) handleIngestToken(w http.ResponseWriter, r *http.Request) {
	if s.ingestToken == "" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "audio ingest not configured"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"token": s.ingestToken})
}

// handleHandwrittenIngest accepts a handwritten-note image upload over HTTP,
// creates a standard note, attaches the image, and queues a background job
// that runs the OCR pipeline and appends the recognized text to the note body.
// It is secured by the same secret bearer token (INGEST_TOKEN env) as
// /ingest/audio, bypassing the session `protected()` wrapper.
func (s *Server) handleHandwrittenIngest(w http.ResponseWriter, r *http.Request) {
	if s.ingestToken == "" {
		http.Error(w, "handwritten ingest not configured", http.StatusServiceUnavailable)
		return
	}

	if !s.authorizeIngest(w, r) {
		return
	}

	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	if flag := r.PathValue("flag"); flag != "" && flag != "date" {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	if s.mediaService == nil || s.ocrClient == nil {
		http.Error(w, "OCR service not configured", http.StatusServiceUnavailable)
		return
	}

	s.setLongWriteDeadline(w)
	limitUploadBody(w, r, s.cfg.MaxUploadBytes)

	file, header, err := r.FormFile("file")
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, "upload exceeds configured size limit", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "missing file in form field 'file'", http.StatusBadRequest)
		return
	}
	defer func() { _ = file.Close() }()

	// Sniff the first bytes and reject non-image uploads before any side effect.
	var sniff [512]byte
	n, _ := io.ReadFull(file, sniff[:])
	src := io.MultiReader(bytes.NewReader(sniff[:n]), file)
	mime := media.DetectMIME(sniff[:n])
	if !media.IsOCRable(mime) {
		http.Error(w, "file is not a supported image type", http.StatusUnsupportedMediaType)
		return
	}

	filename := header.Filename
	if filename == "" {
		filename = "untitled"
	}

	title := strings.TrimSpace(r.FormValue("title"))
	if title == "" {
		title = titleFromFilename(filename, "Handwritten note")
	}

	var parentID *int64
	pidSrc := strings.TrimSpace(r.PathValue("parent_id"))
	if pidSrc == "" {
		pidSrc = strings.TrimSpace(r.FormValue("parent_id"))
	}
	if pidSrc != "" {
		pid, convErr := strconv.ParseInt(pidSrc, 10, 64)
		if convErr != nil || pid <= 0 {
			http.Error(w, "invalid parent_id", http.StatusBadRequest)
			return
		}
		parentID = &pid
	}

	noteID, err := s.insertIngestNote(r.Context(), title, parentID, false)
	if err != nil {
		writeErr(w, err)
		return
	}

	datePrefix := ""
	if r.PathValue("flag") == "date" {
		datePrefix = time.Now().Format("02-01-06") // DD-MM-YY
	}

	rec, results, err := s.mediaService.CreateAttachment(r.Context(), noteID, filename, mime, src)
	if err != nil {
		writeErr(w, err)
		return
	}

	s.enqueueOCRToNote(rec.ID, noteID, datePrefix)

	s.writeIngestResponse(w, noteID, rec, results)
}

// audioNoteTag is the manual tag forced onto every ingested audio note after a
// successful STT transcription. It is stored as a manual tag (tags_refs) so it
// survives auto-tag regeneration.
const audioNoteTag = "audio-note"

// handwrittenNoteTag is the manual tag forced onto every ingested handwritten
// note after a successful OCR run. It is stored as a manual tag (tags_refs) so
// it survives auto-tag regeneration.
const handwrittenNoteTag = "handwritten-note"

// titleFromFilename derives a human-readable note title from an uploaded
// file's name (e.g. "recording.m4a" → "recording"), falling back to the given
// label when the name has no usable stem.
func titleFromFilename(filename, fallback string) string {
	base := filepath.Base(filename)
	if ext := filepath.Ext(base); ext != "" {
		base = strings.TrimSuffix(base, ext)
	}
	base = strings.TrimSpace(base)
	if base == "" {
		return fallback
	}
	return base
}

// insertIngestNote creates a standard note with an empty body update inside a
// transaction. It mirrors createNote's inserts only (no tags, no custom data).
// highPrivate is stored with the note so privacy guards apply before any
// attachment processing or background transcription starts.
func (s *Server) insertIngestNote(ctx context.Context, title string, parentID *int64, highPrivate bool) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.Exec(`INSERT INTO notes (title, parent_id, type, high_private) VALUES (?, ?, 'standard', ?)`, title, parentID, highPrivate)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if err := notebody.Insert(ctx, tx, id, ""); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}

// enqueueSTTToNote enqueues an stt_to_note job for the given file, threading the
// destination note ID so the transcript can be appended to the note body.
// datePrefix, when non-empty (DD-MM-YY), is prepended to the generated title.
func (s *Server) enqueueSTTToNote(fileID, noteID int64, datePrefix string) {
	if s.jobManager == nil || s.mediaService == nil || s.sttClient == nil {
		return
	}
	payload, _ := json.Marshal(map[string]interface{}{"file_id": fileID, "note_id": noteID, "date_prefix": datePrefix})
	if _, err := s.jobManager.Enqueue("_media", "stt_to_note", payload); err != nil {
		log.Printf("stt_to_note: enqueue file %d: %v", fileID, err)
	}
}

// enqueueOCRToNote enqueues an ocr_to_note job for the given file, threading
// the destination note ID so the recognized text can be appended to the note
// body. datePrefix, when non-empty (DD-MM-YY), is prepended to the generated
// title.
func (s *Server) enqueueOCRToNote(fileID, noteID int64, datePrefix string) {
	if s.jobManager == nil || s.mediaService == nil || s.ocrClient == nil {
		return
	}
	payload, _ := json.Marshal(map[string]interface{}{"file_id": fileID, "note_id": noteID, "date_prefix": datePrefix})
	if _, err := s.jobManager.Enqueue("_media", "ocr_to_note", payload); err != nil {
		log.Printf("ocr_to_note: enqueue file %d: %v", fileID, err)
	}
}

// appendNoteTextContext appends an STT transcript or OCR result as a new body
// revision and refreshes the search index. Empty text is a no-op.
func (s *Server) appendNoteTextContext(ctx context.Context, noteID int64, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if err := notebody.Append(ctx, s.db, noteID, text); err != nil {
		return err
	}
	s.enqueueVSSIndex(noteID)
	s.notifyNotesChanged("updated", noteID)
	return nil
}

// errIngestNoteMissing signals that post-ingest enrichment found the note no
// longer exists; ingest tasks treat it as a benign early return.
var errIngestNoteMissing = errors.New("ingest: note missing")

// finalizeIngestNote runs the enrichment shared by audio and handwritten
// ingest once the transcript/OCR text is persisted: LLM title generation (with
// optional DD-MM-YY date prefix), auto tags, and a forced manual tag marking
// the ingest source. Enrichment failures are logged, not fatal — the body text
// is already saved. It returns errIngestNoteMissing when the note is gone.
func (s *Server) finalizeIngestNote(ctx context.Context, db *sql.DB, noteID int64, bodyText, datePrefix, forcedTag string) error {
	// Title: the model sees the recognized text; the date prefix, when
	// requested, is prepended to the generated title.
	if s.titleClient != nil {
		generated, err := s.generateTitleForNoteContext(ctx, db, noteID, bodyText)
		if err != nil {
			log.Printf("ingest: title generation for note %d: %v", noteID, err)
		} else if generated != "" && datePrefix != "" {
			prefixed := datePrefix + ": " + generated
			if _, err := db.ExecContext(ctx, `UPDATE notes SET title = ? WHERE id = ?`, prefixed, noteID); err != nil {
				log.Printf("ingest: date-prefix title for note %d: %v", noteID, err)
			} else {
				s.enqueueVSSIndex(noteID)
				s.notifyNotesChanged("title_generated", noteID)
			}
		}
	}

	// Auto tags: the model now sees the generated title. Failures are logged,
	// not fatal — the body text is already persisted.
	if s.autoTagger != nil {
		if _, err := s.generateAndPersistAutoTags(ctx, db, noteID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errIngestNoteMissing
			}
			log.Printf("ingest: auto tags for note %d: %v", noteID, err)
		}
	}

	// Force the ingest-source manual tag (merge so any user-added manual tags
	// are kept).
	manualTags, err := loadTags(db, noteID)
	if err != nil {
		return fmt.Errorf("ingest: load tags: %w", err)
	}
	forced := internaltags.NormalizeNames(append(manualTags, forcedTag))
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := saveTags(tx, noteID, forced); err != nil {
		return fmt.Errorf("ingest: save tags: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if s.llm != nil {
		s.enqueueVSSIndex(noteID)
	}
	s.notifyNotesChanged("auto_tags_generated", noteID)
	return nil
}

// ingestSTTToNoteTask is the background job handler for an ingested audio file:
// it runs the existing STT pipeline and appends the resulting transcript to the
// note body. It mirrors sttFileTask semantics (including the no-retry error
// handling) with the extra note-body append.
func (s *Server) ingestSTTToNoteTask(ctx context.Context, rt *jobs.RunContext) (string, error) {
	db, payload := rt.DB, rt.Payload
	if s.sttClient == nil || s.mediaService == nil {
		return "", fmt.Errorf("stt_to_note: STT client or media service not configured")
	}
	var p struct {
		FileID     int64  `json:"file_id"`
		NoteID     int64  `json:"note_id"`
		DatePrefix string `json:"date_prefix"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return "", fmt.Errorf("stt_to_note: invalid payload: %w", err)
	}

	// Privacy guard: file content of a high_private note is not sent to a
	// remote STT backend (mirrors sttFileTask).
	if s.fileContentBlockedFromClient(ctx, db, p.FileID, s.sttClient) {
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
		return "", fmt.Errorf("stt_to_note: media service returned no result")
	}
	if result.Error != "" {
		return fmt.Sprintf("STT for file %d completed with error: %s", p.FileID, result.Error), nil
	}

	if err := s.appendNoteTextContext(ctx, p.NoteID, result.STTText); err != nil {
		return "", fmt.Errorf("stt_to_note: append to note %d: %w", p.NoteID, err)
	}
	s.enqueueSTTEmbedding(p.FileID)

	if err := s.finalizeIngestNote(ctx, db, p.NoteID, result.STTText, p.DatePrefix, audioNoteTag); err != nil {
		if errors.Is(err, errIngestNoteMissing) {
			return fmt.Sprintf("Skipped auto tags for missing note %d", p.NoteID), nil
		}
		return "", fmt.Errorf("stt_to_note: finalize note %d: %w", p.NoteID, err)
	}

	truncated := ""
	if result.Truncated {
		truncated = " (truncated)"
	}
	return fmt.Sprintf("STT for file %d appended to note %d: %d chars%s", p.FileID, p.NoteID, len(result.STTText), truncated), nil
}

// ingestOCRToNoteTask is the background job handler for an ingested
// handwritten-note image: it runs the existing OCR pipeline and appends the
// recognized text to the note body. It mirrors ocrFileTask semantics
// (including the no-retry error handling) with the extra note-body append.
func (s *Server) ingestOCRToNoteTask(ctx context.Context, rt *jobs.RunContext) (string, error) {
	db, payload := rt.DB, rt.Payload
	if s.ocrClient == nil || s.mediaService == nil {
		return "", fmt.Errorf("ocr_to_note: OCR client or media service not configured")
	}
	var p struct {
		FileID     int64  `json:"file_id"`
		NoteID     int64  `json:"note_id"`
		DatePrefix string `json:"date_prefix"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return "", fmt.Errorf("ocr_to_note: invalid payload: %w", err)
	}

	// Privacy guard: file content of a high_private note is not sent to a
	// remote OCR backend (mirrors ocrFileTask).
	if s.fileContentBlockedFromClient(ctx, db, p.FileID, s.ocrClient) {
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
		return "", fmt.Errorf("ocr_to_note: media service returned no result")
	}
	if result.Error != "" {
		return fmt.Sprintf("OCR for file %d completed with error: %s", p.FileID, result.Error), nil
	}

	if err := s.appendNoteTextContext(ctx, p.NoteID, result.OCRText); err != nil {
		return "", fmt.Errorf("ocr_to_note: append to note %d: %w", p.NoteID, err)
	}
	s.enqueueOCREmbedding(p.FileID)

	if err := s.finalizeIngestNote(ctx, db, p.NoteID, result.OCRText, p.DatePrefix, handwrittenNoteTag); err != nil {
		if errors.Is(err, errIngestNoteMissing) {
			return fmt.Sprintf("Skipped auto tags for missing note %d", p.NoteID), nil
		}
		return "", fmt.Errorf("ocr_to_note: finalize note %d: %w", p.NoteID, err)
	}

	suffix := ""
	if result.Truncated {
		suffix = " (truncated)"
	}
	return fmt.Sprintf("OCR for file %d appended to note %d: %d chars%s", p.FileID, p.NoteID, len(result.OCRText), suffix), nil
}
