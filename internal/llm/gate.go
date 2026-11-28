package llm

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/i5heu/MentisEterna/internal/config"
)

// gate serializes requests to one backend host: an optional concurrency cap
// (semaphore) and an optional minimum gap between the end of one request and
// the start of the next. One gate exists per host (scheme://host, port
// included), created on first use.
type gate struct {
	mu         sync.Mutex
	slots      chan struct{} // nil until first acquire with MaxConcurrency > 0
	lastFinish time.Time     // end time of the most recent request, for cooldown
}

var (
	gatesMu sync.Mutex
	gates   = map[string]*gate{}
)

func gateFor(host string) *gate {
	gatesMu.Lock()
	defer gatesMu.Unlock()
	g, ok := gates[host]
	if !ok {
		g = &gate{}
		gates[host] = g
	}
	return g
}

// throttledTransport wraps a base RoundTripper with the configurable
// concurrency cap, cooldown gap, and retry logic from [llm] config. When the
// knobs are left at their zero values it is a pass-through (plus the body
// rewind safety net).
type throttledTransport struct {
	base http.RoundTripper
}

func (t *throttledTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	cfg := config.Get().LLM

	// Safety net: ensure the body can be rewound for retries. The four
	// clients construct requests via http.NewRequest with *bytes.Reader or
	// *bytes.Buffer bodies, which already sets GetBody; this only covers
	// callers that did not.
	if req.Body != nil && req.GetBody == nil {
		body, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("read request body: %w", err)
		}
		req.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(body)), nil
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
	}

	g := gateFor(req.URL.Scheme + "://" + req.URL.Host)

	// Context-aware sleep: a cancelled/shut-down caller must not keep
	// burning cooldown and retry-delay time (nor hold a concurrency slot).
	waitCtx := req.Context()
	sleepOrCancel := func(d time.Duration) error {
		if d <= 0 {
			return nil
		}
		timer := time.NewTimer(d)
		defer func() { _ = timer.Stop() }()
		select {
		case <-waitCtx.Done():
			return waitCtx.Err()
		case <-timer.C:
			return nil
		}
	}

	// Cooldown wait BEFORE acquiring a slot: a sleeping request must not
	// consume one of the backend's concurrency slots.
	if cfg.RequestCooldownMS > 0 {
		g.mu.Lock()
		last := g.lastFinish
		g.mu.Unlock()
		if err := sleepOrCancel(time.Until(last.Add(time.Duration(cfg.RequestCooldownMS) * time.Millisecond))); err != nil {
			return nil, err
		}
	}
	if cfg.MaxConcurrency > 0 {
		g.mu.Lock()
		if g.slots == nil {
			g.slots = make(chan struct{}, cfg.MaxConcurrency)
		}
		g.mu.Unlock()
		// Respect cancellation while queued for a slot.
		select {
		case g.slots <- struct{}{}:
		case <-waitCtx.Done():
			return nil, waitCtx.Err()
		}
	}
	defer func() {
		g.mu.Lock()
		g.lastFinish = time.Now()
		g.mu.Unlock()
		if cfg.MaxConcurrency > 0 {
			<-g.slots
		}
	}()

	// Attempt loop: retry connection errors and HTTP 429/5xx only.
	// Deterministic 4xx responses are returned as-is so the client turns them
	// into its usual error; they are never retried. Cancelled requests are
	// never retried — the caller is gone (job timeout, cancel, shutdown) and
	// retrying only delays cancellation.
	attempts := 0
	var lastErr error
	for attempt := 0; attempt <= cfg.RetryAttempts; attempt++ {
		if err := waitCtx.Err(); err != nil {
			return nil, err
		}
		attempts++
		if attempt > 0 {
			if cfg.RetryDelayMS > 0 {
				if err := sleepOrCancel(time.Duration(cfg.RetryDelayMS) * time.Millisecond); err != nil {
					return nil, err
				}
			}
			if req.GetBody != nil {
				body, err := req.GetBody()
				if err != nil {
					lastErr = fmt.Errorf("rewind request body: %w", err)
					break
				}
				req.Body = body
			}
		}

		resp, err := t.base.RoundTrip(req)
		if err != nil {
			lastErr = err
			continue
		}
		switch {
		case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= http.StatusInternalServerError:
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			lastErr = fmt.Errorf("localai returned HTTP %d", resp.StatusCode)
			continue
		default:
			return resp, nil
		}
	}

	if lastErr == nil {
		lastErr = fmt.Errorf("request failed")
	}
	log.Printf("llm: request to %s failed after %d attempt(s): %v", req.URL, attempts, lastErr)
	return nil, fmt.Errorf("llm request to %s failed after %d attempt(s): %w", req.URL, attempts, lastErr)
}
