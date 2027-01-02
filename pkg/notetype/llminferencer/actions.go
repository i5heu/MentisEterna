package llminferencer

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/i5heu/MentisEterna/internal/llm"
	"github.com/i5heu/MentisEterna/pkg/notetype"
)

// TestResult is the outcome of the test action (one tiny chat completion).
type TestResult struct {
	OK        bool   `json:"ok"`
	Error     string `json:"error,omitempty"`
	Provider  string `json:"provider"`
	Model     string `json:"model"`
	BaseURL   string `json:"base_url,omitempty"`
	LatencyMS int64  `json:"latency_ms"`
	Reply     string `json:"reply,omitempty"`
}

// ModelEntry is one provider model from the list_models action.
type ModelEntry struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// HandleAction implements notetype.ActionHandler.
func (p *Plugin) HandleAction(ctx context.Context, db *sql.DB, userID int, noteID int64, actionID string, params json.RawMessage) (any, error) {
	switch actionID {
	case "test":
		return p.actionTest(ctx, db, noteID, params)
	case "list_models":
		return p.actionListModels(ctx, db, noteID)
	case "clear_api_key":
		return p.actionClearAPIKey(ctx, db, noteID)
	case "clear_jev_key":
		return p.actionClearJevKey(ctx, db, noteID)
	case "clear_stats":
		return p.actionClearStats(ctx, db)
	default:
		return nil, notetype.ErrUnknownAction
	}
}

// actionTest sends one minimal chat completion through the exact production
// client the resolver would hand out (same transport, auth, and retries).
// With {"jev": true} it instead sends one tiny noul question through the
// note's nested jev block (the Jev decision model — docs/RSSReader.md §15.2)
// and reports the answering versioned model + probability.
func (p *Plugin) actionTest(ctx context.Context, db *sql.DB, noteID int64, params json.RawMessage) (any, error) {
	if db == nil {
		return nil, &notetype.BadRequestError{Message: "llm_inferencer: test requires a database"}
	}
	var pr struct {
		Tier  string `json:"tier"`
		Model string `json:"model"`
		Jev   bool   `json:"jev"`
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &pr); err != nil {
			return nil, &notetype.BadRequestError{Message: fmt.Sprintf("llm_inferencer: invalid params: %v", err)}
		}
	}
	if pr.Jev {
		return p.actionTestJev(ctx, db, noteID)
	}
	pr.Tier = strings.TrimSpace(pr.Tier)
	pr.Model = strings.TrimSpace(pr.Model)
	if pr.Tier != "" && !validTier(pr.Tier) {
		return nil, &notetype.BadRequestError{Message: fmt.Sprintf("llm_inferencer: unknown tier %q (big/middle/small/tiny)", pr.Tier)}
	}
	if pr.Tier != "" && pr.Model != "" {
		return nil, &notetype.BadRequestError{Message: "llm_inferencer: pass tier or model, not both"}
	}

	row, ok, err := loadInferencerRow(db, noteID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, &notetype.BadRequestError{Message: "llm_inferencer: save the note's config first"}
	}

	// Resolve what to test: explicit model > explicit tier > default tier.
	tier := pr.Tier
	model := pr.Model
	if tier == "" && model == "" {
		if validTier(row.DefaultTier) {
			tier = row.DefaultTier
		} else {
			return nil, &notetype.BadRequestError{Message: "llm_inferencer: provide tier or model (this note has no default tier)"}
		}
	}
	if tier != "" {
		tb, has := row.Tiers[tier]
		if !has || strings.TrimSpace(tb.Model) == "" {
			return nil, &notetype.BadRequestError{Message: fmt.Sprintf("llm_inferencer: tier %q has no model configured", tier)}
		}
		model = strings.TrimSpace(tb.Model)
	}
	if model == "" {
		return nil, &notetype.BadRequestError{Message: "llm_inferencer: no model to test"}
	}

	baseURL, err := row.effectiveBaseURL(tier)
	if err != nil {
		return nil, &notetype.BadRequestError{Message: err.Error()}
	}

	// The production client: same transport, auth header, and retry policy
	// ResolveChat hands to consumers — including the SSRF guard, since the
	// base URL comes from note config. Tagged as a connection test so its
	// (real, billable) provider calls show up in the ledger's statistics.
	client := llm.NewGuardedChatClientWithKey(baseURL, model, row.Key).
		TagUsage(statsUsageTest, SourceNote, row.Provider)
	client.SetCallStatsRecorder(NewCallStatsRecorder(db))
	start := time.Now()
	reply, err := client.Complete([]llm.ChatMessage{{Role: "user", Content: "Reply with the single word: OK"}})
	res := TestResult{
		OK:        err == nil,
		Provider:  row.Provider,
		Model:     model,
		BaseURL:   baseURL,
		LatencyMS: time.Since(start).Milliseconds(),
	}
	if err != nil {
		res.Error = trimForJSON(err.Error(), 500)
	} else {
		res.Reply = trimForJSON(reply, 500)
	}
	return res, nil
}

