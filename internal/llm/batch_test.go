package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-cmp/cmp"
)

// captureCallStats attaches a recording ledger to one client for the test's
// lifetime. The client owns the recorder; no package-global state is used.
func captureCallStats(t *testing.T, client CallStatsRecorderSetter) *[]CallStats {
	t.Helper()
	if client == nil {
		t.Fatal("captureCallStats requires a client")
	}
	var mu sync.Mutex
	recorded := []CallStats{}
	client.SetCallStatsRecorder(CallStatsRecorder(func(s CallStats) {
		mu.Lock()
		recorded = append(recorded, s)
		mu.Unlock()
	}))
	return &recorded
}

// mistralStub is an httptest server speaking the Mistral Batch API subset:
// one handler per endpoint, all recording the requests they saw.
type mistralStub struct {
	srv     *httptest.Server
	mu      sync.Mutex
	uploads []string // raw JSONL bodies uploaded with purpose=batch
	creates []map[string]any
	deletes []string

	// Scripted responses.
	jobStatus    string // status returned by GET /v1/batch/jobs/{id}
	outputStatus int    // status for GET /v1/files/{id}/content (200 default)
	results      string // JSONL served as the output file body
}

func newMistralStub(t *testing.T) *mistralStub {
	t.Helper()
	st := &mistralStub{jobStatus: BatchStatusSuccess}
	st.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		defer st.mu.Unlock()
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/v1/files"):
			if err := r.ParseMultipartForm(16 << 20); err != nil {
				t.Errorf("parse multipart: %v", err)
				http.Error(w, "bad form", http.StatusBadRequest)
				return
			}
			if got := r.FormValue("purpose"); got != "batch" {
				t.Errorf("purpose = %q, want %q", got, "batch")
			}
			f, _, err := r.FormFile("file")
			if err != nil {
				t.Errorf("form file: %v", err)
				http.Error(w, "no file", http.StatusBadRequest)
				return
			}
			bd, _ := io.ReadAll(f)
			_ = f.Close()
			st.uploads = append(st.uploads, string(bd))
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "file-123"})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/v1/batch/jobs"):
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode create: %v", err)
			}
			st.creates = append(st.creates, body)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "job-42", "status": BatchStatusQueued})
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/v1/batch/jobs/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "job-42", "status": st.jobStatus,
				"input_files": []string{"file-123"}, "output_file": "file-out",
			})
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/content"):
			if st.outputStatus != 0 && st.outputStatus != http.StatusOK {
				http.Error(w, "gone", st.outputStatus)
				return
			}
			_, _ = io.WriteString(w, st.results)
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/v1/files/"):
			st.deletes = append(st.deletes, r.URL.Path)
			_, _ = io.WriteString(w, `{}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.Error(w, "nope", http.StatusNotFound)
		}
	}))
	t.Cleanup(st.srv.Close)
	return st
}

func (st *mistralStub) newClient() *BatchClient {
	return NewBatchClient(st.srv.URL, "mistral-small-latest", "k").TagUsage("rss_classify", ChatSourceNote, "mistral")
}

func TestBatchSubmitCreatesJobOverUploadedFile(t *testing.T) {
	st := newMistralStub(t)
	c := st.newClient()

	jobID, err := c.Submit(context.Background(), []BatchRequest{
		{CustomID: "11", Messages: []ChatMessage{{Role: "system", Content: "sys"}, {Role: "user", Content: "u1"}}},
		{CustomID: "22", Messages: []ChatMessage{{Role: "user", Content: "u2"}}},
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if jobID != "job-42" {
		t.Fatalf("jobID = %q, want job-42", jobID)
	}

	// The uploaded JSONL must carry one {"custom_id","body"} row per request
	// and the body must NOT contain the model (it is supplied at job
	// creation — a model inside the body is rejected or double-billed by
	// some batch backends).
	if len(st.uploads) != 1 {
		t.Fatalf("uploads = %d, want 1", len(st.uploads))
	}
	lines := strings.Split(strings.TrimSpace(st.uploads[0]), "\n")
	if len(lines) != 2 {
		t.Fatalf("uploaded JSONL must hold one line per request, got %d:\n%s", len(lines), st.uploads[0])
	}
	var row struct {
		CustomID string `json:"custom_id"`
		Body     struct {
			Messages []chatMessage `json:"messages"`
			Model    string        `json:"model"`
		} `json:"body"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &row); err != nil {
		t.Fatalf("decode uploaded row: %v\nraw: %s", err, lines[0])
	}
	if row.CustomID != "11" {
		t.Errorf("custom_id = %q, want 11", row.CustomID)
	}
	if row.Body.Model != "" {
		t.Errorf("body must not carry a model, got %q", row.Body.Model)
	}
	if len(row.Body.Messages) != 2 || row.Body.Messages[0].Role != "system" {
		t.Errorf("messages = %+v", row.Body.Messages)
	}

	// The job creation must reference the uploaded file, the model, and the
	// chat-completions endpoint.
	if len(st.creates) != 1 {
		t.Fatalf("creates = %d, want 1", len(st.creates))
	}
	cr := st.creates[0]
	if files, _ := cr["input_files"].([]any); len(files) != 1 || files[0] != "file-123" {
		t.Errorf("input_files = %v", cr["input_files"])
	}
	if cr["model"] != "mistral-small-latest" {
		t.Errorf("model = %v", cr["model"])
	}
	if cr["endpoint"] != "/v1/chat/completions" {
		t.Errorf("endpoint = %v", cr["endpoint"])
	}
}

