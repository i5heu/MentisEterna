package llminferencer

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/llm"
	"github.com/i5heu/MentisEterna/pkg/notetype"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
)

// --- helpers ---

const validPayload = `{
	"provider": "openrouter",
	"base_url": "",
	"api_key": "sk-test-123",
	"default_tier": "middle",
	"tiers": {
		"big":    {"model": "prov/big"},
		"middle": {"model": "prov/mid"},
		"small":  {"model": "prov/small"},
		"tiny":   {"model": "prov/tiny"}
	},
	"usages": {
		"rss_classify": {"tier": "small"}
	}
}`

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	d := plugintest.DB(t, notetype.Registry[PluginID])
	return d.DB
}

// createNote inserts a note of the given type (optionally under a parent;
// 0 = root, stored as NULL).
func createNote(t *testing.T, db *sql.DB, title, noteType string, parentID int64) int64 {
	t.Helper()
	var res sql.Result
	var err error
	if parentID == 0 {
		res, err = db.Exec(`INSERT INTO notes (title, type, parent_id) VALUES (?, ?, NULL)`, title, noteType)
	} else {
		res, err = db.Exec(`INSERT INTO notes (title, type, parent_id) VALUES (?, ?, ?)`, title, noteType, parentID)
	}
	if err != nil {
		t.Fatalf("create note: %v", err)
	}
	id, _ := res.LastInsertId()
	return id
}

