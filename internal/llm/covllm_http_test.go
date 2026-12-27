package llm

// Coverage top-up tests for internal/llm: HTTP-backed clients and transports.
// Targets the uncovered error/edge branches in batch.go, gate.go, stream.go,
// stt.go, ocr.go, ollama.go and backend.go. Helpers carry the covllm prefix.

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/internal/config"
)

// --- shared stubs (covllm-prefixed) ---

// covllmRTFunc adapts a function to http.RoundTripper for transport tests.
type covllmRTFunc func(*http.Request) (*http.Response, error)

func (f covllmRTFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// covllmOKResponse builds a minimal 200 response for stub transports.
func covllmOKResponse() *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader("ok")),
		Header:     make(http.Header),
	}
}

// covllmStatusResponse builds a minimal response with the given status.
func covllmStatusResponse(status int) *http.Response {
	return &http.Response{
		StatusCode: status,
		Body:       io.NopCloser(strings.NewReader("err")),
		Header:     make(http.Header),
	}
}

// covllmGateConfig resets config and sets the [llm] throttle/retry knobs for a
// transport test, restoring defaults afterwards.
func covllmGateConfig(t *testing.T, maxConc, cooldownMS, retryAttempts, retryDelayMS int) {
	t.Helper()
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().LLM.MaxConcurrency = maxConc
	config.Get().LLM.RequestCooldownMS = cooldownMS
	config.Get().LLM.RetryAttempts = retryAttempts
	config.Get().LLM.RetryDelayMS = retryDelayMS
}

// covllmReader is an io.Reader that http.NewRequest does NOT recognize, so the
// resulting request has GetBody == nil (exercising the transport's rewind net).
type covllmReader struct {
	s string
	i int
}

func (r *covllmReader) Read(p []byte) (int, error) {
	if r.i >= len(r.s) {
		return 0, io.EOF
	}
	n := copy(p, r.s[r.i:])
	r.i += n
	return n, nil
}

// covllmErrReader always fails, to exercise the body-read error branch.
type covllmErrReader struct{}

func (covllmErrReader) Read(p []byte) (int, error) { return 0, errors.New("read boom") }

// covllmDeadURL returns the URL of an already-closed server so dials fail fast
// with connection-refused (no real network, no retry storm with fastRetries).
func covllmDeadURL(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close()
	return url
}

// --- SuggestTags (was 0%) ---

// TestCovllmSuggestTags covers the auto-tagger's happy path (default limits
// applied, structured JSON parsed) and its two failure branches. Failure mode
// prevented: a tagging call that silently returned empty tags on a parse error
// would degrades every note's discoverability without any visible error.
func TestCovllmSuggestTags(t *testing.T) {
	t.Run("happy path parses structured tags", func(t *testing.T) {
		fastRetries(t)
		var gotBody string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			bd, _ := io.ReadAll(r.Body)
			gotBody = string(bd)
			_, _ = w.Write([]byte(chatReply(`{"existing_tags":["go"],"new_tags":["cli"]}`, "")))
		}))
		t.Cleanup(srv.Close)

		c := NewChatClient(srv.URL, "tag-model")
		out, err := c.SuggestTags(AutoTagSuggestionInput{
			Title: "My note", Body: "body text",
			ExistingTags: []string{"go", "web"}, CurrentTags: []string{"go"},
			// MaxExisting/MaxNew/MaxTotal left zero → defaults must apply.
		})
		if err != nil {
			t.Fatalf("SuggestTags: %v", err)
		}
		if len(out.ExistingTags) != 1 || out.ExistingTags[0] != "go" {
			t.Errorf("ExistingTags = %v, want [go]", out.ExistingTags)
		}
		if len(out.NewTags) != 1 || out.NewTags[0] != "cli" {
			t.Errorf("NewTags = %v, want [cli]", out.NewTags)
		}
		// The user payload must carry the note context for the model.
		if !strings.Contains(gotBody, "My note") || !strings.Contains(gotBody, "existing_tags") {
			t.Errorf("request body missing note context: %s", gotBody)
		}
	})

	t.Run("complete error propagates", func(t *testing.T) {
		fastRetries(t)
		srv := newChatServer(t, http.StatusInternalServerError, `{"error":"boom"}`)
		c := NewChatClient(srv.URL, "m")
		if _, err := c.SuggestTags(AutoTagSuggestionInput{Title: "t"}); err == nil {
			t.Error("SuggestTags must propagate the completion error")
		}
	})

	t.Run("non-JSON reply is a decode error", func(t *testing.T) {
		fastRetries(t)
		// Assistant content that is not a JSON object at all.
		srv := newChatServer(t, http.StatusOK, chatReply("this is not json", ""))
		c := NewChatClient(srv.URL, "m")
		if _, err := c.SuggestTags(AutoTagSuggestionInput{Title: "t"}); err == nil {
			t.Error("SuggestTags must fail when the reply is not a JSON object")
		}
	})
}

