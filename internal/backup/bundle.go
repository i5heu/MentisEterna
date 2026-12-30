package backup

import (
	"archive/tar"
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/i5heu/MentisEterna/internal/media"
)

const (
	bundleMagic        = "MENTISETERNA-BACKUP-BUNDLE\n"
	bundleVersion      = 1
	bundleManifestPath = "manifest.json"
	bundleDBPath       = "db.sqlite3"
	bundleMediaPrefix  = "media/"

	// maxBundleManifestBytes bounds metadata allocations while restoring an
	// untrusted bundle. It is deliberately much larger than a typical personal
	// library's media manifest without permitting an unbounded io.ReadAll.
	maxBundleManifestBytes = 16 << 20
)

var errBundleManifestTooLarge = errors.New("bundle manifest exceeds size limit")

type bundleManifest struct {
	Version   int                `json:"version"`
	CreatedAt string             `json:"created_at"`
	DBPath    string             `json:"db_path"`
	Media     []bundleMediaEntry `json:"media"`
}

type bundleMediaEntry struct {
	FileID           int64  `json:"file_id"`
	StorageKey       string `json:"storage_key"`
	CiphertextSHA256 string `json:"ciphertext_sha256"`
}

type RestoreResult struct {
	Format      string
	DBBytes     int
	MediaFiles  int
	MediaCopies int
}

// buildBundleToPath builds the self-contained backup bundle (DB snapshot plus
// all active media ciphertext objects referenced by that snapshot) into a
// fresh temp file. The database and one media object at a time are copied from
// files; only the media manifest and fixed-size I/O buffers occupy memory.
// The caller owns the returned path and must remove it.
func (s *Service) buildBundleToPath(ctx context.Context, snapshotPath string) (string, int, error) {
	manifest, err := buildBundleManifest(ctx, snapshotPath)
	if err != nil {
		return "", 0, err
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return "", 0, fmt.Errorf("marshal manifest: %w", err)
	}
	if len(manifestBytes) > maxBundleManifestBytes {
		return "", 0, fmt.Errorf("%w: size %d exceeds limit %d", errBundleManifestTooLarge, len(manifestBytes), maxBundleManifestBytes)
	}

	bundleFile, err := os.CreateTemp("", "mentis-backup-bundle-*")
	if err != nil {
		return "", 0, fmt.Errorf("create bundle temp: %w", err)
	}
	bundlePath := bundleFile.Name()
	keep := false
	defer func() {
		if !keep {
			_ = bundleFile.Close()
			_ = os.Remove(bundlePath)
		}
	}()

	tw := tar.NewWriter(&contextWriter{ctx: ctx, writer: bundleFile})
	writeErr := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := io.WriteString(&contextWriter{ctx: ctx, writer: bundleFile}, bundleMagic); err != nil {
			return fmt.Errorf("write bundle magic: %w", err)
		}
		if err := writeTarFileContext(ctx, tw, bundleManifestPath, manifestBytes); err != nil {
			return err
		}
		if err := writeTarFileFromPath(ctx, tw, snapshotPath, bundleDBPath); err != nil {
			return err
		}
		for _, item := range manifest.Media {
			if err := ctx.Err(); err != nil {
				return err
			}
			mediaPath, _, err := s.fetchMediaToTempFile(ctx, item.StorageKey, item.CiphertextSHA256)
			if err != nil {
				return err
			}
			err = writeTarFileFromPath(ctx, tw, mediaPath, bundleMediaPrefix+item.StorageKey)
			_ = os.Remove(mediaPath)
			if err != nil {
				return err
			}
		}
		return nil
	}()
	if err := tw.Close(); err != nil && writeErr == nil {
		writeErr = fmt.Errorf("close tar writer: %w", err)
	}
	if err := bundleFile.Close(); err != nil && writeErr == nil {
		writeErr = fmt.Errorf("close bundle temp: %w", err)
	}
	if writeErr != nil {
		return "", 0, writeErr
	}
	keep = true
	return bundlePath, len(manifest.Media), nil
}

