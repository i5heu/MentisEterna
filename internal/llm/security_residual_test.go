package llm

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/internal/config"
)

// Regression tests for the residual hardening findings: cancellation-blind
// LLM requests (M-3 residual), unbounded success-path response reads (M-14
// residual), and the idle-stop guard for note-sourced clients.

// blockingServer returns a server that flushes a 200 header and then blocks
// until the client's request context is canceled (or a safety timeout fires).
// The started channel closes once the handler is entered.
func blockingServer(t *testing.T) (*httptest.Server, <-chan struct{}) {
	t.Helper()
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		close(started)
		select {
		case <-r.Context().Done():
		case <-time.After(15 * time.Second): // safety: never hang the suite
		}
	}))
	t.Cleanup(srv.Close)
	return srv, started
}

// A canceled context must abort an in-flight streaming completion promptly
// instead of pinning the backend's concurrency slot until the request
// timeout (default 600s).
func TestCompleteStreamContextCancelAbortsInFlight(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	srv, started := blockingServer(t)

	c := NewChatClient(srv.URL, "cancel-stream-model")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-started
		cancel()
	}()

	start := time.Now()
	_, _, err := c.CompleteStreamContext(ctx, []ChatMessage{{Role: "user", Content: "hi"}}, nil)
	if err == nil {
		t.Fatal("expected an error after cancel")
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("cancel took %v — the in-flight stream was not aborted promptly", elapsed)
	}
}

// A canceled context must abort an in-flight STT request promptly.
func TestRunSTTContextCancelAbortsInFlight(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	srv, started := blockingServer(t)

	c := NewSTTClient(srv.URL, "cancel-stt-model", "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-started
		cancel()
	}()

	start := time.Now()
	_, err := c.RunSTTContext(ctx, []byte("fake-audio"), "clip.wav")
	if err == nil {
		t.Fatal("expected an error after cancel")
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("cancel took %v — the in-flight STT request was not aborted promptly", elapsed)
	}
}

// A canceled context must abort an in-flight OCR request promptly.
func TestRunOCRContextCancelAbortsInFlight(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	srv, started := blockingServer(t)

	c := NewOCRClient(srv.URL, "cancel-ocr-model")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-started
		cancel()
	}()

	start := time.Now()
	_, err := c.RunOCRContext(ctx, []byte{0x89, 0x50, 0x4E, 0x47})
	if err == nil {
		t.Fatal("expected an error after cancel")
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("cancel took %v — the in-flight OCR request was not aborted promptly", elapsed)
	}
}

// plainSTTMock implements only the pre-context STTer interface.
type plainSTTMock struct{ called bool }

func (m *plainSTTMock) RunSTT(_ []byte, _ string) (string, error) { m.called = true; return "plain", nil }

// ctxSTTMock implements both; the plain path fails the test if used.
type ctxSTTMock struct{ usedCtx bool }

func (m *ctxSTTMock) RunSTT(_ []byte, _ string) (string, error) {
	return "", errors.New("plain RunSTT must not be called")
}
func (m *ctxSTTMock) RunSTTContext(_ context.Context, _ []byte, _ string) (string, error) {
	m.usedCtx = true
	return "ctx", nil
}

// plainOCRMock implements only the pre-context OCRer interface.
type plainOCRMock struct{ called bool }

func (m *plainOCRMock) RunOCR(_ []byte) (string, error) { m.called = true; return "plain", nil }

// ctxOCRMock implements both; the plain path fails the test if used.
type ctxOCRMock struct{ usedCtx bool }

func (m *ctxOCRMock) RunOCR(_ []byte) (string, error) {
	return "", errors.New("plain RunOCR must not be called")
}
func (m *ctxOCRMock) RunOCRContext(_ context.Context, _ []byte) (string, error) {
	m.usedCtx = true
	return "ctx", nil
}

// The ctx helpers must prefer the context-aware method when the client
// implements it and fall back to the plain method for legacy mocks.
func TestRunSTTWithContextPrefersCtxAndFallsBack(t *testing.T) {
	ctxAware := &ctxSTTMock{}
	out, err := RunSTTWithContext(context.Background(), ctxAware, []byte("a"), "f.wav")
	if err != nil || out != "ctx" || !ctxAware.usedCtx {
		t.Fatalf("ctx-aware client: out=%q err=%v usedCtx=%v", out, err, ctxAware.usedCtx)
	}
	plain := &plainSTTMock{}
	out, err = RunSTTWithContext(context.Background(), plain, []byte("a"), "f.wav")
	if err != nil || out != "plain" || !plain.called {
		t.Fatalf("plain mock fallback: out=%q err=%v called=%v", out, err, plain.called)
	}
}

func TestRunOCRWithContextPrefersCtxAndFallsBack(t *testing.T) {
	ctxAware := &ctxOCRMock{}
	out, err := RunOCRWithContext(context.Background(), ctxAware, []byte{1})
	if err != nil || out != "ctx" || !ctxAware.usedCtx {
		t.Fatalf("ctx-aware client: out=%q err=%v usedCtx=%v", out, err, ctxAware.usedCtx)
	}
	plain := &plainOCRMock{}
	out, err = RunOCRWithContext(context.Background(), plain, []byte{1})
	if err != nil || out != "plain" || !plain.called {
		t.Fatalf("plain mock fallback: out=%q err=%v called=%v", out, err, plain.called)
	}
}

