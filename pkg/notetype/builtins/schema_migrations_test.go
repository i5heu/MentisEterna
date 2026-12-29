package builtins_test

import (
	"context"
	"database/sql"
	"testing"

	internaldb "github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/pkg/notetype"
)

func TestMigratePluginSchemasBuiltins(t *testing.T) {
	d, err := internaldb.OpenInMemory()
	if err != nil {
		t.Fatalf("open in-memory db: %v", err)
	}
	defer func() { _ = d.Close() }()

	builtinIDs := map[string]bool{
		"example": true, "gridfinity": true, "home": true, "index": true,
		"llm_inferencer": true, "mastodon": true, "print": true, "recipe": true,
		"recipe_overview": true, "rss": true, "rss_prompt": true, "table": true,
		"task": true, "task_overview": true, "want": true,
	}
	plugins := make([]notetype.Plugin, 0, len(builtinIDs))
	for id, plugin := range notetype.Registry {
		if builtinIDs[id] {
			plugins = append(plugins, plugin)
		}
	}
	if len(plugins) != len(builtinIDs) {
		t.Fatalf("built-in plugins loaded = %d, want %d", len(plugins), len(builtinIDs))
	}

	if err := notetype.MigratePluginSchemas(context.Background(), d.DB, plugins); err != nil {
		t.Fatalf("migrate built-in schemas: %v", err)
	}
	if err := notetype.MigratePluginSchemas(context.Background(), d.DB, plugins); err != nil {
		t.Fatalf("repeat built-in schema migration: %v", err)
	}
	for id := range builtinIDs {
		assertBuiltinLedgerCount(t, d.DB, id, 1)
	}
}

func assertBuiltinLedgerCount(t *testing.T, db *sql.DB, pluginID string, want int) {
	t.Helper()
	var got int
	if err := db.QueryRow(`SELECT COUNT(*) FROM plugin_schema_migrations WHERE plugin_id = ?`, pluginID).Scan(&got); err != nil {
		t.Fatalf("count ledger for %s: %v", pluginID, err)
	}
	if got != want {
		t.Fatalf("ledger rows for %s = %d, want %d", pluginID, got, want)
	}
}