// buildBundleManifest reads active media metadata directly from the snapshot
// file. Query and row iteration honor ctx; no second temporary database copy or
// whole-database byte slice is created.
func buildBundleManifest(ctx context.Context, snapshotPath string) (*bundleManifest, error) {
	db, err := sql.Open("sqlite3", snapshotPath)
	if err != nil {
		return nil, fmt.Errorf("open snapshot db: %w", err)
	}
	db.SetMaxOpenConns(1)
	defer func() { _ = db.Close() }()

	rows, err := db.QueryContext(ctx, `
        SELECT id, storage_key, ciphertext_sha256
        FROM files
        WHERE deleted_at IS NULL
        ORDER BY id ASC
    `)
	if err != nil {
		return nil, fmt.Errorf("query backup media manifest: %w", err)
	}
	defer func() { _ = rows.Close() }()

	manifest := &bundleManifest{
		Version:   bundleVersion,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
		DBPath:    bundleDBPath,
	}

	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var item bundleMediaEntry
		if err := rows.Scan(&item.FileID, &item.StorageKey, &item.CiphertextSHA256); err != nil {
			return nil, fmt.Errorf("scan backup media manifest: %w", err)
		}
		manifest.Media = append(manifest.Media, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate backup media manifest: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	return manifest, nil
}

// fetchMediaToTempFile streams one media ciphertext object from the first
// healthy replica into a temp file, verifying its SHA-256 when expectedSHA is
// non-empty before handing it back. The caller owns the returned path.
func (s *Service) fetchMediaToTempFile(ctx context.Context, storageKey, expectedSHA string) (string, int64, error) {
	var lastErr error
	for _, ep := range s.Endpoints {
		if err := ctx.Err(); err != nil {
			return "", 0, fmt.Errorf("fetch media %s: %w", storageKey, err)
		}
		rc, err := s.Store.Get(ctx, ep, storageKey)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return "", 0, fmt.Errorf("fetch media %s: %w", storageKey, ctxErr)
			}
			lastErr = fmt.Errorf("%s: %w", ep.ID, err)
			continue
		}

		tmp, err := os.CreateTemp("", "mentis-backup-media-*")
		if err != nil {
			_ = rc.Close()
			return "", 0, fmt.Errorf("create media temp: %w", err)
		}
		tmpPath := tmp.Name()

		h := sha256.New()
		size, copyErr := copyWithContext(ctx, tmp, io.TeeReader(rc, h))
		closeErr := rc.Close()
		if cerr := tmp.Close(); copyErr == nil {
			copyErr = cerr
		}
		if copyErr != nil {
			_ = os.Remove(tmpPath)
			lastErr = fmt.Errorf("%s: read media %s: %w", ep.ID, storageKey, copyErr)
			if ctx.Err() != nil {
				return "", 0, fmt.Errorf("fetch media %s: %w", storageKey, lastErr)
			}
			continue
		}
		if closeErr != nil {
			_ = os.Remove(tmpPath)
			lastErr = fmt.Errorf("%s: close media %s: %w", ep.ID, storageKey, closeErr)
			if ctx.Err() != nil {
				return "", 0, fmt.Errorf("fetch media %s: %w", storageKey, lastErr)
			}
			continue
		}
		if err := ctx.Err(); err != nil {
			_ = os.Remove(tmpPath)
			return "", 0, fmt.Errorf("fetch media %s: %w", storageKey, err)
		}

		gotHex := hex.EncodeToString(h.Sum(nil))
		if expectedSHA != "" && gotHex != expectedSHA {
			_ = os.Remove(tmpPath)
			lastErr = fmt.Errorf("%s: media %s hash mismatch: got %s want %s", ep.ID, storageKey, gotHex, expectedSHA)
			continue
		}
		return tmpPath, size, nil
	}

	if lastErr == nil {
		lastErr = fmt.Errorf("media %s not found on any endpoint", storageKey)
	}
	return "", 0, fmt.Errorf("fetch media %s: %w", storageKey, lastErr)
}

// writeTarFile is the background-context form retained for small metadata
// writes and existing package users.
func writeTarFile(tw *tar.Writer, name string, data []byte) error {
	return writeTarFileContext(context.Background(), tw, name, data)
}

