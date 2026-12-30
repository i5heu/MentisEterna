package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"time"

	"github.com/i5heu/MentisEterna/internal/jobs"
)

// plausibleCiphertextSize bounds a file's ciphertext for bounded reads: the
// container adds a small header plus a 4-byte length prefix and a 16-byte
// GCM tag per chunk (chunks are at most ChunkSize plaintext bytes). The
// formula is deliberately generous — the sha256 verification in
// readAndVerifyCiphertext is the real integrity gate.
func plausibleCiphertextSize(plaintextSize int64) int64 {
	if plaintextSize < 0 {
		plaintextSize = 0
	}
	chunks := plaintextSize/ChunkSize + 1
	return plaintextSize + 4096 + chunks*64
}

// readAndVerifyCiphertext reads at most maxBytes+1 bytes and verifies the
// whole-object SHA-256 against the expected digest before the bytes are
// trusted for re-upload.
func readAndVerifyCiphertext(r io.Reader, maxBytes int64, wantSHA256 string) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("ciphertext exceeds the plausible size bound (%d bytes)", maxBytes)
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != wantSHA256 {
		return nil, fmt.Errorf("ciphertext sha256 mismatch (got %x)", sum)
	}
	return data, nil
}

// RepairReplicaTask retries uploading a failed replica.
func (s *Service) RepairReplicaTask(ctx context.Context, rt *jobs.RunContext) (string, error) {
	payload := rt.Payload
	// payload: {"file_id": <id>, "endpoint_id": "<id>"}
	var p struct {
		FileID     int64  `json:"file_id"`
		EndpointID string `json:"endpoint_id"`
	}
	if err := jsonUnmarshal(payload, &p); err != nil {
		return "", err
	}

	return s.repairReplica(ctx, p.FileID, p.EndpointID)
}

const staleUploadingReplicaAge = time.Hour

