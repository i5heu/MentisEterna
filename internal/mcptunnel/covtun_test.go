package mcptunnel

// Coverage top-up tests for internal/mcptunnel: constructor defaults, the
// invalid-config Run path, dial HTTP-error status branches, the pong handler,
// malformed/unknown/error frame handling, truncateLog, trySend cancellation,
// handleReq's bad-method branch, the response recorder, and shutdown mid-request.
// Reuses the existing mockProxy/runClient/waitFor helpers; new helpers carry
// the covtun prefix.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// TestCovtunNewDefaults covers the constructor branches that the existing
// runClient helper always pre-fills (nil Handler, zero PingInterval).
// Failure mode prevented: a zero-value config that left Handler nil would
// panic on the first relayed request instead of answering 404.
func TestCovtunNewDefaults(t *testing.T) {
	c := New(Config{URL: "  ws://example.com/tunnel  ", Token: "tok"}) // no Handler, no intervals
	if c.cfg.Handler == nil {
		t.Error("New must install a default Handler when none is given")
	}
	if c.cfg.PingInterval != defaultPingInterval {
		t.Errorf("PingInterval = %v, want default %v", c.cfg.PingInterval, defaultPingInterval)
	}
	if c.cfg.RequestTimeout != defaultRequestTimeout {
		t.Errorf("RequestTimeout = %v, want default %v", c.cfg.RequestTimeout, defaultRequestTimeout)
	}
	if c.cfg.Method != http.MethodPost || c.cfg.Path != "/mcp" {
		t.Errorf("Method/Path = %q/%q, want POST//mcp", c.cfg.Method, c.cfg.Path)
	}
	if c.cfg.MaxConcurrency != DefaultMaxConcurrency {
		t.Errorf("MaxConcurrency = %d, want %d", c.cfg.MaxConcurrency, DefaultMaxConcurrency)
	}
	if c.cfg.URL != "ws://example.com/tunnel" {
		t.Errorf("URL = %q, want trimmed", c.cfg.URL)
	}
}

// TestCovtunRunInvalidConfig covers Run's early-return when the config fails
// validation. Failure mode prevented: an invalid config must not start a
// reconnect loop that spins forever logging dial errors.
func TestCovtunRunInvalidConfig(t *testing.T) {
	c := New(Config{URL: "", Token: "tok"}) // empty URL fails Validate
	done := make(chan struct{})
	go func() { c.Run(context.Background()); close(done) }()
	select {
	case <-done:
		// returned promptly, as required
	case <-time.After(3 * time.Second):
		t.Fatal("Run with an invalid config must return immediately, not block")
	}
}

// covtunStatusServer returns a ws:// URL whose HTTP endpoint answers every
// request with the given status (no WebSocket upgrade), to exercise the
// dial-error status branches.
func covtunStatusServer(t *testing.T, status int) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http") + "/tunnel"
}

// TestCovtunDialHTTPErrorStatuses covers the 409-Conflict and 429-RateLimited
// dial-failure message branches (401 is covered by an existing test).
// Failure mode prevented: an operator must be told why the proxy refused the
// tunnel (duplicate token vs rate limit) rather than a bare "dial failed".
func TestCovtunDialHTTPErrorStatuses(t *testing.T) {
	cases := map[string]struct {
		status      int
		wantContain string
	}{
		// 409 Conflict → "another tunnel is already connected" hint.
		"conflict": {status: http.StatusConflict, wantContain: "already connected"},
		// 429 Too Many Requests → rate-limit hint.
		"rate limited": {status: http.StatusTooManyRequests, wantContain: "rate-limited"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			url := covtunStatusServer(t, tc.status)
			c := runClient(t, Config{URL: url, Token: "tok", Handler: okHandler()})
			waitFor(t, 8*time.Second, "dial failure status", func() bool {
				st := c.Status()
				return !st.Connected && strings.Contains(st.LastError, tc.wantContain)
			})
		})
	}
}