func writeTarFileContext(ctx context.Context, tw *tar.Writer, name string, data []byte) error {
	hdr := &tar.Header{
		Name:    name,
		Mode:    0o600,
		Size:    int64(len(data)),
		ModTime: time.Now().UTC(),
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return fmt.Errorf("write tar header %s: %w", name, err)
	}
	if _, err := tw.Write(data); err != nil {
		return fmt.Errorf("write tar body %s: %w", name, err)
	}
	return nil
}

// writeTarFileFromPath streams one file into a tar entry without buffering the
// file contents. The tar header size comes from stat, not from a memory buffer.
func writeTarFileFromPath(ctx context.Context, tw *tar.Writer, path, name string) (err error) {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open tar entry %s: %w", name, err)
	}
	defer func() {
		if closeErr := f.Close(); err == nil && closeErr != nil {
			err = fmt.Errorf("close tar entry %s: %w", name, closeErr)
		}
	}()

	st, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat tar entry %s: %w", name, err)
	}
	hdr := &tar.Header{
		Name:    name,
		Mode:    0o600,
		Size:    st.Size(),
		ModTime: time.Now().UTC(),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return fmt.Errorf("write tar header %s: %w", hdr.Name, err)
	}
	if _, err := copyWithContext(ctx, tw, f); err != nil {
		return fmt.Errorf("write tar body %s: %w", hdr.Name, err)
	}
	return nil
}

