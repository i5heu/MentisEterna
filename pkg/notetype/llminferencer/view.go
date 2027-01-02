package llminferencer

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/i5heu/MentisEterna/internal/llm"
)

// BindingView is the effective binding of a usage on this note.
type BindingView struct {
	Tier  string `json:"tier,omitempty"` // "" for direct model bindings
	Model string `json:"model"`
}

// JevView is the note's nested jev block status (docs/RSSReader.md §15.2):
// a second provider living next to the chat provider. BaseURL/Model are the
// RAW stored values (empty = the built-in default applies at resolve time);
// the key never appears (KeySet only).
type JevView struct {
	Configured     bool   `json:"configured"`      // a jev block is stored (any column set)
	KeySet         bool   `json:"key_set"`         // a jev API key is stored
	BaseURL        string `json:"base_url"`        // raw stored value ("" = default)
	Model          string `json:"model"`           // raw stored value ("" = default)
	DefaultBaseURL string `json:"default_base_url"` // built-in default endpoint
	DefaultModel   string `json:"default_model"`   // built-in default model
}

// SystemDefaultView is what the app's system configuration (config.toml
// feature/tier system — the LOCAL LLM) serves for a usage when no
// llm_inferencer binding overrides it.
type SystemDefaultView struct {
	Tier    string `json:"tier,omitempty"` // smart/medium/small/tiny (config.toml tier)
	Model   string `json:"model"`
	BaseURL string `json:"base_url,omitempty"`
}

// UsageView is the view's per-usage entry: the catalog entry, the system
// config default for the usage, and this note's effective binding for it
// (nil binding + Local=false + Jev=false = not mapped here → system default
// applies).
type UsageView struct {
	ID          string       `json:"id"`
	Label       string       `json:"label"`
	Description string       `json:"description"`
	Wired       bool         `json:"wired"`    // routed through inferencer notes yet?
	Decision    bool         `json:"decision"` // judgeable by the Jev decision model (jev bindings allowed)
	Binding     *BindingView `json:"binding,omitempty"`
	// Local: this note explicitly pins the usage to the local LLM
	// (config.toml) with a {local: true} binding — it overrides the note's
	// default_tier; SystemDefault shows what it resolves to.
	Local bool `json:"local,omitempty"`
	// Jev: this note binds the usage to its nested jev block with a
	// {jev: true} binding (decision usages only) — chat resolution ignores
	// it; Binding then shows the jev model.
	Jev bool `json:"jev,omitempty"`
	// ViaDefault: no explicit binding, but the note's default_tier serves
	// the usage (Binding then shows that tier/model).
	ViaDefault bool `json:"via_default,omitempty"`
	// SystemDefault is what config.toml serves for this usage — the
	// built-in default shown next to every mapping (and the fallback for
	// every unmapped usage).
	SystemDefault SystemDefaultView `json:"system_default"`
	// Incomplete reports an explicit binding that yields no concrete model
	// (e.g. bound to a tier with no model configured).
	Incomplete bool `json:"incomplete,omitempty"`
}

// TierView is one configured tier of the note.
type TierView struct {
	Tier    string `json:"tier"` // big|middle|small|tiny
	Model   string `json:"model"`
	BaseURL string `json:"base_url,omitempty"`
}

// View is the computed view data for an llm_inferencer note. It never
// contains the API key (api_key_set only).
type View struct {
	Provider       string      `json:"provider"`
	ProviderLabel  string      `json:"provider_label"`
	BaseURL        string      `json:"base_url"`
	DefaultBaseURL string      `json:"default_base_url,omitempty"` // built-in provider default
	APIKeySet      bool        `json:"api_key_set"`
	DefaultTier    string      `json:"default_tier"`
	Tiers          []TierView  `json:"tiers"`
	Usages         []UsageView `json:"usages"`
	// Jev is the nested jev block status (the second provider living next
	// to the chat provider). Always present so the UI can render the
	// section; Configured=false when nothing is stored.
	Jev *JevView `json:"jev"`
	// Stats aggregates the app's LLM call ledger: what feature burned
	// which tokens where (remote provider vs the local config.toml
	// system) — see stats.go. Nil only without a database.
	Stats    *StatsView `json:"stats,omitempty"`
	Warnings []string   `json:"warnings,omitempty"`
}

