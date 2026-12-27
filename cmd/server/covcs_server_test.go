package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/config"
	"github.com/i5heu/MentisEterna/internal/db"
)

// Tests for the refactored server bootstrap (runServer) plus extra edge
// cases for requireExistingDBUnlessCreate / isInMemoryDBPath (the existing
// main_test.go covers the basic paths). All helpers carry the covcs_ prefix.

// covcsLog records logf messages.
type covcsLog struct {
	messages []string
}

func (l *covcsLog) printf(format string, args ...any) {
	l.messages = append(l.messages, fmt.Sprintf(format, args...))
}

func (l *covcsLog) contains(substr string) bool {
	for _, m := range l.messages {
		if strings.Contains(m, substr) {
			return true
		}
	}
	return false
}

// covcsEnv bundles the fakes around a runServer invocation.
type covcsEnv struct {
	deps   serverDeps
	cfg    *config.Config
	log    *covcsLog
	stderr *bytes.Buffer

	db       *db.DB
	openCall []string

	startCalls []string
	startErr   error

	notifyCreated bool
	notifyStopped bool
}

// covcsNewEnv builds serverDeps with recording fakes. The database path
// defaults to an in-memory path so the existence check passes; tests
// override env.cfg.Database.Path for the failure scenarios.
func covcsNewEnv(t *testing.T) *covcsEnv {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.Database.Path = ":memory:"
	cfg.Server.Addr = "127.0.0.1:0"

	env := &covcsEnv{
		cfg:    &cfg,
		log:    &covcsLog{},
		stderr: &bytes.Buffer{},
	}

	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open in-memory db: %v", err)
	}
	env.db = d                          // closed by runServer's defer; tests assert that
	t.Cleanup(func() { _ = d.Close() }) // no-op when runServer already closed it

	deps := defaultServerDeps()
	deps.stat = func(name string) (os.FileInfo, error) {
		return nil, fmt.Errorf("stat %s: %w", name, os.ErrNotExist)
	}
	deps.loadConfig = func(path string) error { return nil }
	deps.getConfig = func() *config.Config { return env.cfg }
	deps.openDB = func(path string) (*db.DB, error) {
		env.openCall = append(env.openCall, path)
		return env.db, nil
	}
	deps.startServer = func(ctx context.Context, d *db.DB, addr string) error {
		env.startCalls = append(env.startCalls, addr)
		return env.startErr
	}
	deps.notifyContext = func(parent context.Context, signals ...os.Signal) (context.Context, context.CancelFunc) {
		env.notifyCreated = true
		return parent, func() { env.notifyStopped = true }
	}
	deps.logf = env.log.printf
	deps.stderr = env.stderr
	env.deps = deps
	return env
}

func TestCovcsDefaultDepsAreFullyWired(t *testing.T) {
	deps := defaultServerDeps()
	if deps.stat == nil || deps.loadConfig == nil || deps.getConfig == nil ||
		deps.openDB == nil || deps.startServer == nil || deps.notifyContext == nil ||
		deps.logf == nil || deps.stderr == nil {
		t.Fatal("defaultServerDeps returned nil fields")
	}
}

func TestCovcsNewServerLLMClients(t *testing.T) {
	// Constructing the clients only reads config/env — no network I/O.
	embedding, title, autoTagger, subtask, ocr, stt := newServerLLMClients()
	if embedding == nil || title == nil || autoTagger == nil || subtask == nil || ocr == nil || stt == nil {
		t.Fatal("newServerLLMClients returned a nil client")
	}
}

func TestCovcsFlagParsing(t *testing.T) {
	t.Run("unknown flag exits 2", func(t *testing.T) {
		env := covcsNewEnv(t)
		if code := runServer([]string{"-bogus"}, env.deps); code != 2 {
			t.Fatalf("exit code = %d, want 2", code)
		}
	})

	t.Run("help exits 0", func(t *testing.T) {
		env := covcsNewEnv(t)
		if code := runServer([]string{"-h"}, env.deps); code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
	})
}

