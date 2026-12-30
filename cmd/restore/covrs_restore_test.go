package main

import (
	"archive/tar"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/backup"
	"github.com/i5heu/MentisEterna/internal/config"
	"github.com/i5heu/MentisEterna/internal/media"
)

// Tests for the refactored restore tool (runRestore). The S3 store is faked
// (hermetic — no network); encryption, decryption and payload restore run
// through the real internal/backup pipeline. All helpers carry the covrs_
// prefix.

// covrsBundleMagic pins the backup-bundle wire format (unexported in
// internal/backup) so tests can craft bundle payloads.
const covrsBundleMagic = "MENTISETERNA-BACKUP-BUNDLE\n"

// covrsTestKeyHex is a valid 64-char hex AES-256 key.
const covrsTestKeyHex = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"

// covrsFakeStore is an in-memory media.ReplicaStore.
type covrsFakeStore struct {
	// getErrors maps endpoint ID → error (missing entry = success).
	getErrors         map[string]error
	getData           []byte
	getDataByEndpoint map[string][]byte
	gets              []string
	puts              []string
}

func (s *covrsFakeStore) Get(ctx context.Context, ep media.EndpointConfig, key string) (io.ReadCloser, error) {
	s.gets = append(s.gets, ep.ID)
	if err, ok := s.getErrors[ep.ID]; ok {
		return nil, err
	}
	data := s.getData
	if endpointData, ok := s.getDataByEndpoint[ep.ID]; ok {
		data = endpointData
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (s *covrsFakeStore) Put(ctx context.Context, ep media.EndpointConfig, key string, src io.Reader, size int64) (string, error) {
	s.puts = append(s.puts, ep.ID+"/"+key)
	return "covrs-etag", nil
}

func (s *covrsFakeStore) Delete(ctx context.Context, ep media.EndpointConfig, key string) error {
	return nil
}

func (s *covrsFakeStore) List(ctx context.Context, ep media.EndpointConfig, prefix string) ([]string, error) {
	return nil, nil
}

func (s *covrsFakeStore) ListObjects(ctx context.Context, ep media.EndpointConfig, prefix string) ([]media.S3ObjectInfo, error) {
	return nil, nil
}

// covrsLog records logf messages.
type covrsLog struct {
	messages []string
}

func (l *covrsLog) printf(format string, args ...any) {
	l.messages = append(l.messages, fmt.Sprintf(format, args...))
}

func (l *covrsLog) contains(substr string) bool {
	for _, m := range l.messages {
		if strings.Contains(m, substr) {
			return true
		}
	}
	return false
}

// covrsEnv bundles the fakes around a runRestore invocation.
type covrsEnv struct {
	deps   restoreDeps
	store  *covrsFakeStore
	stdout *bytes.Buffer
	stderr *bytes.Buffer
	log    *covrsLog
}

// covrsNewEnv builds restoreDeps with a fake store, two endpoints, a valid
// encryption key and recording writers.
func covrsNewEnv(t *testing.T) *covrsEnv {
	t.Helper()
	env := &covrsEnv{
		store:  &covrsFakeStore{getErrors: map[string]error{}},
		stdout: &bytes.Buffer{},
		stderr: &bytes.Buffer{},
		log:    &covrsLog{},
	}
	deps := defaultRestoreDeps()
	deps.stat = func(name string) (os.FileInfo, error) {
		return nil, fmt.Errorf("stat %s: %w", name, os.ErrNotExist)
	}
	deps.loadConfig = func(path string) error { return nil }
	deps.applyBackupConfig = func(path string) error { return nil }
	deps.getenv = func(key string) string {
		if key == "BACKUP_ENCRYPTION_KEY" {
			return covrsTestKeyHex
		}
		return ""
	}
	deps.buildEndpoints = func() ([]media.EndpointConfig, error) {
		return []media.EndpointConfig{{ID: "ep1"}, {ID: "ep2"}}, nil
	}
	deps.newStore = func() media.ReplicaStore { return env.store }
	deps.logf = env.log.printf
	deps.stdout = env.stdout
	deps.stderr = env.stderr
	env.deps = deps
	return env
}

// covrsKey returns the raw test key bytes.
func covrsKey(t *testing.T) []byte {
	t.Helper()
	key, err := backup.KeyFromHex(covrsTestKeyHex)
	if err != nil {
		t.Fatalf("KeyFromHex: %v", err)
	}
	return key
}

func covrsDBBytes(t *testing.T) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "payload.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("open payload db: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE notes (id INTEGER PRIMARY KEY, title TEXT NOT NULL)`); err != nil {
		_ = db.Close()
		t.Fatalf("create payload table: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO notes (id, title) VALUES (1, 'restore fixture')`); err != nil {
		_ = db.Close()
		t.Fatalf("insert payload row: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close payload db: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read payload db: %v", err)
	}
	return data
}

