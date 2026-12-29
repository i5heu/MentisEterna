package media

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"os"
	"sync"
	"time"

	"github.com/i5heu/MentisEterna/internal/db"
)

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
	return s.createFile(ctx, noteID, nil, filename, src, RefKindAttachment)
}

// CreatePendingInline creates a pending-inline file for drag/drop.
// The file's pending_inline_note_id is set so the next save can reconcile it.
func (s *Service) CreatePendingInline(ctx context.Context, noteID int64, filename, mime string, src io.Reader) (FileRecord, []ReplicaResult, error) {
	now := time.Now()
	rec, results, err := s.createFile(ctx, noteID, &now, filename, src, RefKindInline)
	if err != nil {
		return rec, results, err
	}
	// Update with pending_inline fields after create
	_, err = s.DB.Exec(
		`UPDATE files SET pending_inline_note_id = ?, pending_inline_at = ? WHERE id = ?`,
		noteID, now.UTC().Format("2006-01-02T15:04:05.000Z"), rec.ID,
	)
	if err != nil {
		return rec, results, fmt.Errorf("set pending inline: %w", err)
	}
	rec.PendingInlineNoteID = &noteID
	rec.PendingInlineAt = &now
	return rec, results, nil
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
func (s *Service) createFile(ctx context.Context, origNoteID int64, pendingAt *time.Time, filename string, src io.Reader, refKind RefKind) (FileRecord, []ReplicaResult, error) {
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

	// Begin transaction
	tx, err := s.DB.Begin()
	if err != nil {
		return FileRecord{}, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	// Insert files row
	res, err := tx.Exec(`
		INSERT INTO files (original_note_id, storage_key, filename, mime_type, size_bytes,
		                   plaintext_sha256, ciphertext_sha256, aes_key, aes_nonce)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		origNoteID, storageKey, filename, mime, ptSize,
		ptSHA256, ctSHA256, aesKey, baseNonce,
	)
	if err != nil {
		return FileRecord{}, nil, fmt.Errorf("insert file: %w", err)
	}
	fileID, _ := res.LastInsertId()

	// Insert files_refs row only for attachments (inline refs are created during reconciliation).
	if refKind == RefKindAttachment {
		_, err = tx.Exec(`INSERT INTO files_refs (note_id, file_id, ref_kind) VALUES (?, ?, ?)`,
			origNoteID, fileID, string(refKind))
		if err != nil {
			return FileRecord{}, nil, fmt.Errorf("insert ref: %w", err)
		}
	}

	// Insert file_s3 rows for each endpoint (initially 'uploading')
	for _, ep := range s.Config.Endpoints {
		_, err = tx.Exec(`
			INSERT INTO file_s3 (file_id, endpoint_id, state, remote_key, ciphertext_size)
			VALUES (?, ?, ?, ?, ?)`,
			fileID, ep.ID, string(ReplicaStateUploading), storageKey, ctSize,
		)
		if err != nil {
			return FileRecord{}, nil, fmt.Errorf("insert s3 row for %s: %w", ep.ID, err)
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
	return rec, results, nil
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
				_, _ = s.DB.Exec(`
					UPDATE file_s3 SET state = ?, last_error = ?, last_attempt_at = ?, retry_count = retry_count + 1,
					                  next_retry_at = ?, updated_at = ?
					WHERE file_id = ? AND endpoint_id = ?`,
					string(ReplicaStateUploadFailed), openErr.Error(), now,
					time.Now().UTC().Add(1*time.Minute).Format("2006-01-02T15:04:05.000Z"), now,
					fileID, endpoint.ID,
				)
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
				_, _ = s.DB.Exec(`
					UPDATE file_s3 SET state = ?, last_error = ?, last_attempt_at = ?, retry_count = retry_count + 1,
					                  next_retry_at = ?, updated_at = ?
					WHERE file_id = ? AND endpoint_id = ?`,
					string(ReplicaStateUploadFailed), err.Error(), now,
					time.Now().UTC().Add(1*time.Minute).Format("2006-01-02T15:04:05.000Z"), now,
					fileID, endpoint.ID,
				)
			} else {
				results[idx] = ReplicaResult{
					EndpointID: endpoint.ID,
					State:      ReplicaStateUploaded,
					ETag:       etag,
				}
				_, _ = s.DB.Exec(`
					UPDATE file_s3 SET state = ?, etag = ?, last_success_at = ?, last_attempt_at = ?,
					                  next_retry_at = NULL, updated_at = ?
					WHERE file_id = ? AND endpoint_id = ?`,
					string(ReplicaStateUploaded), etag, now, now, now,
					fileID, endpoint.ID,
				)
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
func (s *Service) CanReadFile(ctx context.Context, fileID int64) (FileRecord, error) {
	rec, err := s.loadFileRecord(fileID)
	if err != nil {
		return FileRecord{}, err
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
	rec, err := s.loadFileRecord(fileID)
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

// RemoveAttachment removes a file ref for a note. If no refs remain, soft-deletes the file.
func (s *Service) RemoveAttachment(ctx context.Context, noteID, fileID int64) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	// Delete all refs for this note+file pair (attachment and inline)
	_, err = tx.Exec(`DELETE FROM files_refs WHERE note_id = ? AND file_id = ?`,
		noteID, fileID)
	if err != nil {
		return fmt.Errorf("delete ref: %w", err)
	}

	// Check remaining refs
	var refCount int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM files_refs WHERE file_id = ?`, fileID).Scan(&refCount); err != nil {
		return err
	}

	if refCount == 0 {
		// Soft-delete the file
		now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
		if _, err := tx.Exec(`UPDATE files SET deleted_at = ? WHERE id = ?`, now, fileID); err != nil {
			return err
		}
		// Clean up vector embeddings for this file.
		_, _ = tx.Exec(`DELETE FROM vss_files_ocr WHERE rowid = ?`, fileID)
		_, _ = tx.Exec(`DELETE FROM vss_files_stt WHERE rowid = ?`, fileID)
	}

	if err := tx.Commit(); err != nil {
		return err
	}

	if refCount == 0 {
		// Enqueue delete jobs for all replicas + cache
		s.enqueueDelete(fileID)
	}

	return nil
}

// ReconcileInlineRefs updates inline refs based on the current markdown body.
// Returns file IDs that are now orphaned (were pending inline but not referenced).
func (s *Service) ReconcileInlineRefs(ctx context.Context, noteID int64, body string) (orphanedFileIDs []int64, err error) {
	referencedIDs := ExtractReferencedFileIDs(body)

	tx, err := s.DB.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	// Delete existing inline refs for this note
	if _, err := tx.Exec(`DELETE FROM files_refs WHERE note_id = ? AND ref_kind = ?`, noteID, string(RefKindInline)); err != nil {
		return nil, fmt.Errorf("delete old inline refs: %w", err)
	}

	// Insert current inline refs
	for _, fid := range referencedIDs {
		_, err := tx.Exec(`INSERT OR IGNORE INTO files_refs (note_id, file_id, ref_kind) VALUES (?, ?, ?)`,
			noteID, fid, string(RefKindInline))
		if err != nil {
			return nil, fmt.Errorf("insert inline ref: %w", err)
		}

		// Clear pending-inline state for files that now have a reference
		_, _ = tx.Exec(`UPDATE files SET pending_inline_note_id = NULL, pending_inline_at = NULL WHERE id = ? AND pending_inline_note_id = ?`,
			fid, noteID)
	}

	// Find pending-inline files for this note that are NOT referenced
	rows, err := tx.Query(`
		SELECT id FROM files
		WHERE pending_inline_note_id = ? AND deleted_at IS NULL AND id NOT IN (
			SELECT file_id FROM files_refs WHERE note_id = ? AND ref_kind = 'inline'
		)`, noteID, noteID)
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
		return nil, err
	}

	// Soft-delete orphaned files
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	for _, fid := range orphanedFileIDs {
		if _, err := tx.Exec(`UPDATE files SET deleted_at = ? WHERE id = ?`, now, fid); err != nil {
			return nil, fmt.Errorf("soft delete orphaned file %d: %w", fid, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	// Enqueue delete jobs for orphaned files
	for _, fid := range orphanedFileIDs {
		s.enqueueDelete(fid)
	}

	return orphanedFileIDs, nil
}

// CollectDeletableFilesAfterNoteDelete returns file IDs that should be deleted
// because they have no remaining refs after the note is deleted.
// This must be called BEFORE the note is deleted so refs still exist.
func (s *Service) CollectDeletableFilesAfterNoteDelete(ctx context.Context, noteID int64) ([]int64, error) {
	// Collect all file IDs referenced by this note
	refRows, err := s.DB.Query(`SELECT file_id FROM files_refs WHERE note_id = ?`, noteID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = refRows.Close() }()

	var fileIDs []int64
	for refRows.Next() {
		var fid int64
		if err := refRows.Scan(&fid); err != nil {
			return nil, err
		}
		fileIDs = append(fileIDs, fid)
	}
	if err := refRows.Err(); err != nil {
		return nil, err
	}

	// Also collect pending-inline files owned by this note
	pendingRows, err := s.DB.Query(`SELECT id FROM files WHERE pending_inline_note_id = ? AND deleted_at IS NULL`, noteID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = pendingRows.Close() }()
	for pendingRows.Next() {
		var fid int64
		if err := pendingRows.Scan(&fid); err != nil {
			return nil, err
		}
		fileIDs = append(fileIDs, fid)
	}

	// For each file, check if any OTHER note still references it
	// (this check runs BEFORE the note is deleted)
	var deletable []int64
	for _, fid := range fileIDs {
		var refCount int
		if err := s.DB.QueryRow(`SELECT COUNT(*) FROM files_refs WHERE file_id = ?`, fid).Scan(&refCount); err != nil {
			return nil, err
		}
		// If only this note references it, and there are no pending-inline notes keeping it alive
		var pendingOwner *int64
		_ = s.DB.QueryRow(`SELECT pending_inline_note_id FROM files WHERE id = ?`, fid).Scan(&pendingOwner)
		if refCount <= 1 && (pendingOwner == nil || *pendingOwner == noteID) {
			deletable = append(deletable, fid)
		}
	}

	return deletable, nil
}

// SoftDeleteFiles marks files as deleted, cleans up their vector embeddings,
// and enqueues replica delete jobs.
func (s *Service) SoftDeleteFiles(fileIDs []int64) error {
	if len(fileIDs) == 0 {
		return nil
	}
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	for _, fid := range fileIDs {
		if _, err := s.DB.Exec(`UPDATE files SET deleted_at = ? WHERE id = ?`, now, fid); err != nil {
			return fmt.Errorf("soft delete file %d: %w", fid, err)
		}
		// Clean up vector embeddings for this file.
		_, _ = s.DB.Exec(`DELETE FROM vss_files_ocr WHERE rowid = ?`, fid)
		_, _ = s.DB.Exec(`DELETE FROM vss_files_stt WHERE rowid = ?`, fid)
		s.enqueueDelete(fid)
	}
	return nil
}

// --- Internal Helpers ---

func (s *Service) loadFileRecord(fileID int64) (FileRecord, error) {
	var rec FileRecord
	var origNoteID, pendingNoteID sql.NullInt64
	var pendingAt, deletedAt sql.NullString
	var ptSHA256 sql.NullString

	err := s.DB.QueryRow(`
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

func (s *Service) enqueueDelete(fileID int64) {
	if s.EnqueueFunc == nil {
		return
	}
	payload := fmt.Sprintf(`{"file_id":%d}`, fileID)
	if _, err := s.EnqueueFunc("_media", "delete_file_replica", []byte(payload)); err != nil {
		log.Printf("media: enqueue delete for file %d: %v", fileID, err)
	}
}
