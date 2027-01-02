package llminferencer

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/i5heu/MentisEterna/internal/llm"
	"github.com/i5heu/MentisEterna/pkg/notetype"
)

// --- Limits ---

const (
	maxModels      = 8 // per tier (paranoia: the map only holds 4 tiers anyway)
	maxModelLength = 200
	maxBaseURLLen  = 500
)

// UsageBinding maps one app usage (internal/llm usage catalog, e.g.
// "rss_classify") to a tier of this inferencer, directly to a model,
// explicitly to the LOCAL LLM ({local: true} — the config.toml feature/tier
// system), or to the note's nested JEV block ({jev: true} — the Jev decision
// model, valid only for decision usages). Exactly one of Tier / Model /
// Local / Jev must be set. A {local: true} pin beats the note's default_tier:
// the usage keeps using the local LLM even when this note maps everything
// else to the remote provider. A {jev: true} binding is invisible to chat
// resolution (ResolveChat ignores it) — it routes the usage to the Jev
// decision model instead.
type UsageBinding struct {
	Tier  string `json:"tier,omitempty"`  // big|middle|small|tiny
	Model string `json:"model,omitempty"` // direct model override
	Local bool   `json:"local,omitempty"` // explicit pin to config.toml (local LLM)
	Jev   bool   `json:"jev,omitempty"`   // bind to the note's jev block (decision usages only)
}

// TierBinding is the model (and optional endpoint override) for one tier.
type TierBinding struct {
	Model   string `json:"model"`
	BaseURL string `json:"base_url,omitempty"`
}

// JevConfig is the note's nested Jev block: a SECOND provider living next to
// the chat provider (docs/RSSReader.md §15.2) — the note can serve chat
// usages through OpenRouter/Mistral/compatible AND decision usages through
// the Jev decision model at the same time. The block is optional; without it
// the note behaves exactly as before.
//
// The API key is WRITE-ONLY with the same semantics as the chat key: never
// included in LoadConfig output (api_key is always "" there; api_key_set
// reports whether one is stored), an empty/absent api_key on save KEEPS the
// stored key, and the clear_jev_key action removes it.
type JevConfig struct {
	BaseURL   string `json:"base_url,omitempty"`
	Model     string `json:"model,omitempty"`
	APIKey    string `json:"api_key,omitempty"` // write-only, ignored by LoadConfig
	APIKeySet bool   `json:"api_key_set"`      // read-only, computed by LoadConfig
}

// Config is the persisted config payload for an llm_inferencer note.
// ValidateConfig, SaveConfig, and LoadConfig all use this exact JSON shape.
//
// The API key is WRITE-ONLY: it is never included in LoadConfig output
// (api_key is always "" there; api_key_set reports whether one is stored).
// On save, an empty/absent api_key KEEPS the stored key; a non-empty value
// replaces it; the clear_api_key action removes it.
type Config struct {
	Provider    string                  `json:"provider"`
	BaseURL     string                  `json:"base_url"`
	APIKey      string                  `json:"api_key"`     // write-only, ignored by LoadConfig
	APIKeySet   bool                    `json:"api_key_set"` // read-only, computed by LoadConfig
	DefaultTier string                  `json:"default_tier,omitempty"`
	Tiers       map[string]TierBinding  `json:"tiers,omitempty"`
	Usages      map[string]UsageBinding `json:"usages,omitempty"`
	Jev         *JevConfig              `json:"jev,omitempty"` // optional nested Jev provider block
}

func defaultConfig() Config {
	return Config{
		Provider: ProviderOpenRouter,
		Tiers:    map[string]TierBinding{},
		Usages:   map[string]UsageBinding{},
	}
}

func defaultConfigJSON() json.RawMessage {
	b, err := json.Marshal(defaultConfig())
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return b
}

// validProvider reports whether the provider is one of the known providers.
func validProvider(p string) bool {
	switch p {
	case ProviderOpenRouter, ProviderMistral, ProviderCompatible:
		return true
	}
	return false
}