// TestCovllmGenerateSubTasksCompleteError covers the subtask generator's
// completion-error branch. Failure mode prevented: a backend failure must
// surface to the caller (so the job retries) rather than yield empty subtasks.
func TestCovllmGenerateSubTasksCompleteError(t *testing.T) {
	fastRetries(t)
	srv := newChatServer(t, http.StatusInternalServerError, `{"error":"boom"}`)
	c := NewChatClient(srv.URL, "m")
	if _, err := c.GenerateSubTasks(SubTaskGenerationInput{Title: "t"}); err == nil {
		t.Error("GenerateSubTasks must propagate the completion error")
	}
}

// TestCovllmGenerateEmbeddingErrors covers the embedding client's network and
// non-200 branches. Failure mode prevented: an embedding failure must return an
// error so the caller skips indexing, not a nil vector that corrupts VSS.
func TestCovllmGenerateEmbeddingErrors(t *testing.T) {
	t.Run("non-200 status", func(t *testing.T) {
		fastRetries(t)
		srv := newChatServer(t, http.StatusInternalServerError, `{"error":"boom"}`)
		c := &EmbeddingClient{BaseURL: srv.URL, Model: "emb", http: newLLMHTTPClient()}
		if _, err := c.GenerateEmbedding("hello"); err == nil {
			t.Error("GenerateEmbedding on HTTP 500 must return an error")
		}
	})
	t.Run("network failure", func(t *testing.T) {
		fastRetries(t)
		c := &EmbeddingClient{BaseURL: covllmDeadURL(t), Model: "emb", http: newLLMHTTPClient()}
		if _, err := c.GenerateEmbedding("hello"); err == nil {
			t.Error("GenerateEmbedding to a dead backend must return an error")
		}
	})
}

// --- backend.go lease paths ---

// TestCovllmChatClientBeginBackendUseNonKeyed covers the non-keyed ChatClient
// lease path (keyed clients were already tested). Failure mode prevented: a
// local chat client that never registered a lease would let the idle-stop
// fire mid-request and unload the model under an in-flight completion.
func TestCovllmChatClientBeginBackendUseNonKeyed(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().LLM.StopBackendOnIdle = false // no shutdown HTTP; just exercise the lease

	c := NewChatClient("http://covllm-chat.local", "covllm-nonkeyed-model")
	release := c.BeginBackendUse()
	if release == nil {
		t.Fatal("non-keyed ChatClient.BeginBackendUse must return a release func")
	}
	release()
}

// TestCovllmOCRClientBeginBackendUse covers the OCR client lease path (was
// 0%). Failure mode prevented: an OCR client that skipped the lease would let
// the vision model be unloaded while an image is being processed.
func TestCovllmOCRClientBeginBackendUse(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().LLM.StopBackendOnIdle = false

	c := NewOCRClient("http://covllm-ocr.local", "covllm-ocr-model")
	release := c.BeginBackendUse()
	if release == nil {
		t.Fatal("OCRClient.BeginBackendUse must return a release func")
	}
	release()
}

// --- batch.go error branches ---

// TestCovllmBatchCreateRequestErrors covers the request-construction error
// branch shared by every batch method (an unparseable base URL). Failure mode
// prevented: a malformed note-sourced provider URL must fail fast with a clear
// error rather than a confusing dial error deep in the transport.
func TestCovllmBatchCreateRequestErrors(t *testing.T) {
	ctx := context.Background()
	b := NewBatchClient("://bad-url", "m", "k")
	reqs := []BatchRequest{{CustomID: "1", Messages: []ChatMessage{{Role: "user", Content: "hi"}}}}

	if _, err := b.uploadRequests(ctx, reqs); err == nil {
		t.Error("uploadRequests with bad base URL must error")
	}
	if _, err := b.createJob(ctx, "file-1"); err == nil {
		t.Error("createJob with bad base URL must error")
	}
	if _, err := b.Job(ctx, "job-1"); err == nil {
		t.Error("Job with bad base URL must error")
	}
	if _, err := b.Results(ctx, "file-1"); err == nil {
		t.Error("Results with bad base URL must error")
	}
	if err := b.DeleteFile(ctx, "file-1"); err == nil {
		t.Error("DeleteFile with bad base URL must error")
	}
}

