package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// --- Jev decision-model client (TypeSafe AI "System One") ---
//
// Jev is not a chat model: it takes a state plus typed questions and returns
// calibrated probabilities — no generated text (design: docs/RSSReader.md
// §15). One call evaluates all questions in parallel against one read of the
// state:
//
//	POST {base}/v1/systemone
//	{"model": "jev-1.16.0", "state": ..., "questions": {"<id>": {
//	  "type": "noul"|"score"|"choice", "instructions": "...", "criteria": ...}}}
//
// Answer shapes: noul → {noul: p} (no confidence); score → {score: expected
// level index, legend, probabilities, confidence}; choice → {choice: argmax,
// probabilities, confidence}. The response echoes the VERSIONED model that
// answered and carries usage.input_tokens (the sole billing basis).
//
// JevClient deliberately does NOT implement backendLeaseClient: it targets an
// external hosted API, so the LocalAI idle-stop machinery never applies
// (BeginBackendUse returns a no-op for it).

// JevQuestion is one typed decision question. Criteria depends on Type:
// noul → nil (or a {true,false} label map); score → []string of 2–10 ordered
// levels; choice → map of ≤255 option id → description.
type JevQuestion struct {
	Type         string `json:"type"`
	Instructions string `json:"instructions"`
	Criteria     any    `json:"criteria,omitempty"`
}

// JevNoul builds a yes/no question (answer: one probability 0..1).
func JevNoul(instructions string) JevQuestion {
	return JevQuestion{Type: "noul", Instructions: instructions}
}

// JevScore builds an ordered-levels question (2–10 levels).
func JevScore(instructions string, levels []string) JevQuestion {
	return JevQuestion{Type: "score", Instructions: instructions, Criteria: levels}
}

// JevChoice builds an option question (option id → description).
func JevChoice(instructions string, options map[string]string) JevQuestion {
	return JevQuestion{Type: "choice", Instructions: instructions, Criteria: options}
}

// JevAnswer is one question's answer. Pointer fields distinguish "absent"
// from zero values across the three answer shapes.
type JevAnswer struct {
	Type          string             `json:"type"`
	Noul          *float64           `json:"noul,omitempty"`
	Score         *float64           `json:"score,omitempty"`
	Choice        string             `json:"choice,omitempty"`
	Legend        map[string]string  `json:"legend,omitempty"`
	Probabilities map[string]float64 `json:"probabilities,omitempty"`
	Confidence    *float64           `json:"confidence,omitempty"`
}

// JevUsage is the token accounting block; input_tokens is the sole billing
// basis (output tokens are free).
type JevUsage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

// JevResponse is one systemone response. Model echoes the VERSIONED model
// that answered (even when an alias was requested) — log/record that one.
type JevResponse struct {
	Model   string               `json:"model"`
	Answers map[string]JevAnswer `json:"answers"`
	Usage   JevUsage             `json:"usage"`
}

// jevRequest is the systemone request body.
type jevRequest struct {
	Model     string                 `json:"model"`
	State     any                    `json:"state"`
	Questions map[string]JevQuestion `json:"questions"`
}

// JevClient is a client for the Jev decision model. Telemetry tags mirror
// ChatClient (see stats.go); every call reports to this client's recorder
// with its routing source (ChatSourceJev for note-bound clients).
type JevClient struct {
	BaseURL string
	Model   string
	APIKey  string

	Usage    string
	Source   string
	Provider string

	callStatsEmitter
	http *http.Client

	// ssrfGuarded reports whether this client's dials pass the SSRF guard
	// (note-sourced base URLs; see ssrf.go).
	ssrfGuarded bool
}

// NewGuardedJevClientWithKey creates a Jev client for a base URL taken from
// note config (the llm_inferencer note's jev block): every dial goes through
// the SSRF guard (see ssrf.go). Jev retries are implemented in Decide itself
// (429/529 backoff per the API guidance), so the transport is the plain
// guarded base transport without the chat retry throttle — the same
// rationale as the batch client.
func NewGuardedJevClientWithKey(baseURL, model, apiKey string) *JevClient {
	return &JevClient{
		BaseURL: baseURL,
		Model:   model,
		APIKey:  apiKey,
		http: &http.Client{
			Transport: newGuardedBaseTransportFor(baseURL),
			Timeout:   llmRequestTimeout(),
		},
		ssrfGuarded: true,
	}
}

// TagUsage sets the telemetry tags (see stats.go) and returns the client.
func (c *JevClient) TagUsage(usage, source, provider string) *JevClient {
	c.Usage = usage
	c.Source = source
	c.Provider = provider
	return c
}

const (
	// jevMaxAttempts bounds one Decide call: the initial attempt plus
	// retries for 429/529 only.
	jevMaxAttempts = 4
	// jevMaxResponseBytes caps the response body read (answers are small;
	// the cap bounds a hostile endpoint).
	jevMaxResponseBytes = 8 << 20
	// jevMaxRetryAfter caps a server-sent Retry-After wait so a hostile
	// endpoint cannot park a worker (the caller's ctx bounds the total).
	jevMaxRetryAfter = 30 * time.Second
)

