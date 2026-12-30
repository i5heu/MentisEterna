package backup

import (
	"context"
	"database/sql"
	"errors"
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

// ParseBackupTime extracts the UTC timestamp embedded in a backup object
// key (the exported form of parseBackupTime). The standalone restore tool
// (cmd/restore) uses it to bind the requested object key to the restored
// manifest's created_at — object-substitution detection (audit M10
// residual): the MEB1 AAD binds label+version+index but not the key, so a
// malicious endpoint can otherwise serve an older valid object for a
// requested key undetected.
func ParseBackupTime(key string) (time.Time, error) {
	return parseBackupTime(key)
}

// Run performs a full backup: safe snapshot → bundle → encrypt → upload to all
// S3 endpoints. The database, bundle, and encrypted object are streamed through
// temp files; memory use is bounded by the media manifest and fixed-size copy
// or crypto buffers, not by the database size.
//
// The returned key identifies the new object whenever at least one replica was
// uploaded. Any endpoint failure makes Run return a non-nil error, including
// for a partial upload; successful replicas are deliberately left in place.
// Purge's freshness gate keeps a lagging endpoint's older backups safe until
// that endpoint catches up.
func (s *Service) Run(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if len(s.Endpoints) == 0 {
		return "", fmt.Errorf("no backup endpoints configured")
	}

	log.Printf("backup: starting")
	start := time.Now()

	// Step 1: Create a safe, consistent snapshot via SQLite Backup API.
	snapshotPath, err := s.snapshot(ctx)
	if err != nil {
		return "", fmt.Errorf("snapshot: %w", err)
	}
	defer func() { removeDatabaseTemp(snapshotPath) }()
	log.Printf("backup: snapshot complete (%d bytes in %v)", fileSize(snapshotPath), time.Since(start))

	// Step 2: Build a self-contained backup bundle (DB snapshot plus all
	// active media ciphertext objects referenced by that snapshot) into a
	// temp file, streaming the database and one media object at a time.
	bundleStart := time.Now()
	bundlePath, mediaCount, err := s.buildBundleToPath(ctx, snapshotPath)
	if err != nil {
		return "", fmt.Errorf("bundle: %w", err)
	}
	defer func() { _ = os.Remove(bundlePath) }()
	bundleSize := fileSize(bundlePath)
	log.Printf("backup: bundled %d media object(s) (%d bytes in %v)", mediaCount, bundleSize, time.Since(bundleStart))

	// Step 3: Encrypt with the chunked streaming format into another temp
	// file (each chunk individually AES-256-GCM authenticated).
	encStart := time.Now()
	encPath, err := s.encryptFileToPathContext(ctx, bundlePath)
	if err != nil {
		return "", fmt.Errorf("encrypt: %w", err)
	}
	defer func() { _ = os.Remove(encPath) }()
	encInfo, err := os.Stat(encPath)
	if err != nil {
		return "", fmt.Errorf("stat encrypted bundle: %w", err)
	}
	encSize := encInfo.Size()
	log.Printf("backup: encrypted (%d bytes in %v)", encSize, time.Since(encStart))

	// Step 4: Upload to each configured S3 endpoint. Keep every successful
	// replica, but do not disguise a partial result as an unqualified success.
	remoteKey := backupObjectKey(time.Now().UTC())
	uploaded := 0
	var uploadErrs []error
	for _, ep := range s.Endpoints {
		if err := ctx.Err(); err != nil {
			uploadErrs = append(uploadErrs, err)
			break
		}

		upStart := time.Now()
		f, err := os.Open(encPath)
		if err != nil {
			wrapped := fmt.Errorf("%s: open encrypted bundle: %w", ep.ID, err)
			uploadErrs = append(uploadErrs, wrapped)
			log.Printf("backup: open encrypted bundle for %s: %v", ep.ID, err)
			continue
		}
		src := &contextReadSeeker{ctx: ctx, reader: f}
		etag, putErr := s.Store.Put(ctx, ep, remoteKey, src, encSize)
		_ = f.Close()
		if putErr != nil {
			wrapped := fmt.Errorf("%s: %w", ep.ID, putErr)
			uploadErrs = append(uploadErrs, wrapped)
			log.Printf("backup: upload to %s failed: %v", ep.ID, putErr)
			if ctxErr := ctx.Err(); ctxErr != nil {
				if !errors.Is(putErr, ctxErr) {
					uploadErrs = append(uploadErrs, ctxErr)
				}
				break
			}
			continue
		}
		uploaded++
		log.Printf("backup: uploaded to %s etag=%s key=%s (%v)", ep.ID, etag, remoteKey, time.Since(upStart))
	}

	if len(uploadErrs) != 0 {
		joined := errors.Join(uploadErrs...)
		if uploaded == 0 {
			return "", fmt.Errorf("all %d endpoint uploads failed: %w", len(s.Endpoints), joined)
		}
		return remoteKey, fmt.Errorf("backup %s uploaded to only %d/%d endpoints: %w", remoteKey, uploaded, len(s.Endpoints), joined)
	}
	if err := ctx.Err(); err != nil {
		if uploaded == 0 {
			return "", err
		}
		return remoteKey, fmt.Errorf("backup %s context ended after %d/%d uploads: %w", remoteKey, uploaded, len(s.Endpoints), err)
	}

	log.Printf("backup: complete in %v (key=%s, replicas=%d/%d)", time.Since(start), remoteKey, uploaded, len(s.Endpoints))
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

// encryptFileToPath streams path through the chunked streaming encryptor into
// a new temp file. New code that has a context should use
// encryptFileToPathContext.
func (s *Service) encryptFileToPath(path string) (string, error) {
	return s.encryptFileToPathContext(context.Background(), path)
}

// encryptFileToPathContext is the cancellation-aware form of
// encryptFileToPath. The caller owns the returned path and must remove it.
func (s *Service) encryptFileToPathContext(ctx context.Context, path string) (string, error) {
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
	keep := false
	defer func() {
		if !keep {
			_ = dst.Close()
			_ = os.Remove(dstPath)
		}
	}()

	if err := EncryptToWriterStreamContext(ctx, src, dst, s.Key); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := dst.Sync(); err != nil {
		return "", fmt.Errorf("sync encrypted temp: %w", err)
	}
	if err := dst.Close(); err != nil {
		return "", fmt.Errorf("close encrypted temp: %w", err)
	}
	keep = true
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
	var newestTime time.Time
	for _, ep := range s.Endpoints {
		keys, err := s.Store.List(ctx, ep, "backups/")
		if err != nil {
			log.Printf("backup/purge: list on %s failed: %v", ep.ID, err)
			listFailed[ep.ID] = true
			continue
		}
		keysByEndpoint[ep.ID] = keys
		for _, k := range keys {
			// Only keys that parse as our own backups may define "newest":
			// a foreign object with a lexicographically larger key would
			// otherwise win the string comparison, fail the freshness gate on
			// every endpoint, and stop retention purging permanently.
			t, err := parseBackupTime(k)
			if err != nil {
				continue
			}
			if newestKey == "" || t.After(newestTime) {
				newestTime = t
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

const snapshotPagesPerStep = 128

// snapshot creates a consistent point-in-time copy of the database using
// SQLite's Online Backup API. It returns a temp-file path owned by the caller;
// the database is never read into a whole-file byte slice. Small stepped copies
// make context cancellation visible while the backup is in progress.
func (s *Service) snapshot(ctx context.Context) (string, error) {
	tmpFile, err := os.CreateTemp("", "mentis-backup-*.db")
	if err != nil {
		return "", fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmpFile.Name()
	if err := tmpFile.Close(); err != nil {
		removeDatabaseTemp(tmpPath)
		return "", fmt.Errorf("close temp file: %w", err)
	}

	if err := s.writeSnapshot(ctx, tmpPath); err != nil {
		removeDatabaseTemp(tmpPath)
		return "", err
	}
	return tmpPath, nil
}

// writeSnapshot fills path and closes all SQLite connections before returning,
// so the snapshot file is complete and self-contained when snapshot returns.
func (s *Service) writeSnapshot(ctx context.Context, path string) (err error) {
	dstDB, err := sql.Open("sqlite3", path)
	if err != nil {
		return fmt.Errorf("open destination db: %w", err)
	}
	dstDB.SetMaxOpenConns(1)
	defer func() {
		if closeErr := dstDB.Close(); err == nil && closeErr != nil {
			err = fmt.Errorf("close destination db: %w", closeErr)
		}
	}()

	srcConn, err := s.DB.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire source connection: %w", err)
	}
	defer func() {
		if closeErr := srcConn.Close(); err == nil && closeErr != nil {
			err = fmt.Errorf("close source connection: %w", closeErr)
		}
	}()

	dstConn, err := dstDB.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire destination connection: %w", err)
	}
	defer func() {
		if closeErr := dstConn.Close(); err == nil && closeErr != nil {
			err = fmt.Errorf("close destination connection: %w", closeErr)
		}
	}()

	err = srcConn.Raw(func(srcRaw interface{}) error {
		srcSQLite, ok := srcRaw.(*sqlite3.SQLiteConn)
		if !ok {
			return fmt.Errorf("source connection is not SQLite")
		}
		return dstConn.Raw(func(dstRaw interface{}) error {
			dstSQLite, ok := dstRaw.(*sqlite3.SQLiteConn)
			if !ok {
				return fmt.Errorf("destination connection is not SQLite")
			}
			return copySQLiteBackup(ctx, dstSQLite, srcSQLite)
		})
	})
	return err
}

// copySQLiteBackup copies a bounded number of pages per step. Finish runs on
// every path, including cancellation and step errors.
func copySQLiteBackup(ctx context.Context, dst, src *sqlite3.SQLiteConn) (err error) {
	bk, err := dst.Backup("main", src, "main")
	if err != nil {
		return fmt.Errorf("backup init: %w", err)
	}
	defer func() {
		if finishErr := bk.Finish(); err == nil && finishErr != nil {
			err = fmt.Errorf("backup finish: %w", finishErr)
		}
	}()

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		remainingBefore := bk.Remaining()
		done, stepErr := bk.Step(snapshotPagesPerStep)
		if stepErr != nil {
			return fmt.Errorf("backup step: %w", stepErr)
		}
		if done {
			return nil
		}
		if bk.Remaining() == remainingBefore {
			return fmt.Errorf("backup step made no progress with %d pages remaining (database may be busy)", remainingBefore)
		}
	}
}
