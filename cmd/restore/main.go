// restore is a standalone CLI tool to download and decrypt a backup.
//
// Usage:
//
//	restore [-config config.toml] <s3-backup-key> <output.db>
//
// Configuration:
//
//	config.toml                  media.endpoints (endpoint definitions)
//	BACKUP_ENCRYPTION_KEY        hex-encoded 64-character AES-256 key (required)
//	MEDIA_S3_<ID>_ACCESS_KEY_ID  per-endpoint access key (required)
//	MEDIA_S3_<ID>_SECRET_ACCESS_KEY  per-endpoint secret key (required)
//
// Example:
//
//	restore backups/mentis-2026-05-12T03-00-00.bundle.enc mentis_restored.db
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/i5heu/MentisEterna/internal/backup"
	"github.com/i5heu/MentisEterna/internal/config"
	"github.com/i5heu/MentisEterna/internal/media"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := runRestoreContext(ctx, os.Args[1:], defaultRestoreDeps())
	stop()
	os.Exit(code)
}

// restoreDeps collects every side effect of the tool so tests can replace
// them with fakes. Build one with defaultRestoreDeps and override individual
// fields.
type restoreDeps struct {
	stat              func(name string) (os.FileInfo, error)
	loadConfig        func(path string) error
	applyBackupConfig func(path string) error
	getenv            func(key string) string
	keyFromHex        func(hexKey string) ([]byte, error)
	buildEndpoints    func() ([]media.EndpointConfig, error)
	newStore          func() media.ReplicaStore
	decryptToPath     func(ctx context.Context, src io.Reader, key []byte, dstPath string) error
	restorePayload    func(ctx context.Context, bundle io.Reader, outputPath string, store media.ReplicaStore, endpoints []media.EndpointConfig) (backup.RestoreResult, error)
	createTemp        func(dir, pattern string) (*os.File, error)
	openFile          func(name string) (*os.File, error)
	logf              func(format string, args ...any)
	stdout            io.Writer
	stderr            io.Writer
}

// defaultRestoreDeps returns the production wiring: real config, environment,
// S3 store, backup crypto and restore pipeline.
func defaultRestoreDeps() restoreDeps {
	return restoreDeps{
		stat:              os.Stat,
		loadConfig:        config.Load,
		applyBackupConfig: backup.ApplyConfigFile,
		getenv:            os.Getenv,
		keyFromHex:        backup.KeyFromHex,
		buildEndpoints:    media.BuildEndpoints,
		newStore:          func() media.ReplicaStore { return media.NewS3Store() },
		decryptToPath:     backup.DecryptToPath,
		restorePayload:    backup.RestorePayload,
		createTemp:        os.CreateTemp,
		openFile:          os.Open,
		logf:              log.Printf,
		stdout:            os.Stdout,
		stderr:            os.Stderr,
	}
}

// writef writes a formatted message to w, explicitly ignoring the write
// error in this one place: a CLI's own stdout/stderr writes are not
// actionable (the original code wrote to os.Stdout/os.Stderr directly,
// which errcheck exempts), and routing every message through the injected
// writer keeps the output capturable in tests.
func writef(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, format, args...)
}

// backupKeyTimeTolerance is the maximum legitimate skew between the
// timestamp embedded in the requested object key and the restored
// manifest's created_at. Both are written by the same backup run (the
// manifest at bundle build, the key at upload), so the real skew is
// seconds; one hour sits far above any legitimate run yet far below the
// interval between two distinct backups.
const backupKeyTimeTolerance = time.Hour

