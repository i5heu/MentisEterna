package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"github.com/i5heu/MentisEterna/internal/config"
	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/internal/llm"
	"github.com/i5heu/MentisEterna/internal/searchindex"
)

// Usage: go run ./cmd/backfill/ [--db mentis.db] [--batch 5] [--sleep 500ms] [--include-private]
func main() {
	// SIGINT/SIGTERM cancel the run context: the in-flight embedding request
	// aborts (the production embedder honors ctx) and the loop stops between
	// notes instead of indexing on after the operator asked to stop.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(runBackfill(ctx, os.Args[1:], defaultBackfillDeps()))
}

// backfillDeps collects every side effect of the tool so tests can replace
// them with fakes. The zero value is not usable; build one with
// defaultBackfillDeps and override individual fields.
type backfillDeps struct {
	stat         func(name string) (os.FileInfo, error)
	loadConfig   func(path string) error
	openDB       func(path string) (*db.DB, error)
	vssAvailable func(d *db.DB) bool
	newEmbedder  func() llm.Embedder
	beginUse     func(client any) func()
	loadDocument func(ctx context.Context, db *sql.DB, noteID int64) (searchindex.Document, error)
	replaceIndex func(ctx context.Context, db *sql.DB, embedder llm.Embedder, doc searchindex.Document) (int, error)
	sleep        func(d time.Duration)
	logf         func(format string, args ...any)
	stdout       io.Writer
}

