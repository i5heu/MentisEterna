package llm

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/i5heu/MentisEterna/internal/config"
)

// Embedder defines the interface for generating text embeddings.
// This allows mocking in tests without requiring a running LocalAI instance.
type Embedder interface {
	GenerateEmbedding(text string) ([]float64, error)
}

// Generator defines the interface for generating text via an LLM.
// This allows mocking in tests without requiring a running LocalAI instance.
type Generator interface {
	GenerateTitle(text string) (string, error)
}

// AutoTagger suggests normalized tags for a note, choosing from existing tags
// when possible and proposing new ones only when useful.
type AutoTagger interface {
	SuggestTags(input AutoTagSuggestionInput) (AutoTagSuggestion, error)
}

// AutoTagSuggestionInput contains the note content and the current global tag
// vocabulary used to steer tag selection.
type AutoTagSuggestionInput struct {
	Title        string
	Body         string
	ExistingTags []string
	CurrentTags  []string
	MaxExisting  int
	MaxNew       int
	MaxTotal     int
}

// AutoTagSuggestion is the structured JSON shape expected back from the chat
// model.
type AutoTagSuggestion struct {
	ExistingTags []string `json:"existing_tags"`
	NewTags      []string `json:"new_tags"`
}

// SubTaskGenerator breaks a task description into a checklist of actionable
// subtasks to append to what is already planned.
type SubTaskGenerator interface {
	GenerateSubTasks(input SubTaskGenerationInput) (SubTaskSuggestion, error)
}

// SubTaskGenerationInput contains the task context used to plan subtasks.
type SubTaskGenerationInput struct {
	Title            string
	Description      string
	Body             string
	ExistingSubtasks []string
	MaxSubtasks      int
}

// SubTaskSuggestion is the strict JSON shape expected back from the chat model.
type SubTaskSuggestion struct {
	Subtasks []SubTaskItem `json:"subtasks"`
}

// SubTaskItem is a single generated subtask.
type SubTaskItem struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// --- Shared HTTP client & base URL helpers ---

// llmRequestTimeout returns the per-request hard cap for LLM calls. Every
// embedding/chat/OCR/STT request goes through it, so a wedged backend can
// never hang a worker goroutine (and the job watchdog) forever. Local
// inference on slow hardware is slow but finite — the default is generous.
func llmRequestTimeout() time.Duration {
	sec := config.Get().LLM.RequestTimeoutSec
	if sec <= 0 {
		sec = 600
	}
	return time.Duration(sec) * time.Second
}

// newLLMHTTPClient returns an *http.Client configured for LLM backend requests.
// When [llm] tls_insecure is true, TLS certificate verification is skipped —
// useful for self-signed certificates on internal LAN addresses. All requests
// pass through throttledTransport, which applies the [llm] concurrency cap,
// cooldown gap, and retry settings; with those knobs at their defaults it is a
// pass-through. The client carries a hard per-request timeout ([llm]
// request_timeout_sec, default 600s): without it a wedged LocalAI connection
// blocks the calling worker goroutine forever, defeating the job watchdog.
func newLLMHTTPClient() *http.Client {
	return newLLMHTTPClientFor(llmBaseURL())
}

// newLLMHTTPClientFor is newLLMHTTPClient for a specific endpoint. The
// tls_insecure skip applies only when the endpoint matches the configured
// [llm] base_url host (see tlsInsecureFor) — the flag documents "skip TLS
// verification for the LLM backend", and must not silently disable
// certificate verification for every remote provider client (note-sourced
// OpenRouter/Mistral URLs, hosted OCR/STT endpoints), where a MITM would
// harvest API keys and prompt content.
func newLLMHTTPClientFor(baseURL string) *http.Client {
	base := http.RoundTripper(http.DefaultTransport)
	if tlsInsecureFor(baseURL) {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
		base = tr
	}
	return &http.Client{
		Transport: &throttledTransport{base: base},
		Timeout:   llmRequestTimeout(),
	}
}