// covrsEncrypt legacy-seals plaintext with the test key (the one-shot
// format DecryptToPath auto-detects).
func covrsEncrypt(t *testing.T, plaintext []byte) []byte {
	t.Helper()
	enc, err := backup.Encrypt(plaintext, covrsKey(t))
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	return enc
}

// covrsBuildBundle crafts an encrypted bundle payload: magic + tar with
// manifest.json and db.sqlite3 entries (no media).
func covrsBuildBundle(t *testing.T, dbBytes []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString(covrsBundleMagic)
	tw := tar.NewWriter(&buf)
	manifest := `{"version":1,"created_at":"2026-05-12T03:00:00Z","db_path":"db.sqlite3","media":[]}`
	if err := tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o600, Size: int64(len(manifest))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(manifest)); err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Name: "db.sqlite3", Mode: 0o600, Size: int64(len(dbBytes))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(dbBytes); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return covrsEncrypt(t, buf.Bytes())
}

func TestCovrsDefaultDepsAreFullyWired(t *testing.T) {
	deps := defaultRestoreDeps()
	if deps.stat == nil || deps.loadConfig == nil || deps.applyBackupConfig == nil ||
		deps.getenv == nil || deps.keyFromHex == nil || deps.buildEndpoints == nil || deps.newStore == nil ||
		deps.decryptToPath == nil || deps.restorePayload == nil || deps.createTemp == nil ||
		deps.openFile == nil || deps.logf == nil || deps.stdout == nil || deps.stderr == nil {
		t.Fatal("defaultRestoreDeps returned nil fields")
	}
	// Exercise the inline func literal (no network involved).
	if store := deps.newStore(); store == nil {
		t.Fatal("newStore returned nil")
	}
	if _, err := deps.keyFromHex(covrsTestKeyHex); err != nil {
		t.Fatalf("keyFromHex rejected a valid key: %v", err)
	}
}

func TestCovrsUsageAndFlags(t *testing.T) {
	t.Run("no args prints usage and exits 1", func(t *testing.T) {
		env := covrsNewEnv(t)
		if code := runRestore(nil, env.deps); code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !strings.Contains(env.stderr.String(), "Usage: restore [-config config.toml] <s3-backup-key> <output.db>") {
			t.Fatalf("missing usage on stderr: %q", env.stderr.String())
		}
	})

	t.Run("one arg prints usage and exits 1", func(t *testing.T) {
		env := covrsNewEnv(t)
		if code := runRestore([]string{"only-key"}, env.deps); code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !strings.Contains(env.stderr.String(), "Usage: restore") {
			t.Fatalf("missing usage on stderr: %q", env.stderr.String())
		}
	})

	t.Run("unknown flag exits 2", func(t *testing.T) {
		env := covrsNewEnv(t)
		if code := runRestore([]string{"-bogus", "k", "out.db"}, env.deps); code != 2 {
			t.Fatalf("exit code = %d, want 2", code)
		}
	})

	t.Run("help exits 0", func(t *testing.T) {
		env := covrsNewEnv(t)
		if code := runRestore([]string{"-h"}, env.deps); code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
	})
}

