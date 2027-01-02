package llminferencer

// Tests for the nested jev block (docs/RSSReader.md §15.2): config
// round-trip with write-only key semantics, validation gates, ResolveJev /
// ResolveJevForNotes, the column migration, and the test/clear_jev_key
// actions.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/llm"
	"github.com/i5heu/MentisEterna/pkg/notetype"
)

const jevPayload = `{
	"provider": "openrouter",
	"api_key": "sk-chat-key",
	"default_tier": "middle",
	"tiers": {"middle": {"model": "prov/mid"}},
	"usages": {"rss_classify": {"jev": true}},
	"jev": {"base_url": "https://jev.example.com", "model": "jev-9.9.9", "api_key": "jev-key-1"}
}`

// TestJevConfigRoundTrip pins the plugintest shape contract for the jev
// block: SaveConfig → LoadConfig → ValidateConfig, with the write-only key
// semantics (never returned; empty on save keeps; clear_jev_key removes).
func TestJevConfigRoundTrip(t *testing.T) {
	db := testDB(t)
	noteID := createNote(t, db, "LLM", PluginID, 0)
	saveCfg(t, db, noteID, jevPayload)

	loaded := loadCfgJSON(t, db, noteID)
	jev, ok := loaded["jev"].(map[string]any)
	if !ok {
		t.Fatalf("loaded config has no jev block: %v", loaded)
	}
	if jev["base_url"] != "https://jev.example.com" || jev["model"] != "jev-9.9.9" {
		t.Errorf("jev block = %v", jev)
	}
	if jev["api_key"] != "" && jev["api_key"] != nil {
		t.Errorf("jev api_key must be write-only (empty on load), got %v", jev["api_key"])
	}
	if jev["api_key_set"] != true {
		t.Errorf("jev api_key_set = %v, want true", jev["api_key_set"])
	}
	usages := loaded["usages"].(map[string]any)
	binding := usages["rss_classify"].(map[string]any)
	if binding["jev"] != true {
		t.Errorf("rss_classify binding = %v, want {jev: true}", binding)
	}
	// The chat provider coexists: provider/tiers/key untouched.
	if loaded["provider"] != "openrouter" || loaded["api_key_set"] != true {
		t.Errorf("chat provider config disturbed: %v", loaded)
	}

	// The loaded shape must validate (plugintest's round-trip contract).
	p := notetype.Registry[PluginID].(notetype.ConfigValidator)
	raw, _ := json.Marshal(loaded)
	if err := p.ValidateConfig(raw); err != nil {
		t.Errorf("loaded config must validate: %v", err)
	}

	// Empty jev.api_key on save KEEPS the stored key.
	saveCfg(t, db, noteID, `{
		"provider": "openrouter",
		"usages": {"rss_classify": {"jev": true}},
		"jev": {"base_url": "https://jev.example.com", "model": "jev-9.9.9", "api_key": ""}
	}`)
	if got := loadCfgJSON(t, db, noteID)["jev"].(map[string]any)["api_key_set"]; got != true {
		t.Errorf("empty jev api_key on save must keep the stored key, api_key_set = %v", got)
	}

	// clear_jev_key removes it; base_url/model stay.
	plugin := notetype.Registry[PluginID].(notetype.ActionHandler)
	if _, err := plugin.HandleAction(context.Background(), db, 0, noteID, "clear_jev_key", nil); err != nil {
		t.Fatalf("clear_jev_key: %v", err)
	}
	jev = loadCfgJSON(t, db, noteID)["jev"].(map[string]any)
	if jev["api_key_set"] != false {
		t.Errorf("after clear_jev_key api_key_set = %v, want false", jev["api_key_set"])
	}
	if jev["base_url"] != "https://jev.example.com" {
		t.Errorf("clear_jev_key must keep base_url, got %v", jev["base_url"])
	}

	// A payload WITHOUT a jev object preserves the stored block (old
	// clients that don't know jev must not wipe it).
	saveCfg(t, db, noteID, jevPayload)
	saveCfg(t, db, noteID, `{"provider": "openrouter", "usages": {"rss_classify": {"jev": true}}}`)
	jev = loadCfgJSON(t, db, noteID)["jev"].(map[string]any)
	if jev["base_url"] != "https://jev.example.com" || jev["api_key_set"] != true {
		t.Errorf("payload without jev must preserve the stored block, got %v", jev)
	}
}