func TestBatchSubmitErrors(t *testing.T) {
	t.Parallel()
	// map to keep every failure mode explicit; randomized order exposes
	// hidden coupling between the upload and create legs.
	cases := map[string]struct {
		uploadStatus   int
		createStatus   int
		wantSubmitHits int // successful upload calls before the failure
	}{
		// Empty input is a programming error and must fail before any HTTP.
		"empty request list": {wantSubmitHits: 0},
		// Upload rejection: nothing to clean up, no job created.
		"upload 401": {uploadStatus: http.StatusUnauthorized},
		// Create rejection: the orphaned uploaded file must be deleted so it
		// does not linger in the provider workspace.
		"create 500": {createStatus: http.StatusInternalServerError, wantSubmitHits: 1},
	}
	for name, tc := range cases {
		tc := tc
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var creates, deletes int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/v1/files"):
					if tc.uploadStatus != 0 {
						http.Error(w, "no", tc.uploadStatus)
						return
					}
					_, _ = io.Copy(io.Discard, r.Body)
					_ = json.NewEncoder(w).Encode(map[string]any{"id": "file-123"})
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/v1/batch/jobs"):
					creates++
					http.Error(w, "boom", tc.createStatus)
				case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/v1/files/"):
					deletes++
					_, _ = io.WriteString(w, `{}`)
				default:
					http.Error(w, "nope", http.StatusNotFound)
				}
			}))
			t.Cleanup(srv.Close)
			st := &mistralStub{srv: srv}
			c := NewBatchClient(st.srv.URL, "m", "k")
			reqs := []BatchRequest{{CustomID: "1", Messages: []ChatMessage{{Role: "user", Content: "q"}}}}
			if name == "empty request list" {
				reqs = nil
			}
			_, err := c.Submit(context.Background(), reqs)
			if err == nil {
				t.Fatal("Submit: expected an error")
			}
			// The create leg must be single-shot: a retried job create
			// could double-charge (the batch client skips the retrying
			// transport the direct clients use).
			if creates > 1 {
				t.Errorf("create attempted %d times, want at most 1", creates)
			}
			// When the upload succeeded but the create failed, the orphaned
			// file must be cleaned up behind the error.
			if tc.uploadStatus == 0 && tc.createStatus != 0 && deletes == 0 {
				t.Errorf("orphaned upload was not deleted after create failure")
			}
		})
	}
}

func TestBatchJobStatusClassification(t *testing.T) {
	t.Parallel()
	// The poller's state machine: only SUCCESS counts as finished-with-
	// results, the known failure states count as failed, and everything
	// unknown stays in-flight (a provider status change must never make the
	// poller drop a job silently — the age limit is the backstop).
	cases := map[string]struct {
		status    string
		inFlight  bool
		hasOutput bool
	}{
		"queued":               {status: BatchStatusQueued, inFlight: true},
		"running":              {status: BatchStatusRunning, inFlight: true},
		"success":              {status: BatchStatusSuccess, inFlight: false, hasOutput: true},
		"failed":               {status: BatchStatusFailed, inFlight: false},
		"timeout exceeded":     {status: BatchStatusTimeoutExceeded, inFlight: false},
		"cancelled":            {status: BatchStatusCancelled, inFlight: false},
		"unknown future state": {status: "SOMETHING_NEW", inFlight: true},
	}
	for name, tc := range cases {
		tc := tc
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			j := BatchJob{ID: "j", Status: tc.status}
			if tc.hasOutput {
				j.OutputFile = "f"
			}
			if got := j.InFlight(); got != tc.inFlight {
				t.Errorf("InFlight(%s) = %v, want %v", tc.status, got, tc.inFlight)
			}
		})
	}
}

func TestBatchJobPollErrors(t *testing.T) {
	t.Parallel()
	// A 404 on poll (job pruned provider-side, expired credentials) must
	// surface as an error, not a silent "in-flight" — the caller requeues.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no such job", http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	c := NewBatchClient(srv.URL, "m", "k")
	if _, err := c.Job(context.Background(), "gone"); err == nil {
		t.Fatal("Job: expected an error for 404")
	}
}