// defaultBackfillDeps returns the production wiring: real config, database,
// embedding client, search index and sleep.
func defaultBackfillDeps() backfillDeps {
	return backfillDeps{
		stat:         os.Stat,
		loadConfig:   config.Load,
		openDB:       db.Open,
		vssAvailable: func(d *db.DB) bool { return d.VSSAvailable() },
		newEmbedder:  func() llm.Embedder { return llm.NewEmbeddingClient() },
		beginUse:     llm.BeginBackendUse,
		loadDocument: searchindex.LoadDocumentContext,
		replaceIndex: searchindex.ReplaceNoteIndexContext,
		sleep:        time.Sleep,
		logf:         log.Printf,
		stdout:       os.Stdout,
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

// runBackfill executes the backfill tool and returns the process exit code.
// Behavior is identical to the original main: same flags, messages, query
// and exit codes (0 success, 1 fatal error, 2 flag parse error). A canceled
// ctx stops the loop between notes (exit code 1) and aborts any in-flight
// embedding through the context-aware index path.
func runBackfill(ctx context.Context, args []string, deps backfillDeps) int {
	fs := flag.NewFlagSet("backfill", flag.ContinueOnError)
	dbPath := fs.String("db", "mentis.db", "path to the SQLite database")
	configPath := fs.String("config", "config.toml", "path to TOML config file; if absent, defaults are used")
	batchSize := fs.Int("batch", 5, "how many notes to index before sleeping")
	sleepDur := fs.Duration("sleep", 500*time.Millisecond, "sleep duration between batches")
	includePrivate := fs.Bool("include-private", false,
		"DANGEROUS: embed high_private notes even when the embedding endpoint is remote — their content leaves the machine")
	if err := fs.Parse(args); err != nil {
		// Match the default CommandLine's ExitOnError semantics: usage
		// requests (-h/-help) exit 0, parse failures exit 2.
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	if fi, err := deps.stat(*configPath); err == nil && fi != nil {
		if err := deps.loadConfig(*configPath); err != nil {
			deps.logf("config: %v", err)
			return 1
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		deps.logf("config: stat %s: %v", *configPath, err)
		return 1
	} else {
		deps.logf("config: %s not found; using defaults (copy config.default.toml to customize)", *configPath)
	}

	database, err := deps.openDB(*dbPath)
	if err != nil {
		deps.logf("open db: %v", err)
		return 1
	}
	defer func() { _ = database.Close() }()

	if !deps.vssAvailable(database) {
		writef(deps.stdout, "sqlite-vec is not available, so vector indexing cannot run.\n")
		return 1
	}

	client := deps.newEmbedder()
	release := deps.beginUse(client)
	defer release()

	// Privacy guard (the same destination-based rule as the server's): when
	// the configured embedding endpoint is remote per llm.BaseURLIsRemote, a
	// high_private note's content must not be embedded — it would leave the
	// machine. Local/LAN endpoints embed everything, matching the server
	// guard's semantics; --include-private overrides the skip explicitly.
	skipPrivate := llm.ClientEndpointIsRemote(client) && !*includePrivate

	query := `
		SELECT n.id
		FROM notes n
		WHERE NOT EXISTS (
			SELECT 1 FROM note_search_chunks c WHERE c.note_id = n.id
		)`
	if skipPrivate {
		query += `
		  AND n.high_private = 0`
	}
	query += `
		ORDER BY n.id ASC`
	rows, err := database.Query(query)
	if err != nil {
		deps.logf("query notes: %v", err)
		return 1
	}
	defer func() { _ = rows.Close() }()

	var noteIDs []int64
	for rows.Next() {
		var noteID int64
		if err := rows.Scan(&noteID); err != nil {
			deps.logf("scan note id: %v", err)
			return 1
		}
		noteIDs = append(noteIDs, noteID)
	}
	if err := rows.Err(); err != nil {
		deps.logf("iterate note ids: %v", err)
		return 1
	}

	// Report how many unindexed notes the privacy guard excluded.
	skippedPrivate := 0
	if skipPrivate {
		if err := database.QueryRow(`
			SELECT COUNT(*) FROM notes n
			WHERE n.high_private = 1
			  AND NOT EXISTS (SELECT 1 FROM note_search_chunks c WHERE c.note_id = n.id)
		`).Scan(&skippedPrivate); err != nil {
			deps.logf("query skipped private notes: %v", err)
			return 1
		}
		if skippedPrivate > 0 {
			deps.logf("backfill: skipping %d high_private note(s): the embedding endpoint is remote (pass --include-private to embed them anyway)", skippedPrivate)
		}
	}

	if len(noteIDs) == 0 {
		if skippedPrivate > 0 {
			writef(deps.stdout, "All remaining unindexed notes are high_private and the embedding endpoint is remote. Nothing to do (pass --include-private to embed them anyway).\n")
		} else {
			writef(deps.stdout, "All notes already have search embeddings. Nothing to do.\n")
		}
		return 0
	}

	writef(deps.stdout, "Generating search embeddings for %d notes (batch size %d, sleep %s)...\n",
		len(noteIDs), *batchSize, *sleepDur)

	// When the endpoint is remote, ancestor titles of high_private notes must
	// not reach the embedder either (a public child's path segments carry its
	// private ancestors' titles) — the same filter the server's
	// syncEmbeddingTask applies via ancestorFilterForEmbedding.
	loadDoc := deps.loadDocument
	if skipPrivate {
		loadDoc = func(ctx context.Context, db *sql.DB, noteID int64) (searchindex.Document, error) {
			return searchindex.LoadDocumentContextFiltered(ctx, db, noteID, func(ancestorID int64) (bool, error) {
				var private int
				err := db.QueryRowContext(ctx, `SELECT high_private FROM notes WHERE id = ?`, ancestorID).Scan(&private)
				if errors.Is(err, sql.ErrNoRows) {
					return false, nil
				}
				if err != nil {
					return false, err
				}
				return private != 0, nil
			})
		}
	}

	for i, noteID := range noteIDs {
		if err := ctx.Err(); err != nil {
			deps.logf("canceled: %v", err)
			return 1
		}
		doc, err := loadDoc(ctx, database.DB, noteID)
		if err != nil {
			deps.logf("ERROR load note %d: %v", noteID, err)
			continue
		}
		chunkCount, err := deps.replaceIndex(ctx, database.DB, client, doc)
		if err != nil {
			deps.logf("ERROR reindex note %d: %v", noteID, err)
			continue
		}
		_, _ = database.Exec(`DELETE FROM vss_notes WHERE rowid = ?`, noteID)
		writef(deps.stdout, "[%d/%d] Indexed note %d: %q (%d search chunks)\n", i+1, len(noteIDs), noteID, doc.Title, chunkCount)

		if (i+1)%*batchSize == 0 && i+1 < len(noteIDs) {
			deps.sleep(*sleepDur)
		}
	}

	writef(deps.stdout, "Backfill complete.\n")
	return 0
}
