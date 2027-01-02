package llm

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/config"
)

// TestGenerateEmbeddingValidatesDimension pins M-24: a provider response with
// the wrong vector dimension must fail at the client with an actionable error
// before the vector can reach a write or a query.
func TestGenerateEmbeddingValidatesDimension(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"data":[{"embedding":[0.1,0.2,0.3]}]}`)
	}))
	defer srv.Close()

	// Wrong dimension: refused with a clear error.
	client := &EmbeddingClient{BaseURL: srv.URL, Model: "m", ExpectedDim: 4, http: srv.Client()}
	if _, err := client.GenerateEmbeddingContext(context.Background(), "text"); err == nil ||
		!strings.Contains(err.Error(), "dimension mismatch") {
		t.Fatalf("err = %v, want a dimension mismatch error", err)
	}

	// Matching dimension: passes.
	client.ExpectedDim = 3
	vec, err := client.GenerateEmbeddingContext(context.Background(), "text")
	if err != nil {
		t.Fatalf("matching dimension: %v", err)
	}
	if len(vec) != 3 {
		t.Fatalf("len(vec) = %d, want 3", len(vec))
	}

	// Zero ExpectedDim disables the check (direct-construction compatibility).
	client.ExpectedDim = 0
	if _, err := client.GenerateEmbeddingContext(context.Background(), "text"); err != nil {
		t.Fatalf("disabled check: %v", err)
	}
}

// TestNewEmbeddingClientSetsExpectedDimension pins that the production
// constructor wires the shared dimension constant into the client.
func TestNewEmbeddingClientSetsExpectedDimension(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	c := NewEmbeddingClient()
	if c.ExpectedDim != ExpectedEmbeddingDimensions {
		t.Fatalf("ExpectedDim = %d, want %d", c.ExpectedDim, ExpectedEmbeddingDimensions)
	}
}
