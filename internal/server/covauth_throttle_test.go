package server

import (
	"testing"
	"time"
)

// covauthFakeClock returns a controllable clock for the throttles.
func covauthFakeClock(start time.Time) (func() time.Time, *time.Time) {
	now := start
	return func() time.Time { return now }, &now
}

func TestCovauthNextThrottleStateFreeFailuresThenBackoff(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	// The first freeFailures failures never block.
	state := throttleState{}
	for i := 1; i <= 3; i++ {
		state = nextThrottleState(state, now, 3, 30*time.Second)
		if state.Failures != i {
			t.Fatalf("failures = %d, want %d", state.Failures, i)
		}
		if !state.BlockedUntil.IsZero() {
			t.Fatalf("failure %d must not block (free failures), blocked until %v", i, state.BlockedUntil)
		}
		if !state.LastSeen.Equal(now) {
			t.Fatalf("LastSeen = %v, want %v", state.LastSeen, now)
		}
	}

	// Failure 4 (one past the free allowance) blocks for 2^0 = 1s.
	state = nextThrottleState(state, now, 3, 30*time.Second)
	if want := now.Add(time.Second); !state.BlockedUntil.Equal(want) {
		t.Fatalf("BlockedUntil = %v, want %v", state.BlockedUntil, want)
	}

	// Exponential growth: 2s, 4s, 8s...
	state = nextThrottleState(state, now, 3, 30*time.Second)
	if want := now.Add(2 * time.Second); !state.BlockedUntil.Equal(want) {
		t.Fatalf("BlockedUntil = %v, want %v", state.BlockedUntil, want)
	}
	state = nextThrottleState(state, now, 3, 30*time.Second)
	if want := now.Add(4 * time.Second); !state.BlockedUntil.Equal(want) {
		t.Fatalf("BlockedUntil = %v, want %v", state.BlockedUntil, want)
	}
}

func TestCovauthNextThrottleStateCapsAtMaxDelay(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	state := throttleState{Failures: 20} // exponent would be 2^16 s without a cap
	state = nextThrottleState(state, now, 3, 30*time.Second)
	if want := now.Add(30 * time.Second); !state.BlockedUntil.Equal(want) {
		t.Fatalf("BlockedUntil = %v, want capped %v", state.BlockedUntil, want)
	}

	// The MCP throttle caps at 60s with 10 free failures.
	state = throttleState{Failures: 30}
	state = nextThrottleState(state, now, mcpThrottleFreeFailures, mcpThrottleMaxDelay)
	if want := now.Add(mcpThrottleMaxDelay); !state.BlockedUntil.Equal(want) {
		t.Fatalf("BlockedUntil = %v, want capped %v", state.BlockedUntil, want)
	}
}

func TestCovauthRemainingDelay(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	if wait, blocked := remainingDelay(throttleState{}, now); blocked || wait != 0 {
		t.Fatalf("zero state: blocked=%v wait=%v, want unblocked", blocked, wait)
	}
	// Block already expired.
	past := throttleState{BlockedUntil: now.Add(-time.Second)}
	if wait, blocked := remainingDelay(past, now); blocked || wait != 0 {
		t.Fatalf("expired block: blocked=%v wait=%v, want unblocked", blocked, wait)
	}
	// Block exactly at now is no longer blocking (now.Before is strict).
	edge := throttleState{BlockedUntil: now}
	if _, blocked := remainingDelay(edge, now); blocked {
		t.Fatal("block ending exactly now must not block")
	}
	// Active block reports the remaining wait.
	active := throttleState{BlockedUntil: now.Add(1500 * time.Millisecond)}
	wait, blocked := remainingDelay(active, now)
	if !blocked || wait != 1500*time.Millisecond {
		t.Fatalf("active block: blocked=%v wait=%v, want true/1.5s", blocked, wait)
	}
}

