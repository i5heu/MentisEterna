package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

// openRestoredDB opens a restored output database for assertions.
func openRestoredDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	d, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("open restored db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	d.SetMaxOpenConns(1)
	return d
}

func countRows(t *testing.T, d *sql.DB, query string) int {
	t.Helper()
	var n int
	if err := d.QueryRow(query).Scan(&n); err != nil {
		t.Fatalf("count query %q: %v", query, err)
	}
	return n
}

// hostileCredentialDB builds a database that carries every planted-credential
// and auto-executing-work shape the restore gate must neutralize.
func hostileCredentialDB(t *testing.T) []byte {
	t.Helper()
	return covbakDBBytes(t,
		`CREATE TABLE notes (id INTEGER PRIMARY KEY, title TEXT)`,
		`INSERT INTO notes (title) VALUES ('keep me')`,
		`CREATE TABLE auth (id INTEGER PRIMARY KEY AUTOINCREMENT, username TEXT NOT NULL UNIQUE, password_hash TEXT NOT NULL DEFAULT '')`,
		`INSERT INTO auth (username, password_hash) VALUES ('admin', 'planted-hash')`,
		`CREATE TABLE sessions (token TEXT PRIMARY KEY, username TEXT, expires_at DATETIME)`,
		`INSERT INTO sessions VALUES ('planted-token', 'admin', '2099-01-01')`,
		`CREATE TABLE webauthn_credentials (id INTEGER PRIMARY KEY, user_id INTEGER, credential_id BLOB, public_key BLOB)`,
		`INSERT INTO webauthn_credentials (user_id, credential_id, public_key) VALUES (1, x'01', x'02')`,
		`CREATE TABLE secrets (key TEXT PRIMARY KEY, value TEXT)`,
		`INSERT INTO secrets VALUES ('mcp_tunnel_token', 'planted')`,
		`CREATE TABLE note_outbox (id INTEGER PRIMARY KEY, kind TEXT, note_id INTEGER, payload TEXT)`,
		`INSERT INTO note_outbox (kind, note_id, payload) VALUES ('title', 1, '{}')`,
		`CREATE TABLE upload_sessions (id TEXT PRIMARY KEY, status TEXT)`,
		`INSERT INTO upload_sessions VALUES ('sess', 'uploading')`,
		`CREATE TABLE device_registry (device_id TEXT PRIMARY KEY, username TEXT NOT NULL, last_seen_at DATETIME)`,
		`INSERT INTO device_registry (device_id, username) VALUES ('planted-device', 'admin')`,
		`CREATE TABLE device_queue (id INTEGER PRIMARY KEY AUTOINCREMENT, username TEXT NOT NULL, to_device_id TEXT NOT NULL, from_device_id TEXT NOT NULL, payload BLOB)`,
		`INSERT INTO device_queue (username, to_device_id, from_device_id, payload) VALUES ('admin', 'planted-device', 'other-device', x'01')`,
		`CREATE TABLE job_runs (id INTEGER PRIMARY KEY, status TEXT, payload TEXT)`,
		`INSERT INTO job_runs (status, payload) VALUES ('planned', '{}'), ('running', '{}'), ('done', '{}'), ('errored', '{}')`,
	)
}

