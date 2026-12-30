package server

// Regression tests for the MCP post-auth rate limit (super-deep M-4 residual,
// fix 4) and the length-hiding MCP token compare (auth residual, fix 6).

import (
	"net/http"
	"testing"
)

func TestMCPAuthorizedRateLimitEngages(t *testing.T) {
	s, _ := newMCPTestServer(t)
	s.mcpToken = "rate-limit-token"

	// Burst 20 at 60/min sustained: a rapid burst beyond the bucket must be
	// answered 429 while the first burst-sized window still succeeds.
	const total = 40
	okCount, limited := 0, 0
	for i := 0; i < total; i++ {
		w := mcpPerform(t, s, "rate-limit-token", "ping", `{}`)
		switch w.Code {
		case http.StatusOK:
			okCount++
		case http.StatusTooManyRequests:
			limited++
			if w.Header().Get("Retry-After") == "" {
				t.Fatal("429 must carry Retry-After")
			}
		default:
			t.Fatalf("request %d: status = %d, want 200 or 429", i+1, w.Code)
		}
	}
	if okCount < mcpAuthBurst {
		t.Fatalf("only %d requests passed, want at least the burst (%d)", okCount, int(mcpAuthBurst))
	}
	if limited < total-int(mcpAuthBurst)-2 {
		t.Fatalf("only %d requests limited out of %d, want the bucket to engage", limited, total)
	}
}

func TestMCPUnauthenticatedFailuresDoNotConsumeAuthBucket(t *testing.T) {
	s, _ := newMCPTestServer(t)
	s.mcpToken = "rate-limit-token"

	// Unauthenticated failures are answered 401 by the failure throttle and
	// never reach the post-auth bucket.
	for i := 0; i < 5; i++ {
		if w := mcpPerform(t, s, "wrong-token", "ping", `{}`); w.Code != http.StatusUnauthorized {
			t.Fatalf("bad token request %d: status = %d, want 401", i+1, w.Code)
		}
	}
	// The authorized bucket is still full.
	for i := 0; i < int(mcpAuthBurst); i++ {
		if w := mcpPerform(t, s, "rate-limit-token", "ping", `{}`); w.Code != http.StatusOK {
			t.Fatalf("authorized request %d after unauth failures: status = %d, want 200 (bucket untouched)", i+1, w.Code)
		}
	}
}

func TestMCPAuthBucketKeysPerCredential(t *testing.T) {
	s, sessionToken := newMCPTestServer(t)
	s.mcpToken = "rate-limit-token"

	// Exhaust the MCP-token bucket...
	for i := 0; i < int(mcpAuthBurst)+5; i++ {
		mcpPerform(t, s, "rate-limit-token", "ping", `{}`)
	}
	if w := mcpPerform(t, s, "rate-limit-token", "ping", `{}`); w.Code != http.StatusTooManyRequests {
		t.Fatalf("exhausted token bucket: status = %d, want 429", w.Code)
	}
	// ...while a different credential (the session token) has its own bucket.
	if w := mcpPerform(t, s, sessionToken, "ping", `{}`); w.Code != http.StatusOK {
		t.Fatalf("different credential shares the bucket: status = %d, want 200", w.Code)
	}
}

func TestMCPTokenEqual(t *testing.T) {
	cases := []struct {
		provided, configured string
		want                 bool
	}{
		{"secret", "secret", true},
		{"secret", "Secret", false},
		{"secret-longer", "secret", false}, // length mismatch must not match
		{"secret", "secret-longer", false},
		{"", "secret", false},
		{"secret", "", false}, // unconfigured token never authorizes
		{"", "", false},
		{"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", false},
	}
	for _, tc := range cases {
		if got := mcpTokenEqual(tc.provided, tc.configured); got != tc.want {
			t.Errorf("mcpTokenEqual(%q, %q) = %v, want %v", tc.provided, tc.configured, got, tc.want)
		}
	}
}
