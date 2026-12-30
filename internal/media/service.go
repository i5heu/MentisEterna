package media

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"sync"
	"time"

	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/internal/sqliteutil"
)

// pendingInlineUploadGuardSQL protects a pending file with a durable upload
// identity. file_id is authoritative; legacy finish_result JSON is the fallback
// for older finalization states. Deferred uploading rows are protected only by
// file_id; identity-less uploading rows do not protect unrelated pending files.
const pendingInlineUploadExistsSQL = `EXISTS (
	SELECT 1 FROM upload_sessions us
	WHERE us.note_id = f.pending_inline_note_id
	  AND us.status IN ('uploading', 'processing', 'finish_failed', 'done')
	  AND CASE
	      WHEN us.file_id IS NOT NULL THEN us.file_id = f.id
	      WHEN us.status = 'uploading' THEN 0
	      WHEN json_valid(us.finish_result)
	           AND json_extract(us.finish_result, '$.file.id') IS NOT NULL
	        THEN json_extract(us.finish_result, '$.file.id') = f.id
	      WHEN us.status IN ('processing', 'finish_failed', 'done') THEN 1
	      ELSE 0
	  END
)`

const pendingInlineUploadGuardSQL = `
	AND NOT ` + pendingInlineUploadExistsSQL

// cancelledUploadSessionTTL matches the server's uploadSessionTTL. It gives
// clients a bounded window to observe deliberate deletion as terminal while
// ensuring former year-9999 retry rows cannot become permanent cancelled rows.
const cancelledUploadSessionTTL = 12 * time.Hour

// Service orchestrates encrypted file storage, S3 replication, and local caching.
type Service struct {
	DB     *db.DB
	Cache  Cache
	Config Config
	Store  ReplicaStore

	// EnqueueFunc is called after commit to schedule background repair/delete jobs.
	// (pluginID, jobName, jsonPayload) -> (runID, error)
	EnqueueFunc func(pluginID, jobName string, payload []byte) (int64, error)

	// sttLocks serializes RunSTTForFile per file (key: int64 fileID -> chan struct{}),
	// guaranteeing at most one in-flight STT transcription per file even across
	// different job names (stt_file vs stt_to_note).
	sttLocks sync.Map
}

// NewService creates a new media Service with defaults.
func NewService(d *db.DB, cfg Config) *Service {
	return &Service{
		DB:     d,
		Cache:  Cache{Root: cfg.CacheDir},
		Config: cfg,
		Store:  NewS3Store(),
	}
}

// CreateAttachment creates a persistent attachment file for a note.
// The file is encrypted once, stored to all configured S3 endpoints,
// and a DB record is created with an 'attachment' ref.
func (s *Service) CreateAttachment(ctx context.Context, noteID int64, filename, mime string, src io.Reader) (FileRecord, []ReplicaResult, error) {
	return s.createFile(ctx, noteID, nil, filename, src, RefKindAttachment, "")
}

// CreateAttachmentForUpload is CreateAttachment with a durable link from the
// chunked upload session to the file identity. The link commits with the file
// and its ref, before replica I/O begins.
func (s *Service) CreateAttachmentForUpload(ctx context.Context, uploadID string, noteID int64, filename, mime string, src io.Reader) (FileRecord, []ReplicaResult, error) {
	return s.createFile(ctx, noteID, nil, filename, src, RefKindAttachment, uploadID)
}

// CreatePendingInline creates a pending-inline file for drag/drop.
// The file's pending_inline_note_id is set so the next save can reconcile it.
func (s *Service) CreatePendingInline(ctx context.Context, noteID int64, filename, mime string, src io.Reader) (FileRecord, []ReplicaResult, error) {
	now := time.Now().UTC()
	return s.createFile(ctx, noteID, &now, filename, src, RefKindInline, "")
}

// CreatePendingInlineForUpload is CreatePendingInline with the same durable
// session/file association as CreateAttachmentForUpload.
func (s *Service) CreatePendingInlineForUpload(ctx context.Context, uploadID string, noteID int64, filename, mime string, src io.Reader) (FileRecord, []ReplicaResult, error) {
	now := time.Now().UTC()
	return s.createFile(ctx, noteID, &now, filename, src, RefKindInline, uploadID)
}

// UpdateFileMIMEType corrects the stored MIME type of an existing file.
// createFile always classifies by content sniff, which labels MediaRecorder's
// audio-only WebM output "video/webm" (EBML container). Ingest knows the
// recording is audio and reclassifies it to "audio/webm" so the STT pipeline
// dispatches on it; the caller is responsible for updating its FileRecord copy
// to match.
func (s *Service) UpdateFileMIMEType(ctx context.Context, fileID int64, mime string) error {
	if _, err := s.DB.ExecContext(ctx, `UPDATE files SET mime_type = ? WHERE id = ?`, mime, fileID); err != nil {
		return fmt.Errorf("update file %d mime_type: %w", fileID, err)
	}
	return nil
}