// actionListModels fetches the provider's model catalog (for the pickers).
// Both OpenRouter and Mistral expose OpenAI-compatible GET /v1/models.
func (p *Plugin) actionListModels(ctx context.Context, db *sql.DB, noteID int64) (any, error) {
	if db == nil {
		return nil, &notetype.BadRequestError{Message: "llm_inferencer: list_models requires a database"}
	}
	row, ok, err := loadInferencerRow(db, noteID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, &notetype.BadRequestError{Message: "llm_inferencer: save the note's config first"}
	}
	baseURL, err := row.effectiveBaseURL("")
	if err != nil {
		return nil, &notetype.BadRequestError{Message: err.Error()}
	}

	models, total, err := fetchProviderModels(baseURL, row.Key)
	if err != nil {
		return nil, &notetype.BadRequestError{Message: fmt.Sprintf("llm_inferencer: list models: %v", err)}
	}
	return map[string]any{
		"provider":  row.Provider,
		"base_url":  baseURL,
		"models":    models,
		"total":     total,
		"truncated": total > len(models),
	}, nil
}

// actionClearAPIKey wipes the stored API key (the write-only complement).
func (p *Plugin) actionClearAPIKey(ctx context.Context, db *sql.DB, noteID int64) (any, error) {
	if db == nil {
		return nil, &notetype.BadRequestError{Message: "llm_inferencer: clear_api_key requires a database"}
	}
	if _, err := db.Exec(`UPDATE ct_llm_inferencer_config SET api_key = '' WHERE note_id = ?`, noteID); err != nil {
		return nil, fmt.Errorf("llm_inferencer: clear api key: %w", err)
	}
	return map[string]any{"cleared": true, "api_key_set": false}, nil
}

// actionTestJev is the test action's Jev arm: one tiny noul question through
// the note's nested jev block — the same guarded client ResolveJev hands to
// consumers (SSRF guard included; the base URL is note-sourced). The answer
// reports the VERSIONED model that answered plus the noul probability.
func (p *Plugin) actionTestJev(ctx context.Context, db *sql.DB, noteID int64) (any, error) {
	row, ok, err := loadInferencerRow(db, noteID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, &notetype.BadRequestError{Message: "llm_inferencer: save the note's config first"}
	}
	if !row.jevBlockStored() {
		return nil, &notetype.BadRequestError{Message: "llm_inferencer: no jev block configured (set base_url/model in the Jev section)"}
	}
	if row.JevKey == "" {
		return nil, &notetype.BadRequestError{Message: "llm_inferencer: no jev API key stored (set it in the Jev section — an empty key on save keeps a stored one)"}
	}
	baseURL := strings.TrimSpace(row.JevBaseURL)
	if baseURL == "" {
		baseURL = DefaultJevBaseURL
	}
	model := strings.TrimSpace(row.JevModel)
	if model == "" {
		model = DefaultJevModel
	}
	client := llm.NewGuardedJevClientWithKey(baseURL, model, row.JevKey).
		TagUsage(statsUsageTest, llm.ChatSourceJev, "jev")
	client.SetCallStatsRecorder(NewCallStatsRecorder(db))
	start := time.Now()
	resp, err := client.Decide(ctx, "connection test",
		map[string]llm.JevQuestion{
			"ping": llm.JevNoul("What is the probability that this connection test succeeds?"),
		})
	res := map[string]any{
		"ok":         err == nil,
		"provider":   "jev",
		"model":      model,
		"base_url":   baseURL,
		"latency_ms": time.Since(start).Milliseconds(),
	}
	if err != nil {
		res["error"] = trimForJSON(err.Error(), 500)
		return res, nil
	}
	if resp.Model != "" {
		res["model"] = resp.Model // the versioned model that answered
	}
	if ans, ok2 := resp.Answers["ping"]; ok2 && ans.Noul != nil {
		res["probability"] = *ans.Noul
	}
	return res, nil
}