func TestCovrsConfigHandling(t *testing.T) {
	t.Run("missing config logs and continues", func(t *testing.T) {
		env := covrsNewEnv(t)
		env.deps.stat = os.Stat
		env.store.getErrors["ep1"] = errors.New("covrs no backup")
		env.store.getErrors["ep2"] = errors.New("covrs no backup")
		code := runRestore([]string{"-config", filepath.Join(t.TempDir(), "missing.toml"), "k", "out.db"}, env.deps)
		if code != 1 {
			t.Fatalf("exit code = %d, want 1 (both endpoints fail)", code)
		}
		if !env.log.contains("not found; using defaults") {
			t.Fatalf("expected defaults log, got %v", env.log.messages)
		}
	})

	t.Run("config load failure is fatal", func(t *testing.T) {
		env := covrsNewEnv(t)
		cfgPath := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(cfgPath, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		env.deps.stat = os.Stat
		env.deps.loadConfig = func(path string) error { return errors.New("covrs bad toml") }
		if code := runRestore([]string{"-config", cfgPath, "k", "out.db"}, env.deps); code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !env.log.contains("config: covrs bad toml") {
			t.Fatalf("expected config error log, got %v", env.log.messages)
		}
	})

	t.Run("config stat failure other than not-exist is fatal", func(t *testing.T) {
		env := covrsNewEnv(t)
		env.deps.stat = func(name string) (os.FileInfo, error) {
			return nil, errors.New("covrs permission denied")
		}
		if code := runRestore([]string{"k", "out.db"}, env.deps); code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !env.log.contains("config: stat") {
			t.Fatalf("expected config stat error log, got %v", env.log.messages)
		}
	})

	t.Run("real config.Load integration", func(t *testing.T) {
		env := covrsNewEnv(t)
		cfgPath := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(cfgPath, []byte("[server]\naddr = \"127.0.0.1:0\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		config.Reset()
		t.Cleanup(config.Reset)
		env.deps.stat = os.Stat
		env.deps.loadConfig = config.Load
		env.store.getErrors["ep1"] = errors.New("covrs no backup")
		env.store.getErrors["ep2"] = errors.New("covrs no backup")
		if code := runRestore([]string{"-config", cfgPath, "k", "out.db"}, env.deps); code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if config.Get().Server.Addr != "127.0.0.1:0" {
			t.Fatalf("config.Load did not apply the file: addr = %q", config.Get().Server.Addr)
		}
	})
}

func TestCovrsEncryptionKeyValidation(t *testing.T) {
	t.Run("missing env var", func(t *testing.T) {
		env := covrsNewEnv(t)
		env.deps.getenv = func(key string) string { return "" }
		if code := runRestore([]string{"k", "out.db"}, env.deps); code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !strings.Contains(env.stderr.String(), "BACKUP_ENCRYPTION_KEY environment variable is not set") {
			t.Fatalf("missing key error on stderr: %q", env.stderr.String())
		}
	})

	t.Run("invalid hex", func(t *testing.T) {
		env := covrsNewEnv(t)
		env.deps.getenv = func(key string) string { return "not-hex" }
		if code := runRestore([]string{"k", "out.db"}, env.deps); code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !strings.Contains(env.stderr.String(), "Error: invalid BACKUP_ENCRYPTION_KEY") {
			t.Fatalf("missing invalid-key error on stderr: %q", env.stderr.String())
		}
	})

	t.Run("wrong length key", func(t *testing.T) {
		env := covrsNewEnv(t)
		env.deps.getenv = func(key string) string { return "aabbcc" }
		if code := runRestore([]string{"k", "out.db"}, env.deps); code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !strings.Contains(env.stderr.String(), "invalid BACKUP_ENCRYPTION_KEY") {
			t.Fatalf("missing invalid-key error on stderr: %q", env.stderr.String())
		}
	})
}

func TestCovrsEndpointConfigFailure(t *testing.T) {
	t.Run("injected error", func(t *testing.T) {
		env := covrsNewEnv(t)
		env.deps.buildEndpoints = func() ([]media.EndpointConfig, error) {
			return nil, errors.New("covrs endpoints boom")
		}
		if code := runRestore([]string{"k", "out.db"}, env.deps); code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		stderr := env.stderr.String()
		if !strings.Contains(stderr, "Error: loading S3 config: covrs endpoints boom") {
			t.Fatalf("missing S3 config error: %q", stderr)
		}
		if !strings.Contains(stderr, "Set media.endpoints in config.toml") {
			t.Fatalf("missing hint line: %q", stderr)
		}
	})

	t.Run("real BuildEndpoints without configuration", func(t *testing.T) {
		env := covrsNewEnv(t)
		config.Reset()
		t.Cleanup(config.Reset)
		env.deps.buildEndpoints = media.BuildEndpoints
		if code := runRestore([]string{"k", "out.db"}, env.deps); code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !strings.Contains(env.stderr.String(), "media.endpoints is not set") {
			t.Fatalf("expected real BuildEndpoints error, got %q", env.stderr.String())
		}
	})
}

func TestCovrsAllEndpointsFail(t *testing.T) {
	env := covrsNewEnv(t)
	env.store.getErrors["ep1"] = errors.New("covrs ep1 down")
	env.store.getErrors["ep2"] = errors.New("covrs ep2 down")

	if code := runRestore([]string{"remote-key", "out.db"}, env.deps); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if len(env.store.gets) != 2 {
		t.Fatalf("expected both endpoints to be tried, got %v", env.store.gets)
	}
	stdout := env.stdout.String()
	if !strings.Contains(stdout, "Trying endpoint ep1...") || !strings.Contains(stdout, "Trying endpoint ep2...") {
		t.Fatalf("missing trying lines: %q", stdout)
	}
	if !strings.Contains(stdout, "  ep1: covrs ep1 down") {
		t.Fatalf("missing per-endpoint error line: %q", stdout)
	}
	if !strings.Contains(env.stderr.String(), "Error: failed to download backup from any configured S3 endpoint") {
		t.Fatalf("missing final error: %q", env.stderr.String())
	}
}

func TestCovrsRestoreLegacyBackup(t *testing.T) {
	env := covrsNewEnv(t)
	plaintext := covrsDBBytes(t)
	env.store.getData = covrsEncrypt(t, plaintext)

	outputPath := filepath.Join(t.TempDir(), "restored.db")
	if code := runRestore([]string{"remote-key", outputPath}, env.deps); code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr: %q)", code, env.stderr.String())
	}

	// First endpoint succeeded — the second was never tried.
	if len(env.store.gets) != 1 || env.store.gets[0] != "ep1" {
		t.Fatalf("expected only ep1 to be tried, got %v", env.store.gets)
	}
	stdout := env.stdout.String()
	if !strings.Contains(stdout, "Trying endpoint ep1...") {
		t.Fatalf("missing trying line: %q", stdout)
	}
	wantMsg := fmt.Sprintf("Successfully restored legacy-db (%d DB bytes, 0 media file(s), 0 media upload(s)) to %s",
		len(plaintext), outputPath)
	if !strings.Contains(stdout, wantMsg) {
		t.Fatalf("missing success line %q in %q", wantMsg, stdout)
	}

	got, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatalf("read restored output: %v", err)
	}
	if !bytes.Equal(got, plaintext) {
		t.Fatalf("restored content mismatch: got %d bytes, want %d", len(got), len(plaintext))
	}
}