// providerLabel returns the human-readable provider name.
func providerLabel(p string) string {
	switch p {
	case ProviderOpenRouter:
		return "OpenRouter"
	case ProviderMistral:
		return "Mistral"
	case ProviderCompatible:
		return "OpenAI-compatible"
	}
	return p
}

// validateBaseURL checks that a base URL is a valid http(s) URL suitable as
// a note-sourced provider endpoint. Note config is editable by any session
// through the app, so the URL is untrusted input (same trust level as RSS
// feed URLs): userinfo/query/fragment are refused (they would let the
// appended /v1/<path> land in the query string instead of the path), and
// literal non-public addresses plus localhost hostnames are refused at save
// time. Hostnames can only be judged after DNS resolution — that enforcement
// is the dial-time SSRF guard in internal/llm (ssrf.go). The escape hatch
// MENTIS_LLM_ALLOW_PRIVATE_HOSTS=1 (llm.AllowPrivateHosts) lifts the address
// checks for self-hosters with an internal provider gateway, but never the
// structural ones.
func validateBaseURL(field, raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("llm_inferencer: %s must be a valid http(s) URL, got %q", field, raw)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("llm_inferencer: %s must not carry userinfo, a query, or a fragment, got %q", field, raw)
	}
	if llm.AllowPrivateHosts {
		return nil
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return fmt.Errorf("llm_inferencer: %s must not point at localhost (SSRF guard; set MENTIS_LLM_ALLOW_PRIVATE_HOSTS=1 to allow internal providers)", field)
	}
	if ip := net.ParseIP(host); ip != nil && !llm.IsPublicIP(ip) {
		return fmt.Errorf("llm_inferencer: %s points at a non-public address %s (SSRF guard; set MENTIS_LLM_ALLOW_PRIVATE_HOSTS=1 to allow internal providers)", field, ip)
	}
	return nil
}

// ValidateConfig implements notetype.ConfigValidator.
//
// Unknown ids (stale/foreign clients) drop first — see dropUnknownIDs; the
// shapes a user could author still fail loudly with a precise message.
func (p *Plugin) ValidateConfig(payload json.RawMessage) error {
	if len(payload) == 0 {
		return nil
	}
	var cfg Config
	if err := json.Unmarshal(payload, &cfg); err != nil {
		return fmt.Errorf("llm_inferencer: invalid payload: %w", err)
	}
	dropUnknownIDs(&cfg)
	return validateConfig(cfg)
}