// RestorePayload restores a decrypted backup payload (bundle or legacy bare
// database) from the bundle stream. Current bundles spool the database and one
// media object at a time to temp files; manifest JSON is capped at
// maxBundleManifestBytes. Legacy one-shot encryption may still require
// whole-object memory in DecryptToPath, but RestorePayload itself never reads a
// whole database into memory.
//
// The restored database is written atomically: replica metadata is normalized
// in the spooled copy first, SQLite integrity_check must return "ok", then a
// temp file in the target directory is fsynced and renamed. Empty/invalid
// payloads, failures, and pre-rename cancellation leave existing output untouched.
func RestorePayload(ctx context.Context, bundle io.Reader, outputPath string, store media.ReplicaStore, endpoints []media.EndpointConfig) (RestoreResult, error) {
	if err := ctx.Err(); err != nil {
		return RestoreResult{}, err
	}
	br := bufio.NewReader(&contextReader{ctx: ctx, reader: bundle})
	head, err := br.Peek(len(bundleMagic))
	if ctxErr := ctx.Err(); ctxErr != nil {
		return RestoreResult{}, ctxErr
	}
	if err != nil || string(head) != bundleMagic {
		// Legacy bare-database backup: spool and validate it before the
		// atomic install so empty or non-SQLite input never replaces output.
		n, werr := restoreBareDatabaseContext(ctx, br, outputPath)
		if werr != nil {
			return RestoreResult{}, werr
		}
		return RestoreResult{
			Format:  "legacy-db",
			DBBytes: int(n),
		}, nil
	}

	// Consume the magic prefix; the rest is the tar stream.
	if _, err := io.CopyN(io.Discard, &contextReader{ctx: ctx, reader: br}, int64(len(bundleMagic))); err != nil {
		return RestoreResult{}, fmt.Errorf("skip bundle magic: %w", err)
	}
	tr := tar.NewReader(&contextReader{ctx: ctx, reader: br})

	var manifest bundleManifest
	var haveManifest bool
	var dbTempPath string
	var dbBytes int64
	defer func() { removeDatabaseTemp(dbTempPath) }()
	mediaSeen := map[string]bool{}
	uploadETags := map[string]map[string]string{}
	mediaSizes := map[string]int64{}

	for {
		if err := ctx.Err(); err != nil {
			return RestoreResult{}, err
		}
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return RestoreResult{}, fmt.Errorf("read bundle entry: %w", err)
		}

		switch hdr.Name {
		case bundleManifestPath:
			if hdr.Size > maxBundleManifestBytes {
				return RestoreResult{}, fmt.Errorf("read bundle manifest: %w: size %d exceeds limit %d", errBundleManifestTooLarge, hdr.Size, maxBundleManifestBytes)
			}
			body, err := io.ReadAll(&contextReader{ctx: ctx, reader: io.LimitReader(tr, maxBundleManifestBytes+1)})
			if err != nil {
				return RestoreResult{}, fmt.Errorf("read bundle manifest: %w", err)
			}
			if len(body) > maxBundleManifestBytes {
				return RestoreResult{}, fmt.Errorf("read bundle manifest: %w: limit %d", errBundleManifestTooLarge, maxBundleManifestBytes)
			}
			if err := json.Unmarshal(body, &manifest); err != nil {
				return RestoreResult{}, fmt.Errorf("parse bundle manifest: %w", err)
			}
			if manifest.Version != bundleVersion {
				return RestoreResult{}, fmt.Errorf("unsupported bundle version: %d", manifest.Version)
			}
			haveManifest = true
		case bundleDBPath:
			removeDatabaseTemp(dbTempPath)
			dbTempPath = ""
			tmp, err := os.CreateTemp("", "mentis-restore-db-*")
			if err != nil {
				return RestoreResult{}, fmt.Errorf("create database temp: %w", err)
			}
			dbTempPath = tmp.Name()
			n, copyErr := copyWithContext(ctx, tmp, tr)
			closeErr := tmp.Close()
			if copyErr != nil {
				return RestoreResult{}, fmt.Errorf("read bundled database: %w", copyErr)
			}
			if closeErr != nil {
				return RestoreResult{}, fmt.Errorf("close bundled database: %w", closeErr)
			}
			dbBytes = n
		default:
			if len(hdr.Name) > len(bundleMediaPrefix) && hdr.Name[:len(bundleMediaPrefix)] == bundleMediaPrefix {
				if !haveManifest {
					return RestoreResult{}, fmt.Errorf("bundle media entry %s encountered before manifest", hdr.Name)
				}
				storageKey := hdr.Name[len(bundleMediaPrefix):]
				expectedSHA, ok := manifestMediaHash(manifest, storageKey)
				if !ok {
					return RestoreResult{}, fmt.Errorf("bundle media entry %s not declared in manifest", storageKey)
				}

				tmpPath, size, err := spoolRestoreMedia(ctx, tr, storageKey, expectedSHA)
				if err != nil {
					return RestoreResult{}, err
				}
				mediaSeen[storageKey] = true
				mediaSizes[storageKey] = size
				err = func() error { // scope the open file
					f, err := os.Open(tmpPath)
					if err != nil {
						return fmt.Errorf("reopen bundled media %s: %w", storageKey, err)
					}
					defer func() { _ = f.Close() }()
					src := &contextReadSeeker{ctx: ctx, reader: f}
					for _, ep := range endpoints {
						if err := ctx.Err(); err != nil {
							return fmt.Errorf("restore media %s: %w", storageKey, err)
						}
						etag, err := store.Put(ctx, ep, storageKey, src, size)
						if err != nil {
							return fmt.Errorf("restore media %s to %s: %w", storageKey, ep.ID, err)
						}
						if _, err := src.Seek(0, io.SeekStart); err != nil {
							return fmt.Errorf("rewind bundled media %s: %w", storageKey, err)
						}
						if uploadETags[storageKey] == nil {
							uploadETags[storageKey] = map[string]string{}
						}
						uploadETags[storageKey][ep.ID] = etag
					}
					return nil
				}()
				_ = os.Remove(tmpPath)
				if err != nil {
					return RestoreResult{}, err
				}
			}
		}
	}

	if !haveManifest {
		return RestoreResult{}, fmt.Errorf("bundle missing manifest")
	}
	if dbTempPath == "" || dbBytes == 0 {
		return RestoreResult{}, fmt.Errorf("bundle missing database payload")
	}
	for _, item := range manifest.Media {
		if !mediaSeen[item.StorageKey] {
			return RestoreResult{}, fmt.Errorf("bundle missing media payload for %s", item.StorageKey)
		}
	}
	if int64(int(dbBytes)) != dbBytes {
		return RestoreResult{}, fmt.Errorf("bundled database is too large for restore metadata: %d bytes", dbBytes)
	}
	if err := ctx.Err(); err != nil {
		return RestoreResult{}, err
	}

	// Normalize only the spooled copy. The destination is not replaced until
	// this succeeds and the complete normalized file has been durably copied.
	if err := normalizeReplicaStateContext(ctx, dbTempPath, manifest.Media, endpoints, uploadETags, mediaSizes); err != nil {
		return RestoreResult{}, err
	}
	if err := validateRestoredDatabaseContext(ctx, dbTempPath); err != nil {
		return RestoreResult{}, err
	}
	dbFile, err := os.Open(dbTempPath)
	if err != nil {
		return RestoreResult{}, fmt.Errorf("reopen spooled database: %w", err)
	}
	_, writeErr := writeFileAtomicContext(ctx, outputPath, dbFile)
	_ = dbFile.Close()
	if writeErr != nil {
		return RestoreResult{}, writeErr
	}

	return RestoreResult{
		Format:      fmt.Sprintf("bundle-v%d", manifest.Version),
		DBBytes:     int(dbBytes),
		MediaFiles:  len(manifest.Media),
		MediaCopies: len(manifest.Media) * len(endpoints),
	}, nil
}