// TestCovtunPongHandler covers the readLoop pong handler that extends the read
// deadline. Failure mode prevented: without it, a healthy but quiet tunnel
// would be dropped at the read-idle limit despite live keepalives.
func TestCovtunPongHandler(t *testing.T) {
	p := startMockProxy(t, "tunnel-secret")
	resCh := make(chan resFrame, 1)
	p.onConnect(func(conn *websocket.Conn) {
		// An explicit pong exercises the client's SetPongHandler branch.
		_ = conn.WriteMessage(websocket.PongMessage, nil)
		_ = conn.WriteJSON(reqFrame{Type: "req", ID: "ping-1", Method: http.MethodPost, Path: "/mcp"})
		var res resFrame
		if err := conn.ReadJSON(&res); err != nil {
			t.Errorf("proxy read res: %v", err)
			return
		}
		resCh <- res
		drain(conn)
	})
	_ = runClient(t, Config{URL: p.URL, Token: "tunnel-secret", Handler: okHandler()})
	select {
	case res := <-resCh:
		if res.ID != "ping-1" || res.Status != http.StatusOK {
			t.Fatalf("res = %+v, want ping-1/200 (tunnel alive after pong)", res)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no res after pong + req")
	}
}

// TestCovtunBadReqFrameID covers the readLoop branch that rejects a req frame
// with a missing/invalid id. Failure mode prevented: an id-less request could
// not be correlated to a response and would wedge the proxy's pending map.
func TestCovtunBadReqFrameID(t *testing.T) {
	p := startMockProxy(t, "tunnel-secret")
	errCh := make(chan errorFrame, 1)
	p.onConnect(func(conn *websocket.Conn) {
		// Empty id → client must answer a bad_request error frame.
		_ = conn.WriteJSON(reqFrame{Type: "req", ID: "", Method: http.MethodPost, Path: "/mcp"})
		var ef errorFrame
		if err := conn.ReadJSON(&ef); err != nil {
			t.Errorf("proxy read error frame: %v", err)
			return
		}
		errCh <- ef
		drain(conn)
	})
	_ = runClient(t, Config{URL: p.URL, Token: "tunnel-secret", Handler: okHandler()})
	select {
	case ef := <-errCh:
		if ef.Type != "error" || ef.Code != codeBadRequest {
			t.Fatalf("error frame = %+v, want type=error code=%s", ef, codeBadRequest)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no error frame for id-less req")
	}
}

// TestCovtunErrorFrameFromProxy covers the readLoop branch that logs a proxy
// error frame. Failure mode prevented: a proxy-reported error must not kill
// the tunnel — the client keeps serving subsequent requests.
func TestCovtunErrorFrameFromProxy(t *testing.T) {
	p := startMockProxy(t, "tunnel-secret")
	resCh := make(chan resFrame, 1)
	p.onConnect(func(conn *websocket.Conn) {
		_ = conn.WriteJSON(errorFrame{Type: "error", Code: "proxy_warn", Message: "something odd"})
		_ = conn.WriteJSON(reqFrame{Type: "req", ID: "after-err", Method: http.MethodPost, Path: "/mcp"})
		var res resFrame
		if err := conn.ReadJSON(&res); err != nil {
			t.Errorf("proxy read res: %v", err)
			return
		}
		resCh <- res
		drain(conn)
	})
	_ = runClient(t, Config{URL: p.URL, Token: "tunnel-secret", Handler: okHandler()})
	select {
	case res := <-resCh:
		if res.ID != "after-err" || res.Status != http.StatusOK {
			t.Fatalf("res = %+v, want after-err/200 (tunnel alive after error frame)", res)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no res after proxy error frame")
	}
}

// TestCovtunUnknownFrameType covers the readLoop default branch that answers
// an unrecognized frame type with a bad_frame error. Failure mode prevented:
// a protocol extension the client does not understand must be rejected
// explicitly rather than silently ignored.
func TestCovtunUnknownFrameType(t *testing.T) {
	p := startMockProxy(t, "tunnel-secret")
	errCh := make(chan errorFrame, 1)
	p.onConnect(func(conn *websocket.Conn) {
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"mystery","id":"x"}`))
		var ef errorFrame
		if err := conn.ReadJSON(&ef); err != nil {
			t.Errorf("proxy read error frame: %v", err)
			return
		}
		errCh <- ef
		drain(conn)
	})
	_ = runClient(t, Config{URL: p.URL, Token: "tunnel-secret", Handler: okHandler()})
	select {
	case ef := <-errCh:
		if ef.Type != "error" || ef.Code != codeBadFrame {
			t.Fatalf("error frame = %+v, want type=error code=%s", ef, codeBadFrame)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no error frame for unknown frame type")
	}
}

// TestCovtunTruncateLog covers truncateLog's pass-through and truncation
// branches. Failure mode prevented: an unbounded proxy-controlled string would
// flood the log (log-injection / memory pressure).
func TestCovtunTruncateLog(t *testing.T) {
	if got := truncateLog("short", 10); got != "short" {
		t.Errorf("truncateLog(short) = %q, want unchanged", got)
	}
	long := strings.Repeat("a", 300)
	got := truncateLog(long, maxLogMessageLen)
	if len(got) != maxLogMessageLen+len("…") {
		t.Errorf("truncateLog(long) len = %d, want %d", len(got), maxLogMessageLen+len("…"))
	}
	if !strings.HasSuffix(got, "…") {
		t.Errorf("truncateLog(long) = %q, want ellipsis suffix", got)
	}
	// Exact-length input is not truncated.
	exact := strings.Repeat("b", maxLogCodeLen)
	if got := truncateLog(exact, maxLogCodeLen); got != exact {
		t.Errorf("truncateLog(exact) changed the string")
	}
}

// TestCovtunTrySendCtxDone covers trySend's cancellation branch when the
// outbound buffer is unavailable. Failure mode prevented: a shutdown must not
// block a goroutine forever trying to queue a frame.
func TestCovtunTrySendCtxDone(t *testing.T) {
	c := New(Config{URL: "ws://example.com/tunnel", Token: "tok"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already cancelled
	// Unbuffered channel with no receiver: the send case blocks, so only the
	// ctx.Done case can fire — deterministic.
	writes := make(chan any)
	done := make(chan struct{})
	go func() { c.trySend(ctx, writes, resFrame{Type: "res"}); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("trySend must return promptly on a cancelled context")
	}
}

// TestCovtunHandleReqBadMethod covers handleReq's request-construction error
// branch (an invalid HTTP method that still passes the method guard).
// Failure mode prevented: a malformed method must yield a 400 res frame, not a
// panic inside the worker.
func TestCovtunHandleReqBadMethod(t *testing.T) {
	// "BAD METHOD" contains a space → http.NewRequest rejects it, but it
	// EqualFold-matches the configured method so it reaches construction.
	c := New(Config{URL: "ws://example.com/tunnel", Token: "tok", Method: "BAD METHOD", Path: "/mcp"})
	res := c.handleReq(context.Background(), reqFrame{ID: "m1", Method: "BAD METHOD", Path: "/mcp"})
	if res.Status != http.StatusBadRequest {
		t.Errorf("handleReq bad method status = %d, want 400", res.Status)
	}
	if res.ID != "m1" {
		t.Errorf("handleReq bad method id = %q, want m1", res.ID)
	}
}

// TestCovtunRecorder covers the response recorder's implicit-200 Write branch,
// the Flush no-op, and the status() default. Failure mode prevented: a handler
// that writes a body without an explicit WriteHeader must still yield a 200.
func TestCovtunRecorder(t *testing.T) {
	// status() on a fresh recorder defaults to 200.
	rec := newRecorder()
	if got := rec.status(); got != http.StatusOK {
		t.Errorf("fresh recorder status = %d, want 200", got)
	}
	// Write without WriteHeader implicitly sets 200.
	rec2 := newRecorder()
	if _, err := rec2.Write([]byte("body")); err != nil {
		t.Fatalf("recorder Write: %v", err)
	}
	if got := rec2.status(); got != http.StatusOK {
		t.Errorf("recorder status after Write = %d, want 200", got)
	}
	if rec2.Body() != "body" {
		t.Errorf("recorder Body = %q, want %q", rec2.Body(), "body")
	}
	// Flush is a safe no-op (http.Flusher compatibility).
	rec2.Flush()
	// An explicit WriteHeader wins and a second WriteHeader is ignored.
	rec3 := newRecorder()
	rec3.WriteHeader(http.StatusCreated)
	rec3.WriteHeader(http.StatusTeapot) // must be ignored
	if got := rec3.status(); got != http.StatusCreated {
		t.Errorf("recorder status = %d, want 201 (first WriteHeader wins)", got)
	}
}

// TestCovtunShutdownDuringRequest covers the branch where the tunnel is torn
// down while a relayed request is in flight: the worker abandons the request
// (no res frame) and Run returns promptly. Failure mode prevented: a shutdown
// must not hang waiting for a wedged handler, nor send a stale response.
func TestCovtunShutdownDuringRequest(t *testing.T) {
	p := startMockProxy(t, "tunnel-secret")
	started := make(chan struct{})
	release := make(chan struct{})
	p.onConnect(func(conn *websocket.Conn) {
		_ = conn.WriteJSON(reqFrame{Type: "req", ID: "inflight", Method: http.MethodPost, Path: "/mcp"})
		drain(conn) // keep the tunnel open; no res is expected
	})

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started) // signal the request is in flight
		<-release      // block until the test lets it finish
		w.WriteHeader(http.StatusOK)
	})

	c := New(Config{URL: p.URL, Token: "tunnel-secret", Handler: handler, RequestTimeout: time.Hour})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()

	// Wait until the handler is genuinely in flight, then shut the tunnel down.
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("handler never started")
	}
	cancel()

	select {
	case <-done:
		// Run returned promptly despite the in-flight request.
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after shutdown during an in-flight request")
	}
	close(release) // let the abandoned handler goroutine finish cleanly
}

// TestCovtunBackoffCollapseOnHealthyTunnel covers Run's branch that resets the
// reconnect backoff after a tunnel that lived at least one full keepalive
// cycle. Failure mode prevented: a healthy tunnel that drops must reconnect
// quickly rather than being punished by a backoff accumulated during an
// earlier outage. Synchronized on received pings (no sleeps).
func TestCovtunBackoffCollapseOnHealthyTunnel(t *testing.T) {
	p := startMockProxy(t, "tunnel-secret")
	p.onConnect(func(conn *websocket.Conn) {
		if p.connects.Load() == 1 {
			// Hold the first tunnel until two keepalive pings have arrived,
			// guaranteeing its lifetime exceeds the ping interval, then drop it.
			var pings int
			conn.SetPingHandler(func(string) error {
				pings++
				if pings >= 2 {
					_ = conn.Close()
				}
				return nil
			})
			drain(conn)
			return
		}
		drain(conn) // subsequent tunnels stay up
	})

	// A short ping interval so the first tunnel comfortably outlives one cycle.
	_ = runClient(t, Config{URL: p.URL, Token: "tunnel-secret", Handler: okHandler(),
		PingInterval: 20 * time.Millisecond})

	// The client must reconnect after the healthy first tunnel is dropped.
	waitFor(t, 15*time.Second, "reconnect after healthy tunnel drop", func() bool {
		return p.connects.Load() >= 2
	})
}
