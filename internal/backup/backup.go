package backup

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/mattn/go-sqlite3"

	"github.com/i5heu/MentisEterna/internal/media"
)

// BackupStats holds summary statistics about stored backups.
type BackupStats struct {
	Count          int   `json:"count"`
	TotalSizeBytes int64 `json:"total_size_bytes"`
}

// Service orchestrates encrypted database backups to S3-compatible storage.
// It uses SQLite's Online Backup API for safe, consistent snapshots of a
// running WAL-mode database, then encrypts with AES-256-GCM and uploads to
// all configured S3 endpoints.
type Service struct {
	DB        *sql.DB
	Store     media.ReplicaStore
	Endpoints []media.EndpointConfig
	Key       []byte // 32-byte AES-256 key
}

// NewService creates a new backup Service.
func NewService(db *sql.DB, store media.ReplicaStore, endpoints []media.EndpointConfig, key []byte) *Service {
	return &Service{
		DB:        db,
		Store:     store,
		Endpoints: endpoints,
		Key:       key,
	}
}

// Run performs a full backup: safe snapshot → encrypt → upload to all S3 endpoints.
// The bundle is built and encrypted through temp files with the chunked
// streaming format, so peak memory stays bounded regardless of backup size
// (the legacy in-memory path OOMed on multi-gigabyte instances).
// Returns the S3 key of the uploaded backup on success. A partial upload
// (some endpoints failed) still returns the key: the job succeeds, the
// failure is logged per endpoint, and Purge's freshness gate keeps a
// lagging endpoint's backups safe until it catches up.
func (s *Service) Run(ctx context.Context) (string, error) {
	log.Printf("backup: starting")
	start := time.Now()

	// Step 1: Create a safe, consistent snapshot via SQLite Backup API.
	snapshot, err := s.snapshot()
	if err != nil {
		return "", fmt.Errorf("snapshot: %w", err)
	}
	log.Printf("backup: snapshot complete (%d bytes in %v)", len(snapshot), time.Since(start))

	// Step 2: Build a self-contained backup bundle (DB snapshot plus all
	// active media ciphertext objects referenced by that snapshot) into a
	// temp file, streaming one media object at a time.
	bundleStart := time.Now()
	bundlePath, mediaCount, err := s.buildBundleToPath(ctx, snapshot)
	if err != nil {
		return "", fmt.Errorf("bundle: %w", err)
	}
	defer func() { _ = os.Remove(bundlePath) }()
	bundleSize := fileSize(bundlePath)
	log.Printf("backup: bundled %d media object(s) (%d bytes in %v)", mediaCount, bundleSize, time.Since(bundleStart))

	// Step 3: Encrypt with the chunked streaming format into another temp
	// file (each chunk individually AES-256-GCM authenticated).
	encStart := time.Now()
	encPath, err := s.encryptFileToPath(bundlePath)
	if err != nil {
		return "", fmt.Errorf("encrypt: %w", err)
	}
	defer func() { _ = os.Remove(encPath) }()
	log.Printf("backup: encrypted (%d bytes in %v)", fileSize(encPath), time.Since(encStart))

	// Step 4: Upload to each configured S3 endpoint.
	remoteKey := backupObjectKey(time.Now().UTC())
	uploaded := 0
	for _, ep := range s.Endpoints {
		upStart := time.Now()
		f, err := os.Open(encPath)
		if err != nil {
			log.Printf("backup: open encrypted bundle for %s: %v", ep.ID, err)
			continue
		}
		etag, err := s.Store.Put(ctx, ep, remoteKey, f, fileSize(encPath))
		_ = f.Close()
		if err != nil {
			log.Printf("backup: upload to %s failed: %v", ep.ID, err)
			continue
		}
		uploaded++
		log.Printf("backup: uploaded to %s etag=%s key=%s (%v)", ep.ID, etag, remoteKey, time.Since(upStart))
	}

	if uploaded == 0 {
		return "", fmt.Errorf("all %d endpoint uploads failed", len(s.Endpoints))
	}
	if uploaded < len(s.Endpoints) {
		log.Printf("backup: WARNING: uploaded to %d/%d endpoints — the failed endpoint(s) keep their existing backups until they catch up (purge is gated)",
			uploaded, len(s.Endpoints))
	}

	log.Printf("backup: complete in %v (key=%s)", time.Since(start), remoteKey)
	return remoteKey, nil
}