// TestJevConfigValidation pins the validation gates: jev bindings only on
// decision usages, only with a jev block, exactly-one-of modes, and the
// SSRF-checked endpoint.
func TestJevConfigValidation(t *testing.T) {
	p := notetype.Registry[PluginID].(notetype.ConfigValidator)
	cases := []struct {
		name    string
		payload string
		wantErr string
	}{
		{"non-decision usage", `{"provider":"openrouter","usages":{"chat":{"jev":true}},"jev":{"model":"jev-1.16.0"}}`, "decision usages"},
		{"no jev block", `{"provider":"openrouter","usages":{"rss_classify":{"jev":true}}}`, "requires a jev block"},
		{"empty jev block", `{"provider":"openrouter","usages":{"rss_classify":{"jev":true}},"jev":{}}`, "requires a jev block"},
		{"jev + local conflict", `{"provider":"openrouter","usages":{"rss_classify":{"jev":true,"local":true}},"jev":{"model":"m"}}`, "exactly one"},
		{"jev + tier conflict", `{"provider":"openrouter","usages":{"rss_classify":{"jev":true,"tier":"small"}},"jev":{"model":"m"}}`, "exactly one"},
		{"jev + model conflict", `{"provider":"openrouter","usages":{"rss_classify":{"jev":true,"model":"x"}},"jev":{"model":"m"}}`, "exactly one"},
		{"localhost endpoint", `{"provider":"openrouter","usages":{"rss_classify":{"jev":true}},"jev":{"base_url":"http://localhost:9000"}}`, "localhost"},
		{"non-http endpoint", `{"provider":"openrouter","usages":{"rss_classify":{"jev":true}},"jev":{"base_url":"ftp://x.example.com"}}`, "valid http(s) URL"},
		// Valid shapes:
		{"key-only block (defaults apply)", `{"provider":"openrouter","usages":{"rss_classify":{"jev":true}},"jev":{"api_key":"k"}}`, ""},
		{"full block", jevPayload, ""},
		{"no jev at all (unchanged behavior)", validPayload, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := p.ValidateConfig(json.RawMessage(tc.payload))
			if tc.wantErr == "" {
				if err != nil {
					t.Errorf("valid payload rejected: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("err = %v, want containing %q", err, tc.wantErr)
			}
		})
	}
}

// TestResolveJev pins the resolution rules: binding + block + key → client
// (defaults filled), inert bindings → nil (not an error), non-decision
// usages → error, and ResolveChat ignoring jev bindings.
func TestResolveJev(t *testing.T) {
	db := testDB(t)

	// No note at all → nil, no error.
	if c, _, err := ResolveJev(db, "rss_classify"); err != nil || c != nil {
		t.Errorf("no note: client=%v err=%v, want nil/nil", c, err)
	}

	// Non-decision usage → refused.
	if _, _, err := ResolveJev(db, "chat"); err == nil || !strings.Contains(err.Error(), "not a decision usage") {
		t.Errorf("chat: err = %v, want a non-decision refusal", err)
	}
	// Unknown usage → refused.
	if _, _, err := ResolveJev(db, "nope"); err == nil {
		t.Error("unknown usage must error")
	}

	noteID := createNote(t, db, "LLM", PluginID, 0)

	// Binding without a key → inert (nil, no error).
	saveCfg(t, db, noteID, `{
		"provider": "openrouter",
		"usages": {"rss_classify": {"jev": true}},
		"jev": {"base_url": "https://jev.example.com", "model": "jev-9.9.9"}
	}`)
	if c, _, err := ResolveJev(db, "rss_classify"); err != nil || c != nil {
		t.Errorf("no key: client=%v err=%v, want nil/nil (inert binding)", c, err)
	}

	// Binding + block + key → client with the configured endpoint/model.
	saveCfg(t, db, noteID, jevPayload)
	c, res, err := ResolveJev(db, "rss_classify")
	if err != nil || c == nil {
		t.Fatalf("ResolveJev: client=%v err=%v", c, err)
	}
	if res.Source != llm.ChatSourceJev || res.InferencerNoteID != noteID {
		t.Errorf("res = %+v", res)
	}
	if c.BaseURL != "https://jev.example.com" || c.Model != "jev-9.9.9" {
		t.Errorf("client endpoint = %q/%q", c.BaseURL, c.Model)
	}
	if res.BaseURL != "https://jev.example.com" || res.Model != "jev-9.9.9" {
		t.Errorf("res endpoint = %+v", res)
	}

	// Defaults fill an empty base_url/model.
	saveCfg(t, db, noteID, `{
		"provider": "openrouter",
		"usages": {"rss_classify": {"jev": true}},
		"jev": {"api_key": "k"}
	}`)
	c, res, err = ResolveJev(db, "rss_classify")
	if err != nil || c == nil {
		t.Fatalf("defaults: client=%v err=%v", c, err)
	}
	if c.BaseURL != DefaultJevBaseURL || c.Model != DefaultJevModel {
		t.Errorf("defaults = %q/%q, want %q/%q", c.BaseURL, c.Model, DefaultJevBaseURL, DefaultJevModel)
	}
	if res.BaseURL != DefaultJevBaseURL || res.Model != DefaultJevModel {
		t.Errorf("res defaults = %+v", res)
	}

	// ResolveChat IGNORES the jev binding: with only a {jev: true} binding
	// and no default tier, chat resolution falls to the config.toml system
	// (Source "config"), not to the note.
	chatClient, chatRes, err := ResolveChat(db, "rss_classify")
	if err != nil {
		t.Fatalf("ResolveChat: %v", err)
	}
	if chatRes.Source == SourceNote {
		t.Errorf("ResolveChat must ignore jev bindings, got source %q (client %v)", chatRes.Source, chatClient)
	}
}

// TestResolveJevForNotes pins the privacy guard: any high_private content
// note refuses the remote Jev client (nil + warning); public notes resolve.
func TestResolveJevForNotes(t *testing.T) {
	db := testDB(t)
	noteID := createNote(t, db, "LLM", PluginID, 0)
	saveCfg(t, db, noteID, jevPayload)

	readerID := createNote(t, db, "Reader", "rss", 0)
	if c, res, err := ResolveJevForNotes(db, "rss_classify", readerID); err != nil || c == nil {
		t.Fatalf("public reader: client=%v err=%v", c, err)
	} else if res.Warning != "" {
		t.Errorf("public reader warning = %q", res.Warning)
	}

	if _, err := db.Exec(`UPDATE notes SET high_private = 1 WHERE id = ?`, readerID); err != nil {
		t.Fatalf("mark private: %v", err)
	}
	c, res, err := ResolveJevForNotes(db, "rss_classify", readerID)
	if err != nil {
		t.Fatalf("private reader must not error (fail-safe fallback), got %v", err)
	}
	if c != nil {
		t.Error("private reader must refuse the remote Jev client")
	}
	if !strings.Contains(res.Warning, "highly private") {
		t.Errorf("warning = %q, want a high_private explanation", res.Warning)
	}
}

// TestJevColumnMigration pins the schema upgrade: a pre-v2 config table
// gains the jev columns idempotently while preserving existing rows.
func TestJevColumnMigration(t *testing.T) {
	db := testDB(t)
	if _, err := db.Exec(`DROP TABLE ct_llm_inferencer_config`); err != nil {
		t.Fatalf("drop: %v", err)
	}
	if _, err := db.Exec(`
		CREATE TABLE ct_llm_inferencer_config (
			note_id      INTEGER PRIMARY KEY,
			provider     TEXT    NOT NULL DEFAULT '',
			base_url     TEXT    NOT NULL DEFAULT '',
			api_key      TEXT    NOT NULL DEFAULT '',
			default_tier TEXT    NOT NULL DEFAULT '',
			usages_json  TEXT    NOT NULL DEFAULT '{}',
			FOREIGN KEY(note_id) REFERENCES notes(id) ON DELETE CASCADE
		)`); err != nil {
		t.Fatalf("create v1 table: %v", err)
	}
	noteID := createNote(t, db, "LLM", PluginID, 0)
	if _, err := db.Exec(`INSERT INTO ct_llm_inferencer_config (note_id, provider, api_key) VALUES (?, 'openrouter', 'sk-old')`, noteID); err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}

	p := notetype.Registry[PluginID].(notetype.Plugin)
	if err := p.InitSchema(db); err != nil {
		t.Fatalf("InitSchema upgrade: %v", err)
	}
	if err := p.InitSchema(db); err != nil {
		t.Fatalf("InitSchema idempotent: %v", err)
	}
	var provider, key, jevBase, jevModel, jevKey string
	if err := db.QueryRow(`SELECT provider, api_key, jev_base_url, jev_model, jev_api_key
		FROM ct_llm_inferencer_config WHERE note_id = ?`, noteID).
		Scan(&provider, &key, &jevBase, &jevModel, &jevKey); err != nil {
		t.Fatalf("select upgraded row: %v", err)
	}
	if provider != "openrouter" || key != "sk-old" {
		t.Errorf("legacy row disturbed: provider=%q key=%q", provider, key)
	}
	if jevBase != "" || jevModel != "" || jevKey != "" {
		t.Errorf("new columns must default empty, got %q/%q/%q", jevBase, jevModel, jevKey)
	}
}

