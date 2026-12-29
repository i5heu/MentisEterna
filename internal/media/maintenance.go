package media

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/i5heu/MentisEterna/internal/jobs"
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
func (s *Service) PendingInlineCleanupTask(_ context.Context, rt *jobs.RunContext) (string, error) {
	d := rt.DB
	cutoff := time.Now().UTC().Add(-1 * time.Hour).Format("2006-01-02T15:04:05.000Z")
	rows, err := d.Query(`
		SELECT f.id FROM files f
		WHERE f.pending_inline_at IS NOT NULL AND f.pending_inline_at <= ? AND f.deleted_at IS NULL
		AND NOT EXISTS (SELECT 1 FROM files_refs fr WHERE fr.file_id = f.id)
	`, cutoff)
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }()

	var fileIDs []int64
	for rows.Next() {
		var fid int64
		if err := rows.Scan(&fid); err != nil {
			return "", err
		}
		fileIDs = append(fileIDs, fid)
	}

	if len(fileIDs) == 0 {
		return "No abandoned pending-inline files to clean up", nil
	}

	// Soft-delete
	if err := s.SoftDeleteFiles(fileIDs); err != nil {
		return "", err
	}

	return fmt.Sprintf("Cleaned up %d abandoned pending-inline files", len(fileIDs)), nil
}

func (s *Service) deleteReplicas(ctx context.Context, fileID int64) (string, error) {
	rec, err := s.loadFileRecord(fileID)
	if err != nil {
		return "", err
	}

	// Delete from cache
	_ = s.Cache.Delete(fileID, rec.CiphertextSHA256)

	// Delete from all endpoints
	var deleted, failed int
	for _, ep := range s.Config.Endpoints {
		err := s.Store.Delete(ctx, ep, rec.StorageKey)
		now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
		if err != nil {
			failed++
			_, _ = s.DB.Exec(`
				UPDATE file_s3 SET state = ?, last_error = ?, last_attempt_at = ?, updated_at = ?
				WHERE file_id = ? AND endpoint_id = ?`,
				string(ReplicaStateDeleteFailed), err.Error(), now, now, fileID, ep.ID,
			)
		} else {
			deleted++
			_, _ = s.DB.Exec(`
				UPDATE file_s3 SET state = ?, last_success_at = ?, last_attempt_at = ?, updated_at = ?
				WHERE file_id = ? AND endpoint_id = ?`,
				string(ReplicaStateDeleted), now, now, now, fileID, ep.ID,
			)
		}
	}

	return fmt.Sprintf("Deleted file %d: %d replicas removed, %d failed", fileID, deleted, failed), nil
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

// DeleteUnknownS3Files lists all objects under files/ on each configured
// endpoint, compares them against the active storage_key values in the DB,
// and permanently deletes objects no longer referenced. Deleted objects are
// logged and cannot be recovered.
func (s *Service) DeleteUnknownS3Files(ctx context.Context) (*DeleteUnknownS3FilesResult, error) {
	// Collect known storage keys (active files not soft-deleted).
	rows, err := s.DB.Query(`SELECT storage_key FROM files WHERE deleted_at IS NULL`)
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
	_ = rows.Close()

	var totalDeleted int
	var allErrors []string
	result := &DeleteUnknownS3FilesResult{}

	for _, ep := range s.Config.Endpoints {
		epResult := EndpointDeleteResult{Endpoint: ep.ID}

		keys, err := s.Store.List(ctx, ep, "files/")
		if err != nil {
			epResult.Error = err.Error()
			result.ByEndpoint = append(result.ByEndpoint, epResult)
			allErrors = append(allErrors, fmt.Sprintf("%s: list error: %v", ep.ID, err))
			continue
		}

		for _, key := range keys {
			if known[key] {
				continue
			}
			if err := s.Store.Delete(ctx, ep, key); err != nil {
				allErrors = append(allErrors, fmt.Sprintf("%s: delete %s: %v", ep.ID, key, err))
				continue
			}
			epResult.Deleted++
			totalDeleted++
			log.Printf("media/cleanup: deleted unknown S3 object %s from %s", key, ep.ID)
		}

		result.ByEndpoint = append(result.ByEndpoint, epResult)
	}

	result.Deleted = totalDeleted
	if len(allErrors) > 0 {
		result.Errors = allErrors
	}

	return result, nil
}
