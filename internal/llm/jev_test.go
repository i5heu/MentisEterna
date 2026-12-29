package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

// jevTestServer starts an httptest server and flips the SSRF escape hatch so
// the guarded client can reach the loopback listener. Not parallel-safe:
// AllowPrivateHosts is package state (as in ssrf_test.go).
func jevTestServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	old := AllowPrivateHosts
	AllowPrivateHosts = true
	t.Cleanup(func() { AllowPrivateHosts = old })
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv
}

// shrinkJevBackoff makes retry tests fast; restored via t.Cleanup.
func shrinkJevBackoff(t *testing.T) {
	t.Helper()
	old := jevRetryBaseDelay
	jevRetryBaseDelay = time.Millisecond
	t.Cleanup(func() { jevRetryBaseDelay = old })
}

const jevFixtureResponse = `{
	"model": "jev-1.16.0",
	"answers": {
		"sig": {"type": "score", "score": 4.5,
			"legend": {"0": "none", "1": "minimal"},
			"probabilities": {"0": 0.1, "1": 0.9}, "confidence": 0.8},
		"neg": {"type": "noul", "noul": 0.91},
		"hum": {"type": "choice", "choice": "millions",
			"probabilities": {"millions": 0.7, "thousands": 0.3}, "confidence": 0.6}
	},
	"usage": {"input_tokens": 412, "output_tokens": 67}
}`

// TestJevDecideWireFormat pins the request shape (method, path, auth,
// question serialization) and the response parsing (all three answer types,
// usage, versioned model echo), plus the stats-ledger report.
func TestJevDecideWireFormat(t *testing.T) {
	var gotAuth, gotContentType, gotPath string
	var gotBody map[string]any
	srv := jevTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotContentType = r.Header.Get("Content-Type")
		gotPath = r.URL.Path
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, jevFixtureResponse)
	})
	c := NewGuardedJevClientWithKey(srv.URL, "jev-latest", "test-key").
		TagUsage("rss_classify", ChatSourceJev, "jev")
	recorded := captureCallStats(t, c)
	resp, err := c.Decide(context.Background(),
		map[string]any{"title": "T", "content": "C"},
		map[string]JevQuestion{
			"sig": JevScore("How significant?", []string{"none", "minimal"}),
			"neg": JevNoul("Net negative?"),
			"hum": JevChoice("How many affected?", map[string]string{"millions": "~10^6", "thousands": "~10^3"}),
		})
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}

	// Request shape.
	if gotPath != "/v1/systemone" {
		t.Errorf("path = %q, want /v1/systemone", gotPath)
	}
	if gotAuth != "Bearer test-key" {
		t.Errorf("Authorization = %q", gotAuth)
	}
	if gotContentType != "application/json" {
		t.Errorf("Content-Type = %q", gotContentType)
	}
	if gotBody["model"] != "jev-latest" {
		t.Errorf("request model = %v", gotBody["model"])
	}
	state, ok := gotBody["state"].(map[string]any)
	if !ok || state["title"] != "T" || state["content"] != "C" {
		t.Errorf("state = %v", gotBody["state"])
	}
	questions, ok := gotBody["questions"].(map[string]any)
	if !ok {
		t.Fatalf("questions = %v", gotBody["questions"])
	}
	neg := questions["neg"].(map[string]any)
	if neg["type"] != "noul" || neg["instructions"] != "Net negative?" {
		t.Errorf("noul question = %v", neg)
	}
	if _, present := neg["criteria"]; present {
		t.Errorf("noul must omit criteria, got %v", neg["criteria"])
	}
	sig := questions["sig"].(map[string]any)
	levels, ok := sig["criteria"].([]any)
	if !ok || len(levels) != 2 || levels[0] != "none" {
		t.Errorf("score criteria = %v", sig["criteria"])
	}
	hum := questions["hum"].(map[string]any)
	opts, ok := hum["criteria"].(map[string]any)
	if !ok || opts["millions"] != "~10^6" {
		t.Errorf("choice criteria = %v", hum["criteria"])
	}

	// Response parsing: all three answer shapes + usage + versioned echo.
	if resp.Model != "jev-1.16.0" {
		t.Errorf("response model = %q, want versioned echo jev-1.16.0", resp.Model)
	}
	if resp.Answers["neg"].Noul == nil || *resp.Answers["neg"].Noul != 0.91 {
		t.Errorf("noul answer = %+v", resp.Answers["neg"])
	}
	sigAns := resp.Answers["sig"]
	if sigAns.Score == nil || *sigAns.Score != 4.5 || sigAns.Legend["1"] != "minimal" ||
		sigAns.Probabilities["1"] != 0.9 || sigAns.Confidence == nil || *sigAns.Confidence != 0.8 {
		t.Errorf("score answer = %+v", sigAns)
	}
	humAns := resp.Answers["hum"]
	if humAns.Choice != "millions" || humAns.Probabilities["thousands"] != 0.3 || humAns.Confidence == nil {
		t.Errorf("choice answer = %+v", humAns)
	}
	if resp.Usage.InputTokens != 412 || resp.Usage.OutputTokens != 67 {
		t.Errorf("usage = %+v", resp.Usage)
	}

	// Stats ledger: source jev, VERSIONED model (not the requested alias),
	// backend-reported tokens, OK.
	calls := *recorded
	if len(calls) != 1 {
		t.Fatalf("stats calls = %d, want 1", len(calls))
	}
	s := calls[0]
	if s.Source != ChatSourceJev || s.Usage != "rss_classify" || s.Provider != "jev" {
		t.Errorf("stats tags = %+v", s)
	}
	if s.Model != "jev-1.16.0" {
		t.Errorf("stats model = %q, want versioned echo", s.Model)
	}
	if !s.OK || s.PromptTokens != 412 || s.CompletionTokens != 67 || s.TotalTokens != 479 {
		t.Errorf("stats tokens/OK = %+v", s)
	}
}

