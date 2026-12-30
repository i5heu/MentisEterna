package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/internal/config"
	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/internal/llm"
	"github.com/i5heu/MentisEterna/internal/searchindex"
)

// Tests for the refactored backfill tool (runBackfill). The production
// wiring lives in defaultBackfillDeps; tests override the side-effecting
// fields with fakes while keeping real in-memory SQLite for the query and
// index writes. All helpers carry the covbf_ prefix.

// covbfFakeEmbedder is a deterministic, hermetic llm.Embedder returning
// fixed-dimension vectors (the vss tables are created with dimension 2560).
type covbfFakeEmbedder struct {
	dim int
	err error
}

func (e *covbfFakeEmbedder) GenerateEmbedding(text string) ([]float64, error) {
	if e.err != nil {
		return nil, e.err
	}
	v := make([]float64, e.dim)
	if len(text) == 0 {
		return v, nil
	}
	for i := range v {
		v[i] = float64((int(text[i%len(text)])+i)%7) * 0.001
	}
	return v, nil
}

// covbfLog records logf messages.
type covbfLog struct {
	messages []string
}

func (l *covbfLog) printf(format string, args ...any) {
	l.messages = append(l.messages, fmt.Sprintf(format, args...))
}

func (l *covbfLog) contains(substr string) bool {
	for _, m := range l.messages {
		if strings.Contains(m, substr) {
			return true
		}
	}
	return false
}

// covbfEnv bundles the test fakes around a runBackfill invocation.
type covbfEnv struct {
	deps   backfillDeps
	db     *db.DB
	stdout *bytes.Buffer
	log    *covbfLog
	sleeps []time.Duration
	// indexed records noteID → chunk count observed inside the run (the
	// runner closes the DB when it returns, so post-run queries are
	// impossible; the spy replaceIndex records during the run instead).
	indexed map[int64]int
}

// covbfNewEnv builds a backfillDeps wired to a fresh in-memory database, a
// fake embedder and recording stubs. Callers override individual deps fields
// for error-path tests.
func covbfNewEnv(t *testing.T) *covbfEnv {
	t.Helper()
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open in-memory db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	env := &covbfEnv{
		db:      d,
		stdout:  &bytes.Buffer{},
		log:     &covbfLog{},
		indexed: map[int64]int{},
	}
	deps := defaultBackfillDeps()
	deps.stat = func(name string) (os.FileInfo, error) {
		// Default: config file does not exist.
		return nil, fmt.Errorf("stat %s: %w", name, os.ErrNotExist)
	}
	deps.loadConfig = func(path string) error { return nil }
	deps.openDB = func(path string) (*db.DB, error) { return d, nil }
	deps.newEmbedder = func() llm.Embedder { return &covbfFakeEmbedder{dim: 2560} }
	deps.beginUse = func(client any) func() { return func() {} }
	deps.sleep = func(d time.Duration) { env.sleeps = append(env.sleeps, d) }
	deps.logf = env.log.printf
	deps.stdout = env.stdout
	// Spy on the real index writer to record per-note chunk counts while
	// the database is still open.
	deps.replaceIndex = func(ctx context.Context, db *sql.DB, embedder llm.Embedder, doc searchindex.Document) (int, error) {
		n, err := searchindex.ReplaceNoteIndexContext(ctx, db, embedder, doc)
		if err == nil {
			var cnt int
			if qerr := db.QueryRow(`SELECT COUNT(*) FROM note_search_chunks WHERE note_id = ?`, doc.NoteID).Scan(&cnt); qerr == nil {
				env.indexed[doc.NoteID] = cnt
			}
		}
		return n, err
	}
	env.deps = deps
	return env
}

