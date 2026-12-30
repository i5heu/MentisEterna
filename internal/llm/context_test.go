package llm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/internal/config"
)

// Tests for the optional context-aware client interfaces (context.go) and
// the production clients' ctx-aware methods (ollama.go). The httptest
// proofs are channel-controlled: the handler parks the request until the
// test releases it, so no test relies on sleeps.

// Compile-time proof that the production clients implement the optional
// context-aware interfaces while still satisfying the original ones (so
// every existing mock and wrapper keeps compiling unchanged).
var (
	_ Embedder                = (*EmbeddingClient)(nil)
	_ ContextEmbedder         = (*EmbeddingClient)(nil)
	_ Generator               = (*ChatClient)(nil)
	_ ContextGenerator        = (*ChatClient)(nil)
	_ AutoTagger              = (*ChatClient)(nil)
	_ ContextAutoTagger       = (*ChatClient)(nil)
	_ SubTaskGenerator        = (*ChatClient)(nil)
	_ ContextSubTaskGenerator = (*ChatClient)(nil)
)

// plainEmbedder implements only the pre-context Embedder interface.
type plainEmbedder struct{ calls int }

func (e *plainEmbedder) GenerateEmbedding(string) ([]float64, error) {
	e.calls++
	return []float64{1}, nil
}

// ctxEmbedder implements both Embedder and ContextEmbedder and records
// which path was taken.
type ctxEmbedder struct {
	plainCalls int
	ctxCalls   int
	gotCtx     context.Context
}

func (e *ctxEmbedder) GenerateEmbedding(string) ([]float64, error) {
	e.plainCalls++
	return []float64{1}, nil
}

func (e *ctxEmbedder) GenerateEmbeddingContext(ctx context.Context, _ string) ([]float64, error) {
	e.ctxCalls++
	e.gotCtx = ctx
	return []float64{2}, nil
}

// plainGenerator implements only the pre-context Generator interface.
type plainGenerator struct{ calls int }

func (g *plainGenerator) GenerateTitle(string) (string, error) {
	g.calls++
	return "plain", nil
}

// ctxGenerator implements both Generator and ContextGenerator.
type ctxGenerator struct {
	plainCalls int
	ctxCalls   int
}

func (g *ctxGenerator) GenerateTitle(string) (string, error) {
	g.plainCalls++
	return "plain", nil
}

func (g *ctxGenerator) GenerateTitleContext(context.Context, string) (string, error) {
	g.ctxCalls++
	return "ctx", nil
}

// plainAutoTagger implements only the pre-context AutoTagger interface.
type plainAutoTagger struct{ calls int }

func (t *plainAutoTagger) SuggestTags(AutoTagSuggestionInput) (AutoTagSuggestion, error) {
	t.calls++
	return AutoTagSuggestion{NewTags: []string{"plain"}}, nil
}

// ctxAutoTagger implements both AutoTagger and ContextAutoTagger.
type ctxAutoTagger struct {
	plainCalls int
	ctxCalls   int
}

func (t *ctxAutoTagger) SuggestTags(AutoTagSuggestionInput) (AutoTagSuggestion, error) {
	t.plainCalls++
	return AutoTagSuggestion{NewTags: []string{"plain"}}, nil
}

func (t *ctxAutoTagger) SuggestTagsContext(context.Context, AutoTagSuggestionInput) (AutoTagSuggestion, error) {
	t.ctxCalls++
	return AutoTagSuggestion{NewTags: []string{"ctx"}}, nil
}

// plainSubTaskGen implements only the pre-context SubTaskGenerator interface.
type plainSubTaskGen struct{ calls int }

func (g *plainSubTaskGen) GenerateSubTasks(SubTaskGenerationInput) (SubTaskSuggestion, error) {
	g.calls++
	return SubTaskSuggestion{Subtasks: []SubTaskItem{{Label: "plain"}}}, nil
}

// ctxSubTaskGen implements both SubTaskGenerator and ContextSubTaskGenerator.
type ctxSubTaskGen struct {
	plainCalls int
	ctxCalls   int
}

func (g *ctxSubTaskGen) GenerateSubTasks(SubTaskGenerationInput) (SubTaskSuggestion, error) {
	g.plainCalls++
	return SubTaskSuggestion{Subtasks: []SubTaskItem{{Label: "plain"}}}, nil
}

func (g *ctxSubTaskGen) GenerateSubTasksContext(context.Context, SubTaskGenerationInput) (SubTaskSuggestion, error) {
	g.ctxCalls++
	return SubTaskSuggestion{Subtasks: []SubTaskItem{{Label: "ctx"}}}, nil
}