// TestJevDecideEndpointJoin pins the base-URL normalization (same rules as
// OpenAIEndpoint): plain root, trailing /v1, and a fully-pasted endpoint all
// land on /v1/systemone exactly once.
func TestJevDecideEndpointJoin(t *testing.T) {
	for _, tc := range []struct {
		name     string
		baseFunc func(string) string
	}{
		{"root", func(u string) string { return u }},
		{"trailing-v1", func(u string) string { return u + "/v1" }},
		{"full-endpoint", func(u string) string { return u + "/v1/systemone" }},
		{"trailing-slash", func(u string) string { return u + "/" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotPath string
			srv := jevTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				_, _ = fmt.Fprint(w, `{"model":"m","answers":{},"usage":{}}`)
			})
			c := NewGuardedJevClientWithKey(tc.baseFunc(srv.URL), "m", "")
			if _, err := c.Decide(context.Background(), "s", map[string]JevQuestion{"q": JevNoul("q?")}); err != nil {
				t.Fatalf("Decide: %v", err)
			}
			if gotPath != "/v1/systemone" {
				t.Errorf("path = %q, want /v1/systemone", gotPath)
			}
		})
	}
}

// TestJevDecideRetries pins the retry policy: 429/529 are retried up to
// jevMaxAttempts with backoff; 401/400 and decode failures are not; the
// attempt counter proves the policy without asserting wall-clock sleeps.
func TestJevDecideRetries(t *testing.T) {
	shrinkJevBackoff(t)

	// 529 twice, then success: exactly 3 attempts.
	var attempts atomic.Int32
	srv := jevTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) <= 2 {
			w.WriteHeader(529)
			_, _ = fmt.Fprint(w, `{"error":"overloaded"}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"model":"m","answers":{},"usage":{}}`)
	})
	c := NewGuardedJevClientWithKey(srv.URL, "m", "k")
	if _, err := c.Decide(context.Background(), "s", map[string]JevQuestion{"q": JevNoul("q?")}); err != nil {
		t.Fatalf("Decide after retries: %v", err)
	}
	if n := attempts.Load(); n != 3 {
		t.Errorf("attempts = %d, want 3", n)
	}

	// 429 with Retry-After, then success.
	attempts.Store(0)
	srv2 := jevTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = fmt.Fprint(w, `{"model":"m","answers":{},"usage":{}}`)
	})
	c2 := NewGuardedJevClientWithKey(srv2.URL, "m", "k")
	if _, err := c2.Decide(context.Background(), "s", map[string]JevQuestion{"q": JevNoul("q?")}); err != nil {
		t.Fatalf("Decide after 429 retry: %v", err)
	}
	if n := attempts.Load(); n != 2 {
		t.Errorf("429 attempts = %d, want 2", n)
	}

	// Always 529: exhausts jevMaxAttempts and returns the error.
	attempts.Store(0)
	srv3 := jevTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.WriteHeader(529)
	})
	c3 := NewGuardedJevClientWithKey(srv3.URL, "m", "k")
	if _, err := c3.Decide(context.Background(), "s", map[string]JevQuestion{"q": JevNoul("q?")}); err == nil {
		t.Fatal("exhausted retries must return an error")
	}
	if n := attempts.Load(); n != jevMaxAttempts {
		t.Errorf("exhausted attempts = %d, want %d", n, jevMaxAttempts)
	}

	// Non-retryable statuses fail on the first attempt.
	for _, code := range []int{http.StatusUnauthorized, http.StatusBadRequest, http.StatusUnprocessableEntity} {
		attempts.Store(0)
		srv4 := jevTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			w.WriteHeader(code)
			_, _ = fmt.Fprint(w, `{"error":"nope"}`)
		})
		c4 := NewGuardedJevClientWithKey(srv4.URL, "m", "k")
		_, err := c4.Decide(context.Background(), "s", map[string]JevQuestion{"q": JevNoul("q?")})
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%d", code)) {
			t.Errorf("status %d: err = %v", code, err)
		}
		if n := attempts.Load(); n != 1 {
			t.Errorf("status %d: attempts = %d, want 1 (no retry)", code, n)
		}
	}

	// A 200 with an undecodable body is not retried either.
	attempts.Store(0)
	srv5 := jevTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		_, _ = fmt.Fprint(w, `not json`)
	})
	c5 := NewGuardedJevClientWithKey(srv5.URL, "m", "k")
	if _, err := c5.Decide(context.Background(), "s", map[string]JevQuestion{"q": JevNoul("q?")}); err == nil {
		t.Fatal("invalid JSON must error")
	}
	if n := attempts.Load(); n != 1 {
		t.Errorf("decode failure attempts = %d, want 1", n)
	}
}