func TestCovrsRestoreBundleBackup(t *testing.T) {
	env := covrsNewEnv(t)
	dbBytes := covrsDBBytes(t)
	env.store.getData = covrsBuildBundle(t, dbBytes)

	// The key must carry the same timestamp as the manifest created_at
	// (2026-05-12T03:00:00Z): the object-identity check binds the requested
	// key to the restored manifest and refuses unparseable or disagreeing
	// keys (audit M10 residual).
	outputPath := filepath.Join(t.TempDir(), "restored.db")
	if code := runRestore([]string{"backups/mentis-2026-05-12T03-00-00.bundle.enc", outputPath}, env.deps); code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr: %q)", code, env.stderr.String())
	}
	wantMsg := fmt.Sprintf("Successfully restored bundle-v1 (%d DB bytes, 0 media file(s), 0 media upload(s)) to %s",
		len(dbBytes), outputPath)
	if !strings.Contains(env.stdout.String(), wantMsg) {
		t.Fatalf("missing success line %q in %q", wantMsg, env.stdout.String())
	}
	got, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatalf("read restored output: %v", err)
	}
	if !bytes.Equal(got, dbBytes) {
		t.Fatalf("restored DB mismatch: got %q, want %q", got, dbBytes)
	}
}

func TestCovrsEndpointFailover(t *testing.T) {
	env := covrsNewEnv(t)
	env.store.getErrors["ep1"] = errors.New("covrs ep1 down")
	plaintext := covrsDBBytes(t)
	env.store.getData = covrsEncrypt(t, plaintext)

	outputPath := filepath.Join(t.TempDir(), "restored.db")
	if code := runRestore([]string{"remote-key", outputPath}, env.deps); code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr: %q)", code, env.stderr.String())
	}
	if len(env.store.gets) != 2 || env.store.gets[0] != "ep1" || env.store.gets[1] != "ep2" {
		t.Fatalf("expected ep1 then ep2, got %v", env.store.gets)
	}
	if !strings.Contains(env.stdout.String(), "  ep1: covrs ep1 down") {
		t.Fatalf("missing ep1 failure line: %q", env.stdout.String())
	}
	if !strings.Contains(env.stdout.String(), "Successfully restored legacy-db") {
		t.Fatalf("missing success line: %q", env.stdout.String())
	}
}