func TestCovauthThrottleKeyHelpers(t *testing.T) {
	if got := throttleKeyUsername(""); got != "<empty>" {
		t.Fatalf("throttleKeyUsername(\"\") = %q", got)
	}
	if got := throttleKeyUsername("admin"); got != "admin" {
		t.Fatalf("throttleKeyUsername(admin) = %q", got)
	}
	if got := throttleKeyIP(""); got != "<unknown>" {
		t.Fatalf("throttleKeyIP(\"\") = %q", got)
	}
	if got := throttleKeyIP("203.0.113.7"); got != "203.0.113.7" {
		t.Fatalf("throttleKeyIP = %q", got)
	}
}

func TestCovauthFormatRetryAfter(t *testing.T) {
	cases := []struct {
		wait time.Duration
		want string
	}{
		{0, "1"},
		{500 * time.Millisecond, "1"},
		{time.Second, "1"},
		{1200 * time.Millisecond, "2"},
		{30 * time.Second, "30"},
		{61 * time.Second, "61"},
	}
	for _, tc := range cases {
		if got := formatRetryAfter(tc.wait); got != tc.want {
			t.Errorf("formatRetryAfter(%v) = %q, want %q", tc.wait, got, tc.want)
		}
	}
}

func TestCovauthLoginThrottleBlocksAfterFreeFailures(t *testing.T) {
	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	clock, nowPtr := covauthFakeClock(now)
	l := newLoginThrottle()
	l.now = clock

	if _, ok := l.allow("admin", "203.0.113.1"); !ok {
		t.Fatal("fresh key must be allowed")
	}

	// Three free failures (loginThrottleFreeFailures = 3).
	for i := 0; i < loginThrottleFreeFailures; i++ {
		l.recordFailure("admin", "203.0.113.1")
	}
	if _, ok := l.allow("admin", "203.0.113.1"); !ok {
		t.Fatal("still within free failures — must be allowed")
	}

	// The next failure blocks both the username and the IP for 1s.
	l.recordFailure("admin", "203.0.113.1")
	wait, ok := l.allow("admin", "203.0.113.1")
	if ok {
		t.Fatal("expected block after free failures are exhausted")
	}
	if wait <= 0 || wait > time.Second {
		t.Fatalf("wait = %v, want (0, 1s]", wait)
	}

	// The username key blocks other IPs too, and the IP key blocks other
	// usernames — both dimensions are throttled independently.
	if _, ok := l.allow("admin", "198.51.100.9"); ok {
		t.Fatal("blocked username must block from any IP")
	}
	if _, ok := l.allow("other", "203.0.113.1"); ok {
		t.Fatal("blocked IP must block any username")
	}
	// An unrelated pair is unaffected.
	if _, ok := l.allow("other", "198.51.100.9"); !ok {
		t.Fatal("unrelated username/IP pair must stay allowed")
	}

	// After the backoff elapses the key is allowed again.
	*nowPtr = now.Add(2 * time.Second)
	if _, ok := l.allow("admin", "203.0.113.1"); !ok {
		t.Fatal("block must lift after the backoff window")
	}
}

func TestCovauthLoginThrottleSuccessClearsState(t *testing.T) {
	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	clock, _ := covauthFakeClock(now)
	l := newLoginThrottle()
	l.now = clock

	for i := 0; i < loginThrottleFreeFailures+2; i++ {
		l.recordFailure("admin", "203.0.113.1")
	}
	if _, ok := l.allow("admin", "203.0.113.1"); ok {
		t.Fatal("expected blocked before success")
	}
	l.recordSuccess("admin", "203.0.113.1")
	if _, ok := l.allow("admin", "203.0.113.1"); !ok {
		t.Fatal("recordSuccess must clear both keys")
	}
	// Clearing is per-key: a different username/IP keeps its own state.
	l.recordFailure("admin", "203.0.113.1")
	l.recordFailure("admin", "203.0.113.1")
	l.recordFailure("admin", "203.0.113.1")
	l.recordFailure("admin", "203.0.113.1")
	l.recordSuccess("admin", "198.51.100.9") // different IP: must not clear 203.0.113.1
	if _, ok := l.allow("admin", "203.0.113.1"); ok {
		t.Fatal("recordSuccess on another IP must not clear this IP's block")
	}
}