func TestContextHelpersPreferContextAwarePath(t *testing.T) {
	ctx := context.WithValue(context.Background(), struct{ k string }{"k"}, "v")

	tests := map[string]struct {
		run       func() (plainCalls, ctxCalls int)
		wantPlain int
		wantCtx   int
	}{
		// Why: each case pins the dispatch contract — implementations that
		// only satisfy the pre-context interface keep working through the
		// fallback (existing mocks never break), while implementations with
		// a context-aware method are routed through it so cancellation
		// reaches the in-flight call.
		"embedder fallback": {
			run: func() (int, int) {
				e := &plainEmbedder{}
				if _, err := GenerateEmbeddingContext(ctx, e, "x"); err != nil {
					t.Fatalf("GenerateEmbeddingContext: %v", err)
				}
				return e.calls, 0
			},
			wantPlain: 1, wantCtx: 0,
		},
		"embedder ctx-aware": {
			run: func() (int, int) {
				e := &ctxEmbedder{}
				vec, err := GenerateEmbeddingContext(ctx, e, "x")
				if err != nil {
					t.Fatalf("GenerateEmbeddingContext: %v", err)
				}
				if len(vec) != 1 || vec[0] != 2 {
					t.Fatalf("vec = %v, want the ctx-path result", vec)
				}
				if e.gotCtx != ctx {
					t.Fatal("ctx-aware method did not receive the caller's ctx")
				}
				return e.plainCalls, e.ctxCalls
			},
			wantPlain: 0, wantCtx: 1,
		},
		"generator fallback": {
			run: func() (int, int) {
				g := &plainGenerator{}
				if _, err := GenerateTitleContext(ctx, g, "x"); err != nil {
					t.Fatalf("GenerateTitleContext: %v", err)
				}
				return g.calls, 0
			},
			wantPlain: 1, wantCtx: 0,
		},
		"generator ctx-aware": {
			run: func() (int, int) {
				g := &ctxGenerator{}
				title, err := GenerateTitleContext(ctx, g, "x")
				if err != nil {
					t.Fatalf("GenerateTitleContext: %v", err)
				}
				if title != "ctx" {
					t.Fatalf("title = %q, want the ctx-path result", title)
				}
				return g.plainCalls, g.ctxCalls
			},
			wantPlain: 0, wantCtx: 1,
		},
		"auto tagger fallback": {
			run: func() (int, int) {
				tg := &plainAutoTagger{}
				if _, err := SuggestTagsContext(ctx, tg, AutoTagSuggestionInput{}); err != nil {
					t.Fatalf("SuggestTagsContext: %v", err)
				}
				return tg.calls, 0
			},
			wantPlain: 1, wantCtx: 0,
		},
		"auto tagger ctx-aware": {
			run: func() (int, int) {
				tg := &ctxAutoTagger{}
				s, err := SuggestTagsContext(ctx, tg, AutoTagSuggestionInput{})
				if err != nil {
					t.Fatalf("SuggestTagsContext: %v", err)
				}
				if len(s.NewTags) != 1 || s.NewTags[0] != "ctx" {
					t.Fatalf("suggestion = %+v, want the ctx-path result", s)
				}
				return tg.plainCalls, tg.ctxCalls
			},
			wantPlain: 0, wantCtx: 1,
		},
		"subtask generator fallback": {
			run: func() (int, int) {
				g := &plainSubTaskGen{}
				if _, err := GenerateSubTasksContext(ctx, g, SubTaskGenerationInput{}); err != nil {
					t.Fatalf("GenerateSubTasksContext: %v", err)
				}
				return g.calls, 0
			},
			wantPlain: 1, wantCtx: 0,
		},
		"subtask generator ctx-aware": {
			run: func() (int, int) {
				g := &ctxSubTaskGen{}
				s, err := GenerateSubTasksContext(ctx, g, SubTaskGenerationInput{})
				if err != nil {
					t.Fatalf("GenerateSubTasksContext: %v", err)
				}
				if len(s.Subtasks) != 1 || s.Subtasks[0].Label != "ctx" {
					t.Fatalf("suggestion = %+v, want the ctx-path result", s)
				}
				return g.plainCalls, g.ctxCalls
			},
			wantPlain: 0, wantCtx: 1,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			plain, ctxCalls := tc.run()
			if plain != tc.wantPlain || ctxCalls != tc.wantCtx {
				t.Errorf("plain calls = %d, ctx calls = %d; want %d/%d", plain, ctxCalls, tc.wantPlain, tc.wantCtx)
			}
		})
	}
}

// abortProbe is a channel-controlled HTTP handler that parks each request
// until the test releases it, then writes a canned valid response for the
// requested endpoint. While parked it has written nothing, so a client call
// that returns before the release must have been aborted by its context —
// this is the in-flight-abort proof. (An HTTP/1.1 server does not reliably
// observe a client disconnect mid-handler, so the proof is client-side: a
// prompt return while the handler is still parked.)
type abortProbe struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func newAbortProbeServer(t *testing.T) (*httptest.Server, *abortProbe) {
	t.Helper()
	p := &abortProbe{
		started: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.started <- struct{}{}
		<-p.release
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/embeddings") {
			_, _ = io.WriteString(w, `{"data":[{"embedding":[0.1,0.2,0.3]}]}`)
			return
		}
		// One canned content that parses for title, tags, and subtasks.
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"{\"existing_tags\":[],\"new_tags\":[],\"subtasks\":[]}"}}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}))
	t.Cleanup(func() {
		// Release any parked handler so Server.Close cannot hang even when
		// an assertion above failed.
		p.releaseHandler()
		srv.Close()
	})
	return srv, p
}