func validateConfig(cfg Config) error {
	if !validProvider(cfg.Provider) {
		return fmt.Errorf("llm_inferencer: provider must be one of openrouter/mistral/compatible, got %q", cfg.Provider)
	}
	if cfg.BaseURL != "" {
		if len(cfg.BaseURL) > maxBaseURLLen {
			return fmt.Errorf("llm_inferencer: base_url is too long (max %d)", maxBaseURLLen)
		}
		if err := validateBaseURL("base_url", cfg.BaseURL); err != nil {
			return err
		}
	} else if cfg.Provider == ProviderCompatible {
		return fmt.Errorf("llm_inferencer: base_url is required for the %q provider (no built-in default)", ProviderCompatible)
	}
	if cfg.DefaultTier != "" && !validTier(cfg.DefaultTier) {
		return fmt.Errorf("llm_inferencer: default_tier must be one of big/middle/small/tiny, got %q", cfg.DefaultTier)
	}

	if len(cfg.Tiers) > len(tierNames())+maxModels {
		return fmt.Errorf("llm_inferencer: too many tier entries (%d)", len(cfg.Tiers))
	}
	for tier, tb := range cfg.Tiers {
		if !validTier(tier) {
			return fmt.Errorf("llm_inferencer: unknown tier %q (must be big/middle/small/tiny)", tier)
		}
		model := strings.TrimSpace(tb.Model)
		if model == "" {
			return fmt.Errorf("llm_inferencer: tier %q: model must not be empty (drop the tier instead)", tier)
		}
		if len(model) > maxModelLength {
			return fmt.Errorf("llm_inferencer: tier %q: model is too long (max %d)", tier, maxModelLength)
		}
		if tb.BaseURL != "" {
			if err := validateBaseURL(fmt.Sprintf("tier %q base_url", tier), tb.BaseURL); err != nil {
				return err
			}
		}
	}

	for usage, ub := range cfg.Usages {
		if llm.UsageSpecByID(usage) == nil {
			return fmt.Errorf("llm_inferencer: unknown usage %q — not in the app usage catalog (valid: %s)",
				usage, strings.Join(llm.KnownUsageIDs(), ", "))
		}
		// Exactly one binding mode: tier | model | local | jev.
		modes := 0
		if ub.Local {
			modes++
		}
		if ub.Tier != "" {
			modes++
		}
		if strings.TrimSpace(ub.Model) != "" {
			modes++
		}
		if ub.Jev {
			modes++
		}
		if modes > 1 {
			return fmt.Errorf("llm_inferencer: usage %q: bind exactly one of tier, model, local, or jev — not several", usage)
		}
		switch {
		case ub.Local:
			// explicit pin to the config.toml local LLM — nothing else to check
		case ub.Jev:
			// Jev decision-model binding: only decision usages may bind, and
			// the note must carry a jev block (base_url or model) to resolve
			// against. The key is NOT required at save time (write-only: an
			// empty key keeps a stored one) — ResolveJev requires it.
			if spec := llm.UsageSpecByID(usage); spec == nil || !spec.Decision {
				return fmt.Errorf("llm_inferencer: usage %q: jev bindings are only valid for decision usages (rss_classify)", usage)
			}
			if !jevBlockPresent(cfg.Jev) {
				return fmt.Errorf("llm_inferencer: usage %q: jev binding requires a jev block (base_url or model) on this note", usage)
			}
		case ub.Tier != "":
			if !validTier(ub.Tier) {
				return fmt.Errorf("llm_inferencer: usage %q: unknown tier %q", usage, ub.Tier)
			}
		case strings.TrimSpace(ub.Model) != "":
			if len(ub.Model) > maxModelLength {
				return fmt.Errorf("llm_inferencer: usage %q: model is too long (max %d)", usage, maxModelLength)
			}
		default:
			return fmt.Errorf("llm_inferencer: usage %q: binding must set tier, model, local, or jev", usage)
		}
	}

	// The nested jev block (optional second provider): endpoint and model
	// share the chat block's trust rules — note config is untrusted input.
	if cfg.Jev != nil {
		if len(cfg.Jev.BaseURL) > maxBaseURLLen {
			return fmt.Errorf("llm_inferencer: jev base_url is too long (max %d)", maxBaseURLLen)
		}
		if strings.TrimSpace(cfg.Jev.BaseURL) != "" {
			if err := validateBaseURL("jev base_url", cfg.Jev.BaseURL); err != nil {
				return err
			}
		}
		if len(cfg.Jev.Model) > maxModelLength {
			return fmt.Errorf("llm_inferencer: jev model is too long (max %d)", maxModelLength)
		}
	}
	return nil
}

// jevBlockPresent reports whether a jev block is usable (docs/RSSReader.md
// §15.2): base_url or model set, or a key present/set — empty base_url and
// model fall back to the built-in defaults at resolve time, so a key-only
// block is a real block. An entirely empty block is not.
func jevBlockPresent(j *JevConfig) bool {
	if j == nil {
		return false
	}
	return strings.TrimSpace(j.BaseURL) != "" || strings.TrimSpace(j.Model) != "" ||
		strings.TrimSpace(j.APIKey) != "" || j.APIKeySet
}

