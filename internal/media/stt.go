package media

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/i5heu/MentisEterna/internal/llm"
)

// STTResult holds the result of an STT operation on a file.
type STTResult struct {
	FileID    int64  `json:"file_id"`
	STTText   string `json:"stt_text"`
	Model     string `json:"model"`
	Error     string `json:"error,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// audioMIMETypeList is the canonical, ordered list of MIME types for which STT
// is attempted. audioMIMETypes derives from it, and STTMIMETypeList() renders
// it as a SQL IN-list so maintenance queries (e.g. the reindex handlers) can
// never drift from the set of files STT actually runs on.
var audioMIMETypeList = []string{
	"audio/mpeg",
	"audio/mp3",
	"audio/wav",
	"audio/wave",
	"audio/x-wav",
	"audio/ogg",
	"audio/mp4",
	"audio/m4a",
	"audio/webm",
	"audio/flac",
	"audio/aac",
}

// audioMIMETypes is the set of MIME types for which STT is attempted.
var audioMIMETypes = func() map[string]bool {
	m := make(map[string]bool, len(audioMIMETypeList))
	for _, t := range audioMIMETypeList {
		m[t] = true
	}
	return m
}()

// IsSTTable returns true if the given MIME type is an audio file that can be transcribed.
func IsSTTable(mimeType string) bool {
	return audioMIMETypes[mimeType]
}

// STTMIMETypeList returns the MIME types STT is attempted for as a
// single-quoted, comma-separated SQL IN-list for `WHERE mime_type IN (...)`.
func STTMIMETypeList() string {
	return "'" + strings.Join(audioMIMETypeList, "','") + "'"
}

// RunSTTForFile runs STT on a file. It decrypts the file, sends the plaintext
// audio to the STT model, and stores the result in files_stt.
func (s *Service) RunSTTForFile(ctx context.Context, fileID int64, sttClient llm.STTer) (*STTResult, error) {
	// Serialize STT per file: at most one in-flight transcription per file,
	// regardless of which job name enqueued it. The buffered channel is a
	// semaphore whose acquisition can be abandoned when the job is canceled.
	// Entries live for the process lifetime (bounded by file count).
	lockIface, _ := s.sttLocks.LoadOrStore(fileID, make(chan struct{}, 1))
	lock := lockIface.(chan struct{})
	select {
	case lock <- struct{}{}:
		defer func() { <-lock }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Load file record to check MIME type and get keys.
	rec, err := s.loadFileRecord(fileID)
	if err != nil {
		return nil, fmt.Errorf("stt: load file %d: %w", fileID, err)
	}

	model := "vibevoice-cpp-asr"
	if sc, ok := sttClient.(*llm.STTClient); ok {
		model = sc.Model
	}

	// Check if this is an audio type that can be transcribed.
	if !IsSTTable(rec.MimeType) {
		return &STTResult{
			FileID:  fileID,
			STTText: "",
			Model:   model,
			Error:   fmt.Sprintf("unsupported MIME type for STT: %s", rec.MimeType),
		}, nil
	}

	if sttClient == nil {
		return nil, fmt.Errorf("stt: client not configured")
	}
	tmp, cleanup, err := s.openPlaintextTemp(ctx, fileID, "mentis-stt-input-*")
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return s.saveSTTError(fileID, model, fmt.Errorf("stt: read file: %w", err))
	}
	defer cleanup()

	// Send to STT model. The lease must span the ENTIRE transcription
	// sequence — every chunk request plus the whole-file fallback: holding
	// the lease here keeps the model loaded between chunk requests and
	// retry attempts (retries happen inside the client's single http.Do
	// gate transport). The idle-stop fires only after the final request
	// releases the lease.
	release := llm.BeginBackendUse(sttClient)
	defer release()
	sttText, truncated, err := s.transcribeOpenFile(ctx, sttClient, tmp, rec.Filename, fileID)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil {
		return s.saveSTTError(fileID, model, fmt.Errorf("stt: model error: %w", err))
	}

	// Store successful result.
	result, err := s.saveSTTResult(fileID, sttText, model)
	if result != nil {
		result.Truncated = result.Truncated || truncated
	}
	return result, err
}

// transcribeOpenFile transcribes a decrypted temporary file. Long audio uses
// bounded ffmpeg chunks; only the whole-file fallback has a source-size cap.
func (s *Service) transcribeOpenFile(ctx context.Context, sttClient llm.STTer, tmp *os.File, filename string, fileID int64) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	if sttChunkAvailable() {
		chunkDir, err := os.MkdirTemp("", "mentis-stt-chunks-*")
		if err == nil {
			text, truncated, chunkErr := s.transcribeChunkedPath(ctx, sttClient, tmp.Name(), chunkDir)
			_ = os.RemoveAll(chunkDir)
			if ctxErr := ctx.Err(); ctxErr != nil {
				return "", false, ctxErr
			}
			if chunkErr == nil {
				return text, truncated, nil
			}
			log.Printf("media/stt: chunked transcription for file %d failed (%v); falling back to whole-file", fileID, chunkErr)
		} else {
			log.Printf("media/stt: create chunk directory for file %d failed (%v); falling back to whole-file", fileID, err)
		}
	}

	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	info, err := tmp.Stat()
	if err != nil {
		return "", false, fmt.Errorf("stt: stat whole-file audio: %w", err)
	}
	if err := checkPlaintextSize(info.Size(), MaxSTTWholeFileBytes, "STT whole-file audio"); err != nil {
		return "", false, fmt.Errorf("stt: %w (install ffmpeg for chunked transcription)", err)
	}
	data, err := readPlaintextPrefix(tmp, MaxSTTWholeFileBytes, "STT whole-file audio")
	if err != nil {
		return "", false, fmt.Errorf("stt: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	text, err := llm.RunSTTWithContext(ctx, sttClient, data, filename)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", false, ctxErr
	}
	if err != nil {
		return "", false, fmt.Errorf("stt: model error: %w", err)
	}
	return text, false, nil
}

// transcribeFile runs STT on plaintext audio, preferring ffmpeg chunking when
// available. Any chunking failure falls back to a bounded whole-file request.
func (s *Service) transcribeFile(ctx context.Context, sttClient llm.STTer, data []byte, filename string, fileID int64) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if sttChunkAvailable() {
		text, err := s.transcribeChunked(ctx, sttClient, data, filename)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", ctxErr
		}
		if err == nil {
			return text, nil
		}
		log.Printf("media/stt: chunked transcription for file %d failed (%v); falling back to whole-file", fileID, err)
	}
	if err := checkPlaintextSize(int64(len(data)), MaxSTTWholeFileBytes, "STT whole-file audio"); err != nil {
		return "", fmt.Errorf("stt: %w (install ffmpeg for chunked transcription)", err)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	text, err := llm.RunSTTWithContext(ctx, sttClient, data, filename)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", ctxErr
	}
	if err != nil {
		return "", fmt.Errorf("stt: model error: %w", err)
	}
	return text, nil
}

// transcribeChunked is the byte-slice compatibility wrapper used by existing
// callers and tests. Production runs from the decrypted temporary file.
func (s *Service) transcribeChunked(ctx context.Context, sttClient llm.STTer, data []byte, filename string) (string, error) {
	tmp, err := os.MkdirTemp("", "mentis-stt-*")
	if err != nil {
		return "", fmt.Errorf("stt: temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	// The extension comes from a client-controlled filename: sanitize it
	// (llm.SafeAudioExt) before using it in a temp-file path — a raw ext
	// could carry control characters or path tricks.
	srcPath := filepath.Join(tmp, "input"+llm.SafeAudioExt(filename, "")) // ext may be ""; ffmpeg probes content
	if err := os.WriteFile(srcPath, data, 0o600); err != nil {
		return "", fmt.Errorf("stt: write temp input: %w", err)
	}
	text, _, err := s.transcribeChunkedPath(ctx, sttClient, srcPath, tmp)
	return text, err
}

// transcribeChunkedPath cuts overlapping 30-second mono 16 kHz 16-bit WAV
// chunks and bounds every chunk read and the merged transcript.
func (s *Service) transcribeChunkedPath(ctx context.Context, sttClient llm.STTer, srcPath, tmp string) (string, bool, error) {
	dur, err := probeAudioDuration(ctx, srcPath)
	if err != nil {
		return "", false, err
	}

	merger := sttTranscriptMerger{maxBytes: MaxExtractedTextBytes}
	for i := 0; ; i++ {
		if err := ctx.Err(); err != nil {
			return "", false, err
		}
		// Hard iteration cap: each iteration spawns an ffmpeg exec plus one
		// STT request, so an unbounded loop is a cost/CPU denial of service
		// even with a plausible duration. 2000 chunks ≈ 15 hours of audio —
		// far beyond any personal recording.
		if i >= maxSTTChunkIterations {
			return "", false, fmt.Errorf("stt: chunk count exceeds the %d iteration cap (duration %.1fs)", maxSTTChunkIterations, dur)
		}
		w, ok := sttChunkWindowAt(dur, i)
		if !ok {
			break
		}
		outPath := filepath.Join(tmp, fmt.Sprintf("chunk_%03d.wav", i))
		if err := cutAudioChunk(ctx, srcPath, outPath, w.Start, w.Length); err != nil {
			return "", false, err
		}
		chunkBytes, readErr := readPlaintextPathPrefix(outPath, MaxSTTChunkBytes, "STT chunk")
		_ = os.Remove(outPath)
		if readErr != nil {
			return "", false, fmt.Errorf("stt: read chunk %d: %w", i, readErr)
		}
		text, err := llm.RunSTTWithContext(ctx, sttClient, chunkBytes, filepath.Base(outPath))
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", false, ctxErr
		}
		if err != nil {
			return "", false, fmt.Errorf("stt: chunk %d: %w", i, err)
		}
		merger.Add(text)
		if merger.truncated {
			break
		}
	}
	text, truncated := merger.Text()
	return text, truncated, nil
}

// saveSTTResult stores a successful STT result in the database.
func (s *Service) saveSTTResult(fileID int64, sttText, model string) (*STTResult, error) {
	sttText, truncated := capExtractedText(sttText, MaxExtractedTextBytes)
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	_, err := s.DB.Exec(`
		INSERT INTO files_stt (file_id, stt_text, model, error, created_at, updated_at)
		VALUES (?, ?, ?, NULL, ?, ?)
		ON CONFLICT(file_id) DO UPDATE SET
			stt_text = excluded.stt_text,
			model = excluded.model,
			error = NULL,
			updated_at = excluded.updated_at
	`, fileID, sttText, model, now, now)
	if err != nil {
		return nil, fmt.Errorf("stt: save result: %w", err)
	}

	return &STTResult{
		FileID:    fileID,
		STTText:   sttText,
		Model:     model,
		Truncated: truncated,
	}, nil
}

// saveSTTError stores an STT error without discarding any last good text.
// The error remains visible to reindex retries while search can still use the
// previous successful transcription.
func (s *Service) saveSTTError(fileID int64, model string, err error) (*STTResult, error) {
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	errStr := err.Error()
	_, dbErr := s.DB.Exec(`
		INSERT INTO files_stt (file_id, stt_text, model, error, created_at, updated_at)
		VALUES (?, '', ?, ?, ?, ?)
		ON CONFLICT(file_id) DO UPDATE SET
			model = excluded.model,
			error = excluded.error,
			updated_at = excluded.updated_at
	`, fileID, model, errStr, now, now)
	if dbErr != nil {
		log.Printf("stt: failed to save error for file %d: %v", fileID, dbErr)
	}
	return &STTResult{
		FileID: fileID,
		Model:  model,
		Error:  errStr,
	}, nil
}

// GetSTTResult retrieves the STT result for a file from the database.
func (s *Service) GetSTTResult(fileID int64) (*STTResult, error) {
	var result STTResult
	var sttText, model, errStr sql.NullString
	err := s.DB.QueryRow(`
		SELECT file_id, stt_text, model, error FROM files_stt WHERE file_id = ?
	`, fileID).Scan(&result.FileID, &sttText, &model, &errStr)
	if err != nil {
		return nil, err
	}
	if sttText.Valid {
		result.STTText = sttText.String
	}
	if model.Valid {
		result.Model = model.String
	}
	if errStr.Valid {
		result.Error = errStr.String
	}
	return &result, nil
}

// GetSTTTextForNoteFiles returns the concatenated STT text for all files
// referenced by a note (both attachments and inline refs).
func (s *Service) GetSTTTextForNoteFiles(noteID int64) (string, error) {
	rows, err := s.DB.Query(`
		SELECT COALESCE(fs.stt_text, '')
		FROM files_stt fs
		JOIN files_refs fr ON fr.file_id = fs.file_id
		WHERE fr.note_id = ? AND fs.stt_text != ''
	`, noteID)
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }()

	var parts []string
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			return "", err
		}
		if text != "" {
			parts = append(parts, text)
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}

	if len(parts) == 0 {
		return "", nil
	}
	return strings.Join(parts, "\n"), nil
}

// EnqueueSTT enqueues an STT job for a given file ID, if it's an audio file.
func (s *Service) EnqueueSTT(fileID int64) {
	if s.EnqueueFunc == nil {
		return
	}
	payload := []byte(fmt.Sprintf(`{"file_id":%d}`, fileID))
	if _, err := s.EnqueueFunc("_media", "stt_file", payload); err != nil {
		log.Printf("media/stt: enqueue STT for file %d: %v", fileID, err)
	}
}