// tlsInsecureFor reports whether [llm] tls_insecure applies to a client for
// baseURL: only when the endpoint's host:port matches the configured
// [llm] base_url host:port (the "LLM backend" the flag documents).
func tlsInsecureFor(baseURL string) bool {
	if !config.Get().LLM.TLSInsecure {
		return false
	}
	cfgURL := strings.TrimSpace(config.Get().LLM.BaseURL)
	if cfgURL == "" {
		cfgURL = "http://localhost:8080"
	}
	return sameHostPort(baseURL, cfgURL)
}

// sameHostPort reports whether two URLs share host and port (scheme is
// ignored: the flag concerns the endpoint, not the transport).
func sameHostPort(a, b string) bool {
	ua, errA := url.Parse(strings.TrimSpace(a))
	ub, errB := url.Parse(strings.TrimSpace(b))
	if errA != nil || errB != nil {
		return false
	}
	if !strings.EqualFold(ua.Hostname(), ub.Hostname()) {
		return false
	}
	return ua.Port() == ub.Port()
}

// llmBaseURL returns the LocalAI base URL, configurable via config.toml
// ([llm] base_url; default: http://localhost:8080).
func llmBaseURL() string {
	if u := config.Get().LLM.BaseURL; u != "" {
		return u
	}
	return "http://localhost:8080"
}

// EmbeddingClient communicates with a LocalAI instance to generate embeddings
// via the OpenAI-compatible /v1/embeddings endpoint.
type EmbeddingClient struct {
	BaseURL string
	Model   string
	// ExpectedDim is the embedding dimension the application's vector tables
	// declare (ExpectedEmbeddingDimensions). When non-zero, every response is
	// validated against it before the vector can reach a write or a query —
	// a provider returning a wrong-dimension vector must fail here with a
	// clear error instead of surfacing as a confusing vec0 mismatch at the
	// write boundary (M-24). Zero disables the check (direct construction in
	// tests).
	ExpectedDim int
	http        *http.Client
}

// ExpectedEmbeddingDimensions is the dimension of the application's embedding
// model. The vector tables (vss_notes, vss_note_search, vss_files_ocr,
// vss_files_stt) declare this dimension, and every embedding response is
// validated against it before use. Single source of truth for both the
// schema (internal/db) and the client validation.
const ExpectedEmbeddingDimensions = 2560

// NewEmbeddingClient creates a client with sensible defaults. The base URL and
// model are read from config.toml ([llm] base_url and embedding_model).
func NewEmbeddingClient() *EmbeddingClient {
	baseURL := llmBaseURL()
	return &EmbeddingClient{
		BaseURL:     baseURL,
		Model:       config.Get().LLM.EmbeddingModel,
		ExpectedDim: ExpectedEmbeddingDimensions,
		http:        newLLMHTTPClientFor(baseURL),
	}
}

// ChatClient communicates with an OpenAI-compatible chat backend (LocalAI,
// OpenRouter, Mistral La Plateforme, ...) for text generation via the
// /v1/chat/completions endpoint.
type ChatClient struct {
	BaseURL string
	Model   string
	// APIKey, when non-empty, is sent as "Authorization: Bearer <key>" on
	// every request (remote providers). API-keyed clients are external
	// endpoints: the LocalAI idle-stop machinery never fires against them.
	APIKey string

	// Telemetry tags (see stats.go): the app usage this client serves,
	// which routing resolved it, and the binding provider's name. The
	// usage-aware factories set them; generic clients stay untagged ("").
	// Every chat call reports them alongside the backend-reported token
	// counts to this client's recorder.
	Usage    string
	Source   string
	Provider string

	callStatsEmitter
	http *http.Client

	// ssrfGuarded reports whether this client's dials pass the SSRF guard
	// (note-sourced base URLs; see ssrf.go). Batch clients derived via
	// NewBatchClientFromChat inherit it.
	ssrfGuarded bool
}

// NewChatClient creates a chat client for the given base URL and model.
func NewChatClient(baseURL, model string) *ChatClient {
	return NewChatClientWithKey(baseURL, model, "")
}

