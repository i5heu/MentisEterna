package llm

// Mistral Batch API client (docs.mistral.ai — "Batch Processing").
//
// Mistral's batch jobs run chat completions asynchronously at a 50 %
// discount: a JSONL file of requests (one {"custom_id", "body"} row per
// request, the model supplied only at job creation) is uploaded through the
// files API, a job is created over it, and the results — one JSONL row per
// request, carrying the full chat completion body including usage — are
// downloadable once the whole job reaches a terminal state. Turnaround is
// typically ~15 minutes (SLA 24 h); there is no per-request progress.
//
// Wire shape (all under the provider base URL, normalized by OpenAIEndpoint):
//
//	POST   /v1/files                 multipart upload, purpose=batch
//	POST   /v1/batch/jobs            {"input_files":[id],"model":…,
//	                                  "endpoint":"/v1/chat/completions"}
//	GET    /v1/batch/jobs/{id}       job status (QUEUED/RUNNING/SUCCESS/…)
//	GET    /v1/files/{id}/content    result/error file download
//	DELETE /v1/files/{id}            cleanup
//
// The client is provider-agnostic on the wire but the endpoints only exist
// on Mistral La Plateforme; the RSS plugin gates eligibility on the resolved
// provider (see pkg/notetype/rss/batch.go). Per-request call statistics are
// emitted to the app-wide LLM ledger as the results are parsed, so batch
// traffic is accounted exactly like direct calls (one row per request) through
// the batch client's owned recorder.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"

	"crypto/tls"
)

// Batch job states as reported by GET /v1/batch/jobs/{id}.
const (
	BatchStatusQueued          = "QUEUED"
	BatchStatusRunning         = "RUNNING"
	BatchStatusSuccess         = "SUCCESS"
	BatchStatusFailed          = "FAILED"
	BatchStatusTimeoutExceeded = "TIMEOUT_EXCEEDED"
	BatchStatusCancelled       = "CANCELLED"
)

// maxBatchResultsBytes bounds one downloaded results file. A submitted job
// carries at most batchSubmitLimit rows of a few KB each; this cap is far
// above that while refusing a hostile provider's unbounded body. It is a
// variable so tests can lower it.
var maxBatchResultsBytes int64 = 64 << 20

// maxBatchResponseBytes bounds one small batch API JSON response (upload
// file id, job creation/status) before decoding — the same limited-read
// pattern as Results. These responses are a few hundred bytes at most; the
// cap refuses a hostile provider's unbounded body. It is a variable so tests
// can lower it.
var maxBatchResponseBytes int64 = 8 << 20

// BatchRequest is one chat completion inside a batch job.
type BatchRequest struct {
	CustomID string
	Messages []ChatMessage
}

// BatchJob is the polled state of one batch job. OutputFile/ErrorFile are
// file ids, non-empty only once the job stops running.
type BatchJob struct {
	ID         string   `json:"id"`
	Status     string   `json:"status"`
	InputFiles []string `json:"input_files"`
	OutputFile string   `json:"output_file"`
	ErrorFile  string   `json:"error_file"`
}

// InFlight reports whether the job is still queued or running. Unknown
// statuses also count as in-flight: a provider state change must never make
// the poller give up early — the caller's age limit is the backstop, and an
// output file is applied regardless of status.
func (j BatchJob) InFlight() bool {
	switch j.Status {
	case BatchStatusSuccess, BatchStatusFailed, BatchStatusTimeoutExceeded, BatchStatusCancelled:
		return false
	}
	return true
}

// BatchResult is one decoded result row of a batch output file.
type BatchResult struct {
	CustomID   string
	StatusCode int    // HTTP status of the individual request; 0 when the row carries an error instead
	Content    string // first choice's message content
	Err        string // non-empty when the request failed (row error or non-200 status)
}

// batchResultRow is the JSONL wire shape of one result row.
type batchResultRow struct {
	CustomID string `json:"custom_id"`
	Response *struct {
		StatusCode int                    `json:"status_code"`
		Body       chatCompletionResponse `json:"body"`
	} `json:"response"`
	Error json.RawMessage `json:"error"`
}