// createFile is the shared upload path: encrypt, insert DB rows, upload to S3 replicas.
// The caller-declared mime is deliberately ignored: the stored MIME type
// is always detected from the uploaded bytes (sniffing), never trusted
// from the client.
func (s *Service) createFile(ctx context.Context, origNoteID int64, pendingAt *time.Time, filename string, src io.Reader, refKind RefKind, uploadID string) (FileRecord, []ReplicaResult, error) {
	// Generate encryption material
	aesKey, err := GenerateFileKey()
	if err != nil {
		return FileRecord{}, nil, err
	}
	baseNonce, err := GenerateBaseNonce()
	if err != nil {
		return FileRecord{}, nil, err
	}

	plainTmp, err := os.CreateTemp("", "media-plain-*")
	if err != nil {
		return FileRecord{}, nil, fmt.Errorf("create plaintext temp: %w", err)
	}
	plainTmpPath := plainTmp.Name()
	defer func() { _ = os.Remove(plainTmpPath) }()

	ptHasher := sha256.New()
	ptSize, err := io.Copy(io.MultiWriter(plainTmp, ptHasher), src)
	if err != nil {
		_ = plainTmp.Close()
		return FileRecord{}, nil, fmt.Errorf("read upload: %w", err)
	}
	if err := plainTmp.Close(); err != nil {
		return FileRecord{}, nil, fmt.Errorf("close plaintext temp: %w", err)
	}
	ptSHA256 := hex.EncodeToString(ptHasher.Sum(nil))

	sampleReader, err := os.Open(plainTmpPath)
	if err != nil {
		return FileRecord{}, nil, fmt.Errorf("open plaintext temp for sniffing: %w", err)
	}
	sample := make([]byte, 512)
	n, readErr := sampleReader.Read(sample)
	_ = sampleReader.Close()
	if readErr != nil && readErr != io.EOF {
		return FileRecord{}, nil, fmt.Errorf("read plaintext sample: %w", readErr)
	}
	mime := DetectMIME(sample[:n])

	cipherTmp, err := os.CreateTemp("", "media-enc-*")
	if err != nil {
		return FileRecord{}, nil, fmt.Errorf("create ciphertext temp: %w", err)
	}
	cipherTmpPath := cipherTmp.Name()
	defer func() { _ = os.Remove(cipherTmpPath) }()

	plainReader, err := os.Open(plainTmpPath)
	if err != nil {
		_ = cipherTmp.Close()
		return FileRecord{}, nil, fmt.Errorf("open plaintext temp for encryption: %w", err)
	}
	ctSHA256, _, ctSize, err := EncryptToFile(plainReader, cipherTmp, aesKey, baseNonce)
	_ = plainReader.Close()
	if err != nil {
		_ = cipherTmp.Close()
		return FileRecord{}, nil, fmt.Errorf("encrypt: %w", err)
	}
	if err := cipherTmp.Close(); err != nil {
		return FileRecord{}, nil, fmt.Errorf("close ciphertext temp: %w", err)
	}

	storageKey := fmt.Sprintf("files/%s/%s", time.Now().UTC().Format("2006/01/02"), ctSHA256)

	var pendingNoteID any
	var pendingAtValue any
	if pendingAt != nil {
		pendingNoteID = origNoteID
		pendingAtValue = pendingAt.UTC().Format("2006-01-02T15:04:05.000Z")
	}

	// File identity and pending ownership commit atomically. In particular, a
	// failure can never leave an uploaded inline file without its owner.
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return FileRecord{}, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `
		INSERT INTO files (original_note_id, pending_inline_note_id, pending_inline_at,
		                   storage_key, filename, mime_type, size_bytes,
		                   plaintext_sha256, ciphertext_sha256, aes_key, aes_nonce)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		origNoteID, pendingNoteID, pendingAtValue, storageKey, filename, mime, ptSize,
		ptSHA256, ctSHA256, aesKey, baseNonce,
	)
	if err != nil {
		return FileRecord{}, nil, fmt.Errorf("insert file: %w", err)
	}
	fileID, _ := res.LastInsertId()

	// Insert files_refs row only for attachments (inline refs are created during reconciliation).
	if refKind == RefKindAttachment {
		_, err = tx.ExecContext(ctx, `INSERT INTO files_refs (note_id, file_id, ref_kind) VALUES (?, ?, ?)`,
			origNoteID, fileID, string(refKind))
		if err != nil {
			return FileRecord{}, nil, fmt.Errorf("insert ref: %w", err)
		}
	}

	// Insert file_s3 rows for each endpoint (initially 'uploading')
	for _, ep := range s.Config.Endpoints {
		_, err = tx.ExecContext(ctx, `
			INSERT INTO file_s3 (file_id, endpoint_id, state, remote_key, ciphertext_size)
			VALUES (?, ?, ?, ?, ?)`,
			fileID, ep.ID, string(ReplicaStateUploading), storageKey, ctSize,
		)
		if err != nil {
			return FileRecord{}, nil, fmt.Errorf("insert s3 row for %s: %w", ep.ID, err)
		}
	}

	if uploadID != "" {
		// The one-time association is part of the file/ref transaction, so
		// deletion can find this session before finish_result contains JSON.
		// A linked or terminally cancelled session rejects the whole insert,
		// rolling back any duplicate file/ref before replica I/O begins.
		linked, linkErr := tx.ExecContext(ctx, `
			UPDATE upload_sessions SET file_id = ?
			WHERE upload_id = ? AND note_id = ? AND file_id IS NULL
			  AND status NOT IN ('cancelled', 'done', 'finished', 'failed')
			  AND (NOT json_valid(finish_result) OR json_extract(finish_result, '$.file.id') IS NULL)`, fileID, uploadID, origNoteID)
		if linkErr != nil {
			return FileRecord{}, nil, fmt.Errorf("link upload session %s: %w", uploadID, linkErr)
		}
		n, linkErr := linked.RowsAffected()
		if linkErr != nil {
			return FileRecord{}, nil, fmt.Errorf("link upload session %s rows: %w", uploadID, linkErr)
		}
		if n != 1 {
			return FileRecord{}, nil, fmt.Errorf("link upload session %s: %w", uploadID, sql.ErrNoRows)
		}
	}

	if err = tx.Commit(); err != nil {
		return FileRecord{}, nil, err
	}

	results := s.uploadToReplicasFromFile(ctx, fileID, storageKey, cipherTmpPath, ctSize)

	if ctx.Err() != nil {
		s.cleanupFailedUpload(fileID, storageKey)
		return FileRecord{}, results, fmt.Errorf("upload aborted: %w", ctx.Err())
	}

	allFailed := true
	for _, r := range results {
		if r.State == ReplicaStateUploaded {
			allFailed = false
			break
		}
	}
	if allFailed {
		s.cleanupFailedUpload(fileID, storageKey)
		return FileRecord{}, results, fmt.Errorf("all %d replica uploads failed", len(results))
	}

	for _, r := range results {
		if r.State == ReplicaStateUploadFailed {
			s.enqueueRepair(fileID, r.EndpointID, storageKey, ctSize)
		}
	}

	ctReader, err := os.Open(cipherTmpPath)
	if err != nil {
		log.Printf("media: open ciphertext temp for cache put file %d: %v", fileID, err)
	} else {
		if err := s.Cache.Put(fileID, ctSHA256, ctReader); err != nil {
			log.Printf("media: cache put file %d: %v", fileID, err)
		}
		_ = ctReader.Close()
	}

	rec := FileRecord{
		ID:               fileID,
		OriginalNoteID:   &origNoteID,
		StorageKey:       storageKey,
		Filename:         filename,
		MimeType:         mime,
		SizeBytes:        ptSize,
		PlaintextSHA256:  ptSHA256,
		CiphertextSHA256: ctSHA256,
		AESKey:           aesKey,
		AESNonce:         baseNonce,
		CreatedAt:        time.Now().UTC(),
	}
	if pendingAt != nil {
		pendingNoteID := origNoteID
		rec.PendingInlineNoteID = &pendingNoteID
		rec.PendingInlineAt = pendingAt
	}
	return rec, results, nil
}

// ResumeFileUpload retries replica storage for an existing file from its
// assembled plaintext. It never inserts a file/ref or changes its identity.
// Both plaintext and ciphertext hashes must match the durable row before any
// replica write, so an unrelated or incomplete source cannot overwrite it.
func (s *Service) ResumeFileUpload(ctx context.Context, fileID int64, src io.Reader) (FileRecord, []ReplicaResult, error) {
	rec, err := s.loadFileRecordContext(ctx, fileID)
	if err != nil {
		return FileRecord{}, nil, err
	}
	if rec.DeletedAt != nil {
		return rec, nil, fmt.Errorf("resume deleted file %d", fileID)
	}

	cipherTmp, err := os.CreateTemp("", "media-resume-*")
	if err != nil {
		return rec, nil, fmt.Errorf("create resume ciphertext temp: %w", err)
	}
	cipherTmpPath := cipherTmp.Name()
	defer func() { _ = os.Remove(cipherTmpPath) }()

	plaintextHasher := sha256.New()
	ciphertextSHA256, plaintextSize, ciphertextSize, encryptErr := EncryptToFile(
		io.TeeReader(src, plaintextHasher), cipherTmp, rec.AESKey, rec.AESNonce,
	)
	closeErr := cipherTmp.Close()
	if encryptErr != nil {
		return rec, nil, fmt.Errorf("encrypt resume source: %w", encryptErr)
	}
	if closeErr != nil {
		return rec, nil, fmt.Errorf("close resume ciphertext: %w", closeErr)
	}
	plaintextSHA256 := hex.EncodeToString(plaintextHasher.Sum(nil))
	if plaintextSize != rec.SizeBytes || plaintextSHA256 != rec.PlaintextSHA256 || ciphertextSHA256 != rec.CiphertextSHA256 {
		return rec, nil, fmt.Errorf("resume source hash mismatch for file %d", fileID)
	}
	if err := ctx.Err(); err != nil {
		return rec, nil, fmt.Errorf("resume upload aborted: %w", err)
	}

	results := s.uploadToReplicasFromFile(ctx, fileID, rec.StorageKey, cipherTmpPath, ciphertextSize)
	if ctx.Err() != nil {
		return rec, results, fmt.Errorf("resume upload aborted: %w", ctx.Err())
	}
	allFailed := true
	for _, result := range results {
		if result.State == ReplicaStateUploaded {
			allFailed = false
			break
		}
	}
	if allFailed {
		return rec, results, fmt.Errorf("all %d resume replica uploads failed", len(results))
	}
	for _, result := range results {
		if result.State == ReplicaStateUploadFailed {
			s.enqueueRepair(fileID, result.EndpointID, rec.StorageKey, ciphertextSize)
		}
	}

	ctReader, err := os.Open(cipherTmpPath)
	if err != nil {
		log.Printf("media: open resume ciphertext for cache put file %d: %v", fileID, err)
	} else {
		if err := s.Cache.Put(fileID, rec.CiphertextSHA256, ctReader); err != nil {
			log.Printf("media: cache put after resume file %d: %v", fileID, err)
		}
		_ = ctReader.Close()
	}
	return rec, results, nil
}

// updateReplicaState executes a file_s3 transition and rejects a silent
// no-op. A missing row must be logged or returned so recovery cannot assume
// the requested state was recorded.
func (s *Service) updateReplicaState(ctx context.Context, query string, args ...any) error {
	result, err := s.DB.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// uploadToReplicasFromFile uploads encrypted data to all configured endpoints concurrently.
func (s *Service) uploadToReplicasFromFile(ctx context.Context, fileID int64, storageKey, ciphertextPath string, size int64) []ReplicaResult {
	var wg sync.WaitGroup
	results := make([]ReplicaResult, len(s.Config.Endpoints))

	for i, ep := range s.Config.Endpoints {
		wg.Add(1)
		go func(idx int, endpoint EndpointConfig) {
			defer wg.Done()
			file, openErr := os.Open(ciphertextPath)
			now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
			if openErr != nil {
				results[idx] = ReplicaResult{EndpointID: endpoint.ID, State: ReplicaStateUploadFailed, Error: openErr.Error()}
				if updateErr := s.updateReplicaState(ctx, `
					UPDATE file_s3 SET state = ?, last_error = ?, last_attempt_at = ?, retry_count = retry_count + 1,
					                  next_retry_at = ?, updated_at = ?
					WHERE file_id = ? AND endpoint_id = ?`,
					string(ReplicaStateUploadFailed), openErr.Error(), now,
					time.Now().UTC().Add(1*time.Minute).Format("2006-01-02T15:04:05.000Z"), now,
					fileID, endpoint.ID,
				); updateErr != nil {
					log.Printf("media: ERROR record upload_failed for file %d/%s: %v (stale-upload sweep will retry)", fileID, endpoint.ID, updateErr)
				}
				return
			}
			defer func() { _ = file.Close() }()

			etag, err := s.Store.Put(ctx, endpoint, storageKey, file, size)
			if err != nil {
				results[idx] = ReplicaResult{
					EndpointID: endpoint.ID,
					State:      ReplicaStateUploadFailed,
					Error:      err.Error(),
				}
				if updateErr := s.updateReplicaState(ctx, `
					UPDATE file_s3 SET state = ?, last_error = ?, last_attempt_at = ?, retry_count = retry_count + 1,
					                  next_retry_at = ?, updated_at = ?
					WHERE file_id = ? AND endpoint_id = ?`,
					string(ReplicaStateUploadFailed), err.Error(), now,
					time.Now().UTC().Add(1*time.Minute).Format("2006-01-02T15:04:05.000Z"), now,
					fileID, endpoint.ID,
				); updateErr != nil {
					log.Printf("media: ERROR record upload_failed for file %d/%s: %v (stale-upload sweep will retry)", fileID, endpoint.ID, updateErr)
				}
			} else {
				results[idx] = ReplicaResult{
					EndpointID: endpoint.ID,
					State:      ReplicaStateUploaded,
					ETag:       etag,
				}
				if updateErr := s.updateReplicaState(ctx, `
					UPDATE file_s3 SET state = ?, etag = ?, last_success_at = ?, last_attempt_at = ?,
					                  next_retry_at = NULL, updated_at = ?
					WHERE file_id = ? AND endpoint_id = ?`,
					string(ReplicaStateUploaded), etag, now, now, now,
					fileID, endpoint.ID,
				); updateErr != nil {
					log.Printf("media: ERROR record uploaded for file %d/%s: %v (stale-upload sweep will verify)", fileID, endpoint.ID, updateErr)
				}
			}
		}(i, ep)
	}
	wg.Wait()
	return results
}

// cleanupFailedUpload removes DB entries, cached data, and S3 objects for a
// completely failed upload. It runs best-effort (errors are logged, not
// returned) because this is already on a failure path.
func (s *Service) cleanupFailedUpload(fileID int64, storageKey string) {
	// Delete all refs for this file (they were committed in the same tx).
	_, _ = s.DB.Exec(`DELETE FROM files_refs WHERE file_id = ?`, fileID)
	// Soft-delete the file
	_, _ = s.DB.Exec(`UPDATE files SET deleted_at = ? WHERE id = ?`,
		time.Now().UTC().Format("2006-01-02T15:04:05.000Z"), fileID)
	// Remove cached data
	_ = s.Cache.Delete(fileID, storageKey)
	// Delete from S3 replicas (this was missing — previously orphans could
	// remain if uploads succeeded before the failure was detected).
	for _, ep := range s.Config.Endpoints {
		if err := s.Store.Delete(context.Background(), ep, storageKey); err != nil {
			log.Printf("media: cleanup failed upload %d on %s: %v", fileID, ep.ID, err)
		}
	}
}

// CanReadFile checks whether the encrypted source is available from cache or a replica.
// ErrFileDeleted is returned when a file row is soft-deleted: serving must
// stop at the deleted_at boundary, not when the async replica deletion
// eventually drains cache and S3 (which may never happen if it keeps
// failing).
var ErrFileDeleted = errors.New("media: file is soft-deleted")

func (s *Service) CanReadFile(ctx context.Context, fileID int64) (FileRecord, error) {
	rec, err := s.loadFileRecordContext(ctx, fileID)
	if err != nil {
		return FileRecord{}, err
	}
	if rec.DeletedAt != nil {
		return FileRecord{}, ErrFileDeleted
	}
	if ctReader, cacheErr := s.Cache.Open(fileID, rec.CiphertextSHA256); cacheErr == nil {
		_ = ctReader.Close()
		return rec, nil
	}
	for _, ep := range s.Config.Endpoints {
		body, err := s.Store.Get(ctx, ep, rec.StorageKey)
		if err == nil {
			_ = body.Close()
			return rec, nil
		}
	}
	return rec, fmt.Errorf("media: file %d unavailable from any replica", fileID)
}

// hashFileSHA256 streams a file through SHA-256 without loading it into
// memory. Used to verify fetched replicas against the recorded
// CiphertextSHA256 before they are cached or served.
func hashFileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ReadFile reads and decrypts a file, using local cache first then falling back to S3.
func (s *Service) ReadFile(ctx context.Context, fileID int64, w io.Writer) (FileRecord, error) {
	rec, err := s.loadFileRecordContext(ctx, fileID)
	if err != nil {
		return FileRecord{}, err
	}

	ctReader, cacheErr := s.Cache.Open(fileID, rec.CiphertextSHA256)
	if cacheErr == nil {
		decryptErr := DecryptToWriter(ctx, ctReader, w, rec.AESKey, rec.AESNonce)
		_ = ctReader.Close()
		if decryptErr == nil {
			return rec, nil
		}
		// The cache entry is unusable (corrupt or stale). Delete it so the
		// file is not permanently poisoned: the next read refetches a
		// hash-verified replica and rebuilds the cache. The current response
		// still fails — chunked decryption may already have written partial
		// plaintext, so retrying into the same writer is not safe.
		log.Printf("media: cache decrypt failed for file %d (%v); dropping cache entry", fileID, decryptErr)
		if err := s.Cache.Delete(fileID, rec.CiphertextSHA256); err != nil {
			log.Printf("media: cache delete after decrypt failure file %d: %v", fileID, err)
		}
		return rec, fmt.Errorf("decrypt cache: %w", decryptErr)
	}

	for _, ep := range s.Config.Endpoints {
		body, err := s.Store.Get(ctx, ep, rec.StorageKey)
		if err != nil {
			continue
		}

		tmpFile, err := os.CreateTemp("", "media-fetch-*")
		if err != nil {
			_ = body.Close()
			return rec, fmt.Errorf("create temp fetch file: %w", err)
		}
		tmpPath := tmpFile.Name()
		defer func() { _ = os.Remove(tmpPath) }()

		if _, err := io.Copy(tmpFile, body); err != nil {
			_ = body.Close()
			_ = tmpFile.Close()
			continue
		}
		_ = body.Close()
		if err := tmpFile.Close(); err != nil {
			continue
		}

		// A truncated or corrupt download must never enter the cache (it
		// would poison every later read) nor reach the writer.
		gotSHA, err := hashFileSHA256(tmpPath)
		if err != nil {
			log.Printf("media: hash fetched replica file %d from %s: %v", fileID, ep.ID, err)
			continue
		}
		if gotSHA != rec.CiphertextSHA256 {
			log.Printf("media: replica hash mismatch for file %d from %s: got %s want %s",
				fileID, ep.ID, gotSHA, rec.CiphertextSHA256)
			continue
		}

		cacheReader, err := os.Open(tmpPath)
		if err == nil {
			if cacheErr := s.Cache.Put(fileID, rec.CiphertextSHA256, cacheReader); cacheErr != nil {
				log.Printf("media: cache put after fetch file %d: %v", fileID, cacheErr)
			}
			_ = cacheReader.Close()
		}

		serveReader, err := os.Open(tmpPath)
		if err != nil {
			continue
		}
		decryptErr := DecryptToWriter(ctx, serveReader, w, rec.AESKey, rec.AESNonce)
		_ = serveReader.Close()
		if decryptErr != nil {
			return rec, fmt.Errorf("decrypt replica: %w", decryptErr)
		}
		return rec, nil
	}

	return rec, fmt.Errorf("media: file %d unavailable from any replica", fileID)
}

// cancelUploadSessionsForFileTx terminates every session whose durable file
// link or result references fileID. It runs only after the caller's ownership
// guards approve deletion, and shares the file soft-delete transaction so a
// user delete wins over every later status/finish retry. Invalid JSON cannot
// establish a legacy file reference; the pending-owner guard still fails closed.
func cancelUploadSessionsForFileTx(ctx context.Context, tx sqliteutil.DBTX, fileID int64) error {
	expiresAt := time.Now().UTC().Add(cancelledUploadSessionTTL).Format("2006-01-02T15:04:05.000Z")
	if _, err := tx.ExecContext(ctx, `
		UPDATE upload_sessions
		SET status = 'cancelled', expires_at = ?
		WHERE file_id = ?
		   OR CASE WHEN json_valid(finish_result)
		           THEN json_extract(finish_result, '$.file.id') = ?
		           ELSE 0 END`, expiresAt, fileID, fileID); err != nil {
		return fmt.Errorf("cancel upload sessions for file %d: %w", fileID, err)
	}
	return nil
}

// cancelUploadSessionsForFileNoteTx terminates only one note's old sessions
// when another note's ref keeps the shared file live. Sessions still protected
// by their own pending-inline ownership retain the existing live-upload guard.
func cancelUploadSessionsForFileNoteTx(ctx context.Context, tx sqliteutil.DBTX, noteID, fileID int64) error {
	expiresAt := time.Now().UTC().Add(cancelledUploadSessionTTL).Format("2006-01-02T15:04:05.000Z")
	if _, err := tx.ExecContext(ctx, `
		UPDATE upload_sessions
		SET status = 'cancelled', expires_at = ?
		WHERE note_id = ?
		  AND (upload_sessions.file_id = ?
		       OR CASE WHEN json_valid(finish_result)
		           THEN json_extract(finish_result, '$.file.id') = ?
		           ELSE 0 END)
		  AND NOT EXISTS (
		      SELECT 1 FROM files f
		      WHERE f.id = ?
		        AND f.pending_inline_note_id = upload_sessions.note_id
		        AND upload_sessions.status IN ('uploading', 'processing', 'finish_failed', 'done')
		        AND CASE
		            WHEN upload_sessions.file_id IS NOT NULL THEN upload_sessions.file_id = f.id
		            WHEN upload_sessions.status = 'uploading' THEN 0
		            WHEN json_valid(upload_sessions.finish_result)
		                 AND json_extract(upload_sessions.finish_result, '$.file.id') IS NOT NULL
		              THEN json_extract(upload_sessions.finish_result, '$.file.id') = f.id
		            WHEN upload_sessions.status IN ('processing', 'finish_failed', 'done') THEN 1
		            ELSE 0
		        END
		  )`, expiresAt, noteID, fileID, fileID, fileID); err != nil {
		return fmt.Errorf("cancel upload sessions for file %d and note %d: %w", fileID, noteID, err)
	}
	return nil
}

// RemoveAttachment removes a file ref for a note. If no refs or other pending
// owner remain, it soft-deletes the file and cancels sessions referencing it.
func (s *Service) RemoveAttachment(ctx context.Context, noteID, fileID int64) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	// Delete all refs for this note+file pair (attachment and inline)
	deleteResult, err := tx.ExecContext(ctx, `DELETE FROM files_refs WHERE note_id = ? AND file_id = ?`,
		noteID, fileID)
	if err != nil {
		return fmt.Errorf("delete ref: %w", err)
	}
	removedRefs, err := deleteResult.RowsAffected()
	if err != nil {
		return fmt.Errorf("count deleted refs: %w", err)
	}

	// Check remaining refs
	var refCount int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM files_refs WHERE file_id = ?`, fileID).Scan(&refCount); err != nil {
		return err
	}

	missingFile := false
	preservePending := false
	fileDeleted := false
	if refCount == 0 {
		var pendingOwner *int64
		var uploadProtected bool
		err := tx.QueryRowContext(ctx, `
			SELECT f.pending_inline_note_id, `+pendingInlineUploadExistsSQL+`
			FROM files f WHERE f.id = ?`, fileID).Scan(&pendingOwner, &uploadProtected)
		if errors.Is(err, sql.ErrNoRows) {
			missingFile = true // removing an unknown attachment remains idempotent
		} else if err != nil {
			return fmt.Errorf("load pending owner for file %d: %w", fileID, err)
		} else if uploadProtected {
			// The same note's live finalization still references this file.
			// Removing its last ordinary ref must not strand finish_result.
			preservePending = true
		} else if pendingOwner != nil && *pendingOwner != noteID {
			// Another note's unresolved inline upload still owns the file.
			preservePending = true
		} else {
			if err := s.SoftDeleteFilesTx(ctx, tx, []int64{fileID}); errors.Is(err, sql.ErrNoRows) {
				missingFile = true
			} else if err != nil {
				return err
			} else {
				fileDeleted = true
				if err := cancelUploadSessionsForFileTx(ctx, tx, fileID); err != nil {
					return err
				}
			}
		}
	}
	if removedRefs > 0 && !fileDeleted {
		// The file remains live for another ref or pending owner. Cancel only
		// this note's old sessions; the helper retains same-note live uploads
		// and never cancels the other note's independent sessions.
		if err := cancelUploadSessionsForFileNoteTx(ctx, tx, noteID, fileID); err != nil {
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		return err
	}

	if refCount == 0 && !missingFile && !preservePending {
		// Enqueue delete jobs for all replicas + cache. The repair sweep is
		// the durable retry path if the queue is temporarily unavailable.
		return s.EnqueueFileDeletes([]int64{fileID})
	}

	return nil
}