// TestCovllmBatchNetworkErrors covers the dial-failure branch of every batch
// method against a closed server (the batch client has no retry transport, so
// these fail fast). Failure mode prevented: a network blip must surface as an
// error so the caller re-queues, not hang or panic.
func TestCovllmBatchNetworkErrors(t *testing.T) {
	ctx := context.Background()
	dead := covllmDeadURL(t)
	b := NewBatchClient(dead, "m", "k")
	reqs := []BatchRequest{{CustomID: "1", Messages: []ChatMessage{{Role: "user", Content: "hi"}}}}

	if _, err := b.uploadRequests(ctx, reqs); err == nil {
		t.Error("uploadRequests to dead backend must error")
	}
	if _, err := b.createJob(ctx, "file-1"); err == nil {
		t.Error("createJob to dead backend must error")
	}
	if _, err := b.Job(ctx, "job-1"); err == nil {
		t.Error("Job to dead backend must error")
	}
	if _, err := b.Results(ctx, "file-1"); err == nil {
		t.Error("Results to dead backend must error")
	}
	if err := b.DeleteFile(ctx, "file-1"); err == nil {
		t.Error("DeleteFile to dead backend must error")
	}
}

// TestCovllmBatchHTTPStatusErrors covers the non-200 branch of every batch
// method. Failure mode prevented: a provider rejection (4xx/5xx) must surface
// with the status and body so the operator can diagnose it.
func TestCovllmBatchHTTPStatusErrors(t *testing.T) {
	ctx := context.Background()
	srv := newChatServer(t, http.StatusBadRequest, `{"error":"bad request"}`)
	b := NewBatchClient(srv.URL, "m", "k")
	reqs := []BatchRequest{{CustomID: "1", Messages: []ChatMessage{{Role: "user", Content: "hi"}}}}

	if _, err := b.uploadRequests(ctx, reqs); err == nil {
		t.Error("uploadRequests on HTTP 400 must error")
	}
	if _, err := b.createJob(ctx, "file-1"); err == nil {
		t.Error("createJob on HTTP 400 must error")
	}
	if _, err := b.Job(ctx, "job-1"); err == nil {
		t.Error("Job on HTTP 400 must error")
	}
	if _, err := b.Results(ctx, "file-1"); err == nil {
		t.Error("Results on HTTP 400 must error")
	}
	if err := b.DeleteFile(ctx, "file-1"); err == nil {
		t.Error("DeleteFile on HTTP 400 must error")
	}
}

// TestCovllmBatchDecodeAndEmptyIDErrors covers the malformed-response and
// missing-id branches of upload/create/poll. Failure mode prevented: a
// provider returning a truncated or id-less body must be caught here rather
// than producing a job over an empty file id.
func TestCovllmBatchDecodeAndEmptyIDErrors(t *testing.T) {
	ctx := context.Background()
	reqs := []BatchRequest{{CustomID: "1", Messages: []ChatMessage{{Role: "user", Content: "hi"}}}}

	t.Run("upload decode error", func(t *testing.T) {
		srv := newChatServer(t, http.StatusOK, `not-json`)
		b := NewBatchClient(srv.URL, "m", "k")
		if _, err := b.uploadRequests(ctx, reqs); err == nil {
			t.Error("uploadRequests with malformed body must error")
		}
	})
	t.Run("upload missing file id", func(t *testing.T) {
		srv := newChatServer(t, http.StatusOK, `{}`)
		b := NewBatchClient(srv.URL, "m", "k")
		if _, err := b.uploadRequests(ctx, reqs); err == nil {
			t.Error("uploadRequests with no file id must error")
		}
	})
	t.Run("createJob decode error", func(t *testing.T) {
		srv := newChatServer(t, http.StatusOK, `not-json`)
		b := NewBatchClient(srv.URL, "m", "k")
		if _, err := b.createJob(ctx, "file-1"); err == nil {
			t.Error("createJob with malformed body must error")
		}
	})
	t.Run("createJob missing job id", func(t *testing.T) {
		srv := newChatServer(t, http.StatusOK, `{}`)
		b := NewBatchClient(srv.URL, "m", "k")
		if _, err := b.createJob(ctx, "file-1"); err == nil {
			t.Error("createJob with no job id must error")
		}
	})
	t.Run("Job decode error", func(t *testing.T) {
		srv := newChatServer(t, http.StatusOK, `not-json`)
		b := NewBatchClient(srv.URL, "m", "k")
		if _, err := b.Job(ctx, "job-1"); err == nil {
			t.Error("Job with malformed body must error")
		}
	})
	t.Run("Results malformed JSONL line", func(t *testing.T) {
		// A 200 whose body has one well-formed row and one broken row.
		srv := newChatServer(t, http.StatusOK, "{\"custom_id\":\"1\",\"response\":{\"status_code\":200,\"body\":{\"choices\":[{\"message\":{\"content\":\"ok\"}}]}}}\n{bad-line\n")
		b := NewBatchClient(srv.URL, "m", "k")
		if _, err := b.Results(ctx, "file-1"); err == nil {
			t.Error("Results with a malformed JSONL line must error")
		}
	})
}