// saveCfg saves a config payload for a note inside a transaction.
func saveCfg(t *testing.T, db *sql.DB, noteID int64, payload string) {
	t.Helper()
	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	p := notetype.Registry[PluginID].(notetype.ConfigSaver)
	if len(payload) > 0 {
		if err := p.SaveConfig(context.Background(), tx, 0, noteID, json.RawMessage(payload)); err != nil {
			_ = tx.Rollback()
			t.Fatalf("SaveConfig: %v", err)
		}
	} else {
		if err := p.SaveConfig(context.Background(), tx, 0, noteID, nil); err != nil {
			_ = tx.Rollback()
			t.Fatalf("SaveConfig(nil): %v", err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

// allowPrivateLLMHosts lifts internal/llm's SSRF guard for note-sourced
// provider URLs for the duration of a test (httptest providers live on
// 127.0.0.1; production leaves the guard on).
func allowPrivateLLMHosts(t *testing.T) {
	t.Helper()
	old := llm.AllowPrivateHosts
	llm.AllowPrivateHosts = true
	t.Cleanup(func() { llm.AllowPrivateHosts = old })
}

// loadCfgJSON loads a note's config via the plugin's ConfigLoader.
func loadCfgJSON(t *testing.T, db *sql.DB, noteID int64) map[string]any {
	t.Helper()
	loaded, err := notetype.Registry[PluginID].(notetype.ConfigLoader).LoadConfig(context.Background(), db, 0, noteID)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(loaded, &out); err != nil {
		t.Fatalf("unmarshal loaded config: %v", err)
	}
	return out
}

// --- harness battery ---

func TestLlmInferencerPlugin(t *testing.T) {
	plugintest.Run(t, notetype.Registry[PluginID], plugintest.TestData{
		ValidPayload:   validPayload,
		InvalidPayload: `{"provider":"not-a-provider","tiers":{"big":{"model":"x"}}}`,
	})
}

// --- singleton manifest ---

func TestManifestDeclaresSingleton(t *testing.T) {
	m := (&Plugin{}).Manifest()
	if !m.Singleton {
		t.Fatal("llm_inferencer must declare Singleton — the LLM provider note is limited to one per app")
	}
}

// --- config validation ---

func TestValidateConfigRules(t *testing.T) {
	p := &Plugin{}
	// Unknown ids are server-catalog metadata the payload cannot author —
	// a stale or foreign client carrying them (e.g. the "unknown usage 1"
	// failure) drops them silently; the save never wedges.
	tolerant := []string{
		`{"provider":"openrouter","usages":{"does-not-exist":{"tier":"big"}}}`,
		`{"provider":"openrouter","usages":{"1":{"tier":"big"},"rss_classify":{"local":true}}}`,
		`{"provider":"openrouter","tiers":{"huge":{"model":"x"}}}`,
	}
	for i, payload := range tolerant {
		if err := p.ValidateConfig(json.RawMessage(payload)); err != nil {
			t.Errorf("tolerant case %d: unknown ids must be tolerated, got error for %s: %v", i, payload, err)
		}
	}
	// Shapes a user could author still fail loudly with a precise message.
	bad := []string{
		`{"provider":"not-a-provider"}`,
		`{"provider":"compatible","base_url":"http://192.168.1.5:8080"}`, // private literal IP (SSRF guard; see TestValidateBaseURLSSRFGuard)
		`{"provider":"compatible"}`,                                                 // no base_url
		`{"provider":"mistral","base_url":"ftp://x"}`,                               // scheme
		`{"provider":"openrouter","default_tier":"huge"}`,                           // bad default tier
		`{"provider":"openrouter","tiers":{"big":{"model":""}}}`,                    // empty model
		`{"provider":"openrouter","tiers":{"big":{"model":"x","base_url":"nope"}}}`, // bad tier base URL
		`{"provider":"openrouter","tiers":{"big":{"model":"m"}},"usages":{"rss_classify":{"tier":"big","model":"direct"}}}`,
		fmt.Sprintf(`{"provider":"openrouter","tiers":{"big":{"model":"m"}},"usages":{"rss_classify":{"tier":"%s"}}}`, strings.Repeat("x", 50)), // bad usage tier
		`{"provider":"openrouter","usages":{"rss_classify":{}}}`,                                                                                // empty binding on a known id
		`{"provider":"openrouter","usages":{"rss_classify":{"local":true,"tier":"big"}}}`,                                                       // local + tier on a known id
		`{"provider":"openrouter","usages":{"rss_classify":{"local":true,"model":"direct"}}}`,                                                   // local + model
		`{"provider":"openrouter","usages":[{"}}]}`,                                                                                             // malformed
	}
	for i, payload := range bad {
		if err := p.ValidateConfig(json.RawMessage(strings.TrimSpace(payload))); err == nil {
			t.Errorf("bad case %d: expected validation error for %s", i, payload)
		}
	}
	good := []string{
		``,
		`{"provider":"openrouter"}`,
		`{"provider":"mistral","base_url":"https://api.mistral.eu/v1"}`,
		`{"provider":"openrouter","api_key":"sk-live","tiers":{"tiny":{"model":"m"}},"usages":{"title":{"model":"prov/big"}}}`,
		`{"provider":"openrouter","default_tier":"tiny","tiers":{"tiny":{"model":"m"}}}`,
		`{"provider":"openrouter","default_tier":"tiny","tiers":{"tiny":{"model":"m"}},"usages":{"rss_classify":{"local":true},"title":{"tier":"tiny"}}}`,
		`{"provider":"openrouter","usages":{"1":{"tier":"big"},"rss_classify":{"tier":"small"}}}`, // junk id drops, valid stays
	}
	for i, payload := range good {
		if err := p.ValidateConfig(json.RawMessage(payload)); err != nil {
			t.Errorf("good case %d: unexpected error for %q: %v", i, payload, err)
		}
	}
}

// --- write-only API key ---

func TestAPIKeyIsWriteOnly(t *testing.T) {
	db := testDB(t)
	noteID := createNote(t, db, "Inferencer", PluginID, 0)
	saveCfg(t, db, noteID, validPayload)

	// Loaded config NEVER contains the key; api_key_set reports stored state.
	loaded := loadCfgJSON(t, db, noteID)
	if key, ok := loaded["api_key"].(string); ok && key != "" {
		t.Fatalf("LoadConfig leaked the API key: %q", key)
	}
	if set, _ := loaded["api_key_set"].(bool); !set {
		t.Fatal("api_key_set must be true after saving a key")
	}
	if raw, _ := json.Marshal(loaded); strings.Contains(string(raw), "sk-test-123") {
		t.Fatal("serialized config contains the raw key")
	}

	// Round-trip through the UI keeps the key: empty api_key on save = keep.
	keep := map[string]any{
		"provider":     "openrouter",
		"base_url":     "",
		"api_key":      "",
		"default_tier": "middle",
		"tiers":        map[string]any{"middle": map[string]any{"model": "prov/mid"}},
		"usages":       map[string]any{},
	}
	payload, _ := json.Marshal(keep)
	saveCfg(t, db, noteID, string(payload))

	key, has, err := storedAPIKey(db, noteID)
	if err != nil || !has {
		t.Fatalf("stored key lost after empty-key save: has=%v err=%v", has, err)
	}
	if key != "sk-test-123" {
		t.Fatalf("stored key = %q, want the original", key)
	}

	// A new non-empty key replaces the old one.
	keep["api_key"] = "sk-rotated"
	payload, _ = json.Marshal(keep)
	saveCfg(t, db, noteID, string(payload))
	key, has, err = storedAPIKey(db, noteID)
	if err != nil || !has || key != "sk-rotated" {
		t.Fatalf("stored key = %q has=%v err=%v, want rotated", key, has, err)
	}

	// The clear action wipes it.
	p := notetype.Registry[PluginID].(notetype.ActionHandler)
	res, err := p.HandleAction(context.Background(), db, 0, noteID, "clear_api_key", nil)
	if err != nil {
		t.Fatalf("clear_api_key: %v", err)
	}
	m := res.(map[string]any)
	if cleared, _ := m["cleared"].(bool); !cleared {
		t.Error("clear_api_key did not report cleared")
	}
	key, has, err = storedAPIKey(db, noteID)
	if err != nil || has || key != "" {
		t.Fatalf("key still stored after clear: %q has=%v err=%v", key, has, err)
	}
	loaded = loadCfgJSON(t, db, noteID)
	if set, _ := loaded["api_key_set"].(bool); set {
		t.Error("api_key_set must be false after clear")
	}

	// Idempotent: clearing again succeeds.
	if _, err := p.HandleAction(context.Background(), db, 0, noteID, "clear_api_key", nil); err != nil {
		t.Errorf("second clear_api_key: %v", err)
	}
}

// --- binding rules (the maps, not the hierarchy) ---

func TestBindsUsageRules(t *testing.T) {
	base := &inferencerRow{
		NoteID: 1,
		Usages: map[string]UsageBinding{},
		Tiers:  map[string]TierBinding{},
	}

	// Nothing configured → no binding.
	if b := base.bindsUsage("rss_classify"); b != nil {
		t.Fatal("empty config must not bind")
	}

	// Explicit tier binding needs the tier's model.
	withTier := &inferencerRow{
		NoteID: 1,
		Usages: map[string]UsageBinding{"rss_classify": {Tier: "small"}},
		Tiers:  map[string]TierBinding{},
	}
	if b := withTier.bindsUsage("rss_classify"); b != nil {
		t.Fatal("binding to a tier without a model must not bind")
	}
	withTier.Tiers["small"] = TierBinding{Model: "prov/small"}
	b := withTier.bindsUsage("rss_classify")
	if b == nil || b.Model != "prov/small" || b.Tier != "small" || !b.Explicit {
		t.Fatalf("explicit tier binding: %+v", b)
	}

	// Direct model binding.
	withModel := &inferencerRow{
		NoteID: 1,
		Usages: map[string]UsageBinding{"rss_classify": {Model: "prov/other"}},
		Tiers:  map[string]TierBinding{"small": {Model: "prov/small"}},
	}
	b = withModel.bindsUsage("rss_classify")
	if b == nil || b.Model != "prov/other" || b.Tier != "" {
		t.Fatalf("direct model binding: %+v", b)
	}

	// Default tier binds unmapped usages.
	withDefault := &inferencerRow{
		NoteID:      1,
		Usages:      map[string]UsageBinding{},
		Tiers:       map[string]TierBinding{"middle": {Model: "prov/mid"}},
		DefaultTier: "middle",
	}
	b = withDefault.bindsUsage("title")
	if b == nil || b.Model != "prov/mid" || b.Tier != "middle" {
		t.Fatalf("default tier binding: %+v", b)
	}

	// Default tier without its model does not bind.
	brokenDefault := &inferencerRow{
		NoteID:      1,
		Usages:      map[string]UsageBinding{},
		Tiers:       map[string]TierBinding{},
		DefaultTier: "big",
	}
	if b := brokenDefault.bindsUsage("title"); b != nil {
		t.Fatal("default tier without model must not bind")
	}

	// Explicit {local: true} pin: binds as a local pin and beats the
	// default tier (and works with no tier models configured at all).
	localPinned := &inferencerRow{
		NoteID:      1,
		Usages:      map[string]UsageBinding{"rss_classify": {Local: true}},
		Tiers:       map[string]TierBinding{"middle": {Model: "prov/mid"}},
		DefaultTier: "middle",
	}
	if b := localPinned.bindsUsage("rss_classify"); b == nil || !b.Local || !b.Explicit {
		t.Fatalf("local pin must bind as local: %+v", b)
	}
	if b := localPinned.bindsUsage("tags"); b == nil || b.Local || b.Model != "prov/mid" {
		t.Fatalf("default tier must fill non-pinned usages: %+v", b)
	}

	// Explicit binding overrides the default tier for other usages too.
	// (default applies only to usages without an explicit entry)
	mixed := &inferencerRow{
		NoteID:      1,
		Usages:      map[string]UsageBinding{"tags": {Tier: "tiny"}},
		Tiers:       map[string]TierBinding{"tiny": {Model: "prov/tiny"}, "middle": {Model: "prov/mid"}},
		DefaultTier: "middle",
	}
	if b := mixed.bindsUsage("tags"); b == nil || b.Model != "prov/tiny" {
		t.Fatalf("explicit beats default: %+v", b)
	}
	if b := mixed.bindsUsage("subtasks"); b == nil || b.Model != "prov/mid" {
		t.Fatalf("default fills unmapped: %+v", b)
	}
}

// --- resolution (global: the note type is a singleton) ---

// resolveFor asserts resolution and returns the client.
func resolveFor(t *testing.T, db *sql.DB, usage string) (*llm.ChatClient, ResolvedChat) {
	t.Helper()
	client, res, err := ResolveChat(db, usage)
	if err != nil {
		t.Fatalf("ResolveChat: %v", err)
	}
	if client == nil {
		t.Fatal("ResolveChat returned a nil client")
	}
	return client, res
}

func TestResolveFallbackToConfig(t *testing.T) {
	db := testDB(t)
	createNote(t, db, "Reader", "rss", 0)

	client, res := resolveFor(t, db, "rss_classify")
	if res.Source != SourceConfig {
		t.Fatalf("source = %q, want config fallback", res.Source)
	}
	if res.Model != client.Model || client.Model != llm.FeatureModel("rss_classify") {
		t.Errorf("fallback model = %q, want the config feature model", client.Model)
	}
	if client.BaseURL != llm.FeatureBaseURL("rss_classify") {
		t.Errorf("fallback base URL = %q", client.BaseURL)
	}
	if client.APIKey != "" {
		t.Error("config fallback clients are unkeyed")
	}
}

func TestResolveSingleNoteBindsGlobally(t *testing.T) {
	db := testDB(t)
	// The anchor is a top-level reader; the note sits DEEP inside an
	// unrelated branch of the tree — the singleton is global.
	root := createNote(t, db, "Unrelated", "standard", 0)
	branch := createNote(t, db, "Branch", "standard", root)
	nested := createNote(t, db, "Nested", "standard", branch)
	inferencer := createNote(t, db, "Inferencer", PluginID, nested)
	saveCfg(t, db, inferencer, validPayload)
	createNote(t, db, "Reader", "rss", 0) // anchor-like consumer, anywhere in the tree

	client, res := resolveFor(t, db, "rss_classify")
	if res.Source != SourceNote || res.InferencerNoteID != inferencer {
		t.Fatalf("resolved %v, want the global note %d", res, inferencer)
	}
	if res.Tier != "small" || res.Model != "prov/small" || client.Model != "prov/small" {
		t.Errorf("tier resolution: res=%+v client=%+v", res, client)
	}
	if res.BaseURL != "https://openrouter.ai/api" || client.BaseURL != res.BaseURL {
		t.Errorf("provider default base URL: %q", res.BaseURL)
	}
	if client.APIKey != "sk-test-123" {
		t.Error("stored API key not applied to the client")
	}
}

func TestResolveLegacyMultipleNotesLowestIDWins(t *testing.T) {
	// Databases from before the singleton rule may hold several notes:
	// resolution prefers the lowest id and reports a warning.
	db := testDB(t)

	a := createNote(t, db, "A", PluginID, 0)
	saveCfg(t, db, a, `{"provider":"openrouter","default_tier":"tiny","tiers":{"tiny":{"model":"prov/a"}}}`)
	b := createNote(t, db, "B", PluginID, 0)
	saveCfg(t, db, b, `{"provider":"mistral","default_tier":"tiny","tiers":{"tiny":{"model":"prov/b"}}}`)

	client, res := resolveFor(t, db, "rss_classify")
	if res.InferencerNoteID != a || client.Model != "prov/a" {
		t.Fatalf("lowest id must win: %+v", res)
	}
	if res.Warning == "" || !strings.Contains(res.Warning, "multiple") {
		t.Errorf("expected multi-binding warning, got %q", res.Warning)
	}
}

func TestResolveIncompleteBindingFallsThrough(t *testing.T) {
	db := testDB(t)

	// The only note binds rss_classify to a tier with NO model → must not
	// capture; the config.toml fallback applies.
	incomplete := createNote(t, db, "Incomplete", PluginID, 0)
	saveCfg(t, db, incomplete, `{"provider":"openrouter","usages":{"rss_classify":{"tier":"big"}}}`)

	client, res := resolveFor(t, db, "rss_classify")
	if res.Source != SourceConfig || client.Model != llm.FeatureModel("rss_classify") {
		t.Fatalf("incomplete binding must fall through to config: %+v", res)
	}
}

func TestResolvePerTierBaseURLOverride(t *testing.T) {
	allowPrivateLLMHosts(t) // the per-tier override points at a loopback placeholder; no dial
	db := testDB(t)

	sibling := createNote(t, db, "Inferencer", PluginID, 0)
	saveCfg(t, db, sibling, `{
		"provider": "openrouter",
		"default_tier": "big",
		"tiers": {
			"big":  {"model": "prov/big",  "base_url": "http://127.0.0.1:1999/api"},
			"tiny": {"model": "prov/tiny"}
		}
	}`)

	client, res := resolveFor(t, db, "rss_classify")
	if client.BaseURL != "http://127.0.0.1:1999/api" {
		t.Fatalf("per-tier base URL override ignored: %+v", client)
	}
	if res.Model != "prov/big" {
		t.Errorf("model: %+v", res)
	}
}

func TestResolveExplicitLocalPinBeatsDefaultTier(t *testing.T) {
	db := testDB(t)

	inferencer := createNote(t, db, "Inferencer", PluginID, 0)
	saveCfg(t, db, inferencer, `{
		"provider": "openrouter",
		"api_key": "sk-test-123",
		"default_tier": "middle",
		"tiers": {"middle": {"model": "prov/mid"}},
		"usages": {"rss_classify": {"local": true}}
	}`)

	// The pinned usage resolves to config.toml, NOT the note's tier models.
	client, res := resolveFor(t, db, "rss_classify")
	if res.Source != SourceLocal {
		t.Fatalf("source = %q, want local", res.Source)
	}
	if res.InferencerNoteID != inferencer {
		t.Errorf("pinning note id: %+v", res)
	}
	if client.Model != llm.FeatureModel("rss_classify") || client.BaseURL != llm.FeatureBaseURL("rss_classify") {
		t.Errorf("local pin must use the config.toml client: %+v", client)
	}
	if client.APIKey != "" {
		t.Error("local pin must not carry the provider API key")
	}

	// Unpinned usages still bind to the remote provider's default tier.
	client, res = resolveFor(t, db, "title")
	if res.Source != SourceNote || client.Model != "prov/mid" || client.APIKey != "sk-test-123" {
		t.Fatalf("default tier must bind unmapped usages: %+v", res)
	}
}

func TestResolveUnknownUsageErrors(t *testing.T) {
	db := testDB(t)
	if _, _, err := ResolveChat(db, "no-such-usage"); err == nil {
		t.Fatal("unknown usage must error")
	}
}

func TestResolveUnwiredUsageStillResolves(t *testing.T) {
	db := testDB(t)
	// Deep wiring is opt-in at call sites, but configured mappings for
	// unwired usages resolve now so future wiring needs no migration.
	root := createNote(t, db, "Root inferencer", PluginID, 0)
	saveCfg(t, db, root, `{"provider":"openrouter","usages":{"title":{"model":"prov/title"}}}`)

	client, res := resolveFor(t, db, "title")
	if res.Source != SourceNote || client.Model != "prov/title" {
		t.Fatalf("unwired usage resolution: %+v", res)
	}
}

// --- actions against a live (httptest) provider ---

func testChatServer(t *testing.T, key string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		if key != "" && r.Header.Get("Authorization") != "Bearer "+key {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"bad key"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"OK"}}]}`))
	}))
}

func TestActionTestSucceeds(t *testing.T) {
	allowPrivateLLMHosts(t)
	srv := testChatServer(t, "sk-live-key")
	defer srv.Close()

	db := testDB(t)
	noteID := createNote(t, db, "Inferencer", PluginID, 0)
	cfg := fmt.Sprintf(`{
		"provider": "compatible",
		"base_url": %q,
		"api_key": "sk-live-key",
		"default_tier": "tiny",
		"tiers": {"tiny": {"model": "prov/tiny"}, "big": {"model": "prov/big"}}
	}`, srv.URL)
	saveCfg(t, db, noteID, cfg)

	p := notetype.Registry[PluginID].(notetype.ActionHandler)

	// Default tier.
	resAny, err := p.HandleAction(context.Background(), db, 0, noteID, "test", nil)
	if err != nil {
		t.Fatalf("test action: %v", err)
	}
	res := resAny.(TestResult)
	if !res.OK || res.Reply != "OK" || res.Model != "prov/tiny" {
		t.Fatalf("test result: %+v", res)
	}
	if res.BaseURL != srv.URL || res.LatencyMS < 0 {
		t.Errorf("test result details: %+v", res)
	}

	// Explicit tier.
	resAny, err = p.HandleAction(context.Background(), db, 0, noteID, "test", json.RawMessage(`{"tier":"big"}`))
	if err != nil {
		t.Fatalf("test action (big): %v", err)
	}
	if res := resAny.(TestResult); !res.OK || res.Model != "prov/big" {
		t.Errorf("big tier test: %+v", res)
	}

	// Explicit model.
	resAny, err = p.HandleAction(context.Background(), db, 0, noteID, "test", json.RawMessage(`{"model":"prov/custom"}`))
	if err != nil {
		t.Fatalf("test action (model): %v", err)
	}
	if res := resAny.(TestResult); !res.OK || res.Model != "prov/custom" {
		t.Errorf("custom model test: %+v", res)
	}
}

func TestActionTestBadRequests(t *testing.T) {
	db := testDB(t)
	noteID := createNote(t, db, "Inferencer", PluginID, 0)
	p := notetype.Registry[PluginID].(notetype.ActionHandler)

	// No config row yet.
	if _, err := p.HandleAction(context.Background(), db, 0, noteID, "test", nil); err == nil || !strings.Contains(err.Error(), "save the note's config") {
		t.Fatalf("unsaved config: %v", err)
	}

	saveCfg(t, db, noteID, `{"provider":"openrouter","tiers":{"small":{"model":"prov/small"}}}`)

	// No tier/model and no default tier.
	if _, err := p.HandleAction(context.Background(), db, 0, noteID, "test", nil); err == nil || !strings.Contains(err.Error(), "provide tier or model") {
		t.Fatalf("no tier: %v", err)
	}
	// Tier without model.
	if _, err := p.HandleAction(context.Background(), db, 0, noteID, "test", json.RawMessage(`{"tier":"big"}`)); err == nil || !strings.Contains(err.Error(), "no model") {
		t.Fatalf("tier without model: %v", err)
	}
	// Both tier and model.
	if _, err := p.HandleAction(context.Background(), db, 0, noteID, "test", json.RawMessage(`{"tier":"small","model":"x"}`)); err == nil {
		t.Fatal("tier+model must be rejected")
	}
	// Invalid tier name.
	if _, err := p.HandleAction(context.Background(), db, 0, noteID, "test", json.RawMessage(`{"tier":"huge"}`)); err == nil {
		t.Fatal("unknown tier must be rejected")
	}
}

func TestActionTestReportsProviderError(t *testing.T) {
	allowPrivateLLMHosts(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid api key"}}`))
	}))
	defer srv.Close()

	db := testDB(t)
	noteID := createNote(t, db, "Inferencer", PluginID, 0)
	cfg := fmt.Sprintf(`{
		"provider": "compatible",
		"base_url": %q,
		"api_key": "sk-wrong",
		"default_tier": "tiny",
		"tiers": {"tiny": {"model": "prov/tiny"}}
	}`, srv.URL)
	saveCfg(t, db, noteID, cfg)

	p := notetype.Registry[PluginID].(notetype.ActionHandler)
	resAny, err := p.HandleAction(context.Background(), db, 0, noteID, "test", nil)
	if err != nil {
		t.Fatalf("test action must not fail hard on provider errors: %v", err)
	}
	res := resAny.(TestResult)
	if res.OK {
		t.Fatal("result must not be ok against a 401 provider")
	}
	if !strings.Contains(res.Error, "401") && !strings.Contains(res.Error, "invalid") {
		t.Errorf("error text: %q", res.Error)
	}
}