func TestCovcsConfigHandling(t *testing.T) {
	t.Run("missing config logs and continues", func(t *testing.T) {
		env := covcsNewEnv(t)
		env.deps.stat = os.Stat
		if code := runServer([]string{"-config", filepath.Join(t.TempDir(), "missing.toml")}, env.deps); code != 0 {
			t.Fatalf("exit code = %d, want 0 (log: %v)", code, env.log.messages)
		}
		if !env.log.contains("not found; using defaults") {
			t.Fatalf("expected defaults log, got %v", env.log.messages)
		}
	})

	t.Run("existing config is loaded", func(t *testing.T) {
		env := covcsNewEnv(t)
		cfgPath := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(cfgPath, []byte("[server]\naddr = \"127.0.0.1:0\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		env.deps.stat = os.Stat
		loaded := false
		env.deps.loadConfig = func(path string) error {
			loaded = true
			return nil
		}
		if code := runServer([]string{"-config", cfgPath}, env.deps); code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
		if !loaded {
			t.Fatal("loadConfig was not called for an existing config file")
		}
	})

	t.Run("real config.Load integration", func(t *testing.T) {
		env := covcsNewEnv(t)
		cfgPath := filepath.Join(t.TempDir(), "config.toml")
		cfgBody := "[database]\npath = \":memory:\"\n\n[server]\naddr = \"127.0.0.1:9\"\n"
		if err := os.WriteFile(cfgPath, []byte(cfgBody), 0o644); err != nil {
			t.Fatal(err)
		}
		config.Reset()
		t.Cleanup(config.Reset)
		env.deps.stat = os.Stat
		env.deps.loadConfig = config.Load
		// Read the path/addr from the real global config like production.
		env.deps.getConfig = config.Get
		if code := runServer([]string{"-config", cfgPath}, env.deps); code != 0 {
			t.Fatalf("exit code = %d, want 0 (log: %v)", code, env.log.messages)
		}
		if config.Get().Server.Addr != "127.0.0.1:9" {
			t.Fatalf("config.Load did not apply the file: addr = %q", config.Get().Server.Addr)
		}
		if len(env.startCalls) != 1 || env.startCalls[0] != "127.0.0.1:9" {
			t.Fatalf("startServer addr = %v, want [127.0.0.1:9]", env.startCalls)
		}
	})

	t.Run("config load failure is fatal", func(t *testing.T) {
		env := covcsNewEnv(t)
		cfgPath := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(cfgPath, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		env.deps.stat = os.Stat
		env.deps.loadConfig = func(path string) error { return errors.New("covcs bad toml") }
		if code := runServer([]string{"-config", cfgPath}, env.deps); code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !env.log.contains("config: covcs bad toml") {
			t.Fatalf("expected config error log, got %v", env.log.messages)
		}
	})

	t.Run("config stat failure other than not-exist is fatal", func(t *testing.T) {
		env := covcsNewEnv(t)
		env.deps.stat = func(name string) (os.FileInfo, error) {
			return nil, errors.New("covcs permission denied")
		}
		if code := runServer(nil, env.deps); code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !env.log.contains("config: stat") {
			t.Fatalf("expected config stat error log, got %v", env.log.messages)
		}
	})
}

func TestCovcsRequireExistingDBUnlessCreateEdgeCases(t *testing.T) {
	t.Run("rejects a directory path", func(t *testing.T) {
		dir := t.TempDir()
		err := requireExistingDBUnlessCreate(dir, false)
		if err == nil || !strings.Contains(err.Error(), "is a directory") {
			t.Fatalf("expected directory error, got %v", err)
		}
	})

	t.Run("create flag allows a directory path", func(t *testing.T) {
		if err := requireExistingDBUnlessCreate(t.TempDir(), true); err != nil {
			t.Fatalf("create flag should short-circuit, got %v", err)
		}
	})

	t.Run("reports stat errors other than not-exist", func(t *testing.T) {
		// A path beneath a regular file fails with ENOTDIR (not ErrNotExist).
		file := filepath.Join(t.TempDir(), "regular-file")
		if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		err := requireExistingDBUnlessCreate(filepath.Join(file, "sub.db"), false)
		if err == nil || !strings.Contains(err.Error(), "stat db") {
			t.Fatalf("expected stat error, got %v", err)
		}
	})

	t.Run("missing db error message mentions create-db", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing.db")
		err := requireExistingDBUnlessCreate(missing, false)
		if err == nil || !strings.Contains(err.Error(), "--create-db") {
			t.Fatalf("expected create-db hint, got %v", err)
		}
	})

	t.Run("whitespace-padded in-memory path is allowed", func(t *testing.T) {
		if err := requireExistingDBUnlessCreate("  :memory:  ", false); err != nil {
			t.Fatalf("expected trimmed in-memory path to be allowed, got %v", err)
		}
	})
}

func TestCovcsIsInMemoryDBPath(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{":memory:", true},
		{"  :memory:  ", true},
		{"file:mentis?mode=memory&cache=shared", true},
		{"file:mentis?mode=memory", true},
		{"file:?mode=memory", true},
		{"file:mentis.db", false},
		{"file:mentis?mode=rw", false},
		{"mentis.db", false},
		{"", false},
		{"memory", false},
		{":memory:?cache=shared", false}, // not exactly ":memory:" and no file: prefix
	}
	for _, tc := range cases {
		if got := isInMemoryDBPath(tc.path); got != tc.want {
			t.Errorf("isInMemoryDBPath(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

func TestCovcsRunServerMissingDB(t *testing.T) {
	env := covcsNewEnv(t)
	env.cfg.Database.Path = filepath.Join(t.TempDir(), "missing.db")

	if code := runServer(nil, env.deps); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !env.log.contains("does not exist") || !env.log.contains("--create-db") {
		t.Fatalf("expected missing-db log, got %v", env.log.messages)
	}
	if len(env.openCall) != 0 {
		t.Fatalf("openDB must not be called when the existence check fails, got %v", env.openCall)
	}
	if len(env.startCalls) != 0 {
		t.Fatalf("startServer must not be called when the existence check fails")
	}
}

func TestCovcsRunServerCreateDBFlag(t *testing.T) {
	env := covcsNewEnv(t)
	missing := filepath.Join(t.TempDir(), "missing.db")
	env.cfg.Database.Path = missing

	if code := runServer([]string{"-create-db"}, env.deps); code != 0 {
		t.Fatalf("exit code = %d, want 0 (log: %v)", code, env.log.messages)
	}
	if len(env.openCall) != 1 || env.openCall[0] != missing {
		t.Fatalf("openDB calls = %v, want [%s]", env.openCall, missing)
	}
}

func TestCovcsRunServerOpenDBFailure(t *testing.T) {
	env := covcsNewEnv(t)
	env.deps.openDB = func(path string) (*db.DB, error) {
		env.openCall = append(env.openCall, path)
		return nil, errors.New("covcs open boom")
	}
	if code := runServer(nil, env.deps); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !env.log.contains("open db: covcs open boom") {
		t.Fatalf("expected open db error log, got %v", env.log.messages)
	}
	if len(env.startCalls) != 0 {
		t.Fatal("startServer must not be called after an open failure")
	}
}

func TestCovcsRunServerStartFailure(t *testing.T) {
	env := covcsNewEnv(t)
	env.startErr = errors.New("covcs start boom")
	if code := runServer(nil, env.deps); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !env.log.contains("server: covcs start boom") {
		t.Fatalf("expected server error log, got %v", env.log.messages)
	}
	// The signal context must still have been created and stopped.
	if !env.notifyCreated || !env.notifyStopped {
		t.Fatalf("notifyContext created=%v stopped=%v, want both true", env.notifyCreated, env.notifyStopped)
	}
}

func TestCovcsRunServerSuccess(t *testing.T) {
	env := covcsNewEnv(t)
	if code := runServer(nil, env.deps); code != 0 {
		t.Fatalf("exit code = %d, want 0 (log: %v)", code, env.log.messages)
	}

	// The configured addr reached startServer, and the shutdown was logged.
	if len(env.startCalls) != 1 || env.startCalls[0] != "127.0.0.1:0" {
		t.Fatalf("startServer calls = %v, want [127.0.0.1:0]", env.startCalls)
	}
	if !env.log.contains("server stopped, database closed") {
		t.Fatalf("expected shutdown log, got %v", env.log.messages)
	}
	if !env.notifyCreated || !env.notifyStopped {
		t.Fatalf("notifyContext created=%v stopped=%v, want both true", env.notifyCreated, env.notifyStopped)
	}

	// runServer closes the database it opened (deferred Close).
	if err := env.db.Ping(); err == nil {
		t.Fatal("expected the database to be closed after runServer returns")
	}
}

func TestCovcsRunServerInMemoryDBPathNeedsNoCreateFlag(t *testing.T) {
	env := covcsNewEnv(t)
	env.cfg.Database.Path = "file:covcs?mode=memory&cache=shared"

	if code := runServer(nil, env.deps); code != 0 {
		t.Fatalf("exit code = %d, want 0 (log: %v)", code, env.log.messages)
	}
	if len(env.openCall) != 1 || env.openCall[0] != "file:covcs?mode=memory&cache=shared" {
		t.Fatalf("openDB calls = %v", env.openCall)
	}
}