// BuildView implements notetype.ViewBuilder.
func (p *Plugin) BuildView(ctx context.Context, db *sql.DB, userID int, noteID int64) (any, error) {
	if db == nil {
		return View{
			Provider:      ProviderOpenRouter,
			ProviderLabel: providerLabel(ProviderOpenRouter),
			Tiers:         []TierView{},
			Usages:        usageViews(nil, nil, nil, ""),
			Jev:           defaultJevView(),
		}, nil
	}

	row, ok, err := loadInferencerRow(db, noteID)
	if err != nil {
		return nil, err
	}
	if !ok {
		view := View{
			Provider:       ProviderOpenRouter,
			ProviderLabel:  providerLabel(ProviderOpenRouter),
			DefaultBaseURL: providerDefaultBaseURL[ProviderOpenRouter],
			Tiers:          []TierView{},
			Usages:         usageViews(nil, nil, nil, ""),
			Jev:            defaultJevView(),
		}
		// The call ledger is app-wide — it exists even before this note
		// has a config row.
		stats, serr := loadStatsView(db)
		if serr != nil {
			view.Warnings = append(view.Warnings, fmt.Sprintf("statistics unavailable: %v", serr))
			stats = emptyStatsView()
		}
		view.Stats = stats
		return view, nil
	}

	var warnings []string

	// The note type is a singleton; more than one can only come from a
	// database created before the uniqueness rule. Surface it loudly —
	// resolution uses the lowest note id.
	if n, err := countInferencerNotes(db); err == nil && n > 1 {
		warnings = append(warnings, fmt.Sprintf(
			"%d llm_inferencer notes exist — the note type is limited to one per app; the lowest note id currently governs, delete the extras", n))
	}

	if row.DefaultTier != "" && !validTier(row.DefaultTier) {
		warnings = append(warnings, fmt.Sprintf("default_tier %q is not one of big/middle/small/tiny", row.DefaultTier))
	}

	// Tiers in capability order.
	tiers := make([]TierView, 0, len(tierNames()))
	for _, tier := range tierNames() {
		tb, has := row.Tiers[tier]
		if !has {
			continue
		}
		model := strings.TrimSpace(tb.Model)
		if model == "" {
			warnings = append(warnings, fmt.Sprintf("tier %q has no model configured", tier))
		} else if tb.BaseURL != "" {
			if err := validateBaseURL(fmt.Sprintf("tier %q base_url", tier), tb.BaseURL); err != nil {
				warnings = append(warnings, err.Error())
			}
		}
		tiers = append(tiers, TierView{Tier: tier, Model: model, BaseURL: strings.TrimSpace(tb.BaseURL)})
	}

	// A note-level endpoint override is worth surfacing (providers have
	// well-known defaults; overriding them is a deliberate act).
	if strings.TrimSpace(row.BaseURL) != "" && row.Provider != ProviderCompatible {
		if def := providerDefaultBaseURL[row.Provider]; def != "" && row.BaseURL != def {
			warnings = append(warnings, "base_url overrides the provider default endpoint")
		}
	}

	stats, serr := loadStatsView(db)
	if serr != nil {
		warnings = append(warnings, fmt.Sprintf("statistics unavailable: %v", serr))
		stats = emptyStatsView()
	}

	// Inert jev bindings are worth surfacing: the binding exists but no key
	// is stored, so resolution falls back to the chat-LLM path.
	for usage, ub := range row.Usages {
		if ub.Jev && row.JevKey == "" {
			warnings = append(warnings, fmt.Sprintf(
				"usage %q is bound to jev but no jev API key is stored — the binding is inert until a key is set", usage))
		}
	}

	return View{
		Provider:       row.Provider,
		ProviderLabel:  providerLabel(row.Provider),
		BaseURL:        strings.TrimSpace(row.BaseURL),
		DefaultBaseURL: providerDefaultBaseURL[row.Provider],
		APIKeySet:      row.Key != "",
		DefaultTier:    row.DefaultTier,
		Tiers:          tiers,
		Usages:         usageViews(row.Usages, row.Tiers, &warnings, effectiveJevModel(row)),
		Jev:            jevViewOf(row),
		Stats:          stats,
		Warnings:       warnings,
	}, nil
}