func TestActionListModels(t *testing.T) {
	allowPrivateLLMHosts(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer sk-list" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"prov/big","name":"Big Model"},{"id":"prov/tiny","name":"Tiny"},{"id":""}]}`))
	}))
	defer srv.Close()

	db := testDB(t)
	noteID := createNote(t, db, "Inferencer", PluginID, 0)
	cfg := fmt.Sprintf(`{"provider":"compatible","base_url":%q,"api_key":"sk-list"}`, srv.URL)
	saveCfg(t, db, noteID, cfg)

	p := notetype.Registry[PluginID].(notetype.ActionHandler)
	resAny, err := p.HandleAction(context.Background(), db, 0, noteID, "list_models", nil)
	if err != nil {
		t.Fatalf("list_models: %v", err)
	}
	m := resAny.(map[string]any)
	models := m["models"].([]ModelEntry)
	if len(models) != 2 || models[0].ID != "prov/big" || models[0].Name != "Big Model" {
		t.Fatalf("models: %+v", models)
	}
	if total, _ := m["total"].(int); total != 2 {
		t.Errorf("total: %v", m["total"])
	}
}

func TestHandleActionGuardsAndUnknown(t *testing.T) {
	p := notetype.Registry[PluginID].(notetype.ActionHandler)

	// nil db (harness contract): graceful errors, no panic.
	for _, action := range []string{"test", "list_models", "clear_api_key"} {
		if _, err := p.HandleAction(context.Background(), nil, 0, 0, action, nil); err == nil {
			t.Errorf("action %q with nil db must error", action)
		}
	}

	// Unknown action → ErrUnknownAction.
	if _, err := p.HandleAction(context.Background(), nil, 0, 0, "nope", nil); err != notetype.ErrUnknownAction {
		t.Errorf("unknown action error: %v", err)
	}
}