// TestJevDecideStatsOnError pins the failure report: OK=false, error text,
// zero tokens — failures are counted in the ledger like successes.
func TestJevDecideStatsOnError(t *testing.T) {
	srv := jevTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprint(w, `{"error":"bad key"}`)
	})
	c := NewGuardedJevClientWithKey(srv.URL, "jev-1.16.0", "wrong").
		TagUsage("rss_classify", ChatSourceJev, "jev")
	recorded := captureCallStats(t, c)
	if _, err := c.Decide(context.Background(), "s", map[string]JevQuestion{"q": JevNoul("q?")}); err == nil {
		t.Fatal("401 must error")
	}
	calls := *recorded
	if len(calls) != 1 {
		t.Fatalf("stats calls = %d, want 1", len(calls))
	}
	s := calls[0]
	if s.OK || s.Error == "" || s.PromptTokens != 0 || s.Model != "jev-1.16.0" {
		t.Errorf("failure stats = %+v", s)
	}
}

// TestJevDecideContextCancel pins that a cancelled context aborts the call
// promptly (a wedged endpoint must not hang the drain past its budget). The
// handler blocks on a test-controlled channel (NOT r.Context().Done() — an
// idle HTTP/1.1 handler may never see the client disconnect, which would
// hang httptest.Server.Close); the cleanup closes the channel before the
// server cleanup runs (LIFO).
func TestJevDecideContextCancel(t *testing.T) {
	release := make(chan struct{})
	srv := jevTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		<-release
	})
	t.Cleanup(func() { close(release) })
	c := NewGuardedJevClientWithKey(srv.URL, "m", "k")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := c.Decide(ctx, "s", map[string]JevQuestion{"q": JevNoul("q?")}); err == nil {
		t.Fatal("cancelled context must error")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("cancel took %v, want prompt abort", elapsed)
	}
}