// NewChatClientWithKey creates a chat client that authenticates with a
// bearer API key (OpenRouter, Mistral La Plateforme, or any other
// OpenAI-compatible provider). An empty key means no authentication header.
func NewChatClientWithKey(baseURL, model, apiKey string) *ChatClient {
	return &ChatClient{
		BaseURL: baseURL,
		Model:   model,
		APIKey:  apiKey,
		http:    newLLMHTTPClientFor(baseURL),
	}
}

// TagUsage labels the traffic this client generates for the app's LLM call
// statistics: the usage id (see the usage catalog in usage.go), the routing
// source (ChatSource*), and the binding provider's name ("" for local
// routing). It mutates and returns the client for chaining.
func (c *ChatClient) TagUsage(usage, source, provider string) *ChatClient {
	c.Usage = usage
	c.Source = source
	c.Provider = provider
	return c
}

// OpenAI-compatible embedding request/response types.
type embeddingRequest struct {
	Model string `json:"model"`
	Input string `json:"input"`
}

type embeddingResponse struct {
	Data []struct {
		Embedding []float64 `json:"embedding"`
	} `json:"data"`
}

// GenerateEmbedding hits the LocalAI /v1/embeddings endpoint (OpenAI-compatible)
// and returns a slice of float64 values representing the sentence embedding.
// It is the pre-context compatibility wrapper; callers that hold a context
// (job runs, request handlers) should use GenerateEmbeddingContext so a
// canceled run aborts the in-flight HTTP request.
func (c *EmbeddingClient) GenerateEmbedding(text string) ([]float64, error) {
	return c.GenerateEmbeddingContext(context.Background(), text)
}

// GenerateEmbeddingContext is the context-aware variant of GenerateEmbedding:
// the request is built with http.NewRequestWithContext, so canceling ctx
// aborts the in-flight request (the throttled transport honors req.Context()
// for cooldown waits, concurrency-slot waits, and retries).
func (c *EmbeddingClient) GenerateEmbeddingContext(ctx context.Context, text string) ([]float64, error) {
	reqBody := embeddingRequest{
		Model: c.Model,
		Input: text,
	}
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	url := OpenAIEndpoint(c.BaseURL, "embeddings")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("localai request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body := readErrorPreview(resp.Body)
		return nil, fmt.Errorf("localai returned %d: %s", resp.StatusCode, string(body))
	}

	var er embeddingResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxEmbeddingResponseBytes)).Decode(&er); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}

	if len(er.Data) == 0 {
		return nil, fmt.Errorf("localai returned no embedding data")
	}

	embedding := er.Data[0].Embedding
	if c.ExpectedDim > 0 && len(embedding) != c.ExpectedDim {
		// A wrong-dimension response must never reach a vector write or
		// query (M-24): fail here with an actionable error.
		return nil, fmt.Errorf("embedding dimension mismatch: provider returned %d dimensions, expected %d (check the embedding model)", len(embedding), c.ExpectedDim)
	}

	return embedding, nil
}

// --- Chat / Generation ---

// OpenAI-compatible chat completion request/response types.
type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatCompletionRequest struct {
	Model    string        `json:"model"`
	Messages []chatMessage `json:"messages"`
	Stream   bool          `json:"stream"`
	// OpenAI `stream_options.include_usage`: backends that support it report
	// token usage in a final SSE chunk with empty choices. Backends that do
	// not know the field ignore it; the call is then accounted with zero
	// tokens (same as a non-streaming reply without a usage block).
	StreamOptions *chatStreamOptions `json:"stream_options,omitempty"`
}

type chatStreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type chatCompletionResponse struct {
	Choices []struct {
		Message chatResponseMessage `json:"message"`
	} `json:"choices"`
	Usage *chatUsage `json:"usage"`
}

// chatResponseMessage is the assistant message of a non-streaming chat
// completion. Its content arrives as a plain string or as an array of
// content parts depending on the provider — see flexString.
type chatResponseMessage struct {
	Role    string     `json:"role"`
	Content flexString `json:"content"`
}