// --- view ---

func TestBuildView(t *testing.T) {
	db := testDB(t)
	noteID := createNote(t, db, "Inferencer", PluginID, 0)
	p := notetype.Registry[PluginID].(notetype.ViewBuilder)

	// No config yet → defaults, no error.
	viewAny, err := p.BuildView(context.Background(), db, 0, noteID)
	if err != nil {
		t.Fatalf("BuildView without config: %v", err)
	}
	view := viewAny.(View)
	if view.Provider != ProviderOpenRouter || len(view.Tiers) != 0 || len(view.Usages) == 0 {
		t.Fatalf("default view: %+v", view)
	}
	for _, u := range view.Usages {
		if u.Binding != nil || u.Local {
			t.Error("no binding expected on an unsaved note")
		}
		// Every usage carries the config.toml system default.
		sd := u.SystemDefault
		if sd.Model == "" || sd.Tier == "" {
			t.Errorf("usage %q: system default missing: %+v", u.ID, sd)
		}
		if sd.Model != llm.FeatureModel(u.ID) || sd.Tier != llm.FeatureTier(u.ID) {
			t.Errorf("usage %q: system default mismatch: %+v", u.ID, sd)
		}
	}

	// Saved config: resolved bindings, masked key presence.
	saveCfg(t, db, noteID, validPayload)
	viewAny, err = p.BuildView(context.Background(), db, 0, noteID)
	if err != nil {
		t.Fatalf("BuildView: %v", err)
	}
	view = viewAny.(View)
	if !view.APIKeySet {
		t.Error("api_key_set must be true")
	}
	if view.ProviderLabel != "OpenRouter" || view.DefaultBaseURL != "https://openrouter.ai/api" {
		t.Errorf("provider labels: %+v", view)
	}
	if len(view.Tiers) != 4 || view.Tiers[0].Tier != TierBig {
		t.Errorf("tiers: %+v", view.Tiers)
	}
	var byID = map[string]UsageView{}
	for _, u := range view.Usages {
		byID[u.ID] = u
	}
	rc := byID["rss_classify"]
	if rc.Binding == nil || rc.Binding.Tier != "small" || rc.Binding.Model != "prov/small" {
		t.Errorf("rss_classify binding in view: %+v", rc)
	}
	if !rc.Wired {
		t.Error("rss_classify must report wired in the view")
	}
	if byID["title"].Wired {
		t.Error("title must report unwired in the view")
	}

	// A {local: true} pin: flagged local, no remote binding, system
	// default describes what it resolves to.
	saveCfg(t, db, noteID, `{"provider":"openrouter","usages":{"title":{"local":true}}}`)
	viewAny, err = p.BuildView(context.Background(), db, 0, noteID)
	if err != nil {
		t.Fatalf("BuildView (local pin): %v", err)
	}
	view = viewAny.(View)
	title := UsageView{}
	for _, u := range view.Usages {
		if u.ID == "title" {
			title = u
		}
	}
	if !title.Local || title.Binding != nil || title.Incomplete {
		t.Fatalf("local pin view: %+v", title)
	}
	if title.SystemDefault.Model == "" {
		t.Error("local pin without system default")
	}

	// Incomplete binding surfaces a warning + incomplete flag.
	saveCfg(t, db, noteID, `{"provider":"openrouter","usages":{"rss_classify":{"tier":"big"}}}`)
	viewAny, err = p.BuildView(context.Background(), db, 0, noteID)
	if err != nil {
		t.Fatalf("BuildView (incomplete): %v", err)
	}
	view = viewAny.(View)
	rc = UsageView{}
	for _, u := range view.Usages {
		if u.ID == "rss_classify" {
			rc = u
		}
	}
	if !rc.Incomplete {
		t.Error("incomplete binding must be flagged")
	}
	if len(view.Warnings) == 0 {
		t.Error("incomplete binding must produce a warning")
	}

	// More than one inferencer note (legacy pre-uniqueness DB) is
	// surfaced as a warning on the view.
	second := createNote(t, db, "Legacy second", PluginID, 0)
	saveCfg(t, db, second, `{"provider":"openrouter","default_tier":"tiny","tiers":{"tiny":{"model":"prov/tiny"}}}`)
	viewAny, err = p.BuildView(context.Background(), db, 0, noteID)
	if err != nil {
		t.Fatalf("BuildView (multi-note): %v", err)
	}
	view = viewAny.(View)
	warned := false
	for _, w := range view.Warnings {
		if strings.Contains(w, "limited to one per app") {
			warned = true
		}
	}
	if !warned {
		t.Errorf("expected a singleton warning, got %v", view.Warnings)
	}

	// JSON-serializable.
	if _, err := json.Marshal(viewAny); err != nil {
		t.Errorf("view not serializable: %v", err)
	}
	raw, _ := json.Marshal(viewAny)
	if strings.Contains(string(raw), "sk-test-123") {
		t.Error("view must never contain the API key")
	}
}