// ReconcileInlineRefs updates inline refs from the latest committed note
// revision. The supplied body is a fallback for legacy/media callers whose
// note has no revisions. Latest-body selection and every ref change share one
// immediate transaction, so an older caller cannot overwrite a newer revision.
func (s *Service) ReconcileInlineRefs(ctx context.Context, noteID int64, body string) (orphanedFileIDs []int64, err error) {
	err = sqliteutil.WithImmediate(ctx, s.DB.DB, func(tx sqliteutil.DBTX) error {
		var latestBody string
		latestErr := tx.QueryRowContext(ctx, `SELECT body FROM updates WHERE note_id = ? ORDER BY id DESC LIMIT 1`, noteID).Scan(&latestBody)
		if latestErr == nil {
			body = latestBody
		} else if !errors.Is(latestErr, sql.ErrNoRows) {
			return latestErr
		}
		orphanedFileIDs, err = s.reconcileInlineRefsTx(ctx, tx, noteID, body)
		return err
	})
	if err != nil {
		return nil, err
	}

	// Enqueue delete jobs for orphaned files. Return queue failures so the
	// caller can retry; the repair sweep also retains a durable safety net.
	if err := s.EnqueueFileDeletes(orphanedFileIDs); err != nil {
		return orphanedFileIDs, fmt.Errorf("enqueue orphaned file deletion: %w", err)
	}
	return orphanedFileIDs, nil
}

