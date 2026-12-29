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
	"strings"
	"syscall"

	"github.com/i5heu/MentisEterna/internal/config"
	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/internal/llm"
	"github.com/i5heu/MentisEterna/internal/server"
	"github.com/i5heu/MentisEterna/pkg/notetype"

	// Register note type plugins via their init() functions.
	_ "github.com/i5heu/MentisEterna/pkg/notetype/builtins"
)

func main() {
	os.Exit(runServer(os.Args[1:], defaultServerDeps()))
}

// serverDeps collects every side effect of the server bootstrap so tests
// can replace them with fakes. Build one with defaultServerDeps and override
// individual fields.
type serverDeps struct {
	stat          func(name string) (os.FileInfo, error)
	loadConfig    func(path string) error
	getConfig     func() *config.Config
	openDB        func(path string) (*db.DB, error)
	startServer   func(ctx context.Context, d *db.DB, addr string) error
	notifyContext func(parent context.Context, signals ...os.Signal) (context.Context, context.CancelFunc)
	logf          func(format string, args ...any)
	stderr        io.Writer
}

// defaultServerDeps returns the production wiring.
func defaultServerDeps() serverDeps {
	return serverDeps{
		stat:          os.Stat,
		loadConfig:    config.Load,
		getConfig:     config.Get,
		openDB:        db.Open,
		startServer:   realStartServer,
		notifyContext: signal.NotifyContext,
		logf:          log.Printf,
		stderr:        os.Stderr,
	}
}

// newServerLLMClients builds the six LLM clients the HTTP server needs.
// Constructing them only reads configuration — no network I/O happens until
// the first request.
func newServerLLMClients() (embedding llm.Embedder, title llm.Generator, autoTagger llm.AutoTagger, subtask llm.SubTaskGenerator, ocr llm.OCRer, stt llm.STTer) {
	return llm.NewEmbeddingClient(),
		llm.NewTitleClient(),
		llm.NewAutoTaggerClient(),
		llm.NewSubTaskClient(),
		llm.NewTieredOCRClient(),
		llm.NewTieredSTTClient()
}

// realStartServer wires the LLM clients into the HTTP server and starts it.
func realStartServer(ctx context.Context, d *db.DB, addr string) error {
	embedding, title, autoTagger, subtask, ocr, stt := newServerLLMClients()
	appConfig := config.Get().Clone()
	return server.NewWithDependencies(d, addr, server.Dependencies{
		Config: &appConfig, Plugins: notetype.SnapshotRegistry(),
		Embedder: embedding, Title: title, AutoTagger: autoTagger,
		Subtasks: subtask, OCR: ocr, STT: stt,
	}).Start(ctx)
}

// runServer bootstraps the server and returns the process exit code.
// Behavior is identical to the original main: same flags, messages and exit
// codes (0 clean shutdown, 1 fatal error, 2 flag parse error).
func runServer(args []string, deps serverDeps) int {
	fs := flag.NewFlagSet("server", flag.ContinueOnError)
	fs.SetOutput(deps.stderr)
	createDB := fs.Bool("create-db", false, "create the SQLite database if it does not exist")
	configPath := fs.String("config", "config.toml", "path to TOML config file; if absent, defaults are used")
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

	dbPath := deps.getConfig().Database.Path
	if err := requireExistingDBUnlessCreate(dbPath, *createDB); err != nil {
		deps.logf("%v", err)
		return 1
	}

	database, err := deps.openDB(dbPath)
	if err != nil {
		deps.logf("open db: %v", err)
		return 1
	}
	defer func() { _ = database.Close() }()

	ctx, stop := deps.notifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := deps.startServer(ctx, database, deps.getConfig().Server.Addr); err != nil {
		deps.logf("server: %v", err)
		return 1
	}
	deps.logf("server stopped, database closed")
	return 0
}

func requireExistingDBUnlessCreate(dbPath string, createDB bool) error {
	if createDB || isInMemoryDBPath(dbPath) {
		return nil
	}

	info, err := os.Stat(dbPath)
	if err == nil {
		if info.IsDir() {
			return fmt.Errorf("database path %q is a directory", dbPath)
		}
		return nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("database %q does not exist; start the server with --create-db to create it", dbPath)
	}
	return fmt.Errorf("stat db %q: %w", dbPath, err)
}

func isInMemoryDBPath(dbPath string) bool {
	trimmed := strings.TrimSpace(dbPath)
	if trimmed == ":memory:" {
		return true
	}
	return strings.HasPrefix(trimmed, "file:") && strings.Contains(trimmed, "mode=memory")
}