// TestActionsNormalizeV1StyleBase is the user-facing regression: a note
// configured with the OpenAI-SDK-style base (…/v1 — what provider docs tell
// users to paste) must make both actions dial /v1/<endpoint> instead of
// doubling the segment into a provider 404.
func TestActionsNormalizeV1StyleBase(t *testing.T) {
	allowPrivateLLMHosts(t)
	paths := make(chan string, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths <- r.URL.Path
		switch r.URL.Path {
		case "/v1/chat/completions":
			if r.Header.Get("Authorization") != "Bearer sk-v1" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"OK"}}]}`))
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"prov/tiny"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"message":"Not Found","code":404}}`))
		}
	}))
	t.Cleanup(srv.Close)

	db := testDB(t)
	noteID := createNote(t, db, "Inferencer", PluginID, 0)
	// The misconfigured base: API root …/api/v1 instead of the app's root
	// convention (the server's provider default would be …/api alone).
	cfg := fmt.Sprintf(`{
		"provider": "compatible",
		"base_url": %q,
		"api_key": "sk-v1",
		"default_tier": "tiny",
		"tiers": {"tiny": {"model": "prov/tiny"}}
	}`, srv.URL+"/v1")
	saveCfg(t, db, noteID, cfg)

	p := notetype.Registry[PluginID].(notetype.ActionHandler)

	resAny, err := p.HandleAction(context.Background(), db, 0, noteID, "test", nil)
	if err != nil {
		t.Fatalf("test action with /v1 base: %v", err)
	}
	res := resAny.(TestResult)
	if !res.OK || res.Reply != "OK" || res.Model != "prov/tiny" {
		t.Fatalf("test with normalized /v1 base: %+v", res)
	}

	resAny, err = p.HandleAction(context.Background(), db, 0, noteID, "list_models", nil)
	if err != nil {
		t.Fatalf("list_models with /v1 base: %v", err)
	}
	m := resAny.(map[string]any)
	models := m["models"].([]ModelEntry)
	if len(models) != 1 || models[0].ID != "prov/tiny" {
		t.Fatalf("models with normalized /v1 base: %+v", models)
	}

	close(paths)
	for p := range paths {
		// No request may carry the doubled segment — the provider 404 the
		// user saw. Paths hit only the canonical endpoints.
		if strings.Contains(p, "/v1/v1") {
			t.Errorf("dialed doubled path %q", p)
		}
	}
}