// batchRequestRow is the JSONL wire shape of one request row: the body is a
// chat completion request WITHOUT the model (it is supplied at job creation).
type batchRequestRow struct {
	CustomID string `json:"custom_id"`
	Body     struct {
		Messages []chatMessage `json:"messages"`
	} `json:"body"`
}

// BatchClient talks to Mistral's Batch API for one model. Constructed from a
// resolved remote ChatClient so routing tags carry over into the call stats
// ledger. Its HTTP client deliberately skips the retrying transport used by
// the direct clients: a retried create/upload could double-charge, and the
// caller's natural retry loop (items stay queued → resubmit next tick) is the
// safe one.
type BatchClient struct {
	BaseURL string
	APIKey  string
	Model   string
	// Ledger tags, mirroring ChatClient (see stats.go).
	Usage    string
	Source   string
	Provider string

	callStatsEmitter
	http *http.Client
}

// newBatchHTTPClient builds the single-shot client: same timeout and TLS
// policy as the direct clients, no retry transport, no concurrency gate.
// The tls_insecure skip is scoped to the configured [llm] backend host
// (tlsInsecureFor), not applied to every provider endpoint.
func newBatchHTTPClient() *http.Client {
	return newBatchHTTPClientFor(llmBaseURL())
}

// newBatchHTTPClientFor is newBatchHTTPClient for a specific endpoint.
func newBatchHTTPClientFor(baseURL string) *http.Client {
	base := http.RoundTripper(http.DefaultTransport)
	if tlsInsecureFor(baseURL) {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
		base = tr
	}
	return &http.Client{
		Transport: base,
		Timeout:   llmRequestTimeout(),
	}
}

// NewBatchClient creates a standalone batch client.
func NewBatchClient(baseURL, model, apiKey string) *BatchClient {
	return &BatchClient{
		BaseURL: baseURL,
		APIKey:  apiKey,
		Model:   model,
		http:    newBatchHTTPClientFor(baseURL),
	}
}

// NewBatchClientFromChat derives a batch client from a resolved chat client,
// carrying over the model, credentials, ledger tags, and call-statistics
// recorder (not the HTTP client — see BatchClient). A guarded chat client
// (note-sourced base URL) yields a guarded batch client.
func NewBatchClientFromChat(c *ChatClient) *BatchClient {
	if c == nil {
		return nil
	}
	httpClient := newBatchHTTPClientFor(c.BaseURL)
	if c.ssrfGuarded {
		httpClient = newGuardedBatchHTTPClientFor(c.BaseURL)
	}
	return &BatchClient{
		BaseURL:          c.BaseURL,
		APIKey:           c.APIKey,
		Model:            c.Model,
		Usage:            c.Usage,
		Source:           c.Source,
		Provider:         c.Provider,
		callStatsEmitter: c.callStatsEmitter,
		http:             httpClient,
	}
}

// TagUsage labels the traffic for the call-stats ledger, mirroring
// ChatClient.TagUsage. Mutates and returns the client for chaining.
func (b *BatchClient) TagUsage(usage, source, provider string) *BatchClient {
	b.Usage = usage
	b.Source = source
	b.Provider = provider
	return b
}

// Submit uploads the requests as one JSONL batch file, creates the job over
// it, and returns the job id. Calls are single-shot (no transport retries):
// a submit failure leaves the caller's state untouched and its natural retry
// loop resubmits later — a retried create could otherwise double-charge.
func (b *BatchClient) Submit(ctx context.Context, reqs []BatchRequest) (string, error) {
	if len(reqs) == 0 {
		return "", fmt.Errorf("llm batch: empty request list")
	}
	fileID, err := b.uploadRequests(ctx, reqs)
	if err != nil {
		return "", err
	}
	jobID, err := b.createJob(ctx, fileID)
	if err != nil {
		// Best effort: the uploaded file is useless without a job.
		_ = b.DeleteFile(ctx, fileID)
		return "", err
	}
	return jobID, nil
}