// covbfInsertNote inserts a note (plus optional body update) and returns its ID.
func covbfInsertNote(t *testing.T, d *db.DB, title, body string) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO notes (title) VALUES (?)`, title)
	if err != nil {
		t.Fatalf("insert note: %v", err)
	}
	id, _ := res.LastInsertId()
	if body != "" {
		if _, err := d.Exec(`INSERT INTO updates (note_id, body) VALUES (?, ?)`, id, body); err != nil {
			t.Fatalf("insert update: %v", err)
		}
	}
	return id
}

func TestCovbfDefaultDepsAreFullyWired(t *testing.T) {
	deps := defaultBackfillDeps()
	if deps.stat == nil || deps.loadConfig == nil || deps.openDB == nil ||
		deps.vssAvailable == nil || deps.newEmbedder == nil || deps.beginUse == nil ||
		deps.loadDocument == nil || deps.replaceIndex == nil || deps.sleep == nil ||
		deps.logf == nil || deps.stdout == nil {
		t.Fatal("defaultBackfillDeps returned nil fields")
	}

	// Exercise the production func literals: the VSS probe against a real
	// in-memory database and the real embedding-client constructor (reads
	// config only, no network).
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open in-memory db: %v", err)
	}
	defer func() { _ = d.Close() }()
	if !deps.vssAvailable(d) {
		t.Fatal("expected VSS to be available with the bundled vec0 extension")
	}
	if client := deps.newEmbedder(); client == nil {
		t.Fatal("newEmbedder returned nil")
	}
	if release := deps.beginUse(struct{}{}); release == nil {
		t.Fatal("beginUse returned nil release func")
	} else {
		release()
	}
}

func TestCovbfFlagParsing(t *testing.T) {
	t.Run("unknown flag exits 2", func(t *testing.T) {
		env := covbfNewEnv(t)
		if code := runBackfill(context.Background(), []string{"-bogus"}, env.deps); code != 2 {
			t.Fatalf("exit code = %d, want 2", code)
		}
	})

	t.Run("help exits 0", func(t *testing.T) {
		env := covbfNewEnv(t)
		if code := runBackfill(context.Background(), []string{"-h"}, env.deps); code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
	})

	t.Run("flag values are honored", func(t *testing.T) {
		env := covbfNewEnv(t)
		covbfInsertNote(t, env.db, "Flag Note", "body")
		code := runBackfill(context.Background(), []string{"-db", "ignored.db", "-batch", "7", "-sleep", "3ms", "-config", "missing.toml"}, env.deps)
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (log: %v)", code, env.log.messages)
		}
		out := env.stdout.String()
		if !strings.Contains(out, "batch size 7, sleep 3ms") {
			t.Fatalf("output does not reflect flag values:\n%s", out)
		}
	})
}

func TestCovbfConfigHandling(t *testing.T) {
	t.Run("missing config file logs and continues with defaults", func(t *testing.T) {
		env := covbfNewEnv(t)
		// Real os.Stat against a definitely-missing path.
		env.deps.stat = os.Stat
		code := runBackfill(context.Background(), []string{"-config", filepath.Join(t.TempDir(), "no-such-config.toml")}, env.deps)
		if code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
		if !env.log.contains("not found; using defaults") {
			t.Fatalf("expected 'not found; using defaults' log, got %v", env.log.messages)
		}
	})

	t.Run("existing config file is loaded", func(t *testing.T) {
		env := covbfNewEnv(t)
		cfgPath := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(cfgPath, []byte("[database]\npath = \"x.db\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		env.deps.stat = os.Stat
		loaded := false
		env.deps.loadConfig = func(path string) error {
			loaded = true
			if path != cfgPath {
				t.Errorf("loadConfig path = %q, want %q", path, cfgPath)
			}
			return nil
		}
		if code := runBackfill(context.Background(), []string{"-config", cfgPath}, env.deps); code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
		if !loaded {
			t.Fatal("loadConfig was not called for an existing config file")
		}
	})

	t.Run("real config.Load integration", func(t *testing.T) {
		env := covbfNewEnv(t)
		cfgPath := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(cfgPath, []byte("[server]\naddr = \"127.0.0.1:0\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		config.Reset()
		t.Cleanup(config.Reset)
		env.deps.stat = os.Stat
		env.deps.loadConfig = config.Load
		if code := runBackfill(context.Background(), []string{"-config", cfgPath}, env.deps); code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
		if config.Get().Server.Addr != "127.0.0.1:0" {
			t.Fatalf("config.Load did not apply the file: addr = %q", config.Get().Server.Addr)
		}
	})

	t.Run("config load failure is fatal", func(t *testing.T) {
		env := covbfNewEnv(t)
		cfgPath := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(cfgPath, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		env.deps.stat = os.Stat
		env.deps.loadConfig = func(path string) error { return errors.New("covbf bad toml") }
		if code := runBackfill(context.Background(), []string{"-config", cfgPath}, env.deps); code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !env.log.contains("config: covbf bad toml") {
			t.Fatalf("expected config error log, got %v", env.log.messages)
		}
	})

	t.Run("config stat failure other than not-exist is fatal", func(t *testing.T) {
		env := covbfNewEnv(t)
		env.deps.stat = func(name string) (os.FileInfo, error) {
			return nil, errors.New("covbf permission denied")
		}
		if code := runBackfill(context.Background(), nil, env.deps); code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !env.log.contains("config: stat") || !env.log.contains("covbf permission denied") {
			t.Fatalf("expected config stat error log, got %v", env.log.messages)
		}
	})
}

func TestCovbfOpenDBFailure(t *testing.T) {
	env := covbfNewEnv(t)
	env.deps.openDB = func(path string) (*db.DB, error) { return nil, errors.New("covbf open boom") }
	if code := runBackfill(context.Background(), nil, env.deps); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !env.log.contains("open db: covbf open boom") {
		t.Fatalf("expected open db error log, got %v", env.log.messages)
	}
}

func TestCovbfVSSUnavailable(t *testing.T) {
	env := covbfNewEnv(t)
	env.deps.vssAvailable = func(d *db.DB) bool { return false }
	if code := runBackfill(context.Background(), nil, env.deps); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(env.stdout.String(), "sqlite-vec is not available") {
		t.Fatalf("expected VSS warning on stdout, got %q", env.stdout.String())
	}
}

func TestCovbfQueryFailure(t *testing.T) {
	env := covbfNewEnv(t)
	// Drop the notes table so the backlog query fails.
	if _, err := env.db.Exec(`DROP TABLE notes`); err != nil {
		t.Fatalf("drop notes: %v", err)
	}
	if code := runBackfill(context.Background(), nil, env.deps); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !env.log.contains("query notes:") {
		t.Fatalf("expected query error log, got %v", env.log.messages)
	}
}

func TestCovbfNothingToDo(t *testing.T) {
	t.Run("no notes at all", func(t *testing.T) {
		env := covbfNewEnv(t)
		if code := runBackfill(context.Background(), nil, env.deps); code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
		if !strings.Contains(env.stdout.String(), "All notes already have search embeddings. Nothing to do.") {
			t.Fatalf("unexpected stdout: %q", env.stdout.String())
		}
	})

	t.Run("all notes already indexed", func(t *testing.T) {
		env := covbfNewEnv(t)
		id := covbfInsertNote(t, env.db, "Indexed", "body")
		if _, err := env.db.Exec(`INSERT INTO note_search_chunks (note_id, field, ordinal, content) VALUES (?, 'title', 0, 'Indexed')`, id); err != nil {
			t.Fatalf("insert chunk: %v", err)
		}
		if code := runBackfill(context.Background(), nil, env.deps); code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
		if !strings.Contains(env.stdout.String(), "Nothing to do.") {
			t.Fatalf("expected nothing-to-do message, got %q", env.stdout.String())
		}
	})
}

// TestCovbfHappyPath runs the fully real indexing pipeline (real
// LoadDocument + ReplaceNoteIndex against in-memory SQLite with the vec
// extension) with only the embedder faked.
func TestCovbfHappyPath(t *testing.T) {
	env := covbfNewEnv(t)
	id1 := covbfInsertNote(t, env.db, "Alpha", "first body")
	id2 := covbfInsertNote(t, env.db, "Beta", "second body")
	id3 := covbfInsertNote(t, env.db, "Gamma", "third body")

	code := runBackfill(context.Background(), []string{"-batch", "1", "-sleep", "5ms"}, env.deps)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (log: %v)", code, env.log.messages)
	}

	out := env.stdout.String()
	if !strings.Contains(out, "Generating search embeddings for 3 notes (batch size 1, sleep 5ms)") {
		t.Fatalf("missing header line:\n%s", out)
	}
	for _, want := range []string{`Indexed note %d: "Alpha"`, `Indexed note %d: "Beta"`, `Indexed note %d: "Gamma"`} {
		found := false
		for _, id := range []int64{id1, id2, id3} {
			if strings.Contains(out, fmt.Sprintf(want, id)) {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("missing progress line %q in:\n%s", want, out)
		}
	}
	if !strings.Contains(out, "Backfill complete.") {
		t.Fatalf("missing completion line:\n%s", out)
	}

	// Every note must actually have search chunks now (recorded by the spy
	// while the DB was still open).
	for _, id := range []int64{id1, id2, id3} {
		if env.indexed[id] == 0 {
			t.Fatalf("note %d has no search chunks after backfill (indexed: %v)", id, env.indexed)
		}
	}

	// batch=1 with 3 notes: sleep after notes 1 and 2, never after the last.
	if len(env.sleeps) != 2 {
		t.Fatalf("expected 2 sleeps with batch=1 over 3 notes, got %d (%v)", len(env.sleeps), env.sleeps)
	}
	for _, d := range env.sleeps {
		if d != 5*time.Millisecond {
			t.Fatalf("sleep duration = %v, want 5ms", d)
		}
	}
}

func TestCovbfBatchSleepLogic(t *testing.T) {
	cases := []struct {
		name       string
		notes      int
		batch      int
		wantSleeps int
	}{
		{"batch larger than backlog", 3, 5, 0},
		{"batch divides backlog evenly", 4, 2, 1}, // sleep after note 2 only (not after last)
		{"batch one", 2, 1, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := covbfNewEnv(t)
			for i := 0; i < tc.notes; i++ {
				covbfInsertNote(t, env.db, fmt.Sprintf("N%d", i), "body")
			}
			// Mock the index writes to keep this test about loop control.
			env.deps.loadDocument = func(_ context.Context, db *sql.DB, noteID int64) (searchindex.Document, error) {
				return searchindex.Document{NoteID: noteID, Title: "mock"}, nil
			}
			env.deps.replaceIndex = func(_ context.Context, db *sql.DB, embedder llm.Embedder, doc searchindex.Document) (int, error) {
				return 1, nil
			}
			code := runBackfill(context.Background(), []string{"-batch", fmt.Sprint(tc.batch), "-sleep", "1ms"}, env.deps)
			if code != 0 {
				t.Fatalf("exit code = %d, want 0 (log: %v)", code, env.log.messages)
			}
			if len(env.sleeps) != tc.wantSleeps {
				t.Fatalf("sleeps = %d, want %d", len(env.sleeps), tc.wantSleeps)
			}
		})
	}
}

func TestCovbfPerNoteErrorsAreNonFatal(t *testing.T) {
	t.Run("load document error skips the note", func(t *testing.T) {
		env := covbfNewEnv(t)
		badID := covbfInsertNote(t, env.db, "Bad", "body")
		goodID := covbfInsertNote(t, env.db, "Good", "body")

		realLoad := searchindex.LoadDocumentContext
		env.deps.loadDocument = func(ctx context.Context, db *sql.DB, noteID int64) (searchindex.Document, error) {
			if noteID == badID {
				return searchindex.Document{}, errors.New("covbf load boom")
			}
			return realLoad(ctx, db, noteID)
		}

		if code := runBackfill(context.Background(), nil, env.deps); code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
		if !env.log.contains(fmt.Sprintf("ERROR load note %d: covbf load boom", badID)) {
			t.Fatalf("expected load error log, got %v", env.log.messages)
		}
		// The good note was still indexed; the bad one never reached the
		// index writer.
		if env.indexed[goodID] == 0 {
			t.Fatalf("good note was not indexed after the bad note failed (indexed: %v)", env.indexed)
		}
		if _, ok := env.indexed[badID]; ok {
			t.Fatalf("bad note %d was indexed despite the load error", badID)
		}
		if !strings.Contains(env.stdout.String(), "Backfill complete.") {
			t.Fatalf("missing completion line:\n%s", env.stdout.String())
		}
	})

	t.Run("reindex error skips the note", func(t *testing.T) {
		env := covbfNewEnv(t)
		badID := covbfInsertNote(t, env.db, "Bad", "body")
		covbfInsertNote(t, env.db, "Good", "body")

		realReplace := searchindex.ReplaceNoteIndexContext
		env.deps.replaceIndex = func(ctx context.Context, db *sql.DB, embedder llm.Embedder, doc searchindex.Document) (int, error) {
			if doc.NoteID == badID {
				return 0, errors.New("covbf reindex boom")
			}
			return realReplace(ctx, db, embedder, doc)
		}

		if code := runBackfill(context.Background(), nil, env.deps); code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
		if !env.log.contains(fmt.Sprintf("ERROR reindex note %d: covbf reindex boom", badID)) {
			t.Fatalf("expected reindex error log, got %v", env.log.messages)
		}
		if !strings.Contains(env.stdout.String(), "Backfill complete.") {
			t.Fatalf("missing completion line:\n%s", env.stdout.String())
		}
	})

	t.Run("embedder failure surfaces as reindex error", func(t *testing.T) {
		env := covbfNewEnv(t)
		covbfInsertNote(t, env.db, "Note", "body")
		env.deps.newEmbedder = func() llm.Embedder {
			return &covbfFakeEmbedder{dim: 2560, err: errors.New("covbf embed boom")}
		}
		if code := runBackfill(context.Background(), nil, env.deps); code != 0 {
			t.Fatalf("exit code = %d, want 0 (per-note errors are non-fatal)", code)
		}
		if !env.log.contains("ERROR reindex note") || !env.log.contains("covbf embed boom") {
			t.Fatalf("expected embed failure log, got %v", env.log.messages)
		}
	})
}

// TestCovbfBeginUseRelease verifies the backend-use lease is acquired and
// released around the run.
func TestCovbfBeginUseRelease(t *testing.T) {
	env := covbfNewEnv(t)
	covbfInsertNote(t, env.db, "Note", "body")

	acquired := false
	released := false
	env.deps.beginUse = func(client any) func() {
		acquired = true
		return func() { released = true }
	}
	if code := runBackfill(context.Background(), nil, env.deps); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if !acquired || !released {
		t.Fatalf("beginUse acquired=%v released=%v, want both true", acquired, released)
	}
}

func TestCovbfCanceledContextStopsBeforeIndexing(t *testing.T) {
	// Why: a run canceled before it starts must index nothing and exit 1 —
	// SIGINT must not leave a half-processed backlog looking complete.
	env := covbfNewEnv(t)
	covbfInsertNote(t, env.db, "N1", "body")
	covbfInsertNote(t, env.db, "N2", "body")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if code := runBackfill(ctx, nil, env.deps); code != 1 {
		t.Fatalf("exit code = %d, want 1 for a canceled run", code)
	}
	if len(env.indexed) != 0 {
		t.Fatalf("indexed %v despite the canceled context", env.indexed)
	}
	if !env.log.contains("canceled") {
		t.Fatalf("expected a cancellation log, got %v", env.log.messages)
	}
}

func TestCovbfCancelMidRunStopsBetweenNotes(t *testing.T) {
	// Why: canceling from inside the first replaceIndex call must stop the
	// loop before the second note — the ctx reaches the per-note boundary
	// and the in-flight index call (via the context-aware searchindex
	// variant), so exactly one note is indexed.
	env := covbfNewEnv(t)
	firstID := covbfInsertNote(t, env.db, "N1", "body")
	covbfInsertNote(t, env.db, "N2", "body")

	ctx, cancel := context.WithCancel(context.Background())
	orig := env.deps.replaceIndex
	env.deps.replaceIndex = func(ctx context.Context, db *sql.DB, embedder llm.Embedder, doc searchindex.Document) (int, error) {
		n, err := orig(ctx, db, embedder, doc)
		cancel()
		return n, err
	}
	if code := runBackfill(ctx, nil, env.deps); code != 1 {
		t.Fatalf("exit code = %d, want 1 for a canceled run", code)
	}
	if len(env.indexed) != 1 || env.indexed[firstID] == 0 {
		t.Fatalf("indexed = %v, want exactly the first note %d", env.indexed, firstID)
	}
}