// chatUsage is the OpenAI-compatible token accounting block of a chat
// response; LocalAI, OpenRouter, and Mistral all report it. Backends may
// omit it (nil) — the call is still counted, with zero tokens.
type chatUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// complete performs one chat exchange and reports it to this client's call
// stats recorder (see stats.go): routing tags, backend-reported token usage,
// latency, and the outcome — successful or not. It is the pre-context
// compatibility wrapper around completeContext.
func (c *ChatClient) complete(messages []chatMessage) (string, error) {
	return c.completeContext(context.Background(), messages)
}

// completeContext is the context-aware variant of complete: the underlying
// HTTP request carries ctx, so canceling it aborts the in-flight exchange.
func (c *ChatClient) completeContext(ctx context.Context, messages []chatMessage) (string, error) {
	start := time.Now()
	reply, usage, err := c.doCompleteContext(ctx, messages)
	stats := CallStats{
		Usage:            c.Usage,
		Source:           c.Source,
		Provider:         c.Provider,
		BaseURL:          c.BaseURL,
		Model:            c.Model,
		OK:               err == nil,
		PromptTokens:     usage.promptTokens(),
		CompletionTokens: usage.completionTokens(),
		TotalTokens:      usage.totalTokens(),
		DurationMS:       time.Since(start).Milliseconds(),
	}
	if err != nil {
		stats.Error = err.Error()
	}
	c.emitCallStats(stats)
	return reply, err
}

func (c *ChatClient) doCompleteContext(ctx context.Context, messages []chatMessage) (string, *chatUsage, error) {
	reqBody := chatCompletionRequest{
		Model:    c.Model,
		Messages: messages,
		Stream:   false,
	}
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return "", nil, fmt.Errorf("marshal request: %w", err)
	}

	url := OpenAIEndpoint(c.BaseURL, "chat/completions")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return "", nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", nil, fmt.Errorf("llm request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body := readErrorPreview(resp.Body)
		// The URL is part of the message: 404s are presque always base-URL
		// mismatches, and the called endpoint is the first thing to check.
		return "", nil, fmt.Errorf("llm request to %s returned %d: %s", url, resp.StatusCode, string(body))
	}

	var cr chatCompletionResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxChatResponseBytes)).Decode(&cr); err != nil {
		return "", nil, fmt.Errorf("decode response: %w", err)
	}

	if len(cr.Choices) == 0 {
		return "", nil, fmt.Errorf("llm returned no choices")
	}

	return string(cr.Choices[0].Message.Content), cr.Usage, nil
}

// promptTokens/completionTokens/totalTokens read the optional usage block
// without nil checks at every call site.
func (u *chatUsage) promptTokens() int {
	if u == nil {
		return 0
	}
	return u.PromptTokens
}

func (u *chatUsage) completionTokens() int {
	if u == nil {
		return 0
	}
	return u.CompletionTokens
}

func (u *chatUsage) totalTokens() int {
	if u == nil {
		return 0
	}
	return u.TotalTokens
}

// GenerateTitle asks the LLM to produce a short, concise title given a note's
// text content. It uses the LocalAI /v1/chat/completions endpoint (OpenAI-compatible).
// It is the pre-context compatibility wrapper; job runs should use
// GenerateTitleContext so cancellation aborts the in-flight request.
func (c *ChatClient) GenerateTitle(text string) (string, error) {
	return c.GenerateTitleContext(context.Background(), text)
}

