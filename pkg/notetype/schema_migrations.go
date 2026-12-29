package notetype

import (
	"context"
	"database/sql"
	"fmt"
	"sort"

	"github.com/i5heu/MentisEterna/internal/sqliteutil"
)

// DefaultSchemaVersion is used by plugins that do not declare a schema
// version. A plugin must increment its version whenever InitSchema changes;
// the ledger cannot detect an unversioned schema edit.
const DefaultSchemaVersion = 1

// SchemaVersioner declares the current schema revision of a plugin. The
// revision describes the complete, idempotent shape produced by InitSchema,
// rather than a sequence of separately executable migration functions.
type SchemaVersioner interface {
	SchemaVersion() int
}

type pluginSchema struct {
	plugin  Plugin
	id      string
	version int
}

// MigratePluginSchemas brings every plugin to its declared schema version.
// Each changed plugin is initialized and recorded in one IMMEDIATE transaction;
// a failure therefore rolls back both its DDL and its ledger row. Plugins that
// are already at the declared version are not initialized again.
func MigratePluginSchemas(ctx context.Context, db *sql.DB, plugins []Plugin) error {
	if db == nil {
		return fmt.Errorf("migrate plugin schemas: nil database")
	}

	ordered := make([]pluginSchema, 0, len(plugins))
	seen := make(map[string]struct{}, len(plugins))
	for _, plugin := range plugins {
		if plugin == nil {
			return fmt.Errorf("migrate plugin schemas: nil plugin")
		}
		id := plugin.ID()
		if id == "" {
			return fmt.Errorf("migrate plugin schemas: empty plugin ID")
		}
		if _, exists := seen[id]; exists {
			return fmt.Errorf("migrate plugin schemas: duplicate plugin ID %q", id)
		}
		seen[id] = struct{}{}
		version := DefaultSchemaVersion
		if versioned, ok := plugin.(SchemaVersioner); ok {
			version = versioned.SchemaVersion()
		}
		if version < 1 {
			return fmt.Errorf("migrate plugin schemas: plugin %q has invalid schema version %d", id, version)
		}
		ordered = append(ordered, pluginSchema{plugin: plugin, id: id, version: version})
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].id < ordered[j].id })

	if err := ensurePluginSchemaLedger(ctx, db); err != nil {
		return fmt.Errorf("migrate plugin schemas: %w", err)
	}
	for _, current := range ordered {
		if err := migratePluginSchema(ctx, db, current); err != nil {
			return fmt.Errorf("migrate plugin %q schema version %d: %w", current.id, current.version, err)
		}
	}
	return nil
}

func ensurePluginSchemaLedger(ctx context.Context, db *sql.DB) error {
	return withImmediateSchemaTransaction(ctx, db, func(tx SchemaDB) error {
		_, err := tx.Exec(`
			CREATE TABLE IF NOT EXISTS plugin_schema_migrations (
				plugin_id  TEXT NOT NULL,
				version    INTEGER NOT NULL,
				name       TEXT NOT NULL,
				applied_at DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
				PRIMARY KEY (plugin_id, version),
				UNIQUE (plugin_id, name)
			)
		`)
		return err
	})
}

func migratePluginSchema(ctx context.Context, db *sql.DB, current pluginSchema) error {
	applied, err := appliedPluginSchemaVersion(ctx, db, current.id)
	if err != nil {
		return err
	}
	if applied > current.version {
		return fmt.Errorf("database schema version %d is newer than plugin version %d", applied, current.version)
	}
	if applied == current.version {
		return nil
	}

	return withImmediateSchemaTransaction(ctx, db, func(tx SchemaDB) error {
		// Another opener may have applied this version after the unlocked
		// check. Re-check while holding the SQLite write lock.
		applied, err := appliedPluginSchemaVersion(ctx, tx, current.id)
		if err != nil {
			return err
		}
		if applied > current.version {
			return fmt.Errorf("database schema version %d is newer than plugin version %d", applied, current.version)
		}
		if applied == current.version {
			return nil
		}
		if err := current.plugin.InitSchema(tx); err != nil {
			return err
		}
		_, err = tx.Exec(
			`INSERT INTO plugin_schema_migrations(plugin_id, version, name) VALUES (?, ?, ?)`,
			current.id,
			current.version,
			fmt.Sprintf("schema_v%d", current.version),
		)
		return err
	})
}

func appliedPluginSchemaVersion(ctx context.Context, db SchemaDB, pluginID string) (int, error) {
	var version int
	if err := db.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(version), 0) FROM plugin_schema_migrations WHERE plugin_id = ?`,
		pluginID,
	).Scan(&version); err != nil {
		return 0, fmt.Errorf("check plugin schema ledger: %w", err)
	}
	return version, nil
}

// schemaConn adapts a transaction-scoped DBTX to the non-context database
// surface used by existing plugin InitSchema implementations.
type schemaConn struct {
	ctx  context.Context
	conn sqliteutil.DBTX
}

func (c *schemaConn) Exec(query string, args ...any) (sql.Result, error) {
	return c.conn.ExecContext(c.ctx, query, args...)
}

func (c *schemaConn) Query(query string, args ...any) (*sql.Rows, error) {
	return c.conn.QueryContext(c.ctx, query, args...)
}

func (c *schemaConn) QueryRow(query string, args ...any) *sql.Row {
	return c.conn.QueryRowContext(c.ctx, query, args...)
}

func (c *schemaConn) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return c.conn.QueryRowContext(ctx, query, args...)
}

func withImmediateSchemaTransaction(ctx context.Context, db *sql.DB, fn func(SchemaDB) error) error {
	return sqliteutil.WithImmediate(ctx, db, func(tx sqliteutil.DBTX) error {
		return fn(&schemaConn{ctx: ctx, conn: tx})
	})
}
