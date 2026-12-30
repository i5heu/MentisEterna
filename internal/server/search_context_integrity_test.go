package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type searchRequestContextEmbedder struct {
	contextCalled chan struct{}
	plainCalled   chan struct{}

	mu           sync.Mutex
	contextCalls int
	plainCalls   int
}

func newSearchRequestContextEmbedder() *searchRequestContextEmbedder {
	return &searchRequestContextEmbedder{
		contextCalled: make(chan struct{}, 1),
		plainCalled:   make(chan struct{}, 1),
	}
}

func (e *searchRequestContextEmbedder) GenerateEmbedding(string) ([]float64, error) {
	e.mu.Lock()
	e.plainCalls++
	e.mu.Unlock()
	e.plainCalled <- struct{}{}
	return make([]float64, mockEmbeddingDim), nil
}

func (e *searchRequestContextEmbedder) GenerateEmbeddingContext(ctx context.Context, _ string) ([]float64, error) {
	e.mu.Lock()
	e.contextCalls++
	e.mu.Unlock()
	e.contextCalled <- struct{}{}
	<-ctx.Done()
	return nil, ctx.Err()
}

func (e *searchRequestContextEmbedder) calls() (contextCalls, plainCalls int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.contextCalls, e.plainCalls
}

func TestSearchHandlersUseRequestContextForEmbeddings(t *testing.T) {
	cases := map[string]struct {
		target     string
		wantStatus int
		wantBody   string
	}{
		// Unary search must cancel the in-flight embedding and return its
		// semantic-system error instead of falling back to a detached call.
		"unary": {target: "/notes/search?q=x", wantStatus: http.StatusInternalServerError, wantBody: "semantic search system error"},
		// Streaming search has already sent its 200 header, so cancellation
		// must produce the semantic-failure event rather than a plain call.
		"stream": {target: "/notes/search?q=x&stream=1", wantStatus: http.StatusOK, wantBody: "Semantic search failed"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s := newTestServerWithEmbedder(t)
			embedder := newSearchRequestContextEmbedder()
			s.llm = embedder
			req := httptest.NewRequest(http.MethodGet, tc.target, nil)
			ctx, cancel := context.WithCancel(req.Context())
			defer cancel()
			req = req.WithContext(ctx)
			w := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				s.searchNotes(w, req)
				close(done)
			}()

			select {
			case <-embedder.contextCalled:
			case <-embedder.plainCalled:
				t.Fatal("search used the non-context embedding method")
			case <-time.After(5 * time.Second):
				t.Fatal("search did not call the embedder")
			}
			cancel()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("search remained blocked after cancellation")
			}
			contextCalls, plainCalls := embedder.calls()
			if contextCalls != 1 || plainCalls != 0 {
				t.Fatalf("embedding calls: context=%d plain=%d, want 1 and 0", contextCalls, plainCalls)
			}
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", w.Code, tc.wantStatus, w.Body.String())
			}
			if !strings.Contains(w.Body.String(), tc.wantBody) {
				t.Fatalf("body = %s, want substring %q", w.Body.String(), tc.wantBody)
			}
		})
	}
}