// uploadRequests POSTs the JSONL body to the files API (purpose=batch) and
// returns the file id.
func (b *BatchClient) uploadRequests(ctx context.Context, reqs []BatchRequest) (string, error) {
	var jsonl bytes.Buffer
	enc := json.NewEncoder(&jsonl)
	for _, r := range reqs {
		row := batchRequestRow{CustomID: r.CustomID}
		row.Body.Messages = make([]chatMessage, len(r.Messages))
		for i, m := range r.Messages {
			row.Body.Messages[i] = chatMessage(m)
		}
		if err := enc.Encode(row); err != nil {
			return "", fmt.Errorf("llm batch: encode request row: %w", err)
		}
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "mentis-batch.jsonl")
	if err != nil {
		return "", fmt.Errorf("llm batch: form file: %w", err)
	}
	if _, err := fw.Write(jsonl.Bytes()); err != nil {
		return "", fmt.Errorf("llm batch: write form file: %w", err)
	}
	if err := mw.WriteField("purpose", "batch"); err != nil {
		return "", fmt.Errorf("llm batch: form purpose: %w", err)
	}
	if err := mw.Close(); err != nil {
		return "", fmt.Errorf("llm batch: close form: %w", err)
	}

	url := OpenAIEndpoint(b.BaseURL, "files")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, &body)
	if err != nil {
		return "", fmt.Errorf("llm batch: create request: %w", err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	b.auth(req)

	resp, err := b.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("llm batch: upload: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		bd := readErrorPreview(resp.Body)
		return "", fmt.Errorf("llm batch: upload to %s returned %d: %s", url, resp.StatusCode, previewJSON(bd))
	}
	var out struct {
		ID string `json:"id"`
	}
	respBody, err := readLimitedMediaResponse(resp.Body, maxBatchResponseBytes)
	if err != nil {
		return "", fmt.Errorf("llm batch: read upload response: %w", err)
	}
	if err := json.NewDecoder(bytes.NewReader(respBody)).Decode(&out); err != nil {
		return "", fmt.Errorf("llm batch: decode upload response: %w", err)
	}
	if out.ID == "" {
		return "", fmt.Errorf("llm batch: upload response carries no file id")
	}
	return out.ID, nil
}

// createJob starts a chat-completions batch job over an uploaded file.
func (b *BatchClient) createJob(ctx context.Context, fileID string) (string, error) {
	payload, err := json.Marshal(struct {
		InputFiles []string `json:"input_files"`
		Model      string   `json:"model"`
		Endpoint   string   `json:"endpoint"`
	}{
		InputFiles: []string{fileID},
		Model:      b.Model,
		Endpoint:   "/v1/chat/completions",
	})
	if err != nil {
		return "", fmt.Errorf("llm batch: marshal job request: %w", err)
	}

	url := OpenAIEndpoint(b.BaseURL, "batch/jobs")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return "", fmt.Errorf("llm batch: create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	b.auth(req)

	resp, err := b.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("llm batch: create job: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		bd := readErrorPreview(resp.Body)
		return "", fmt.Errorf("llm batch: create job on %s returned %d: %s", url, resp.StatusCode, previewJSON(bd))
	}
	var job BatchJob
	body, err := readLimitedMediaResponse(resp.Body, maxBatchResponseBytes)
	if err != nil {
		return "", fmt.Errorf("llm batch: read job response: %w", err)
	}
	if err := json.NewDecoder(bytes.NewReader(body)).Decode(&job); err != nil {
		return "", fmt.Errorf("llm batch: decode job response: %w", err)
	}
	if job.ID == "" {
		return "", fmt.Errorf("llm batch: job response carries no id")
	}
	return job.ID, nil
}

// Job polls one batch job.
func (b *BatchClient) Job(ctx context.Context, jobID string) (BatchJob, error) {
	url := OpenAIEndpoint(b.BaseURL, "batch/jobs") + "/" + jobID
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return BatchJob{}, fmt.Errorf("llm batch: create request: %w", err)
	}
	b.auth(req)
	resp, err := b.http.Do(req)
	if err != nil {
		return BatchJob{}, fmt.Errorf("llm batch: poll job: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		bd := readErrorPreview(resp.Body)
		return BatchJob{}, fmt.Errorf("llm batch: poll job %s returned %d: %s", jobID, resp.StatusCode, previewJSON(bd))
	}
	var job BatchJob
	body, err := readLimitedMediaResponse(resp.Body, maxBatchResponseBytes)
	if err != nil {
		return BatchJob{}, fmt.Errorf("llm batch: read job response: %w", err)
	}
	if err := json.NewDecoder(bytes.NewReader(body)).Decode(&job); err != nil {
		return BatchJob{}, fmt.Errorf("llm batch: decode job response: %w", err)
	}
	job.ID = jobID
	return job, nil
}

// Results downloads and decodes one batch output (or error) file. Every row
// is reported to the call-stats ledger exactly like a direct completion.
func (b *BatchClient) Results(ctx context.Context, fileID string) ([]BatchResult, error) {
	url := OpenAIEndpoint(b.BaseURL, "files") + "/" + fileID + "/content"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("llm batch: create request: %w", err)
	}
	b.auth(req)
	resp, err := b.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("llm batch: download results: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		bd := readErrorPreview(resp.Body)
		return nil, fmt.Errorf("llm batch: download results %s returned %d: %s", fileID, resp.StatusCode, previewJSON(bd))
	}

	raw, err := readLimitedMediaResponse(resp.Body, maxBatchResultsBytes)
	if err != nil {
		return nil, fmt.Errorf("llm batch: read results: %w", err)
	}
	var out []BatchResult
	for i, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var row batchResultRow
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			return nil, fmt.Errorf("llm batch: decode result line %d: %w", i+1, err)
		}
		out = append(out, b.resultFromRow(row))
	}
	return out, nil
}