// TestCovllmBatchResultFromRowNeither covers the result-row branch where a row
// carries neither a response nor an error. Failure mode prevented: a malformed
// result row must be reported as a per-request failure, not silently dropped.
func TestCovllmBatchResultFromRowNeither(t *testing.T) {
	b := NewBatchClient("http://covllm-batch.local", "m", "k")
	row := batchResultRow{CustomID: "row-1"} // Response nil, Error nil
	res := b.resultFromRow(row)
	if res.Err == "" {
		t.Error("a row with neither response nor error must yield a per-request error")
	}
	if res.CustomID != "row-1" {
		t.Errorf("CustomID = %q, want row-1", res.CustomID)
	}
}

// --- gate.go RoundTrip edge branches ---

// TestCovllmGateBodyRewind covers the transport's body-rewind safety net for
// callers whose requests lack GetBody. Failure mode prevented: a retried
// request with a consumed body would send an empty payload to the backend.
func TestCovllmGateBodyRewind(t *testing.T) {
	covllmGateConfig(t, 0, 0, 0, 0)
	tt := &throttledTransport{base: covllmRTFunc(func(r *http.Request) (*http.Response, error) {
		return covllmOKResponse(), nil
	})}
	// Custom reader → http.NewRequest leaves GetBody nil.
	req, err := http.NewRequest(http.MethodPost, "http://gate-rewind.local/x", &covllmReader{s: "payload"})
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if req.GetBody != nil {
		t.Fatal("test precondition: custom reader must leave GetBody nil")
	}
	resp, err := tt.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	_ = resp.Body.Close()
	// The safety net must have installed a GetBody for potential retries.
	if req.GetBody == nil {
		t.Error("transport must install GetBody when rewinding a body")
	}
}

// TestCovllmGateBodyReadError covers the branch where reading the request body
// fails. Failure mode prevented: a broken body reader must surface an error,
// not send a partial payload.
func TestCovllmGateBodyReadError(t *testing.T) {
	covllmGateConfig(t, 0, 0, 0, 0)
	tt := &throttledTransport{base: covllmRTFunc(func(r *http.Request) (*http.Response, error) {
		return covllmOKResponse(), nil
	})}
	req, err := http.NewRequest(http.MethodPost, "http://gate-readerr.local/x", covllmErrReader{})
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if _, err := tt.RoundTrip(req); err == nil {
		t.Error("RoundTrip with a failing body reader must return an error")
	}
}

