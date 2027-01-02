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
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/i5heu/MentisEterna/internal/config"
	gosqlite3 "github.com/mattn/go-sqlite3"
)

// pinnedVec0SHA256 is the sha256 of the committed lib/vec0.so. CI verifies
// the same digest (.github/workflows/ci.yml, "Verify vec0.so checksum"); this
// constant makes the server verify it at load time too (audit finding B.5
// residual: the extension was loaded with no runtime verification, so a
// swapped or tampered binary would execute unchecked).
const pinnedVec0SHA256 = "5923730861b86c707cca5602b5f91092f9e52a46706dbc6e269fd4bb9c4498e8"

// vecExtAllowUnpinned opts out of the pinned-checksum verification for
// operators who build their own vec0 (self-hosters on other platforms).
// Set MENTIS_DB_VEC_EXT_ALLOW_UNPINNED=1 in the environment or
// [database] vec_ext_allow_unpinned = true in config.toml (read in
// ensureVecDriver). Default false: an unverified extension is refused.
var vecExtAllowUnpinned = os.Getenv("MENTIS_DB_VEC_EXT_ALLOW_UNPINNED") == "1"

var vecDriverOnce sync.Once

// vecExtVerifyErr is set when the resolved vec0 extension fails the pinned
// checksum verification. The ConnectHook then refuses every load so the
// driver probe fails and openAndMigrate falls back to plain SQLite (no-VSS)
// with a loud log, instead of loading an unverified binary.
var vecExtVerifyErr error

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

		// The opt-out comes from the environment (package init) or the
		// [database] vec_ext_allow_unpinned TOML key.
		allowUnpinned := vecExtAllowUnpinned || config.Get().Database.VecExtAllowUnpinned
		if err := verifyVecExtensionPinned(extPath, allowUnpinned); err != nil {
			vecExtVerifyErr = err
			log.Printf("SECURITY: %v — falling back to no-VSS", err)
		}

		sql.Register("sqlite3-vec", &gosqlite3.SQLiteDriver{
			ConnectHook: func(conn *gosqlite3.SQLiteConn) error {
				if vecExtVerifyErr != nil {
					return vecExtVerifyErr
				}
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

// findExtPath locates the directory containing vec0 when no path is
// configured. Discovery is deliberately restricted to two fixed locations
// (audit finding: the previous walk from the CWD up to the filesystem root
// let ANY ancestor directory — /lib, /home/user/lib, a project parent —
// choose which native binary the server loaded):
//   - the current working directory's lib/ subdirectory;
//   - the executable's directory lib/ subdirectory.
//
// The configured [database] vec_ext_path / vss_ext_path is checked by the
// caller before this function runs. When neither location holds an
// extension, the relative "lib" fallback is returned and the load simply
// fails, preserving the graceful no-VSS behavior.
//
// Test binaries (go test) are the one exception: they run with the package
// directory as CWD and a temporary executable dir, so the two production
// locations never hold the committed extension and every VSS test would
// silently skip. A *.test executable may additionally discover the module
// root's lib/ (located via go.mod, never higher). Production binaries never
// end in ".test", and every load is independently gated by the pinned
// sha256 check (verifyVecExtensionPinned), so even a test binary cannot be
// made to load an attacker-chosen blob from a writable ancestor.
func findExtPath() string {
	cwd, cwdErr := os.Getwd()
	exeDir := ""
	exeName := ""
	if exe, err := os.Executable(); err == nil {
		exeDir = filepath.Dir(exe)
		exeName = filepath.Base(exe)
	}
	var extra []string
	if strings.HasSuffix(exeName, ".test") {
		if root := findModuleRoot(cwd); root != "" {
			extra = append(extra, filepath.Join(root, "lib"))
		}
	}
	return findExtPathFrom(cwd, cwdErr == nil, exeDir, extra...)
}

// findModuleRoot walks up from dir to the nearest ancestor containing
// go.mod, returning "" when none exists. It is used only for test-binary
// extension discovery (see findExtPath).
func findModuleRoot(dir string) string {
	for dir != "" {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
	return ""
}

// findExtPathFrom is findExtPath with the environment lookups factored out
// so tests can exercise the discovery policy directly: cwdOK reports whether
// cwd is usable (os.Getwd succeeded) and exeDir is the executable's directory
// ("" when unknown). No ancestor of either location is ever searched;
// extraDirs are additional explicit candidates (the test-binary module-root
// lib, see findExtPath).
func findExtPathFrom(cwd string, cwdOK bool, exeDir string, extraDirs ...string) string {
	var dirs []string
	if cwdOK {
		dirs = append(dirs, filepath.Join(cwd, "lib"))
	}
	if exeDir != "" {
		dirs = append(dirs, filepath.Join(exeDir, "lib"))
	}
	dirs = append(dirs, extraDirs...)
	for _, dir := range dirs {
		if hasVecExtension(dir) {
			return dir
		}
	}
	return "lib"
}

// vecExtensionNames are the file names probed for the vec0 extension, in
// resolution order (mirrors what SQLite's load_extension tries).
var vecExtensionNames = []string{"vec0.so", "vec0.dylib", "vec0.dll", "vec0"}

// findVecExtensionFile returns the path of the vec0 extension file inside
// dir, or "" when dir holds none.
func findVecExtensionFile(dir string) string {
	for _, name := range vecExtensionNames {
		p := filepath.Join(dir, name)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

func hasVecExtension(dir string) bool {
	return findVecExtensionFile(dir) != ""
}

// verifyVecExtensionPinned checks the resolved vec0 extension file in dir
// against pinnedVec0SHA256 before it is loaded (audit finding B.5 residual).
// A directory without an extension file returns nil — the load itself will
// fail and the caller keeps the graceful no-VSS fallback. A digest mismatch
// refuses the load unless allowUnpinned is set, in which case it logs a loud
// warning and allows it.
func verifyVecExtensionPinned(dir string, allowUnpinned bool) error {
	path := findVecExtensionFile(dir)
	if path == "" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("vec0 checksum: open %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("vec0 checksum: read %s: %w", path, err)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got == pinnedVec0SHA256 {
		return nil
	}
	if allowUnpinned {
		log.Printf("SECURITY WARNING: vec0 extension %s sha256 %s does not match the pinned digest %s; loading anyway because vec_ext_allow_unpinned is set", path, got, pinnedVec0SHA256)
		return nil
	}
	return fmt.Errorf("vec0 checksum: %s sha256 %s does not match the pinned digest %s; refusing to load an unverified extension (set MENTIS_DB_VEC_EXT_ALLOW_UNPINNED=1 or [database] vec_ext_allow_unpinned = true to override at your own risk)", path, got, pinnedVec0SHA256)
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
	//
	// txlock=immediate makes every sql.Tx begin with BEGIN IMMEDIATE: the
	// write lock is acquired up front (waiting out _busy_timeout) instead of
	// at the first write statement. A deferred transaction that reads and
	// then writes (e.g. SaveConfig's stored-key SELECT before its
	// DELETE/INSERT) upgrades its read snapshot mid-flight; in WAL mode that
	// upgrade fails with SQLITE_BUSY_SNAPSHOT — "database is locked" — when
	// another connection committed in between, and busy_timeout cannot retry
	// snapshot conflicts. Immediate locking turns that into an ordinary
	// lock wait. Transactions here are short and DB-only (no network I/O
	// inside a tx), so the earlier lock acquisition does not serialize
	// anything that was not already serialized at first write.
	return openAndMigrate(path + "?_journal_mode=WAL&_foreign_keys=on&_busy_timeout=5000&_secure_delete=on&_txlock=immediate")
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
