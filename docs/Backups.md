# Backups

MentisEterna backs up a consistent SQLite snapshot **and the active encrypted media objects referenced by that snapshot** to S3-compatible storage. Current backups use a chunked AES-256-GCM object format and a tar-based bundle. Database and media payloads stream through temporary files instead of being accumulated in memory.

Backups run every 12 hours when configured. Retention cleanup runs every 24 hours. Legacy one-shot encrypted objects and legacy database-only payloads remain restorable.

## Contents

- [Backup Pipeline](#backup-pipeline)
- [Encrypted Object Formats](#encrypted-object-formats)
- [Decrypted Bundle Format](#decrypted-bundle-format)
- [Restoration Guide](#restoration-guide)
- [Efficiency, Cancellation, and Integrity](#efficiency-cancellation-and-integrity)
- [Object Naming and Retention](#object-naming-and-retention)
- [Setup](#setup)
- [Usage](#usage)
- [Architecture and Source Map](#architecture-and-source-map)
- [Security Considerations](#security-considerations)

## Backup Pipeline

`backup.Service.Run` performs these steps:

1. **Snapshot:** SQLite's Online Backup API copies the live database to a temporary file in bounded page batches. This is safe while the WAL-mode database is being written; copying only the main DB file would miss committed WAL content and could capture an inconsistent state.
2. **Manifest:** the snapshot is opened directly and queried for `files` rows where `deleted_at IS NULL`, ordered by ID. Each entry records the file ID, storage key, and ciphertext SHA-256.
3. **Bundle:** the snapshot and each referenced media object are streamed into a temporary tar bundle. Media is fetched from the first endpoint whose bytes match a non-empty manifest hash; legacy entries with an empty hash retain the historical first-readable-replica behavior. One media object is spooled at a time.
4. **Encryption:** the bundle is encrypted into another temporary file using the current `MEB1` version 2 chunked format. Every chunk and the final chunk-count marker are independently authenticated.
5. **Replication:** the encrypted file is reopened and uploaded to every configured endpoint.

If active media cannot be fetched and hash-verified from any endpoint, the backup fails instead of producing a silently incomplete bundle.

### Partial upload semantics

A successful upload to one endpoint does **not** hide a failure on another:

- Every confirmed successful replica is left in place.
- If at least one replica succeeds but any endpoint fails, `Run` returns both the new object key and a non-nil error describing the failed endpoints and successful replica count. The error wraps the endpoint errors for `errors.Is`/`errors.As` inspection.
- If all uploads fail, `Run` returns a non-nil error and no key.
- Cancellation stops further endpoint attempts and is also returned as an error; completed replicas are not rolled back.

Thus a scheduled or on-demand job is not reported as unqualified success when the requested replica set is incomplete.

## Encrypted Object Formats

The encryption format is detected from the **object contents**, not from the filename suffix. This distinction matters for historical objects: early `.bundle.enc` files could use the legacy one-shot cipher, while current `.bundle.enc` files use `MEB1`.

### Current chunked format: `MEB1`, version 2

```text
"MEB1"                 4 bytes   magic
version                1 byte    2 for new backups; 1 remains readable
base nonce            12 bytes   random, from crypto/rand
repeat for each payload chunk:
  plaintext length     4 bytes   unsigned big-endian, 1..4 MiB
  sealed chunk         N + 16    N plaintext bytes plus a 16-byte GCM tag
final marker:
  plaintext length     4 bytes   zero
  final auth tag      16 bytes   authenticated empty plaintext + chunk count
```

The first chunk header starts at byte 17. For chunk index `i` (starting at zero), the 12-byte nonce is the base nonce with the unsigned index XOR-ed into its final eight bytes, least-significant byte first. Version 2 payload chunks use domain-separated AAD containing `mentis-eterna-backup-stream-chunk`, the version byte, and the unsigned big-endian chunk index; version 1 chunks retain their historical empty AAD. This binds both the version and chunk position, so flipping the version byte cannot downgrade a v2 object to bypass the final marker. Concatenating the authenticated plaintext chunks yields the decrypted payload.

The final marker uses the next chunk index and domain-separated AAD containing `mentis-eterna-backup-stream-final-v2` plus the unsigned big-endian chunk count. This authenticates the end of the object and the number of chunks. Decryption rejects EOF before the marker, a partial or invalid marker, and any trailing byte. Every strict prefix of a valid version 2 object therefore fails closed, including a prefix ending exactly between chunks.

The fixed overhead is 17 bytes plus 20 bytes per payload chunk and 20 bytes for the final marker. Empty plaintext is represented by the header and final marker alone. `EncryptToWriterStreamContext` writes version 2 and `DecryptToPath` reads both versions with fixed-size chunk buffers.

### Legacy chunked format: `MEB1`, version 1

Version 1 uses the same header and payload chunks but ends at EOF without a final marker. Only **single-chunk** version 1 objects remain restorable: because that historical format has no authenticated chunk count, a multi-chunk v1 object is indistinguishable from its own truncation, so multi-chunk v1 streams are refused outright (re-encrypt them with the current tool if they must be restored). Header-only v1 payloads are rejected as ambiguous: real backups are never empty, and accepting one would let a truncated v2 object downgrade to an apparently valid empty v1 object. New backups always use version 2. **Every v1 restore logs a loud SECURITY WARNING** — even a single-chunk v1 object cannot detect truncation at its chunk boundary. Set `[backup] accept_legacy_v1 = false` (or `MENTIS_BACKUP_ACCEPT_LEGACY_V1=0`) to refuse v1 objects entirely.

### Legacy one-shot format

```text
[12-byte random nonce][ciphertext + 16-byte GCM authentication tag]
```

Any object with at least four bytes whose prefix is not `MEB1` follows this legacy path; shorter inputs fail the header read. Its single GCM tag covers the entire object. The total overhead is 28 bytes. `Encrypt` and `Decrypt` remain available for compatibility, and `DecryptToPath` auto-detects this layout.

Legacy one-shot decryption necessarily reads the whole encrypted object and allocates the whole plaintext before authentication can complete. It therefore does **not** have the current format's bounded-payload memory behavior. Cancellation is checked around the legacy read/decrypt/write operations, but the monolithic GCM primitive itself is not interruptible midway.

## Decrypted Bundle Format

After decryption, the payload type is detected independently of the encryption format:

### Current and early bundle payloads

A payload beginning with `MENTISETERNA-BACKUP-BUNDLE\n` contains that magic line followed immediately by a tar archive:

```text
MENTISETERNA-BACKUP-BUNDLE\n
TAR:
  manifest.json                 bundle version, creation time, DB path, media metadata
  db.sqlite3                    raw SQLite snapshot
  media/<storage_key>           media ciphertext exactly as stored in S3
```

For example, a storage key such as `files/2026/07/22/<ciphertext-hash>` appears as `media/files/2026/07/22/<ciphertext-hash>` in the tar archive. Media entries are not plaintext and are not separately encrypted with the backup key; the complete bundle is encrypted as one `MEB1` object (or was encrypted as one legacy object in early bundles).

The manifest has this shape:

```json
{
  "version": 1,
  "created_at": "2026-07-22T03:00:00Z",
  "db_path": "db.sqlite3",
  "media": [
    {
      "file_id": 42,
      "storage_key": "files/2026/07/22/<ciphertext-hash>",
      "ciphertext_sha256": "<64 lowercase hex characters>"
    }
  ]
}
```

Only bundle version 1 is accepted. Restore rejects a manifest larger than **16 MiB**, including one whose tar header declares an excessive size, before performing an unbounded metadata read.

### Legacy database-only payload

A decrypted payload without the bundle magic is treated as a bare SQLite database. This is the normal payload of historical `.db.enc` backups. It contains no bundled media, so restore performs no media uploads and no `file_s3` normalization for this payload type.

## Restoration Guide

### Use the restore command

```bash
export BACKUP_ENCRYPTION_KEY="<64-character hex key>"
export MEDIA_S3_PRIMARY_ACCESS_KEY_ID="<access key>"
export MEDIA_S3_PRIMARY_SECRET_ACCESS_KEY="<secret key>"

go run ./cmd/restore/ -config config.toml \
  backups/mentis-2026-07-22T03-00-05.bundle.enc \
  mentis_restored.db
```

Endpoint definitions come from `[[media.endpoints]]` in `config.toml`; endpoint credentials and the backup key come from the environment. The command:

1. Tries each configured endpoint in order for the initial object download.
2. Auto-detects `MEB1` versus legacy one-shot encryption and decrypts into a temporary file.
3. Auto-detects bundle versus bare-database payload.
4. For a bundle, streams `db.sqlite3` to a spooled temp file, verifies each media object's SHA-256 when the manifest supplies an expected hash, and re-uploads that ciphertext to every configured endpoint.
5. Rebuilds active `file_s3` rows in the spooled database to match the successful endpoint uploads.
6. Runs SQLite `PRAGMA integrity_check` and rejects empty, malformed, or corrupt database payloads.
7. Copies the complete normalized database to a temp file beside the destination, fsyncs it, sets mode `0600`, and atomically renames it to the requested output path.

Download and decryption failures are replica-local: the command logs the failure and tries the next configured endpoint, so a corrupt object on one replica does not hide a healthy object on another. Once decryption succeeds, a payload validation or restore failure is fatal rather than risking repeated media side effects on another replica. SIGINT and SIGTERM cancel the operation. The CLI removes its decrypted temporary file on handled failure paths.

Media uploads are **not transactional** with the final database rename. A later validation, upload, normalization, or output error can leave already-uploaded media objects in place. They are not deleted rollback-style; rerunning restore writes the same content-addressed keys and rebuilds the replica rows.

For a legacy bare-database payload, only the database restore occurs (no media uploads); it is spooled and integrity-checked before the atomic rename. Point `[database] path` at the restored file when starting MentisEterna, and ensure any media referenced by that older database is still available in S3.

### Manual format processing

Manual restoration is error-prone and does not replace the media replica normalization performed by the CLI. If necessary:

1. Detect `MEB1` from the first four bytes and decrypt each chunk as described above. For version 2, verify the authenticated final marker and require EOF immediately after it; single-chunk version 1 ends at EOF (multi-chunk v1 is refused). For non-`MEB1` objects, decrypt the whole object using the legacy nonce-plus-ciphertext layout (bounded to 512 MiB).
2. Inspect the decrypted payload for `MENTISETERNA-BACKUP-BUNDLE\n`.
3. For a bundle, parse the following tar stream, extract `db.sqlite3`, and verify every `media/<storage_key>` body against `manifest.json` before uploading it to the desired endpoints.
4. Rebuild `file_s3` rows for the target endpoints, then run SQLite's `PRAGMA integrity_check` before putting the DB into service.
5. For a bare-database payload, treat the decrypted bytes directly as the SQLite file and run `PRAGMA integrity_check`.

Do not assume that a `.bundle.enc` suffix means one-shot encryption or that a `.db.enc` suffix describes the decrypted payload; use the two magic checks.

## Efficiency, Cancellation, and Integrity

### Memory and disk

On the current backup path, database and media **payload sizes do not determine RAM usage**:

- SQLite copies 128 pages per step.
- Tar entries and S3 bodies use streaming copies and seekable files.
- Encryption and decryption use fixed 4 MiB plaintext chunks plus bounded cipher buffers.
- Backup holds media manifest metadata in memory and refuses to emit manifest JSON larger than 16 MiB.
- Restore caps manifest JSON at 16 MiB and spools the DB and one media entry at a time. Replica bookkeeping still scales with the number of manifest entries.

The tradeoff is temporary disk usage. Backup can simultaneously hold the snapshot, plaintext bundle, encrypted bundle, and one fetched media temp file. Restore can hold the decrypted bundle, spooled DB/media files, and the atomic output temp file. Ensure both the system temp directory and destination directory have sufficient free space.

Legacy one-shot objects remain the explicit exception: their encrypted object and plaintext are buffered in full.

### Cancellation and cleanup

Context checks cover SQLite page batches, manifest queries, tar entries, streaming reads/writes, crypto chunks, media failover, endpoint uploads, replica normalization, and final atomic output. S3 HTTP requests receive the same context. Seekable wrappers preserve streaming S3 hashes rather than causing another whole-object spool.

Streaming helpers do not spawn per-copy watcher goroutines. A third-party reader or writer that blocks forever must still be unblocked by its own context, request, or close behavior; a context check cannot interrupt an arbitrary blocked `Read` or `Write` call. Handled error and cancellation paths close files and remove backup/restore temp files, including SQLite temp sidecars. The monolithic legacy GCM operation is only cancellable before and after that operation.

### Integrity and atomicity guarantees

- SQLite's Online Backup API provides a consistent committed database snapshot under WAL operation.
- Current `MEB1` version 2 chunks are individually AES-256-GCM authenticated before their plaintext is written, and the authenticated final marker binds the chunk count and end of input. A wrong key, tampering, trailing data, or any strict-prefix truncation—including truncation exactly at a chunk boundary—aborts decryption; the CLI does not proceed to payload restore. Historical version 1 objects remain readable only as single chunks; multi-chunk v1 streams are refused because their truncation is undetectable.
- Media ciphertext SHA-256 is verified against the snapshot manifest both when fetching media for backup and before re-uploading it during restore. Restore fails closed on a missing, empty, or malformed expected hash.
- Bundle encryption authenticates the database and manifest bytes as part of the payload. Restore runs SQLite `PRAGMA integrity_check` plus a semantic gate on the spooled database **before any media upload**: all triggers and views are dropped (migrations rebuild them at next boot), `sessions`/`webauthn_credentials`/`secrets`/`note_outbox`/`upload_sessions`/`auth`/`device_queue`/`device_registry` are wiped, and non-terminal `job_runs` rows are deleted, so a restore is data-only and a hostile bundle causes no S3 side effects. (Wiping `auth` means the next boot requires `MENTIS_INITIAL_PASSWORD` to re-establish the admin credential.) The restore CLI also verifies **object identity**: the timestamp embedded in the requested storage key must match the bundle manifest's `created_at` within 1 hour — a malicious or compromised endpoint cannot silently substitute an older valid object for the requested key (detection half of the object-substitution hardening; full AAD key-binding requires a future v3 format). Empty, malformed, and truncated database payloads are rejected without replacing existing output, including legacy bare-database and media-less bundle restores.
- Replica normalization happens in the spooled copy before the destination is replaced. The final same-directory temp file is synced and renamed, so handled failures and pre-rename cancellation preserve an existing output rather than exposing a truncated mixture.
- Hermetic tests exercise `Service.Run` → stored object → decrypt → `RestorePayload`, then open the restored SQLite DB, run `PRAGMA integrity_check`, and verify representative notes, updates, media bytes, and replica rows. A separate real legacy encrypted-database round trip covers backward compatibility.

## Object Naming and Retention

Current object keys are:

```text
backups/mentis-YYYY-MM-DDTHH-MM-SS.bundle.enc
```

Legacy database-only keys used:

```text
backups/mentis-YYYY-MM-DDTHH-MM-SS.db.enc
```

Timestamps are UTC with second resolution. Retention recognizes both suffixes. Keys outside the exact `backups/mentis-` timestamp patterns are not deletion candidates.

The default retention policy is:

| Window | Rule |
|---|---|
| Last 7 days | Keep the newest max 3 per calendar day |
| 7 days–3 months | Keep the newest 1 per ISO week |
| 3 months–5 years | Keep the newest 1 per calendar month |
| Older than 5 years | Delete matching backup keys |

Classification processes backups newest-first. Unknown keys are skipped rather than deleted.

Purge lists every endpoint before deleting anything and tracks the newest key known across all endpoints. An endpoint that does not contain that newest key is **skipped entirely** until a later backup catches it up. This freshness gate prevents a flaky endpoint from being purged down to zero when another endpoint accepted a newer replica. List and delete failures are logged and reflected in the purge summary; other endpoints continue to be processed.

## Setup

### 1. Generate and protect the key

```bash
openssl rand -hex 32
```

This produces 64 hex characters encoding the required 32-byte AES-256 key. `backup.GenerateKey` is the equivalent Go helper. Store the value as `BACKUP_ENCRYPTION_KEY`; losing it makes existing backups unrecoverable.

### 2. Configure media and backup storage

The server enables backups only when media is enabled and a valid backup key is present. Set a cache directory and one or more endpoints:

```toml
[media]
cache_dir = "/path/to/media/cache"

[[media.endpoints]]
id = "primary"
bucket = "my-bucket"
region = "us-east-1"
endpoint = "https://s3.example.com"
force_path_style = true
```

Repeat `[[media.endpoints]]` for additional replicas. Configure the corresponding secrets:

```bash
export BACKUP_ENCRYPTION_KEY="<64-character hex key>"
export MEDIA_S3_PRIMARY_ACCESS_KEY_ID="<access key>"
export MEDIA_S3_PRIMARY_SECRET_ACCESS_KEY="<secret key>"
```

The standalone restore command needs the endpoint definitions and credentials, but does not use the server's media cache.

If the key is missing or invalid, the media cache is unset, or endpoint configuration/credentials are unavailable, the server logs that backups are disabled and continues serving the application.

## Usage

### Automatic and on-demand backups

When enabled, the job system registers:

- `encrypted_backup`: `@every 12h`, one-hour timeout.
- `retention_purge`: `@every 24h`, one-hour timeout.

Authenticated users can also enqueue them through:

```text
POST /backup/trigger
POST /backup/purge
```

These routes require the same protected session as other admin routes. They return HTTP 202 with a `run_id`; the backup message is `Backup job enqueued. Check /jobs for progress.` and the purge message is `Retention purge enqueued. Check /jobs for progress.` A disabled backup service returns HTTP 503. Enqueueing is not completion—inspect `/jobs` for the final result, including partial-upload errors.

### Restore

```bash
go run ./cmd/restore/ -config config.toml <s3-backup-key> <output.db>
```

See [Restoration Guide](#restoration-guide) for format detection, media handling, atomicity, and failure behavior.

## Architecture and Source Map

```text
internal/server/server.go       constructs backup.Service and registers schedules
internal/server/tasks.go        passes job context to Run and Purge
internal/server/admin.go        enqueue handlers for manual backup/purge
internal/server/routes.go       protected /backup/trigger and /backup/purge routes
              │
              ▼
internal/backup/backup.go       snapshot → bundle → encrypt → replicate; Purge/Stats
              │
              ├── bundle.go     manifest, streaming tar bundle, RestorePayload,
              │                 media SHA-256 checks, replica normalization,
              │                 atomic output
              ├── crypto.go     MEB1 v2 chunked crypto + v1/one-shot compatibility
              ├── stream.go     context-aware readers/writers/read-seekers
              └── retention.go  key parsing and retention classification
              │
              ▼
internal/media/s3.go            ReplicaStore interface and SigV4 S3 implementation

cmd/restore/main.go             download → decrypt temp file → RestorePayload
```

Important test files include `internal/backup/roundtrip_test.go` (real current and legacy SQLite integrity round trips and a Rapid crypto property), `stream_integrity_test.go` (v1 compatibility, chunk-boundary truncation, trailing data, and a Rapid strict-prefix property), `robustness_test.go` (cancellation, temp cleanup, partial replicas, and manifest bounds), `streaming_test.go` (format compatibility and purge freshness), and `cmd/restore/covrs_restore_test.go` (hermetic CLI coverage).

## Security Considerations

### Protections

- AES-256-GCM provides confidentiality and authentication. Current objects use a random base nonce and distinct index-derived nonces for chunks within the object.
- Current decryption authenticates each chunk before writing its plaintext and verifies the final chunk-count marker before accepting EOF; legacy one-shot decryption authenticates the monolithic object before writing plaintext.
- Non-empty media hashes bind bundled ciphertext to the encrypted manifest.
- Online SQLite snapshots avoid raw-file/WAL races.
- Multiple endpoints provide redundancy, partial failures are visible as errors, and purge freshness gating protects lagging replicas.
- Restored DB output uses restrictive permissions and atomic replacement.

### Operational risks

- **Environment-held key:** anyone who can read the process environment or its deployment configuration may obtain the backup key. Use an appropriate secrets manager where required.
- **No automatic key rotation:** historical objects remain encrypted under their original key. Rotation requires an explicit re-encryption and retention plan.
- **Raw key, not a passphrase:** the 64-character hex value is the key itself; there is no PBKDF2 or Argon2 stretching.
- **Legacy memory use:** restoring a one-shot object requires memory proportional to that object, bounded at 512 MiB; larger legacy payloads are refused (re-encrypt them with the current streaming format).
- **Legacy MEB1 v1 truncation:** multi-chunk version 1 streams are refused at restore because their chunk-boundary truncation is undetectable; only single-chunk v1 objects remain restorable. New version 2 objects close this gap.
- **Older restore tooling:** version 2 objects require a restore tool with v2 support; older binaries can continue to restore historical v1/one-shot objects but will reject new v2 objects. Upgrade `cmd/restore` before relying on a new backup for disaster recovery.
- **Temporary disk requirement:** streaming avoids payload-sized RAM allocations but needs sufficient temp and destination-disk space.
- **Non-transactional media restore:** media uploads can remain after a later restore failure; monitor errors and rerun rather than assuming a rollback occurred.