func TestCovauthLoginThrottlePrunesStaleState(t *testing.T) {
	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	clock, nowPtr := covauthFakeClock(now)
	l := newLoginThrottle()
	l.now = clock

	l.recordFailure("admin", "203.0.113.1")
	// Move far past the state TTL; the next allow prunes the entry, so even
	// a previously blocked key starts over.
	*nowPtr = now.Add(loginThrottleStateTTL + time.Minute)
	if _, ok := l.allow("admin", "203.0.113.1"); !ok {
		t.Fatal("stale state must be pruned after the TTL")
	}
	if len(l.username) != 0 || len(l.ip) != 0 {
		t.Fatalf("prune must drop stale entries, have username=%d ip=%d", len(l.username), len(l.ip))
	}
}

func TestCovauthKeyThrottleFreeFailuresAndBackoff(t *testing.T) {
	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	clock, nowPtr := covauthFakeClock(now)
	k := newKeyThrottle()
	k.now = clock

	if _, ok := k.allow("203.0.113.1"); !ok {
		t.Fatal("fresh key must be allowed")
	}
	for i := 0; i < mcpThrottleFreeFailures; i++ {
		k.recordFailure("203.0.113.1")
	}
	if _, ok := k.allow("203.0.113.1"); !ok {
		t.Fatal("within free failures — must be allowed")
	}

	k.recordFailure("203.0.113.1") // failure 11 blocks for 1s
	wait, ok := k.allow("203.0.113.1")
	if ok {
		t.Fatal("expected block after free failures")
	}
	if wait <= 0 || wait > time.Second {
		t.Fatalf("wait = %v, want (0, 1s]", wait)
	}
	// Other keys are unaffected.
	if _, ok := k.allow("198.51.100.9"); !ok {
		t.Fatal("other keys must be unaffected")
	}

	// Backoff lifts.
	*nowPtr = now.Add(2 * time.Second)
	if _, ok := k.allow("203.0.113.1"); !ok {
		t.Fatal("block must lift after the backoff")
	}

	// Success clears the counter entirely.
	for i := 0; i < mcpThrottleFreeFailures+1; i++ {
		k.recordFailure("203.0.113.1")
	}
	k.recordSuccess("203.0.113.1")
	if _, ok := k.allow("203.0.113.1"); !ok {
		t.Fatal("recordSuccess must clear the key")
	}
	if len(k.keys) != 0 {
		t.Fatalf("recordSuccess must delete the key, have %d entries", len(k.keys))
	}
}

func TestCovauthKeyThrottlePrunesStaleKeys(t *testing.T) {
	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	clock, nowPtr := covauthFakeClock(now)
	k := newKeyThrottle()
	k.now = clock

	k.recordFailure("203.0.113.1")
	*nowPtr = now.Add(loginThrottleStateTTL + time.Minute)
	if _, ok := k.allow("203.0.113.1"); !ok {
		t.Fatal("stale key must be pruned after the TTL")
	}
	if len(k.keys) != 0 {
		t.Fatalf("prune must drop stale keys, have %d", len(k.keys))
	}
}

func TestCovauthThrottlesAreConcurrencySafe(t *testing.T) {
	// The throttles guard every login/MCP attempt, so concurrent use must
	// not race or corrupt the maps.
	l := newLoginThrottle()
	k := newKeyThrottle()
	done := make(chan struct{}, 8)
	for i := 0; i < 8; i++ {
		go func() {
			defer func() { done <- struct{}{} }()
			for j := 0; j < 200; j++ {
				l.allow("admin", "203.0.113.1")
				l.recordFailure("admin", "203.0.113.1")
				l.recordSuccess("admin", "203.0.113.1")
				k.allow("203.0.113.1")
				k.recordFailure("203.0.113.1")
				k.recordSuccess("203.0.113.1")
			}
		}()
	}
	for i := 0; i < 8; i++ {
		<-done
	}
}
