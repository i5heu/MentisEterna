package notetype_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/i5heu/MentisEterna/pkg/notetype"
	_ "github.com/mattn/go-sqlite3"
)

type schemaMigrationFake struct {
	id       string
	table    string
	calls    atomic.Int32
	initFunc func(notetype.SchemaDB) error
}

func (p *schemaMigrationFake) ID() string { return p.id }

func (p *schemaMigrationFake) InitSchema(db notetype.SchemaDB) error {
	p.calls.Add(1)
	if p.initFunc != nil {
		return p.initFunc(db)
	}
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS ` + p.table + ` (id INTEGER PRIMARY KEY)`)
	return err
}

func (p *schemaMigrationFake) Manifest() notetype.Manifest {
	return notetype.Manifest{ID: p.id, Label: p.id}
}

func (p *schemaMigrationFake) CronJobs() []notetype.CronJob { return nil }

type versionedSchemaMigrationFake struct {
	*schemaMigrationFake
	version int
}

func (p *versionedSchemaMigrationFake) SchemaVersion() int { return p.version }

func openSchemaMigrationDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:?_foreign_keys=on")
	if err != nil {
		t.Fatalf("open schema migration db: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestMigratePluginSchemasAppliesOnceAndVersionBump(t *testing.T) {
	db := openSchemaMigrationDB(t)
	fake := &versionedSchemaMigrationFake{
		schemaMigrationFake: &schemaMigrationFake{id: "alpha", table: "ct_alpha_schema"},
		version:             1,
	}
	plugins := []notetype.Plugin{fake}

	if err := notetype.MigratePluginSchemas(context.Background(), db, plugins); err != nil {
		t.Fatalf("first migration: %v", err)
	}
	if err := notetype.MigratePluginSchemas(context.Background(), db, plugins); err != nil {
		t.Fatalf("repeat migration: %v", err)
	}
	if got := fake.calls.Load(); got != 1 {
		t.Fatalf("InitSchema calls after repeat = %d, want 1", got)
	}

	fake.version = 2
	if err := notetype.MigratePluginSchemas(context.Background(), db, plugins); err != nil {
		t.Fatalf("version bump migration: %v", err)
	}
	if got := fake.calls.Load(); got != 2 {
		t.Fatalf("InitSchema calls after version bump = %d, want 2", got)
	}
	var versions int
	if err := db.QueryRow(`SELECT COUNT(*) FROM plugin_schema_migrations WHERE plugin_id = 'alpha'`).Scan(&versions); err != nil {
		t.Fatalf("count plugin ledger rows: %v", err)
	}
	if versions != 2 {
		t.Fatalf("plugin ledger rows = %d, want 2", versions)
	}
}

func TestMigratePluginSchemasRollsBackAndRetries(t *testing.T) {
	db := openSchemaMigrationDB(t)
	wantErr := errors.New("stop schema migration")
	fake := &schemaMigrationFake{id: "rollback", table: "ct_rollback_schema"}
	fake.initFunc = func(db notetype.SchemaDB) error {
		if _, err := db.Exec(`CREATE TABLE ct_rollback_schema (id INTEGER PRIMARY KEY)`); err != nil {
			return err
		}
		return wantErr
	}

	err := notetype.MigratePluginSchemas(context.Background(), db, []notetype.Plugin{fake})
	if !errors.Is(err, wantErr) {
		t.Fatalf("migration error = %v, want wrapped %v", err, wantErr)
	}
	assertSchemaMigrationTableCount(t, db, "ct_rollback_schema", 0)
	assertPluginLedgerCount(t, db, "rollback", 0)

	fake.initFunc = nil
	if err := notetype.MigratePluginSchemas(context.Background(), db, []notetype.Plugin{fake}); err != nil {
		t.Fatalf("retry migration: %v", err)
	}
	assertSchemaMigrationTableCount(t, db, "ct_rollback_schema", 1)
	assertPluginLedgerCount(t, db, "rollback", 1)
}

func TestMigratePluginSchemasRejectsInvalidAndRegressedVersions(t *testing.T) {
	db := openSchemaMigrationDB(t)
	invalid := &versionedSchemaMigrationFake{
		schemaMigrationFake: &schemaMigrationFake{id: "invalid", table: "ct_invalid_schema"},
		version:             0,
	}
	if err := notetype.MigratePluginSchemas(context.Background(), db, []notetype.Plugin{invalid}); err == nil || !strings.Contains(err.Error(), "invalid schema version") {
		t.Fatalf("invalid version error = %v", err)
	}

	fake := &versionedSchemaMigrationFake{
		schemaMigrationFake: &schemaMigrationFake{id: "regressed", table: "ct_regressed_schema"},
		version:             2,
	}
	if err := notetype.MigratePluginSchemas(context.Background(), db, []notetype.Plugin{fake}); err != nil {
		t.Fatalf("apply version 2: %v", err)
	}
	fake.version = 1
	if err := notetype.MigratePluginSchemas(context.Background(), db, []notetype.Plugin{fake}); err == nil || !strings.Contains(err.Error(), "newer than plugin version") {
		t.Fatalf("regressed version error = %v", err)
	}
}

func TestMigratePluginSchemasConcurrentOpenersApplyOnce(t *testing.T) {
	path := t.TempDir() + "/concurrent.db"
	dsn := "file:" + path + "?_foreign_keys=on&_busy_timeout=5000"
	first, err := sql.Open("sqlite3", dsn)
	if err != nil {
		t.Fatalf("open first db: %v", err)
	}
	defer func() { _ = first.Close() }()
	second, err := sql.Open("sqlite3", dsn)
	if err != nil {
		t.Fatalf("open second db: %v", err)
	}
	defer func() { _ = second.Close() }()

	fake := &schemaMigrationFake{id: "concurrent", table: "ct_concurrent_schema"}
	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	for _, db := range []*sql.DB{first, second} {
		go func(db *sql.DB) {
			defer wg.Done()
			<-start
			errs <- notetype.MigratePluginSchemas(context.Background(), db, []notetype.Plugin{fake})
		}(db)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent migration: %v", err)
		}
	}
	if got := fake.calls.Load(); got != 1 {
		t.Fatalf("concurrent InitSchema calls = %d, want 1", got)
	}
	assertPluginLedgerCount(t, first, "concurrent", 1)
}

func TestSchemaMigrationFakeAcceptsNilForNoopInitialization(t *testing.T) {
	fake := &schemaMigrationFake{id: "noop", initFunc: func(db notetype.SchemaDB) error {
		if db != nil {
			t.Fatal("noop initializer received a non-nil database")
		}
		return nil
	}}
	if err := fake.InitSchema(nil); err != nil {
		t.Fatalf("nil InitSchema: %v", err)
	}
}

func assertSchemaMigrationTableCount(t *testing.T, db *sql.DB, table string, want int) {
	t.Helper()
	var got int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&got); err != nil {
		t.Fatalf("count table %s: %v", table, err)
	}
	if got != want {
		t.Fatalf("table %s count = %d, want %d", table, got, want)
	}
}

func assertPluginLedgerCount(t *testing.T, db *sql.DB, pluginID string, want int) {
	t.Helper()
	var got int
	if err := db.QueryRow(`SELECT COUNT(*) FROM plugin_schema_migrations WHERE plugin_id = ?`, pluginID).Scan(&got); err != nil {
		t.Fatalf("count ledger for %s: %v", pluginID, err)
	}
	if got != want {
		t.Fatalf("ledger rows for %s = %d, want %d", pluginID, got, want)
	}
}