// reconcileInlineRefsTx applies ref changes in the caller's transaction. The
// caller must commit before enqueueing the returned orphan deletions.
func (s *Service) reconcileInlineRefsTx(ctx context.Context, tx sqliteutil.DBTX, noteID int64, body string) (orphanedFileIDs []int64, err error) {
	referencedIDs := ExtractReferencedFileIDs(body)

	// Delete existing inline refs for this note
	if _, err := tx.ExecContext(ctx, `DELETE FROM files_refs WHERE note_id = ? AND ref_kind = ?`, noteID, string(RefKindInline)); err != nil {
		return nil, fmt.Errorf("delete old inline refs: %w", err)
	}

	// Skip only files known to be soft-deleted. If deletion won before this
	// statement, late reconciliation cannot resurrect its ref; a nonexistent ID
	// still reaches the normal foreign-key error path.
	for _, fid := range referencedIDs {
		_, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO files_refs (note_id, file_id, ref_kind)
			SELECT ?, ?, ?
			WHERE NOT EXISTS (SELECT 1 FROM files WHERE id = ? AND deleted_at IS NOT NULL)`,
			noteID, fid, string(RefKindInline), fid)
		if err != nil {
			return nil, fmt.Errorf("insert inline ref: %w", err)
		}

		// Clear pending-inline state only for the same live file.
		if _, err := tx.ExecContext(ctx, `UPDATE files SET pending_inline_note_id = NULL, pending_inline_at = NULL
			WHERE id = ? AND pending_inline_note_id = ? AND deleted_at IS NULL`,
			fid, noteID); err != nil {
			return nil, fmt.Errorf("clear pending inline file %d: %w", fid, err)
		}
	}

	// Find pending-inline files for this note that are NOT referenced
	rows, err := tx.QueryContext(ctx, `
		SELECT f.id FROM files f
		WHERE f.pending_inline_note_id = ? AND f.deleted_at IS NULL AND f.id NOT IN (
			SELECT file_id FROM files_refs WHERE note_id = ? AND ref_kind = 'inline'
		)`+pendingInlineUploadGuardSQL, noteID, noteID)
	if err != nil {
		return nil, fmt.Errorf("query unreferenced pending: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var fid int64
		if err := rows.Scan(&fid); err != nil {
			return nil, err
		}
		orphanedFileIDs = append(orphanedFileIDs, fid)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close unreferenced pending rows: %w", err)
	}

	// Soft-delete orphaned files and their vector indexes in the same transaction.
	for _, fid := range orphanedFileIDs {
		if err := s.SoftDeleteFilesTx(ctx, tx, []int64{fid}); err != nil {
			return nil, fmt.Errorf("soft delete orphaned file %d: %w", fid, err)
		}
	}
	return orphanedFileIDs, nil
}

// CollectDeletableFilesAfterNoteDelete returns file IDs that should be deleted
// because they have no remaining refs after the note is deleted.
// This must be called BEFORE the note is deleted so refs still exist.
func (s *Service) CollectDeletableFilesAfterNoteDelete(ctx context.Context, noteID int64) ([]int64, error) {
	return s.CollectDeletableFilesAfterNoteDeleteTx(ctx, s.DB, noteID)
}

// CollectDeletableFilesAfterNoteDeleteTx is the transactional form used by
// note deletion. Any ownership lookup failure aborts the whole operation:
// unknown ownership must never make a file eligible for deletion.
func (s *Service) CollectDeletableFilesAfterNoteDeleteTx(ctx context.Context, tx sqliteutil.DBTX, noteID int64) ([]int64, error) {
	refRows, err := tx.QueryContext(ctx, `SELECT file_id FROM files_refs WHERE note_id = ?`, noteID)
	if err != nil {
		return nil, fmt.Errorf("collect referenced files for note %d: %w", noteID, err)
	}

	var fileIDs []int64
	seen := map[int64]bool{}
	collect := func(fid int64) {
		if !seen[fid] {
			seen[fid] = true
			fileIDs = append(fileIDs, fid)
		}
	}
	for refRows.Next() {
		var fid int64
		if err := refRows.Scan(&fid); err != nil {
			_ = refRows.Close()
			return nil, fmt.Errorf("scan referenced file for note %d: %w", noteID, err)
		}
		collect(fid)
	}
	if err := refRows.Err(); err != nil {
		_ = refRows.Close()
		return nil, fmt.Errorf("iterate referenced files for note %d: %w", noteID, err)
	}
	if err := refRows.Close(); err != nil {
		return nil, fmt.Errorf("close referenced files for note %d: %w", noteID, err)
	}

	pendingRows, err := tx.QueryContext(ctx, `SELECT id FROM files WHERE pending_inline_note_id = ? AND deleted_at IS NULL`, noteID)
	if err != nil {
		return nil, fmt.Errorf("collect pending-inline files for note %d: %w", noteID, err)
	}
	for pendingRows.Next() {
		var fid int64
		if err := pendingRows.Scan(&fid); err != nil {
			_ = pendingRows.Close()
			return nil, fmt.Errorf("scan pending-inline file for note %d: %w", noteID, err)
		}
		collect(fid)
	}
	if err := pendingRows.Err(); err != nil {
		_ = pendingRows.Close()
		return nil, fmt.Errorf("iterate pending-inline files for note %d: %w", noteID, err)
	}
	if err := pendingRows.Close(); err != nil {
		return nil, fmt.Errorf("close pending-inline files for note %d: %w", noteID, err)
	}

	var deletable []int64
	for _, fid := range fileIDs {
		var pendingOwner *int64
		var otherRefCount int
		// Count only OTHER notes' refs. A pending-only file referenced by one
		// other note is not deletable merely because that count is one.
		err := tx.QueryRowContext(ctx, `
			SELECT f.pending_inline_note_id,
			       (SELECT COUNT(*) FROM files_refs fr WHERE fr.file_id = f.id AND fr.note_id <> ?)
			FROM files f WHERE f.id = ?`, noteID, fid).Scan(&pendingOwner, &otherRefCount)
		if err != nil {
			return nil, fmt.Errorf("load ownership for file %d: %w", fid, err)
		}
		if otherRefCount == 0 && (pendingOwner == nil || *pendingOwner == noteID) {
			deletable = append(deletable, fid)
		}
	}
	return deletable, nil
}

// DetachPendingInlineFilesTx clears ownership before its note is deleted.
// This is required even for shared files that must survive: the schema's
// ON DELETE CASCADE would otherwise hard-delete the file row despite refs
// from other notes. The caller's transaction makes the detach atomic.
func (s *Service) DetachPendingInlineFilesTx(ctx context.Context, tx sqliteutil.DBTX, noteID int64) error {
	if _, err := tx.ExecContext(ctx, `
		UPDATE files SET pending_inline_note_id = NULL, pending_inline_at = NULL
		WHERE pending_inline_note_id = ?`, noteID); err != nil {
		return fmt.Errorf("detach pending-inline files for note %d: %w", noteID, err)
	}
	return nil
}

// SoftDeleteFiles marks files as deleted, cleans up their vector embeddings,
// and enqueues replica delete jobs.
func (s *Service) SoftDeleteFiles(fileIDs []int64) error {
	return s.SoftDeleteFilesContext(context.Background(), fileIDs)
}

// SoftDeleteFilesContext is SoftDeleteFiles with caller cancellation and
// deadlines threaded through every database operation.
func (s *Service) SoftDeleteFilesContext(ctx context.Context, fileIDs []int64) error {
	if len(fileIDs) == 0 {
		return nil
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin soft delete files: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.SoftDeleteFilesTx(ctx, tx, fileIDs); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit soft delete files: %w", err)
	}
	return s.EnqueueFileDeletes(fileIDs)
}

// SoftDeleteFilesTx soft-deletes files in the caller's transaction. Clearing
// pending ownership prevents files.pending_inline_note_id ON DELETE CASCADE
// from hard-deleting the row before replica deletion can be recorded.
func (s *Service) SoftDeleteFilesTx(ctx context.Context, tx sqliteutil.DBTX, fileIDs []int64) error {
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	for _, fid := range fileIDs {
		result, err := tx.ExecContext(ctx, `
			UPDATE files
			SET deleted_at = ?, pending_inline_note_id = NULL, pending_inline_at = NULL
			WHERE id = ?`, now, fid)
		if err != nil {
			return fmt.Errorf("soft delete file %d: %w", fid, err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("soft delete file %d rows affected: %w", fid, err)
		}
		if affected == 0 {
			return fmt.Errorf("soft delete file %d: %w", fid, sql.ErrNoRows)
		}
		if s.DB.VSSAvailable() {
			if _, err := tx.ExecContext(ctx, `DELETE FROM vss_files_ocr WHERE rowid = ?`, fid); err != nil {
				return fmt.Errorf("delete OCR index for file %d: %w", fid, err)
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM vss_files_stt WHERE rowid = ?`, fid); err != nil {
				return fmt.Errorf("delete STT index for file %d: %w", fid, err)
			}
		}
	}
	return nil
}