// An embedding response whose JSON value exceeds the cap must be rejected
// with an error before the dimension check (no unbounded read / OOM).
func TestGenerateEmbeddingOversizedResponseRejected(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	old := maxEmbeddingResponseBytes
	maxEmbeddingResponseBytes = 1024
	t.Cleanup(func() { maxEmbeddingResponseBytes = old })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		// A single JSON value far larger than the cap: the decoder is
		// truncated mid-array and must fail.
		_, _ = w.Write([]byte(`{"data":[{"embedding":[` + strings.Repeat("1,", 4096) + `1]}]}`))
	}))
	defer srv.Close()

	c := &EmbeddingClient{BaseURL: srv.URL, Model: "m", http: srv.Client()}
	if _, err := c.GenerateEmbeddingContext(context.Background(), "text"); err == nil {
		t.Fatal("oversized embedding response must be rejected with an error")
	}
}

// The small batch API JSON responses (upload id, job create, job poll) must
// be read through the bounded reader: an oversized body is rejected.
func TestBatchOversizedResponsesRejected(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	old := maxBatchResponseBytes
	maxBatchResponseBytes = 1024
	t.Cleanup(func() { maxBatchResponseBytes = old })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"` + strings.Repeat("x", 4096) + `"}`))
	}))
	defer srv.Close()

	b := NewBatchClient(srv.URL, "m", "k")
	ctx := context.Background()
	reqs := []BatchRequest{{CustomID: "1", Messages: []ChatMessage{{Role: "user", Content: "hi"}}}}
	if _, err := b.uploadRequests(ctx, reqs); err == nil {
		t.Error("uploadRequests: oversized response must be rejected")
	}
	if _, err := b.createJob(ctx, "file-1"); err == nil {
		t.Error("createJob: oversized response must be rejected")
	}
	if _, err := b.Job(ctx, "job-1"); err == nil {
		t.Error("Job: oversized response must be rejected")
	}
}

// The idle-stop error path must cap its error-body read: a hostile endpoint
// sending a multi-megabyte error page must not produce a multi-megabyte
// error message (unbounded read residual).
func TestShutdownBackendErrorBodyIsCapped(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(strings.Repeat("x", 1<<20))) // 1 MiB error page
	}))
	defer srv.Close()

	err := shutdownBackend(srv.URL, "m", srv.Client())
	if err == nil {
		t.Fatal("HTTP 500 must return an error")
	}
	// readErrorPreview caps the body at maxMediaErrorResponseBytes (64 KiB).
	if len(err.Error()) > int(maxMediaErrorResponseBytes)+1024 {
		t.Fatalf("error message carries %d bytes — the error-body read is not capped", len(err.Error()))
	}
}

// A guarded (note-sourced) KEYLESS chat client must not register or perform
// idle-stop POSTs: the old APIKey heuristic let keyless note-sourced clients
// POST {model:...} lifecycle requests at note-controlled URLs on idle.
func TestBeginBackendUseGuardedKeylessClientSkipsIdleStop(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().LLM.StopBackendOnIdle = true
	config.Get().LLM.StopDelayMS = 0

	// Allow loopback dials so that ANY wrongly-fired idle-stop POST would
	// reach the test server and be counted (the test must be sensitive).
	oldAllow := AllowPrivateHosts
	AllowPrivateHosts = true
	t.Cleanup(func() { AllowPrivateHosts = oldAllow })

	var mu sync.Mutex
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := NewGuardedChatClientWithKey(srv.URL, "guarded-keyless-model", "")
	release := BeginBackendUse(client)
	release()

	mu.Lock()
	defer mu.Unlock()
	if calls != 0 {
		t.Fatalf("guarded keyless client fired %d idle-stop POST(s), want 0", calls)
	}
}

// Unguarded config clients keep their existing behavior: a keyless local
// client still registers the idle-stop, a keyed one still does not.
func TestBeginBackendUseUnguardedConfigClientsUnchanged(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().LLM.StopBackendOnIdle = true
	config.Get().LLM.StopDelayMS = 0

	var mu sync.Mutex
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	keyless := NewChatClient(srv.URL, "unguarded-keyless-model")
	release := BeginBackendUse(keyless)
	release()
	mu.Lock()
	if calls != 1 {
		mu.Unlock()
		t.Fatalf("keyless unguarded client: idle-stop calls = %d, want 1 (local backend behavior unchanged)", calls)
	}
	mu.Unlock()

	keyed := NewChatClientWithKey(srv.URL, "unguarded-keyed-model", "sk-test")
	release = BeginBackendUse(keyed)
	release()
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Fatalf("keyed unguarded client must not idle-stop: calls = %d, want still 1", calls)
	}
}
