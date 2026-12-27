package server

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Tests for the shared response helpers in respond.go. These pin the
// contract every handler relies on: JSON content type + status code,
// a generic 500 body that never leaks internal error details, and the
// 405 short-circuit of requireMethod.

func TestCovnotesWriteJSONSetsContentTypeAndStatus(t *testing.T) {
	// Why: handlers depend on writeJSON emitting application/json so the
	// frontend parses responses; a regression to text/plain would break
	// every client-side JSON decode.
	w := httptest.NewRecorder()
	writeJSON(w, http.StatusCreated, map[string]string{"k": "v"})

	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusCreated)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}
	if body := strings.TrimSpace(w.Body.String()); body != `{"k":"v"}` {
		t.Fatalf("body = %q, want %q", body, `{"k":"v"}`)
	}
}

func TestCovnotesWriteJSONEncodesEdgeValues(t *testing.T) {
	// Why: list endpoints write empty (non-nil) slices; writeJSON must
	// serialize them as [] rather than null so the frontend can iterate.
	cases := map[string]struct {
		code int
		v    any
		want string
	}{
		"nil slice encodes as null":        {http.StatusOK, []string(nil), "null"},
		"empty slice encodes as array":     {http.StatusOK, []string{}, "[]"},
		"empty map encodes as object":      {http.StatusOK, map[string]any{}, "{}"},
		"error value encodes as object":    {http.StatusBadRequest, map[string]any{"error": "x"}, `{"error":"x"}`},
		"status 204 passes through":        {http.StatusNoContent, struct{}{}, "{}"},
		"status 503 passes through":        {http.StatusServiceUnavailable, map[string]any{"available": false}, `{"available":false}`},
		"nested structures round-trip":     {http.StatusOK, map[string]any{"a": []int{1, 2}}, `{"a":[1,2]}`},
		"integer values stay integers":     {http.StatusOK, map[string]any{"n": 42}, `{"n":42}`},
		"boolean false is not omitted":     {http.StatusOK, map[string]any{"b": false}, `{"b":false}`},
		"unicode is preserved":             {http.StatusOK, map[string]any{"u": "héllo"}, `{"u":"héllo"}`},
		"zero value struct encodes":        {http.StatusOK, struct{ A int }{A: 0}, `{"A":0}`},
		"string value encodes with quotes": {http.StatusOK, "plain", `"plain"`},
	}
	for name, tc := range cases {
		// Why: each case pins one serialization edge (nil vs empty,
		// escaping, status passthrough) so a refactor of writeJSON cannot
		// silently change the wire format.
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			writeJSON(w, tc.code, tc.v)
			if w.Code != tc.code {
				t.Fatalf("status = %d, want %d", w.Code, tc.code)
			}
			if got := strings.TrimSpace(w.Body.String()); got != tc.want {
				t.Fatalf("body = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCovnotesWriteErrHidesInternalErrorDetails(t *testing.T) {
	// Why: writeErr is the last line of defense against leaking SQL errors,
	// file paths, or other internals to API clients. The body must stay the
	// generic "internal server error" regardless of the wrapped error.
	w := httptest.NewRecorder()
	writeErr(w, errors.New("secret sql detail: table notes does not exist"))

	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusInternalServerError)
	}
	body := w.Body.String()
	if !strings.Contains(body, "internal server error") {
		t.Fatalf("body = %q, want generic internal server error", body)
	}
	if strings.Contains(body, "secret sql detail") {
		t.Fatalf("body leaked internal error detail: %q", body)
	}
}

func TestCovnotesWriteErrWithNilError(t *testing.T) {
	// Why: a nil error must still produce the generic 500 (no panic, no
	// empty body) — callers sometimes forward a possibly-nil err.
	w := httptest.NewRecorder()
	writeErr(w, nil)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusInternalServerError)
	}
}

func TestCovnotesRequireMethod(t *testing.T) {
	// Why: requireMethod is the guard for every method-sensitive handler;
	// if it stopped writing 405, wrong-method requests would fall through
	// into handler logic and corrupt state (e.g. GET on a delete route).
	cases := map[string]struct {
		method     string
		want       string
		wantOK     bool
		wantStatus int
	}{
		"matching GET returns true":    {http.MethodGet, http.MethodGet, true, 0},
		"matching POST returns true":   {http.MethodPost, http.MethodPost, true, 0},
		"matching PUT returns true":    {http.MethodPut, http.MethodPut, true, 0},
		"matching DELETE returns true": {http.MethodDelete, http.MethodDelete, true, 0},
		"GET vs wanted POST is 405":    {http.MethodGet, http.MethodPost, false, http.StatusMethodNotAllowed},
		"POST vs wanted GET is 405":    {http.MethodPost, http.MethodGet, false, http.StatusMethodNotAllowed},
		"empty method is rejected":     {"", http.MethodGet, false, http.StatusMethodNotAllowed},
		"case mismatch is rejected":    {"get", http.MethodGet, false, http.StatusMethodNotAllowed},
	}
	for name, tc := range cases {
		// Why: each row pins one branch of the method guard so a regression
		// (e.g. comparing against the wrong constant) fails loudly.
		t.Run(name, func(t *testing.T) {
			// Build via httptest then override Method so unusual methods
			// (empty, lowercase) cannot trip the request-line parser.
			r := httptest.NewRequest(http.MethodGet, "/x", nil)
			r.Method = tc.method
			w := httptest.NewRecorder()
			ok := requireMethod(w, r, tc.want)
			if ok != tc.wantOK {
				t.Fatalf("requireMethod() = %v, want %v", ok, tc.wantOK)
			}
			if tc.wantOK {
				if w.Code == http.StatusMethodNotAllowed {
					t.Fatalf("matching method must not write 405")
				}
				if strings.Contains(w.Body.String(), "method not allowed") {
					t.Fatalf("matching method must not write an error body")
				}
				return
			}
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d", w.Code, tc.wantStatus)
			}
			if !strings.Contains(w.Body.String(), "method not allowed") {
				t.Fatalf("body = %q, want method-not-allowed message", w.Body.String())
			}
		})
	}
}
