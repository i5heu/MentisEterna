package server

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"sync"
	"time"
)

const (
	loginThrottleFreeFailures = 3
	loginThrottleMaxDelay     = 30 * time.Second
	loginThrottleStateTTL     = 15 * time.Minute
	// throttleMaxKeys bounds each throttle map so attacker-chosen keys
	// (username spray, IP rotation) cannot grow memory without bound. When a
	// map is full, the stalest entry is evicted to make room for a new key.
	throttleMaxKeys = 4096
	// throttleMaxKeyLen bounds the memory a single map key can pin; longer
	// keys are replaced by their SHA-256 digest (throttling still applies,
	// memory stays bounded).
	throttleMaxKeyLen = 128
)

type loginThrottle struct {
	mu   sync.Mutex
	now  func() time.Time
	pair map[string]throttleState // keyed by username+ip: a block never leaks across clients
	ip   map[string]throttleState
}

type throttleState struct {
	Failures     int
	BlockedUntil time.Time
	LastSeen     time.Time
}

func newLoginThrottle() *loginThrottle {
	return &loginThrottle{
		now:  time.Now,
		pair: make(map[string]throttleState),
		ip:   make(map[string]throttleState),
	}
}

// boundThrottleKey caps the memory a throttle key can pin: keys longer than
// throttleMaxKeyLen are replaced by their SHA-256 digest.
func boundThrottleKey(key string) string {
	if len(key) <= throttleMaxKeyLen {
		return key
	}
	sum := sha256.Sum256([]byte(key))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// putThrottleState inserts or updates a state, evicting the stalest entry
// when the map is at its cap and the key is new.
func putThrottleState(m map[string]throttleState, key string, state throttleState, now time.Time) {
	if _, ok := m[key]; !ok && len(m) >= throttleMaxKeys {
		oldestKey := ""
		var oldest time.Time
		for k, v := range m {
			if oldestKey == "" || v.LastSeen.Before(oldest) {
				oldestKey, oldest = k, v.LastSeen
			}
		}
		if oldestKey != "" {
			delete(m, oldestKey)
		}
	}
	m[key] = state
}

func (l *loginThrottle) allow(username, ip string) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	l.prune(now)

	// The pair key scopes a username block to the client that earned it: one
	// attacker can no longer lock the account out for every other client.
	if wait, blocked := remainingDelay(l.pair[boundThrottleKey(username+"\x1f"+ip)], now); blocked {
		return wait, false
	}
	if wait, blocked := remainingDelay(l.ip[boundThrottleKey(ip)], now); blocked {
		return wait, false
	}
	return 0, true
}

func (l *loginThrottle) recordFailure(username, ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	l.prune(now)
	pairKey := boundThrottleKey(username + "\x1f" + ip)
	putThrottleState(l.pair, pairKey, nextThrottleState(l.pair[pairKey], now, loginThrottleFreeFailures, loginThrottleMaxDelay), now)
	ipKey := boundThrottleKey(ip)
	putThrottleState(l.ip, ipKey, nextThrottleState(l.ip[ipKey], now, loginThrottleFreeFailures, loginThrottleMaxDelay), now)
}

func (l *loginThrottle) recordSuccess(username, ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.pair, boundThrottleKey(username+"\x1f"+ip))
	delete(l.ip, boundThrottleKey(ip))
}

func (l *loginThrottle) prune(now time.Time) {
	for key, state := range l.pair {
		if now.Sub(state.LastSeen) > loginThrottleStateTTL {
			delete(l.pair, key)
		}
	}
	for key, state := range l.ip {
		if now.Sub(state.LastSeen) > loginThrottleStateTTL {
			delete(l.ip, key)
		}
	}
}

func nextThrottleState(state throttleState, now time.Time, freeFailures int, maxDelay time.Duration) throttleState {
	state.Failures++
	state.LastSeen = now
	if state.Failures > freeFailures {
		exponent := state.Failures - freeFailures - 1
		// Clamp in float space BEFORE converting to time.Duration:
		// 2^e · 1e9 overflows int64 for e >= 34 (negative delay => the block
		// silently never engages) and wraps to exactly 0 for e >= 55
		// (permanent throttle disable). Comparing in float space makes every
		// large exponent clamp to maxDelay instead.
		delaySeconds := math.Pow(2, float64(exponent))
		if delaySeconds <= 0 || delaySeconds > maxDelay.Seconds() {
			delaySeconds = maxDelay.Seconds()
		}
		state.BlockedUntil = now.Add(time.Duration(delaySeconds * float64(time.Second)))
	}
	return state
}

func remainingDelay(state throttleState, now time.Time) (time.Duration, bool) {
	if state.BlockedUntil.IsZero() || !now.Before(state.BlockedUntil) {
		return 0, false
	}
	return state.BlockedUntil.Sub(now), true
}

func throttleKeyUsername(username string) string {
	if username == "" {
		return "<empty>"
	}
	return username
}

func throttleKeyIP(ip string) string {
	if ip == "" {
		return "<unknown>"
	}
	return ip
}

func formatRetryAfter(wait time.Duration) string {
	seconds := int(math.Ceil(wait.Seconds()))
	if seconds < 1 {
		seconds = 1
	}
	return fmt.Sprintf("%d", seconds)
}
