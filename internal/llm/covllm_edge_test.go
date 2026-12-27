package llm

// Coverage top-up tests for internal/llm: remaining cheap-to-cover branches
// that need precise stimuli (4xx vs 5xx through the retrying transport,
// request-construction failures, a contended concurrency slot, and the
// original MaxEmbeddingChars closure). Helpers carry the covllm prefix.

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/config"
)

// TestCovllmGenerateEmbeddingDecodeAndNoData covers the embedding client's
// decode-error and empty-data branches (a 200 the transport passes through).
// Failure mode prevented: a malformed or empty embedding response must surface
// an error so the caller skips indexing instead of storing a nil vector.
func TestCovllmGenerateEmbeddingDecodeAndNoData(t *testing.T) {
	t.Run("decode error", func(t *testing.T) {
		fastRetries(t)
		srv := newChatServer(t, http.StatusOK, `not-json`)
		c := &EmbeddingClient{BaseURL: srv.URL, Model: "emb", http: newLLMHTTPClient()}
		if _, err := c.GenerateEmbedding("hello"); err == nil {
			t.Error("GenerateEmbedding with malformed 200 body must error")
		}
	})
	t.Run("no embedding data", func(t *testing.T) {
		fastRetries(t)
		srv := newChatServer(t, http.StatusOK, `{"data":[]}`)
		c := &EmbeddingClient{BaseURL: srv.URL, Model: "emb", http: newLLMHTTPClient()}
		if _, err := c.GenerateEmbedding("hello"); err == nil {
			t.Error("GenerateEmbedding with empty data array must error")
		}
	})
}

// TestCovllmSTTNon200Status covers the transcription client's own non-200
// branch using a 4xx (the retrying transport passes 4xx through untouched,
// unlike 5xx which it converts to an error). Failure mode prevented: a provider
// rejection must surface the status/body so the operator can diagnose it.
func TestCovllmSTTNon200Status(t *testing.T) {
	fastRetries(t)
	srv := newChatServer(t, http.StatusBadRequest, `{"error":"bad audio"}`)
	c := NewSTTClient(srv.URL, "m", "")
	if _, err := c.RunSTT([]byte("a"), "f.wav"); err == nil {
		t.Error("RunSTT on HTTP 400 must return an error")
	}
}

// TestCovllmBatchJobSuccess covers the batch poll's success path (job id is
// overwritten with the polled id). Failure mode prevented: a poll that returned
// an empty id would break the caller's job-tracking key.
func TestCovllmBatchJobSuccess(t *testing.T) {
	srv := newChatServer(t, http.StatusOK, `{"id":"job-1","status":"SUCCESS","output_file":"out-1"}`)
	b := NewBatchClient(srv.URL, "m", "k")
	job, err := b.Job(context.Background(), "job-1")
	if err != nil {
		t.Fatalf("Job: %v", err)
	}
	if job.ID != "job-1" || job.Status != BatchStatusSuccess || job.OutputFile != "out-1" {
		t.Errorf("Job = %+v, want id=job-1 status=SUCCESS output=out-1", job)
	}
	if job.InFlight() {
		t.Error("a SUCCESS job must not report in-flight")
	}
}

// TestCovllmGateGetBodyCalledOnRetry covers the rewind closure actually being
// invoked on a retry (the safety-net-installed GetBody). Failure mode
// prevented: a retried request must resend the full body, not an empty one.
func TestCovllmGateGetBodyCalledOnRetry(t *testing.T) {
	covllmGateConfig(t, 0, 0, 1, 0) // one retry, no delay
	calls := 0
	tt := &throttledTransport{base: covllmRTFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return covllmStatusResponse(http.StatusInternalServerError), nil // fail → retry
		}
		// On the retry the body must have been rewound to the full payload.
		bd, _ := io.ReadAll(r.Body)
		if string(bd) != "payload" {
			t.Errorf("retried body = %q, want %q (rewind failed)", bd, "payload")
		}
		return covllmOKResponse(), nil
	})}
	// Custom reader → GetBody initially nil; the safety net installs it.
	req, err := http.NewRequest(http.MethodPost, "http://gate-getbody.local/x", &covllmReader{s: "payload"})
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := tt.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	_ = resp.Body.Close()
	if calls != 2 {
		t.Errorf("base called %d times, want 2 (initial + retry)", calls)
	}
}