// EnqueueFileDeletes schedules post-commit replica deletion. The repair sweep
// also selects replicas of soft-deleted files, so an enqueue failure remains
// retryable instead of permanently stranding remote objects.
func (s *Service) EnqueueFileDeletes(fileIDs []int64) error {
	var errs []error
	for _, fid := range fileIDs {
		if err := s.enqueueDelete(fid); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// --- Internal Helpers ---

func (s *Service) loadFileRecord(fileID int64) (FileRecord, error) {
	return s.loadFileRecordContext(context.Background(), fileID)
}

func (s *Service) loadFileRecordContext(ctx context.Context, fileID int64) (FileRecord, error) {
	var rec FileRecord
	var origNoteID, pendingNoteID sql.NullInt64
	var pendingAt, deletedAt sql.NullString
	var ptSHA256 sql.NullString

	err := s.DB.QueryRowContext(ctx, `
		SELECT id, original_note_id, pending_inline_note_id, pending_inline_at,
		       storage_key, filename, mime_type, size_bytes,
		       plaintext_sha256, ciphertext_sha256, aes_key, aes_nonce, created_at, deleted_at
		FROM files WHERE id = ?`, fileID,
	).Scan(&rec.ID, &origNoteID, &pendingNoteID, &pendingAt,
		&rec.StorageKey, &rec.Filename, &rec.MimeType, &rec.SizeBytes,
		&ptSHA256, &rec.CiphertextSHA256, &rec.AESKey, &rec.AESNonce, &rec.CreatedAt, &deletedAt)
	if err != nil {
		return rec, fmt.Errorf("load file %d: %w", fileID, err)
	}

	if origNoteID.Valid {
		rec.OriginalNoteID = &origNoteID.Int64
	}
	if pendingNoteID.Valid {
		rec.PendingInlineNoteID = &pendingNoteID.Int64
	}
	if pendingAt.Valid {
		t, _ := time.Parse("2006-01-02T15:04:05.000Z", pendingAt.String)
		rec.PendingInlineAt = &t
	}
	if ptSHA256.Valid {
		rec.PlaintextSHA256 = ptSHA256.String
	}
	if deletedAt.Valid {
		t, _ := time.Parse("2006-01-02T15:04:05.000Z", deletedAt.String)
		rec.DeletedAt = &t
	}
	return rec, nil
}

func (s *Service) enqueueRepair(fileID int64, endpointID, storageKey string, size int64) {
	if s.EnqueueFunc == nil {
		return
	}
	payload := fmt.Sprintf(`{"file_id":%d,"endpoint_id":"%s"}`, fileID, endpointID)
	if _, err := s.EnqueueFunc("_media", "repair_file_replica", []byte(payload)); err != nil {
		log.Printf("media: enqueue repair for file %d/%s: %v", fileID, endpointID, err)
	}
}

func (s *Service) enqueueDelete(fileID int64) error {
	if s.EnqueueFunc == nil {
		return nil
	}
	payload := fmt.Sprintf(`{"file_id":%d}`, fileID)
	if _, err := s.EnqueueFunc("_media", "delete_file_replica", []byte(payload)); err != nil {
		log.Printf("media: ERROR enqueue delete for file %d: %v (repair sweep will retry)", fileID, err)
		return fmt.Errorf("enqueue delete for file %d: %w", fileID, err)
	}
	return nil
}
