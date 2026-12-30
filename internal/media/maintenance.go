package media

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/internal/sqliteutil"
)

// DeleteReplicaTask deletes a file from all replicas and cache.
func (s *Service) DeleteReplicaTask(ctx context.Context, rt *jobs.RunContext) (string, error) {
	payload := rt.Payload
	var p struct {
		FileID int64 `json:"file_id"`
	}
	if err := jsonUnmarshal(payload, &p); err != nil {
		return "", err
	}

	return s.deleteReplicas(ctx, p.FileID)
}

// PendingInlineCleanupTask deletes pending-inline files abandoned for >1 hour.
func (s *Service) PendingInlineCleanupTask(ctx context.Context, rt *jobs.RunContext) (string, error) {
	cutoff := time.Now().UTC().Add(-1 * time.Hour).Format("2006-01-02T15:04:05.000Z")
	var fileIDs []int64
	// Selection and soft deletion share one immediate transaction. A reference
	// or retryable upload created concurrently therefore cannot be missed between
	// a read-only selection and a separate delete transaction.
	err := sqliteutil.WithImmediate(ctx, rt.DB, func(tx sqliteutil.DBTX) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT f.id FROM files f
			WHERE f.pending_inline_at IS NOT NULL AND f.pending_inline_at <= ? AND f.deleted_at IS NULL
			AND NOT EXISTS (SELECT 1 FROM files_refs fr WHERE fr.file_id = f.id)
		`+pendingInlineUploadGuardSQL, cutoff)
		if err != nil {
			return err
		}
		for rows.Next() {
			var fid int64
			if err := rows.Scan(&fid); err != nil {
				_ = rows.Close()
				return err
			}
			fileIDs = append(fileIDs, fid)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if len(fileIDs) == 0 {
			return nil
		}
		return s.SoftDeleteFilesTx(ctx, tx, fileIDs)
	})
	if err != nil {
		return "", err
	}
	if len(fileIDs) == 0 {
		return "No abandoned pending-inline files to clean up", nil
	}
	if err := s.EnqueueFileDeletes(fileIDs); err != nil {
		return "", err
	}
	return fmt.Sprintf("Cleaned up %d abandoned pending-inline files", len(fileIDs)), nil
}

func (s *Service) deleteReplicas(ctx context.Context, fileID int64) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	rec, err := s.loadFileRecordContext(ctx, fileID)
	if err != nil {
		return "", err
	}
	// Live-file guard: replica deletion is only ever enqueued for soft-deleted
	// files. Without this check, a stale delete job retried after a DB restore
	// (which resurrects the file row) would destroy the cache and ALL replicas
	// of a live file — permanent loss.
	if rec.DeletedAt == nil {
		log.Printf("media: refusing replica delete for file %d: not soft-deleted (stale job after restore?)", fileID)
		return fmt.Sprintf("Skipped replica delete for file %d: file is not soft-deleted", fileID), nil
	}

	var errs []error
	if err := s.Cache.Delete(fileID, rec.CiphertextSHA256); err != nil {
		log.Printf("media: ERROR delete cache for file %d: %v (delete task will retry)", fileID, err)
		errs = append(errs, fmt.Errorf("delete cache for file %d: %w", fileID, err))
	}

	var deleted, failed int
	for _, ep := range s.Config.Endpoints {
		if err := s.deleteReplica(ctx, &rec, ep); err != nil {
			failed++
			errs = append(errs, err)
			continue
		}
		deleted++
	}

	result := fmt.Sprintf("Deleted file %d: %d replicas removed, %d failed", fileID, deleted, failed)
	return result, errors.Join(errs...)
}

// deleteReplica deletes one remote object and records a retryable state on
// every failure. Repeating a delete is safe because S3 treats missing objects
// as success, so a state-update failure cannot wedge the replica permanently.
func (s *Service) deleteReplica(ctx context.Context, rec *FileRecord, ep EndpointConfig) error {
	deleteErr := s.Store.Delete(ctx, ep, rec.StorageKey)
	nowTime := time.Now().UTC()
	now := nowTime.Format("2006-01-02T15:04:05.000Z")
	if deleteErr != nil {
		nextRetry := nowTime.Add(time.Minute).Format("2006-01-02T15:04:05.000Z")
		updateErr := s.updateReplicaState(ctx, `
			UPDATE file_s3
			SET state = ?, last_error = ?, last_attempt_at = ?, retry_count = retry_count + 1,
			    next_retry_at = ?, updated_at = ?
			WHERE file_id = ? AND endpoint_id = ?`,
			string(ReplicaStateDeleteFailed), deleteErr.Error(), now, nextRetry, now, rec.ID, ep.ID,
		)
		if updateErr != nil {
			log.Printf("media: ERROR record delete_failed for file %d/%s: %v", rec.ID, ep.ID, updateErr)
			return errors.Join(
				fmt.Errorf("delete file %d replica %s: %w", rec.ID, ep.ID, deleteErr),
				fmt.Errorf("record delete_failed for file %d/%s: %w", rec.ID, ep.ID, updateErr),
			)
		}
		return fmt.Errorf("delete file %d replica %s: %w", rec.ID, ep.ID, deleteErr)
	}

	if err := s.updateReplicaState(ctx, `
		UPDATE file_s3
		SET state = ?, last_error = NULL, last_success_at = ?, last_attempt_at = ?,
		    next_retry_at = NULL, updated_at = ?
		WHERE file_id = ? AND endpoint_id = ?`,
		string(ReplicaStateDeleted), now, now, now, rec.ID, ep.ID,
	); err != nil {
		log.Printf("media: ERROR record deleted for file %d/%s: %v (delete will be retried)", rec.ID, ep.ID, err)
		return fmt.Errorf("record deleted for file %d/%s: %w", rec.ID, ep.ID, err)
	}
	return nil
}

// DeleteUnknownS3FilesResult is returned by DeleteUnknownS3Files.
type DeleteUnknownS3FilesResult struct {
	Deleted    int                    `json:"deleted"`
	Errors     []string               `json:"errors,omitempty"`
	ByEndpoint []EndpointDeleteResult `json:"by_endpoint"`
}

// EndpointDeleteResult reports per-endpoint delete counts.
type EndpointDeleteResult struct {
	Endpoint string `json:"endpoint"`
	Deleted  int    `json:"deleted"`
	Error    string `json:"error,omitempty"`
}

const unknownS3DeleteGracePeriod = 25 * time.Hour

// DeleteUnknownS3Files lists objects under files/ on each configured endpoint
// and permanently deletes old objects with no active files row. The initial
// known-key read is only a fast path: every actual deletion gets a fresh
// ownership query immediately beforehand. Deleted objects are logged and
// cannot be recovered.
//
// Residual race: ownership can commit after that query but before Store.Delete;
// SQLite and S3 cannot perform one atomic conditional operation. Objects with
// no LastModified receive no age grace, and old timestamps, reused keys, or
// clock skew can defeat timestamp-based grace. Failed ownership lookups never
// authorize deletion.
func (s *Service) DeleteUnknownS3Files(ctx context.Context) (*DeleteUnknownS3FilesResult, error) {
	// Collect known storage keys (active files not soft-deleted).
	rows, err := s.DB.QueryContext(ctx, `SELECT storage_key FROM files WHERE deleted_at IS NULL`)
	if err != nil {
		return nil, fmt.Errorf("query known files: %w", err)
	}
	known := map[string]bool{}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan known file: %w", err)
		}
		known[k] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterate known files: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close known files: %w", err)
	}

	var totalDeleted int
	var allErrors []string
	result := &DeleteUnknownS3FilesResult{}
	now := time.Now().UTC()

	for _, ep := range s.Config.Endpoints {
		epResult := EndpointDeleteResult{Endpoint: ep.ID}

		objects, err := s.Store.ListObjects(ctx, ep, "files/")
		if err != nil {
			epResult.Error = err.Error()
			result.ByEndpoint = append(result.ByEndpoint, epResult)
			allErrors = append(allErrors, fmt.Sprintf("%s: list error: %v", ep.ID, err))
			continue
		}

		for _, obj := range objects {
			if known[obj.Key] {
				continue
			}
			if !obj.LastModified.IsZero() && now.Sub(obj.LastModified) < unknownS3DeleteGracePeriod {
				// Recent and future-dated objects are retained. A newly committed
				// upload therefore gets a full grace period even when its
				// ownership commit races the initial snapshot.
				continue
			}
			var active bool
			if err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(
				SELECT 1 FROM files WHERE storage_key = ? AND deleted_at IS NULL
			)`, obj.Key).Scan(&active); err != nil {
				epResult.Error = fmt.Sprintf("recheck ownership %s: %v", obj.Key, err)
				allErrors = append(allErrors, fmt.Sprintf("%s: %s", ep.ID, epResult.Error))
				continue
			}
			if active {
				continue
			}
			if err := s.Store.Delete(ctx, ep, obj.Key); err != nil {
				epResult.Error = fmt.Sprintf("delete %s: %v", obj.Key, err)
				allErrors = append(allErrors, fmt.Sprintf("%s: %s", ep.ID, epResult.Error))
				continue
			}
			epResult.Deleted++
			totalDeleted++
			log.Printf("media/cleanup: deleted unknown S3 object %s from %s", obj.Key, ep.ID)
		}

		result.ByEndpoint = append(result.ByEndpoint, epResult)
	}

	result.Deleted = totalDeleted
	if len(allErrors) > 0 {
		result.Errors = allErrors
	}

	return result, nil
}