// GenerateTitleContext is the context-aware variant of GenerateTitle.
func (c *ChatClient) GenerateTitleContext(ctx context.Context, text string) (string, error) {
	systemPrompt := `You are an automated backend microservice whose sole responsibility is generating standardized, concise note titles from raw text inputs.

	### TASK GOAL
	Extract the core subject, action, or entity from the provided note content and return a single, strictly formatted title string.

	### STRICT GENERATION RULES
	1. MAXIMUM LENGTH: The output string MUST NOT exceed 30 characters. Keep titles concise (typically 1 to 4 core keywords).
	2. ALLOWED CHARACTERS: Strictly limited to alphanumeric characters, hyphens, and underscores matching regex ^[a-zA-Z0-9_-]+$.
	3. WORD SEPARATION: Spaces are strictly forbidden. Separate words using lowercase kebab-case (e.g., my-note-title).
	4. CONTENT EXTRACTION: Focus on primary entities/actions and omit filler words (e.g., "a", "an", "the", "and", "to", "from", "for").
	5. FALLBACK: If the input content is empty, whitespace-only, unreadable, or lacks meaningful context, output exactly: Untitled

	### OUTPUT FORMAT REQUIREMENTS (CRITICAL)
	- Output ONLY the raw title string.
	- Do NOT wrap the output in quotation marks ("..." or '...').
	- Do NOT use markdown code blocks (` + "```" + ` or ` + "````text`" + `), backticks, or rich text formatting.
	- Do NOT include preambles, intros, or conversational filler (e.g., "Here is the title:").

	### FEW-SHOT EXAMPLES
	Input: "Need to remember to buy milk, eggs, and bread from the store tomorrow."
	Output: grocery-list

	Input: "Meeting with the design team regarding the new UI wireframes for the mobile app."
	Output: design-team-ui-wireframes

	Input: "12345 67890"
	Output: 12345-67890

	Input: "   "
	Output: Untitled

	Input: ""
	Output: Untitled

	### INPUT DATA
	<note_content>
	{note_content}
	</note_content>`

	return c.completeContext(ctx, []chatMessage{
		{Role: "system", Content: systemPrompt},
		{Role: "user", Content: text},
	})
}

// SuggestTags asks the chat model to choose relevant existing tags and propose
// new tags in a strict JSON object. It is the pre-context compatibility
// wrapper; job runs should use SuggestTagsContext.
func (c *ChatClient) SuggestTags(input AutoTagSuggestionInput) (AutoTagSuggestion, error) {
	return c.SuggestTagsContext(context.Background(), input)
}

// SuggestTagsContext is the context-aware variant of SuggestTags.
func (c *ChatClient) SuggestTagsContext(ctx context.Context, input AutoTagSuggestionInput) (AutoTagSuggestion, error) {
	if input.MaxExisting <= 0 {
		input.MaxExisting = 8
	}
	if input.MaxNew <= 0 {
		input.MaxNew = 4
	}
	if input.MaxTotal <= 0 {
		input.MaxTotal = 10
	}

	systemPrompt := fmt.Sprintf(`You are a backend tagging microservice.

Your task: read a note title/body and output exactly one JSON object with this shape:
{"existing_tags":["..."],"new_tags":["..."]}

Rules:
- Output JSON only. No markdown, no code fences, no commentary.
- Tags must be lowercase.
- Tags must be short, reusable labels, usually 1-3 words.
- Prefer existing tags whenever they fit.
- Use new_tags only for clearly useful new concepts not already covered.
- Do not repeat a tag across existing_tags and new_tags.
- Do not include any tag that already exists on the note.
- Do not invent overly specific, temporary, or sentence-like tags.
- Return at most %d existing tags, at most %d new tags, and at most %d tags total.
- If no good tags apply, return empty arrays.
`, input.MaxExisting, input.MaxNew, input.MaxTotal)

	userPayload := map[string]any{
		"title":         input.Title,
		"body":          input.Body,
		"existing_tags": input.ExistingTags,
		"current_tags":  input.CurrentTags,
	}
	userJSON, err := json.Marshal(userPayload)
	if err != nil {
		return AutoTagSuggestion{}, fmt.Errorf("marshal auto-tag input: %w", err)
	}

	raw, err := c.completeContext(ctx, []chatMessage{
		{Role: "system", Content: systemPrompt},
		{Role: "user", Content: string(userJSON)},
	})
	if err != nil {
		return AutoTagSuggestion{}, err
	}

	var out AutoTagSuggestion
	if err := unmarshalLooseJSONObject(raw, &out); err != nil {
		return AutoTagSuggestion{}, fmt.Errorf("decode auto-tag response: %w", err)
	}
	return out, nil
}