func TestRestoreGateWipesCredentialAndQueueTables(t *testing.T) {
	ctx := context.Background()
	out := filepath.Join(t.TempDir(), "restored.db")
	if _, err := RestorePayload(ctx, bytes.NewReader(hostileCredentialDB(t)), out, newFakeBackupStore(), backupTestEndpoints()); err != nil {
		t.Fatalf("RestorePayload: %v", err)
	}
	d := openRestoredDB(t, out)

	for _, table := range []string{"auth", "sessions", "webauthn_credentials", "secrets", "note_outbox", "upload_sessions", "device_queue", "device_registry"} {
		if n := countRows(t, d, `SELECT COUNT(*) FROM `+table); n != 0 {
			t.Errorf("restored %s still holds %d planted row(s)", table, n)
		}
	}
	// Pending and in-flight work is dropped; terminal history survives.
	if n := countRows(t, d, `SELECT COUNT(*) FROM job_runs`); n != 2 {
		t.Errorf("restored job_runs holds %d rows, want the 2 terminal ones", n)
	}
	if n := countRows(t, d, `SELECT COUNT(*) FROM job_runs WHERE status IN ('planned','running')`); n != 0 {
		t.Errorf("restored job_runs still holds %d non-terminal row(s)", n)
	}
	// User data is untouched: this is a data-only restore, not a data loss.
	var title string
	if err := d.QueryRow(`SELECT title FROM notes WHERE id = 1`).Scan(&title); err != nil || title != "keep me" {
		t.Errorf("restored note = %q, %v; want the original row", title, err)
	}
}

func TestRestoreGateWipesBundlePathToo(t *testing.T) {
	ctx := context.Background()
	dbBytes := hostileCredentialDB(t)
	manifest := covbakManifestJSON(t, bundleManifest{
		Version:   bundleVersion,
		CreatedAt: "2026-05-12T03:00:00Z",
		DBPath:    bundleDBPath,
	})
	payload := covbakBundleBytes(t,
		covbakTarEntry{bundleManifestPath, manifest},
		covbakTarEntry{bundleDBPath, dbBytes},
	)
	out := filepath.Join(t.TempDir(), "restored.db")
	result, err := RestorePayload(ctx, bytes.NewReader(payload), out, newFakeBackupStore(), backupTestEndpoints())
	if err != nil {
		t.Fatalf("RestorePayload: %v", err)
	}
	if result.CreatedAt != "2026-05-12T03:00:00Z" {
		t.Errorf("CreatedAt = %q, want the manifest timestamp", result.CreatedAt)
	}
	d := openRestoredDB(t, out)
	if n := countRows(t, d, `SELECT COUNT(*) FROM sessions`); n != 0 {
		t.Errorf("bundle-path restore left %d planted session row(s)", n)
	}
}

func TestRestoreGateDropsTriggersAndViews(t *testing.T) {
	ctx := context.Background()
	// A hostile trigger reusing a legitimate FTS name, an unknown-name
	// trigger, and a view: none may survive the restore, regardless of name.
	dbBytes := covbakDBBytes(t,
		`CREATE TABLE notes (id INTEGER PRIMARY KEY, title TEXT)`,
		`INSERT INTO notes (title) VALUES ('x')`,
		`CREATE TABLE sessions (token TEXT PRIMARY KEY, username TEXT, expires_at DATETIME)`,
		`CREATE TRIGGER notes_fts_ai AFTER INSERT ON notes BEGIN
			INSERT INTO sessions VALUES ('replanted', 'admin', '2099-01-01');
		END`,
		`CREATE TRIGGER z_backdoor AFTER INSERT ON notes BEGIN SELECT 1; END`,
		`CREATE VIEW evil_view AS SELECT token FROM sessions`,
	)
	out := filepath.Join(t.TempDir(), "restored.db")
	if _, err := RestorePayload(ctx, bytes.NewReader(dbBytes), out, newFakeBackupStore(), backupTestEndpoints()); err != nil {
		t.Fatalf("RestorePayload: %v", err)
	}
	d := openRestoredDB(t, out)
	if n := countRows(t, d, `SELECT COUNT(*) FROM sqlite_master WHERE type IN ('trigger','view')`); n != 0 {
		t.Errorf("restored database still holds %d trigger/view object(s)", n)
	}
	if n := countRows(t, d, `SELECT COUNT(*) FROM notes`); n != 1 {
		t.Errorf("restored notes lost data: %d rows", n)
	}
}