// normalize trims values and fills defaults for maps and provider.
func (cfg *Config) normalize() {
	cfg.Provider = strings.TrimSpace(cfg.Provider)
	cfg.BaseURL = strings.TrimSpace(cfg.BaseURL)
	cfg.DefaultTier = strings.TrimSpace(cfg.DefaultTier)
	cfg.APIKey = strings.TrimSpace(cfg.APIKey)
	if cfg.Tiers == nil {
		cfg.Tiers = map[string]TierBinding{}
	}
	if cfg.Usages == nil {
		cfg.Usages = map[string]UsageBinding{}
	}
	if cfg.Jev != nil {
		cfg.Jev.BaseURL = strings.TrimSpace(cfg.Jev.BaseURL)
		cfg.Jev.Model = strings.TrimSpace(cfg.Jev.Model)
		cfg.Jev.APIKey = strings.TrimSpace(cfg.Jev.APIKey)
	}
	for tier, tb := range cfg.Tiers {
		nb := TierBinding{
			Model:   strings.TrimSpace(tb.Model),
			BaseURL: strings.TrimSpace(tb.BaseURL),
		}
		cfg.Tiers[tier] = nb
	}
	for usage, ub := range cfg.Usages {
		nb := UsageBinding{
			Tier:  strings.TrimSpace(ub.Tier),
			Model: strings.TrimSpace(ub.Model),
			Local: ub.Local,
			Jev:   ub.Jev,
		}
		// A binding that trims to nothing (no tier, no model, no local pin,
		// no jev binding) is dead — drop it instead of persisting an empty
		// object.
		if nb.Tier == "" && nb.Model == "" && !nb.Local && !nb.Jev {
			delete(cfg.Usages, usage)
			continue
		}
		cfg.Usages[usage] = nb
	}
}

// dropUnknownIDs removes entries whose ids are SERVER catalog metadata this
// server does not know: usage ids outside internal/llm's catalog and tier
// names outside the four capability tiers. Both validation gates run it —
// a stale client carrying ids this server has never heard of (the "unknown
// usage 1" failure) must never wedge a save. What REMAINS is still strictly
// validated: shapes a real user could author (binding modes, provider,
// endpoints, default tier) fail loudly.
func dropUnknownIDs(cfg *Config) {
	for usage := range cfg.Usages {
		if !llm.KnownUsage(usage) {
			delete(cfg.Usages, usage)
		}
	}
	for tier := range cfg.Tiers {
		if !validTier(tier) {
			delete(cfg.Tiers, tier)
		}
	}
}

// sanitizeConfig makes a foreign payload persistable (SaveConfig only):
// dropUnknownIDs plus canonicalizing what remains — conflicts resolve to a
// single binding (local > jev > tier > model), empty bindings and tiers without
// a model drop, an unknown provider resets to the default, and jev bindings
// without a jev block drop (inert). ValidateConfig stays strict about these
// shapes; SaveConfig is the tolerant last mile so a wedged, unsavable note is
// impossible.
func sanitizeConfig(cfg *Config) {
	dropUnknownIDs(cfg)
	if cfg.Jev != nil {
		cfg.Jev.BaseURL = strings.TrimSpace(cfg.Jev.BaseURL)
		cfg.Jev.Model = strings.TrimSpace(cfg.Jev.Model)
		cfg.Jev.APIKey = strings.TrimSpace(cfg.Jev.APIKey)
	}
	for usage, ub := range cfg.Usages {
		switch {
		case ub.Local:
			cfg.Usages[usage] = UsageBinding{Local: true}
		case ub.Jev:
			// A jev binding without a jev block (or on a non-decision usage)
			// is inert — drop it rather than persist an unsavable shape.
			spec := llm.UsageSpecByID(usage)
			if spec == nil || !spec.Decision || !jevBlockPresent(cfg.Jev) {
				delete(cfg.Usages, usage)
				continue
			}
			cfg.Usages[usage] = UsageBinding{Jev: true}
		case ub.Tier != "":
			cfg.Usages[usage] = UsageBinding{Tier: strings.TrimSpace(ub.Tier)}
		case strings.TrimSpace(ub.Model) != "":
			cfg.Usages[usage] = UsageBinding{Model: strings.TrimSpace(ub.Model)}
		default:
			delete(cfg.Usages, usage) // nothing meaningful to keep
		}
	}
	for tier, tb := range cfg.Tiers {
		if strings.TrimSpace(tb.Model) == "" {
			delete(cfg.Tiers, tier)
		}
	}
	if !validTier(cfg.DefaultTier) {
		cfg.DefaultTier = ""
	}
	if !validProvider(cfg.Provider) {
		cfg.Provider = ProviderOpenRouter
	}
}