// fileSize returns the size of path, or 0 when it cannot be stated.
func fileSize(path string) int64 {
	st, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return st.Size()
}

// encryptFileToPath streams path through the chunked streaming encryptor
// into a new temp file.
func (s *Service) encryptFileToPath(path string) (string, error) {
	src, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open plaintext bundle: %w", err)
	}
	defer func() { _ = src.Close() }()

	dst, err := os.CreateTemp("", "mentis-backup-enc-*")
	if err != nil {
		return "", fmt.Errorf("create encrypted temp: %w", err)
	}
	dstPath := dst.Name()
	if err := EncryptToWriterStream(src, dst, s.Key); err != nil {
		_ = dst.Close()
		_ = os.Remove(dstPath)
		return "", err
	}
	if err := dst.Sync(); err != nil {
		_ = dst.Close()
		_ = os.Remove(dstPath)
		return "", fmt.Errorf("sync encrypted temp: %w", err)
	}
	if err := dst.Close(); err != nil {
		_ = os.Remove(dstPath)
		return "", fmt.Errorf("close encrypted temp: %w", err)
	}
	return dstPath, nil
}

// Purge performs retention-based cleanup of old backups across all configured
// S3 endpoints. It lists all backups under the "backups/" prefix, applies the
// retention policy, and deletes backups that should be expired.
//
// Purge processes each endpoint independently — a failure on one endpoint does
// not prevent cleanup on others.
//
// Freshness gate: an endpoint that does NOT hold the newest backup known to
// any endpoint is skipped entirely. Run can partially fail (an endpoint was
// down); if its stale copies were still purged by wall-clock age, a flaky
// endpoint could be cleaned down to zero backups. Skipped endpoints keep
// accumulating backups until a later Run catches them up, then one purge
// reclaims the surplus.
//
// Returns a summary string describing how many backups were deleted on each
// endpoint.
func (s *Service) Purge(ctx context.Context) (string, error) {
	log.Printf("backup/purge: starting retention cleanup")
	start := time.Now()

	policy := DefaultRetentionPolicy()
	now := time.Now().UTC()

	// First pass: list every endpoint so the newest key is known before
	// anything is deleted.
	keysByEndpoint := make(map[string][]string, len(s.Endpoints))
	listFailed := make(map[string]bool, len(s.Endpoints))
	newestKey := ""
	for _, ep := range s.Endpoints {
		keys, err := s.Store.List(ctx, ep, "backups/")
		if err != nil {
			log.Printf("backup/purge: list on %s failed: %v", ep.ID, err)
			listFailed[ep.ID] = true
			continue
		}
		keysByEndpoint[ep.ID] = keys
		for _, k := range keys {
			if k > newestKey {
				newestKey = k
			}
		}
	}

	var parts []string
	totalDeleted := 0

	for _, ep := range s.Endpoints {
		if listFailed[ep.ID] {
			parts = append(parts, fmt.Sprintf("%s: list error", ep.ID))
			continue
		}
		keys := keysByEndpoint[ep.ID]

		if len(keys) == 0 {
			log.Printf("backup/purge: no backups found on %s", ep.ID)
			parts = append(parts, fmt.Sprintf("%s: 0 found, 0 deleted", ep.ID))
			continue
		}

		// Freshness gate: this endpoint missed the latest backup — its
		// copies are the only ones it has, so nothing may be deleted.
		if newestKey != "" && !containsKey(keys, newestKey) {
			log.Printf("backup/purge: %s is missing the newest backup %s — skipping cleanup until it catches up (has %d backups)",
				ep.ID, newestKey, len(keys))
			parts = append(parts, fmt.Sprintf("%s: skipped (behind newest backup, %d kept)", ep.ID, len(keys)))
			continue
		}

		_, toDelete := ClassifyBackups(keys, now, policy)

		log.Printf("backup/purge: %s has %d total backups, %d to delete",
			ep.ID, len(keys), len(toDelete))

		deleted := 0
		for _, key := range toDelete {
			if err := s.Store.Delete(ctx, ep, key); err != nil {
				log.Printf("backup/purge: delete %s on %s failed: %v", key, ep.ID, err)
				continue
			}
			deleted++
			log.Printf("backup/purge: deleted %s from %s", key, ep.ID)
		}
		totalDeleted += deleted
		parts = append(parts, fmt.Sprintf("%s: %d found, %d deleted", ep.ID, len(keys), deleted))
	}

	log.Printf("backup/purge: complete in %v (%d total deleted)", time.Since(start), totalDeleted)
	return fmt.Sprintf("Retention purge: %s", strings.Join(parts, "; ")), nil
}

