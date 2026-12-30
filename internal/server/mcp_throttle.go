package server

import (
	"sync"
	"time"
)

const (
	// mcpThrottleFreeFailures is the number of unauthenticated /mcp failures
	// tolerated per key before exponential backoff kicks in. Agents may make
	// honest mistakes (expired token, typo), so this is more lenient than the
	// login throttle.
	mcpThrottleFreeFailures = 10
	// mcpThrottleMaxDelay caps the block window per key.
	mcpThrottleMaxDelay = 60 * time.Second
)

// keyThrottle is a per-key exponential-backoff failure throttle. It shares
// the state machine with the login throttle: the first N failures are free,
// then each additional failure blocks the key with exponentially growing
// delays; an authenticated success clears the key's counter entirely.
//
// Used for unauthenticated /mcp attempts and /ingest/* bearer-token attempts,
// both keyed by client IP. Requests relayed through the MCP proxy tunnel
// carry a synthetic RemoteAddr ("mentis-tunnel"), so they are throttled in
// their own bucket, separate from LAN clients.
type keyThrottle struct {
	mu           sync.Mutex
	now          func() time.Time
	keys         map[string]throttleState
	freeFailures int
	maxDelay     time.Duration
}

func newKeyThrottle(freeFailures int, maxDelay time.Duration) *keyThrottle {
	return &keyThrottle{
		now:          time.Now,
		keys:         make(map[string]throttleState),
		freeFailures: freeFailures,
		maxDelay:     maxDelay,
	}
}

// allow reports whether the key may attempt authentication now; when false,
// it returns how long the key stays blocked.
func (k *keyThrottle) allow(key string) (time.Duration, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()

	now := k.now()
	k.prune(now)

	if wait, blocked := remainingDelay(k.keys[boundThrottleKey(key)], now); blocked {
		return wait, false
	}
	return 0, true
}

// recordFailure counts a failed authentication attempt for the key.
func (k *keyThrottle) recordFailure(key string) {
	k.mu.Lock()
	defer k.mu.Unlock()

	now := k.now()
	k.prune(now)
	key = boundThrottleKey(key)
	putThrottleState(k.keys, key, nextThrottleState(k.keys[key], now, k.freeFailures, k.maxDelay), now)
}

// recordSuccess clears the key's failure history after a successful
// authentication.
func (k *keyThrottle) recordSuccess(key string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.keys, boundThrottleKey(key))
}

func (k *keyThrottle) prune(now time.Time) {
	for key, state := range k.keys {
		if now.Sub(state.LastSeen) > loginThrottleStateTTL {
			delete(k.keys, key)
		}
	}
}

// MCP post-auth rate limit (M-4 residual): an AUTHORIZED client is bounded to
// a sustained request rate per credential / client IP, so a valid credential
// cannot spam tool fan-out (add_todo job storms) without limit.
const (
	// mcpAuthRatePerSec is the sustained authorized-request rate: 60/min.
	mcpAuthRatePerSec = 1.0
	// mcpAuthBurst absorbs short interactive bursts (an agent chaining tool
	// calls) before the sustained rate applies.
	mcpAuthBurst = 20.0
)

// tokenBucket is a per-key token bucket rate limiter. Unlike keyThrottle
// (exponential backoff on FAILURES), it bounds the sustained request rate of
// authenticated clients. Keys are bounded exactly like the throttle maps
// (throttleMaxKeys, stalest eviction, boundThrottleKey digesting).
type tokenBucket struct {
	mu    sync.Mutex
	now   func() time.Time
	keys  map[string]*bucketState
	rate  float64 // tokens per second
	burst float64
}

type bucketState struct {
	tokens float64
	last   time.Time
}

func newTokenBucket(ratePerSec, burst float64) *tokenBucket {
	if ratePerSec <= 0 {
		ratePerSec = 1.0
	}
	if burst <= 0 {
		burst = 1.0
	}
	return &tokenBucket{
		now:   time.Now,
		keys:  make(map[string]*bucketState),
		rate:  ratePerSec,
		burst: burst,
	}
}

// allow consumes one token for key, refilling at the configured rate up to
// the burst. It reports whether the request may proceed.
func (b *tokenBucket) allow(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()

	now := b.now()
	key = boundThrottleKey(key)
	st, ok := b.keys[key]
	if !ok {
		if len(b.keys) >= throttleMaxKeys {
			// Evict the stalest entry so attacker-chosen keys cannot grow
			// the map without bound (same policy as the throttle maps).
			oldestKey := ""
			var oldest time.Time
			for k, v := range b.keys {
				if oldestKey == "" || v.last.Before(oldest) {
					oldestKey, oldest = k, v.last
				}
			}
			if oldestKey != "" {
				delete(b.keys, oldestKey)
			}
		}
		st = &bucketState{tokens: b.burst, last: now}
		b.keys[key] = st
	}
	st.tokens += now.Sub(st.last).Seconds() * b.rate
	if st.tokens > b.burst {
		st.tokens = b.burst
	}
	st.last = now
	if st.tokens < 1 {
		return false
	}
	st.tokens--
	return true
}