// TestCovllmGateCooldownCancel covers the cooldown wait being aborted by a
// cancelled context. Failure mode prevented: a shut-down caller must not keep
// burning cooldown time (nor hold a concurrency slot) after cancellation.
func TestCovllmGateCooldownCancel(t *testing.T) {
	covllmGateConfig(t, 0, 5000, 0, 0) // 5s cooldown
	tt := &throttledTransport{base: covllmRTFunc(func(r *http.Request) (*http.Response, error) {
		return covllmOKResponse(), nil
	})}

	// First request to this host sets the gate's lastFinish timestamp.
	req1, _ := http.NewRequest(http.MethodGet, "http://gate-cooldown.local/a", nil)
	resp1, err := tt.RoundTrip(req1)
	if err != nil {
		t.Fatalf("first RoundTrip: %v", err)
	}
	_ = resp1.Body.Close()

	// Second request with an already-cancelled context must abort the cooldown
	// wait immediately rather than sleeping out the 5s gap.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req2, _ := http.NewRequest(http.MethodGet, "http://gate-cooldown.local/b", nil)
	req2 = req2.WithContext(ctx)
	start := time.Now()
	_, err = tt.RoundTrip(req2)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("RoundTrip err = %v, want context.Canceled", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("cancelled cooldown took %v, want prompt abort", elapsed)
	}
}

// TestCovllmGateAttemptCtxCancel covers the attempt-loop's context check (a
// request cancelled before any attempt). Failure mode prevented: a cancelled
// request must never reach the backend.
func TestCovllmGateAttemptCtxCancel(t *testing.T) {
	covllmGateConfig(t, 0, 0, 0, 0) // no cooldown so we reach the attempt loop
	var baseCalled bool
	tt := &throttledTransport{base: covllmRTFunc(func(r *http.Request) (*http.Response, error) {
		baseCalled = true
		return covllmOKResponse(), nil
	})}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req, _ := http.NewRequest(http.MethodGet, "http://gate-attempt.local/x", nil)
	req = req.WithContext(ctx)
	if _, err := tt.RoundTrip(req); !errors.Is(err, context.Canceled) {
		t.Errorf("RoundTrip err = %v, want context.Canceled", err)
	}
	if baseCalled {
		t.Error("a pre-cancelled request must not reach the base transport")
	}
}

// TestCovllmGateGetBodyRetryError covers the branch where rewinding the body
// for a retry fails. Failure mode prevented: a one-shot body that cannot be
// rewound must abort the retry with a clear error, not resend a stale body.
func TestCovllmGateGetBodyRetryError(t *testing.T) {
	covllmGateConfig(t, 0, 0, 1, 0) // one retry, no delay
	tt := &throttledTransport{base: covllmRTFunc(func(r *http.Request) (*http.Response, error) {
		return covllmStatusResponse(http.StatusInternalServerError), nil // always 500 → retry
	})}
	req, err := http.NewRequest(http.MethodPost, "http://gate-rewinderr.local/x", strings.NewReader("x"))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	// Force the rewind to fail on the retry attempt.
	req.GetBody = func() (io.ReadCloser, error) { return nil, errors.New("rewind boom") }
	if _, err := tt.RoundTrip(req); err == nil || !strings.Contains(err.Error(), "rewind") {
		t.Errorf("RoundTrip err = %v, want a rewind failure", err)
	}
}

// TestCovllmGateNegativeRetry covers the defensive branch where a negative
// retry count means the attempt loop never runs. Failure mode prevented: a
// misconfigured (negative) retry count must yield a clean error, not a panic
// or a silent success.
func TestCovllmGateNegativeRetry(t *testing.T) {
	covllmGateConfig(t, 0, 0, -1, 0) // negative → loop never executes
	var baseCalled bool
	tt := &throttledTransport{base: covllmRTFunc(func(r *http.Request) (*http.Response, error) {
		baseCalled = true
		return covllmOKResponse(), nil
	})}
	req, _ := http.NewRequest(http.MethodGet, "http://gate-negretry.local/x", nil)
	if _, err := tt.RoundTrip(req); err == nil {
		t.Error("negative retry count must yield an error, not a silent success")
	}
	if baseCalled {
		t.Error("with a negative retry count the base transport must never be called")
	}
}

// --- stt.go RunSTT branches ---