// checkRestoredObjectIdentity binds a restored payload to the requested
// object key. A malicious or misbehaving endpoint can answer a GET for key
// K with a different (older but valid) object O; per-chunk authentication
// cannot see the swap because the AAD does not include the key. The
// requested key embeds the backup timestamp and the restored manifest
// carries created_at, so a disagreement beyond backupKeyTimeTolerance — or
// a key whose timestamp cannot be parsed at all while the manifest has one
// — means the served object is not the requested one. Legacy bare-database
// payloads carry no manifest timestamp and are exempt (nothing to bind).
func checkRestoredObjectIdentity(remoteKey string, result backup.RestoreResult) error {
	if result.CreatedAt == "" {
		return nil
	}
	keyTime, err := backup.ParseBackupTime(remoteKey)
	if err != nil {
		return fmt.Errorf("backup object identity check: requested key %q has no parseable backup timestamp (%v) but the restored manifest was created at %s — the served object cannot be bound to the requested key", remoteKey, err, result.CreatedAt)
	}
	createdTime, err := time.Parse(time.RFC3339, result.CreatedAt)
	if err != nil {
		return fmt.Errorf("backup object identity check: restored manifest created_at %q is not an RFC3339 timestamp: %v", result.CreatedAt, err)
	}
	skew := keyTime.Sub(createdTime)
	if skew < 0 {
		skew = -skew
	}
	if skew > backupKeyTimeTolerance {
		return fmt.Errorf("backup object identity MISMATCH: requested key %q embeds %s but the restored manifest was created at %s (skew %s exceeds tolerance %s) — the endpoint served a different object than the one requested (possible substitution)",
			remoteKey, keyTime.UTC().Format(time.RFC3339), result.CreatedAt, skew, backupKeyTimeTolerance)
	}
	return nil
}

// runRestore executes the restore tool without external cancellation and
// returns the process exit code (0 success, 1 error, 2 flag parse error).
func runRestore(args []string, deps restoreDeps) int {
	return runRestoreContext(context.Background(), args, deps)
}

