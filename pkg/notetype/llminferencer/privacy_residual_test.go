package llminferencer

import (
	"database/sql"
	"testing"

	_ "github.com/mattn/go-sqlite3"

	"github.com/i5heu/MentisEterna/internal/config"
	"github.com/i5heu/MentisEterna/internal/llm"
)

// Regression tests for the ResolveChatForNotes hardening: the guard now
// checks the RESOLVED client's endpoint (not only the routing label), fails
// closed on every error, and refuses when no local endpoint exists.

// remoteConfig points the config.toml LLM base URL at a remote (hosted)
// provider for the test's duration.
func remoteConfig(t *testing.T) {
	t.Helper()
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().LLM.BaseURL = "https://api.example.com/v1"
}

// A remote config.toml client with a high_private note in the prompt must be
// REFUSED (error, no client): the config fallback is not a safe downgrade
// target when it is itself remote.
func TestResolveChatForNotesRefusesRemoteConfigWithPrivateNote(t *testing.T) {
	remoteConfig(t)
	db := testDB(t)
	private := createNote(t, db, "Private", "standard", 0)
	if _, err := db.Exec(`UPDATE notes SET high_private = 1 WHERE id = ?`, private); err != nil {
		t.Fatalf("flag note: %v", err)
	}

	client, _, err := ResolveChatForNotes(db, "chat", private)
	if err == nil {
		t.Fatal("remote config endpoint + high_private note must be refused")
	}
	if client != nil {
		t.Fatalf("refused resolution must return no client, got %+v", client)
	}
}

// The same remote config client serves PUBLIC notes unchanged (the guard
// concerns high_private content only).
func TestResolveChatForNotesRemoteConfigPublicNotePasses(t *testing.T) {
	remoteConfig(t)
	db := testDB(t)
	public := createNote(t, db, "Public", "standard", 0)

	client, res, err := ResolveChatForNotes(db, "chat", public)
	if err != nil {
		t.Fatalf("ResolveChatForNotes: %v", err)
	}
	if client == nil || res.Source != SourceConfig {
		t.Fatalf("public note must keep the config resolution: %+v", res)
	}
	if !llm.ClientEndpointIsRemote(client) {
		t.Fatal("test setup: config client must be remote")
	}
}

// A resolver error (here: no notes table at all) fails closed: error and NO
// client, so callers cannot fall back into an unchecked remote call.
func TestResolveChatForNotesFailsClosedOnResolverError(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	bare, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open bare db: %v", err)
	}
	t.Cleanup(func() { _ = bare.Close() })

	client, _, err := ResolveChatForNotes(bare, "chat", 1)
	if err == nil {
		t.Fatal("resolver error must be returned")
	}
	if client != nil {
		t.Fatalf("fail-closed resolution must return no client, got %+v", client)
	}
}

// A privacy-check DB error (here: the notes table lacks the high_private
// column, so AnyNoteHighPrivate fails while ResolveChat succeeds) fails
// closed as well: error and no client.
func TestResolveChatForNotesFailsClosedOnPrivacyCheckError(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	broken, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = broken.Close() })
	// ResolveChat's queries work against this table; the high_private scan
	// does not.
	if _, err := broken.Exec(`CREATE TABLE notes (id INTEGER PRIMARY KEY, title TEXT, type TEXT, parent_id INTEGER)`); err != nil {
		t.Fatalf("create notes: %v", err)
	}

	client, _, err := ResolveChatForNotes(broken, "chat", 1)
	if err == nil {
		t.Fatal("privacy-check error must be returned")
	}
	if client != nil {
		t.Fatalf("fail-closed resolution must return no client, got %+v", client)
	}
}

// A note-sourced binding is downgraded on the routing label alone — even
// when its endpoint is loopback — because note config is untrusted input
// (fail closed). This pins the label rule alongside the new endpoint rule.
func TestResolveChatForNotesDowngradesNoteBindingOnLabel(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	// The loopback placeholder base URL must pass the config-save SSRF
	// validation (no dial happens in this test).
	oldAllow := llm.AllowPrivateHosts
	llm.AllowPrivateHosts = true
	t.Cleanup(func() { llm.AllowPrivateHosts = oldAllow })
	db := testDB(t)
	inferencer := createNote(t, db, "Inferencer", PluginID, 0)
	saveCfg(t, db, inferencer, `{
		"provider": "compatible",
		"base_url": "http://127.0.0.1:9",
		"api_key": "sk-test",
		"default_tier": "middle",
		"tiers": {"middle": {"model": "prov/mid"}},
		"usages": {"chat": {"tier": "middle"}}
	}`)
	private := createNote(t, db, "Private", "standard", 0)
	if _, err := db.Exec(`UPDATE notes SET high_private = 1 WHERE id = ?`, private); err != nil {
		t.Fatalf("flag note: %v", err)
	}

	client, res, err := ResolveChatForNotes(db, "chat", private)
	if err != nil {
		t.Fatalf("ResolveChatForNotes: %v", err)
	}
	if res.Source != SourceConfig {
		t.Fatalf("note-sourced binding must downgrade on the label: %+v", res)
	}
	if client.BaseURL != llm.FeatureBaseURL("chat") || client.Model != llm.FeatureModel("chat") {
		t.Fatalf("downgraded client must be the config feature client: %q %q", client.BaseURL, client.Model)
	}
}

// A note-sourced REMOTE binding with a remote config fallback and a private
// note is refused: neither endpoint is local, so no safe downgrade exists.
func TestResolveChatForNotesRefusesWhenNoLocalEndpointExists(t *testing.T) {
	remoteConfig(t)
	db := testDB(t)
	inferencer := createNote(t, db, "Inferencer", PluginID, 0)
	saveCfg(t, db, inferencer, validPayload) // openrouter default base URL (remote)
	private := createNote(t, db, "Private", "standard", 0)
	if _, err := db.Exec(`UPDATE notes SET high_private = 1 WHERE id = ?`, private); err != nil {
		t.Fatalf("flag note: %v", err)
	}

	client, _, err := ResolveChatForNotes(db, "chat", private)
	if err == nil {
		t.Fatal("remote binding + remote config + private note must be refused")
	}
	if client != nil {
		t.Fatalf("refused resolution must return no client, got %+v", client)
	}
}