// RepairSweepTask retries due failed replicas, recovers stale 'uploading'
// rows, and finishes deletion of soft-deleted files. An uploading row is only
// considered stale after an hour, well beyond the S3 client's ten-minute
// timeout; retrying the same key and ciphertext is idempotent.
func (s *Service) RepairSweepTask(ctx context.Context, rt *jobs.RunContext) (string, error) {
	d := rt.DB
	now := time.Now().UTC()
	nowStr := now.Format("2006-01-02T15:04:05.000Z")
	staleBefore := now.Add(-staleUploadingReplicaAge).Format("2006-01-02T15:04:05.000Z")
	rows, err := d.QueryContext(ctx, `
		SELECT fs.file_id, fs.endpoint_id, fs.state, fs.retry_count,
		       EXISTS(SELECT 1 FROM files f WHERE f.id = fs.file_id AND f.deleted_at IS NOT NULL)
		FROM file_s3 fs
		WHERE (
			fs.state IN ('upload_failed', 'delete_failed')
			AND (fs.next_retry_at IS NULL OR fs.next_retry_at <= ?)
		) OR (
			fs.state = 'uploading' AND fs.updated_at <= ?
		) OR (
			fs.state <> 'deleted'
			AND EXISTS(SELECT 1 FROM files f WHERE f.id = fs.file_id AND f.deleted_at IS NOT NULL)
		)
		ORDER BY fs.next_retry_at ASC LIMIT 10`,
		nowStr, staleBefore,
	)
	if err != nil {
		return "", err
	}

	// Collect first, then close the cursor before DB loads and S3 I/O. This
	// avoids deadlocks on single-connection databases and pinned pool connections.
	type repairRow struct {
		fileID      int64
		endpointID  string
		state       string
		retryCount  int
		fileDeleted bool
	}
	var due []repairRow
	for rows.Next() {
		var r repairRow
		if err := rows.Scan(&r.fileID, &r.endpointID, &r.state, &r.retryCount, &r.fileDeleted); err != nil {
			_ = rows.Close()
			return "", err
		}
		due = append(due, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return "", err
	}
	if err := rows.Close(); err != nil {
		return "", err
	}

	repaired := 0
	var errs []error
	for _, r := range due {
		if r.fileDeleted || r.state == string(ReplicaStateDeleteFailed) {
			rec, err := s.loadFileRecordContext(ctx, r.fileID)
			if err != nil {
				errs = append(errs, err)
				log.Printf("media: ERROR repair sweep load delete %d/%s: %v", r.fileID, r.endpointID, err)
				continue
			}
			// Never delete an active file, even if its replica row has an
			// inconsistent delete_failed state. Move the row out of the due
			// window so this safety refusal cannot starve other repairs.
			if rec.DeletedAt == nil {
				const cause = "refusing to delete active file during repair sweep"
				log.Printf("media: ERROR repair sweep %d/%s: %s", r.fileID, r.endpointID, cause)
				nextRetry := now.Add(time.Minute).Format("2006-01-02T15:04:05.000Z")
				if err := s.updateReplicaState(ctx, `
					UPDATE file_s3 SET last_error = ?, next_retry_at = ?, updated_at = ?
					WHERE file_id = ? AND endpoint_id = ?`, cause, nextRetry, nowStr, r.fileID, r.endpointID); err != nil {
					errs = append(errs, err)
				}
				continue
			}
			var ep *EndpointConfig
			for i := range s.Config.Endpoints {
				if s.Config.Endpoints[i].ID == r.endpointID {
					ep = &s.Config.Endpoints[i]
					break
				}
			}
			if ep == nil {
				err := fmt.Errorf("unknown endpoint: %s", r.endpointID)
				errs = append(errs, err)
				log.Printf("media: ERROR repair sweep delete %d/%s: %v", r.fileID, r.endpointID, err)
				continue
			}
			if err := s.deleteReplica(ctx, &rec, *ep); err != nil {
				errs = append(errs, err)
				log.Printf("media: ERROR repair sweep delete %d/%s: %v", r.fileID, r.endpointID, err)
				continue
			}
			repaired++
			continue
		}

		if _, err := s.repairReplica(ctx, r.fileID, r.endpointID); err != nil {
			log.Printf("media: repair sweep %d/%s: %v", r.fileID, r.endpointID, err)
			// Reschedule with backoff so a permanently failing row cannot
			// starve every failure queued behind the LIMIT 10 window.
			if rescheduleErr := s.rescheduleFailedRepairContext(ctx, r.fileID, r.endpointID, r.retryCount, err); rescheduleErr != nil {
				errs = append(errs, rescheduleErr)
			}
			continue
		}
		repaired++
	}
	return fmt.Sprintf("Repaired %d replicas", repaired), errors.Join(errs...)
}

// repairBackoff returns the retry delay after the given failed attempt
// count: exponential from one minute, capped at 24 hours.
func repairBackoff(failedAttempts int) time.Duration {
	shift := failedAttempts
	if shift > 11 { // 1m<<11 ≈ 34h; clamp below instead
		shift = 11
	}
	d := time.Minute << uint(shift)
	if d > 24*time.Hour {
		d = 24 * time.Hour
	}
	return d
}

// rescheduleFailedRepair pushes a failed repair's next attempt into the
// future and records the cause, so the sweep picks other rows meanwhile.
func (s *Service) rescheduleFailedRepair(fileID int64, endpointID string, retryCount int, cause error) error {
	return s.rescheduleFailedRepairContext(context.Background(), fileID, endpointID, retryCount, cause)
}

func (s *Service) rescheduleFailedRepairContext(ctx context.Context, fileID int64, endpointID string, retryCount int, cause error) error {
	causeStr := cause.Error()
	if len(causeStr) > 500 {
		causeStr = causeStr[:500]
	}
	now := time.Now().UTC()
	nowStr := now.Format("2006-01-02T15:04:05.000Z")
	nextStr := now.Add(repairBackoff(retryCount + 1)).Format("2006-01-02T15:04:05.000Z")
	if err := s.updateReplicaState(ctx, `
		UPDATE file_s3 SET state = ?, last_error = ?, last_attempt_at = ?, retry_count = retry_count + 1,
		                  next_retry_at = ?, updated_at = ?
		WHERE file_id = ? AND endpoint_id = ?`,
		string(ReplicaStateUploadFailed), causeStr, nowStr, nextStr, nowStr, fileID, endpointID,
	); err != nil {
		log.Printf("media: ERROR repair sweep %d/%s reschedule: %v", fileID, endpointID, err)
		return fmt.Errorf("reschedule repair for file %d/%s: %w", fileID, endpointID, err)
	}
	return nil
}

func (s *Service) repairReplica(ctx context.Context, fileID int64, endpointID string) (string, error) {
	// Find the endpoint config
	var ep *EndpointConfig
	for i := range s.Config.Endpoints {
		if s.Config.Endpoints[i].ID == endpointID {
			ep = &s.Config.Endpoints[i]
			break
		}
	}
	if ep == nil {
		return "", fmt.Errorf("unknown endpoint: %s", endpointID)
	}

	// Load file record to get key and cached data
	rec, err := s.loadFileRecordContext(ctx, fileID)
	if err != nil {
		return "", err
	}
	if rec.DeletedAt != nil {
		return "File deleted, skipping repair", nil
	}

	// Get encrypted data from cache or another replica. Reads are bounded to
	// the plausible ciphertext size and VERIFIED against the record's
	// ciphertext_sha256 before any re-upload: previously repair re-uploaded
	// unverified bytes from any endpoint with an unbounded io.ReadAll — a
	// compromised endpoint could poison every replica (and OOM the server).
	maxCT := plausibleCiphertextSize(rec.SizeBytes)
	var ctData []byte
	ctReader, cacheErr := s.Cache.Open(fileID, rec.CiphertextSHA256)
	if cacheErr == nil {
		ctData, err = readAndVerifyCiphertext(ctReader, maxCT, rec.CiphertextSHA256)
		_ = ctReader.Close()
		if err != nil {
			return "", fmt.Errorf("read cache: %w", err)
		}
	} else {
		// Fall back to another healthy replica
		for _, otherEP := range s.Config.Endpoints {
			if otherEP.ID == endpointID {
				continue
			}
			body, getErr := s.Store.Get(ctx, otherEP, rec.StorageKey)
			if getErr != nil {
				log.Printf("media: repair source file %d from %s: %v", fileID, otherEP.ID, getErr)
				continue
			}
			ctData, err = readAndVerifyCiphertext(body, maxCT, rec.CiphertextSHA256)
			_ = body.Close()
			if err == nil {
				break
			}
			log.Printf("media: ERROR read repair source file %d from %s: %v", fileID, otherEP.ID, err)
		}
	}

	if len(ctData) == 0 {
		return "", fmt.Errorf("no source for repair of file %d", fileID)
	}

	etag, err := s.Store.Put(ctx, *ep, rec.StorageKey, bytes.NewReader(ctData), int64(len(ctData)))
	if err != nil {
		return "", fmt.Errorf("repair upload: %w", err)
	}

	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	dbErr := s.updateReplicaState(ctx, `
		UPDATE file_s3 SET state = ?, etag = ?, last_success_at = ?, last_attempt_at = ?,
		                  next_retry_at = NULL, retry_count = retry_count + 1, updated_at = ?
		WHERE file_id = ? AND endpoint_id = ?`,
		string(ReplicaStateUploaded), etag, now, now, now, fileID, endpointID,
	)
	if dbErr != nil {
		return "", dbErr
	}

	return fmt.Sprintf("Repaired file %d on %s", fileID, endpointID), nil
}

// jsonUnmarshal unmarshals JSON data into v.
func jsonUnmarshal(data []byte, v interface{}) error {
	return json.Unmarshal(data, v)
}