// TestCovllmSTTRunSTTBranches covers the transcription client's extension
// fallback and its request/status/decode error branches. Failure mode
// prevented: an audio upload must carry a sensible filename extension and
// surface backend failures so the caller re-queues the transcription.
func TestCovllmSTTRunSTTBranches(t *testing.T) {
	t.Run("empty extension defaults to .wav", func(t *testing.T) {
		fastRetries(t)
		var gotFilename string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := r.ParseMultipartForm(1 << 20); err == nil {
				if f, hdr, err := r.FormFile("file"); err == nil {
					gotFilename = hdr.Filename
					_ = f.Close()
				}
			}
			_, _ = w.Write([]byte(`{"text":"hello"}`))
		}))
		t.Cleanup(srv.Close)
		c := NewSTTClient(srv.URL, "whisper", "")
		text, err := c.RunSTT([]byte("audio-bytes"), "noextension") // no .ext
		if err != nil {
			t.Fatalf("RunSTT: %v", err)
		}
		if text != "hello" {
			t.Errorf("RunSTT text = %q, want hello", text)
		}
		if gotFilename != "audio.wav" {
			t.Errorf("uploaded filename = %q, want audio.wav (default ext)", gotFilename)
		}
	})

	t.Run("bad base URL request construction", func(t *testing.T) {
		c := NewSTTClient("://bad-url", "m", "")
		if _, err := c.RunSTT([]byte("a"), "f.wav"); err == nil {
			t.Error("RunSTT with bad base URL must error")
		}
	})

	t.Run("network failure", func(t *testing.T) {
		fastRetries(t)
		c := NewSTTClient(covllmDeadURL(t), "m", "")
		if _, err := c.RunSTT([]byte("a"), "f.wav"); err == nil {
			t.Error("RunSTT to dead backend must error")
		}
	})

	t.Run("non-200 status", func(t *testing.T) {
		fastRetries(t)
		srv := newChatServer(t, http.StatusInternalServerError, `{"error":"boom"}`)
		c := NewSTTClient(srv.URL, "m", "")
		if _, err := c.RunSTT([]byte("a"), "f.wav"); err == nil {
			t.Error("RunSTT on HTTP 500 must error")
		}
	})

	t.Run("decode error", func(t *testing.T) {
		fastRetries(t)
		srv := newChatServer(t, http.StatusOK, `not-json`)
		c := NewSTTClient(srv.URL, "m", "")
		if _, err := c.RunSTT([]byte("a"), "f.wav"); err == nil {
			t.Error("RunSTT with malformed response must error")
		}
	})
}

// --- ocr.go RunOCR branches ---

// TestCovllmOCRRunOCRErrors covers the vision client's decode-error and
// empty-choices branches. Failure mode prevented: a malformed or empty vision
// response must surface an error, not silently index empty OCR text.
func TestCovllmOCRRunOCRErrors(t *testing.T) {
	png := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A}

	t.Run("decode error", func(t *testing.T) {
		fastRetries(t)
		srv := newChatServer(t, http.StatusOK, `not-json`)
		c := NewOCRClient(srv.URL, "vision")
		if _, err := c.RunOCR(png); err == nil {
			t.Error("RunOCR with malformed response must error")
		}
	})

	t.Run("no choices", func(t *testing.T) {
		fastRetries(t)
		srv := newChatServer(t, http.StatusOK, `{"choices":[]}`)
		c := NewOCRClient(srv.URL, "vision")
		if _, err := c.RunOCR(png); err == nil {
			t.Error("RunOCR with empty choices must error")
		}
	})
}

// --- stream.go doCompleteStream edge branches ---

// TestCovllmStreamSendsAPIKey covers the streaming client's Authorization
// header branch. Failure mode prevented: a keyed remote provider would reject
// unauthenticated streams with a 401.
func TestCovllmStreamSendsAPIKey(t *testing.T) {
	fastRetries(t)
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(streamFrame(chatStreamChoiceDelta{Content: "hi"}) + "data: [DONE]\n\n"))
	}))
	t.Cleanup(srv.Close)

	c := NewChatClientWithKey(srv.URL, "m", "sk-stream")
	answer, _, err := c.CompleteStream([]ChatMessage{{Role: "user", Content: "hi"}}, nil)
	if err != nil {
		t.Fatalf("CompleteStream: %v", err)
	}
	if answer != "hi" {
		t.Errorf("answer = %q, want hi", answer)
	}
	if gotAuth != "Bearer sk-stream" {
		t.Errorf("Authorization = %q, want Bearer sk-stream", gotAuth)
	}
}

// TestCovllmStreamNetworkError covers the streaming dial-failure branch.
// Failure mode prevented: a dead backend must abort the stream with an error
// rather than hang the archive-chat handler.
func TestCovllmStreamNetworkError(t *testing.T) {
	fastRetries(t)
	c := NewChatClient(covllmDeadURL(t), "m")
	if _, _, err := c.CompleteStream([]ChatMessage{{Role: "user", Content: "hi"}}, nil); err == nil {
		t.Error("CompleteStream to a dead backend must return an error")
	}
}

