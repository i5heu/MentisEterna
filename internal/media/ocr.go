package media

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"time"

	"github.com/i5heu/MentisEterna/internal/llm"
)

// OCRResult holds the result of an OCR operation on a file.
type OCRResult struct {
	FileID    int64  `json:"file_id"`
	OCRText   string `json:"ocr_text"`
	Model     string `json:"model"`
	Error     string `json:"error,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// imageMIMETypes is the set of MIME types for which OCR is attempted.
var imageMIMETypes = map[string]bool{
	"image/jpeg":    true,
	"image/png":     true,
	"image/gif":     true,
	"image/webp":    true,
	"image/bmp":     true,
	"image/tiff":    true,
	"image/svg+xml": true,
}

// IsOCRable returns true if the given MIME type is an image that can be OCR'd.
func IsOCRable(mimeType string) bool {
	return imageMIMETypes[mimeType]
}

// OCRMIMETypeList returns the image MIME types as a single-quoted,
// comma-separated SQL IN-list.
func OCRMIMETypeList() string {
	return "'image/jpeg','image/png','image/gif','image/webp','image/bmp','image/tiff','image/svg+xml'"
}

// RunOCRForFile runs OCR on an image or extracts text directly from a
// supported plain-text/PDF file. It decrypts the file and stores the resulting
// text in files_ocr, which also feeds the attachment search indexes.
func (s *Service) RunOCRForFile(ctx context.Context, fileID int64, ocrClient llm.OCRer) (*OCRResult, error) {
	// Load file record to check MIME type and get keys.
	rec, err := s.loadFileRecord(fileID)
	if err != nil {
		return nil, fmt.Errorf("ocr: load file %d: %w", fileID, err)
	}

	directText := IsTextExtractable(rec.MimeType)
	model := "GLM-OCR-GGUF"
	if directText {
		model = "plain-text"
		if rec.MimeType == "application/pdf" {
			model = "pdf-text"
		}
	} else if oc, ok := ocrClient.(*llm.OCRClient); ok {
		model = oc.Model
	}

	if !IsOCRable(rec.MimeType) && !directText {
		return &OCRResult{
			FileID:  fileID,
			OCRText: "",
			Model:   model,
			Error:   fmt.Sprintf("unsupported MIME type for OCR: %s", rec.MimeType),
		}, nil
	}
	if directText {
		return s.runDirectTextExtraction(ctx, rec, model)
	}

	// Decrypt file to memory
	var plainBuf bytes.Buffer
	ctReader, cacheErr := s.Cache.Open(fileID, rec.CiphertextSHA256)
	if cacheErr == nil {
		defer func() { _ = ctReader.Close() }()
		if err := DecryptToWriter(ctx, ctReader, &plainBuf, rec.AESKey, rec.AESNonce); err != nil {
			return s.saveOCRError(fileID, model, fmt.Errorf("ocr: decrypt cache: %w", err))
		}
	} else {
		// Cache miss: fetch from a replica
		fetched := false
		for _, ep := range s.Config.Endpoints {
			body, fetchErr := s.Store.Get(ctx, ep, rec.StorageKey)
			if fetchErr != nil {
				continue
			}
			ctData, readErr := io.ReadAll(body)
			_ = body.Close()
			if readErr != nil {
				continue
			}
			if err := DecryptToWriter(ctx, bytes.NewReader(ctData), &plainBuf, rec.AESKey, rec.AESNonce); err != nil {
				continue
			}
			// Cache for future use
			if cacheErr := s.Cache.Put(fileID, rec.CiphertextSHA256, bytes.NewReader(ctData)); cacheErr != nil {
				log.Printf("media/ocr: cache put file %d: %v", fileID, cacheErr)
			}
			fetched = true
			break
		}
		if !fetched {
			return s.saveOCRError(fileID, model, fmt.Errorf("ocr: file %d unavailable from any replica", fileID))
		}
	}

	if ocrClient == nil {
		return nil, fmt.Errorf("ocr: client not configured")
	}

	// Send to OCR model
	release := llm.BeginBackendUse(ocrClient)
	defer release()
	ocrText, err := ocrClient.RunOCR(plainBuf.Bytes())
	if err != nil {
		return s.saveOCRError(fileID, model, fmt.Errorf("ocr: model error: %w", err))
	}

	// Store successful result
	return s.saveOCRResult(fileID, ocrText, model)
}

// runDirectTextExtraction keeps direct-text input off the heap: plain text is
// parsed as a stream and PDFs are decrypted to a temporary ReaderAt file.
func (s *Service) runDirectTextExtraction(ctx context.Context, rec FileRecord, model string) (*OCRResult, error) {
	var text string
	var truncated bool
	var err error
	if rec.MimeType == "application/pdf" {
		text, truncated, err = s.extractPDFFile(ctx, rec)
	} else {
		text, truncated, err = s.extractPlainFile(ctx, rec)
	}
	if err != nil {
		return s.saveOCRError(rec.ID, model, fmt.Errorf("text extraction: %w", err))
	}
	result, err := s.saveOCRResult(rec.ID, text, model)
	if result != nil {
		result.Truncated = truncated
	}
	return result, err
}

func (s *Service) extractPlainFile(ctx context.Context, rec FileRecord) (string, bool, error) {
	reader, writer := io.Pipe()
	readResult := make(chan error, 1)
	go func() {
		_, err := s.ReadFile(ctx, rec.ID, writer)
		_ = writer.CloseWithError(err)
		readResult <- err
	}()

	text, truncated, extractErr := extractPlainTextStream(reader, MaxExtractedTextBytes)
	_ = reader.CloseWithError(extractErr)
	readErr := <-readResult
	if readErr != nil {
		return "", false, fmt.Errorf("read file: %w", readErr)
	}
	if extractErr != nil {
		return "", false, extractErr
	}
	return text, truncated, nil
}

func (s *Service) extractPDFFile(ctx context.Context, rec FileRecord) (string, bool, error) {
	tmp, err := os.CreateTemp("", "mentis-ocr-pdf-*")
	if err != nil {
		return "", false, fmt.Errorf("create PDF temp file: %w", err)
	}
	path := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(path)
	}()
	if _, err := s.ReadFile(ctx, rec.ID, tmp); err != nil {
		return "", false, fmt.Errorf("read file: %w", err)
	}
	info, err := tmp.Stat()
	if err != nil {
		return "", false, fmt.Errorf("stat PDF temp file: %w", err)
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return "", false, fmt.Errorf("seek PDF temp file: %w", err)
	}
	return extractPDFSearchTextReader(tmp, info.Size(), MaxExtractedTextBytes)
}

// saveOCRResult stores a successful OCR result in the database.
func (s *Service) saveOCRResult(fileID int64, ocrText, model string) (*OCRResult, error) {
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	// Use INSERT OR REPLACE to handle re-OCR scenarios
	_, err := s.DB.Exec(`
		INSERT INTO files_ocr (file_id, ocr_text, model, error, created_at, updated_at)
		VALUES (?, ?, ?, NULL, ?, ?)
		ON CONFLICT(file_id) DO UPDATE SET
			ocr_text = excluded.ocr_text,
			model = excluded.model,
			error = NULL,
			updated_at = excluded.updated_at
	`, fileID, ocrText, model, now, now)
	if err != nil {
		return nil, fmt.Errorf("ocr: save result: %w", err)
	}

	return &OCRResult{
		FileID:  fileID,
		OCRText: ocrText,
		Model:   model,
	}, nil
}

// saveOCRError stores an OCR error without discarding any last good text.
// The error remains visible to reindex retries while search can still use the
// previous successful extraction.
func (s *Service) saveOCRError(fileID int64, model string, err error) (*OCRResult, error) {
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	errStr := err.Error()
	_, dbErr := s.DB.Exec(`
		INSERT INTO files_ocr (file_id, ocr_text, model, error, created_at, updated_at)
		VALUES (?, '', ?, ?, ?, ?)
		ON CONFLICT(file_id) DO UPDATE SET
			model = excluded.model,
			error = excluded.error,
			updated_at = excluded.updated_at
	`, fileID, model, errStr, now, now)
	if dbErr != nil {
		log.Printf("ocr: failed to save error for file %d: %v", fileID, dbErr)
	}
	return &OCRResult{
		FileID: fileID,
		Model:  model,
		Error:  errStr,
	}, nil
}

// GetOCRResult retrieves the OCR result for a file from the database.
func (s *Service) GetOCRResult(fileID int64) (*OCRResult, error) {
	var result OCRResult
	var ocrText, model, errStr sql.NullString
	err := s.DB.QueryRow(`
		SELECT file_id, ocr_text, model, error FROM files_ocr WHERE file_id = ?
	`, fileID).Scan(&result.FileID, &ocrText, &model, &errStr)
	if err != nil {
		return nil, err
	}
	if ocrText.Valid {
		result.OCRText = ocrText.String
	}
	if model.Valid {
		result.Model = model.String
	}
	if errStr.Valid {
		result.Error = errStr.String
	}
	return &result, nil
}

// GetOCRTextForNoteFiles returns the concatenated OCR text for all files
// referenced by a note (both attachments and inline refs).
func (s *Service) GetOCRTextForNoteFiles(noteID int64) (string, error) {
	rows, err := s.DB.Query(`
		SELECT COALESCE(fo.ocr_text, '')
		FROM files_ocr fo
		JOIN files_refs fr ON fr.file_id = fo.file_id
		WHERE fr.note_id = ? AND fo.ocr_text != ''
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

// FindNoteIDsByFileID returns all note IDs that reference the given file.
func (s *Service) FindNoteIDsByFileID(fileID int64) ([]int64, error) {
	rows, err := s.DB.Query(`
		SELECT note_id FROM files_refs WHERE file_id = ?
		UNION
		SELECT original_note_id FROM files WHERE id = ? AND original_note_id IS NOT NULL
	`, fileID, fileID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// EnqueueOCR enqueues an image OCR or direct text-extraction job for a file.
func (s *Service) EnqueueOCR(fileID int64) {
	if s.EnqueueFunc == nil {
		return
	}
	payload := []byte(fmt.Sprintf(`{"file_id":%d}`, fileID))
	if _, err := s.EnqueueFunc("_media", "ocr_file", payload); err != nil {
		log.Printf("media/ocr: enqueue OCR for file %d: %v", fileID, err)
	}
}