// GenerateSubTasks asks the chat model to plan a checklist of actionable
// subtasks for a task, based on its title, description, body, and any
// subtasks that already exist. It is the pre-context compatibility wrapper;
// job runs should use GenerateSubTasksContext.
func (c *ChatClient) GenerateSubTasks(input SubTaskGenerationInput) (SubTaskSuggestion, error) {
	return c.GenerateSubTasksContext(context.Background(), input)
}

// GenerateSubTasksContext is the context-aware variant of GenerateSubTasks.
func (c *ChatClient) GenerateSubTasksContext(ctx context.Context, input SubTaskGenerationInput) (SubTaskSuggestion, error) {
	if input.MaxSubtasks <= 0 {
		input.MaxSubtasks = 10
	}
	systemPrompt := `You are an intuitive human-centric task planner and productivity assistant operating as an automated backend microservice.

	### TASK GOAL
	Deconstruct the provided task (defined by its title, description, and body) into a set of sequence-dependent, ultra-low-friction micro-actions. The goal is to completely bypass task initiation paralysis, externalize working memory, and provide an effortless runway for execution. Ensure zero overlap with any pre-existing subtasks.

	### INPUT FORMAT
	You will receive the task details structured as follows:
	- Task Title: {title}
	- Task Description: {description}
	- Task Body: {body}
	- Max Subtasks Allowed: {max_subtasks}
	- Existing Subtasks: {existing_subtasks}

	### HUMAN-CENTRIC TASK DESIGN PRINCIPLES
	1. WARM STARTS (ZERO-FRICTION INITIATION): The absolute first subtask MUST be a trivially small physical action (e.g., "Open the document," "Stand up," "Get one pen"). Make the initial hurdle so microscopic that it bypasses all cognitive resistance.
	2. BREADCRUMBING (WORKING MEMORY OFFLOAD): Use the description field to leave a "breadcrumb" for the user's future self. Provide the exact, isolated context needed for that specific step so the user never has to hold complex information in their head or re-evaluate a prior decision.
	3. DECISION ELIMINATION: Never provide open-ended options or abstract choices. Pre-decide the sequence explicitly so the user only has to execute, not analyze.
	4. NEXT PHYSICAL ACTION: Frame every step as a concrete physical movement rather than an abstract milestone (e.g., "Put the dark clothes in the machine" rather than "Sort laundry").
	5. SINGLE HORIZON FOCUS: Keep the immediate steps focused only on the next 10 to 15 minutes of action to prevent overwhelming the user's planning centers.

	### GENERATION RULES
	1. ACTIONABLE STEPS: Each subtask must represent a single, self-contained, physical step.
	2. IMPERATIVE & HUMAN LABELS: "label" must be a concise, warm, natural phrase starting with an action verb (e.g., "Gather the materials," "Check the calendar"). Do NOT add numbers, bullet points, prefixes, or markdown formatting to labels.
	3. CONCISE DESCRIPTIONS: "description" is optional. If provided, it must be exactly one short, encouraging, or clarifying sentence acting as a context "breadcrumb." Omit the key or set to null if unneeded.
	4. QUANTITY LIMIT: Generate at most {max_subtasks} subtasks.
	5. DEDUPLICATION: Do NOT duplicate, rephrase, or overlap with any steps already listed in "Existing Subtasks".
	6. EMPTY / INVALID CONTEXT: If the input context is vague, incomplete, missing, or if existing subtasks already fully cover the task, return an empty array for "subtasks".

	### OUTPUT FORMAT REQUIREMENTS
	- Output EXACTLY one valid JSON object adhering strictly to this JSON schema:
	{
  "subtasks": [
    {
      "label": "Short natural action step",
      "description": "Optional single sentence clarifying detail."
    }
  ]
	}
	- CRITICAL: Output raw JSON ONLY.
	- Do NOT wrap the JSON in markdown code blocks (e.g., forbidden: '''json ...''').
	- Do NOT include any preamble, intro, outro, explanation, or commentary.
`

	userPayload := map[string]any{
		"title":             input.Title,
		"description":       input.Description,
		"body":              input.Body,
		"existing_subtasks": input.ExistingSubtasks,
	}
	userJSON, err := json.Marshal(userPayload)
	if err != nil {
		return SubTaskSuggestion{}, fmt.Errorf("marshal subtask input: %w", err)
	}

	raw, err := c.completeContext(ctx, []chatMessage{
		{Role: "system", Content: systemPrompt},
		{Role: "user", Content: string(userJSON)},
	})
	if err != nil {
		return SubTaskSuggestion{}, err
	}

	var out SubTaskSuggestion
	if err := unmarshalLooseJSONObject(raw, &out); err != nil {
		return SubTaskSuggestion{}, fmt.Errorf("decode subtask response: %w", err)
	}
	return out, nil
}