// jevRetryBaseDelay is the first backoff step (the API guidance is
// 1s → 2s → 4s + jitter); a var so tests can shrink it.
var jevRetryBaseDelay = time.Second

// jevRetryableError marks a failure that Decide may retry (429/529),
// carrying an optional Retry-After hint.
type jevRetryableError struct {
	err        error
	retryAfter time.Duration
}

func (e *jevRetryableError) Error() string { return e.err.Error() }
func (e *jevRetryableError) Unwrap() error { return e.err }

// Decide sends one systemone request (state + questions) and returns the
// calibrated answers. 429/529 are retried with exponential backoff +
// jitter (honoring Retry-After on 429); every other failure — including
// network errors and non-retryable statuses — returns immediately (the
// caller's per-item error handling re-queues on the next refresh). Every
// call, success or failure, reports to this client's call-stats recorder.
func (c *JevClient) Decide(ctx context.Context, state any, questions map[string]JevQuestion) (*JevResponse, error) {
	start := time.Now()
	resp, err := c.doDecide(ctx, state, questions)
	stats := CallStats{
		Usage:      c.Usage,
		Source:     c.Source,
		Provider:   c.Provider,
		BaseURL:    c.BaseURL,
		Model:      c.Model,
		OK:         err == nil,
		DurationMS: time.Since(start).Milliseconds(),
	}
	if resp != nil {
		// Record the VERSIONED model that answered, not the requested alias.
		if resp.Model != "" {
			stats.Model = resp.Model
		}
		stats.PromptTokens = resp.Usage.InputTokens
		stats.CompletionTokens = resp.Usage.OutputTokens
		stats.TotalTokens = resp.Usage.InputTokens + resp.Usage.OutputTokens
	}
	if err != nil {
		stats.Error = err.Error()
	}
	c.emitCallStats(stats)
	return resp, err
}

func (c *JevClient) doDecide(ctx context.Context, state any, questions map[string]JevQuestion) (*JevResponse, error) {
	body, err := json.Marshal(jevRequest{Model: c.Model, State: state, Questions: questions})
	if err != nil {
		return nil, fmt.Errorf("llm: jev: marshal request: %w", err)
	}
	url := OpenAIEndpoint(c.BaseURL, "systemone")
	for attempt := 1; ; attempt++ {
		resp, err := c.doOnce(ctx, url, body)
		if err == nil {
			return resp, nil
		}
		var rerr *jevRetryableError
		if !errors.As(err, &rerr) || attempt >= jevMaxAttempts {
			return nil, err
		}
		// Backoff: a Retry-After hint wins; otherwise exponential
		// (base × 2^(attempt-1)) plus up to +50% jitter.
		delay := rerr.retryAfter
		if delay <= 0 {
			delay = jevRetryBaseDelay * time.Duration(1<<(attempt-1))
			delay += time.Duration(rand.Int63n(int64(delay/2 + 1)))
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, fmt.Errorf("llm: jev: %w", ctx.Err())
		case <-timer.C:
		}
	}
}

// doOnce performs one HTTP exchange. Retryable failures (429/529) come back
// wrapped in *jevRetryableError; everything else is a plain error.
func (c *JevClient) doOnce(ctx context.Context, url string, body []byte) (*JevResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("llm: jev: create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("llm: jev: request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, jevMaxResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("llm: jev: read response: %w", err)
	}
	switch resp.StatusCode {
	case http.StatusOK:
		var out JevResponse
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, fmt.Errorf("llm: jev: decode response: %w", err)
		}
		return &out, nil
	case http.StatusTooManyRequests: // 429
		return nil, &jevRetryableError{
			err:        fmt.Errorf("llm: jev: rate limited (429): %s", jevErrSnippet(raw)),
			retryAfter: parseRetryAfter(resp.Header.Get("Retry-After")),
		}
	case 529: // overloaded (no stdlib constant)
		return nil, &jevRetryableError{
			err: fmt.Errorf("llm: jev: overloaded (529): %s", jevErrSnippet(raw)),
		}
	default:
		// 400/401/413/415/422 and anything else: do not retry.
		return nil, fmt.Errorf("llm: jev: HTTP %d: %s", resp.StatusCode, jevErrSnippet(raw))
	}
}

// parseRetryAfter reads a Retry-After header (integer seconds; other forms
// are ignored) and caps the wait at jevMaxRetryAfter.
func parseRetryAfter(h string) time.Duration {
	sec, err := strconv.Atoi(strings.TrimSpace(h))
	if err != nil || sec <= 0 {
		return 0
	}
	d := time.Duration(sec) * time.Second
	if d > jevMaxRetryAfter {
		return jevMaxRetryAfter
	}
	return d
}

// jevErrSnippet trims an error response body for error messages: surrounding
// whitespace removed, capped at 300 bytes on a UTF-8 rune boundary (never
// mid-rune — the snippet lands in logs and the UI's classify_error, and a
// hostile endpoint must not inject invalid UTF-8 there).
func jevErrSnippet(raw []byte) string {
	s := strings.TrimSpace(string(raw))
	if len(s) > 300 {
		cut := 300
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut] + "…"
	}
	return s
}