// TestJevDecideSSRFGuard pins that a note-sourced Jev URL dials through the
// SSRF guard: a loopback target is refused when the escape hatch is off.
func TestJevDecideSSRFGuard(t *testing.T) {
	old := AllowPrivateHosts
	AllowPrivateHosts = false
	t.Cleanup(func() { AllowPrivateHosts = old })
	c := NewGuardedJevClientWithKey("http://127.0.0.1:1", "m", "k")
	_, err := c.Decide(context.Background(), "s", map[string]JevQuestion{"q": JevNoul("q?")})
	if err == nil || !strings.Contains(err.Error(), "non-public") {
		t.Errorf("loopback dial must be refused by the guard, got: %v", err)
	}
}

// TestParseRetryAfter pins the Retry-After parsing: integer seconds only,
// non-positive/garbage ignored, capped at jevMaxRetryAfter.
func TestParseRetryAfter(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want time.Duration
	}{
		{"", 0},
		{"abc", 0},
		{"-5", 0},
		{"0", 0},
		{"5", 5 * time.Second},
		{" 7 ", 7 * time.Second},
		{"999", jevMaxRetryAfter},            // capped
		{"Wed, 21 Oct 2015 07:28:00 GMT", 0}, // HTTP-date form ignored
	} {
		if got := parseRetryAfter(tc.in); got != tc.want {
			t.Errorf("parseRetryAfter(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

// TestJevQuestionConstructors pins the question serialization shapes
// (noul omits criteria; score carries a levels array; choice an option map).
func TestJevQuestionConstructors(t *testing.T) {
	marshal := func(q JevQuestion) string {
		b, err := json.Marshal(q)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		return string(b)
	}
	if got := marshal(JevNoul("q?")); got != `{"type":"noul","instructions":"q?"}` {
		t.Errorf("noul = %s", got)
	}
	if got := marshal(JevScore("q?", []string{"a", "b"})); got != `{"type":"score","instructions":"q?","criteria":["a","b"]}` {
		t.Errorf("score = %s", got)
	}
	if got := marshal(JevChoice("q?", map[string]string{"x": "desc"})); got != `{"type":"choice","instructions":"q?","criteria":{"x":"desc"}}` {
		t.Errorf("choice = %s", got)
	}
}

// TestJevDecideRetryAfterHonored pins that a positive Retry-After hint wins
// over the exponential backoff: with the base delay shrunk to 1ms, a
// Retry-After: 1 response must still space the retry ~1s apart (a client
// that ignored the hint would retry in ~1ms and hammer a rate-limited API).
func TestJevDecideRetryAfterHonored(t *testing.T) {
	shrinkJevBackoff(t)
	var attempts atomic.Int32
	srv := jevTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = fmt.Fprint(w, `{"model":"m","answers":{},"usage":{}}`)
	})
	c := NewGuardedJevClientWithKey(srv.URL, "m", "k")
	start := time.Now()
	if _, err := c.Decide(context.Background(), "s", map[string]JevQuestion{"q": JevNoul("q?")}); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if n := attempts.Load(); n != 2 {
		t.Errorf("attempts = %d, want 2", n)
	}
	if elapsed := time.Since(start); elapsed < 500*time.Millisecond {
		t.Errorf("retry after %v — Retry-After: 1 not honored (want >= 500ms)", elapsed)
	}
}

// TestJevDecideBackoffCtxCancel pins that a long server-sent backoff wait is
// ctx-aware: a rate-limiting endpoint must not park the drain past the
// caller's budget (the wait aborts with the ctx error, no further attempts).
func TestJevDecideBackoffCtxCancel(t *testing.T) {
	var attempts atomic.Int32
	srv := jevTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.Header().Set("Retry-After", "5")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	c := NewGuardedJevClientWithKey(srv.URL, "m", "k")
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := c.Decide(ctx, "s", map[string]JevQuestion{"q": JevNoul("q?")})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want context.DeadlineExceeded", err)
	}
	if n := attempts.Load(); n != 1 {
		t.Errorf("attempts = %d, want 1 (no retry after ctx cancel)", n)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("cancel during backoff took %v, want prompt abort", elapsed)
	}
}

