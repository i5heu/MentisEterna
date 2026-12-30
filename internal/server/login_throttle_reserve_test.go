package server

// Regression tests for the login-throttle check-and-reserve atomicity
// (auth #3 residual, fix 14): the block check and the password-verification
// slot reservation are one atomic step, so a concurrent burst cannot pass
// more times than there are argon2 slots.

import (
	"sync"
	"testing"
	"time"
)

func TestAllowReserveCapsConcurrentSlots(t *testing.T) {
	const cap = 4
	l := newLoginThrottle()
	l.verifySem = make(chan struct{}, cap)

	// A burst of concurrent attempts, none of which releases its slot:
	// exactly `cap` may pass, the rest must be refused with loginAllowNoSlot.
	const burst = 32
	var mu sync.Mutex
	counts := map[loginAllowResult]int{}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < burst; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, res := l.allowReserve("admin", "203.0.113.1")
			mu.Lock()
			counts[res]++
			mu.Unlock()
		}()
	}
	close(start)
	wg.Wait()

	if counts[loginAllowOK] != cap {
		t.Fatalf("allowed = %d, want exactly %d (slot cap)", counts[loginAllowOK], cap)
	}
	if counts[loginAllowNoSlot] != burst-cap {
		t.Fatalf("no-slot refusals = %d, want %d", counts[loginAllowNoSlot], burst-cap)
	}
	if counts[loginAllowBlocked] != 0 {
		t.Fatalf("unexpected throttle blocks: %d", counts[loginAllowBlocked])
	}
}

func TestAllowReserveSlotReleasedByRecordFailure(t *testing.T) {
	l := newLoginThrottle()
	l.verifySem = make(chan struct{}, 1)

	if _, res := l.allowReserve("admin", "203.0.113.1"); res != loginAllowOK {
		t.Fatalf("first reserve = %v, want OK", res)
	}
	if _, res := l.allowReserve("admin", "203.0.113.1"); res != loginAllowNoSlot {
		t.Fatalf("second reserve with cap 1 = %v, want NoSlot", res)
	}
	l.recordFailure("admin", "203.0.113.1") // releases the held slot
	if _, res := l.allowReserve("admin", "203.0.113.1"); res != loginAllowOK && res != loginAllowBlocked {
		t.Fatalf("reserve after recordFailure = %v, want OK or Blocked (slot released)", res)
	}
}

func TestAllowReserveSlotReleasedByRecordSuccess(t *testing.T) {
	l := newLoginThrottle()
	l.verifySem = make(chan struct{}, 1)

	if _, res := l.allowReserve("admin", "203.0.113.1"); res != loginAllowOK {
		t.Fatalf("first reserve = %v, want OK", res)
	}
	l.recordSuccess("admin", "203.0.113.1")
	if _, res := l.allowReserve("admin", "203.0.113.1"); res != loginAllowOK {
		t.Fatalf("reserve after recordSuccess = %v, want OK (slot released)", res)
	}
}

func TestAllowReserveExplicitRelease(t *testing.T) {
	l := newLoginThrottle()
	l.verifySem = make(chan struct{}, 1)
	if _, res := l.allowReserve("admin", "203.0.113.1"); res != loginAllowOK {
		t.Fatalf("first reserve = %v, want OK", res)
	}
	l.releaseSlot() // error path before any record*
	if _, res := l.allowReserve("admin", "203.0.113.1"); res != loginAllowOK {
		t.Fatalf("reserve after explicit release = %v, want OK", res)
	}
	// Releasing more than held is a safe no-op.
	l.releaseSlot()
	l.releaseSlot()
}

func TestAllowReserveStillHonorsThrottleBlock(t *testing.T) {
	l := newLoginThrottle()
	l.verifySem = make(chan struct{}, 4)
	now := time.Now()
	l.now = func() time.Time { return now }

	for i := 0; i <= loginThrottleFreeFailures; i++ {
		l.recordFailure("admin", "203.0.113.1")
	}
	wait, res := l.allowReserve("admin", "203.0.113.1")
	if res != loginAllowBlocked {
		t.Fatalf("blocked reserve = %v, want loginAllowBlocked", res)
	}
	if wait <= 0 {
		t.Fatalf("blocked reserve wait = %v, want > 0", wait)
	}
	// A blocked attempt must not consume a slot.
	if got := len(l.verifySem); got != 0 {
		t.Fatalf("blocked attempt consumed %d slots, want 0", got)
	}
}

func TestAllowDoesNotConsumeSlots(t *testing.T) {
	// Existing direct callers of allow() (pinned tests) never reserve:
	// allow() must keep its exact old semantics even with a semaphore set.
	l := newLoginThrottle()
	l.verifySem = make(chan struct{}, 1)
	for i := 0; i < 10; i++ {
		if _, ok := l.allow("admin", "203.0.113.1"); !ok {
			t.Fatalf("allow() call %d refused; allow() must not reserve slots", i+1)
		}
	}
	if got := len(l.verifySem); got != 0 {
		t.Fatalf("allow() consumed %d slots, want 0", got)
	}
}

func TestAllowReserveNilSemaphoreIsUnbounded(t *testing.T) {
	// Directly-constructed test throttles keep the old unbounded behavior.
	l := newLoginThrottle()
	for i := 0; i < 50; i++ {
		if _, res := l.allowReserve("admin", "203.0.113.1"); res != loginAllowOK {
			t.Fatalf("reserve %d with nil semaphore = %v, want OK", i+1, res)
		}
	}
}