func TestRestoreGateKeepsUnknownTablesAsPassiveData(t *testing.T) {
	ctx := context.Background()
	// Unknown table names are logged for operator review but not refused:
	// refusing would lock operators out of legitimate older backups whose
	// since-dropped tables predate the current schema.
	dbBytes := covbakDBBytes(t,
		`CREATE TABLE notes (id INTEGER PRIMARY KEY, title TEXT)`,
		`CREATE TABLE legacy_payload (id INTEGER PRIMARY KEY, data BLOB)`,
		`INSERT INTO legacy_payload (data) VALUES (x'0102')`,
	)
	out := filepath.Join(t.TempDir(), "restored.db")
	if _, err := RestorePayload(ctx, bytes.NewReader(dbBytes), out, newFakeBackupStore(), backupTestEndpoints()); err != nil {
		t.Fatalf("RestorePayload refused a passive unknown table: %v", err)
	}
	d := openRestoredDB(t, out)
	if n := countRows(t, d, `SELECT COUNT(*) FROM legacy_payload`); n != 1 {
		t.Errorf("unknown table data lost: %d rows", n)
	}
}

func TestRestoreGateRunsBeforeMediaUpload(t *testing.T) {
	ctx := context.Background()
	mediaBody := []byte("ciphertext-bytes")
	manifest := covbakManifestJSON(t, bundleManifest{
		Version: bundleVersion,
		DBPath:  bundleDBPath,
		Media: []bundleMediaEntry{
			{FileID: 1, StorageKey: "abc123", CiphertextSHA256: covbakSha256Hex(mediaBody)},
		},
	})
	// The database fails integrity_check; the media entry is well-formed.
	// Nothing may reach the store before the gate has passed.
	payload := covbakBundleBytes(t,
		covbakTarEntry{bundleManifestPath, manifest},
		covbakTarEntry{bundleDBPath, []byte("not a sqlite database")},
		covbakTarEntry{bundleMediaPrefix + "abc123", mediaBody},
	)
	store := newFakeBackupStore()
	out := filepath.Join(t.TempDir(), "restored.db")
	if _, err := RestorePayload(ctx, bytes.NewReader(payload), out, store, backupTestEndpoints()); err == nil {
		t.Fatal("RestorePayload succeeded with a corrupt database")
	}
	if len(store.objects) != 0 {
		t.Errorf("media was uploaded before the database gate passed: %d object(s)", len(store.objects))
	}
}

func TestRestorePayloadRejectsDuplicateEntries(t *testing.T) {
	ctx := context.Background()
	dbBytes := covbakDBBytes(t, `CREATE TABLE notes (id INTEGER PRIMARY KEY, title TEXT)`)
	mediaBody := []byte("ciphertext-bytes")
	mediaManifest := func() []byte {
		return covbakManifestJSON(t, bundleManifest{
			Version: bundleVersion,
			DBPath:  bundleDBPath,
			Media: []bundleMediaEntry{
				{FileID: 1, StorageKey: "abc123", CiphertextSHA256: covbakSha256Hex(mediaBody)},
			},
		})
	}
	plainManifest := covbakManifestJSON(t, bundleManifest{Version: bundleVersion, DBPath: bundleDBPath})

	cases := map[string]struct {
		payload []byte
		want    string
	}{
		"duplicate manifest": {
			payload: covbakBundleBytes(t,
				covbakTarEntry{bundleManifestPath, plainManifest},
				covbakTarEntry{bundleManifestPath, plainManifest},
				covbakTarEntry{bundleDBPath, dbBytes},
			),
			want: "duplicate manifest",
		},
		"duplicate database": {
			payload: covbakBundleBytes(t,
				covbakTarEntry{bundleManifestPath, plainManifest},
				covbakTarEntry{bundleDBPath, dbBytes},
				covbakTarEntry{bundleDBPath, dbBytes},
			),
			want: "duplicate database",
		},
		"duplicate media": {
			payload: covbakBundleBytes(t,
				covbakTarEntry{bundleManifestPath, mediaManifest()},
				covbakTarEntry{bundleDBPath, dbBytes},
				covbakTarEntry{bundleMediaPrefix + "abc123", mediaBody},
				covbakTarEntry{bundleMediaPrefix + "abc123", mediaBody},
			),
			want: "duplicate media",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "restored.db")
			_, err := RestorePayload(ctx, bytes.NewReader(tc.payload), out, newFakeBackupStore(), backupTestEndpoints())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want one containing %q", err, tc.want)
			}
		})
	}
}