// restoreBareDatabaseContext spools a legacy bare-database payload, validates
// it, and only then atomically installs it at outputPath.
func restoreBareDatabaseContext(ctx context.Context, src io.Reader, outputPath string) (int64, error) {
	tmp, err := os.CreateTemp("", "mentis-restore-db-*")
	if err != nil {
		return 0, fmt.Errorf("create legacy database temp: %w", err)
	}
	tmpPath := tmp.Name()
	defer removeDatabaseTemp(tmpPath)

	n, copyErr := copyWithContext(ctx, tmp, src)
	closeErr := tmp.Close()
	if copyErr != nil {
		return 0, fmt.Errorf("read legacy database: %w", copyErr)
	}
	if closeErr != nil {
		return 0, fmt.Errorf("close legacy database temp: %w", closeErr)
	}
	if n == 0 {
		return 0, fmt.Errorf("legacy database payload is empty")
	}
	if err := validateRestoredDatabaseContext(ctx, tmpPath); err != nil {
		return 0, err
	}

	dbFile, err := os.Open(tmpPath)
	if err != nil {
		return 0, fmt.Errorf("reopen legacy database temp: %w", err)
	}
	written, writeErr := writeFileAtomicContext(ctx, outputPath, dbFile)
	_ = dbFile.Close()
	if writeErr != nil {
		return 0, writeErr
	}
	return written, nil
}

// validateRestoredDatabaseContext runs SQLite's full integrity check on the
// spooled copy before any destination replacement. QueryRow returns the first
// result row; any corruption report other than exactly "ok" is fatal.
func validateRestoredDatabaseContext(ctx context.Context, path string) error {
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		return fmt.Errorf("open restored database for integrity check: %w", err)
	}
	db.SetMaxOpenConns(1)
	defer func() { _ = db.Close() }()

	var result string
	if err := db.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&result); err != nil {
		return fmt.Errorf("restored database integrity_check: %w", err)
	}
	if result != "ok" {
		return fmt.Errorf("restored database integrity_check failed: %s", result)
	}
	return ctx.Err()
}

