package server

// Regression test for the admin error-response leak (media #16 / there 3.12
// residual, fix 8): 500 bodies must not echo raw driver/SQL error detail;
// the detail stays in the server log via writeErr.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAdminErrorResponsesHideDriverDetail(t *testing.T) {
	s := newTestServer(t)
	// A non-nil autoTagger gets the handler past its 503 guard; the job is
	// not registered (initialize never ran), so Enqueue fails with a raw
	// driver error ("job definition ... not found: sql: no rows ...") that
	// previous code echoed verbatim into the 500 body.
	s.autoTagger = covauthStubLLM{}

	r := httptest.NewRequest(http.MethodPost, "/maintenance/refresh-auto-tags", nil)
	w := httptest.NewRecorder()
	s.handleRefreshAllAutoTags(w, r)

	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", w.Code)
	}
	body := w.Body.String()
	for _, leak := range []string{"sql:", "job definition", "no rows", "enqueue"} {
		if strings.Contains(body, leak) {
			t.Fatalf("500 body leaks error detail %q: %q", leak, body)
		}
	}
	if strings.TrimSpace(body) != "internal server error" {
		t.Fatalf("500 body = %q, want the generic writeErr message", body)
	}
}

func TestAdminEnqueueErrorResponsesGeneric(t *testing.T) {
	// The same pattern across the other converted handlers: backup trigger
	// with a configured service whose enqueue fails.
	s := newTestServer(t)
	s.llm = covauthStubLLM{} // passes the embedding-client guard

	r := httptest.NewRequest(http.MethodPost, "/maintenance/recalculate-recipe-categories", nil)
	w := httptest.NewRecorder()
	s.handleRecalculateRecipeIngredientCategories(w, r)

	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", w.Code)
	}
	body := w.Body.String()
	if strings.Contains(body, "sql:") || strings.Contains(body, "job definition") {
		t.Fatalf("500 body leaks driver detail: %q", body)
	}
	if strings.TrimSpace(body) != "internal server error" {
		t.Fatalf("500 body = %q, want the generic writeErr message", body)
	}
}