// TestActionTestJev pins the test action's Jev arm against an httptest
// stub: one noul question, the versioned model echo, the probability, and
// the stats-ledger report with source "jev".
func TestActionTestJev(t *testing.T) {
	allowPrivateLLMHosts(t)
	var gotPath, gotAuth string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{
			"model": "jev-1.16.0",
			"answers": {"ping": {"type": "noul", "noul": 0.97}},
			"usage": {"input_tokens": 12, "output_tokens": 0}
		}`)
	}))
	defer srv.Close()

	db := testDB(t)
	noteID := createNote(t, db, "LLM", PluginID, 0)
	saveCfg(t, db, noteID, fmt.Sprintf(`{
		"provider": "openrouter",
		"usages": {"rss_classify": {"jev": true}},
		"jev": {"base_url": %q, "model": "jev-latest", "api_key": "jev-key"}
	}`, srv.URL))

	plugin := notetype.Registry[PluginID].(notetype.ActionHandler)
	out, err := plugin.HandleAction(context.Background(), db, 0, noteID, "test", json.RawMessage(`{"jev": true}`))
	if err != nil {
		t.Fatalf("test action: %v", err)
	}
	res := out.(map[string]any)
	if res["ok"] != true {
		t.Fatalf("test result = %v", res)
	}
	if gotPath != "/v1/systemone" {
		t.Errorf("path = %q, want /v1/systemone", gotPath)
	}
	if gotAuth != "Bearer jev-key" {
		t.Errorf("auth = %q", gotAuth)
	}
	if res["model"] != "jev-1.16.0" {
		t.Errorf("model = %v, want the versioned echo jev-1.16.0", res["model"])
	}
	if res["probability"] != 0.97 {
		t.Errorf("probability = %v, want 0.97", res["probability"])
	}
	questions := gotBody["questions"].(map[string]any)
	ping := questions["ping"].(map[string]any)
	if ping["type"] != "noul" {
		t.Errorf("ping question = %v", ping)
	}

	// The call landed in the stats ledger with source "jev".
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM ct_llm_inferencer_stats WHERE source = 'jev' AND usage = 'test'`).Scan(&n); err != nil {
		t.Fatalf("stats: %v", err)
	}
	if n != 1 {
		t.Errorf("stats rows with source jev = %d, want 1", n)
	}

	// Without a stored key the arm refuses with a clear message.
	if _, err := plugin.HandleAction(context.Background(), db, 0, noteID, "clear_jev_key", nil); err != nil {
		t.Fatalf("clear_jev_key: %v", err)
	}
	_, err = plugin.HandleAction(context.Background(), db, 0, noteID, "test", json.RawMessage(`{"jev": true}`))
	if err == nil || !strings.Contains(err.Error(), "no jev API key") {
		t.Errorf("test without key: err = %v, want a no-key refusal", err)
	}
}