// TestJevDecideSingleStatsCallAcrossRetries pins the ledger contract: one
// Decide call reports exactly ONE stats entry (not one per HTTP attempt) —
// retries must not inflate the ledger's call and token counts.
func TestJevDecideSingleStatsCallAcrossRetries(t *testing.T) {
	shrinkJevBackoff(t)
	var attempts atomic.Int32
	srv := jevTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) <= 2 {
			w.WriteHeader(529)
			return
		}
		_, _ = fmt.Fprint(w, `{"model":"m","answers":{},"usage":{"input_tokens":5,"output_tokens":2}}`)
	})
	c := NewGuardedJevClientWithKey(srv.URL, "m", "k").TagUsage("rss_classify", ChatSourceJev, "jev")
	recorded := captureCallStats(t, c)
	if _, err := c.Decide(context.Background(), "s", map[string]JevQuestion{"q": JevNoul("q?")}); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if n := attempts.Load(); n != 3 {
		t.Errorf("attempts = %d, want 3", n)
	}
	calls := *recorded
	if len(calls) != 1 {
		t.Fatalf("stats calls = %d, want 1 (one per Decide, not per attempt)", len(calls))
	}
	if s := calls[0]; !s.OK || s.PromptTokens != 5 || s.CompletionTokens != 2 || s.TotalTokens != 7 {
		t.Errorf("stats = %+v, want OK with 5+2 tokens", s)
	}
}

// TestJevDecideNoAuthHeaderWithoutKey pins that a client without an API key
// sends no Authorization header at all (not a bare "Bearer ").
func TestJevDecideNoAuthHeaderWithoutKey(t *testing.T) {
	var gotAuth string
	srv := jevTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = fmt.Fprint(w, `{"model":"m","answers":{},"usage":{}}`)
	})
	c := NewGuardedJevClientWithKey(srv.URL, "m", "")
	if _, err := c.Decide(context.Background(), "s", map[string]JevQuestion{"q": JevNoul("q?")}); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if gotAuth != "" {
		t.Errorf("Authorization = %q, want no header without a key", gotAuth)
	}
}

// TestJevDecideMarshalError pins that an unmarshalable state/questions payload
// fails BEFORE any dial (no network traffic for a request that can never be
// sent) and still reports to the stats ledger as a failed call.
func TestJevDecideMarshalError(t *testing.T) {
	c := NewGuardedJevClientWithKey("http://127.0.0.1:1", "m", "k")
	recorded := captureCallStats(t, c)
	for _, tc := range []struct {
		name      string
		state     any
		questions map[string]JevQuestion
	}{
		{"state", make(chan int), map[string]JevQuestion{"q": JevNoul("q?")}},
		{"question-criteria", "s", map[string]JevQuestion{"q": {Type: "noul", Instructions: "q?", Criteria: make(chan int)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := c.Decide(context.Background(), tc.state, tc.questions); err == nil ||
				!strings.Contains(err.Error(), "marshal") {
				t.Errorf("err = %v, want a marshal error", err)
			}
		})
	}
	// No dial happened (nothing listens on 127.0.0.1:1), but the ledger saw
	// the failed calls.
	if calls := *recorded; len(calls) != 2 {
		t.Errorf("stats calls = %d, want 2 (one per failed Decide)", len(calls))
	}
}

// TestJevErrSnippet pins the error-body snippet contract: trimmed, capped at
// 300 bytes plus an ellipsis, and — for multibyte input — cut on a UTF-8
// rune boundary so a hostile endpoint cannot inject invalid UTF-8 into logs
// and the UI's classify_error.
func TestJevErrSnippet(t *testing.T) {
	if got := jevErrSnippet([]byte("  {\"error\":\"bad\"}  ")); got != `{"error":"bad"}` {
		t.Errorf("short snippet = %q, want trimmed passthrough", got)
	}
	long := strings.Repeat("x", 500)
	got := jevErrSnippet([]byte(long))
	if len(got) != 300+len("…") || got[:300] != long[:300] || !strings.HasSuffix(got, "…") {
		t.Errorf("long snippet not capped at 300 bytes + ellipsis (len %d)", len(got))
	}
	// "a" + 200×"€" = 601 bytes; byte 300 lands mid-rune, so a naive
	// s[:300] cut would split the euro sign.
	multi := "a" + strings.Repeat("€", 200)
	got = jevErrSnippet([]byte(multi))
	if !utf8.ValidString(got) {
		t.Errorf("snippet split a rune (invalid UTF-8): %q", got)
	}
	if !strings.HasSuffix(got, "…") {
		t.Errorf("multibyte snippet missing ellipsis: %q", got)
	}
}