// releaseHandler lets the parked handler write its canned response.
func (p *abortProbe) releaseHandler() {
	p.once.Do(func() { close(p.release) })
}

func TestProductionClientsAbortInFlightRequestOnCancel(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)

	tests := map[string]struct {
		call func(ctx context.Context, baseURL string) error
	}{
		// Why: each case pins that canceling the caller's context aborts the
		// in-flight HTTP request of that production client method. The
		// handler is parked and has written no response, so a prompt
		// context.Canceled return proves the transport honored ctx — with a
		// background-context request the call would still be blocked here.
		"GenerateEmbeddingContext": {
			call: func(ctx context.Context, baseURL string) error {
				c := NewEmbeddingClient()
				c.BaseURL = baseURL
				c.Model = "embed-model"
				c.ExpectedDim = 3 // toy mock vector dimension
				_, err := c.GenerateEmbeddingContext(ctx, "hello")
				return err
			},
		},
		"GenerateTitleContext": {
			call: func(ctx context.Context, baseURL string) error {
				c := NewChatClient(baseURL, "title-model")
				_, err := c.GenerateTitleContext(ctx, "note body")
				return err
			},
		},
		"SuggestTagsContext": {
			call: func(ctx context.Context, baseURL string) error {
				c := NewChatClient(baseURL, "tags-model")
				_, err := c.SuggestTagsContext(ctx, AutoTagSuggestionInput{Title: "t", Body: "b"})
				return err
			},
		},
		"GenerateSubTasksContext": {
			call: func(ctx context.Context, baseURL string) error {
				c := NewChatClient(baseURL, "subtasks-model")
				_, err := c.GenerateSubTasksContext(ctx, SubTaskGenerationInput{Title: "t"})
				return err
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			srv, probe := newAbortProbeServer(t)

			ctx, cancel := context.WithCancel(context.Background())
			errCh := make(chan error, 1)
			go func() { errCh <- tc.call(ctx, srv.URL) }()

			select {
			case <-probe.started:
			case <-time.After(10 * time.Second):
				t.Fatal("request never reached the server")
			}
			cancel()

			select {
			case err := <-errCh:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("call error = %v, want errors.Is(_, context.Canceled)", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("call still blocked on the parked handler after cancel — in-flight request not aborted")
			}
			probe.releaseHandler()
		})
	}
}

func TestLegacyMethodsIgnoreCallerCancel(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)

	// Differential control for the abort proof above: the pre-context
	// methods build their request with a background context, so canceling
	// the caller's ctx must NOT abort them — the call completes normally
	// once the parked handler is released with a valid response. This pins
	// that the abort comes from the ctx-aware request path, not from some
	// incidental transport behavior.
	tests := map[string]struct {
		call func(baseURL string) error
	}{
		"GenerateEmbedding": {
			call: func(baseURL string) error {
				c := NewEmbeddingClient()
				c.BaseURL = baseURL
				c.Model = "embed-model"
				c.ExpectedDim = 3 // toy mock vector dimension
				_, err := c.GenerateEmbedding("hello")
				return err
			},
		},
		"GenerateTitle": {
			call: func(baseURL string) error {
				c := NewChatClient(baseURL, "title-model")
				_, err := c.GenerateTitle("note body")
				return err
			},
		},
		"SuggestTags": {
			call: func(baseURL string) error {
				c := NewChatClient(baseURL, "tags-model")
				_, err := c.SuggestTags(AutoTagSuggestionInput{Title: "t", Body: "b"})
				return err
			},
		},
		"GenerateSubTasks": {
			call: func(baseURL string) error {
				c := NewChatClient(baseURL, "subtasks-model")
				_, err := c.GenerateSubTasks(SubTaskGenerationInput{Title: "t"})
				return err
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			srv, probe := newAbortProbeServer(t)

			// The legacy methods take no ctx at all: there is nothing to
			// cancel, so the call can only finish when the handler responds.
			errCh := make(chan error, 1)
			go func() { errCh <- tc.call(srv.URL) }()

			select {
			case <-probe.started:
			case <-time.After(10 * time.Second):
				t.Fatal("request never reached the server")
			}
			probe.releaseHandler()

			select {
			case err := <-errCh:
				if err != nil {
					t.Fatalf("legacy call error = %v, want success once the handler responds", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("legacy call did not complete after the handler responded")
			}
		})
	}
}
