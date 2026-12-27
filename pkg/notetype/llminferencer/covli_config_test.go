package llminferencer

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
)

// TestCovliProviderLabel pins the human-readable provider names, including
// the pass-through for unknown ids (a legacy row must not render blank).
func TestCovliProviderLabel(t *testing.T) {
	cases := map[string]string{
		ProviderOpenRouter: "OpenRouter",
		ProviderMistral:    "Mistral",
		ProviderCompatible: "OpenAI-compatible",
		"future-provider":  "future-provider", // unknown ids pass through
		"":                 "",
	}
	for in, want := range cases {
		if got := providerLabel(in); got != want {
			t.Errorf("providerLabel(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestCovliLoadConfigDefaults pins the no-row read path: the canonical
// default payload (provider pre-filled, key unset, empty maps) — the shape
// the UI renders for a fresh note and re-saves verbatim.
func TestCovliLoadConfigDefaults(t *testing.T) {
	db := testDB(t)
	noteID := createNote(t, db, "Inferencer", PluginID, 0)

	loaded := loadCfgJSON(t, db, noteID)
	if loaded["provider"] != ProviderOpenRouter {
		t.Errorf("default provider = %v, want openrouter", loaded["provider"])
	}
	if set, _ := loaded["api_key_set"].(bool); set {
		t.Error("api_key_set must be false on a fresh note")
	}
	if key, _ := loaded["api_key"].(string); key != "" {
		t.Errorf("api_key must be empty (write-only), got %q", key)
	}
	// The default payload must itself validate (round-trip contract).
	raw, err := (&Plugin{}).LoadConfig(context.Background(), db, 0, noteID)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if err := (&Plugin{}).ValidateConfig(raw); err != nil {
		t.Errorf("default payload must validate: %v", err)
	}
	if string(defaultConfigJSON()) == "" {
		t.Error("defaultConfigJSON must not be empty")
	}
}

// TestCovliValidateConfigLengthEdges pins the length caps that the existing
// rules test does not reach: base_url (500), tier model (200), and usage
// model (200) — over-long values must fail loudly rather than persist junk
// that breaks every later request.
func TestCovliValidateConfigLengthEdges(t *testing.T) {
	p := &Plugin{}
	cases := map[string]struct {
		payload string
		wantErr bool
	}{
		// base_url at/over the 500-char cap ("https://example.org/" = 20).
		"base_url at cap":   {payload: `{"provider":"compatible","base_url":"https://example.org/` + strings.Repeat("a", 480) + `"}`, wantErr: false},
		"base_url over cap": {payload: `{"provider":"compatible","base_url":"https://example.org/` + strings.Repeat("a", 481) + `"}`, wantErr: true},
		// Tier model at/over the 200-char cap.
		"tier model at cap":   {payload: `{"provider":"openrouter","tiers":{"big":{"model":"` + strings.Repeat("m", 200) + `"}}}`, wantErr: false},
		"tier model over cap": {payload: `{"provider":"openrouter","tiers":{"big":{"model":"` + strings.Repeat("m", 201) + `"}}}`, wantErr: true},
		// Usage direct-model at/over the cap.
		"usage model at cap":   {payload: `{"provider":"openrouter","usages":{"chat":{"model":"` + strings.Repeat("m", 200) + `"}}}`, wantErr: false},
		"usage model over cap": {payload: `{"provider":"openrouter","usages":{"chat":{"model":"` + strings.Repeat("m", 201) + `"}}}`, wantErr: true},
	}
	for name, tc := range cases {
		tc := tc
		t.Run(name, func(t *testing.T) {
			err := p.ValidateConfig(json.RawMessage(tc.payload))
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateConfig error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

// TestCovliValidateConfigDirectEdges pins the internal validateConfig gates
// that ValidateConfig's dropUnknownIDs preprocessing makes unreachable from
// payloads: the tier-count cap and the unknown-tier error. They still guard
// callers that construct Config values directly.
func TestCovliValidateConfigDirectEdges(t *testing.T) {
	// More tier entries than the cap (4 tiers + 8 slack): rejected.
	many := Config{Provider: ProviderOpenRouter, Tiers: map[string]TierBinding{}}
	for i := 0; i < len(tierNames())+maxModels+1; i++ {
		many.Tiers[string(rune('a'+i))] = TierBinding{Model: "m"}
	}
	if err := validateConfig(many); err == nil {
		t.Error("too many tier entries must fail validateConfig")
	}

	// An unknown tier key reaches the per-tier check when not pre-dropped.
	unknown := Config{Provider: ProviderOpenRouter, Tiers: map[string]TierBinding{"huge": {Model: "m"}}}
	if err := validateConfig(unknown); err == nil || !strings.Contains(err.Error(), "unknown tier") {
		t.Errorf("unknown tier must fail validateConfig, got %v", err)
	}
}

// TestCovliSaveConfigToleratesForeignPayloads pins SaveConfig's tolerant
// last-mile contract (ValidateConfig stays strict): an unknown provider
// resets to the default, an invalid default_tier clears, a tier without a
// model drops, values are trimmed, and a nil payload saves the defaults — a
// wedged, unsavable note must be impossible.
func TestCovliSaveConfigToleratesForeignPayloads(t *testing.T) {
	db := testDB(t)
	noteID := createNote(t, db, "Inferencer", PluginID, 0)

	// Unknown provider + invalid default tier + model-less tier + padded
	// values: all canonicalized, none rejected.
	saveCfg(t, db, noteID, `{
		"provider": "bogus-provider",
		"default_tier": "huge",
		"tiers": {"big": {"model": "  prov/big  "}, "small": {"model": ""}},
		"usages": {"chat": {"model": "  prov/chat  "}}
	}`)
	loaded := loadCfgJSON(t, db, noteID)
	if loaded["provider"] != ProviderOpenRouter {
		t.Errorf("unknown provider must reset to the default, got %v", loaded["provider"])
	}
	if dt, _ := loaded["default_tier"].(string); dt != "" {
		t.Errorf("invalid default_tier must clear, got %q", dt)
	}
	tiers, _ := loaded["tiers"].(map[string]any)
	big, ok := tiers["big"].(map[string]any)
	if !ok || big["model"] != "prov/big" {
		t.Errorf("tier model must be trimmed and kept: %v", tiers)
	}
	if _, exists := tiers["small"]; exists {
		t.Errorf("model-less tier must drop: %v", tiers)
	}
	usages, _ := loaded["usages"].(map[string]any)
	chat, ok := usages["chat"].(map[string]any)
	if !ok || chat["model"] != "prov/chat" {
		t.Errorf("usage model must be trimmed and kept: %v", usages)
	}

	// A nil payload saves the defaults without error.
	fresh := createNote(t, db, "Fresh", PluginID, 0)
	saveCfg(t, db, fresh, "")
	loaded = loadCfgJSON(t, db, fresh)
	if loaded["provider"] != ProviderOpenRouter {
		t.Errorf("nil payload must save the defaults, got %v", loaded["provider"])
	}

	// Malformed JSON still fails (tolerance is for ids/shapes, not syntax).
	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := (&Plugin{}).SaveConfig(context.Background(), tx, 0, noteID, json.RawMessage(`{oops`)); err == nil {
		t.Error("malformed JSON must fail SaveConfig")
	}
	_ = tx.Rollback()
}

// TestCovliStoredAPIKeyEdges pins the server-side key reader: no row and an
// empty key both report "not set", a stored key reports set, and a database
// failure surfaces as an error.
func TestCovliStoredAPIKeyEdges(t *testing.T) {
	db := testDB(t)
	noteID := createNote(t, db, "Inferencer", PluginID, 0)

	// No config row at all.
	if key, has, err := storedAPIKey(db, noteID); err != nil || has || key != "" {
		t.Errorf("no row = (%q, %v, %v), want (\"\", false, nil)", key, has, err)
	}

	// A row with an empty key (cleared) reports not-set.
	saveCfg(t, db, noteID, `{"provider":"openrouter"}`)
	if key, has, err := storedAPIKey(db, noteID); err != nil || has || key != "" {
		t.Errorf("empty key = (%q, %v, %v), want (\"\", false, nil)", key, has, err)
	}

	// A stored key reports set.
	saveCfg(t, db, noteID, `{"provider":"openrouter","api_key":"sk-x"}`)
	if key, has, err := storedAPIKey(db, noteID); err != nil || !has || key != "sk-x" {
		t.Errorf("stored key = (%q, %v, %v), want (sk-x, true, nil)", key, has, err)
	}

	// A closed database surfaces the error.
	closed := testDB(t)
	if err := closed.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, _, err := storedAPIKey(closed, noteID); err == nil {
		t.Error("storedAPIKey on a closed database must error")
	}
}

// TestCovliLoadConfigEdges pins the read path's failure modes: a corrupted
// usages_json fails loudly (never silently drops the usage map), tiers with
// unknown names are skipped on load, and a closed database errors.
func TestCovliLoadConfigEdges(t *testing.T) {
	db := testDB(t)
	noteID := createNote(t, db, "Inferencer", PluginID, 0)
	p := &Plugin{}

	// Corrupted usages_json (foreign/legacy row): error, not silent data
	// loss.
	if _, err := db.Exec(`INSERT INTO ct_llm_inferencer_config (note_id, provider, usages_json) VALUES (?, 'openrouter', 'not-json{')`, noteID); err != nil {
		t.Fatalf("plant row: %v", err)
	}
	if _, err := p.LoadConfig(context.Background(), db, 0, noteID); err == nil {
		t.Error("corrupted usages_json must fail LoadConfig")
	}

	// Unknown tier names in the table are skipped on load (defense in
	// depth against foreign rows).
	db2 := testDB(t)
	note2 := createNote(t, db2, "Inferencer", PluginID, 0)
	saveCfg(t, db2, note2, `{"provider":"openrouter","tiers":{"big":{"model":"prov/big"}}}`)
	if _, err := db2.Exec(`INSERT INTO ct_llm_inferencer_tiers (note_id, tier, model) VALUES (?, 'huge', 'junk')`, note2); err != nil {
		t.Fatalf("plant tier: %v", err)
	}
	loaded := loadCfgJSON(t, db2, note2)
	tiers, _ := loaded["tiers"].(map[string]any)
	if _, exists := tiers["huge"]; exists {
		t.Errorf("unknown tier must be skipped on load: %v", tiers)
	}
	if tiers["big"] == nil {
		t.Errorf("valid tier lost: %v", tiers)
	}

	// A closed database errors.
	closed := testDB(t)
	if err := closed.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := p.LoadConfig(context.Background(), closed, 0, note2); err == nil {
		t.Error("LoadConfig on a closed database must error")
	}
}

// TestCovliInitSchemaError pins that schema failures propagate.
func TestCovliInitSchemaError(t *testing.T) {
	db := testDB(t)
	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := (&Plugin{}).InitSchema(db); err == nil {
		t.Error("InitSchema on a closed database must error")
	}
}

// TestCovliNormalizeDirect pins the normalizer's map/default handling
// directly: nil maps become empty (never persisted as null), values are
// trimmed, and a binding that trims to nothing is dropped rather than
// persisted as a dead {} entry.
func TestCovliNormalizeDirect(t *testing.T) {
	cfg := Config{
		Provider:    "  mistral  ",
		BaseURL:     "  https://api.mistral.ai  ",
		DefaultTier: "  small  ",
		APIKey:      "  sk-x  ",
		// Tiers/Usages deliberately nil.
	}
	cfg.normalize()
	if cfg.Provider != "mistral" || cfg.BaseURL != "https://api.mistral.ai" || cfg.DefaultTier != "small" || cfg.APIKey != "sk-x" {
		t.Errorf("trim failed: %+v", cfg)
	}
	if cfg.Tiers == nil || cfg.Usages == nil {
		t.Error("nil maps must normalize to empty maps (never null in JSON)")
	}

	// A binding that trims to nothing is dead: dropped, not persisted.
	cfg = Config{
		Provider: ProviderOpenRouter,
		Tiers:    map[string]TierBinding{"big": {Model: "  prov/big  ", BaseURL: "  https://tier.example  "}},
		Usages: map[string]UsageBinding{
			"chat":  {Model: "   "},             // trims to nothing → drop
			"title": {Tier: " big ", Model: ""}, // trims to a tier binding
		},
	}
	cfg.normalize()
	if _, exists := cfg.Usages["chat"]; exists {
		t.Errorf("dead binding must be dropped: %v", cfg.Usages)
	}
	if ub := cfg.Usages["title"]; ub.Tier != "big" || ub.Model != "" {
		t.Errorf("binding not trimmed: %+v", ub)
	}
	if tb := cfg.Tiers["big"]; tb.Model != "prov/big" || tb.BaseURL != "https://tier.example" {
		t.Errorf("tier not trimmed: %+v", tb)
	}
}

// TestCovliSaveConfigDBErrors pins the write path's database failure
// branches: a dropped config table fails the delete, and a dropped tiers
// table fails the tier rewrite — both surface as errors, never silent
// partial saves.
func TestCovliSaveConfigDBErrors(t *testing.T) {
	ctx := context.Background()
	p := &Plugin{}

	save := func(db *sql.DB, noteID int64, payload string) error {
		tx, err := db.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		err = p.SaveConfig(ctx, tx, 0, noteID, json.RawMessage(payload))
		if err != nil {
			_ = tx.Rollback()
			return err
		}
		return tx.Commit()
	}

	// Dropped config table: the delete fails.
	db := testDB(t)
	noteID := createNote(t, db, "Inferencer", PluginID, 0)
	if _, err := db.Exec(`DROP TABLE ct_llm_inferencer_config`); err != nil {
		t.Fatalf("drop: %v", err)
	}
	if err := save(db, noteID, `{"provider":"openrouter"}`); err == nil {
		t.Error("SaveConfig against a dropped config table must error")
	}

	// Dropped tiers table: the tier delete fails (config write already
	// happened inside the tx, which rolls back).
	db2 := testDB(t)
	note2 := createNote(t, db2, "Inferencer", PluginID, 0)
	if _, err := db2.Exec(`DROP TABLE ct_llm_inferencer_tiers`); err != nil {
		t.Fatalf("drop: %v", err)
	}
	if err := save(db2, note2, `{"provider":"openrouter","tiers":{"big":{"model":"m"}}}`); err == nil {
		t.Error("SaveConfig against a dropped tiers table must error")
	}
}