// TestCovllmGateSlotQueueCancel covers the branch where a request cancelled
// while queued for a concurrency slot aborts. Failure mode prevented: a
// shut-down caller must not keep waiting for a slot held by a wedged request.
func TestCovllmGateSlotQueueCancel(t *testing.T) {
	covllmGateConfig(t, 1, 0, 0, 0) // MaxConcurrency=1
	entered := make(chan struct{})
	release := make(chan struct{})
	tt := &throttledTransport{base: covllmRTFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/a" {
			close(entered) // signal: first request now holds the only slot
			<-release      // block until the test lets it finish
		}
		return covllmOKResponse(), nil
	})}

	done := make(chan error, 1)
	go func() {
		req1, _ := http.NewRequest(http.MethodGet, "http://gate-slot.local/a", nil)
		_, err := tt.RoundTrip(req1)
		done <- err
	}()
	<-entered // wait until req1 holds the slot and is inside the base transport

	// Second request, pre-cancelled, queues for the held slot and must abort.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req2, _ := http.NewRequest(http.MethodGet, "http://gate-slot.local/b", nil)
	req2 = req2.WithContext(ctx)
	if _, err := tt.RoundTrip(req2); !errors.Is(err, context.Canceled) {
		t.Errorf("queued request err = %v, want context.Canceled", err)
	}

	close(release)
	if err := <-done; err != nil {
		t.Errorf("first request: %v", err)
	}
}

// TestCovllmMaxEmbeddingCharsDefault covers the original MaxEmbeddingChars
// closure (other tests swap the var out). Failure mode prevented: a config read
// that ignored embedding_max_chars would truncate embeddings at the wrong size.
func TestCovllmMaxEmbeddingCharsDefault(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().LLM.EmbeddingMaxChars = 12345
	if got := MaxEmbeddingChars(); got != 12345 {
		t.Errorf("MaxEmbeddingChars() = %d, want 12345 (from config)", got)
	}
	// With the original closure in place, a short input passes through unchanged.
	if got := TruncateForEmbedding("short"); got != "short" {
		t.Errorf("TruncateForEmbedding(short) = %q, want short", got)
	}
}

// TestCovllmDoCompleteCreateRequestError covers the non-streaming completion's
// request-construction error branch (unparseable base URL). Failure mode
// prevented: a malformed note-sourced provider URL must fail fast and clearly.
func TestCovllmDoCompleteCreateRequestError(t *testing.T) {
	c := NewChatClient("://bad-url", "m")
	if _, err := c.Complete([]ChatMessage{{Role: "user", Content: "hi"}}); err == nil {
		t.Error("Complete with bad base URL must return an error")
	}
}

// TestCovllmDoCompleteStreamCreateRequestError covers the streaming
// completion's request-construction error branch. Failure mode prevented: a
// malformed provider URL must abort the stream setup with a clear error.
func TestCovllmDoCompleteStreamCreateRequestError(t *testing.T) {
	c := NewChatClient("://bad-url", "m")
	if _, _, err := c.CompleteStream([]ChatMessage{{Role: "user", Content: "hi"}}, nil); err == nil {
		t.Error("CompleteStream with bad base URL must return an error")
	}
}

// TestCovllmChatClientNon200Status covers the non-streaming completion's own
// non-200 branch via a 4xx (passed through by the retrying transport).
// Failure mode prevented: a provider 4xx must surface the URL, status, and body
// so base-URL mismatches are diagnosable.
func TestCovllmChatClientNon200Status(t *testing.T) {
	fastRetries(t)
	srv := newChatServer(t, http.StatusNotFound, `{"error":{"message":"Not Found","code":404}}`)
	c := NewChatClient(srv.URL, "m")
	_, err := c.Complete([]ChatMessage{{Role: "user", Content: "hi"}})
	if err == nil {
		t.Fatal("Complete on HTTP 404 must return an error")
	}
	if !strings.Contains(err.Error(), "404") {
		t.Errorf("error must include the status code, got %v", err)
	}
}