// spoolRestoreMedia streams one tar entry through SHA-256 into a temp file.
// The caller owns the returned path; every error path removes the partial file.
func spoolRestoreMedia(ctx context.Context, src io.Reader, storageKey, expectedSHA string) (string, int64, error) {
	tmp, err := os.CreateTemp("", "mentis-restore-media-*")
	if err != nil {
		return "", 0, fmt.Errorf("create media temp: %w", err)
	}
	tmpPath := tmp.Name()
	keep := false
	defer func() {
		if !keep {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	h := sha256.New()
	size, err := copyWithContext(ctx, tmp, io.TeeReader(src, h))
	if err != nil {
		return "", 0, fmt.Errorf("read bundled media %s: %w", storageKey, err)
	}
	if err := tmp.Close(); err != nil {
		return "", 0, fmt.Errorf("close bundled media %s: %w", storageKey, err)
	}
	gotHex := hex.EncodeToString(h.Sum(nil))
	if expectedSHA != "" && gotHex != expectedSHA {
		return "", 0, fmt.Errorf("bundled media %s hash mismatch: got %s want %s", storageKey, gotHex, expectedSHA)
	}
	if err := ctx.Err(); err != nil {
		return "", 0, fmt.Errorf("read bundled media %s: %w", storageKey, err)
	}
	keep = true
	return tmpPath, size, nil
}

func removeDatabaseTemp(path string) {
	if path == "" {
		return
	}
	_ = os.Remove(path)
	_ = os.Remove(path + "-wal")
	_ = os.Remove(path + "-shm")
	_ = os.Remove(path + "-journal")
}

// writeFileAtomic is the background-context form of writeFileAtomicContext.
func writeFileAtomic(path string, src io.Reader) (int64, error) {
	return writeFileAtomicContext(context.Background(), path, src)
}

// writeFileAtomicContext writes src to path atomically: temp file in the same
// directory, fsync, rename, fsync of the directory. Readers of path only ever
// see the old or the fully-written new file — never a truncated mix. Context
// cancellation before the rename removes the temp file and preserves the old
// output.
func writeFileAtomicContext(ctx context.Context, path string, src io.Reader) (int64, error) {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".restore-tmp-*")
	if err != nil {
		return 0, fmt.Errorf("create temp next to %s: %w", path, err)
	}
	tmpPath := tmp.Name()
	keep := false
	defer func() {
		if !keep {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	n, err := copyWithContext(ctx, tmp, src)
	if err != nil {
		return 0, fmt.Errorf("write restored database: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return 0, fmt.Errorf("write restored database: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		return 0, fmt.Errorf("sync restored database: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return 0, fmt.Errorf("close restored database: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		return 0, fmt.Errorf("chmod restored database: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return 0, fmt.Errorf("write restored database: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return 0, fmt.Errorf("rename restored database into place: %w", err)
	}
	keep = true
	// Make the rename itself durable. Directory sync is best-effort on
	// platforms that do not support syncing directories.
	if d, derr := os.Open(dir); derr == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return n, nil
}

// fileSizeOr returns the size of path, or 0 when it cannot be stated.
func fileSizeOr(path string) int64 {
	st, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return st.Size()
}

func manifestMediaHash(manifest bundleManifest, storageKey string) (string, bool) {
	for _, item := range manifest.Media {
		if item.StorageKey == storageKey {
			return item.CiphertextSHA256, true
		}
	}
	return "", false
}

// normalizeReplicaState is the background-context form used by package tests
// and callers that do not have a cancellation scope.
func normalizeReplicaState(outputPath string, mediaEntries []bundleMediaEntry, endpoints []media.EndpointConfig, uploadETags map[string]map[string]string, mediaSizes map[string]int64) error {
	return normalizeReplicaStateContext(context.Background(), outputPath, mediaEntries, endpoints, uploadETags, mediaSizes)
}

func normalizeReplicaStateContext(ctx context.Context, outputPath string, mediaEntries []bundleMediaEntry, endpoints []media.EndpointConfig, uploadETags map[string]map[string]string, mediaSizes map[string]int64) error {
	if len(mediaEntries) == 0 {
		return nil
	}

	db, err := sql.Open("sqlite3", outputPath)
	if err != nil {
		return fmt.Errorf("open restored database for replica sync: %w", err)
	}
	defer func() { _ = db.Close() }()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin replica sync transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `DELETE FROM file_s3 WHERE file_id IN (SELECT id FROM files WHERE deleted_at IS NULL)`); err != nil {
		return fmt.Errorf("clear restored replica rows: %w", err)
	}

	stmt, err := tx.PrepareContext(ctx, `
        INSERT INTO file_s3 (
            file_id, endpoint_id, state, remote_key, etag, ciphertext_size,
            retry_count, last_attempt_at, last_success_at, next_retry_at, updated_at
        )
        VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?, NULL, ?)
    `)
	if err != nil {
		return fmt.Errorf("prepare restored replica insert: %w", err)
	}
	defer func() { _ = stmt.Close() }()

	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	for _, item := range mediaEntries {
		size := mediaSizes[item.StorageKey]
		for _, ep := range endpoints {
			if err := ctx.Err(); err != nil {
				return err
			}
			etag := uploadETags[item.StorageKey][ep.ID]
			if _, err := stmt.ExecContext(
				ctx,
				item.FileID,
				ep.ID,
				string(media.ReplicaStateUploaded),
				item.StorageKey,
				etag,
				size,
				now,
				now,
				now,
			); err != nil {
				return fmt.Errorf("insert restored replica row for file %d endpoint %s: %w", item.FileID, ep.ID, err)
			}
		}
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit restored replica sync: %w", err)
	}
	return nil
}