func TestCovrsDecryptFailureFailover(t *testing.T) {
	env := covrsNewEnv(t)
	plaintext := covrsDBBytes(t)
	otherKey := bytes.Repeat([]byte{0x42}, 32)
	corrupt, err := backup.Encrypt(plaintext, otherKey)
	if err != nil {
		t.Fatal(err)
	}
	env.store.getDataByEndpoint = map[string][]byte{
		"ep1": corrupt,
		"ep2": covrsEncrypt(t, plaintext),
	}

	outputPath := filepath.Join(t.TempDir(), "restored.db")
	if code := runRestore([]string{"remote-key", outputPath}, env.deps); code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr: %q)", code, env.stderr.String())
	}
	if len(env.store.gets) != 2 || env.store.gets[0] != "ep1" || env.store.gets[1] != "ep2" {
		t.Fatalf("expected corrupt ep1 then healthy ep2, got %v", env.store.gets)
	}
	got, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatalf("read restored output: %v", err)
	}
	if !bytes.Equal(got, plaintext) {
		t.Fatal("failover restore content mismatch")
	}
}

func TestCovrsDecryptFailure(t *testing.T) {
	env := covrsNewEnv(t)
	// Encrypt with a DIFFERENT key: GCM authentication must fail.
	otherKey := bytes.Repeat([]byte{0x42}, 32)
	enc, err := backup.Encrypt([]byte("secret payload"), otherKey)
	if err != nil {
		t.Fatal(err)
	}
	env.store.getData = enc

	outputPath := filepath.Join(t.TempDir(), "restored.db")
	if code := runRestore([]string{"remote-key", outputPath}, env.deps); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	stderr := env.stderr.String()
	if !strings.Contains(stderr, "Error: decrypt failed:") {
		t.Fatalf("missing decrypt error: %q", stderr)
	}
	if !strings.Contains(stderr, "The encryption key may be wrong or the backup may be corrupted.") {
		t.Fatalf("missing decrypt hint: %q", stderr)
	}
	if _, err := os.Stat(outputPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("output file must not exist after a failed restore, stat err = %v", err)
	}
}

func TestCovrsCreateTempFailure(t *testing.T) {
	env := covrsNewEnv(t)
	env.store.getData = covrsEncrypt(t, []byte("payload"))
	env.deps.createTemp = func(dir, pattern string) (*os.File, error) {
		return nil, errors.New("covrs temp boom")
	}
	if code := runRestore([]string{"remote-key", filepath.Join(t.TempDir(), "out.db")}, env.deps); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(env.stderr.String(), "Error: create temp file: covrs temp boom") {
		t.Fatalf("missing temp error: %q", env.stderr.String())
	}
}

func TestCovrsReopenFailure(t *testing.T) {
	env := covrsNewEnv(t)
	env.store.getData = covrsEncrypt(t, []byte("payload"))
	env.deps.openFile = func(name string) (*os.File, error) {
		return nil, errors.New("covrs reopen boom")
	}
	if code := runRestore([]string{"remote-key", filepath.Join(t.TempDir(), "out.db")}, env.deps); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(env.stderr.String(), "Error: reopen decrypted bundle: covrs reopen boom") {
		t.Fatalf("missing reopen error: %q", env.stderr.String())
	}
}

func TestCovrsRestorePayloadFailure(t *testing.T) {
	t.Run("corrupt bundle", func(t *testing.T) {
		env := covrsNewEnv(t)
		// Valid encryption, but the decrypted payload claims to be a bundle
		// and then contains garbage instead of a tar stream.
		payload := append([]byte(covrsBundleMagic), []byte("this is not a tar stream at all")...)
		env.store.getData = covrsEncrypt(t, payload)

		outputPath := filepath.Join(t.TempDir(), "out.db")
		if code := runRestore([]string{"remote-key", outputPath}, env.deps); code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !strings.Contains(env.stderr.String(), "Error: restore failed:") {
			t.Fatalf("missing restore error: %q", env.stderr.String())
		}
	})

	t.Run("injected error", func(t *testing.T) {
		env := covrsNewEnv(t)
		env.store.getData = covrsEncrypt(t, []byte("payload"))
		env.deps.restorePayload = func(ctx context.Context, bundle io.Reader, outputPath string, store media.ReplicaStore, endpoints []media.EndpointConfig) (backup.RestoreResult, error) {
			return backup.RestoreResult{}, errors.New("covrs restore boom")
		}
		if code := runRestore([]string{"remote-key", filepath.Join(t.TempDir(), "out.db")}, env.deps); code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !strings.Contains(env.stderr.String(), "Error: restore failed: covrs restore boom") {
			t.Fatalf("missing restore error: %q", env.stderr.String())
		}
	})
}