// containsKey reports whether keys contains key.
func containsKey(keys []string, key string) bool {
	for _, k := range keys {
		if k == key {
			return true
		}
	}
	return false
}

// Stats returns the total count and size of all backup objects across all
// configured S3 endpoints. Objects are deduplicated by key so each logical
// backup is counted once even if replicated to multiple endpoints.
func (s *Service) Stats(ctx context.Context) (*BackupStats, error) {
	seen := map[string]bool{}
	stats := &BackupStats{}

	for _, ep := range s.Endpoints {
		objects, err := s.Store.ListObjects(ctx, ep, "backups/")
		if err != nil {
			log.Printf("backup/stats: list on %s failed: %v", ep.ID, err)
			continue
		}
		for _, obj := range objects {
			if seen[obj.Key] {
				continue
			}
			seen[obj.Key] = true
			stats.Count++
			stats.TotalSizeBytes += obj.Size
		}
	}

	return stats, nil
}

// snapshot creates a consistent point-in-time copy of the database using
// SQLite's Online Backup API. It copies to a temporary file, reads it into
// memory, and cleans up. This is safe to run while the database is being
// written to (WAL mode).
func (s *Service) snapshot() ([]byte, error) {
	// Create a temp file for the backup destination.
	tmpFile, err := os.CreateTemp("", "mentis-backup-*.db")
	if err != nil {
		return nil, fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	defer func() { _ = os.Remove(tmpPath) }()

	// Open the temp file as a plain SQLite database (no WAL, no VSS).
	dstDB, err := sql.Open("sqlite3", tmpPath)
	if err != nil {
		return nil, fmt.Errorf("open destination db: %w", err)
	}
	dstDB.SetMaxOpenConns(1)

	// Use a single connection from source and destination.
	srcConn, err := s.DB.Conn(context.Background())
	if err != nil {
		_ = dstDB.Close()
		return nil, fmt.Errorf("acquire source connection: %w", err)
	}
	defer func() { _ = srcConn.Close() }()

	dstConn, err := dstDB.Conn(context.Background())
	if err != nil {
		_ = dstDB.Close()
		return nil, fmt.Errorf("acquire destination connection: %w", err)
	}
	defer func() { _ = dstConn.Close() }()

	// Execute the backup using raw SQLite connections.
	err = srcConn.Raw(func(srcRaw interface{}) error {
		srcSQLite := srcRaw.(*sqlite3.SQLiteConn)

		return dstConn.Raw(func(dstRaw interface{}) error {
			dstSQLite := dstRaw.(*sqlite3.SQLiteConn)

			bk, bkErr := dstSQLite.Backup("main", srcSQLite, "main")
			if bkErr != nil {
				return fmt.Errorf("backup init: %w", bkErr)
			}

			// Step(-1) copies all remaining pages in a single call.
			done, stepErr := bk.Step(-1)
			if stepErr != nil {
				_ = bk.Finish()
				return fmt.Errorf("backup step: %w", stepErr)
			}
			if !done {
				_ = bk.Finish()
				return fmt.Errorf("backup: Step(-1) returned not done")
			}

			if finishErr := bk.Finish(); finishErr != nil {
				return fmt.Errorf("backup finish: %w", finishErr)
			}
			return nil
		})
	})

	// Close connections so all data is flushed to the temp file.
	// Errors here surface as a broken snapshot read below.
	_ = dstConn.Close()
	_ = srcConn.Close()
	_ = dstDB.Close()

	if err != nil {
		return nil, err
	}

	// Read the temp file into memory.
	data, err := os.ReadFile(tmpPath)
	if err != nil {
		return nil, fmt.Errorf("read snapshot file: %w", err)
	}

	return data, nil
}
