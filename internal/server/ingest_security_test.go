package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestIngestTokenEqual pins the length-hiding compare (§3.8): the digest
// comparison accepts only the exact configured token and never leaks length
// information through an early-exit length check.
func TestIngestTokenEqual(t *testing.T) {
	cases := []struct {
		name       string
		provided   string
		configured string
		want       bool
	}{
		{"exact match", "secret-token", "secret-token", true},
		{"wrong same length", "secret-tokEN", "secret-token", false},
		{"wrong shorter", "sec", "secret-token", false},
		{"wrong longer", "secret-token-extra", "secret-token", false},
		{"empty provided", "", "secret-token", false},
		{"empty configured", "secret-token", "", false},
		{"both empty", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ingestTokenEqual(tc.provided, tc.configured); got != tc.want {
				t.Errorf("ingestTokenEqual(%q, %q) = %v, want %v", tc.provided, tc.configured, got, tc.want)
			}
		})
	}
}

// TestAuthorizeIngestThrottle pins the per-IP failure throttle on /ingest/*:
// free failures are answered 401, sustained guessing is answered 429 with a
// Retry-After hint, the block applies before the token compare, and other IPs
// keep their own bucket.
func TestAuthorizeIngestThrottle(t *testing.T) {
	s := newTestServer(t)
	s.ingestToken = "secret"
	s.ingestThrottle = newKeyThrottle(ingestThrottleFreeFailures, ingestThrottleMaxDelay)

	attempt := func(ip, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/ingest/web", nil)
		r.RemoteAddr = ip + ":4567"
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		if s.authorizeIngest(w, r) {
			w.WriteHeader(http.StatusNoContent)
		}
		return w
	}

	// The free failures plus the one that engages the block are all 401.
	for i := 0; i < ingestThrottleFreeFailures+1; i++ {
		if w := attempt("1.2.3.4", "wrong"); w.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: got %d, want 401", i+1, w.Code)
		}
	}
	// Sustained guessing is throttled...
	w := attempt("1.2.3.4", "wrong")
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("flooding attempt: got %d, want 429", w.Code)
	}
	if w.Header().Get("Retry-After") == "" {
		t.Fatal("429 must carry a Retry-After hint")
	}
	// ...and the block applies before the token compare: even the CORRECT
	// token is refused while the IP is blocked.
	if w := attempt("1.2.3.4", "secret"); w.Code != http.StatusTooManyRequests {
		t.Fatalf("correct token while blocked: got %d, want 429", w.Code)
	}
	// A different IP keeps its own bucket.
	if w := attempt("5.6.7.8", "wrong"); w.Code != http.StatusUnauthorized {
		t.Fatalf("other IP: got %d, want 401 (own bucket)", w.Code)
	}
	// A correct token from a clean IP succeeds.
	if w := attempt("5.6.7.8", "secret"); w.Code != http.StatusNoContent {
		t.Fatalf("correct token: got %d, want 204", w.Code)
	}
}

// TestIngestPathsAreNoStore pins that /ingest/* (including /ingest/token,
// which returns the secret) and /devices are sensitive paths: the security
// headers middleware answers them with Cache-Control: no-store.
func TestIngestPathsAreNoStore(t *testing.T) {
	s := newTestServer(t)
	h := s.withSecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, path := range []string{"/ingest/token", "/ingest/audio", "/ingest/web", "/ingest/handwritten", "/devices"} {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("%s: Cache-Control = %q, want no-store", path, cc)
		}
	}
}