// TestCovllmStreamToleratesNonDataLines covers the SSE reader skipping lines
// that are not "data:" frames (event/comments). Failure mode prevented: a
// keep-alive or event line must not corrupt or abort the answer stream.
func TestCovllmStreamToleratesNonDataLines(t *testing.T) {
	fastRetries(t)
	srv := newStreamStub(t, []string{
		"event: message\n\n", // not a data line → skipped
		": comment\n\n",      // SSE comment → skipped
		streamFrame(chatStreamChoiceDelta{Content: "real"}),
	}, "", true)
	c := NewChatClient(srv.URL, "m")
	answer, _, err := c.CompleteStream([]ChatMessage{{Role: "user", Content: "hi"}}, nil)
	if err != nil {
		t.Fatalf("CompleteStream: %v", err)
	}
	if answer != "real" {
		t.Errorf("answer = %q, want real", answer)
	}
}

// TestCovllmStreamToleratesBadFrames covers the SSE reader skipping a data
// frame that fails to parse as JSON. Failure mode prevented: one malformed
// keep-alive frame must not drop the whole answer.
func TestCovllmStreamToleratesBadFrames(t *testing.T) {
	fastRetries(t)
	srv := newStreamStub(t, []string{
		"data: {not-valid-json\n\n", // unparseable frame → skipped
		streamFrame(chatStreamChoiceDelta{Content: "good"}),
	}, "", true)
	c := NewChatClient(srv.URL, "m")
	answer, _, err := c.CompleteStream([]ChatMessage{{Role: "user", Content: "hi"}}, nil)
	if err != nil {
		t.Fatalf("CompleteStream: %v", err)
	}
	if answer != "good" {
		t.Errorf("answer = %q, want good", answer)
	}
}

// TestCovllmStreamDeltaAbortBranches covers the three places a consumer error
// aborts the stream: a reasoning_content delta, a reasoning delta, and an
// inline-think thinking delta. Failure mode prevented: a disconnected client
// must stop the stream read promptly from every delta kind.
func TestCovllmStreamDeltaAbortBranches(t *testing.T) {
	abort := errors.New("client gone")
	cases := map[string]struct {
		frame string
	}{
		// reasoning_content field delta aborts.
		"reasoning_content": {frame: streamFrame(chatStreamChoiceDelta{ReasoningContent: "r"})},
		// reasoning field delta aborts.
		"reasoning": {frame: streamFrame(chatStreamChoiceDelta{Reasoning: "r"})},
		// inline <think> block produces a thinking delta that aborts.
		"inline think": {frame: streamFrame(chatStreamChoiceDelta{Content: "<think>x</think>"})},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			fastRetries(t)
			srv := newStreamStub(t, []string{tc.frame}, "", true)
			c := NewChatClient(srv.URL, "m")
			_, _, err := c.CompleteStream([]ChatMessage{{Role: "user", Content: "hi"}},
				func(ChatDelta) error { return abort })
			if !errors.Is(err, abort) {
				t.Errorf("CompleteStream err = %v, want the consumer abort", err)
			}
		})
	}
}

// TestCovllmStreamFlushAbort covers the branch where the final flush (stream
// ended without [DONE], holding back a partial tag) is aborted by the consumer.
// Failure mode prevented: a client that leaves mid-flush must still terminate
// the read instead of being ignored.
func TestCovllmStreamFlushAbort(t *testing.T) {
	fastRetries(t)
	abort := errors.New("client gone")
	// Content ends with a partial open tag "<thi" that the splitter holds back;
	// with no [DONE] the flush emits it, and the consumer aborts on that flush.
	srv := newStreamStub(t, []string{streamFrame(chatStreamChoiceDelta{Content: "abc<thi"})}, "", false)
	c := NewChatClient(srv.URL, "m")
	calls := 0
	_, _, err := c.CompleteStream([]ChatMessage{{Role: "user", Content: "hi"}},
		func(ChatDelta) error {
			calls++
			if calls == 2 { // first call is the "abc" content; second is the flush
				return abort
			}
			return nil
		})
	if !errors.Is(err, abort) {
		t.Errorf("CompleteStream err = %v, want the consumer abort on flush", err)
	}
}
