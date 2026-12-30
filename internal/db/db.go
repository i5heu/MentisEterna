package db

/*
#cgo linux LDFLAGS: -ldl
#include <dlfcn.h>

static const char* mentis_load_global_libm(void) {
#if defined(__linux__)
	dlerror();
	if (dlopen("libm.so.6", RTLD_NOW | RTLD_GLOBAL) != NULL) {
		return NULL;
	}
	dlerror();
	if (dlopen("libm.so", RTLD_NOW | RTLD_GLOBAL) != NULL) {
		return NULL;
	}
	return dlerror();
#else
	return NULL;
#endif
}
*/
import "C"

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"

	"github.com/i5heu/MentisEterna/internal/config"
	gosqlite3 "github.com/mattn/go-sqlite3"
)

var vecDriverOnce sync.Once

func ensureVecDriver() {
	vecDriverOnce.Do(func() {
		extPath := config.Get().Database.VecExtPath
		if extPath == "" {
			extPath = config.Get().Database.LegacyVSSExtPath
		}
		if extPath == "" {
			extPath = findExtPath()
		}
		vecLib := filepath.Join(extPath, "vec0")

		sql.Register("sqlite3-vec", &gosqlite3.SQLiteDriver{
			ConnectHook: func(conn *gosqlite3.SQLiteConn) error {
				if err := ensureVecRuntimeDeps(); err != nil {
					return err
				}
				if err := conn.LoadExtension(vecLib, "sqlite3_vec_init"); err != nil {
					return fmt.Errorf("load vec0: %w", err)
				}
				return nil
			},
		})
	})
}

var vecRuntimeDepsOnce sync.Once
var vecRuntimeDepsErr error

func ensureVecRuntimeDeps() error {
	vecRuntimeDepsOnce.Do(func() {
		if msg := C.mentis_load_global_libm(); msg != nil {
			vecRuntimeDepsErr = fmt.Errorf("load libm for vec0: %s", C.GoString(msg))
		}
	})
	return vecRuntimeDepsErr
}

// findExtPath locates the directory containing vec0.
// It checks [database] vec_ext_path / legacy vss_ext_path (via config), then
// searches from CWD up to the module root.
func findExtPath() string {
	dir, err := os.Getwd()
	if err != nil {
		return "lib"
	}
	for {
		candidateDir := filepath.Join(dir, "lib")
		if hasVecExtension(candidateDir) {
			return candidateDir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "lib"
}

func hasVecExtension(dir string) bool {
	for _, name := range []string{"vec0.so", "vec0.dylib", "vec0.dll", "vec0"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return true
		}
	}
	return false
}

var ErrNotFound = errors.New("not found")

type DB struct {
	*sql.DB
	vssAvailable bool
}

func (d *DB) VSSAvailable() bool { return d.vssAvailable }

func Open(path string) (*DB, error) {
	// Create the database file with owner-only permissions BEFORE SQLite
	// opens it: the file holds all notes, session tokens, and per-file media
	// keys, and must not be readable by other local accounts (§3.6). SQLite
	// sidecar files (-wal/-shm) inherit the main file's mode. The explicit
	// Chmod additionally tightens files that already existed with a looser
	// mode; a chmod failure is logged loudly but does not abort the boot
	// (filesystems without POSIX modes would otherwise become unusable).
	if f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600); err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	} else {
		_ = f.Close()
	}
	if err := os.Chmod(path, 0o600); err != nil {
		log.Printf("SECURITY: cannot restrict database file mode on %s: %v", path, err)
	}
	// secure_delete=on overwrites deleted content with zeros (§3.23); the
	// DSN parameter applies to every pooled connection.
	return openAndMigrate(path + "?_journal_mode=WAL&_foreign_keys=on&_busy_timeout=5000&_secure_delete=on")
}

// OpenInMemory opens a fresh SQLite database entirely in RAM.
// This is significantly faster than opening on-disk databases.
// The connection pool is pinned to 1 so all operations share the same in-memory database.
func OpenInMemory() (*DB, error) {
	d, err := openAndMigrate(":memory:?_foreign_keys=on&_secure_delete=on")
	if err != nil {
		return nil, fmt.Errorf("open sqlite in-memory: %w", err)
	}
	d.SetMaxOpenConns(1)
	return d, nil
}

// openAndMigrate probes optional vector support independently from the real
// database. Only an extension probe failure selects the plain SQLite driver;
// connection and migration failures on the real database are returned to the
// caller instead of being retried as a degraded open.
func openAndMigrate(dsn string) (*DB, error) {
	ensureVecDriver()
	driverName := "sqlite3-vec"
	useVSS := true
	if err := probeVecDriver(); err != nil {
		log.Printf("sqlite-vec extension not available, falling back to standard SQLite: %v", err)
		driverName = "sqlite3"
		useVSS = false
	}

	d, err := openWithDriver(driverName, dsn, useVSS)
	if err != nil {
		return nil, err
	}
	if err := d.migrate(); err != nil {
		_ = d.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return d, nil
}

func probeVecDriver() error {
	sqlDB, err := sql.Open("sqlite3-vec", ":memory:")
	if err != nil {
		return fmt.Errorf("open sqlite-vec probe: %w", err)
	}
	defer func() { _ = sqlDB.Close() }()
	if err := sqlDB.Ping(); err != nil {
		return fmt.Errorf("ping sqlite-vec probe: %w", err)
	}
	return nil
}

func openWithDriver(driverName, dsn string, useVSS bool) (*DB, error) {
	sqlDB, err := sql.Open(driverName, dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	if err := sqlDB.Ping(); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}
	return &DB{DB: sqlDB, vssAvailable: useVSS}, nil
}

// migrateLegacy contains the original idempotent schema setup. New schema
// changes belong in the versioned migrations in migrate_versioned.go.
func (d *DB) migrateLegacy() error {
	if err := d.ensureAuthTables(); err != nil {
		return err
	}
	if err := d.ensureSecretsTable(); err != nil {
		return err
	}
	if err := d.ensureJobTables(); err != nil {
		return err
	}
	if err := d.migrateNotes(); err != nil {
		return err
	}
	if err := d.ensureMediaTables(); err != nil {
		return err
	}
	if err := d.ensureUploadSessions(); err != nil {
		return err
	}
	if err := d.ensureOCRTables(); err != nil {
		return err
	}
	if err := d.ensureSTTTables(); err != nil {
		return err
	}
	if err := d.ensureDeviceTables(); err != nil {
		return err
	}
	if err := d.migrateTags(); err != nil {
		return err
	}
	if err := d.ensureNotesFTS(); err != nil {
		return err
	}
	return d.ensureContentFTS()
}

func (d *DB) tableColumns(table string) (map[string]bool, error) {
	rows, err := d.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	cols := make(map[string]bool)
	for rows.Next() {
		var cid, notNull, pk int
		var name, typ string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols[name] = true
	}
	return cols, nil
}