// runRestoreContext is the cancellation-aware restore entry point. The main
// function connects it to SIGINT/SIGTERM; tests can supply their own context.
func runRestoreContext(ctx context.Context, args []string, deps restoreDeps) int {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	configPath := fs.String("config", "config.toml", "path to TOML config file; if absent, defaults are used")
	if err := fs.Parse(args); err != nil {
		// Match the default CommandLine's ExitOnError semantics: usage
		// requests (-h/-help) exit 0, parse failures exit 2.
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() < 2 {
		writef(deps.stderr, "Usage: restore [-config config.toml] <s3-backup-key> <output.db>\n")
		writef(deps.stderr, "\nConfiguration:\n")
		writef(deps.stderr, "  config.toml                    media.endpoints (endpoint definitions)\n")
		writef(deps.stderr, "  BACKUP_ENCRYPTION_KEY          hex-encoded 64-char AES-256 key\n")
		writef(deps.stderr, "  MEDIA_S3_<ID>_ACCESS_KEY_ID    per-endpoint access key\n")
		writef(deps.stderr, "  MEDIA_S3_<ID>_SECRET_ACCESS_KEY per-endpoint secret key\n")
		return 1
	}
	remoteKey := fs.Arg(0)
	outputPath := fs.Arg(1)

	if fi, err := deps.stat(*configPath); err == nil && fi != nil {
		if err := deps.loadConfig(*configPath); err != nil {
			deps.logf("config: %v", err)
			return 1
		}
		if err := deps.applyBackupConfig(*configPath); err != nil {
			deps.logf("config: %v", err)
			return 1
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		deps.logf("config: stat %s: %v", *configPath, err)
		return 1
	} else {
		deps.logf("config: %s not found; using defaults (copy config.default.toml to customize)", *configPath)
	}

	// Load encryption key.
	hexKey := deps.getenv("BACKUP_ENCRYPTION_KEY")
	if hexKey == "" {
		writef(deps.stderr, "Error: BACKUP_ENCRYPTION_KEY environment variable is not set\n")
		return 1
	}
	key, err := deps.keyFromHex(hexKey)
	if err != nil {
		writef(deps.stderr, "Error: invalid BACKUP_ENCRYPTION_KEY: %v\n", err)
		return 1
	}

	// Load S3 endpoint configuration (definitions from config.toml, keys from env).
	endpoints, err := deps.buildEndpoints()
	if err != nil {
		writef(deps.stderr, "Error: loading S3 config: %v\n", err)
		writef(deps.stderr, "Set media.endpoints in config.toml and the matching MEDIA_S3_<ID>_* key env vars.\n")
		return 1
	}

	store := deps.newStore()

	// Try each configured endpoint until one succeeds. Download and decrypt
	// failures are replica-local; payload restore failures remain fatal because
	// they may already have produced media side effects.
	var decryptErrs []error
	for _, ep := range endpoints {
		if err := ctx.Err(); err != nil {
			writef(deps.stderr, "Error: restore canceled: %v\n", err)
			return 1
		}
		writef(deps.stdout, "Trying endpoint %s...\n", ep.ID)

		rc, err := store.Get(ctx, ep, remoteKey)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				writef(deps.stderr, "Error: restore canceled: %v\n", ctxErr)
				return 1
			}
			writef(deps.stdout, "  %s: %v\n", ep.ID, err)
			continue
		}

		// Decrypt streaming (both the chunked format and the legacy
		// one-shot format are auto-detected) into a temp file.
		bundlePath, err := deps.createTemp("", "mentis-restore-bundle-*")
		if err != nil {
			writef(deps.stderr, "Error: create temp file: %v\n", err)
			_ = rc.Close()
			return 1
		}
		bundleTmpPath := bundlePath.Name()
		_ = bundlePath.Close()
		if err := deps.decryptToPath(ctx, rc, key, bundleTmpPath); err != nil {
			_ = rc.Close()
			_ = os.Remove(bundleTmpPath)
			if ctxErr := ctx.Err(); ctxErr != nil {
				writef(deps.stderr, "Error: restore canceled: %v\n", ctxErr)
				return 1
			}
			writef(deps.stdout, "  %s: decrypt failed: %v\n", ep.ID, err)
			decryptErrs = append(decryptErrs, fmt.Errorf("%s: %w", ep.ID, err))
			continue
		}
		_ = rc.Close()
		defer func() { _ = os.Remove(bundleTmpPath) }()

		bundleFile, err := deps.openFile(bundleTmpPath)
		if err != nil {
			writef(deps.stderr, "Error: reopen decrypted bundle: %v\n", err)
			return 1
		}
		result, err := deps.restorePayload(ctx, bundleFile, outputPath, store, endpoints)
		_ = bundleFile.Close()
		if err != nil {
			writef(deps.stderr, "Error: restore failed: %v\n", err)
			return 1
		}

		// Object-substitution detection (audit M10 residual): the MEB1 AAD
		// binds label+version+chunk index but not the object key, so a
		// malicious endpoint can serve an older valid object for the
		// requested key and every per-chunk tag still verifies. Bind the
		// restored payload to the REQUESTED key: the key embeds the backup
		// run's timestamp and the manifest carries its own created_at.
		if err := checkRestoredObjectIdentity(remoteKey, result); err != nil {
			writef(deps.stderr, "Error: %v\n", err)
			writef(deps.stderr, "The restored output at %s may be a substituted backup; verify it before use.\n", outputPath)
			return 1
		}

		writef(deps.stdout, "Successfully restored %s (%d DB bytes, %d media file(s), %d media upload(s)) to %s\n",
			result.Format, result.DBBytes, result.MediaFiles, result.MediaCopies, outputPath)
		if result.CreatedAt != "" {
			writef(deps.stdout, "Backup created at: %s\n", result.CreatedAt)
		}
		writef(deps.stdout, "Restored databases are data-only: sessions, passkeys, secrets, and pending jobs were cleared; log in again after starting the server.\n")
		return 0
	}

	if len(decryptErrs) != 0 {
		writef(deps.stderr, "Error: decrypt failed: %v\n", errors.Join(decryptErrs...))
		writef(deps.stderr, "The encryption key may be wrong or the backup may be corrupted.\n")
		writef(deps.stderr, "All downloaded replicas failed authentication.\n")
		return 1
	}
	writef(deps.stderr, "Error: failed to download backup from any configured S3 endpoint\n")
	return 1
}
