package backup

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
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
)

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
// fresh temp file, fetching and hash-verifying one media object at a time.
// Peak memory is the snapshot plus one media object instead of the whole
// bundle. The caller owns the returned path and must remove it.
func (s *Service) buildBundleToPath(ctx context.Context, snapshot []byte) (string, int, error) {
	manifest, err := buildBundleManifest(snapshot)
	if err != nil {
		return "", 0, err
	}

	bundleFile, err := os.CreateTemp("", "mentis-backup-bundle-*")
	if err != nil {
		return "", 0, fmt.Errorf("create bundle temp: %w", err)
	}
	bundlePath := bundleFile.Name()

	tw := tar.NewWriter(bundleFile)
	writeErr := func() error {
		if _, err := bundleFile.WriteString(bundleMagic); err != nil {
			return fmt.Errorf("write bundle magic: %w", err)
		}
		manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
		if err != nil {
			return fmt.Errorf("marshal manifest: %w", err)
		}
		if err := writeTarFile(tw, bundleManifestPath, manifestBytes); err != nil {
			return err
		}
		if err := writeTarFile(tw, bundleDBPath, snapshot); err != nil {
			return err
		}
		for _, item := range manifest.Media {
			mediaPath, size, err := s.fetchMediaToTempFile(ctx, item.StorageKey, item.CiphertextSHA256)
			if err != nil {
				return err
			}
			err = func() error { // scope the open file
				f, err := os.Open(mediaPath)
				if err != nil {
					return fmt.Errorf("open fetched media %s: %w", item.StorageKey, err)
				}
				defer func() { _ = f.Close() }()
				hdr := &tar.Header{
					Name:    bundleMediaPrefix + item.StorageKey,
					Mode:    0o600,
					Size:    size,
					ModTime: time.Now().UTC(),
				}
				if err := tw.WriteHeader(hdr); err != nil {
					return fmt.Errorf("write tar header %s: %w", hdr.Name, err)
				}
				if _, err := io.Copy(tw, f); err != nil {
					return fmt.Errorf("write tar body %s: %w", hdr.Name, err)
				}
				return nil
			}()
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
		_ = os.Remove(bundlePath)
		return "", 0, writeErr
	}
	return bundlePath, len(manifest.Media), nil
}

func buildBundleManifest(snapshot []byte) (*bundleManifest, error) {
	db, tmpPath, err := openSnapshotDB(snapshot)
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(tmpPath) }()
	defer func() { _ = db.Close() }()

	rows, err := db.Query(`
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
		var item bundleMediaEntry
		if err := rows.Scan(&item.FileID, &item.StorageKey, &item.CiphertextSHA256); err != nil {
			return nil, fmt.Errorf("scan backup media manifest: %w", err)
		}
		manifest.Media = append(manifest.Media, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate backup media manifest: %w", err)
	}

	return manifest, nil
}

func openSnapshotDB(snapshot []byte) (*sql.DB, string, error) {
	tmpFile, err := os.CreateTemp("", "mentis-backup-snapshot-*.db")
	if err != nil {
		return nil, "", fmt.Errorf("create snapshot temp db: %w", err)
	}
	tmpPath := tmpFile.Name()
	if _, err := tmpFile.Write(snapshot); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return nil, "", fmt.Errorf("write snapshot temp db: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return nil, "", fmt.Errorf("close snapshot temp db: %w", err)
	}

	db, err := sql.Open("sqlite3", tmpPath)
	if err != nil {
		_ = os.Remove(tmpPath)
		return nil, "", fmt.Errorf("open snapshot temp db: %w", err)
	}
	return db, tmpPath, nil
}

// fetchMediaToTempFile streams one media ciphertext object from the first
// healthy replica into a temp file, verifying its SHA-256 against the
// manifest before handing it back. The caller owns the returned path.
func (s *Service) fetchMediaToTempFile(ctx context.Context, storageKey, expectedSHA string) (string, int64, error) {
	var lastErr error
	for _, ep := range s.Endpoints {
		rc, err := s.Store.Get(ctx, ep, storageKey)
		if err != nil {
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
		size, copyErr := io.Copy(tmp, io.TeeReader(rc, h))
		closeErr := rc.Close()
		if cerr := tmp.Close(); copyErr == nil {
			copyErr = cerr
		}
		if copyErr != nil {
			_ = os.Remove(tmpPath)
			lastErr = fmt.Errorf("%s: read media %s: %w", ep.ID, storageKey, copyErr)
			continue
		}
		if closeErr != nil {
			_ = os.Remove(tmpPath)
			lastErr = fmt.Errorf("%s: close media %s: %w", ep.ID, storageKey, closeErr)
			continue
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

func writeTarFile(tw *tar.Writer, name string, data []byte) error {
	hdr := &tar.Header{
		Name:    name,
		Mode:    0o600,
		Size:    int64(len(data)),
		ModTime: time.Now().UTC(),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return fmt.Errorf("write tar header %s: %w", name, err)
	}
	if _, err := tw.Write(data); err != nil {
		return fmt.Errorf("write tar body %s: %w", name, err)
	}
	return nil
}

// RestorePayload restores a decrypted backup payload (bundle or legacy bare
// database) from the bundle stream. The payload is consumed as a stream:
// only the manifest, the database snapshot, and one media object at a time
// are held in memory.
//
// The restored database is written atomically: temp file in the target
// directory, fsync, rename — a crash or full disk mid-write can never leave
// a truncated database at outputPath (an existing file is only replaced
// once the new copy is fully durable).
func RestorePayload(ctx context.Context, bundle io.Reader, outputPath string, store media.ReplicaStore, endpoints []media.EndpointConfig) (RestoreResult, error) {
	br := bufio.NewReader(bundle)
	head, err := br.Peek(len(bundleMagic))
	if err != nil || string(head) != bundleMagic {
		// Legacy bare-database backup: stream it to the output atomically.
		n, werr := writeFileAtomic(outputPath, br)
		if werr != nil {
			return RestoreResult{}, werr
		}
		return RestoreResult{
			Format:  "legacy-db",
			DBBytes: int(n),
		}, nil
	}

	// Consume the magic prefix; the rest is the tar stream.
	if _, err := io.CopyN(io.Discard, br, int64(len(bundleMagic))); err != nil {
		return RestoreResult{}, fmt.Errorf("skip bundle magic: %w", err)
	}
	tr := tar.NewReader(br)

	var manifest bundleManifest
	var haveManifest bool
	var dbBytes []byte
	mediaSeen := map[string]bool{}
	uploadETags := map[string]map[string]string{}
	mediaSizes := map[string]int64{}

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return RestoreResult{}, fmt.Errorf("read bundle entry: %w", err)
		}

		switch hdr.Name {
		case bundleManifestPath:
			body, err := io.ReadAll(tr)
			if err != nil {
				return RestoreResult{}, fmt.Errorf("read bundle manifest: %w", err)
			}
			if err := json.Unmarshal(body, &manifest); err != nil {
				return RestoreResult{}, fmt.Errorf("parse bundle manifest: %w", err)
			}
			if manifest.Version != bundleVersion {
				return RestoreResult{}, fmt.Errorf("unsupported bundle version: %d", manifest.Version)
			}
			haveManifest = true
		case bundleDBPath:
			body, err := io.ReadAll(tr)
			if err != nil {
				return RestoreResult{}, fmt.Errorf("read bundled database: %w", err)
			}
			dbBytes = body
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

				// Spool the entry to a temp file through a hash, then
				// upload from the file: the object never sits fully in
				// RAM (twice), no matter its size.
				tmp, err := os.CreateTemp("", "mentis-restore-media-*")
				if err != nil {
					return RestoreResult{}, fmt.Errorf("create media temp: %w", err)
				}
				tmpPath := tmp.Name()
				h := sha256.New()
				if _, err := io.Copy(tmp, io.TeeReader(tr, h)); err != nil {
					_ = tmp.Close()
					_ = os.Remove(tmpPath)
					return RestoreResult{}, fmt.Errorf("read bundled media %s: %w", storageKey, err)
				}
				if err := tmp.Close(); err != nil {
					_ = os.Remove(tmpPath)
					return RestoreResult{}, fmt.Errorf("close bundled media %s: %w", storageKey, err)
				}

				gotHex := hex.EncodeToString(h.Sum(nil))
				if expectedSHA != "" && gotHex != expectedSHA {
					_ = os.Remove(tmpPath)
					return RestoreResult{}, fmt.Errorf("bundled media %s hash mismatch: got %s want %s", storageKey, gotHex, expectedSHA)
				}

				mediaSeen[storageKey] = true
				size := fileSizeOr(tmpPath)
				mediaSizes[storageKey] = size
				err = func() error { // scope the open file
					f, err := os.Open(tmpPath)
					if err != nil {
						return fmt.Errorf("reopen bundled media %s: %w", storageKey, err)
					}
					defer func() { _ = f.Close() }()
					for _, ep := range endpoints {
						etag, err := store.Put(ctx, ep, storageKey, f, size)
						if err != nil {
							return fmt.Errorf("restore media %s to %s: %w", storageKey, ep.ID, err)
						}
						if _, err := f.Seek(0, io.SeekStart); err != nil {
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
	if len(dbBytes) == 0 {
		return RestoreResult{}, fmt.Errorf("bundle missing database payload")
	}
	for _, item := range manifest.Media {
		if !mediaSeen[item.StorageKey] {
			return RestoreResult{}, fmt.Errorf("bundle missing media payload for %s", item.StorageKey)
		}
	}

	if _, err := writeFileAtomic(outputPath, bytes.NewReader(dbBytes)); err != nil {
		return RestoreResult{}, err
	}
	if err := normalizeReplicaState(outputPath, manifest.Media, endpoints, uploadETags, mediaSizes); err != nil {
		return RestoreResult{}, err
	}

	return RestoreResult{
		Format:      fmt.Sprintf("bundle-v%d", manifest.Version),
		DBBytes:     len(dbBytes),
		MediaFiles:  len(manifest.Media),
		MediaCopies: len(manifest.Media) * len(endpoints),
	}, nil
}

// writeFileAtomic writes src to path atomically: temp file in the same
// directory, fsync, rename, fsync of the directory. Readers of path only
// ever see the old or the fully-written new file — never a truncated mix.
func writeFileAtomic(path string, src io.Reader) (int64, error) {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".restore-tmp-*")
	if err != nil {
		return 0, fmt.Errorf("create temp next to %s: %w", path, err)
	}
	tmpPath := tmp.Name()

	n, err := io.Copy(tmp, src)
	if err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return 0, fmt.Errorf("write restored database: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return 0, fmt.Errorf("sync restored database: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return 0, fmt.Errorf("close restored database: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = os.Remove(tmpPath)
		return 0, fmt.Errorf("chmod restored database: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return 0, fmt.Errorf("rename restored database into place: %w", err)
	}
	// Make the rename itself durable.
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

func normalizeReplicaState(outputPath string, mediaEntries []bundleMediaEntry, endpoints []media.EndpointConfig, uploadETags map[string]map[string]string, mediaSizes map[string]int64) error {
	if len(mediaEntries) == 0 {
		return nil
	}

	db, err := sql.Open("sqlite3", outputPath)
	if err != nil {
		return fmt.Errorf("open restored database for replica sync: %w", err)
	}
	defer func() { _ = db.Close() }()

	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("begin replica sync transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`DELETE FROM file_s3 WHERE file_id IN (SELECT id FROM files WHERE deleted_at IS NULL)`); err != nil {
		return fmt.Errorf("clear restored replica rows: %w", err)
	}

	stmt, err := tx.Prepare(`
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
			etag := uploadETags[item.StorageKey][ep.ID]
			if _, err := stmt.Exec(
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

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit restored replica sync: %w", err)
	}
	return nil
}