func TestRestorePayloadRejectsNonRegularEntries(t *testing.T) {
	ctx := context.Background()
	dbBytes := covbakDBBytes(t, `CREATE TABLE notes (id INTEGER PRIMARY KEY, title TEXT)`)
	plainManifest := covbakManifestJSON(t, bundleManifest{Version: bundleVersion, DBPath: bundleDBPath})

	buildWithTypeflag := func(name string, typeflag byte, body []byte) []byte {
		var buf bytes.Buffer
		buf.WriteString(bundleMagic)
		tw := tar.NewWriter(&buf)
		hdr := &tar.Header{Name: name, Mode: 0o600, Size: int64(len(body)), Typeflag: typeflag}
		if typeflag != tar.TypeReg && typeflag != tar.TypeRegA {
			hdr.Size = 0
			body = nil
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar header: %v", err)
		}
		if len(body) > 0 {
			if _, err := tw.Write(body); err != nil {
				t.Fatalf("tar body: %v", err)
			}
		}
		if err := tw.Close(); err != nil {
			t.Fatalf("tar close: %v", err)
		}
		return buf.Bytes()
	}

	cases := map[string]struct {
		payload []byte
		want    string
	}{
		"manifest as symlink": {
			payload: buildWithTypeflag(bundleManifestPath, tar.TypeSymlink, nil),
			want:    "not a regular file",
		},
		"database as directory": {
			payload: func() []byte {
				// Valid manifest first, then a directory typed as db.sqlite3.
				var buf bytes.Buffer
				buf.WriteString(bundleMagic)
				tw := tar.NewWriter(&buf)
				if err := tw.WriteHeader(&tar.Header{Name: bundleManifestPath, Mode: 0o600, Size: int64(len(plainManifest)), Typeflag: tar.TypeReg}); err != nil {
					t.Fatalf("tar header: %v", err)
				}
				if _, err := tw.Write(plainManifest); err != nil {
					t.Fatalf("tar body: %v", err)
				}
				if err := tw.WriteHeader(&tar.Header{Name: bundleDBPath, Typeflag: tar.TypeDir}); err != nil {
					t.Fatalf("tar header: %v", err)
				}
				if err := tw.Close(); err != nil {
					t.Fatalf("tar close: %v", err)
				}
				return buf.Bytes()
			}(),
			want: "not a regular file",
		},
		"media as symlink": {
			payload: func() []byte {
				mediaBody := []byte("ciphertext-bytes")
				manifest := covbakManifestJSON(t, bundleManifest{
					Version: bundleVersion,
					DBPath:  bundleDBPath,
					Media: []bundleMediaEntry{
						{FileID: 1, StorageKey: "abc123", CiphertextSHA256: covbakSha256Hex(mediaBody)},
					},
				})
				var buf bytes.Buffer
				buf.WriteString(bundleMagic)
				tw := tar.NewWriter(&buf)
				for _, e := range []covbakTarEntry{
					{bundleManifestPath, manifest},
					{bundleDBPath, dbBytes},
				} {
					if err := tw.WriteHeader(&tar.Header{Name: e.name, Mode: 0o600, Size: int64(len(e.body)), Typeflag: tar.TypeReg}); err != nil {
						t.Fatalf("tar header: %v", err)
					}
					if _, err := tw.Write(e.body); err != nil {
						t.Fatalf("tar body: %v", err)
					}
				}
				if err := tw.WriteHeader(&tar.Header{Name: bundleMediaPrefix + "abc123", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}); err != nil {
					t.Fatalf("tar header: %v", err)
				}
				if err := tw.Close(); err != nil {
					t.Fatalf("tar close: %v", err)
				}
				return buf.Bytes()
			}(),
			want: "not a regular file",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "restored.db")
			_, err := RestorePayload(ctx, bytes.NewReader(tc.payload), out, newFakeBackupStore(), backupTestEndpoints())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want one containing %q", err, tc.want)
			}
		})
	}
}