// TestSaveConfigSanitizesUnknownEntries: SaveConfig is the tolerant copy of
// validation — foreign or stale clients can ship ids this server has never
// heard of (e.g. the "unknown usage 1" failure); the save must drop them
// instead of wedging the note, while ValidateConfig still reports them.
func TestSaveConfigSanitizesUnknownEntries(t *testing.T) {
	db := testDB(t)
	noteID := createNote(t, db, "Inferencer", PluginID, 0)

	payload := `{
		"provider": "openrouter",
		"api_key": "sk-keep",
		"default_tier": "big",
		"tiers": {"big": {"model": "prov/big"}, "huge": {"model": "junk"}},
		"usages": {
			"1": {"tier": "big"},
			"rss_classify": {"tier": "big", "local": true},
			"title": {},
			"tags": {"model": "prov/tags"}
		}
	}`
	saveCfg(t, db, noteID, payload)

	loaded := loadCfgJSON(t, db, noteID)
	usages, ok := loaded["usages"].(map[string]any)
	if !ok {
		t.Fatalf("usages missing from loaded config: %v", loaded)
	}
	for _, junk := range []string{"1", "title"} {
		if _, exists := usages[junk]; exists {
			t.Errorf("junk usage %q persisted: %v", junk, usages)
		}
	}
	// Conflict (tier + local) canonicalizes to the local pin.
	rc, ok := usages["rss_classify"].(map[string]any)
	if !ok || rc["local"] != true {
		t.Errorf("rss_classify must canonically keep the local pin: %v", usages)
	}
	// Valid binding survives untouched.
	tags, hasTags := usages["tags"].(map[string]any)
	if !hasTags || tags["model"] != "prov/tags" {
		t.Errorf("valid binding lost: %v", usages)
	}
	// Unknown tier name dropped, valid one kept, key preserved.
	tiers, _ := loaded["tiers"].(map[string]any)
	if _, exists := tiers["huge"]; exists {
		t.Errorf("unknown tier persisted: %v", tiers)
	}
	if tiers["big"] == nil {
		t.Error("valid tier lost")
	}
	key, has, keyErr := storedAPIKey(db, noteID)
	if keyErr != nil || !has || key != "sk-keep" {
		t.Errorf("api key lost during sanitized save: has=%v err=%v", has, keyErr)
	}

	// ValidateConfig shares the tolerant contract: unknown ids drop, shape
	// errors on known ids still fail loudly.
	if err := (&Plugin{}).ValidateConfig(json.RawMessage(`{"provider":"openrouter","usages":{"1":{"tier":"big"}}}`)); err != nil {
		t.Fatalf("unknown usage ids must be tolerated, got: %v", err)
	}
	if err := (&Plugin{}).ValidateConfig(json.RawMessage(`{"provider":"openrouter","usages":{"rss_classify":{}}}`)); err == nil {
		t.Fatal("empty binding on a known usage id must still error")
	}
}

