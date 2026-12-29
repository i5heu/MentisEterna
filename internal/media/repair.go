package media

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"time"

	"github.com/i5heu/MentisEterna/internal/jobs"
)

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

// RepairSweepTask finds and repairs all upload_failed replicas due for retry.
func (s *Service) RepairSweepTask(ctx context.Context, rt *jobs.RunContext) (string, error) {
	d := rt.DB
	rows, err := d.Query(`
		SELECT file_id, endpoint_id, retry_count FROM file_s3
		WHERE state = 'upload_failed' AND (next_retry_at IS NULL OR next_retry_at <= ?)
		ORDER BY next_retry_at ASC LIMIT 10`,
		time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
	)
	if err != nil {
		return "", err
	}

	// Collect first, repair after the cursor is closed: repairReplica
	// runs DB loads and S3 I/O, which must never happen inside an open
	// cursor (a single-connection database deadlocks on it, and a pooled
	// one pins a connection across slow network calls).
	type repairRow struct {
		fileID     int64
		endpointID string
		retryCount int
	}
	var due []repairRow
	for rows.Next() {
		var r repairRow
		if err := rows.Scan(&r.fileID, &r.endpointID, &r.retryCount); err != nil {
			_ = rows.Close()
			return "", err
		}
		due = append(due, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return "", err
	}
	_ = rows.Close()

	repaired := 0
	for _, r := range due {
		if _, err := s.repairReplica(ctx, r.fileID, r.endpointID); err != nil {
			log.Printf("media: repair sweep %d/%s: %v", r.fileID, r.endpointID, err)
			// Reschedule with backoff: without this, a permanently-failing
			// row keeps its past-due next_retry_at, sits at the front of
			// the LIMIT 10 selection forever, and starves every failure
			// queued behind it.
			s.rescheduleFailedRepair(r.fileID, r.endpointID, r.retryCount, err)
			continue
		}
		repaired++
	}
	return fmt.Sprintf("Repaired %d replicas", repaired), nil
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
func (s *Service) rescheduleFailedRepair(fileID int64, endpointID string, retryCount int, cause error) {
	causeStr := cause.Error()
	if len(causeStr) > 500 {
		causeStr = causeStr[:500]
	}
	now := time.Now().UTC()
	nowStr := now.Format("2006-01-02T15:04:05.000Z")
	nextStr := now.Add(repairBackoff(retryCount + 1)).Format("2006-01-02T15:04:05.000Z")
	if _, err := s.DB.Exec(`
		UPDATE file_s3 SET last_error = ?, last_attempt_at = ?, retry_count = retry_count + 1,
		                  next_retry_at = ?, updated_at = ?
		WHERE file_id = ? AND endpoint_id = ?`,
		causeStr, nowStr, nextStr, nowStr, fileID, endpointID,
	); err != nil {
		log.Printf("media: repair sweep %d/%s: reschedule: %v", fileID, endpointID, err)
	}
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
	rec, err := s.loadFileRecord(fileID)
	if err != nil {
		return "", err
	}
	if rec.DeletedAt != nil {
		return "File deleted, skipping repair", nil
	}

	// Get encrypted data from cache or another replica
	var ctData []byte
	ctReader, cacheErr := s.Cache.Open(fileID, rec.CiphertextSHA256)
	if cacheErr == nil {
		ctData, err = io.ReadAll(ctReader)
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
				continue
			}
			ctData, err = io.ReadAll(body)
			_ = body.Close()
			if err == nil {
				break
			}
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
	_, dbErr := s.DB.Exec(`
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