// defaultJevView renders the jev block status with nothing stored (the
// built-in defaults still show so the UI can offer them as placeholders).
func defaultJevView() *JevView {
	return &JevView{DefaultBaseURL: DefaultJevBaseURL, DefaultModel: DefaultJevModel}
}

// jevViewOf renders the stored jev block status of a config row.
func jevViewOf(row *inferencerRow) *JevView {
	v := defaultJevView()
	if row.jevBlockStored() {
		v.Configured = true
		v.KeySet = row.JevKey != ""
		v.BaseURL = row.JevBaseURL
		v.Model = row.JevModel
	}
	return v
}

// effectiveJevModel returns the model jev resolution would use for the row
// (default-filled) — for display next to jev-bound usages.
func effectiveJevModel(row *inferencerRow) string {
	m := strings.TrimSpace(row.JevModel)
	if m == "" {
		m = DefaultJevModel
	}
	return m
}

// usageViews builds the per-usage view entries from the usage catalog plus
// this note's raw binding maps, collecting incomplete-binding warnings into
// the warnings slice. Every entry carries the config.toml system default
// for the usage (the fallback and the {local: true} target). jevModel is the
// effective jev model for display next to {jev: true} bindings ("" when the
// note has no config row — the built-in default is shown then).
func usageViews(usages map[string]UsageBinding, tiers map[string]TierBinding, warnings *[]string, jevModel string) []UsageView {
	var checks *inferencerRow
	if usages != nil || tiers != nil {
		checks = &inferencerRow{Usages: usages, Tiers: tiers}
	}

	specs := llm.UsageSpecs()
	out := make([]UsageView, 0, len(specs))
	for _, spec := range specs {
		uv := UsageView{ID: spec.ID, Label: spec.Label, Description: spec.Description, Wired: spec.Wired, Decision: spec.Decision}
		if sd, ok := llm.UsageSystemDefault(spec.ID); ok {
			uv.SystemDefault = SystemDefaultView{Tier: sd.Tier, Model: sd.Model, BaseURL: sd.BaseURL}
		}
		ub, has := usages[spec.ID]
		if has {
			if ub.Local {
				// Explicit pin to the local LLM (config.toml).
				uv.Local = true
			} else if ub.Jev {
				// Bound to the note's nested jev block (decision usages
				// only — validation enforces it). Chat resolution ignores
				// the binding; the Jev drain resolves it via ResolveJev.
				uv.Jev = true
				m := jevModel
				if m == "" {
					m = DefaultJevModel
				}
				uv.Binding = &BindingView{Model: m}
			} else {
				var b *binding
				if checks != nil {
					b = checks.bindsUsage(spec.ID)
				}
				if b != nil && !b.Local && b.Model != "" {
					uv.Binding = &BindingView{Tier: b.Tier, Model: b.Model}
				} else {
					// Explicit binding that yields no concrete model.
					uv.Incomplete = true
					model := strings.TrimSpace(ub.Model)
					if b != nil && b.Model != "" {
						model = b.Model
					}
					if ub.Tier != "" || model != "" {
						uv.Binding = &BindingView{Tier: ub.Tier, Model: model}
					}
					if warnings != nil {
						*warnings = append(*warnings, fmt.Sprintf(
							"usage %q is bound but yields no model (tier without a configured model?)", spec.ID))
					}
				}
			}
		} else if checks != nil {
			// No explicit binding: the note's default_tier may still serve
			// the usage — surface it as the effective binding.
			if b := checks.bindsUsage(spec.ID); b != nil && !b.Local {
				uv.Binding = &BindingView{Tier: b.Tier, Model: b.Model}
				uv.ViaDefault = true
			}
		}
		out = append(out, uv)
	}
	return out
}

// countInferencerNotes returns how many llm_inferencer notes exist (used to
// warn about pre-uniqueness databases; the type is a singleton).
func countInferencerNotes(db *sql.DB) (int, error) {
	var n int
	err := db.QueryRow(`SELECT COUNT(*) FROM notes WHERE type = 'llm_inferencer'`).Scan(&n)
	return n, err
}