// SaveConfig implements notetype.ConfigSaver.
//
// Write-only API key semantics: the payload's api_key only ever REPLACES the
// stored key — an empty value keeps the existing one (so config round-trips
// from the UI never wipe it); removal is done via the clear_api_key action.
// The nested jev block follows the same rule for its own key (clear_jev_key
// removes it): a payload WITHOUT a jev object preserves the stored block
// untouched (old clients that don't know jev must not wipe it); a payload
// WITH a jev object replaces base_url/model (empty = built-in default at
// resolve time) and keeps the stored key unless a non-empty one is sent.
func (p *Plugin) SaveConfig(ctx context.Context, tx *sql.Tx, userID int, noteID int64, config json.RawMessage) error {
	cfg := defaultConfig()
	jevProvided := false
	if len(config) > 0 {
		if err := json.Unmarshal(config, &cfg); err != nil {
			return fmt.Errorf("llm_inferencer: unmarshal payload: %w", err)
		}
		jevProvided = cfg.Jev != nil
		// Tolerate ids this server doesn't know (see sanitizeConfig), then
		// validate what remains and normalize (trim/default maps).
		sanitizeConfig(&cfg)
		if err := validateConfig(cfg); err != nil {
			return err
		}
		cfg.normalize()
	}

	// Preserve the stored keys when the payload sends empty/masked ones.
	var storedKey, storedJevKey, storedJevBaseURL, storedJevModel string
	err := tx.QueryRow(
		`SELECT api_key, jev_base_url, jev_model, jev_api_key FROM ct_llm_inferencer_config WHERE note_id = ?`, noteID,
	).Scan(&storedKey, &storedJevBaseURL, &storedJevModel, &storedJevKey)
	if err != nil && err != sql.ErrNoRows {
		return fmt.Errorf("llm_inferencer: load stored keys: %w", err)
	}
	if cfg.APIKey != "" {
		storedKey = cfg.APIKey
	}
	jevBaseURL, jevModel, jevKey := storedJevBaseURL, storedJevModel, storedJevKey
	if jevProvided && cfg.Jev != nil {
		jevBaseURL = cfg.Jev.BaseURL
		jevModel = cfg.Jev.Model
		if cfg.Jev.APIKey != "" {
			jevKey = cfg.Jev.APIKey
		}
	}

	usagesJSON, err := json.Marshal(cfg.Usages)
	if err != nil || len(usagesJSON) == 0 {
		usagesJSON = []byte("{}")
	}

	if _, err := tx.Exec(`DELETE FROM ct_llm_inferencer_config WHERE note_id = ?`, noteID); err != nil {
		return fmt.Errorf("llm_inferencer: delete config: %w", err)
	}
	if _, err := tx.Exec(
		`INSERT INTO ct_llm_inferencer_config (note_id, provider, base_url, api_key, default_tier, usages_json,
			jev_base_url, jev_model, jev_api_key)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		noteID, cfg.Provider, cfg.BaseURL, storedKey, cfg.DefaultTier, string(usagesJSON),
		jevBaseURL, jevModel, jevKey,
	); err != nil {
		return fmt.Errorf("llm_inferencer: insert config: %w", err)
	}

	// Tiers: plain delete + insert (no metadata to preserve).
	if _, err := tx.Exec(`DELETE FROM ct_llm_inferencer_tiers WHERE note_id = ?`, noteID); err != nil {
		return fmt.Errorf("llm_inferencer: delete tiers: %w", err)
	}
	for _, tier := range tierNames() {
		tb, ok := cfg.Tiers[tier]
		if !ok {
			continue
		}
		if _, err := tx.Exec(
			`INSERT INTO ct_llm_inferencer_tiers (note_id, tier, model, base_url) VALUES (?, ?, ?, ?)`,
			noteID, tier, tb.Model, tb.BaseURL,
		); err != nil {
			return fmt.Errorf("llm_inferencer: insert tier %q: %w", tier, err)
		}
	}
	return nil
}

// LoadConfig implements notetype.ConfigLoader.
//
// The API key is WRITE-ONLY: it is never returned. api_key is always ""
// and api_key_set reports whether a key is stored. The same holds for the
// nested jev block's key (jev.api_key / jev.api_key_set); the block itself
// (base_url/model) round-trips like the rest of the config and is omitted
// entirely when nothing is stored.
func (p *Plugin) LoadConfig(ctx context.Context, db *sql.DB, userID int, noteID int64) (json.RawMessage, error) {
	cfg := defaultConfig()
	var usagesJSON string
	var keySet, jevKeySet bool
	var jevBaseURL, jevModel string
	err := db.QueryRow(
		`SELECT provider, base_url, default_tier, usages_json, api_key != '',
		        jev_base_url, jev_model, jev_api_key != ''
		 FROM ct_llm_inferencer_config WHERE note_id = ?`,
		noteID,
	).Scan(&cfg.Provider, &cfg.BaseURL, &cfg.DefaultTier, &usagesJSON, &keySet, &jevBaseURL, &jevModel, &jevKeySet)
	if err == sql.ErrNoRows {
		return defaultConfigJSON(), nil
	} else if err != nil {
		return nil, fmt.Errorf("llm_inferencer: load config: %w", err)
	}

	if usagesJSON != "" {
		if err := json.Unmarshal([]byte(usagesJSON), &cfg.Usages); err != nil {
			return nil, fmt.Errorf("llm_inferencer: unmarshal usages: %w", err)
		}
	}
	if jevBaseURL != "" || jevModel != "" || jevKeySet {
		cfg.Jev = &JevConfig{BaseURL: jevBaseURL, Model: jevModel, APIKeySet: jevKeySet}
	}

	rows, err := db.Query(`SELECT tier, model, base_url FROM ct_llm_inferencer_tiers WHERE note_id = ?`, noteID)
	if err != nil {
		return nil, fmt.Errorf("llm_inferencer: load tiers: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var tier, model, baseURL string
		if err := rows.Scan(&tier, &model, &baseURL); err != nil {
			return nil, fmt.Errorf("llm_inferencer: scan tier: %w", err)
		}
		if validTier(tier) {
			cfg.Tiers[tier] = TierBinding{Model: model, BaseURL: baseURL}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("llm_inferencer: iterate tiers: %w", err)
	}

	cfg.APIKey = "" // write-only: never returned
	cfg.APIKeySet = keySet
	out, err := json.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("llm_inferencer: marshal config: %w", err)
	}
	return out, nil
}

// storedAPIKey returns the persisted key for a note (server-side only — this
// is the one place the key feeds into client construction) and whether one
// is stored.
func storedAPIKey(db *sql.DB, noteID int64) (string, bool, error) {
	var key string
	err := db.QueryRow(`SELECT api_key FROM ct_llm_inferencer_config WHERE note_id = ?`, noteID).Scan(&key)
	if err == sql.ErrNoRows {
		return "", false, nil
	} else if err != nil {
		return "", false, fmt.Errorf("llm_inferencer: load api key: %w", err)
	}
	return key, key != "", nil
}

var _ notetype.ConfigValidator = (*Plugin)(nil)
var _ notetype.ConfigSaver = (*Plugin)(nil)
var _ notetype.ConfigLoader = (*Plugin)(nil)