// resultFromRow flattens one result row and reports it to the ledger.
func (b *BatchClient) resultFromRow(row batchResultRow) BatchResult {
	res := BatchResult{CustomID: row.CustomID}
	stats := CallStats{
		Usage:    b.Usage,
		Source:   b.Source,
		Provider: b.Provider,
		BaseURL:  b.BaseURL,
		Model:    b.Model,
	}
	fail := func(msg string) BatchResult {
		res.Err = msg
		stats.Error = msg
		b.emitCallStats(stats)
		return res
	}

	switch {
	case len(row.Error) > 0 && string(row.Error) != "null":
		return fail(fmt.Sprintf("batch request error: %s", previewJSON(row.Error)))
	case row.Response == nil:
		return fail("batch result row carries neither response nor error")
	case row.Response.StatusCode != http.StatusOK:
		return fail(fmt.Sprintf("batch request returned %d", row.Response.StatusCode))
	}

	cr := row.Response.Body
	stats.PromptTokens = cr.Usage.promptTokens()
	stats.CompletionTokens = cr.Usage.completionTokens()
	stats.TotalTokens = cr.Usage.totalTokens()
	if len(cr.Choices) == 0 {
		return fail("batch completion returned no choices")
	}
	res.StatusCode = row.Response.StatusCode
	res.Content = string(cr.Choices[0].Message.Content)
	stats.OK = true
	b.emitCallStats(stats)
	return res
}

// DeleteFile removes an uploaded/downloaded file (best effort — leftover
// files only consume workspace space, never correctness).
func (b *BatchClient) DeleteFile(ctx context.Context, fileID string) error {
	url := OpenAIEndpoint(b.BaseURL, "files") + "/" + fileID
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, url, nil)
	if err != nil {
		return fmt.Errorf("llm batch: create request: %w", err)
	}
	b.auth(req)
	resp, err := b.http.Do(req)
	if err != nil {
		return fmt.Errorf("llm batch: delete file: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		bd := readErrorPreview(resp.Body)
		return fmt.Errorf("llm batch: delete file %s returned %d: %s", fileID, resp.StatusCode, previewJSON(bd))
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

func (b *BatchClient) auth(req *http.Request) {
	req.Header.Set("Accept", "application/json")
	if b.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+b.APIKey)
	}
}