// actionClearJevKey wipes the stored jev API key (the write-only complement
// of the nested jev block's key; base_url/model stay).
func (p *Plugin) actionClearJevKey(ctx context.Context, db *sql.DB, noteID int64) (any, error) {
	if db == nil {
		return nil, &notetype.BadRequestError{Message: "llm_inferencer: clear_jev_key requires a database"}
	}
	if _, err := db.Exec(`UPDATE ct_llm_inferencer_config SET jev_api_key = '' WHERE note_id = ?`, noteID); err != nil {
		return nil, fmt.Errorf("llm_inferencer: clear jev api key: %w", err)
	}
	return map[string]any{"cleared": true, "jev_api_key_set": false}, nil
}

// actionClearStats wipes the LLM call ledger (the clear_stats action).
func (p *Plugin) actionClearStats(ctx context.Context, db *sql.DB) (any, error) {
	if db == nil {
		return nil, &notetype.BadRequestError{Message: "llm_inferencer: clear_stats requires a database"}
	}
	if err := clearStats(db); err != nil {
		return nil, err
	}
	return map[string]any{"cleared": true}, nil
}

// --- provider HTTP helpers ---

// fetchProviderModels GETs the OpenAI-compatible /v1/models catalog
// (OpenRouter: https://openrouter.ai/api/v1/models, Mistral:
// https://api.mistral.ai/v1/models). The result is capped at 500 entries;
// total reports the uncapped count.
func fetchProviderModels(baseURL, key string) ([]ModelEntry, int, error) {
	url := llm.OpenAIEndpoint(baseURL, "models")
	// The base URL comes from note config (untrusted input): dial through
	// the SSRF guard like the chat clients do, with the TLS policy scoped to
	// this endpoint (not the local backend's).
	client := llm.NewGuardedHTTPClientFor(baseURL, 15*time.Second)
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, 0, err
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// The URL is part of the error: endpoint 404s are base-URL
		// mismatches, and the called URL is the first thing to check.
		return nil, 0, fmt.Errorf("%s: %d: %s", url, resp.StatusCode, trimForJSON(string(body), 300))
	}
	var out struct {
		Data []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, 0, fmt.Errorf("decode response: %w", err)
	}
	entries := make([]ModelEntry, 0, len(out.Data))
	for _, m := range out.Data {
		if strings.TrimSpace(m.ID) == "" {
			continue
		}
		entries = append(entries, ModelEntry{ID: m.ID, Name: m.Name})
	}
	total := len(entries)
	const cap = 500
	if len(entries) > cap {
		entries = entries[:cap]
	}
	return entries, total, nil
}

// trimForJSON bounds a string for action/API responses.
func trimForJSON(s string, max int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > max {
		return string([]rune(s)[:max]) + "…"
	}
	return s
}

var _ notetype.ActionHandler = (*Plugin)(nil)