func TestBatchResultsParseRowsAndEmitStats(t *testing.T) {
	st := newMistralStub(t)
	c := st.newClient()
	recorded := captureCallStats(t, c)

	// One row per wire shape: a normal completion with usage, a completion
	// whose content arrives as a parts array (the same provider quirk fixed
	// for direct calls), a failed request (row-level error), a non-200
	// inner status, and a 200 with no choices. Plus blank padding lines.
	st.results = strings.Join([]string{
		`{"id":"r1","custom_id":"11","response":{"status_code":200,"body":{"id":"c1","object":"chat.completion","model":"mistral-small-latest","usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15},"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"plain"}}]}},"error":null}`,
		``,
		`{"id":"r2","custom_id":"22","response":{"status_code":200,"body":{"choices":[{"index":0,"message":{"role":"assistant","content":[{"type":"text","text":"part "},{"type":"text","text":"two"}]}}],"usage":{"prompt_tokens":7,"completion_tokens":3,"total_tokens":10}}},"error":null}`,
		`{"id":"r3","custom_id":"33","response":null,"error":{"message":"context length exceeded"}}`,
		`{"id":"r4","custom_id":"44","response":{"status_code":500,"body":{}},"error":null}`,
		`{"id":"r5","custom_id":"55","response":{"status_code":200,"body":{"choices":[]}},"error":null}`,
	}, "\n")

	rows, err := c.Results(context.Background(), "file-out")
	if err != nil {
		t.Fatalf("Results: %v", err)
	}
	want := []BatchResult{
		{CustomID: "11", StatusCode: 200, Content: "plain"},
		{CustomID: "22", StatusCode: 200, Content: "part two"},
		{CustomID: "33", Err: `batch request error: {"message":"context length exceeded"}`},
		{CustomID: "44", Err: "batch request returned 500"},
		{CustomID: "55", Err: "batch completion returned no choices"},
	}
	if diff := cmp.Diff(want, rows); diff != "" {
		t.Errorf("results mismatch (-want +got):\n%s", diff)
	}

	// Ledger: one row per result — tokens from the usage blocks, OK only
	// for the two real completions, routing tags carried from the client.
	if len(*recorded) != 5 {
		t.Fatalf("ledger rows = %d, want 5: %+v", len(*recorded), *recorded)
	}
	if s := (*recorded)[0]; !s.OK || s.PromptTokens != 10 || s.CompletionTokens != 5 || s.TotalTokens != 15 {
		t.Errorf("ledger row 0 = %+v", s)
	}
	if s := (*recorded)[1]; !s.OK || s.TotalTokens != 10 {
		t.Errorf("ledger row 1 (parts array) = %+v", s)
	}
	for i, s := range (*recorded)[2:] {
		if s.OK || s.Error == "" {
			t.Errorf("ledger row %d must be a failure with an error, got %+v", i+2, s)
		}
	}
	for _, s := range *recorded {
		if s.Usage != "rss_classify" || s.Source != ChatSourceNote || s.Provider != "mistral" {
			t.Errorf("ledger routing tags lost: %+v", s)
		}
	}
}

func TestBatchResultsDownloadError(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "expired", http.StatusGone)
	}))
	t.Cleanup(srv.Close)
	c := NewBatchClient(srv.URL, "m", "k")
	if _, err := c.Results(context.Background(), "f"); err == nil {
		t.Fatal("Results: expected an error for 410")
	}
}

func TestBatchDeleteFileBestEffort(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	c := NewBatchClient(srv.URL, "m", "k")
	if err := c.DeleteFile(context.Background(), "f"); err == nil {
		t.Fatal("DeleteFile: expected an error for 404")
	}
}

func TestNewBatchClientFromChatCarriesTags(t *testing.T) {
	t.Parallel()
	chat := NewChatClientWithKey("https://api.mistral.ai", "glm-5", "key").
		TagUsage("rss_summarize", ChatSourceNote, "mistral")
	b := NewBatchClientFromChat(chat)
	if b.BaseURL != chat.BaseURL || b.Model != chat.Model || b.APIKey != chat.APIKey {
		t.Errorf("credentials not carried: %+v", b)
	}
	if b.Usage != "rss_summarize" || b.Source != ChatSourceNote || b.Provider != "mistral" {
		t.Errorf("ledger tags not carried: %+v", b)
	}
	if got := NewBatchClientFromChat(nil); got != nil {
		t.Errorf("NewBatchClientFromChat(nil) = %+v, want nil", got)
	}
}

func TestBatchResultsReadCap(t *testing.T) {
	// A hostile provider must not be able to force an unbounded results
	// read; the cap is lowered for the test.
	old := maxBatchResultsBytes
	maxBatchResultsBytes = 64
	defer func() { maxBatchResultsBytes = old }()

	st := newMistralStub(t)
	st.results = strings.Repeat("x", 128)
	c := st.newClient()
	if _, err := c.Results(context.Background(), "file-out"); err == nil || !strings.Contains(err.Error(), "exceeds limit") {
		t.Errorf("Results error = %v, want a size-limit refusal", err)
	}
}

func TestBatchErrorPreviewIsBounded(t *testing.T) {
	// Error bodies are read through a bounded preview: a multi-megabyte
	// error page must not be read into memory in full.
	big := strings.Repeat("y", 256<<10)
	got := readErrorPreview(strings.NewReader(big))
	if int64(len(got)) > maxMediaErrorResponseBytes {
		t.Errorf("preview read %d bytes, cap is %d", len(got), maxMediaErrorResponseBytes)
	}
	if len(got) == len(big) {
		t.Errorf("preview read the whole %d-byte body", len(big))
	}
}