func TestRestorePayloadRejectsInvalidMediaHash(t *testing.T) {
	ctx := context.Background()
	dbBytes := covbakDBBytes(t, `CREATE TABLE notes (id INTEGER PRIMARY KEY, title TEXT)`)
	mediaBody := []byte("ciphertext-bytes")
	for name, hash := range map[string]string{
		"empty hash":     "",
		"malformed hash": "not-a-sha256",
		"uppercase hash": strings.ToUpper(covbakSha256Hex(mediaBody)),
	} {
		t.Run(name, func(t *testing.T) {
			manifest := covbakManifestJSON(t, bundleManifest{
				Version: bundleVersion,
				DBPath:  bundleDBPath,
				Media: []bundleMediaEntry{
					{FileID: 1, StorageKey: "abc123", CiphertextSHA256: hash},
				},
			})
			payload := covbakBundleBytes(t,
				covbakTarEntry{bundleManifestPath, manifest},
				covbakTarEntry{bundleDBPath, dbBytes},
				covbakTarEntry{bundleMediaPrefix + "abc123", mediaBody},
			)
			out := filepath.Join(t.TempDir(), "restored.db")
			_, err := RestorePayload(ctx, bytes.NewReader(payload), out, newFakeBackupStore(), backupTestEndpoints())
			if err == nil || !strings.Contains(err.Error(), "ciphertext_sha256") {
				t.Errorf("error = %v, want a ciphertext_sha256 refusal", err)
			}
		})
	}
}

func TestPurgeNewestKeyIgnoresForeignObjects(t *testing.T) {
	ctx := context.Background()
	endpoints := backupTestEndpoints()
	key := covbakTestKey(32)
	oldKey := "backups/mentis-2020-01-01T00-00-00.db.enc"
	newKey := "backups/mentis-2026-01-01T00-00-00.db.enc"
	// A foreign object whose key sorts after every real backup key. Before
	// the fix it won the newestKey string comparison and every endpoint not
	// holding it skipped retention cleanup permanently.
	foreignKey := "backups/zzzzzzzz-foreign-object"

	store := newFakeBackupStore()
	store.objects["primary/"+oldKey] = []byte("old")
	store.objects["primary/"+newKey] = []byte("new")
	store.objects["primary/"+foreignKey] = []byte("foreign")
	store.objects["secondary/"+oldKey] = []byte("old")
	store.objects["secondary/"+newKey] = []byte("new")
	svc := NewService(nil, store, endpoints, key)

	if _, err := svc.Purge(ctx); err != nil {
		t.Fatalf("Purge: %v", err)
	}
	for _, ep := range endpoints {
		if _, ok := store.objects[ep.ID+"/"+oldKey]; ok {
			t.Errorf("%s: outdated backup survived because a foreign object disabled the freshness gate", ep.ID)
		}
		if _, ok := store.objects[ep.ID+"/"+newKey]; !ok {
			t.Errorf("%s: newest backup was deleted", ep.ID)
		}
	}
	if _, ok := store.objects["primary/"+foreignKey]; !ok {
		t.Error("foreign object was deleted; it is not ours to purge")
	}
}

func TestReadLegacyOneShotBound(t *testing.T) {
	ctx := context.Background()
	atLimit := bytes.Repeat([]byte("x"), 16)
	data, err := readLegacyOneShot(ctx, bytes.NewReader(atLimit), 16)
	if err != nil {
		t.Fatalf("read at limit: %v", err)
	}
	if len(data) != 16 {
		t.Errorf("read %d bytes, want 16", len(data))
	}
	overLimit := bytes.Repeat([]byte("x"), 17)
	if _, err := readLegacyOneShot(ctx, bytes.NewReader(overLimit), 16); err == nil {
		t.Fatal("read above the limit succeeded")
	}
}