// TestValidateBaseURLSSRFGuard pins the save-time gate for note-sourced
// provider URLs: structural smuggling (userinfo/query/fragment — which would
// let the appended /v1/<path> land in the query string) and literal
// non-public addresses are refused, public endpoints stay valid, and the
// MENTIS_LLM_ALLOW_PRIVATE_HOSTS escape hatch lifts only the address checks.
// Hostnames are judged at dial time by internal/llm's guard, not here.
func TestValidateBaseURLSSRFGuard(t *testing.T) {
	p := &Plugin{}
	save := func(raw string) error {
		return p.ValidateConfig(json.RawMessage(fmt.Sprintf(`{"provider":"compatible","base_url":%q}`, raw)))
	}

	refused := []string{
		"https://user@openrouter.ai/api",       // userinfo
		"https://openrouter.ai/api?x=1",        // query
		"https://openrouter.ai/api#frag",       // fragment
		"http://169.254.169.254/latest/meta-data?", // cloud metadata + query trick
		"http://127.0.0.1:8080",                // loopback
		"http://localhost:8080",                // localhost hostname
		"http://foo.localhost:8080",            // .localhost suffix
		"http://10.0.0.5:1234/v1",              // RFC1918
		"http://192.168.1.20",                  // RFC1918
		"http://172.16.0.9:9000",               // RFC1918
		"http://100.96.0.1:8188",             // CGNAT mid-range (Tailscale space)
		"http://[::1]:8080",                    // IPv6 loopback
		"http://[fc00::1]:8080",                // IPv6 ULA
		"http://[fe80::1]:8080",                // IPv6 link-local
	}
	for _, raw := range refused {
		if err := save(raw); err == nil {
			t.Errorf("base_url %q must be refused", raw)
		}
	}

	accepted := []string{
		"https://openrouter.ai/api/v1",
		"https://api.mistral.ai/v1",
		"http://203.0.113.9:8080/v1", // TEST-NET-3 documentation range: public per the guard
	}
	for _, raw := range accepted {
		if err := save(raw); err != nil {
			t.Errorf("base_url %q must be accepted: %v", raw, err)
		}
	}

	// The escape hatch lifts the address checks — never the structural ones.
	allowPrivateLLMHosts(t)
	if err := save("http://127.0.0.1:9999"); err != nil {
		t.Errorf("with the hatch, a loopback literal must be accepted: %v", err)
	}
	if err := save("http://localhost:9999"); err != nil {
		t.Errorf("with the hatch, localhost must be accepted: %v", err)
	}
	if err := save("https://openrouter.ai/api?x=1"); err == nil {
		t.Error("with the hatch, a query must still be refused")
	}
}