func unmarshalLooseJSONObject(raw string, dst any) error {
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.TrimPrefix(trimmed, "```json")
	trimmed = strings.TrimPrefix(trimmed, "```")
	trimmed = strings.TrimSuffix(trimmed, "```")
	trimmed = strings.TrimSpace(trimmed)

	if err := json.Unmarshal([]byte(trimmed), dst); err == nil {
		return nil
	}

	start := strings.IndexByte(trimmed, '{')
	end := strings.LastIndexByte(trimmed, '}')
	if start >= 0 && end > start {
		return json.Unmarshal([]byte(trimmed[start:end+1]), dst)
	}
	return fmt.Errorf("no JSON object found in %q", trimmed)
}

// EmbeddingToJSON marshals a float64 slice to a VSS-compatible JSON array
// string like "[0.1,0.2,...]".
func EmbeddingToJSON(vec []float64) string {
	b, _ := json.Marshal(vec)
	return string(b)
}

// CombineTitleBody returns a single input string for the embedding model.
func CombineTitleBody(title, body string) string {
	if body == "" {
		return title
	}
	return title + "\n" + body
}

// MaxEmbeddingChars returns the rune limit for embedding input, read from
// config (llm.embedding_max_chars); defaults to 16K.
var MaxEmbeddingChars = func() int { return config.Get().LLM.EmbeddingMaxChars }

// TruncateForEmbedding ensures text does not exceed the embedding model's
// context window. It trims to MaxEmbeddingChars runes, preserving valid UTF-8
// and trying to break on a whitespace boundary.
func TruncateForEmbedding(text string) string {
	if utf8.RuneCountInString(text) <= MaxEmbeddingChars() {
		return text
	}
	runes := []rune(text)
	if len(runes) <= MaxEmbeddingChars() {
		return text
	}
	truncated := string(runes[:MaxEmbeddingChars()])
	if idx := strings.LastIndexAny(truncated, " \t\n\r"); idx > MaxEmbeddingChars()/2 {
		return strings.TrimRight(truncated[:idx], " \t\n\r")
	}
	return strings.TrimRight(truncated, " \t\n\r")
}

// ChatMessage is one message in an OpenAI-compatible chat completion
// exchange. Generic counterpart of the package-internal chatMessage used
// by the feature-specific helpers.
type ChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Complete sends a chat completion with caller-defined messages and returns
// the first choice's content. It is the generic surface for plugins with
// user-provided prompts (e.g. the RSS reader classification prompt).
func (c *ChatClient) Complete(messages []ChatMessage) (string, error) {
	internal := make([]chatMessage, len(messages))
	for i, m := range messages {
		internal[i] = chatMessage(m)
	}
	return c.complete(internal)
}

// UnmarshalLooseJSONObject decodes the first JSON object from an LLM reply,
// tolerating markdown code fences and surrounding prose.
func UnmarshalLooseJSONObject(raw string, dst any) error {
	return unmarshalLooseJSONObject(raw, dst)
}
